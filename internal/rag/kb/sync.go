package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/fswatch"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/rag/embeddings"
)

type syncJob struct {
	absPath   string
	docPath   string
	mtimeUnix int64
}

type syncResult struct {
	job       syncJob
	content   string
	format    string
	converted bool
	err       error
}

type walkSummary struct {
	queued    int
	scanned   int
	unchanged int
}

const kbSyncPerFileTimeout = 5 * time.Minute

// kbSyncBackendFailureLimit is how many documents in a row may fail because
// the embedding backend is unavailable (timeout, refused connection, 503)
// before the sync gives up. Without it a slow or saturated backend makes every
// document wait for its own timeout while piling more requests on it, and the
// documents never get stored, so the next start repeats the whole run.
const kbSyncBackendFailureLimit = 2

// ErrSyncEmbeddingBackendUnavailable is returned (wrapped) when a sync stops
// early because the embedding backend kept failing.
var ErrSyncEmbeddingBackendUnavailable = errors.New("kb: sync aborted: embedding backend unavailable")

// SyncDirectoryWithStats imports or syncs all markdown files from a directory.
// It recursively scans for .md files, upserts modified documents, and optionally
// deletes KB documents that no longer exist on disk for that directory source.
func (s *KBStore) SyncDirectoryWithStats(ctx context.Context, dirPath string, deleteMissing bool) (SyncStats, error) {
	// A mirror sweep can rewrite thousands of documents at once; the origin
	// lets an observer treat that differently from a deliberate write.
	ctx = WithWriteOrigin(ctx, "sync")
	var stats SyncStats
	syncStartedAt := time.Now()
	logging.Debug("kb sync: start",
		"dir", dirPath,
		"workers", s.getSyncWorkers(),
		"deleteMissing", deleteMissing,
	)
	logSyncMemStats("kb sync: start mem", 0, 0)

	baseDir, err := filepath.Abs(strings.TrimSpace(dirPath))
	if err != nil {
		return stats, fmt.Errorf("kb: resolve sync directory %q: %w", dirPath, err)
	}

	baseInfo, err := os.Stat(baseDir)
	if err != nil {
		return stats, fmt.Errorf("kb: stat sync directory %q: %w", baseDir, err)
	}
	if !baseInfo.IsDir() {
		return stats, fmt.Errorf("kb: sync path is not a directory: %s", baseDir)
	}

	conv := s.documentConverter()

	seen := make(map[string]struct{})
	offset := 0
	existingByPath := make(map[string]documentMetadata)
	for {
		items, listErr := s.listDocumentMetadata(ctx, 500, offset)
		if listErr != nil {
			return stats, fmt.Errorf("kb: preload document metadata: %w", listErr)
		}
		if len(items) == 0 {
			break
		}
		for i := range items {
			item := items[i]
			existingByPath[item.FilePath] = item
		}
		offset += len(items)
	}
	logging.Debug("kb sync: metadata preloaded", "documents", len(existingByPath))
	// existingByPath is read-only from here on: the walker goroutine looks
	// paths up in it while this goroutine consumes results, so writing to it
	// below would be a concurrent map read/write. Nothing needs the written
	// entries anyway: every added or updated path is in seen, so the
	// deleteMissing pass never considers it.

	workerCount := s.getSyncWorkers()
	jobs := make(chan syncJob, workerCount*2)
	results := make(chan syncResult, workerCount*2)

	ctxSync, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctxSync.Err() != nil {
					return
				}
				content, format, converted, loadErr := loadDocumentBody(job.absPath, conv)
				res := syncResult{job: job, format: format, converted: converted}
				if loadErr != nil {
					res.err = fmt.Errorf("kb: load file %s: %w", job.absPath, loadErr)
				} else {
					res.content = content
				}
				select {
				case results <- res:
				case <-ctxSync.Done():
					return
				}
			}
		}()
	}

	walkErrCh := make(chan error, 1)
	summaryCh := make(chan walkSummary, 1)
	go func() {
		summary := walkSummary{}
		walkErr := filepath.WalkDir(baseDir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if !isIndexableFile(path, conv) {
				return nil
			}

			summary.scanned++
			relPath, relErr := filepath.Rel(baseDir, path)
			if relErr != nil {
				return fmt.Errorf("kb: relative path for %q: %w", path, relErr)
			}
			docPath := normalizeDocPath(relPath)
			seen[docPath] = struct{}{}

			fi, statErr := d.Info()
			if statErr != nil {
				return fmt.Errorf("kb: stat file %s: %w", path, statErr)
			}
			mtimeUnix := fi.ModTime().Unix()

			existingMeta, exists := existingByPath[docPath]
			if exists {
				prevMTime := metadataInt64(existingMeta.Metadata, "source_mtime_unix")
				if prevMTime == mtimeUnix {
					summary.unchanged++
					return nil
				}
			}

			job := syncJob{absPath: path, docPath: docPath, mtimeUnix: mtimeUnix}
			select {
			case jobs <- job:
				summary.queued++
			case <-ctxSync.Done():
				return ctxSync.Err()
			}
			return nil
		})
		close(jobs)
		walkErrCh <- walkErr
		summaryCh <- summary
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	processed := 0
	var firstErr error
	errorCount := 0
	backendFailures := 0
	backendTripped := false

	// recordWriteErr counts a failed add/update and reports whether the sync
	// must stop because the embedding backend keeps failing.
	recordWriteErr := func(err error) bool {
		errorCount++
		if firstErr == nil {
			firstErr = err
		}
		if !embeddings.IsBackendUnavailable(err) {
			backendFailures = 0
			return false
		}
		backendFailures++
		return backendFailures >= kbSyncBackendFailureLimit
	}

	for res := range results {
		processed++
		if res.err != nil {
			errorCount++
			firstErr = res.err
			if processed%10 == 0 {
				logSyncProgress(processed, -1, stats, errorCount)
			}
			continue
		}

		if strings.TrimSpace(res.content) == "" {
			stats.Unchanged++
			if processed%10 == 0 {
				logSyncProgress(processed, -1, stats, errorCount)
			}
			continue
		}

		meta, bodyContent, docTimes := buildDocumentMetadata(res.job.absPath, res.job.docPath, res.job.mtimeUnix, loadResult{
			content:   res.content,
			format:    res.format,
			converted: res.converted,
		})

		processingCtx, cancel := context.WithTimeout(ctxSync, kbSyncPerFileTimeout)

		if _, exists := existingByPath[res.job.docPath]; !exists {
			logging.Debug("kb sync: indexing document",
				"doc_path", res.job.docPath,
				"mode", "add",
				"bytes", len(bodyContent),
			)
			if addErr := s.AddDocumentWithTimes(processingCtx, res.job.docPath, bodyContent, meta, docTimes); addErr != nil {
				cancel()
				if recordWriteErr(fmt.Errorf("kb: add %s: %w", res.job.docPath, addErr)) {
					backendTripped = true
					break
				}
				if processed%10 == 0 {
					logSyncProgress(processed, -1, stats, errorCount)
				}
				continue
			}
			cancel()
			backendFailures = 0
			stats.Added++
			stats.LinksIndexed += s.countIndexedLinks(bodyContent)
			if processed%10 == 0 {
				logSyncProgress(processed, -1, stats, errorCount)
			}
			continue
		}

		logging.Debug("kb sync: indexing document",
			"doc_path", res.job.docPath,
			"mode", "update",
			"bytes", len(bodyContent),
		)
		if updateErr := s.UpdateDocumentWithTimes(processingCtx, res.job.docPath, bodyContent, meta, docTimes); updateErr != nil {
			cancel()
			if recordWriteErr(fmt.Errorf("kb: update %s: %w", res.job.docPath, updateErr)) {
				backendTripped = true
				break
			}
			if processed%10 == 0 {
				logSyncProgress(processed, -1, stats, errorCount)
			}
			continue
		}
		cancel()
		backendFailures = 0
		stats.Updated++
		stats.LinksIndexed += s.countIndexedLinks(bodyContent)

		if processed%10 == 0 {
			logSyncProgress(processed, -1, stats, errorCount)
		}
	}

	if backendTripped {
		// Stop the walker and the loaders; they exit on ctxSync and close
		// results, which is drained so no goroutine stays blocked on a send.
		cancel()
		for range results {
		}
		<-summaryCh
		<-walkErrCh
		logging.Warn("kb sync: aborted, embedding backend unavailable",
			"dir", baseDir,
			"elapsed", time.Since(syncStartedAt).String(),
			"processed", processed,
			"consecutive_failures", backendFailures,
			"error", firstErr,
		)
		return stats, fmt.Errorf("%w: %w", ErrSyncEmbeddingBackendUnavailable, firstErr)
	}

	summary := <-summaryCh
	jobCount := summary.queued
	stats.Scanned = summary.scanned
	stats.Unchanged = summary.unchanged

	if walkErr := <-walkErrCh; firstErr == nil && walkErr != nil && walkErr != context.Canceled {
		firstErr = fmt.Errorf("kb: walk directory: %w", walkErr)
	}
	if firstErr != nil {
		logging.Debug("kb sync: failed",
			"elapsed", time.Since(syncStartedAt).String(),
			"processed", processed,
			"queued", jobCount,
			"scanned", stats.Scanned,
			"added", stats.Added,
			"updated", stats.Updated,
			"unchanged", stats.Unchanged,
			"errors", errorCount,
		)
		logSyncMemStats("kb sync: failed mem", processed, jobCount)
		return stats, firstErr
	}
	if processed != jobCount {
		return stats, fmt.Errorf("kb: sync pipeline mismatch: processed=%d queued=%d", processed, jobCount)
	}

	if deleteMissing {
		toDelete := make([]string, 0)
		for _, doc := range existingByPath {
			sourcePath := strings.TrimSpace(metadataString(doc.Metadata, "source_path"))
			if sourcePath == "" {
				continue
			}
			absSource, absErr := filepath.Abs(sourcePath)
			if absErr != nil {
				continue
			}
			if !isPathWithinBase(absSource, baseDir) {
				continue
			}
			if _, ok := seen[doc.FilePath]; ok {
				continue
			}
			toDelete = append(toDelete, doc.FilePath)
		}

		for _, docPath := range toDelete {
			if delErr := s.DeleteDocument(ctxSync, docPath); delErr != nil {
				errorCount++
				return stats, fmt.Errorf("kb: delete missing doc %s: %w", docPath, delErr)
			}
			stats.Deleted++
		}
	}

	logging.Debug("kb sync: completed",
		"elapsed", time.Since(syncStartedAt).String(),
		"scanned", stats.Scanned,
		"added", stats.Added,
		"updated", stats.Updated,
		"unchanged", stats.Unchanged,
		"deleted", stats.Deleted,
		"links_indexed", stats.LinksIndexed,
		"errors", errorCount,
	)
	logSyncMemStats("kb sync: completed mem", processed, jobCount)

	return stats, nil
}

func logSyncMemStats(prefix string, processed, queued int) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	logging.Debug(prefix,
		"processed", processed,
		"queued", queued,
		"alloc_mb", ms.Alloc/1024/1024,
		"heap_inuse_mb", ms.HeapInuse/1024/1024,
		"heap_sys_mb", ms.HeapSys/1024/1024,
		"num_gc", ms.NumGC,
		"goroutines", runtime.NumGoroutine(),
	)
}

func logSyncProgress(processed, queued int, stats SyncStats, errorCount int) {
	logging.Debug("kb sync: progress",
		"processed", processed,
		"queued", queued,
		"added", stats.Added,
		"updated", stats.Updated,
		"unchanged", stats.Unchanged,
		"deleted", stats.Deleted,
		"errors", errorCount,
	)
	logSyncMemStats("kb sync: progress mem", processed, queued)
}

func isMarkdownFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".md")
}

// isIndexableFile reports whether a file should be picked up by KB sync/watch:
// markdown always, plus convertible documents when a converter is installed.
func isIndexableFile(path string, conv DocumentConverter) bool {
	if fswatch.IsSecretFile(path) {
		return false
	}
	if isMarkdownFile(path) {
		return true
	}
	return conv != nil && conv.IsConvertibleDocument(path)
}

// loadDocumentBody returns the markdown body to index for absPath. Markdown
// files are read verbatim; convertible documents are converted via conv. It
// also reports the source format (extension without the dot) and whether the
// content was produced by conversion.
func loadDocumentBody(absPath string, conv DocumentConverter) (content, format string, converted bool, err error) {
	format = fileFormat(absPath)
	if conv != nil && !isMarkdownFile(absPath) && conv.IsConvertibleDocument(absPath) {
		md, cErr := conv.ConvertFile(absPath)
		if cErr != nil {
			return "", format, false, cErr
		}
		return md, format, true, nil
	}
	b, rErr := os.ReadFile(absPath)
	if rErr != nil {
		return "", format, false, rErr
	}
	return string(b), format, false, nil
}

// loadResult holds the content produced by loadDocumentBody for one file,
// passed to buildDocumentMetadata so metadata/body construction has a single
// input shape shared by the sync walker and the watcher.
type loadResult struct {
	content   string
	format    string
	converted bool
}

// buildDocumentMetadata builds the metadata map and the indexable body for a
// document from its loaded content. It is the one place that decides how
// front matter becomes metadata, shared by SyncDirectoryWithStats and the
// watcher's handleWatchEvent so the two paths cannot drift apart again: a
// converted document is indexed verbatim and flagged "converted", while a
// markdown document has its YAML front matter parsed, tags/aliases injected,
// and every other front-matter key merged into metadata via
// MergeUnknownFrontMatterKeys. It also returns the created_at/updated_at the
// front matter declares (zero when absent), so the document keeps the history
// its file records instead of being re-dated to the moment it was indexed.
// docPath is used only for diagnostic logging.
func buildDocumentMetadata(absPath, docPath string, mtimeUnix int64, res loadResult) (map[string]interface{}, string, DocumentTimes) {
	meta := map[string]interface{}{
		"source_path":       absPath,
		"source_mtime_unix": mtimeUnix,
		"source_format":     res.format,
	}

	if res.converted {
		// Converted documents carry no front matter; index the markdown
		// produced by the converter and flag the original source format.
		meta["converted"] = true
		return meta, res.content, DocumentTimes{}
	}

	// Parse YAML front matter from file content to extract tags and other
	// host-defined keys. Store only the body (without front matter) in the
	// database.
	fm, rawFM, body, parseErr := ParseFrontMatterWithRaw(res.content)
	if parseErr != nil {
		// Front matter did not parse; ParseFrontMatterWithRaw already falls
		// back to returning the raw content as body, so the document is
		// still indexed below, just without metadata pulled from front matter.
		logging.Warn("kb: front matter parse failed, indexing body as-is",
			"doc_path", docPath,
			"error", parseErr,
		)
	}
	if strings.TrimSpace(body) == "" {
		body = res.content // Fallback if parse strips everything.
	}

	// Inject tags from front matter into metadata.
	if len(fm.Tags) > 0 {
		meta = InjectTagsIntoMetadata(meta, fm.Tags)
	}
	// Aliases feed [[wiki link]] resolution, which reads them from metadata.
	if len(fm.Aliases) > 0 {
		meta = InjectAliasesIntoMetadata(meta, fm.Aliases)
	}
	// Preserve every other front-matter key (e.g. "status", "project",
	// "milestone") that the typed FrontMatter struct does not name, so
	// hosts writing structured records get them back in metadata.
	meta = MergeUnknownFrontMatterKeys(meta, rawFM)

	return meta, body, DocumentTimes{CreatedAt: fm.CreatedAt, UpdatedAt: fm.UpdatedAt}
}

// fileFormat returns the lower-cased file extension without the leading dot.
func fileFormat(path string) string {
	return strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
}

func normalizeDocPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(p))
}

func metadataString(meta map[string]interface{}, key string) string {
	if meta == nil {
		return ""
	}
	v, ok := meta[key]
	if !ok || v == nil {
		return ""
	}
	switch typed := v.(type) {
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

func metadataInt64(meta map[string]interface{}, key string) int64 {
	if meta == nil {
		return 0
	}
	v, ok := meta[key]
	if !ok || v == nil {
		return 0
	}
	switch typed := v.(type) {
	case int:
		return int64(typed)
	case int32:
		return int64(typed)
	case int64:
		return typed
	case float32:
		return int64(typed)
	case float64:
		return int64(typed)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

func isPathWithinBase(path string, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

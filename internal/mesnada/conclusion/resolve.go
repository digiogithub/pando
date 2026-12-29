package conclusion

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ArtifactResolver enriches an artifact reference string for display.
// It receives the raw ref (a file path, URL, or any opaque token) and returns
// a richer display string. It must return the input unchanged when enrichment
// is not possible or the ref is unrecognized.
type ArtifactResolver func(ref string) string

// MemoryRefResolver enriches a memory-ref identifier for display.
// It receives the raw ref (a KB path, memory key, or any opaque token) and
// returns a richer display string. It must return the input unchanged when
// enrichment is not possible.
type MemoryRefResolver func(ref string) string

// ResolveOptions carries optional resolvers that FormatForParent uses to enrich
// artifact and memory-ref entries. A nil *ResolveOptions or a nil resolver
// field means no enrichment is applied for that category — the output is
// byte-for-byte identical to the pre-resolver behavior.
type ResolveOptions struct {
	// Artifacts, when non-nil, is called for each artifact entry. When nil,
	// artifacts are rendered as a plain comma-joined list (legacy behavior).
	Artifacts ArtifactResolver

	// Memory, when non-nil, is called for each memory_ref entry. When nil,
	// memory_refs are rendered as a plain comma-joined list (legacy behavior).
	Memory MemoryRefResolver
}

// NewFilesystemArtifactResolver returns an ArtifactResolver that stats each
// artifact path on the local filesystem and appends a human-readable size or
// "(missing)" suffix. If the ref is a relative path, it is resolved against
// baseDir. A blank baseDir or any stat error returns the bare ref unchanged.
func NewFilesystemArtifactResolver(baseDir string) ArtifactResolver {
	return func(ref string) string {
		if strings.TrimSpace(ref) == "" {
			return ref
		}
		path := ref
		if baseDir != "" && !filepath.IsAbs(ref) {
			path = filepath.Join(baseDir, ref)
		}
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return ref + " (missing)"
			}
			// Any other error (permissions, etc.): return bare ref.
			return ref
		}
		return fmt.Sprintf("%s (%s)", ref, humanBytes(info.Size()))
	}
}

// humanBytes formats n bytes as a compact human-readable string (B/KB/MB).
func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		kb := float64(n) / 1024
		return fmt.Sprintf("%.1f KB", kb)
	default:
		mb := float64(n) / (1024 * 1024)
		return fmt.Sprintf("%.1f MB", mb)
	}
}

// MemoryLookup looks a memory ref up in a backing store (KB document path or
// memory key). It returns the entry's content and found=true when the ref
// exists, found=false when it positively does not, and a non-nil error when the
// lookup could not be performed.
type MemoryLookup func(ref string) (content string, found bool, err error)

const (
	// maxMemoryTitleRunes caps the display title derived from a memory entry.
	maxMemoryTitleRunes = 80
	// maxMemoryTitleScanLines bounds how many leading lines are scanned for a
	// non-empty title line.
	maxMemoryTitleScanLines = 20
	// maxResolvedMemoryRefs bounds how many refs one resolver instance looks up;
	// refs beyond the cap render bare so a runaway conclusion cannot trigger an
	// unbounded number of store queries.
	maxResolvedMemoryRefs = 20
)

// NewMemoryRefResolver returns a MemoryRefResolver that renders, per ref,
// whether it exists in the backing store plus a short title (the first
// non-empty line of its content, capped), "(missing)" when the store positively
// reports it absent, or "(unresolved)" when the lookup failed or panicked. It
// is nil-safe: a nil lookup yields a nil resolver (legacy plain rendering).
// Each call to the returned resolver counts toward maxResolvedMemoryRefs, so
// build a fresh resolver per formatted conclusion.
func NewMemoryRefResolver(lookup MemoryLookup) MemoryRefResolver {
	if lookup == nil {
		return nil
	}
	calls := 0
	return func(ref string) (out string) {
		trimmed := strings.TrimSpace(ref)
		if trimmed == "" {
			return ref
		}
		calls++
		if calls > maxResolvedMemoryRefs {
			return ref
		}
		defer func() {
			if r := recover(); r != nil {
				out = ref + " (unresolved)"
			}
		}()
		content, found, err := lookup(trimmed)
		if err != nil {
			return ref + " (unresolved)"
		}
		if !found {
			return ref + " (missing)"
		}
		if title := memoryTitle(content); title != "" {
			return fmt.Sprintf("%s (%s)", ref, title)
		}
		return ref + " (found)"
	}
}

// memoryTitle derives a short single-line title from a memory entry's content:
// the first non-empty line among the leading lines, with markdown heading
// markers stripped and the length capped.
func memoryTitle(content string) string {
	lines := strings.SplitN(content, "\n", maxMemoryTitleScanLines+1)
	if len(lines) > maxMemoryTitleScanLines {
		lines = lines[:maxMemoryTitleScanLines]
	}
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line == "" || line == "---" {
			continue
		}
		r := []rune(line)
		if len(r) > maxMemoryTitleRunes {
			return string(r[:maxMemoryTitleRunes-1]) + "…"
		}
		return line
	}
	return ""
}

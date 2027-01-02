// Package store provides task persistence and retrieval.
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/safefile"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// Store defines the interface for task storage.
type Store interface {
	Save(task *models.Task) error
	Get(id string) (*models.Task, error)
	List(filter ListFilter) ([]*models.Task, error)
	// ListByParentSession returns tasks correlated to the given parent agent
	// session id (see Task.ParentSessionID). Used by delegation phases to find
	// the tasks spawned by a session; no consumer reads it yet.
	ListByParentSession(sessionID string) ([]*models.Task, error)
	Delete(id string) error
	UpdateStatus(id string, status models.TaskStatus) error
	// ClaimForDispatch atomically reserves a pending task for execution by owner
	// and returns whether the claim was won. It is the compare-and-set that makes
	// dispatch safe when several readiness evaluations race for the same task
	// (two dependencies completing at once used to start it twice).
	ClaimForDispatch(id, owner string, expires time.Time) (bool, error)
	// ReleaseClaim drops a task's dispatch claim. Safe to call on a task that
	// holds none.
	ReleaseClaim(id string) error
	Close() error
}

// ListFilter defines criteria for listing tasks.
type ListFilter struct {
	Status []models.TaskStatus
	Tags   []string
	Limit  int
	Offset int
	// ParentSessionID, when non-empty, restricts results to tasks whose
	// ParentSessionID matches exactly. Used for delegation correlation queries.
	ParentSessionID string
}

// FileStore implements Store using a JSON file for persistence.
//
// Several processes share one file: the parent orchestrator and every `pando -p`
// subagent it spawns run in the same project and open the same store. Each
// process is authoritative only for the tasks it wrote itself (owned/deleted);
// on save the file is re-read under an inter-process lock and every other task
// is kept exactly as the other processes left it, so no process overwrites the
// state of tasks it does not run.
type FileStore struct {
	path      string
	key       []byte // signs the tasks; see sign.go
	tasks     map[string]*models.Task
	owned     map[string]bool
	deleted   map[string]bool
	mu        sync.RWMutex
	saveOnce  sync.Once
	closeOnce sync.Once
	dirty     bool
	closeCh   chan struct{}
	// wg tracks the background saver goroutine so Close can wait for its final
	// flush to finish before returning. Without this, the saver's post-close
	// save() races directory teardown (e.g. t.TempDir cleanup writing the tmp
	// file as the dir is removed → "directory not empty").
	wg sync.WaitGroup
}

// NewFileStore creates a new file-based store.
func NewFileStore(path string) (*FileStore, error) {
	return newFileStore(path, nil)
}

func newFileStore(path string, key []byte) (*FileStore, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, "tasks.json")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %w", err)
	}

	fs := &FileStore{
		path:    path,
		key:     key,
		tasks:   make(map[string]*models.Task),
		owned:   make(map[string]bool),
		deleted: make(map[string]bool),
		closeCh: make(chan struct{}),
	}

	if err := fs.load(); err != nil {
		return nil, err
	}

	// Start background saver
	fs.wg.Add(1)
	go fs.backgroundSaver()

	return fs, nil
}

func (fs *FileStore) load() error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	data, err := os.ReadFile(fs.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read store file: %w", err)
	}

	tasks, err := decodeTasks(data)
	if err != nil {
		return err
	}
	if tasks != nil {
		fs.tasks = tasks
	}
	fs.rejectUnsigned()
	return nil
}

func decodeTasks(data []byte) (map[string]*models.Task, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var tasks map[string]*models.Task
	if err := json.Unmarshal(data, &tasks); err != nil {
		return nil, fmt.Errorf("failed to parse store file: %w", err)
	}
	return tasks, nil
}

func (fs *FileStore) save() error {
	unlock, err := lockStoreFile(fs.path + ".lock")
	if err != nil {
		return fmt.Errorf("failed to lock store file: %w", err)
	}
	defer unlock()

	// Start from what the other processes sharing this file wrote, then apply
	// only the tasks this process owns. An unreadable file is replaced by our
	// view rather than blocking every save.
	merged := make(map[string]*models.Task)
	if data, readErr := os.ReadFile(fs.path); readErr == nil {
		if onDisk, decodeErr := decodeTasks(data); decodeErr == nil {
			for id, task := range onDisk {
				merged[id] = task
			}
		}
	}

	fs.mu.RLock()
	if len(merged) == 0 {
		for id, task := range fs.tasks {
			if task.Foreign {
				continue
			}
			merged[id] = task
		}
	}
	for id := range fs.owned {
		if task, ok := fs.tasks[id]; ok && !task.Foreign {
			merged[id] = fs.signed(task)
		}
	}
	for id := range fs.deleted {
		delete(merged, id)
	}
	data, err := json.MarshalIndent(merged, "", "  ")
	fs.mu.RUnlock()

	if err != nil {
		return fmt.Errorf("failed to marshal tasks: %w", err)
	}

	if err := safefile.WriteFile(fs.path, data, 0644); err != nil {
		return fmt.Errorf("failed to write store file: %w", err)
	}

	return nil
}

func (fs *FileStore) backgroundSaver() {
	defer fs.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			fs.mu.RLock()
			dirty := fs.dirty
			fs.mu.RUnlock()

			if dirty {
				if err := fs.save(); err == nil {
					fs.mu.Lock()
					fs.dirty = false
					fs.mu.Unlock()
				}
			}
		case <-fs.closeCh:
			fs.save()
			return
		}
	}
}

// Save stores or updates a task.
func (fs *FileStore) Save(task *models.Task) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	fs.tasks[task.ID] = task
	fs.markOwned(task.ID)

	return nil
}

// Get retrieves a task by ID.
func (fs *FileStore) Get(id string) (*models.Task, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	task, exists := fs.tasks[id]
	if !exists {
		return nil, fmt.Errorf("task not found: %s", id)
	}

	return task, nil
}

// List retrieves tasks matching the filter.
func (fs *FileStore) List(filter ListFilter) ([]*models.Task, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	var result []*models.Task

	for _, task := range fs.tasks {
		if fs.matchesFilter(task, filter) {
			result = append(result, task)
		}
	}

	// Sort by creation time, newest first
	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})

	// Apply offset and limit
	if filter.Offset > 0 {
		if filter.Offset >= len(result) {
			return []*models.Task{}, nil
		}
		result = result[filter.Offset:]
	}

	if filter.Limit > 0 && filter.Limit < len(result) {
		result = result[:filter.Limit]
	}

	return result, nil
}

// ListByParentSession returns all tasks whose ParentSessionID matches the given
// session id, newest first. It is a thin convenience wrapper over List.
func (fs *FileStore) ListByParentSession(sessionID string) ([]*models.Task, error) {
	return fs.List(ListFilter{ParentSessionID: sessionID})
}

func (fs *FileStore) matchesFilter(task *models.Task, filter ListFilter) bool {
	// Filter by status
	if len(filter.Status) > 0 {
		matched := false
		for _, s := range filter.Status {
			if task.Status == s {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	// Filter by parent session id (delegation correlation)
	if filter.ParentSessionID != "" && task.ParentSessionID != filter.ParentSessionID {
		return false
	}

	// Filter by tags
	if len(filter.Tags) > 0 {
		for _, filterTag := range filter.Tags {
			found := false
			for _, taskTag := range task.Tags {
				if taskTag == filterTag {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}

	return true
}

// Delete removes a task by ID.
func (fs *FileStore) Delete(id string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if _, exists := fs.tasks[id]; !exists {
		return fmt.Errorf("task not found: %s", id)
	}

	delete(fs.tasks, id)
	delete(fs.owned, id)
	fs.deleted[id] = true
	fs.dirty = true

	return nil
}

// UpdateStatus updates only the status of a task.
func (fs *FileStore) UpdateStatus(id string, status models.TaskStatus) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	task, exists := fs.tasks[id]
	if !exists {
		return fmt.Errorf("task not found: %s", id)
	}

	task.Status = status
	fs.markOwned(id)

	return nil
}

// ClaimForDispatch atomically reserves a pending task for owner. The claim is
// won only when the task exists, is still pending, and is not already held by a
// live (unexpired) lease — an expired lease is stolen, which is how a task
// stranded by a dispatcher crash becomes dispatchable again. The whole check and
// write happen under the store lock so two concurrent dispatchers can never both
// win.
func (fs *FileStore) ClaimForDispatch(id, owner string, expires time.Time) (bool, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	task, exists := fs.tasks[id]
	if !exists {
		return false, fmt.Errorf("task not found: %s", id)
	}
	if task.Status != models.TaskStatusPending {
		return false, nil
	}
	now := time.Now()
	// A live claim blocks everyone, including the same owner: the racing
	// dispatchers in a single process share one owner id, so an owner-scoped
	// check would let both through and start the task twice.
	if task.ClaimActive(now) {
		return false, nil
	}

	task.ClaimLock = owner
	task.ClaimedAt = &now
	if !expires.IsZero() {
		exp := expires
		task.ClaimExpires = &exp
	} else {
		task.ClaimExpires = nil
	}
	fs.markOwned(id)

	return true, nil
}

// ReleaseClaim drops a task's dispatch claim. A missing task is not an error:
// releasing is cleanup, and cleanup must not fail because the thing being
// cleaned up is already gone.
func (fs *FileStore) ReleaseClaim(id string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	task, exists := fs.tasks[id]
	if !exists {
		return nil
	}
	if task.ClaimLock == "" && task.ClaimExpires == nil {
		return nil
	}
	task.ClearClaim()
	fs.markOwned(id)

	return nil
}

// markOwned records that this process wrote the task, making its in-memory
// copy authoritative on save. Callers hold fs.mu.
func (fs *FileStore) markOwned(id string) {
	fs.owned[id] = true
	delete(fs.deleted, id)
	fs.dirty = true
}

// Close stops the background saver and performs final save.
// Safe to call multiple times.
func (fs *FileStore) Close() error {
	fs.closeOnce.Do(func() {
		close(fs.closeCh)
		// Wait for the background saver's final flush so the on-disk state is
		// settled before Close returns (no save() racing directory teardown).
		fs.wg.Wait()
	})
	return nil
}

// Reload reloads the store from disk.
func (fs *FileStore) Reload() error {
	return fs.load()
}

// ForceSave immediately persists all tasks to disk.
func (fs *FileStore) ForceSave() error {
	fs.mu.Lock()
	fs.dirty = false
	fs.mu.Unlock()
	return fs.save()
}

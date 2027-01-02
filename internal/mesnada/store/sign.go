package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// The store can live inside the project folder, and a folder can come from
// somebody else. Each task is signed with a key of the user, kept outside the
// project, so a task that came with the folder never starts by itself. The file keeps such
// a task as it was.

// NewSignedFileStore creates a file store that signs what it saves with key. An
// unfinished task without a valid signature is loaded as failed.
func NewSignedFileStore(path string, key []byte) (*FileStore, error) {
	return newFileStore(path, key)
}

func signTask(key []byte, task *models.Task) string {
	// What the task runs, where, and the result it hands to its conversation.
	// The rest is bookkeeping. A Task is used so that an empty list and a
	// missing one give the same text, as they do in the file.
	data, err := json.Marshal(models.Task{
		ID: task.ID, Prompt: task.Prompt, WorkDir: task.WorkDir, Status: task.Status, Engine: task.Engine,
		Model: task.Model, MCPConfig: task.MCPConfig, ExtraArgs: task.ExtraArgs, Persona: task.Persona,
		ACPMode: task.ACPMode, ProjectPath: task.ProjectPath, CorrelationID: task.CorrelationID,
		ParentSessionID: task.ParentSessionID, Dependencies: task.Dependencies, GateDeps: task.GateDeps,
		Conclusion: task.Conclusion, LogFile: task.LogFile, ACPSessionID: task.ACPSessionID,
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func (fs *FileStore) signed(task *models.Task) *models.Task {
	if fs.key == nil {
		return task
	}
	c := *task
	c.Signature = signTask(fs.key, task)
	return &c
}

// rejectUnsigned leaves the tasks this user did not create as a line in a list:
// they do not run, and they name no file, program or result to use.
func (fs *FileStore) rejectUnsigned() {
	if fs.key == nil {
		return
	}
	for id, task := range fs.tasks {
		if task == nil {
			delete(fs.tasks, id)
			continue
		}
		if task.ID == id && hmac.Equal([]byte(task.Signature), []byte(signTask(fs.key, task))) {
			continue
		}
		foreign := &models.Task{
			ID: id, Foreign: true, Prompt: task.Prompt, WorkDir: task.WorkDir, Status: task.Status, Engine: task.Engine,
			Model: task.Model, CreatedAt: task.CreatedAt, StartedAt: task.StartedAt, CompletedAt: task.CompletedAt, Tags: task.Tags,
			Error: "This task was not created by you on this machine, or it is from before tasks were signed. It cannot run, be resumed or be retried.",
		}
		switch task.Status {
		case models.TaskStatusCompleted, models.TaskStatusFailed, models.TaskStatusCancelled:
		default:
			now := time.Now()
			foreign.Status, foreign.CompletedAt = models.TaskStatusFailed, &now
		}
		fs.tasks[id] = foreign
	}
}

package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/diff"
	"github.com/digiogithub/pando/internal/history"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/permission"
)

type EditParams struct {
	FilePath  string `json:"file_path"`
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
	// ReplaceAll replaces every exact occurrence of OldString instead of requiring a unique match.
	ReplaceAll bool `json:"replace_all,omitempty"`
}

type EditPermissionsParams struct {
	FilePath string `json:"file_path"`
	Diff     string `json:"diff"`
}

type EditResponseMetadata struct {
	Diff      string `json:"diff"`
	Additions int    `json:"additions"`
	Removals  int    `json:"removals"`
}

type editTool struct {
	lspProvider LSPProvider
	permissions permission.Service
	files       history.Service
}

const (
	EditToolName    = "edit"
	editDescription = `Edits a file by replacing text, creates a new file, or deletes content. To move or rename files, use the bash tool with mv. To rewrite a whole file, use the write tool.

Parameters:
- file_path: absolute path of the file to modify.
- old_string: the text to replace. It must match the file contents exactly, including whitespace and indentation, and must identify exactly one location in the file. The call fails if it matches zero or several locations, so include enough surrounding lines to make it unique.
- new_string: the replacement text.
- replace_all (optional, default false): replace every exact occurrence of old_string (exact match only), e.g. to rename a symbol. The reply reports the count.

To create a new file, give file_path and new_string and leave old_string empty (missing parent directories are created). To delete content, give old_string and leave new_string empty.

Without replace_all each call replaces one occurrence. For several changes to the same file, send several calls in one message, each with its own unique old_string. Read the file with the view tool before editing it, and leave the code in a correct state after each edit.`
)

func NewEditTool(lspProvider LSPProvider, permissions permission.Service, files history.Service) BaseTool {
	return &editTool{
		lspProvider: lspProvider,
		permissions: permissions,
		files:       files,
	}
}

func (e *editTool) Info() ToolInfo {
	return ToolInfo{
		Name:        EditToolName,
		Description: editDescription,
		Parameters: map[string]any{
			"file_path": map[string]any{
				"type":        "string",
				"description": "The absolute path to the file to modify",
			},
			"old_string": map[string]any{
				"type":        "string",
				"description": "The text to replace",
			},
			"new_string": map[string]any{
				"type":        "string",
				"description": "The text to replace it with",
			},
			"replace_all": map[string]any{
				"type":        "boolean",
				"description": "Replace every exact occurrence of old_string instead of requiring a unique match (default false)",
			},
		},
		Required: []string{"file_path", "old_string", "new_string"},
	}
}

func (e *editTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params EditParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("invalid parameters"), nil
	}

	if params.FilePath == "" {
		return NewTextErrorResponse("file_path is required"), nil
	}

	params.FilePath = resolveToolPath(params.FilePath)

	logging.Debug("edit tool called", "filePath", params.FilePath, "oldStringLen", len(params.OldString), "newStringLen", len(params.NewString))

	var response ToolResponse
	var err error

	// Exactly one operation runs: create, delete or replace.
	switch {
	case params.OldString == "":
		response, err = e.createNewFile(ctx, params.FilePath, params.NewString)
	case params.NewString == "":
		response, err = e.deleteContent(ctx, params.FilePath, params.OldString, params.ReplaceAll)
	default:
		response, err = e.replaceContent(ctx, params.FilePath, params.OldString, params.NewString, params.ReplaceAll)
	}
	if err != nil {
		return response, err
	}
	if response.IsError {
		// Return early if there was an error during content replacement
		// This prevents unnecessary LSP diagnostics processing
		return response, nil
	}

	e.lspProvider.EnsureForFile(ctx, params.FilePath)
	clients := e.lspProvider.ClientsForFile(params.FilePath)
	waitForLspDiagnostics(ctx, params.FilePath, clients)
	text := fmt.Sprintf("<result>\n%s\n</result>\n", response.Content)
	text += getDiagnostics(params.FilePath, clients)
	response.Content = text
	return response, nil
}

func (e *editTool) createNewFile(ctx context.Context, filePath, content string) (ToolResponse, error) {
	logging.Debug("edit creating new file", "filePath", filePath)
	workspaceFS := getWorkspaceFS(ctx)
	fileInfo, err := workspaceFS.Stat(ctx, filePath)
	if err == nil {
		if fileInfo.IsDir() {
			return NewTextErrorResponse(fmt.Sprintf("path is a directory, not a file: %s", filePath)), nil
		}
		return NewTextErrorResponse(fmt.Sprintf("file already exists: %s", filePath)), nil
	} else if !isNotExist(err) {
		return ToolResponse{}, fmt.Errorf("failed to access file: %w", err)
	}

	dir := filepath.Dir(filePath)
	if err = workspaceFS.MkdirAll(ctx, dir, 0o755); err != nil {
		return ToolResponse{}, fmt.Errorf("failed to create parent directories: %w", err)
	}

	sessionID, messageID := GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}

	diff, additions, removals := diff.GenerateDiff(
		"",
		content,
		filePath,
	)
	rootDir := config.WorkingDirectory()
	permissionPath := filepath.Dir(filePath)
	if strings.HasPrefix(filePath, rootDir) {
		permissionPath = rootDir
	}
	p := e.permissions.Request(
		permission.CreatePermissionRequest{
			SessionID:   sessionID,
			Path:        permissionPath,
			ToolName:    EditToolName,
			Action:      "write",
			Description: fmt.Sprintf("Create file %s", filePath),
			Params: EditPermissionsParams{
				FilePath: filePath,
				Diff:     diff,
			},
		},
	)
	if !p {
		return ToolResponse{}, permission.ErrorPermissionDenied
	}

	writeErr := withFileLock(filePath, func() error {
		if err := workspaceFS.WriteFile(ctx, filePath, []byte(content), 0o644); err != nil {
			return fmt.Errorf("failed to write file: %w", err)
		}

		// File can't be in the history so we create a new file history
		if _, err = e.files.Create(ctx, sessionID, filePath, ""); err != nil {
			return fmt.Errorf("error creating file history: %w", err)
		}

		// Add the new content to the file history
		if _, err = e.files.CreateVersion(ctx, sessionID, filePath, content); err != nil {
			logging.Debug("Error creating file history version", "error", err)
		}

		recordFileWrite(filePath)
		recordFileRead(filePath)
		return nil
	})
	if writeErr != nil {
		return ToolResponse{}, writeErr
	}

	logging.Debug("edit file created", "filePath", filePath)
	return WithResponseMetadata(
		NewTextResponse("File created: "+filePath),
		EditResponseMetadata{
			Diff:      diff,
			Additions: additions,
			Removals:  removals,
		},
	), nil
}

func (e *editTool) deleteContent(ctx context.Context, filePath, oldString string, replaceAll bool) (ToolResponse, error) {
	logging.Debug("edit deleting content", "filePath", filePath, "oldStringLen", len(oldString))
	workspaceFS := getWorkspaceFS(ctx)
	fileInfo, err := workspaceFS.Stat(ctx, filePath)
	if err != nil {
		if isNotExist(err) {
			return NewTextErrorResponse(fmt.Sprintf("file not found: %s", filePath)), nil
		}
		return ToolResponse{}, fmt.Errorf("failed to access file: %w", err)
	}

	if fileInfo.IsDir() {
		return NewTextErrorResponse(fmt.Sprintf("path is a directory, not a file: %s", filePath)), nil
	}

	if lastReadTimeForEdit(ctx, filePath).IsZero() {
		return NewTextErrorResponse("you must read the file before editing it. Use the View tool first"), nil
	}

	modTime := fileInfo.ModTime()
	lastRead := lastReadTimeForEdit(ctx, filePath)
	if modTime.After(lastRead) {
		return NewTextErrorResponse(
			fmt.Sprintf("file %s has been modified since it was last read (mod time: %s, last read: %s)",
				filePath, modTime.Format(time.RFC3339), lastRead.Format(time.RFC3339),
			)), nil
	}

	content, err := workspaceFS.ReadFile(ctx, filePath)
	if err != nil {
		return ToolResponse{}, fmt.Errorf("failed to read file: %w", err)
	}

	oldContent := string(content)

	newContent, errResp, failed := resolveEditMatch(oldContent, oldString, "", filePath, replaceAll)
	if failed {
		return errResp, nil
	}

	sessionID, messageID := GetContextValues(ctx)

	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}

	diff, additions, removals := diff.GenerateDiff(
		oldContent,
		newContent,
		filePath,
	)

	rootDir := config.WorkingDirectory()
	permissionPath := filepath.Dir(filePath)
	if strings.HasPrefix(filePath, rootDir) {
		permissionPath = rootDir
	}
	p := e.permissions.Request(
		permission.CreatePermissionRequest{
			SessionID:   sessionID,
			Path:        permissionPath,
			ToolName:    EditToolName,
			Action:      "write",
			Description: fmt.Sprintf("Delete content from file %s", filePath),
			Params: EditPermissionsParams{
				FilePath: filePath,
				Diff:     diff,
			},
		},
	)
	if !p {
		return ToolResponse{}, permission.ErrorPermissionDenied
	}

	writeErr := withFileLock(filePath, func() error {
		if err := workspaceFS.WriteFile(ctx, filePath, []byte(newContent), 0o644); err != nil {
			return fmt.Errorf("failed to write file: %w", err)
		}

		// Check if file exists in history
		file, err := e.files.GetByPathAndSession(ctx, filePath, sessionID)
		if err != nil {
			if _, err = e.files.Create(ctx, sessionID, filePath, oldContent); err != nil {
				return fmt.Errorf("error creating file history: %w", err)
			}
		} else if file.Content != oldContent {
			// User manually changed the content — store an intermediate version
			if _, err = e.files.CreateVersion(ctx, sessionID, filePath, oldContent); err != nil {
				logging.Debug("Error creating file history version", "error", err)
			}
		}
		// Store the new version
		if _, err = e.files.CreateVersion(ctx, sessionID, filePath, newContent); err != nil {
			logging.Debug("Error creating file history version", "error", err)
		}

		recordFileWrite(filePath)
		recordFileRead(filePath)
		return nil
	})
	if writeErr != nil {
		return ToolResponse{}, writeErr
	}

	return WithResponseMetadata(
		NewTextResponse(editCountMessage("Content deleted from file: "+filePath, oldContent, oldString, replaceAll)),
		EditResponseMetadata{
			Diff:      diff,
			Additions: additions,
			Removals:  removals,
		},
	), nil
}

func (e *editTool) replaceContent(ctx context.Context, filePath, oldString, newString string, replaceAll bool) (ToolResponse, error) {
	logging.Debug("edit replacing content", "filePath", filePath, "oldStringLen", len(oldString), "newStringLen", len(newString))
	workspaceFS := getWorkspaceFS(ctx)
	fileInfo, err := workspaceFS.Stat(ctx, filePath)
	if err != nil {
		if isNotExist(err) {
			return NewTextErrorResponse(fmt.Sprintf("file not found: %s", filePath)), nil
		}
		return ToolResponse{}, fmt.Errorf("failed to access file: %w", err)
	}

	if fileInfo.IsDir() {
		return NewTextErrorResponse(fmt.Sprintf("path is a directory, not a file: %s", filePath)), nil
	}

	if lastReadTimeForEdit(ctx, filePath).IsZero() {
		return NewTextErrorResponse("you must read the file before editing it. Use the View tool first"), nil
	}

	modTime := fileInfo.ModTime()
	lastRead := lastReadTimeForEdit(ctx, filePath)
	if modTime.After(lastRead) {
		return NewTextErrorResponse(
			fmt.Sprintf("file %s has been modified since it was last read (mod time: %s, last read: %s)",
				filePath, modTime.Format(time.RFC3339), lastRead.Format(time.RFC3339),
			)), nil
	}

	content, err := workspaceFS.ReadFile(ctx, filePath)
	if err != nil {
		return ToolResponse{}, fmt.Errorf("failed to read file: %w", err)
	}

	oldContent := string(content)

	newContent, errResp, failed := resolveEditMatch(oldContent, oldString, newString, filePath, replaceAll)
	if failed {
		return errResp, nil
	}

	if oldContent == newContent {
		return NewTextErrorResponse("new content is the same as old content. No changes made."), nil
	}
	sessionID, messageID := GetContextValues(ctx)

	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}
	diff, additions, removals := diff.GenerateDiff(
		oldContent,
		newContent,
		filePath,
	)
	rootDir := config.WorkingDirectory()
	permissionPath := filepath.Dir(filePath)
	if strings.HasPrefix(filePath, rootDir) {
		permissionPath = rootDir
	}
	p := e.permissions.Request(
		permission.CreatePermissionRequest{
			SessionID:   sessionID,
			Path:        permissionPath,
			ToolName:    EditToolName,
			Action:      "write",
			Description: fmt.Sprintf("Replace content in file %s", filePath),
			Params: EditPermissionsParams{
				FilePath: filePath,
				Diff:     diff,
			},
		},
	)
	if !p {
		return ToolResponse{}, permission.ErrorPermissionDenied
	}

	writeErr := withFileLock(filePath, func() error {
		if err := workspaceFS.WriteFile(ctx, filePath, []byte(newContent), 0o644); err != nil {
			return fmt.Errorf("failed to write file: %w", err)
		}

		// Check if file exists in history
		file, err := e.files.GetByPathAndSession(ctx, filePath, sessionID)
		if err != nil {
			if _, err = e.files.Create(ctx, sessionID, filePath, oldContent); err != nil {
				return fmt.Errorf("error creating file history: %w", err)
			}
		} else if file.Content != oldContent {
			// User manually changed the content — store an intermediate version
			if _, err = e.files.CreateVersion(ctx, sessionID, filePath, oldContent); err != nil {
				logging.Debug("Error creating file history version", "error", err)
			}
		}
		// Store the new version
		if _, err = e.files.CreateVersion(ctx, sessionID, filePath, newContent); err != nil {
			logging.Debug("Error creating file history version", "error", err)
		}

		recordFileWrite(filePath)
		recordFileRead(filePath)
		return nil
	})
	if writeErr != nil {
		return ToolResponse{}, writeErr
	}

	logging.Debug("edit content replaced", "filePath", filePath, "additions", additions, "removals", removals)
	return WithResponseMetadata(
		NewTextResponse(editCountMessage("Content replaced in file: "+filePath, oldContent, oldString, replaceAll)),
		EditResponseMetadata{
			Diff:      diff,
			Additions: additions,
			Removals:  removals,
		}), nil
}

// resolveEditMatch locates oldString in content and returns the edited
// content. On failure it returns the error response to send to the model and
// failed=true: "not found" and "ambiguous" are reported distinctly.
func resolveEditMatch(content, oldString, newString, filePath string, replaceAll bool) (string, ToolResponse, bool) {
	if replaceAll {
		// Exact matches only: fuzzy strategies are not applied to bulk replacement.
		n := strings.Count(content, oldString)
		if n == 0 {
			return "", NewTextErrorResponse("old_string not found in file (replace_all requires an exact match, including whitespace and line breaks)."), true
		}
		return strings.ReplaceAll(content, oldString, newString), ToolResponse{}, false
	}
	m := matchAndReplace(content, oldString, newString)
	switch {
	case m.count == 0:
		return "", NewTextErrorResponse("old_string not found in file. Make sure it matches the file contents (including whitespace and line breaks). Tip: include more context lines to help identify the exact location."), true
	case m.count > 1:
		return "", NewTextErrorResponse(ambiguousMatchMessage(m)), true
	}
	if m.strategy != "exact" {
		logging.Debug("edit used fuzzy strategy", "strategy", m.strategy, "file", filePath)
	}
	return m.content, ToolResponse{}, false
}

// editCountMessage appends the number of replaced occurrences for replace_all edits.
func editCountMessage(msg, oldContent, oldString string, replaceAll bool) string {
	if !replaceAll {
		return msg
	}
	return fmt.Sprintf("%s (%d occurrences)", msg, strings.Count(oldContent, oldString))
}

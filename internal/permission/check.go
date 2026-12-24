package permission

import (
	"path/filepath"
	"slices"

	"github.com/digiogithub/pando/internal/config"
)

// Prechecker is implemented by permission services that can tell, without
// asking anyone, whether a request would be granted right away. It is an
// optional interface (type-assert a Service to it) so fakes and adapters that
// do not implement it simply answer "unknown", which callers treat as "would
// prompt".
type Prechecker interface {
	// Check reports whether Request(opts) would return true immediately,
	// without showing a prompt, calling a session handler or waiting for an
	// answer. It never records a grant, never publishes a request and never
	// blocks. A false answer means "might prompt", not "denied".
	Check(opts CreatePermissionRequest) bool
}

var _ Prechecker = (*permissionService)(nil)

// Check mirrors the automatic-grant paths of RequestWithContext, in the same
// order and with the same exceptions (NeverAutoApprove, explicit-approval
// sessions, GrantKey-scoped session grants). A session with its own handler
// (ACP, AG-UI) always answers false: the handler is the authority for that
// session and may prompt, so it is never called here.
func (s *permissionService) Check(opts CreatePermissionRequest) bool {
	s.sessionHandlersMu.RLock()
	_, hasHandler := s.sessionHandlers[opts.SessionID]
	s.sessionHandlersMu.RUnlock()
	if hasHandler {
		return false
	}

	dir := filepath.Dir(opts.Path)
	if dir == "." {
		dir = config.WorkingDirectory()
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// ForcePrompt is treated as a bypass even when nobody is subscribed:
	// answering "might prompt" only keeps the call serial, which is safe.
	bypassSessionAutoApprove := opts.NeverAutoApprove || opts.ForcePrompt || opts.RequireExplicitApproval && slices.Contains(s.explicitApproval, opts.SessionID)
	if !bypassSessionAutoApprove && slices.Contains(s.autoApproveSessions, opts.SessionID) {
		return true
	}
	if s.globalAutoApprove && !opts.NeverAutoApprove {
		return true
	}
	for _, p := range s.sessionPermissions {
		if p.ToolName == opts.ToolName && p.Action == opts.Action && p.SessionID == opts.SessionID && p.Path == dir && p.GrantKey == opts.GrantKey {
			if (opts.NeverAutoApprove || opts.ForcePrompt) && opts.GrantKey == "" {
				continue
			}
			return true
		}
	}
	return false
}

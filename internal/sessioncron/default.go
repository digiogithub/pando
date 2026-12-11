package sessioncron

import (
	"os"
	"strings"
	"sync"
)

var (
	defaultMu  sync.RWMutex
	defaultSvc *Service
)

// SetDefault installs the process-wide service the tools and the API use.
func SetDefault(s *Service) {
	defaultMu.Lock()
	defaultSvc = s
	defaultMu.Unlock()
}

// Default returns the process-wide service, or nil when session cron is off.
func Default() *Service {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultSvc
}

// EnvDisabled reports whether PANDO_DISABLE_SESSION_CRON turns the feature off.
func EnvDisabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("PANDO_DISABLE_SESSION_CRON")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

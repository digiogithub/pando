package config

import (
	"fmt"
	"strings"
	"time"
)

// ModesConfig holds the user's operating-mode preference. Which modes exist is
// decided by an extension (extension.ModeProvider); this block only records
// which one the user starts new sessions with.
type ModesConfig struct {
	// Default is the id of the mode new sessions start in. Empty, or an id the
	// provider no longer offers, means the provider's own default.
	Default string `json:"default,omitempty" mapstructure:"default" toml:"Default"`
}

// SetModesDefault persists the user's default operating mode id. An empty id
// clears the preference.
func SetModesDefault(id string) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	id = strings.TrimSpace(id)
	if err := ErrIfLocked("modes.default"); err != nil {
		return err
	}
	old := cfg.Modes.Default
	cfg.Modes.Default = id
	if err := updateCfgFile(func(c *Config) { c.Modes.Default = id }); err != nil {
		cfg.Modes.Default = old
		return err
	}
	Bus.Publish(ConfigChangeEvent{
		Section:     "modes",
		Timestamp:   time.Now(),
		Source:      "config",
		ChangedKeys: []string{"modes"},
	})
	return nil
}

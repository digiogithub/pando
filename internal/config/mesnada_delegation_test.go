package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// loadTempConfig loads a fresh config rooted at a temp dir containing the given
// config file body, and returns the config file path. It resets the package
// global config and viper, restoring them on cleanup.
func loadTempConfig(t *testing.T, body string) string {
	t.Helper()
	isolateGlobalConfig(t)
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, ".pando.toml")
	if err := os.WriteFile(configPath, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	viper.Reset()
	current.Store(nil)
	t.Cleanup(func() { current.Store(nil); viper.Reset() })
	if _, err := Load(tmpDir, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return configPath
}

// TestUpdateMesnadaDelegationPersist verifies the new delegation config is
// written to disk and reflected on the in-memory config.
func TestUpdateMesnadaDelegationPersist(t *testing.T) {
	configPath := loadTempConfig(t, "[Mesnada]\nEnabled = true\n")

	newCfg := MesnadaDelegationConfig{
		Enabled:             true,
		InjectIntoLiveLoop:  true,
		ResurrectIdleLoop:   true,
		SynthesizeFallback:  true,
		MaxResurrections:    7,
		MaxDepth:            5,
		MaxConcurrent:       9,
		ResurrectionTimeout: "15m",
	}
	if err := UpdateMesnadaDelegation(newCfg); err != nil {
		t.Fatalf("UpdateMesnadaDelegation: %v", err)
	}

	if Get().Mesnada.Delegation != newCfg {
		t.Fatalf("in-memory delegation = %+v, want %+v", Get().Mesnada.Delegation, newCfg)
	}

	// Reload from disk and confirm persistence.
	viper.Reset()
	current.Store(nil)
	if _, err := Load(filepath.Dir(configPath), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if Get().Mesnada.Delegation.MaxResurrections != 7 || !Get().Mesnada.Delegation.Enabled || Get().Mesnada.Delegation.ResurrectionTimeout != "15m" {
		t.Fatalf("persisted delegation not reloaded: %+v", Get().Mesnada.Delegation)
	}
}

// TestUpdateMesnadaDelegationRollback verifies that when persistence fails the
// in-memory value is rolled back to its previous state.
func TestUpdateMesnadaDelegationRollback(t *testing.T) {
	configPath := loadTempConfig(t, "[Mesnada.Delegation]\nMaxDepth = 3\n")

	before := Get().Mesnada.Delegation

	// Corrupt the on-disk config so updateCfgFile's parse step fails, forcing the
	// rollback path without writing anything.
	if err := os.WriteFile(configPath, []byte("this = = invalid toml ]["), 0o644); err != nil {
		t.Fatalf("corrupt config: %v", err)
	}

	err := UpdateMesnadaDelegation(MesnadaDelegationConfig{Enabled: true, MaxDepth: 99})
	if err == nil {
		t.Fatalf("expected error from corrupted config, got nil")
	}
	if Get().Mesnada.Delegation != before {
		t.Fatalf("delegation not rolled back: got %+v, want %+v", Get().Mesnada.Delegation, before)
	}
}

// TestMesnadaDelegationDefaults verifies the documented defaults are applied
// when the user does not set the fields (default-OFF, caps populated).
func TestMesnadaDelegationDefaults(t *testing.T) {
	loadTempConfig(t, "[Mesnada]\nEnabled = true\n")

	d := Get().Mesnada.Delegation
	if d.Enabled {
		t.Errorf("delegation enabled by default, want false")
	}
	if d.MaxResurrections != 4 {
		t.Errorf("MaxResurrections = %d, want 4", d.MaxResurrections)
	}
	if d.MaxDepth != 3 {
		t.Errorf("MaxDepth = %d, want 3", d.MaxDepth)
	}
	if d.MaxConcurrent != 8 {
		t.Errorf("MaxConcurrent = %d, want 8", d.MaxConcurrent)
	}
	if d.ResurrectionTimeout != "10m" {
		t.Errorf("ResurrectionTimeout = %q, want 10m", d.ResurrectionTimeout)
	}
}

// TestMesnadaDelegationUserValuesWin verifies user-provided values are not
// clobbered by defaults.
func TestMesnadaDelegationUserValuesWin(t *testing.T) {
	loadTempConfig(t, "[Mesnada.Delegation]\nEnabled = true\nMaxDepth = 11\nResurrectionTimeout = \"30m\"\n")

	d := Get().Mesnada.Delegation
	if !d.Enabled {
		t.Errorf("user Enabled=true lost")
	}
	if d.MaxDepth != 11 {
		t.Errorf("MaxDepth = %d, want user value 11", d.MaxDepth)
	}
	if d.ResurrectionTimeout != "30m" {
		t.Errorf("ResurrectionTimeout = %q, want user value 30m", d.ResurrectionTimeout)
	}
}

// TestMesnadaDelegationWarmDefaultsUnderShadowing guards the A1 fix: with an
// unrelated [Mesnada] sibling key present (which triggers viper's nested-default
// shadowing) the warm-routing defaults must still hold — AutoStartWarmInstance
// true and the caps populated — even though the user provided no
// [Mesnada.Delegation] table.
func TestMesnadaDelegationWarmDefaultsUnderShadowing(t *testing.T) {
	loadTempConfig(t, "[Mesnada]\nEnabled = true\n")

	d := Get().Mesnada.Delegation
	if d.ReuseWarmInstances {
		t.Errorf("ReuseWarmInstances = true, want false (default OFF)")
	}
	if !d.AutoStartWarmInstance {
		t.Errorf("AutoStartWarmInstance = false, want true (default under shadowing)")
	}
	if d.MaxConcurrent != 8 {
		t.Errorf("MaxConcurrent = %d, want 8", d.MaxConcurrent)
	}
}

// TestMesnadaDelegationAutoStartFalseWins verifies a user-set
// AutoStartWarmInstance=false is preserved and not clobbered back to the true
// default by the normalize fallback.
func TestMesnadaDelegationAutoStartFalseWins(t *testing.T) {
	loadTempConfig(t, "[Mesnada.Delegation]\nReuseWarmInstances = true\nAutoStartWarmInstance = false\n")

	d := Get().Mesnada.Delegation
	if !d.ReuseWarmInstances {
		t.Errorf("ReuseWarmInstances user value true lost")
	}
	if d.AutoStartWarmInstance {
		t.Errorf("AutoStartWarmInstance = true, want user value false")
	}
	// Caps the user did not list still fall back to documented defaults.
	if d.MaxConcurrent != 8 {
		t.Errorf("MaxConcurrent = %d, want default 8", d.MaxConcurrent)
	}
	if d.MaxDepth != 3 {
		t.Errorf("MaxDepth = %d, want default 3", d.MaxDepth)
	}
}

// TestMesnadaBreakerAndGateDefaultsUnderShadowing guards the integrity gate and
// anti-thrash breaker against viper's nested-default shadowing. Their switches
// are inverted (…Disabled) precisely so the shadowed zero value is the ACTIVE
// behaviour, and the numeric/duration knobs must still fall back to their
// documented defaults.
func TestMesnadaBreakerAndGateDefaultsUnderShadowing(t *testing.T) {
	loadTempConfig(t, "[Mesnada]\nEnabled = true\n")

	d := Get().Mesnada.Delegation
	if d.ConclusionGateDisabled {
		t.Error("ConclusionGateDisabled = true, want false (gate active by default)")
	}
	if d.BreakerDisabled {
		t.Error("BreakerDisabled = true, want false (breaker active by default)")
	}
	if d.MaxTaskRetries != defaultDelegationMaxTaskRetries {
		t.Errorf("MaxTaskRetries = %d, want %d", d.MaxTaskRetries, defaultDelegationMaxTaskRetries)
	}
	if d.RateLimitCooldown != defaultDelegationRateLimitCooldown {
		t.Errorf("RateLimitCooldown = %q, want %q", d.RateLimitCooldown, defaultDelegationRateLimitCooldown)
	}
	if d.RecentSuccessWindow != defaultDelegationRecentSuccessWindow {
		t.Errorf("RecentSuccessWindow = %q, want %q", d.RecentSuccessWindow, defaultDelegationRecentSuccessWindow)
	}
}

// TestMesnadaBreakerUserValuesWin verifies explicit opt-outs and overrides are
// preserved by the normalize fallback.
func TestMesnadaBreakerUserValuesWin(t *testing.T) {
	loadTempConfig(t, "[Mesnada.Delegation]\nBreakerDisabled = true\nConclusionGateDisabled = true\nMaxTaskRetries = 9\nRateLimitCooldown = '90s'\n")

	d := Get().Mesnada.Delegation
	if !d.BreakerDisabled || !d.ConclusionGateDisabled {
		t.Error("explicit disable flags were lost")
	}
	if d.MaxTaskRetries != 9 {
		t.Errorf("MaxTaskRetries = %d, want user value 9", d.MaxTaskRetries)
	}
	if d.RateLimitCooldown != "90s" {
		t.Errorf("RateLimitCooldown = %q, want user value 90s", d.RateLimitCooldown)
	}
	// A knob the user did not list still falls back to its documented default.
	if d.RecentSuccessWindow != defaultDelegationRecentSuccessWindow {
		t.Errorf("RecentSuccessWindow = %q, want default", d.RecentSuccessWindow)
	}
}

// TestParseEnvBool covers the permissive boolean parser used for env overrides.
func TestParseEnvBool(t *testing.T) {
	cases := map[string]bool{
		"1": true, "true": true, "YES": true, "on": true, " True ": true,
		"0": false, "false": false, "no": false, "off": false, "": false, "garbage": false,
	}
	for in, want := range cases {
		if got := parseEnvBool(in); got != want {
			t.Errorf("parseEnvBool(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestMesnadaEventLogAndDispatcherDefaultsUnderShadowing verifies the durable
// event log and the claim-lease dispatcher survive viper's nested-default
// shadowing: a config file with a sibling [Mesnada] key and no
// [Mesnada.Delegation] / [Mesnada.Orchestrator] table must still yield the
// documented defaults, not zero values.
func TestMesnadaEventLogAndDispatcherDefaultsUnderShadowing(t *testing.T) {
	loadTempConfig(t, "[Mesnada]\nEnabled = true\n")

	if Get().Mesnada.Delegation.EventLogDisabled {
		t.Error("EventLogDisabled must default to false (log ACTIVE)")
	}
	if got := Get().Mesnada.Delegation.EventLogMaxEntries; got != defaultDelegationEventLogMaxEntries {
		t.Errorf("EventLogMaxEntries = %d, want %d", got, defaultDelegationEventLogMaxEntries)
	}
	// Blackboard GC bounds must survive shadowing so a 0 does not disable GC.
	if got := Get().Mesnada.Delegation.BlackboardMaxEntriesPerSwarm; got != defaultDelegationBlackboardMaxEntries {
		t.Errorf("BlackboardMaxEntriesPerSwarm = %d, want %d", got, defaultDelegationBlackboardMaxEntries)
	}
	if got := Get().Mesnada.Delegation.BlackboardTTL; got != defaultDelegationBlackboardTTL {
		t.Errorf("BlackboardTTL = %q, want %q", got, defaultDelegationBlackboardTTL)
	}

	o := Get().Mesnada.Orchestrator
	if o.MaxParallel != defaultOrchestratorMaxParallel {
		t.Errorf("MaxParallel = %d, want %d — a shadowed 0 would silently mean unlimited", o.MaxParallel, defaultOrchestratorMaxParallel)
	}
	if o.ClaimTTL != defaultOrchestratorClaimTTL {
		t.Errorf("ClaimTTL = %q, want %q", o.ClaimTTL, defaultOrchestratorClaimTTL)
	}
	if o.DispatchInterval != defaultOrchestratorDispatchInterval {
		t.Errorf("DispatchInterval = %q, want %q", o.DispatchInterval, defaultOrchestratorDispatchInterval)
	}
	// MaxPerEngine genuinely means "no cap" at 0, so it is not normalized.
	if o.MaxPerEngine != 0 {
		t.Errorf("MaxPerEngine = %d, want 0 (uncapped)", o.MaxPerEngine)
	}
}

// TestMesnadaDispatcherUserValuesWin verifies explicit dispatcher settings are
// preserved by the normalize fallback.
func TestMesnadaDispatcherUserValuesWin(t *testing.T) {
	loadTempConfig(t, "[Mesnada.Orchestrator]\nMaxParallel = 12\nMaxPerEngine = 3\nClaimTTL = '30s'\n")

	o := Get().Mesnada.Orchestrator
	if o.MaxParallel != 12 || o.MaxPerEngine != 3 || o.ClaimTTL != "30s" {
		t.Fatalf("user dispatcher values were lost: %+v", o)
	}
	if o.DispatchInterval != defaultOrchestratorDispatchInterval {
		t.Errorf("DispatchInterval = %q, want default", o.DispatchInterval)
	}
}

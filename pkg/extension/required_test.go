package extension

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// CORE-12: DefaultEnabled and Required.

func TestDefaultEnabledLoadsWithoutAnEntryButStaysGated(t *testing.T) {
	reg := NewRegistry()
	var log []string
	registerLicenser(reg, "license.corp", func(l *licenser) { l.allow = map[ID]bool{"policy.on.corp": true} })
	registerRecorder(reg, "policy.on.corp", &log, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled = LicenseEnterprise, true
	})
	registerRecorder(reg, "policy.unlicensed.corp", &log, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled = LicenseEnterprise, true
	})
	registerRecorder(reg, "policy.invalid.corp", &log, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled = LicenseEnterprise, true
		r.validateErr = errors.New("bad config")
	})
	registerRecorder(reg, "policy.off.corp", &log, func(r *recorder) { r.info.License = LicenseEnterprise })

	m := quietManager(reg, Options{})
	_ = m.Load(context.Background())

	if !m.Loaded("policy.on.corp") {
		t.Error("a DefaultEnabled, entitled extension with no entry did not load")
	}
	if m.Loaded("policy.unlicensed.corp") || !statusOf(m, "policy.unlicensed.corp").Unlicensed {
		t.Error("DefaultEnabled bypassed the license gate")
	}
	if m.Loaded("policy.invalid.corp") {
		t.Error("DefaultEnabled bypassed Validate")
	}
	if m.Loaded("policy.off.corp") {
		t.Error("an enterprise extension without DefaultEnabled loaded with no entry")
	}
}

func TestDefaultEnabledCanStillBeSwitchedOff(t *testing.T) {
	reg := NewRegistry()
	var log []string
	registerLicenser(reg, "license.corp", func(l *licenser) { l.allow = map[ID]bool{"a.corp": true, "b.corp": true} })
	for _, id := range []ID{"a.corp", "b.corp"} {
		registerRecorder(reg, id, &log, func(r *recorder) { r.info.License, r.info.DefaultEnabled = LicenseEnterprise, true })
	}
	m := quietManager(reg, Options{
		Disabled: []string{"a.corp"},
		Entries:  map[string]Entry{"b.corp": {Enabled: false}},
	})
	_ = m.Load(context.Background())
	if m.Loaded("a.corp") || m.Loaded("b.corp") {
		t.Error("a DefaultEnabled extension that is not Required ignored a local disable")
	}
}

func TestRequiredIgnoresALocalDisableWhenLicensed(t *testing.T) {
	reg := NewRegistry()
	var calls []string
	registerLicenser(reg, "license.corp", func(l *licenser) {
		l.allow = map[ID]bool{"ui.policy.corp": true, "tool.policy.corp": true}
	})
	registerRecorder(reg, "ui.policy.corp", &calls, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled, r.info.Required = LicenseEnterprise, true, true
	})
	registerRecorder(reg, "tool.policy.corp", &calls, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled, r.info.Required = LicenseEnterprise, true, true
	})

	var buf bytes.Buffer
	m := NewManager(Options{
		Registry: reg,
		Logger:   slog.New(slog.NewTextHandler(&buf, nil)),
		Disabled: []string{"ui.policy.corp"},
		Entries:  map[string]Entry{"tool.policy.corp": {Enabled: false}},
	})
	_ = m.Load(context.Background())

	for _, id := range []ID{"ui.policy.corp", "tool.policy.corp"} {
		if !m.Loaded(id) {
			t.Errorf("required extension %s was switched off locally", id)
		}
	}
	out := buf.String()
	if strings.Count(out, "required extension cannot be switched off locally") != 2 {
		t.Errorf("the refusal was not logged once per extension:\n%s", out)
	}
	if !strings.Contains(out, "Extensions.Disabled") || !strings.Contains(out, "Enabled = false") {
		t.Errorf("the log does not say which setting was ignored:\n%s", out)
	}
}

func TestRequiredHasNoEffectWithoutALicenseProvider(t *testing.T) {
	reg := NewRegistry()
	var calls []string
	registerRecorder(reg, "ui.policy.corp", &calls, func(r *recorder) {
		r.info.License, r.info.DefaultEnabled, r.info.Required = LicenseEnterprise, true, true
	})
	m := quietManager(reg, Options{Disabled: []string{"ui.policy.corp"}})
	_ = m.Load(context.Background())
	if m.Loaded("ui.policy.corp") {
		t.Error("an ungated build imposed a Required extension its user switched off")
	}
}

func TestRequiredHasNoEffectWhenNotEntitled(t *testing.T) {
	reg := NewRegistry()
	var calls []string
	registerLicenser(reg, "license.corp", nil)
	registerRecorder(reg, "ui.policy.corp", &calls, func(r *recorder) {
		r.info.License, r.info.Required = LicenseEnterprise, true
	})
	m := quietManager(reg, Options{Entries: map[string]Entry{"ui.policy.corp": {Enabled: false}}})
	_ = m.Load(context.Background())
	if m.Loaded("ui.policy.corp") {
		t.Error("a Required extension the license does not cover was forced on")
	}
}

// TestPlainExtensionsBehaveAsBefore pins that neither flag changes anything for
// extensions that do not declare it.
func TestPlainExtensionsBehaveAsBefore(t *testing.T) {
	reg := NewRegistry()
	var calls []string
	registerLicenser(reg, "license.corp", func(l *licenser) { l.allow = map[ID]bool{"ent.corp": true} })
	registerRecorder(reg, "tools.mit", &calls, nil)
	registerRecorder(reg, "tools.mitoff", &calls, nil)
	registerRecorder(reg, "ent.corp", &calls, func(r *recorder) { r.info.License = LicenseEnterprise })

	m := quietManager(reg, Options{Disabled: []string{"tools.mitoff"}})
	_ = m.Load(context.Background())
	if !m.Loaded("tools.mit") || m.Loaded("tools.mitoff") || m.Loaded("ent.corp") {
		t.Errorf("default enablement changed: mit=%v mitoff=%v ent=%v",
			m.Loaded("tools.mit"), m.Loaded("tools.mitoff"), m.Loaded("ent.corp"))
	}
}

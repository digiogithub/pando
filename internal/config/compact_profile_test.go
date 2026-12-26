package config

import (
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestResolveCompactProfile(t *testing.T) {
	for in, want := range map[string]string{
		"": CompactProfileAuto, "auto": CompactProfileAuto, "bogus": CompactProfileAuto,
		"ON": CompactProfileOn, "true": CompactProfileOn, "off": CompactProfileOff, "disabled": CompactProfileOff,
	} {
		if got := ResolveCompactProfile(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestCompactProfileActiveModes(t *testing.T) {
	small := models.Model{ContextWindow: 8192}
	big := models.Model{ContextWindow: 200_000}
	unknown := models.Model{}
	cases := []struct {
		mode     string
		override int64
		model    models.Model
		want     bool
	}{
		{CompactProfileAuto, 0, small, true},
		{CompactProfileAuto, 0, models.Model{ContextWindow: 32_768}, true},
		{CompactProfileAuto, 0, big, false},
		{CompactProfileAuto, 0, unknown, false},
		{CompactProfileAuto, 16_000, big, true},
		{CompactProfileAuto, 64_000, small, false},
		{CompactProfileOn, 0, big, true},
		{CompactProfileOff, 0, small, false},
	}
	for i, c := range cases {
		if got := compactProfileActive(c.mode, c.override, c.model); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
}

package cmd

import (
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"":    now.AddDate(0, 0, -30),
		"7d":  now.AddDate(0, 0, -7),
		"36h": now.Add(-36 * time.Hour),
	}
	for in, want := range cases {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if got, err := parseSince("2026-12-01", now); err != nil || got.Day() != 1 || got.Month() != 12 {
		t.Errorf("date: %v %v", got, err)
	}
	if _, err := parseSince("yesterday", now); err == nil {
		t.Error("expected error")
	}
}

package page

import "testing"

func TestRuntimeLabel(t *testing.T) {
	cases := []struct{ shown, requested, fallback, want string }{
		{"", "x", "-", "-"},
		{"prov.m", "", "-", "prov.m"},
		{"prov.m", "prov.m", "-", "prov.m"},
		{"prov.m", "m", "-", "prov.m (requested m)"},
	}
	for _, c := range cases {
		if got := runtimeLabel(c.shown, c.requested, c.fallback); got != c.want {
			t.Errorf("runtimeLabel(%q,%q) = %q, want %q", c.shown, c.requested, got, c.want)
		}
	}
}

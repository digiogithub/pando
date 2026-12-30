package config

import "testing"

func TestMCPPermissionsProjectRule(t *testing.T) {
	cases := []struct {
		name            string
		global, project string
		want            string
	}{
		{"project cannot switch default ask to auto", "", `Permissions = "auto"`, "ask-default"},
		{"project cannot loosen deny to ask", `Permissions = "deny"`, `Permissions = "ask"`, "deny"},
		{"project cannot loosen ask to auto", `Permissions = "ask"`, `Permissions = "auto"`, "ask"},
		{"project can tighten auto to deny", `Permissions = "auto"`, `Permissions = "deny"`, "deny"},
		{"project can tighten default to deny", "", `Permissions = "deny"`, "deny"},
		{"global auto stays without project value", `Permissions = "auto"`, "", "auto"},
		{"unknown project value reaches validation", "", `Permissions = "bogus"`, "bogus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateGlobalConfig(t)
			global, project := "", ""
			if tc.global != "" {
				global = "[MCPServer]\n" + tc.global + "\n"
			}
			if tc.project != "" {
				project = "[MCPServer]\n" + tc.project + "\n"
			}
			dir := writeSandboxConfigs(t, global, project)
			loaded, err := Load(dir, false)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			got := loaded.MCPServer.Permissions
			if tc.want == "ask-default" {
				if got != "" && got != "ask" {
					t.Fatalf("Permissions = %q, want the default ask", got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("Permissions = %q, want %q", got, tc.want)
			}
		})
	}
}

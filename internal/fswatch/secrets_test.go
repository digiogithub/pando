package fswatch

import "testing"

func TestIsSecretFile(t *testing.T) {
	for path, want := range map[string]bool{
		".pando.toml":                      true,
		"/home/a/.pando.json":              true,
		"sub/dir/.PANDO.local.yaml":        true,
		"/home/a/.config/pando/config.yml": true,
		".env":                             true,
		"api/.env.production.sh":           true,
		"deploy/secrets.yaml":              true,
		"deploy/secrets.prod.yaml":         true,
		"credentials.json":                 true,

		"config.toml":          false,
		"pando.toml":           false,
		"Cargo.toml":           false,
		"internal/secrets.go":  false,
		"docs/secrets.md":      false,
		".pandoignore":         false,
		"env.py":               false,
		"pando/config/main.go": false,
	} {
		if got := IsSecretFile(path); got != want {
			t.Errorf("IsSecretFile(%q) = %v, want %v", path, got, want)
		}
	}
}

package safefile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWritesDoNotFollowALink(t *testing.T) {
	dir := t.TempDir()
	victim, link := filepath.Join(dir, "victim"), filepath.Join(dir, "link")
	if err := os.WriteFile(victim, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Skip(err)
	}
	if f, err := OpenFile(link, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close()
		t.Error("OpenFile followed the link")
	}
	if err := WriteFile(link, []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "mine" {
		t.Errorf("the other file now has %q", data)
	}
	if data, _ := os.ReadFile(link); string(data) != "new" {
		t.Errorf("content = %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

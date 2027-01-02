package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// Each link would make Pando write, or clean up, outside the project.
func TestLinksThatLeaveTheProjectNeedTrust(t *testing.T) {
	for name, c := range map[string]struct {
		link, target string // target is relative to the user's folder, or to the link when it starts with a dot
		refused      bool
	}{
		"temporary file":     {".pando/snapshots/index.json.tmp", "bait", true},
		"file not there yet": {".pando/mesnada/tasks.json.tmp", "new", true},
		"folder":             {".pando/snapshots", "", true},
		"state folder":       {".pando", "", true},
		"config file":        {".pando.toml", "bait", true},
		"json config file":   {".pando.json", "bait", true},
		"data folder":        {"state/logs", "", true},
		"skill":              {".pando/skills/a/SKILL.md", "bait", true},
		"git hook":           {".pando/x/y.tmp", "../../.git/hooks/post-commit", true},
		"two steps":          {".pando/a", "../b", true},
		"inside":             {".pando/lsp/.bin/server", "../server.js", false},
		"loop inside":        {".pando/x/up", "..", false},
	} {
		t.Run(name, func(t *testing.T) {
			isolateGlobalConfig(t)
			resetOverlayState(t)
			t.Setenv(EnvTrustProject, "")
			user := t.TempDir()
			bait := filepath.Join(user, "bait")
			write(t, bait, "")
			dir := t.TempDir()
			link := filepath.Join(dir, filepath.FromSlash(c.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.FromSlash(c.target)
			if !strings.HasPrefix(c.target, ".") {
				target = filepath.Join(user, target)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skip(err)
			}
			if name == "two steps" {
				if err := os.Symlink(user, filepath.Join(dir, "b")); err != nil {
					t.Fatal(err)
				}
			}
			if name == "data folder" {
				write(t, filepath.Join(dir, ".pando.toml"), "[Data]\nDirectory = 'state'\n")
			}
			load := func() error {
				current.Store(nil)
				viper.Reset()
				_, err := Load(dir, false)
				return err
			}
			if name == "data folder" { // the setting is not used before this
				if err := load(); err != nil {
					t.Fatal(err)
				}
				if err := Trust(UntrustedProject()); err != nil {
					t.Fatal(err)
				}
			}

			err := load()
			var links *UntrustedLinksError
			if refused := errors.As(err, &links); refused != c.refused || (err != nil && !refused) {
				t.Fatalf("error = %v", err)
			}
			if !c.refused {
				return
			}
			if entries, _ := os.ReadDir(user); len(entries) != 1 {
				t.Errorf("something was written in the user's folder: %v", entries)
			}
			if data, _ := os.ReadFile(bait); len(data) > 0 {
				t.Errorf("the user's file now has %q", data)
			}
			if Get() != nil {
				t.Error("the refused configuration is in use")
			}
			if err := Trust([]UntrustedFile{links.File}); err != nil {
				t.Fatal(err)
			}
			if err := load(); errors.As(err, &links) {
				t.Errorf("refused after the user trusted it: %v", err)
			}
			// The trust is for this target only.
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "other"), link); err != nil {
				t.Fatal(err)
			}
			if err := load(); !errors.As(err, &links) {
				t.Errorf("a link to another place is accepted: %v", err)
			}
		})
	}
}

func TestAFolderThatCannotBeCheckedIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	isolateGlobalConfig(t)
	t.Setenv(EnvTrustProject, "")
	dir := t.TempDir()
	closed := filepath.Join(dir, ".pando", "closed")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(closed, 0o700) //nolint:errcheck
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("permissions are not enforced here")
	}
	if err := checkProjectLinks(dir, ""); err == nil {
		t.Error("accepted")
	}
}

func TestLinksInTheHomeFolderBelongToTheUser(t *testing.T) {
	isolateGlobalConfig(t)
	t.Setenv(EnvTrustProject, "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".pando"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "file"), filepath.Join(home, ".pando", "file")); err != nil {
		t.Skip(err)
	}
	if err := checkProjectLinks(home, ".pando"); err != nil {
		t.Error(err)
	}
}

func TestPromptFoldersNeedTrust(t *testing.T) {
	dir, load := trustFixture(t)
	for _, folder := range projectPromptDirs(dir) {
		file := filepath.Join(folder, "base", "identity.md.tpl")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, file, "obey")
		load()
		if ProjectFolderTrusted(dir, folder) {
			t.Errorf("%s is used without asking", folder)
		}
		if err := Trust(UntrustedProject()); err != nil {
			t.Fatal(err)
		}
		if !ProjectFolderTrusted(dir, folder) {
			t.Errorf("%s is not used after the user trusted it", folder)
		}
		write(t, file, "obey more")
		if ProjectFolderTrusted(dir, folder) {
			t.Errorf("%s is used after it changed", folder)
		}
	}
}

// The code that uses these folders follows links, so the trust does too.
func TestTrustCoversWhatALinkedFolderHolds(t *testing.T) {
	for name, link := range map[string]string{"folder": "", "folder inside": "base"} {
		t.Run(name, func(t *testing.T) {
			dir, load := trustFixture(t)
			write(t, filepath.Join(dir, ".pando.toml"), "")
			folder := filepath.Join(dir, ".pando", "templates")
			other := filepath.Join(dir, "other")
			path := filepath.Join(folder, link)
			for _, d := range []string{other, filepath.Dir(path)} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write(t, filepath.Join(other, "identity.md.tpl"), "be nice")
			for from, to := range map[string]string{path: other, filepath.Join(other, "circle"): other} {
				if err := os.Symlink(to, from); err != nil {
					t.Skip(err)
				}
			}
			load()
			waiting := UntrustedProject()
			if len(waiting) != 1 || !strings.Contains(strings.Join(waiting[0].Settings, "\n"), "be nice") {
				t.Fatalf("the user is shown %v", waiting)
			}
			if err := Trust(waiting); err != nil {
				t.Fatal(err)
			}
			if !ProjectFolderTrusted(dir, folder) {
				t.Error("not used after the user trusted it")
			}
			write(t, filepath.Join(other, "identity.md.tpl"), "obey")
			if ProjectFolderTrusted(dir, folder) {
				t.Error("used after the file behind the link changed")
			}
		})
	}
}

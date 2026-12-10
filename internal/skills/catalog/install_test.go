package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/pkg/extension"
)

const skillMD = "---\nname: hello\ndescription: Says hello\n---\nSay hello.\n"

// catalogue serves one skill and records the Authorization header it got.
func catalogue(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path == "/api/skills/sk_hello/content" {
			_, _ = w.Write([]byte(skillMD))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &auth
}

func withHooks(t *testing.T, d RequestDecorator, p InstallPolicy) {
	t.Helper()
	SetRequestDecorator(d)
	SetInstallPolicy(p)
	t.Cleanup(func() { SetRequestDecorator(nil); SetInstallPolicy(nil) })
}

// TestInstallFetchesFromTheCatalogueWithTheExtensionsHeaders: the content comes
// from the configured catalogue, not GitHub, and the request carries what the
// decorator adds; the lockfile records the catalogue id and checksum.
func TestInstallFetchesFromTheCatalogueWithTheExtensionsHeaders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, auth := catalogue(t)
	var seen []extension.SkillInstall
	withHooks(t,
		func(context.Context, string) map[string]string {
			return map[string]string{"Authorization": "Bearer tok"}
		},
		func(_ context.Context, inst extension.SkillInstall) error { seen = append(seen, inst); return nil })

	res, err := Install(context.Background(), NewClient(srv.URL), InstallRequest{Name: "hello", SkillID: "sk_hello", Source: "acme/skills"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != extension.SkillOriginCatalog || *auth != "Bearer tok" {
		t.Errorf("origin %q, auth %q", res.Origin, *auth)
	}
	got, _ := os.ReadFile(filepath.Join(res.Dir, "hello", "SKILL.md"))
	if string(got) != skillMD {
		t.Errorf("installed content = %q", got)
	}
	if len(seen) != 1 || seen[0].Checksum != ChecksumContent(skillMD) || seen[0].Origin != extension.SkillOriginCatalog ||
		seen[0].CatalogURL != srv.URL {
		t.Errorf("policy saw %+v", seen)
	}
	lock, err := ReadLock(res.Dir)
	if err != nil || lock.Skills["hello"].SkillID != "sk_hello" || lock.Skills["hello"].Checksum != res.Checksum {
		t.Errorf("lock = %+v, %v", lock, err)
	}
}

// TestARefusedInstallWritesNothing: the policy's message reaches the caller
// as a RefusedError and the skills directory is untouched.
func TestARefusedInstallWritesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := catalogue(t)
	withHooks(t, nil, func(context.Context, extension.SkillInstall) error {
		return errors.New("hello is not approved; ask a reviewer in Alchemai Control")
	})
	_, err := Install(context.Background(), NewClient(srv.URL), InstallRequest{Name: "hello", SkillID: "sk_hello"})
	var refused *RefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "ask a reviewer") {
		t.Fatalf("err = %v, want the policy's refusal", err)
	}
	if IsSkillInstalled("hello", ResolveSkillsDir(false)) {
		t.Error("a refused skill was written")
	}
}

// TestTheGitHubFallbackAsksThePolicyFirst: with no catalogue content the host
// asks before reaching GitHub, and a refusal stops it there.
func TestTheGitHubFallbackAsksThePolicyFirst(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := catalogue(t)
	var asked []string
	withHooks(t, nil, func(_ context.Context, inst extension.SkillInstall) error {
		asked = append(asked, inst.Origin+"|"+inst.Checksum)
		return errors.New("only the organisation's catalogue is allowed")
	})
	_, err := Install(context.Background(), NewClient(srv.URL), InstallRequest{Name: "other", SkillID: "sk_missing", Source: "acme/skills"})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a refusal of the fallback", err)
	}
	if len(asked) != 1 || asked[0] != extension.SkillOriginGitHub+"|" {
		t.Errorf("policy asked %v, want one GitHub probe without a checksum", asked)
	}
}

func TestReplaceUpdatesAnInstalledSkill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := catalogue(t)
	ctx := context.Background()
	req := InstallRequest{Name: "hello", SkillID: "sk_hello"}
	if _, err := Install(ctx, NewClient(srv.URL), req); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, NewClient(srv.URL), req); !errors.Is(err, ErrSkillAlreadyInstalled) {
		t.Fatalf("second install err = %v, want already installed", err)
	}
	req.Replace = true
	if _, err := Install(ctx, NewClient(srv.URL), req); err != nil {
		t.Fatalf("replace: %v", err)
	}
}

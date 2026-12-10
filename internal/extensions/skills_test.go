package extensions

import (
	"context"
	"errors"
	"testing"

	"github.com/digiogithub/pando/pkg/extension"
)

type skillExt struct {
	id      extension.ID
	headers map[string]string
	refuse  error
	panics  bool
}

func (e *skillExt) ExtensionInfo() extension.Info {
	return extension.Info{ID: e.id, Version: "1.0.0", New: func() extension.Extension { return e }}
}

func (e *skillExt) DecorateSkillCatalogRequest(context.Context, extension.SkillCatalogRequest) (map[string]string, error) {
	if e.panics {
		panic("boom")
	}
	return e.headers, nil
}

func (e *skillExt) CheckSkillInstall(context.Context, extension.SkillInstall) error {
	if e.panics {
		panic("boom")
	}
	return e.refuse
}

func load(t *testing.T, exts ...extension.Extension) *extension.Manager {
	t.Helper()
	reg := extension.NewRegistry()
	for _, e := range exts {
		reg.Register(e)
	}
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Cleanup)
	return mgr
}

func TestSkillHooksAreNilWithoutExtensions(t *testing.T) {
	mgr := load(t)
	if SkillCatalogDecorator(mgr) != nil || SkillInstallPolicy(mgr) != nil {
		t.Fatal("hooks built with no extension implementing them")
	}
}

func TestSkillDecoratorContainsAPanic(t *testing.T) {
	mgr := load(t, &skillExt{id: "a.test", panics: true}, &skillExt{id: "b.test", headers: map[string]string{"X-A": "1"}})
	got := SkillCatalogDecorator(mgr)(context.Background(), "http://c/api/search")
	if got["X-A"] != "1" {
		t.Errorf("headers = %v, want the healthy extension's", got)
	}
}

func TestSkillPolicyRefusesOnErrorAndOnPanic(t *testing.T) {
	ctx := context.Background()
	refusing := load(t, &skillExt{id: "a.test"}, &skillExt{id: "b.test", refuse: errors.New("not approved")})
	if err := SkillInstallPolicy(refusing)(ctx, extension.SkillInstall{Name: "x"}); err == nil || err.Error() != "not approved" {
		t.Errorf("err = %v, want the refusal", err)
	}
	panicking := load(t, &skillExt{id: "c.test", panics: true})
	if err := SkillInstallPolicy(panicking)(ctx, extension.SkillInstall{Name: "x"}); err == nil {
		t.Error("a panicking policy let the installation through")
	}
}

package extensions

import (
	"context"
	"fmt"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/skills/catalog"
	"github.com/digiogithub/pando/pkg/extension"
)

// Host side of the skill catalogue capabilities (CORE-9).
//
// The two hooks fail in opposite directions on purpose. A decorator that
// errors or panics costs only its headers: the catalogue request goes out
// undecorated and the catalogue answers as it would for an anonymous client.
// A policy that panics refuses: the question it answers is whether something
// may be written into the user's skills directory, and an extension that could
// not answer has not said yes.

// SkillCatalogDecorator returns the catalogue header hook for the loaded
// extensions, or nil when none implements the capability.
func SkillCatalogDecorator(mgr *extension.Manager) catalog.RequestDecorator {
	decorators := extension.Capability[extension.SkillCatalogDecorator](mgr)
	if len(decorators) == 0 {
		return nil
	}
	return func(ctx context.Context, url string) map[string]string {
		var out map[string]string
		for _, d := range decorators {
			for name, value := range callSkillDecorator(ctx, d, url) {
				if out == nil {
					out = map[string]string{}
				}
				out[name] = value // later extensions win, as everywhere else
			}
		}
		return out
	}
}

func callSkillDecorator(ctx context.Context, d extension.SkillCatalogDecorator, url string) (headers map[string]string) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Extension call panicked, ignoring its result",
				"extension", ownerName(d.ExtensionInfo().ID), "call", "DecorateSkillCatalogRequest", "panic", r)
			headers = nil
		}
	}()
	got, err := d.DecorateSkillCatalogRequest(ctx, extension.SkillCatalogRequest{URL: url})
	if err != nil {
		logging.Warn("Extension failed to decorate a skill catalogue request, sending it undecorated",
			"extension", ownerName(d.ExtensionInfo().ID), "error", err)
		return nil
	}
	return got
}

// SkillInstallPolicy returns the installation policy of the loaded extensions,
// or nil when none implements the capability. Every policy is consulted; the
// first refusal stands.
func SkillInstallPolicy(mgr *extension.Manager) catalog.InstallPolicy {
	policies := extension.Capability[extension.SkillInstallPolicy](mgr)
	if len(policies) == 0 {
		return nil
	}
	return func(ctx context.Context, inst extension.SkillInstall) error {
		for _, p := range policies {
			if err := callSkillPolicy(ctx, p, inst); err != nil {
				return err
			}
		}
		return nil
	}
}

func callSkillPolicy(ctx context.Context, p extension.SkillInstallPolicy, inst extension.SkillInstall) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Extension call panicked, refusing the skill installation",
				"extension", ownerName(p.ExtensionInfo().ID), "call", "CheckSkillInstall", "panic", r)
			err = fmt.Errorf("the installation policy of %s failed; the skill was not installed",
				ownerName(p.ExtensionInfo().ID))
		}
	}()
	return p.CheckSkillInstall(ctx, inst)
}

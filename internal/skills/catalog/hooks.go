package catalog

import (
	"context"
	"sync"

	"github.com/digiogithub/pando/pkg/extension"
)

// RequestDecorator returns extra headers for one catalogue request.
type RequestDecorator func(ctx context.Context, url string) map[string]string

// InstallPolicy decides one installation; a non-nil error refuses it.
type InstallPolicy func(ctx context.Context, inst extension.SkillInstall) error

var hooks struct {
	mu       sync.RWMutex
	decorate RequestDecorator
	policy   InstallPolicy
}

// SetRequestDecorator installs the catalogue header hook. Nil removes it.
func SetRequestDecorator(fn RequestDecorator) {
	hooks.mu.Lock()
	hooks.decorate = fn
	hooks.mu.Unlock()
}

// SetInstallPolicy installs the installation policy hook. Nil removes it.
func SetInstallPolicy(fn InstallPolicy) {
	hooks.mu.Lock()
	hooks.policy = fn
	hooks.mu.Unlock()
}

func decorator() RequestDecorator {
	hooks.mu.RLock()
	defer hooks.mu.RUnlock()
	return hooks.decorate
}

func checkPolicy(ctx context.Context, inst extension.SkillInstall) error {
	hooks.mu.RLock()
	fn := hooks.policy
	hooks.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, inst)
}

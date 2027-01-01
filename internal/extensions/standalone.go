package extensions

import (
	"context"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/logging"
)

// LoadStandalone loads the compiled-in extensions in a process that calls model
// providers without building an app, such as `pando llm-proxy`. Without it such
// a process would ignore the configuration overlay, the start-up gate and the
// request headers an extension imposes on every other surface.
//
// Call it after config.Load and before the first outbound request, and re-read
// config.Get() afterwards: an overlay replaces the global configuration. A
// broken extension is reported and never prevents start-up. stop ends the
// extensions. In a build with none it does nothing.
func LoadStandalone(ctx context.Context) (stop func()) {
	return loadStandalone(ctx, Options{})
}

func loadStandalone(ctx context.Context, opts Options) (stop func()) {
	opts.Config = config.Get()
	opts.Manager = LoadConfigPhase(ctx, opts)
	opts.Config = config.Get()
	mgr := Load(ctx, opts)
	if err := mgr.Start(ctx); err != nil {
		logging.Warn("Some extensions failed to start", "error", err)
	}
	provider.SetRequestDecorator(ProviderRequestDecorator(mgr))
	provider.SetGate(GateCheck)
	return func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := mgr.Stop(stopCtx); err != nil {
			logging.Warn("Some extensions failed to stop", "error", err)
		}
		mgr.Cleanup()
	}
}

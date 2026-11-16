package config

import (
	"strings"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
)

// Local model runtimes under an overlay that owns the provider list (CORE-17).
//
// A managed install decides which models a device may run: the overlay pushes
// the only provider accounts, and every model must come through them. Three
// paths would let a local runtime past that decision without an account:
// auto-detection of an Ollama or llama.cpp server on its default port, a local
// endpoint declared in the environment (LOCAL_ENDPOINT), and the on-disk model
// cache, which restores the models of a previous session. When an overlay owns
// the provider list these paths are closed: nothing is detected, and every
// model of a local runtime type is forgotten at load.

// localRuntimeTypes are the provider types that run on the device itself.
var localRuntimeTypes = []models.ModelProvider{
	models.ProviderOllama,
	models.ProviderLlamaCpp,
	models.ProviderLocal,
}

// IsLocalRuntimeType reports whether a provider type runs on the device itself
// (Ollama, llama.cpp, a LOCAL_ENDPOINT server).
func IsLocalRuntimeType(p models.ModelProvider) bool {
	for _, t := range localRuntimeTypes {
		if p == t {
			return true
		}
	}
	return false
}

// LocalRuntimesOwnedByOverlay reports whether a registered overlay owns the
// provider list: it declares the legacy providers map or the provider accounts
// list authoritative. Under such an overlay no local runtime is used, whether
// it was declared by the file, the environment, or found on the device.
func LocalRuntimesOwnedByOverlay() bool {
	return isAuthoritativePath("providers") || isAuthoritativePath("providerAccounts")
}

// isAuthoritativePath reports whether the last overlay load declared exactly
// path authoritative. Keys compare without case, as the loader does.
func isAuthoritativePath(path string) bool {
	overlayMu.RLock()
	defer overlayMu.RUnlock()
	for _, sub := range authoritative {
		if strings.EqualFold(sub.Path, path) {
			return true
		}
	}
	return false
}

// forgetLocalRuntimeModels removes every registered model of a local runtime
// type, whatever restored or registered it. Logged by provider type only.
func forgetLocalRuntimeModels() {
	models.ForgetModelsOfProviders(localRuntimeTypes...)
	logging.Debug("Local model runtimes are not allowed by the configuration owner; local models forgotten")
}

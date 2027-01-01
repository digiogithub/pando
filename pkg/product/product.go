// Package product holds the identity of the product a binary is built as.
//
// The core derives every configuration and data location from that identity:
// the config file names (.<name>.toml, .<name>.json), the project state folder
// (.<name>/), the user state folder (~/.<name>/) and the user config folder
// ($XDG_CONFIG_HOME/<name> or ~/.config/<name>). A plain build registers
// nothing and runs as "pando", exactly as before this package existed.
//
// A composed build that ships as a different product registers its identity
// from an init() function, so two products on the same machine never read or
// write each other's files:
//
//	func init() {
//		product.Register(product.Identity{Name: "acme", DisplayName: "Acme"})
//	}
//
// The package depends on the standard library only, like pkg/extension.
package product

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

// DefaultName is the product name used when no identity is registered.
const DefaultName = "pando"

// DefaultDisplayName is the human product name used when no identity is
// registered.
const DefaultDisplayName = "Pando"

// Identity describes the product a binary is built as.
type Identity struct {
	// Name is the machine name every location is derived from. It must be
	// lowercase ASCII letters, digits, '-' or '_', starting with a letter.
	Name string
	// DisplayName is the human product name. Empty means Name.
	DisplayName string
	// UpdateMessage tells the user how this product is updated. The update
	// command prints it, because a product never updates itself from Pando's
	// releases: that would replace it with plain Pando. Empty means a generic
	// text.
	UpdateMessage string
	// Adopt, when set, lets the product import a layout it used before (for
	// example the default Pando one) before the core reads anything. The core
	// calls Adopt("") once before it loads the user-level configuration and
	// Adopt(workingDir) once per working directory before project config
	// discovery. Adopt must not fail the start: it should log problems and
	// return. A panic inside it is recovered and logged.
	Adopt func(workingDir string)
}

var (
	mu         sync.RWMutex
	registered *Identity

	adoptMu   sync.Mutex
	adoptDone = map[string]bool{}
)

// Register sets the product identity. Call it from an init() function, before
// the core loads any configuration.
//
// Registering the same Name again is a no-op, so several packages of one
// product may each register it. Registering a different Name panics: a binary
// is one product, and two identities would silently split its files. An
// invalid Name panics too.
func Register(id Identity) {
	if err := validateName(id.Name); err != nil {
		panic(fmt.Sprintf("product: invalid identity: %v", err))
	}
	mu.Lock()
	defer mu.Unlock()
	if registered != nil {
		if registered.Name == id.Name {
			return
		}
		panic(fmt.Sprintf("product: identity %q already registered, cannot register %q", registered.Name, id.Name))
	}
	cp := id
	registered = &cp
}

// SetForTesting replaces the registered identity (an Identity with an empty
// Name restores the default) and clears the record of Adopt calls.
// It returns a function that restores the previous state. It is meant for
// tests only and is not safe to call while the core is running.
func SetForTesting(id Identity) (restore func()) {
	mu.Lock()
	prev := registered
	if id.Name == "" {
		registered = nil
	} else {
		if err := validateName(id.Name); err != nil {
			mu.Unlock()
			panic(fmt.Sprintf("product: invalid identity: %v", err))
		}
		cp := id
		registered = &cp
	}
	mu.Unlock()
	resetAdopt()
	return func() {
		mu.Lock()
		registered = prev
		mu.Unlock()
		resetAdopt()
	}
}

// Name returns the product name: the registered one, or "pando".
func Name() string {
	mu.RLock()
	defer mu.RUnlock()
	if registered == nil {
		return DefaultName
	}
	return registered.Name
}

// DisplayName returns the human product name: the registered one (or its
// Name when DisplayName is empty), or "Pando".
func DisplayName() string {
	mu.RLock()
	defer mu.RUnlock()
	switch {
	case registered == nil:
		return DefaultDisplayName
	case registered.DisplayName != "":
		return registered.DisplayName
	default:
		return registered.Name
	}
}

// UpdateMessage returns why this binary does not update itself from Pando's
// releases and how it is updated, or "" when it does: plain Pando.
func UpdateMessage() string {
	mu.RLock()
	defer mu.RUnlock()
	switch {
	case registered == nil:
		return ""
	case registered.UpdateMessage != "":
		return registered.UpdateMessage
	default:
		name := registered.DisplayName
		if name == "" {
			name = registered.Name
		}
		return name + " is not updated from Pando releases. Install the new version the way you installed this one."
	}
}

// IsDefault reports whether no identity is registered, i.e. the binary runs
// as plain Pando.
func IsDefault() bool {
	mu.RLock()
	defer mu.RUnlock()
	return registered == nil
}

// DirName is the name of the project and user state folder: "." + Name()
// (".pando" by default).
func DirName() string { return "." + Name() }

// ConfigFileName is the config file name for ext ("toml" or "json"):
// "." + Name() + "." + ext (".pando.toml" by default).
func ConfigFileName(ext string) string { return "." + Name() + "." + ext }

// IgnoreFileName is the name of the product's own ignore file, read in every
// directory next to .gitignore: "." + Name() + "ignore" (".pandoignore" by
// default).
func IgnoreFileName() string { return "." + Name() + "ignore" }

// EnvPrefix is the prefix of the environment variables that override
// configuration keys. It stays "PANDO" for every identity: the variables are
// part of the core's interface, and scripts that set them keep working in a
// composed build.
func EnvPrefix() string { return "PANDO" }

// Adopt runs the registered identity's Adopt callback for workingDir, at most
// once per workingDir for the life of the process. An empty workingDir is the
// user level. It does nothing when no identity (or no callback) is
// registered, and it never panics.
func Adopt(workingDir string) {
	mu.RLock()
	var fn func(string)
	var name string
	if registered != nil {
		fn = registered.Adopt
		name = registered.Name
	}
	mu.RUnlock()
	if fn == nil {
		return
	}

	adoptMu.Lock()
	if adoptDone[workingDir] {
		adoptMu.Unlock()
		return
	}
	adoptDone[workingDir] = true
	adoptMu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			slog.Warn("product: Adopt panicked; starting without the import",
				"product", name, "working_dir", workingDir, "panic", r)
		}
	}()
	fn(workingDir)
}

func resetAdopt() {
	adoptMu.Lock()
	adoptDone = map[string]bool{}
	adoptMu.Unlock()
}

func validateName(name string) error {
	if name == "" {
		return fmt.Errorf("empty name")
	}
	if c := name[0]; c < 'a' || c > 'z' {
		return fmt.Errorf("name %q must start with a lowercase letter", name)
	}
	if i := strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}); i >= 0 {
		return fmt.Errorf("name %q has invalid character %q", name, name[i])
	}
	return nil
}

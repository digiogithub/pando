package product

import (
	"sync"
	"testing"
)

func TestDefaultIdentityIsPando(t *testing.T) {
	restore := SetForTesting(Identity{})
	defer restore()

	if Name() != "pando" || DisplayName() != "Pando" || !IsDefault() {
		t.Fatalf("default identity = %q/%q default=%v", Name(), DisplayName(), IsDefault())
	}
	if DirName() != ".pando" || ConfigFileName("toml") != ".pando.toml" || ConfigFileName("json") != ".pando.json" {
		t.Fatalf("default locations = %s %s %s", DirName(), ConfigFileName("toml"), ConfigFileName("json"))
	}
	if EnvPrefix() != "PANDO" {
		t.Fatalf("EnvPrefix = %q", EnvPrefix())
	}
	Adopt("") // no callback registered: must be a no-op
}

func TestRegisteredIdentityDrivesLocations(t *testing.T) {
	restore := SetForTesting(Identity{})
	defer restore()

	Register(Identity{Name: "acme-agent", DisplayName: "Acme Agent"})
	if Name() != "acme-agent" || DisplayName() != "Acme Agent" || IsDefault() {
		t.Fatalf("identity = %q/%q default=%v", Name(), DisplayName(), IsDefault())
	}
	if DirName() != ".acme-agent" || ConfigFileName("toml") != ".acme-agent.toml" {
		t.Fatalf("locations = %s %s", DirName(), ConfigFileName("toml"))
	}
	if EnvPrefix() != "PANDO" {
		t.Fatalf("EnvPrefix must stay PANDO, got %q", EnvPrefix())
	}
	if IgnoreFileName() != ".acme-agentignore" {
		t.Fatalf("IgnoreFileName = %q", IgnoreFileName())
	}
}

func TestDefaultIgnoreFileName(t *testing.T) {
	restore := SetForTesting(Identity{})
	defer restore()
	if got := IgnoreFileName(); got != ".pandoignore" {
		t.Fatalf("IgnoreFileName = %q, want .pandoignore", got)
	}
}

func TestDisplayNameFallsBackToName(t *testing.T) {
	restore := SetForTesting(Identity{Name: "acme"})
	defer restore()
	if DisplayName() != "acme" {
		t.Fatalf("DisplayName = %q", DisplayName())
	}
}

func TestRegisterSameNameIsNoOp(t *testing.T) {
	restore := SetForTesting(Identity{})
	defer restore()

	Register(Identity{Name: "acme", DisplayName: "First"})
	Register(Identity{Name: "acme", DisplayName: "Second"})
	if DisplayName() != "First" {
		t.Fatalf("DisplayName = %q, want the first registration", DisplayName())
	}
}

func TestRegisterDifferentNamePanics(t *testing.T) {
	restore := SetForTesting(Identity{})
	defer restore()

	Register(Identity{Name: "acme"})
	defer func() {
		if recover() == nil {
			t.Fatal("second identity did not panic")
		}
		if Name() != "acme" {
			t.Fatalf("Name = %q after the rejected registration", Name())
		}
	}()
	Register(Identity{Name: "other"})
}

func TestRegisterRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"", "Acme", "1acme", "ac me", "acme/x", "../x", "acme.x"} {
		t.Run(name, func(t *testing.T) {
			restore := SetForTesting(Identity{})
			defer restore()
			defer func() {
				if recover() == nil {
					t.Fatalf("Register(%q) did not panic", name)
				}
				if !IsDefault() {
					t.Fatalf("invalid identity %q was registered", name)
				}
			}()
			Register(Identity{Name: name})
		})
	}
}

func TestAdoptRunsOncePerDirectoryAndRecovers(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	restore := SetForTesting(Identity{Name: "acme", Adopt: func(dir string) {
		mu.Lock()
		calls[dir]++
		mu.Unlock()
		if dir == "/boom" {
			panic("import failed")
		}
	}})
	defer restore()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Adopt("")
			Adopt("/work")
		}()
	}
	wg.Wait()
	Adopt("/boom") // must not propagate the panic
	Adopt("/boom")

	if calls[""] != 1 || calls["/work"] != 1 || calls["/boom"] != 1 {
		t.Fatalf("Adopt calls = %v, want one per directory", calls)
	}
}

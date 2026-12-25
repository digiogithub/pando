package agentd

import "testing"

func TestNativeToolForAndCoveredMCPTools(t *testing.T) {
	if native, ok := NativeToolFor("agentd_send"); !ok || native != "send_message" {
		t.Fatalf("NativeToolFor(agentd_send) = %q, %v", native, ok)
	}
	if _, ok := NativeToolFor("agentd_claim"); ok {
		t.Fatal("agentd_claim has no native equivalent")
	}
	names := CoveredMCPTools()
	if len(names) != 8 {
		t.Fatalf("CoveredMCPTools() = %v, want 8 names", names)
	}
	for i, name := range names {
		if !CoveredByNative(name) || (i > 0 && names[i-1] >= name) {
			t.Fatalf("CoveredMCPTools() not sorted or not covered: %v", names)
		}
	}
}

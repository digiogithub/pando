package tools

import (
	"strings"
	"testing"
)

func TestMesnadaDescriptionsStateWhenDelegationPays(t *testing.T) {
	for name, desc := range map[string]string{
		"spawn": (&MesnadaSpawnTool{}).Info().Description,
		"swarm": (&MesnadaSwarmTool{}).Info().Description,
	} {
		if !strings.Contains(desc, "1.5x") && name == "spawn" {
			t.Errorf("%s: cost not stated: %s", name, desc)
		}
		if !strings.Contains(desc, "re-reading context") && !strings.Contains(desc, "re-reads") {
			t.Errorf("%s: cost of re-reading context missing", name)
		}
		for _, banned := range []string{"PREFER", "MUST", "IMPORTANT", "ALWAYS", "NEVER", "CRITICAL", "VERIFIER", "SYNTHESIZER"} {
			if strings.Contains(desc, banned) {
				t.Errorf("%s: booster %q present", name, banned)
			}
		}
	}
}

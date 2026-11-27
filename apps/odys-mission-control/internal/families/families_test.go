package families

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestActuatorParityWithFactoryCode reads the supervisor's ACTUATOR map
// (read-only) and requires the ODYS table to equal it exactly.
func TestActuatorParityWithFactoryCode(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "ops", "factory", "supervisor", "arena_factory.py")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	line := regexp.MustCompile(`(?m)^ACTUATOR = \{([^}]*)\}`).FindSubmatch(b)
	if line == nil {
		t.Fatal("ACTUATOR map not found in arena_factory.py")
	}
	pairs := regexp.MustCompile(`'(F0[0-9])': '([A-Z-]+)'`).FindAllSubmatch(line[1], -1)
	got := map[string]string{}
	for _, p := range pairs {
		got[string(p[1])] = string(p[2])
	}
	if len(got) != len(All) {
		t.Fatalf("factory maps %d families, ODYS has %d", len(got), len(All))
	}
	for _, f := range All {
		if got[f.Code] != f.ActuatorID {
			t.Errorf("%s: factory %q, ODYS %q", f.Code, got[f.Code], f.ActuatorID)
		}
	}
}

// TestF03IsErrorRate pins the documented-label defect (A-10).
func TestF03IsErrorRate(t *testing.T) {
	f, ok := ByCode("F03")
	if !ok || f.ActuatorID != "F-ERROR-RATE" || f.Label != "Error rate" {
		t.Fatalf("F03 = %+v", f)
	}
}

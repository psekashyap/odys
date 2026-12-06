package families

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestActuatorParityWithFactoryCode reads the factory's FAMILIES table
// (factory/families.py, read-only) and requires the ODYS table to equal it exactly.
func TestActuatorParityWithFactoryCode(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "factory", "families.py")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	pairs := regexp.MustCompile(`(?m)^    '(F0[0-9])': \{'name': '[A-Z_]+', 'actuator': '([A-Z-]+)'`).FindAllSubmatch(b, -1)
	if len(pairs) == 0 {
		t.Fatal("FAMILIES table not found in families.py")
	}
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

package production

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The UNSIGNED revision-3 proposal for kind-arena-day9 is not an authority:
// it does not decode (its notice is not an authority field), it is not
// embedded, and even with the notice removed its slot budget is unset (no
// live use) and it admits exactly the revision-2 families.
func TestPilotRevision3ProposalIsNotLiveUsable(t *testing.T) {
	p := filepath.Join("..", "..", "..", "..", "docs", "day9", "nf", "D9_NINE_FAMILY_AUTHORITY_REV3.PROPOSED.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("proposal: %v", err)
	}
	if _, err := DecodePilot(raw, EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
		t.Fatalf("the UNSIGNED proposal decoded as an authority: %v", err)
	}
	if !strings.Contains(string(raw), "UNSIGNED") || !strings.Contains(string(raw), "PROPOSED") {
		t.Fatal("the proposal does not say UNSIGNED/PROPOSED")
	}
	entries, _ := sealedFS.ReadDir("configs")
	for _, e := range entries {
		b, _ := sealedFS.ReadFile("configs/" + e.Name())
		if strings.Contains(e.Name(), "REV3") || strings.Contains(string(b), "kind-arena-day9") {
			t.Fatalf("the proposal is embedded as %s", e.Name())
		}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		if strings.HasPrefix(k, "_") {
			delete(m, k)
		}
	}
	stripped, _ := json.Marshal(m)
	s, err := DecodePilot(stripped, EmbeddedNovelty)
	if err != nil {
		t.Fatalf("the proposal is not a well-formed revision-3 authority once signed: %v", err)
	}
	a := s.Authority
	c := a.Cohort
	if a.AuthorityRevision != PilotAuthorityRevisionCasePartitioned || c.KubeContext != "kind-arena-day9" || c.KubeSystemUID != "5e5e0004-0000-4000-8000-5e5e00000004" ||
		!reflect.DeepEqual(c.Nodes, []string{"arena-day9-control-plane", "arena-day9-worker", "arena-day9-worker2"}) || c.HostCPUs != 16 {
		t.Fatalf("proposal cohort %+v", c)
	}
	if a.SlotBudget.Set() || a.SlotBudget.Status != SlotBudgetUnset {
		t.Fatalf("the proposal carries a slot budget %+v", a.SlotBudget)
	}
	var admitted []string
	for _, x := range a.Actuators {
		if x.PilotAdmitted {
			admitted = append(admitted, x.Family)
		}
	}
	if !reflect.DeepEqual(admitted, []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "REDIS_SLOW"}) {
		t.Fatalf("proposal admits %v", admitted)
	}
}

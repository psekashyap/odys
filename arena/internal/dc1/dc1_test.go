package dc1

import (
	"errors"
	"fmt"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func slots() map[string]config.SlotGroundTruth {
	return map[string]config.SlotGroundTruth{
		"svc-000": {Calls: map[string]string{"c0": "svc-001"}, Routes: map[string][]string{"r0": {"svc-002"}}},
		"svc-001": {Calls: map[string]string{"c0": "svc-002"}},
		"svc-002": {},
		"svc-009": {Calls: map[string]string{"c0": "svc-002"}},
	}
}

// The declared entry services (world.json entry_services) are recorded
// sorted with WORLD_DECLARED; a structural entry is refused as a member
// even when the declared list omits it; route slots are never callers.
func TestDeclaredEntryServices(t *testing.T) {
	p, err := ProveDependent(slots(), "svc-001", "svc-002", []string{"svc-009", "svc-000"}, map[string]map[string]bool{"svc-001": {"c0": true}})
	if err != nil {
		t.Fatal(err)
	}
	if p.EntryBasis != EntryBasisDeclared || fmt.Sprint(p.EntryServices) != "[svc-000 svc-009]" || p.RequiredBasis != RequiredBasisConfig ||
		fmt.Sprint(p.RequiredEdgeSlots) != "[c0]" {
		t.Fatalf("entry %v %s", p.EntryServices, p.EntryBasis)
	}
	if fmt.Sprint(p.YCallers) != "[{svc-001 c0} {svc-009 c0}]" {
		t.Fatalf("route slot counted as a caller: %v", p.YCallers)
	}
	s, err := ProveDependent(slots(), "svc-001", "svc-002", nil, nil)
	if err != nil || s.EntryBasis != EntryBasisStructural || fmt.Sprint(s.EntryServices) != "[svc-000 svc-009]" {
		t.Fatalf("structural %+v %v", s, err)
	}
	if _, err := ProveDependent(slots(), "svc-001", "svc-002", []string{"svc-001"}, nil); !errors.Is(err, ErrUnproven) {
		t.Fatalf("declared entry member: %v", err)
	}
	if _, err := ProveDependent(slots(), "svc-009", "svc-002", []string{"svc-000"}, nil); !errors.Is(err, ErrUnproven) {
		t.Fatalf("structural entry member: %v", err)
	}
	// The required clause: an optional (non-required) X->Y call is refused,
	// fail closed also when the map is empty.
	for name, req := range map[string]map[string]map[string]bool{"optional": {"svc-001": {"c0": false}}, "empty": {}} {
		if _, err := ProveDependent(slots(), "svc-001", "svc-002", nil, req); !errors.Is(err, ErrUnproven) {
			t.Fatalf("%s X->Y call accepted: %v", name, err)
		}
	}
}

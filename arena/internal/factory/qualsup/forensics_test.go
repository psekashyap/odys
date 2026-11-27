package qualsup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The root-cause engine on recorded `kubectl get -o json` shapes: every
// cause is backed by evidence; nothing matching is UNKNOWN, never a guess.
func TestRootCauseFromNamespaceEvidence(t *testing.T) {
	ns := func(phase string, deleting bool, fin ...string) []byte {
		del := ""
		if deleting {
			del = `"deletionTimestamp":"2026-10-17T00:00:00Z",`
		}
		f := `"` + strings.Join(fin, `","`) + `"`
		if len(fin) == 0 {
			f = ""
		}

		return []byte(`{"metadata":{"name":"arena-ep-x",` + del + `"finalizers":[]},"spec":{"finalizers":[` + f + `]},"status":{"phase":"` + phase + `","conditions":[{"type":"NamespaceContentRemaining","status":"True","message":"Some resources are remaining"}]}}`)
	}
	pvc := []byte(`{"items":[{"kind":"PersistentVolumeClaim","metadata":{"name":"data-pg-0","finalizers":["kubernetes.io/pvc-protection"]}}]}`)
	pod := []byte(`{"items":[{"kind":"Pod","metadata":{"name":"svc-001-abc","deletionTimestamp":"2026-10-17T00:00:00Z"}}]}`)
	forbidden := []byte(`{"items":[{"reason":"FailedDelete","message":"pods is forbidden: User cannot delete"}]}`)
	evicted := []byte(`{"items":[{"reason":"Evicted","message":"The node was low on resource: ephemeral-storage"}]}`)
	for name, c := range map[string]struct {
		ev     NamespaceEvidence
		faults []FaultRecord
		want   string
	}{
		"absent":              {ParseNamespaceEvidence("arena-ep-x", nil, nil, nil), nil, CauseClean},
		"active":              {ParseNamespaceEvidence("arena-ep-x", ns("Active", false), nil, nil), nil, CauseActiveNotTornDown},
		"pvc protection":      {ParseNamespaceEvidence("arena-ep-x", ns("Terminating", true, "kubernetes"), pvc, nil), nil, CauseTerminatingPVCFinalizer},
		"pod stuck":           {ParseNamespaceEvidence("arena-ep-x", ns("Terminating", true, "kubernetes"), pod, nil), nil, CauseTerminatingPodStuck},
		"namespace finalizer": {ParseNamespaceEvidence("arena-ep-x", ns("Terminating", true, "kubernetes"), []byte(`{"items":[]}`), nil), nil, CauseTerminatingFinalizer},
		"rbac":                {ParseNamespaceEvidence("arena-ep-x", ns("Terminating", true, "kubernetes"), pod, forbidden), nil, CauseTerminatingPodStuck + "+" + CauseRBACForbidden},
		"resources":           {ParseNamespaceEvidence("arena-ep-x", ns("Terminating", true, "kubernetes"), pod, evicted), nil, CauseTerminatingPodStuck + "+" + CauseResourceExhaustion},
		"fault left":          {ParseNamespaceEvidence("arena-ep-x", nil, nil, nil), []FaultRecord{{Path: "j.json", Actuator: "F-REDIS-LATENCY"}}, CauseFaultNotRemoved},
		"unknown":             {NamespaceEvidence{Namespace: "arena-ep-x", Exists: true, Terminating: true}, nil, CauseUnknown},
		"collection failed":   {NamespaceEvidence{Namespace: "arena-ep-x", Errors: []string{"connection refused"}}, nil, CauseCollectionFailed},
	} {
		t.Run(name, func(t *testing.T) {
			got, why := RootCause(c.ev, c.faults)
			if got != c.want || len(why) == 0 {
				t.Fatalf("cause %q (%v), want %q", got, why, c.want)
			}
		})
	}
}

func TestFaultJournalAndCaseNamespaces(t *testing.T) {
	root := t.TempDir()
	j := filepath.Join(root, "episodes", "P000002", "run", "journal", "ep-1")
	_ = os.MkdirAll(j, 0o700)
	_ = os.WriteFile(filepath.Join(j, "a.json"), []byte(`{"fault_id":"F-SERVICE-LATENCY","applied_at":"x","removed_at":"y"}`), 0o600)
	_ = os.WriteFile(filepath.Join(j, "b.json"), []byte(`{"fault_id":"F-REDIS-LATENCY","applied_at":"x"}`), 0o600)
	fs := FaultJournal(root)
	if len(fs) != 2 || !fs[0].Removed || fs[1].Removed || fs[1].Actuator != "F-REDIS-LATENCY" {
		t.Fatalf("journal %+v", fs)
	}
	for _, p := range []string{"episodes/P000002/config", "episodes/P000002/gate-a/config"} {
		_ = os.MkdirAll(filepath.Join(root, p), 0o700)
	}
	_ = os.WriteFile(filepath.Join(root, "episodes/P000002/config/RUNNER.json"), []byte(`{"namespace":"arena-ep-b"}`), 0o600)
	_ = os.WriteFile(filepath.Join(root, "episodes/P000002/gate-a/config/RUNNER.json"), []byte(`{"namespace":"arena-ep-a"}`), 0o600)
	if ns := CaseNamespaces(root); strings.Join(ns, ",") != "arena-ep-a,arena-ep-b" {
		t.Fatalf("namespaces %v", ns)
	}
}

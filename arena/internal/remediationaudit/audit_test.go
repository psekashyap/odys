package remediationaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const ns = "arena-ep-0123456789abcdef0123"

var t0 = time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC)

// write records one decision the way connector/executor.py InterventionAudit
// does, and returns the sha256 of the pre-intervention bytes.
func write(t *testing.T, root, decision string, op map[string]any, recordedAt time.Time, outcome string) string {
	t.Helper()
	d := filepath.Join(root, decision)
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	pre, _ := json.MarshalIndent(map[string]any{"schema": PreSchema, "decision_id": decision, "op": op,
		"target": map[string]any{"namespace": op["namespace"]}, "authority": map[string]any{"tier": "LOW"},
		"recorded_at": recordedAt.UTC().Format("2006-01-02T15:04:05Z")}, "", " ")
	pre = append(pre, '\n')
	if err := os.WriteFile(filepath.Join(d, PreFile), pre, 0o444); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pre)
	sha := hex.EncodeToString(sum[:])
	if outcome != "" {
		out, _ := json.Marshal(map[string]any{"schema": OutcomeSchema, "decision_id": decision, "outcome": outcome,
			"pre_intervention_sha256": sha, "started_at": recordedAt.UTC().Format(time.RFC3339), "finished_at": recordedAt.Add(time.Second).UTC().Format(time.RFC3339)})
		if err := os.WriteFile(filepath.Join(d, OutcomeFile), out, 0o444); err != nil {
			t.Fatal(err)
		}
	}

	return sha
}

func restart(name string) map[string]any {
	return map[string]any{"op": "rollout_restart", "namespace": ns, "kind": "deployment", "name": name}
}

func TestReplacedByRemediationRule(t *testing.T) {
	cart := Target{Namespace: ns, Workload: "svc-cart"}
	cases := []struct {
		name    string
		op      map[string]any
		at      time.Duration // recorded_at relative to t0
		outcome string
		target  Target
		want    bool
	}{
		{"restart, no outcome yet", restart("svc-cart"), 0, "", cart, true},
		{"restart succeeded", restart("svc-cart"), 0, "SUCCEEDED", cart, true},
		{"restart failed still ran", restart("svc-cart"), 0, "FAILED", cart, true},
		{"restart interrupted", restart("svc-cart"), 0, "INTERRUPTED", cart, true},
		{"undo", map[string]any{"op": "rollout_undo", "namespace": ns, "name": "svc-cart"}, 0, "SUCCEEDED", cart, true},
		{"scale", map[string]any{"op": "scale", "namespace": ns, "name": "svc-cart", "replicas": 2, "current_replicas": 1}, 0, "SUCCEEDED", cart, true},
		{"refused", restart("svc-cart"), 0, "REFUSED", cart, false},
		{"no action (STOP)", restart("svc-cart"), 0, "NO_ACTION", cart, false},
		{"recorded after T", restart("svc-cart"), time.Second, "SUCCEEDED", cart, false},
		{"other workload", restart("svc-front"), 0, "SUCCEEDED", cart, false},
		{"other namespace", map[string]any{"op": "rollout_restart", "namespace": "arena-ep-other", "name": "svc-cart"}, 0, "SUCCEEDED", cart, false},
		{"op outside the rule", map[string]any{"op": "annotate", "namespace": ns, "name": "svc-cart", "key": "k"}, 0, "SUCCEEDED", cart, false},
		{"escalate", map[string]any{"op": "escalate", "namespace": ns, "name": "svc-cart"}, 0, "SUCCEEDED", cart, false},
		{"pg_terminate on a workload fault", map[string]any{"op": "pg_terminate", "namespace": ns, "dependency": "postgres"}, 0, "SUCCEEDED", cart, false},
		{"pg_terminate, world postgres", map[string]any{"op": "pg_terminate", "namespace": ns, "dependency": "postgres"}, 0, "SUCCEEDED",
			Target{Namespace: ns, Workload: "ds-pg-0", Postgres: true}, true},
		{"pg_terminate, named datastore", map[string]any{"op": "pg_terminate", "namespace": ns, "dependency": "ds-pg-0"}, 0, "SUCCEEDED",
			Target{Namespace: ns, Workload: "ds-pg-0", Postgres: true}, true},
		{"pg_terminate, another dependency", map[string]any{"op": "pg_terminate", "namespace": ns, "dependency": "ds-redis"}, 0, "SUCCEEDED",
			Target{Namespace: ns, Workload: "ds-pg-0", Postgres: true}, false},
		{"restart of the postgres workload", restart("ds-pg-0"), 0, "SUCCEEDED", Target{Namespace: ns, Workload: "ds-pg-0", Postgres: true}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			sha := write(t, root, "dec-1", c.op, t0.Add(c.at), c.outcome)
			got, ok := Audit{Dir: root}.Attribute(c.target, t0)
			if ok != c.want {
				t.Fatalf("attributed %v, want %v", ok, c.want)
			}
			if ok && (got.DecisionID != "dec-1" || got.PreInterventionSHA256 != sha || !got.At.Equal(t0) || got.Validate() != nil) {
				t.Fatalf("attribution %+v", got)
			}
		})
	}
}

func TestAbsentOrUnreadableAuditAttributesNothing(t *testing.T) {
	target := Target{Namespace: ns, Workload: "svc-cart"}
	for name, dir := range map[string]string{"empty": "", "relative": "audit", "missing": filepath.Join(t.TempDir(), "none")} {
		if _, ok := (Audit{Dir: dir}).Attribute(target, t0); ok {
			t.Fatalf("%s audit attributed", name)
		}
	}
	root := t.TempDir()
	// malformed and foreign records are skipped, never fatal
	for name, body := range map[string]string{"bad-json": "{", "bad-schema": `{"schema":"x","decision_id":"d","op":{"op":"rollout_restart","namespace":"` + ns + `","name":"svc-cart"},"recorded_at":"2026-12-07T05:00:00Z"}`,
		"bad-time": `{"schema":"` + PreSchema + `","decision_id":"d","op":{"op":"rollout_restart","namespace":"` + ns + `","name":"svc-cart"},"recorded_at":"yesterday"}`} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, PreFile), []byte(body), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(root, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, ok := (Audit{Dir: root}).Attribute(target, t0); ok {
		t.Fatal("a malformed record attributed")
	}
	// the one good record still counts
	write(t, root, "dec-good", restart("svc-cart"), t0, "")
	if m, ok := (Audit{Dir: root}).Attribute(target, t0); !ok || m.DecisionID != "dec-good" {
		t.Fatalf("good record %+v %v", m, ok)
	}
}

// An outcome bound to another pre-intervention record is not this one's:
// the pre record then counts as having no outcome.
func TestOutcomeOfAnotherPreRecordIsIgnored(t *testing.T) {
	root := t.TempDir()
	write(t, root, "dec-1", restart("svc-cart"), t0, "")
	out, _ := json.Marshal(map[string]any{"schema": OutcomeSchema, "decision_id": "dec-1", "outcome": "REFUSED", "pre_intervention_sha256": "00"})
	if err := os.WriteFile(filepath.Join(root, "dec-1", OutcomeFile), out, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, ok := (Audit{Dir: root}).Attribute(Target{Namespace: ns, Workload: "svc-cart"}, t0); !ok {
		t.Fatal("an unbound outcome excluded the action")
	}
}

// Several matching actions: the latest recorded at or before T.
func TestLatestMatchingActionIsAttributed(t *testing.T) {
	root := t.TempDir()
	write(t, root, "dec-a", restart("svc-cart"), t0.Add(-time.Minute), "SUCCEEDED")
	write(t, root, "dec-b", restart("svc-cart"), t0.Add(-10*time.Second), "SUCCEEDED")
	write(t, root, "dec-c", restart("svc-cart"), t0.Add(time.Minute), "SUCCEEDED")
	if m, ok := (Audit{Dir: root}).Attribute(Target{Namespace: ns, Workload: "svc-cart"}, t0); !ok || m.DecisionID != "dec-b" {
		t.Fatalf("attributed %+v %v", m, ok)
	}
}

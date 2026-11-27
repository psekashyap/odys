package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/qualsup"
)

func qualSHA(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// proposalManifest is a manifest in the shape of
// docs/day9/qual/qualification-manifest.PROPOSAL.json: technical facts
// filled, every human decision left empty (HUMAN_REQUIRED).
func proposalManifest(t *testing.T, edit func(m map[string]any)) (string, string) {
	t.Helper()
	m := map[string]any{
		"schema": "arena.day9.qualification-manifest.v1", "campaign_id": "D9-QUAL-A1", "manifest_version": "1-PROPOSAL", "classification": "PROPOSAL",
		"source_revision": strings.Repeat("a", 40),
		"binaries": map[string]any{"arena_factory_production": map[string]any{"path": "HUMAN_REQUIRED/afp", "sha256": strings.Repeat("1", 64)},
			"arena_gate": map[string]any{"path": "HUMAN_REQUIRED/gate", "sha256": strings.Repeat("2", 64)},
			"arena_ctl":  map[string]any{"path": "HUMAN_REQUIRED/ctl", "sha256": strings.Repeat("3", 64)}},
		"runtime_image_digest": "HUMAN_REQUIRED",
		"dq":                   map[string]any{"authority": "day9-dq-v4", "tools": map[string]any{"a": "1", "b": "2", "c": "3"}, "adoption_sha256": "HUMAN_REQUIRED"},
		"cluster":              map[string]any{"kube_context": "kind-arena-day6", "cluster_uid": "5e5e0006-0000-4000-8000-5e5e00000006"},
		"host":                 map[string]any{"kube_context": "kind-arena-day6", "world_namespace_regex": "^arena-(d6|ep)-"},
		"kubectl":              "/usr/local/bin/kubectl", "campaign_dir": filepath.Join(t.TempDir(), "campaign"),
		"budgets":     map[string]any{"case_max_seconds": 0, "case_interrupt_grace_seconds": 720, "not_after": "0001-01-01T00:00:00Z", "spend_ceiling_usd": 0, "hourly_cost_usd": 0, "live_disk_floor_gib": 25},
		"recovery":    map[string]any{"allowlist": []string{"WAIT_BOUNDED_FOR_EXISTING_CLEANUP", "ARENA_CTL_DESTROY_CASE_NAMESPACE"}, "wait_seconds": 900, "poll_seconds": 30, "max_destroy_attempts": 2},
		"global_stop": map[string]any{"max_aborts": 0, "max_consecutive_engineering_failures": 2, "max_consecutive_admission_refusals": 2},
		"custody": map[string]any{"upload_prefix": "HUMAN_REQUIRED", "evaluator_private_prefix": "HUMAN_REQUIRED-evaluator-private",
			"uploader": map[string]any{"principal": "HUMAN_REQUIRED", "binary": map[string]any{"path": "x", "sha256": "x"}, "args": []string{}},
			"reader":   map[string]any{"principal": "HUMAN_REQUIRED-reader", "binary": map[string]any{"path": "x", "sha256": "x"}, "args": []string{}}, "timeout_seconds": 300},
		"operator": "HUMAN_REQUIRED",
		"approval": map[string]any{"approved_by": "", "approved_at": "0001-01-01T00:00:00Z", "approver_is_human": false, "first_live_checkpoint": nil, "amendment": nil},
		"cases": []any{map[string]any{"case_id": "A1-SERVICE-LAT-WG-A", "family": "LATENCY_DEGRADATION", "actuator_id": "F-SERVICE-LATENCY", "world_group": "WG-A",
			"kind": "PILOT", "root": "/HUMAN_REQUIRED/roots/a1", "config": map[string]any{"path": "/HUMAN_REQUIRED/cfg.json", "sha256": strings.Repeat("0", 64)},
			"authorization": map[string]any{"path": "/HUMAN_REQUIRED/auth.json", "sha256": strings.Repeat("0", 64)}, "authorized_by": "HUMAN_REQUIRED"}},
	}
	if edit != nil {
		edit(m)
	}
	raw, _ := json.MarshalIndent(m, "", "  ")
	p := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	return p, qualSHA(raw)
}

// qual-check refuses the proposal as written and names what is missing:
// the human approval, the budgets, and every unverifiable pin.
func TestQualCheckRefusesTheProposal(t *testing.T) {
	p, sha := proposalManifest(t, nil)
	var out bytes.Buffer
	err := run(context.Background(), []string{"qual-check", "-manifest", p, "-manifest-sha", sha}, &out)
	var r struct {
		Verdict  string   `json:"verdict"`
		Problems []string `json:"problems"`
	}
	_ = json.Unmarshal(out.Bytes(), &r)
	all := strings.Join(r.Problems, "\n")
	if err == nil || r.Verdict != "REFUSED" || !strings.Contains(all, "approval") || !strings.Contains(all, "budgets") || !strings.Contains(all, "binaries") {
		t.Fatalf("qual-check: %v %s", err, out.String())
	}
	// A wrong manifest pin refuses before anything is decoded.
	out.Reset()
	if err := run(context.Background(), []string{"qual-check", "-manifest", p, "-manifest-sha", strings.Repeat("f", 64)}, &out); err == nil {
		t.Fatal("a mispinned manifest was checked")
	}
	// An unknown field is refused (strict decoding).
	p2, sha2 := proposalManifest(t, func(m map[string]any) { m["enabled_families_all"] = true })
	out.Reset()
	if err := run(context.Background(), []string{"qual-check", "-manifest", p2, "-manifest-sha", sha2}, &out); err == nil {
		t.Fatal("a manifest with an unknown field was checked")
	}
}

// qual-run is LIVE: without -live and the manifest's operator it refuses;
// an incomplete manifest refuses before any case, ledger or process.
func TestQualRunRefusesBeforeAnything(t *testing.T) {
	p, sha := proposalManifest(t, nil)
	for name, args := range map[string][]string{
		"no -live":       {"qual-run", "-manifest", p, "-manifest-sha", sha, "-i-am-the-operator", "HUMAN_REQUIRED"},
		"no operator":    {"qual-run", "-manifest", p, "-manifest-sha", sha, "-live"},
		"incomplete":     {"qual-run", "-manifest", p, "-manifest-sha", sha, "-live", "-i-am-the-operator", "HUMAN_REQUIRED"},
		"wrong operator": {"qual-run", "-manifest", p, "-manifest-sha", sha, "-live", "-i-am-the-operator", "someone else"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(context.Background(), args, &out); err == nil {
				t.Fatalf("qual-run accepted: %s", out.String())
			}
		})
	}
	var m map[string]any
	raw, _ := os.ReadFile(p)
	_ = json.Unmarshal(raw, &m)
	if _, err := os.Stat(m["campaign_dir"].(string)); err == nil {
		t.Fatal("a refused qual-run created the campaign directory")
	}
}

// cliWorld is the SYNTHETIC set of supervisor seams for the CLI resume test.
type cliWorld struct{ ran []string }

func (w *cliWorld) Run(_ context.Context, c qualsup.Case, _ io.Writer) (int, error) {
	w.ran = append(w.ran, c.CaseID)
	_ = os.MkdirAll(c.Root, 0o700)

	return 0, nil
}
func (w *cliWorld) Inspect(string) (qualsup.CaseState, error) {
	return qualsup.CaseState{Stops: []productionrun.Stop{{Rule: "Q01", Class: productionrun.ClassReview}}, Slots: []qualsup.SlotState{
		{Sequence: 1, Mode: "HEALTHY", Consumed: true, Closed: true, Outcome: "ACCEPTED", OutcomeClass: "INCLUDE", Disposition: "TRAINABLE", ExternalDQ: "ELIGIBLE", Eligible: true, Uploaded: true}}}, nil
}
func (w *cliWorld) Observe(context.Context) campaignrun.Observation {
	return campaignrun.Observation{Host: &campaignrun.HostReport{KubeSystemUID: "5e5e0006-0000-4000-8000-5e5e00000006", DiskFreeGiB: 30}}
}
func (w *cliWorld) Collect(_ context.Context, ns string) qualsup.NamespaceEvidence {
	return qualsup.NamespaceEvidence{Namespace: ns}
}
func (w *cliWorld) Destroy(context.Context, string, io.Writer) error { return nil }
func (w *cliWorld) Upload(context.Context, string, string, string) custody.UploadVerdict {
	return custody.UploadVerdict{}
}

// R5-F1: after a supervisor restart, `qual-run` resumes: the started case's
// root exists by design and does not refuse Preflight; the started case is
// never run again (classified interrupted); the next case runs.
func TestQualRunResumesAfterARestart(t *testing.T) {
	dir := t.TempDir()
	file := func(rel, body string) map[string]any {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte(body), 0o600)

		return map[string]any{"path": p, "sha256": qualSHA([]byte(body))}
	}
	campaign := filepath.Join(dir, "campaign")
	var cases []any
	for i, id := range []string{"C-1", "C-2"} {
		root := filepath.Join(dir, "roots", id)
		// B-AUTH-1: two cases of one campaign are distinct cases of one
		// revision-3 case partition (Preflight verifies and decodes them).
		auth := d9livetest.CasePilotRaw(t, d9livetest.PreregisteredPilotRaw(t, false), strings.ToLower(id), i, 2)
		cfg, _ := json.Marshal(map[string]any{"root": root, "pilot_authority": file("authority/"+id+".json", string(auth))})
		cases = append(cases, map[string]any{"case_id": id, "family": "LATENCY_DEGRADATION", "actuator_id": "F-SERVICE-LATENCY", "world_group": "WG-A", "kind": "PILOT",
			"root": root, "config": file("cfg/"+id+".json", string(cfg)), "authorization": file("auth/"+id+".json", "{}"), "authorized_by": "SYNTHETIC human"})
	}
	p, sha := proposalManifest(t, func(m map[string]any) {
		m["binaries"] = map[string]any{"arena_factory_production": file("bin/afp", "afp"), "arena_gate": file("bin/gate", "gate"), "arena_ctl": file("bin/ctl", "ctl")}
		m["runtime_image_digest"] = "sha256:" + strings.Repeat("b", 64)
		m["dq"].(map[string]any)["adoption_sha256"] = strings.Repeat("c", 64)
		m["campaign_dir"] = campaign
		m["budgets"] = map[string]any{"case_max_seconds": 3600, "case_interrupt_grace_seconds": 720, "not_after": "2099-01-01T00:00:00Z", "spend_ceiling_usd": 100,
			"hourly_cost_usd": 1, "live_disk_floor_gib": 25}
		m["custody"] = map[string]any{"upload_prefix": "train-q", "evaluator_private_prefix": "evaluator-private-q", "uploader": map[string]any{"principal": "w@test",
			"binary": map[string]any{"path": "/x", "sha256": strings.Repeat("0", 64)}, "args": []string{}}, "reader": map[string]any{"principal": "r@test",
			"binary": map[string]any{"path": "/x", "sha256": strings.Repeat("0", 64)}, "args": []string{}}, "timeout_seconds": 60}
		m["operator"] = "SYNTHETIC operator"
		m["approval"] = map[string]any{"approved_by": "SYNTHETIC human", "approved_at": "2026-10-16T00:00:00Z", "approver_is_human": true,
			"first_live_checkpoint": file("approval/fl.json", "{}"), "amendment": file("approval/a1.json", "{}")}
		m["cases"] = cases
	})
	// The first supervisor started C-1 and died.
	l, err := qualsup.OpenLedger(campaign)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct{ kind, id string }{{qualsup.KindPreflight, ""}, {qualsup.KindCampaignStarted, ""}, {qualsup.KindCaseStarted, "C-1"}} {
		if _, err := l.Append(time.Now(), e.kind, e.id, map[string]any{"manifest_sha256": sha}); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(dir, "roots", "C-1"), 0o700)
	w := &cliWorld{}
	qualDeps.wire = func(s *qualsup.Supervisor) {
		s.Runner, s.Inspector, s.Observer, s.Forensics, s.Recoverer, s.Custodian = w, w, w, w, w, w
	}
	defer func() { qualDeps.wire = nil }()
	var out bytes.Buffer
	if err := run(context.Background(), []string{"qual-run", "-manifest", p, "-manifest-sha", sha, "-live", "-i-am-the-operator", "SYNTHETIC operator"}, &out); err != nil {
		t.Fatalf("resume: %v %s", err, out.String())
	}
	l2, err := qualsup.OpenLedger(campaign)
	if err != nil {
		t.Fatal(err)
	}
	prog, _ := l2.Replay()
	interrupted := false
	for _, e := range l2.Entries() {
		if e.CaseID == "C-1" && e.Kind == qualsup.KindCaseClassified && strings.Contains(string(e.Data), "interrupted") {
			interrupted = true
		}
	}
	if strings.Join(w.ran, ",") != "C-2" || !interrupted || !prog.Ended {
		t.Fatalf("ran %v interrupted %t ended %t out %s", w.ran, interrupted, prog.Ended, out.String())
	}
}

package qualsup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// Offline supervisor tests: every seam is a SYNTHETIC stand-in (no process,
// no cluster). The case roots' verdicts are scripted CaseStates; the
// classification of a REAL controller ledger is tested separately
// (inspect_test.go).

const testUID = "5e5e0006-0000-4000-8000-5e5e00000006"

type script struct {
	state CaseState
	// leave are world namespaces the case leaves behind; sticky ones survive
	// a wait, stubborn ones also survive a destroy.
	leave, sticky, stubborn []string
	// foreign: an unattributed world appears.
	foreign  string
	panicRun bool
}

type world struct {
	t       *testing.T
	m       Manifest
	scripts map[string]*script
	worlds  map[string]bool
	sticky  map[string]bool
	stub    map[string]bool
	ran     []string
	destroy []string
	uid     string
	disk    float64
	others  []string
	roots   map[string]string
	custOK  bool
	uploads []string
	now     time.Time
	// probeErrs are host-probe errors (a failed namespace listing).
	probeErrs []string
	// exit is the scripted case process exit status.
	exit int
	// srcManifest is the host probe's source-manifest field ("MUTATED:..." when the tree changed).
	srcManifest string
	// gateRunning: an orphaned arena-gate is running.
	gateRunning bool
}

func (w *world) Run(_ context.Context, c Case, _ io.Writer) (int, error) {
	w.ran = append(w.ran, c.CaseID)
	sc := w.scripts[c.CaseID]
	if err := os.MkdirAll(filepath.Join(c.Root, "episodes", "P000002", "config"), 0o700); err != nil {
		w.t.Fatal(err)
	}
	ns := "arena-ep-" + strings.ToLower(c.CaseID)
	raw, _ := json.Marshal(map[string]string{"namespace": ns})
	_ = os.WriteFile(filepath.Join(c.Root, "episodes", "P000002", "config", "RUNNER.json"), raw, 0o600)
	for _, n := range sc.leave {
		w.worlds[n] = true
	}
	for _, n := range sc.sticky {
		w.sticky[n] = true
	}
	for _, n := range sc.stubborn {
		w.stub[n] = true
	}
	if sc.foreign != "" {
		w.worlds[sc.foreign] = true
	}
	w.now = w.now.Add(10 * time.Minute)

	return w.exit, nil
}

func (w *world) Inspect(root string) (CaseState, error) {
	for id, sc := range w.scripts {
		if filepath.Base(root) == strings.ToLower(id) {
			st := sc.state
			st.Root = root

			return st, nil
		}
	}

	return CaseState{}, os.ErrNotExist
}

func (w *world) Observe(context.Context) campaignrun.Observation {
	var ws []string
	for n := range w.worlds {
		ws = append(ws, n)
	}

	return campaignrun.Observation{Canary: canary.Observation{Worlds: sortedCopy(ws), Errors: w.probeErrs, SourceManifestSHA256: w.srcManifest, OtherArenaGateRunning: w.gateRunning}, OtherControllers: w.others, ProtectedRoots: w.roots,
		Host: &campaignrun.HostReport{KubeSystemUID: w.uid, DiskFreeGiB: w.disk}}
}

func (w *world) Collect(_ context.Context, ns string) NamespaceEvidence {
	if !w.worlds[ns] {
		return NamespaceEvidence{Namespace: ns}
	}

	return NamespaceEvidence{Namespace: ns, Exists: true, Phase: "Terminating", Terminating: true, Finalizers: []string{"kubernetes"}, PVCHeld: []string{"data-redis-0"}}
}

func (w *world) Destroy(_ context.Context, ns string, _ io.Writer) error {
	w.destroy = append(w.destroy, ns)
	if !w.stub[ns] {
		delete(w.worlds, ns)
	}

	return nil
}

func (w *world) Upload(_ context.Context, dir, sha, prefix string) custody.UploadVerdict {
	w.uploads = append(w.uploads, prefix)
	if !w.custOK {
		return custody.UploadVerdict{RuleID: custody.RuleReadbackFailed, Reasons: []string{"SYNTHETIC read-back mismatch"}}
	}

	return custody.UploadVerdict{Receipts: []custody.Receipt{{ReaderPrincipal: "reader@test"}}}
}

func (w *world) sleep(_ context.Context, d time.Duration) error {
	w.now = w.now.Add(d)
	for n := range w.worlds {
		if !w.sticky[n] && !w.stub[n] {
			delete(w.worlds, n)
		}
	}

	return nil
}

func ref(t *testing.T, dir, name, body string) d9live.FileRef {
	t.Helper()
	p := filepath.Join(dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return d9live.FileRef{Path: p, SHA256: sha256Hex([]byte(body))}
}

// testManifest is a valid SYNTHETIC manifest of n cases.
func testManifest(t *testing.T, dir string, ids ...string) Manifest {
	t.Helper()
	var m Manifest
	m.Schema, m.CampaignID, m.ManifestVersion, m.Classification = ManifestSchema, "D9-QUAL-TEST", "1", "SYNTHETIC test campaign"
	m.SourceRevision = strings.Repeat("a", 40)
	m.Binaries.ArenaFactoryProduction = ref(t, dir, "bin/arena-factory-production", "afp")
	m.Binaries.ArenaGate = ref(t, dir, "bin/arena-gate", "gate")
	m.Binaries.ArenaCtl = ref(t, dir, "bin/arena-ctl", "ctl")
	m.RuntimeImageDigest = "sha256:" + strings.Repeat("b", 64)
	m.DQ.Authority, m.DQ.Tools, m.DQ.AdoptionSHA256 = d9live.DQAuthorityV4, map[string]string{"a": "1", "b": "2", "c": "3"}, strings.Repeat("c", 64)
	m.Cluster.KubeContext, m.Cluster.ClusterUID = "kind-arena-day6", testUID
	m.Host = campaignrun.HostProbeConfig{KubeContext: "kind-arena-day6", WorldNamespaceRE: "^arena-(d6|ep)-"}
	m.Kubectl = "/usr/local/bin/kubectl"
	m.CampaignDir = filepath.Join(dir, "campaign")
	m.Budgets = Budgets{CaseMaxSeconds: 3600, CaseInterruptGraceSeconds: 600, NotAfter: time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC), SpendCeilingUSD: 100,
		HourlyCostUSD: 2, LiveDiskFloorGiB: 25}
	m.Recovery = Recovery{Allowlist: []string{ActionWait, ActionDestroy}, WaitSeconds: 600, PollSeconds: 30, MaxDestroyAttempts: 2}
	m.GlobalStop = GlobalStop{MaxAborts: 0, MaxConsecutiveEngineeringFailures: 2, MaxConsecutiveAdmissionRefusals: 2}
	m.Custody = d9live.CustodyConfig{UploadPrefix: "train-qual", EvaluatorPrivatePrefix: "evaluator-private-qual", TimeoutSeconds: 60,
		Uploader: d9live.CommandSpec{Principal: "writer@test"}, Reader: d9live.CommandSpec{Principal: "reader@test"}}
	m.Operator = "SYNTHETIC operator"
	fl, am := ref(t, dir, "approval/first-live.json", "{}"), ref(t, dir, "approval/amendment.json", "{}")
	m.Approval = Approval{ApprovedBy: "SYNTHETIC human", ApprovedAt: time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC), ApproverIsHuman: true, FirstLiveCheckpoint: &fl, Amendment: &am}
	for _, id := range ids {
		m.Cases = append(m.Cases, Case{CaseID: id, Family: "LATENCY_DEGRADATION", ActuatorID: "F-SERVICE-LATENCY", WorldGroup: "WG-1", Kind: KindPilot,
			Root: filepath.Join(dir, "roots", strings.ToLower(id)), Config: ref(t, dir, "cfg/"+id+".json", "{}"), Authorization: ref(t, dir, "auth/"+id+".json", "{}"),
			AuthorizedBy: "SYNTHETIC human"})
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	return m
}

func passState() CaseState {
	return CaseState{LedgerHead: "h", Stops: []productionrun.Stop{{Rule: "Q01", Name: "GATE_A_QUIESCENCE_NOT_ESTABLISHED", Class: productionrun.ClassReview}},
		Slots: []SlotState{
			{Sequence: 1, Mode: "HEALTHY", Consumed: true, Closed: true, Outcome: "ACCEPTED", OutcomeClass: "INCLUDE", Disposition: "TRAINABLE", ExternalDQ: "ELIGIBLE", Eligible: true,
				EpisodeSeal: "e1", PrivateSeal: "p1", Uploaded: true},
			{Sequence: 2, Mode: "CONTROLLED_FAULT", FaultFamily: "LATENCY_DEGRADATION", Consumed: true, GateAState: "QUALIFIED", Closed: true, Outcome: "ACCEPTED",
				OutcomeClass: "REVIEW_CONTINUE", StopRule: "Q01", Disposition: "TRAINABLE", ExternalDQ: "ELIGIBLE", Eligible: true, EpisodeSeal: "e2", PrivateSeal: "p2"}}}
}

func stopState(rule productionrun.RuleID, class productionrun.StopClass) CaseState {
	st := passState()
	st.Stops = []productionrun.Stop{{Rule: rule, Class: class}}
	st.Slots[1].Outcome, st.Slots[1].StopRule = "STOPPED", string(rule)
	if rule == "G01" {
		st.Slots[1].Outcome, st.Slots[1].GateAState = "GATE_A_NOT_QUALIFIED", "NOT_QUALIFIED"
	}

	return st
}

func newWorld(t *testing.T, scripts map[string]*script, ids ...string) (*world, *Supervisor) {
	t.Helper()
	dir := t.TempDir()
	w := &world{t: t, m: testManifest(t, dir, ids...), scripts: scripts, worlds: map[string]bool{}, sticky: map[string]bool{}, stub: map[string]bool{}, uid: testUID, disk: 30,
		roots: map[string]string{"/protected/dataset-v1": "abc"}, custOK: true, now: time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)}
	l, err := OpenLedger(w.m.CampaignDir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Supervisor{M: w.m, ManifestSHA: strings.Repeat("d", 64), Ledger: l, Runner: w, Inspector: w, Observer: w, Forensics: w, Recoverer: w, Custodian: w,
		Now: func() time.Time { return w.now }, Sleep: w.sleep}

	return w, s
}

func kinds(l *Ledger, caseID string) []string {
	var out []string
	for _, e := range l.Entries() {
		if e.CaseID == caseID {
			out = append(out, e.Kind)
		}
	}

	return out
}

func outcomeOf(t *testing.T, s *Supervisor, id string) Classification {
	t.Helper()
	for _, e := range s.Ledger.Entries() {
		if e.CaseID == id && e.Kind == KindCaseClassified {
			var c Classification
			_ = json.Unmarshal(e.Data, &c)

			return c
		}
	}
	t.Fatalf("%s not classified", id)

	return Classification{}
}

func cleanupOf(s *Supervisor, id string) CleanupRecord {
	var last CleanupRecord
	for _, e := range s.Ledger.Entries() {
		if e.CaseID == id && e.Kind == KindCleanupChecked {
			_ = json.Unmarshal(e.Data, &last)
		}
	}

	return last
}

// Outcomes A and B: a PASS and every ordinary failure kind are recorded as
// they are, cleanup is verified, custody completed, the record sealed, and
// the supervisor advances to the next independent case automatically.
func TestAdvancesAcrossPassAndOrdinaryFailures(t *testing.T) {
	inconclusive := stopState("H19", productionrun.ClassReview)
	fail := passState()
	fail.Slots[1].Disposition, fail.Slots[1].ExternalDQ, fail.Slots[1].Eligible, fail.Slots[1].Reasons = "NOT_TRAINABLE", "INELIGIBLE", false, []string{"no fault effect OBSERVED"}
	scripts := map[string]*script{"C-PASS": {state: passState()}, "C-FAIL": {state: fail}, "C-NOTQ": {state: stopState("G01", productionrun.ClassPause)},
		"C-INCONCL": {state: inconclusive}, "C-RUNNER": {state: stopState("H27", productionrun.ClassPause)}}
	w, s := newWorld(t, scripts, "C-PASS", "C-FAIL", "C-NOTQ", "C-INCONCL", "C-RUNNER")
	sum, err := s.Run(context.Background())
	if err != nil || !sum.Ended {
		t.Fatalf("run: %v %+v", err, sum)
	}
	want := map[string]string{"C-PASS": OutcomePass, "C-FAIL": OutcomeFunctionalFail, "C-NOTQ": OutcomeNotQualified, "C-INCONCL": OutcomeInconclusive, "C-RUNNER": OutcomeEngineeringFail}
	for id, o := range want {
		if sum.Cases[id] != o || outcomeOf(t, s, id).Outcome != o {
			t.Errorf("%s: %s, want %s", id, sum.Cases[id], o)
		}
		if k := kinds(s.Ledger, id); strings.Join(k, ",") != "CASE_STARTED,CASE_EXITED,CASE_CLASSIFIED,CLEANUP_CHECKED,CUSTODY_COMPLETED,CASE_SEALED,ADVANCE" {
			t.Errorf("%s steps %v", id, k)
		}
		if _, err := os.Stat(filepath.Join(w.m.CampaignDir, "cases", id, "record", "SHA256SUMS")); err != nil {
			t.Errorf("%s record not sealed: %v", id, err)
		}
	}
	if strings.Join(w.ran, ",") != "C-PASS,C-FAIL,C-NOTQ,C-INCONCL,C-RUNNER" {
		t.Fatalf("ran %v", w.ran)
	}
	pass := outcomeOf(t, s, "C-PASS")
	if pass.ScientificEligible != 2 || pass.ScientificReview != 1 {
		t.Fatalf("pass yield %+v", pass)
	}
	// D9-037: the fault slot the case controller never uploaded is uploaded
	// and read back by the supervisor under a case-scoped prefix; the healthy
	// slot the controller uploaded is not uploaded twice.
	// C10 TRAIN-ROOT-LEAK-1: both trees under the evaluator-private prefix,
	// none under the training prefix.
	if len(w.uploads) != 2*5 || !strings.HasPrefix(w.uploads[0], "evaluator-private-qual/D9-QUAL-TEST/C-PASS/P000002/episode") ||
		!strings.HasPrefix(w.uploads[1], "evaluator-private-qual/D9-QUAL-TEST/C-PASS/P000002/private") {
		t.Fatalf("uploads %v", w.uploads)
	}
	for _, u := range w.uploads {
		if strings.HasPrefix(u, "train-qual") {
			t.Fatalf("a slot tree went to the training prefix: %s", u)
		}
	}
	// Admitted: the INCLUDE healthy slot (custody by the controller); the
	// gated slot is REVIEW (no Q01 record), never admitted.
	var pc Scorecard
	praw, _ := os.ReadFile(filepath.Join(w.m.CampaignDir, "cases", "C-PASS", "record", "SCORECARD.json"))
	if err := json.Unmarshal(praw, &pc); err != nil || pc.ScientificAdmitted != 1 {
		t.Fatalf("C-PASS admitted %d (%v)", pc.ScientificAdmitted, err)
	}
	var sc Scorecard
	raw, _ := os.ReadFile(filepath.Join(w.m.CampaignDir, "cases", "C-FAIL", "record", "SCORECARD.json"))
	if err := json.Unmarshal(raw, &sc); err != nil || sc.Outcome != OutcomeFunctionalFail || sc.ScientificEligible != 1 || !sc.EngineeringCovered ||
		!strings.Contains(strings.Join(sc.RemainingBlockers, " "), "diagnostic record only") || !strings.HasPrefix(sc.DetectionDelay, "NOT_APPLICABLE") {
		t.Fatalf("scorecard %+v", sc)
	}
	// A finished campaign does nothing more.
	if sum, err := s.Run(context.Background()); err != nil || !sum.Ended || len(w.ran) != 5 {
		t.Fatalf("second run: %v %+v ran %v", err, sum, w.ran)
	}
}

// Outcome C, recovered: the case leaves its world behind; the bounded wait
// does not clear it, the allowlisted destroy of exactly that namespace
// does. The original verdict (H09) is preserved, cleanup is RECOVERED
// separately, and the campaign continues.
func TestCleanupRecoveryRecoversAndContinues(t *testing.T) {
	scripts := map[string]*script{"C-LEAK": {state: stopState("H09", productionrun.ClassPause), leave: []string{"arena-ep-c-leak"}, sticky: []string{"arena-ep-c-leak"}},
		"C-NEXT": {state: passState()}}
	w, s := newWorld(t, scripts, "C-LEAK", "C-NEXT")
	if _, err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	cl := cleanupOf(s, "C-LEAK")
	if outcomeOf(t, s, "C-LEAK").Outcome != OutcomeCleanupFailed || cl.Verdict != CleanupRecovered || !cl.Recovered {
		t.Fatalf("leak: %+v", cl)
	}
	if strings.Join(w.destroy, ",") != "arena-ep-c-leak" || strings.Join(w.ran, ",") != "C-LEAK,C-NEXT" {
		t.Fatalf("destroy %v ran %v", w.destroy, w.ran)
	}
	var first CleanupRecord
	for _, e := range s.Ledger.Entries() {
		if e.CaseID == "C-LEAK" && e.Kind == KindCleanupChecked {
			_ = json.Unmarshal(e.Data, &first)

			break
		}
	}
	if first.Final || first.Cause != CauseTerminatingPVCFinalizer {
		t.Fatalf("root cause before recovery %+v", first)
	}
}

// Outcome C, unresolved: recovery fails; FAILED_CLEANUP_UNRESOLVED, the
// environment is quarantined, live execution halts (no proven independent
// environment), later cases never start, and a rerun refuses.
func TestUnresolvedCleanupQuarantinesAndHalts(t *testing.T) {
	scripts := map[string]*script{"C-STUCK": {state: stopState("H08", productionrun.ClassPause), leave: []string{"arena-ep-c-stuck"}, stubborn: []string{"arena-ep-c-stuck"}},
		"C-NEVER": {state: passState()}}
	w, s := newWorld(t, scripts, "C-STUCK", "C-NEVER")
	_, err := s.Run(context.Background())
	p, _ := s.Ledger.Replay()
	if !errors.Is(err, ErrHalted) || !p.Quarantined || p.Halted == nil || !strings.Contains(p.Halted.Reason, "FAILED_CLEANUP_UNRESOLVED") {
		t.Fatalf("run %v progress %+v", err, p)
	}
	if len(w.destroy) != 2 || strings.Join(w.ran, ",") != "C-STUCK" {
		t.Fatalf("destroy attempts %v (max 2) ran %v", w.destroy, w.ran)
	}
	if cl := cleanupOf(s, "C-STUCK"); cl.Verdict != CleanupUnresolved || cl.Cause != CauseTerminatingPVCFinalizer {
		t.Fatalf("cleanup %+v", cl)
	}
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrHalted) || len(w.ran) != 1 {
		t.Fatalf("rerun of a halted campaign: %v ran %v", err, w.ran)
	}
}

// A world the case's own stages do not name is never acted on.
func TestUnattributedWorldIsNeverDestroyed(t *testing.T) {
	scripts := map[string]*script{"C-A": {state: passState(), foreign: "arena-ep-someone-else"}, "C-B": {state: passState()}}
	w, s := newWorld(t, scripts, "C-A", "C-B")
	w.sticky["arena-ep-someone-else"] = true
	_, err := s.Run(context.Background())
	if !errors.Is(err, ErrHalted) || len(w.destroy) != 0 || len(w.ran) != 1 || cleanupOf(s, "C-A").Cause != "UNATTRIBUTED_WORLD" {
		t.Fatalf("run %v destroy %v ran %v", err, w.destroy, w.ran)
	}
}

// ABORT, environment hazards, custody failure and systemic patterns halt.
func TestHaltConditions(t *testing.T) {
	adm := stopState("X01", productionrun.ClassReview)
	cases := map[string]struct {
		scripts map[string]*script
		ids     []string
		edit    func(*world)
		reason  string
		ran     int
	}{
		"abort":                {map[string]*script{"C-1": {state: stopState("H12", productionrun.ClassAbort)}, "C-2": {state: passState()}}, []string{"C-1", "C-2"}, nil, "ABORT", 1},
		"environment hazard":   {map[string]*script{"C-1": {state: stopState("D02", productionrun.ClassPause)}, "C-2": {state: passState()}}, []string{"C-1", "C-2"}, nil, "ENVIRONMENT_HAZARD", 1},
		"custody":              {map[string]*script{"C-1": {state: passState()}, "C-2": {state: passState()}}, []string{"C-1", "C-2"}, func(w *world) { w.custOK = false }, "CUSTODY_FAIL", 1},
		"systemic admission":   {map[string]*script{"C-1": {state: adm}, "C-2": {state: adm}, "C-3": {state: passState()}}, []string{"C-1", "C-2", "C-3"}, nil, "SYSTEMIC_ADMISSION_FAILURE", 2},
		"systemic engineering": {map[string]*script{"C-1": {state: stopState("H27", productionrun.ClassPause)}, "C-2": {state: stopState("B04", productionrun.ClassPause)}, "C-3": {state: passState()}}, []string{"C-1", "C-2", "C-3"}, nil, "SYSTEMIC_ENGINEERING_FAILURE", 2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w, s := newWorld(t, c.scripts, c.ids...)
			if c.edit != nil {
				c.edit(w)
			}
			_, err := s.Run(context.Background())
			p, _ := s.Ledger.Replay()
			if !errors.Is(err, ErrHalted) || p.Halted == nil || !strings.Contains(p.Halted.Reason, c.reason) || len(w.ran) != c.ran {
				t.Fatalf("run %v halt %+v ran %v", err, p.Halted, w.ran)
			}
			// Cleanup was still verified before the halt.
			if cl := cleanupOf(s, c.ids[c.ran-1]); !cl.Final || cl.Verdict != CleanupVerified {
				t.Fatalf("cleanup before halt %+v", cl)
			}
		})
	}
}

// The environment is checked before each case; an unsafe one never starts
// the case.
func TestUnsafeEnvironmentNeverStartsTheCase(t *testing.T) {
	for name, edit := range map[string]func(*world){
		"another cluster":           func(w *world) { w.uid = "00000000-0000-0000-0000-000000000000" },
		"disk below the live floor": func(w *world) { w.disk = 20 },
		"a world already present":   func(w *world) { w.worlds["arena-ep-left-over"] = true; w.sticky["arena-ep-left-over"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
			edit(w)
			_, err := s.Run(context.Background())
			if err == nil || len(w.ran) != 0 {
				t.Fatalf("run %v ran %v", err, w.ran)
			}
		})
	}
	// A protected root changed between cases halts before the next case.
	w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}, "C-2": {state: passState()}}, "C-1", "C-2")
	s.Runner = runnerFunc(func(ctx context.Context, c Case, l io.Writer) (int, error) {
		n, err := w.Run(ctx, c, l)
		w.roots = map[string]string{"/protected/dataset-v1": "CHANGED"}

		return n, err
	})
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrHalted) || len(w.ran) != 1 {
		t.Fatalf("protected root change: %v ran %v", err, w.ran)
	}
}

type runnerFunc func(ctx context.Context, c Case, l io.Writer) (int, error)

func (f runnerFunc) Run(ctx context.Context, c Case, l io.Writer) (int, error) { return f(ctx, c, l) }

// Resume: a case started before a supervisor restart is never started
// again (no fault is applied twice); it is classified as interrupted and
// the campaign continues. A case process still running makes the
// supervisor wait (ErrBusy) without recording anything.
func TestResumeNeverRestartsAStartedCase(t *testing.T) {
	scripts := map[string]*script{"C-1": {state: passState()}, "C-2": {state: passState()}}
	w, s := newWorld(t, scripts, "C-1", "C-2")
	// The first supervisor recorded CASE_STARTED for C-1 and died.
	if _, err := s.Ledger.Append(w.now, KindPreflight, "", Health{OK: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ledger.Append(w.now, KindCampaignStarted, "", map[string]any{"manifest_sha256": s.ManifestSHA, "protected_roots": w.roots}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ledger.Append(w.now, KindCaseStarted, "C-1", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(w.m.Cases[0].Root, 0o700)
	w.others = []string{"pid 7 arena-factory-production d9-run"}
	before := len(s.Ledger.Entries())
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrBusy) || len(s.Ledger.Entries()) != before {
		t.Fatalf("busy: %v entries %d -> %d", err, before, len(s.Ledger.Entries()))
	}
	w.others = nil
	l2, err := OpenLedger(w.m.CampaignDir)
	if err != nil {
		t.Fatal(err)
	}
	s.Ledger = l2
	if _, err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(w.ran, ",") != "C-2" {
		t.Fatalf("ran %v: the started case was re-run", w.ran)
	}
	c := outcomeOf(t, s, "C-1")
	if !strings.Contains(strings.Join(c.Reasons, " "), "interrupted") {
		t.Fatalf("interrupted case %+v", c)
	}
}

// Budgets: a case that cannot finish before the deadline is never started;
// a root that exists before its case halts (a root is never reused).
func TestBudgetAndRootReuse(t *testing.T) {
	w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
	w.now = w.m.Budgets.NotAfter.Add(-30 * time.Minute)
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrHalted) || len(w.ran) != 0 {
		t.Fatalf("deadline: %v ran %v", err, w.ran)
	}
	w, s = newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
	_ = os.MkdirAll(w.m.Cases[0].Root, 0o700)
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrHalted) || len(w.ran) != 0 {
		t.Fatalf("root reuse: %v ran %v", err, w.ran)
	}
}

func TestSpendCeilingBoundsTheDeadline(t *testing.T) {
	m := testManifest(t, t.TempDir(), "C-1")
	start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	m.Budgets.SpendCeilingUSD, m.Budgets.HourlyCostUSD = 10, 2
	if d := m.Deadline(start); !d.Equal(start.Add(5 * time.Hour)) {
		t.Fatalf("deadline %s", d)
	}
}

func TestManifestRefusals(t *testing.T) {
	for name, edit := range map[string]func(*Manifest){
		"an ABORT may be continued past":  func(m *Manifest) { m.GlobalStop.MaxAborts = 1 },
		"no human approver":               func(m *Manifest) { m.Approval.ApproverIsHuman = false },
		"no first-live checkpoint record": func(m *Manifest) { m.Approval.FirstLiveCheckpoint = nil },
		"no progression amendment":        func(m *Manifest) { m.Approval.Amendment = nil },
		"an action off the allowlist":     func(m *Manifest) { m.Recovery.Allowlist = append(m.Recovery.Allowlist, "REMOVE_FINALIZERS") },
		"too many destroy attempts":       func(m *Manifest) { m.Recovery.MaxDestroyAttempts = 3 },
		"repeated case":                   func(m *Manifest) { m.Cases = append(m.Cases, m.Cases[0]) },
		"another DQ authority":            func(m *Manifest) { m.DQ.Authority = d9live.DQAuthorityV3 },
		"no spend ceiling":                func(m *Manifest) { m.Budgets.SpendCeilingUSD = 0 },
		"shared custody principals":       func(m *Manifest) { m.Custody.Reader.Principal = m.Custody.Uploader.Principal },
		"case root inside the campaign":   func(m *Manifest) { m.Cases[0].Root = filepath.Join(m.CampaignDir, "root") },
		"unknown case kind":               func(m *Manifest) { m.Cases[0].Kind = "EVERYTHING" },
	} {
		t.Run(name, func(t *testing.T) {
			m := testManifest(t, t.TempDir(), "C-1")
			edit(&m)
			if err := m.Validate(); !errors.Is(err, ErrManifest) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
}

func TestLedgerTamperIsRefused(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLedger(dir)
	for i := 0; i < 3; i++ {
		if _, err := l.Append(time.Now(), KindPreflight, "", map[string]int{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "QUALIFICATION-LEDGER.jsonl")
	raw, _ := os.ReadFile(p)
	_ = os.WriteFile(p, []byte(strings.Replace(string(raw), `"i":1`, `"i":9`, 1)), 0o600)
	if _, err := OpenLedger(dir); !errors.Is(err, ErrLedger) {
		t.Fatalf("tampered ledger opened: %v", err)
	}
	_ = os.WriteFile(p, raw[:len(raw)-5], 0o600)
	if _, err := OpenLedger(dir); !errors.Is(err, ErrLedger) {
		t.Fatalf("truncated ledger opened: %v", err)
	}
}

func TestClassifyMapsTheControllersOwnVerdict(t *testing.T) {
	for rule, want := range map[productionrun.RuleID]string{"G01": OutcomeNotQualified, "F03": OutcomeFunctionalFail, "X01": OutcomeAdmissionRefused, "H19": OutcomeInconclusive,
		"H09": OutcomeCleanupFailed, "H27": OutcomeEngineeringFail, "C02": OutcomeCustodyFail, "D01": OutcomeEnvironmentHazard, "ZZ9": OutcomeInconclusive} {
		if got := Classify(KindPilot, stopState(rule, productionrun.ClassPause), nil).Outcome; got != want {
			t.Errorf("%s: %s, want %s", rule, got, want)
		}
	}
	if got := Classify(KindPilot, stopState("H03", productionrun.ClassAbort), nil).Outcome; got != OutcomeAbort {
		t.Errorf("ABORT class: %s", got)
	}
	if got := Classify(KindPilot, CaseState{}, os.ErrNotExist); got.Outcome != OutcomeEngineeringFail || !got.RootMissing {
		t.Errorf("missing root: %+v", got)
	}
	// A Gate-A-only case passes on its S01 stop with a QUALIFIED Gate-A.
	g := CaseState{Stops: []productionrun.Stop{{Rule: "S01", Class: productionrun.ClassHumanStop}}, Slots: []SlotState{{Sequence: 2, Mode: "CONTROLLED_FAULT", Consumed: true, GateAState: "QUALIFIED"}}}
	if got := Classify(KindGateAOnly, g, nil).Outcome; got != OutcomePass {
		t.Errorf("gate-a only: %s", got)
	}
	g.Slots[0].GateAState = "NOT_QUALIFIED"
	if got := Classify(KindGateAOnly, g, nil).Outcome; got != OutcomeNotQualified {
		t.Errorf("gate-a only, not qualified: %s", got)
	}
	// An accepted episode without an external verdict is never a pass.
	st := passState()
	st.Slots[1].ExternalDQ = ""
	if got := Classify(KindPilot, st, nil).Outcome; got == OutcomePass {
		t.Errorf("accepted without external verdict: %s", got)
	}
	// A pilot case in which no episode ran is not a pass.
	if got := Classify(KindPilot, CaseState{Stops: []productionrun.Stop{{Rule: "S01", Class: productionrun.ClassHumanStop}}}, nil).Outcome; got == OutcomePass {
		t.Errorf("empty pilot case: %s", got)
	}
}

// R5-F4: a case that halts the campaign still gets its evidence preserved
// first: custody completed and the case record sealed, then QUARANTINE/HALT.
func TestHaltingCasesPreserveTheirEvidenceFirst(t *testing.T) {
	for name, sc := range map[string]*script{
		"unresolved cleanup": {state: stopState("H08", productionrun.ClassPause), leave: []string{"arena-ep-c-1"}, stubborn: []string{"arena-ep-c-1"}},
		"abort":              {state: stopState("H12", productionrun.ClassAbort)},
	} {
		t.Run(name, func(t *testing.T) {
			w, s := newWorld(t, map[string]*script{"C-1": sc}, "C-1")
			if _, err := s.Run(context.Background()); !errors.Is(err, ErrHalted) {
				t.Fatalf("run %v", err)
			}
			k := strings.Join(kinds(s.Ledger, "C-1"), ",")
			ci, si, hi := strings.Index(k, KindCustody), strings.Index(k, KindCaseSealed), strings.Index(k, KindHalt)
			if ci < 0 || si < 0 || hi < 0 || ci > hi || si > hi || len(w.uploads) == 0 {
				t.Fatalf("steps %s uploads %v", k, w.uploads)
			}
			if _, err := os.Stat(filepath.Join(w.m.CampaignDir, "cases", "C-1", "record", "SHA256SUMS")); err != nil {
				t.Fatalf("record not sealed before the halt: %v", err)
			}
		})
	}
}

// R5-F2: a host-probe error is never "no worlds": no case starts, and a
// cleanup check with probe errors is never clean.
func TestHostProbeErrorsAreNeverClean(t *testing.T) {
	w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
	w.probeErrs = []string{"kubectl get namespaces: connection refused"}
	if _, err := s.Run(context.Background()); err == nil || len(w.ran) != 0 {
		t.Fatalf("run %v ran %v", err, w.ran)
	}
	w, s = newWorld(t, map[string]*script{"C-1": {state: passState()}, "C-2": {state: passState()}}, "C-1", "C-2")
	s.Runner = runnerFunc(func(ctx context.Context, c Case, l io.Writer) (int, error) {
		n, err := w.Run(ctx, c, l)
		w.probeErrs = []string{"kubectl get namespaces: timeout"}

		return n, err
	})
	_, err := s.Run(context.Background())
	if cl := cleanupOf(s, "C-1"); !errors.Is(err, ErrHalted) || cl.Clean || cl.Verdict != CleanupUnresolved || !strings.Contains(cl.Cause, CauseCollectionFailed) || len(w.ran) != 1 {
		t.Fatalf("run %v cleanup %+v ran %v", err, cl, w.ran)
	}
}

// R5-F5: a human STOP in a pilot case halts the campaign (it is the designed
// end of a Gate-A-only case only).
func TestPilotHumanStopHaltsTheCampaign(t *testing.T) {
	st := passState()
	st.Stops = []productionrun.Stop{{Rule: "S01", Name: "HUMAN_STOP", Class: productionrun.ClassHumanStop}}
	w, s := newWorld(t, map[string]*script{"C-1": {state: st}, "C-2": {state: passState()}}, "C-1", "C-2")
	_, err := s.Run(context.Background())
	p, _ := s.Ledger.Replay()
	if !errors.Is(err, ErrHalted) || p.Halted == nil || !strings.Contains(p.Halted.Reason, "HUMAN_STOP") || len(w.ran) != 1 {
		t.Fatalf("run %v halt %+v ran %v", err, p.Halted, w.ran)
	}
}

// R5-F6: a non-zero exit without a consumed slot is a refused start
// (ENGINEERING_FAIL), so repeated refused starts trip the systemic halt.
func TestRefusedStartsAreEngineeringFailures(t *testing.T) {
	refused := CaseState{LedgerHead: "h"}
	w, s := newWorld(t, map[string]*script{"C-1": {state: refused}, "C-2": {state: refused}, "C-3": {state: passState()}}, "C-1", "C-2", "C-3")
	w.exit = 2
	_, err := s.Run(context.Background())
	p, _ := s.Ledger.Replay()
	if !errors.Is(err, ErrHalted) || outcomeOf(t, s, "C-1").Outcome != OutcomeEngineeringFail || p.Halted == nil ||
		!strings.Contains(p.Halted.Reason, "SYSTEMIC_ENGINEERING_FAILURE") || len(w.ran) != 2 {
		t.Fatalf("run %v halt %+v ran %v", err, p.Halted, w.ran)
	}
}

// R5-F3: deleting whole trailing lines (a HALT, a QUARANTINE) or the whole
// ledger is detected by the head anchor.
func TestLedgerHeadAnchorDetectsRemovedEntries(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLedger(dir)
	for _, k := range []string{KindPreflight, KindCampaignStarted, KindHalt} {
		if _, err := l.Append(time.Now(), k, "", map[string]string{"reason": "x", "manifest_sha256": "m"}); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, LedgerFile)
	raw, _ := os.ReadFile(p)
	lines := strings.SplitAfter(string(raw), "\n")
	_ = os.WriteFile(p, []byte(strings.Join(lines[:2], "")), 0o600)
	if _, err := OpenLedger(dir); !errors.Is(err, ErrLedger) {
		t.Fatalf("a ledger with its HALT line removed opened: %v", err)
	}
	_ = os.Remove(p)
	if _, err := OpenLedger(dir); !errors.Is(err, ErrLedger) {
		t.Fatalf("a deleted ledger with its anchor present opened: %v", err)
	}
	_ = os.WriteFile(p, raw, 0o600)
	if _, err := OpenLedger(dir); err != nil {
		t.Fatalf("the intact ledger: %v", err)
	}
}

// R5-F1 / R5-F7: Preflight lets a started case's root exist (resume), refuses
// any other existing root, and refuses two cases naming one pilot authority
// (B-AUTH-1); the live floor is never below the pilot's.
func TestPreflightResumeRootsAndSharedAuthority(t *testing.T) {
	dir := t.TempDir()
	m := testManifest(t, dir, "C-1", "C-2")
	for i, c := range m.Cases {
		raw, _ := json.Marshal(map[string]any{"root": c.Root, "pilot_authority": map[string]string{"path": "/a", "sha256": fmt.Sprintf("%064d", i)}})
		m.Cases[i].Config = ref(t, dir, "cfg2/"+c.CaseID+".json", string(raw))
	}
	_ = os.MkdirAll(m.Cases[0].Root, 0o700)
	if bad := Preflight(m, map[string]bool{"C-1": true}); hasPrefix(bad, "C-1: case root") || hasPrefix(bad, "B-AUTH-1") {
		t.Fatalf("resume of a started case refused: %v", bad)
	}
	if bad := Preflight(m, nil); !hasPrefix(bad, "C-1: case root") {
		t.Fatalf("an existing root of an unstarted case was accepted: %v", bad)
	}
	raw, _ := json.Marshal(map[string]any{"root": m.Cases[1].Root, "pilot_authority": map[string]string{"path": "/a", "sha256": fmt.Sprintf("%064d", 0)}})
	m.Cases[1].Config = ref(t, dir, "cfg3/C-2.json", string(raw))
	if bad := Preflight(m, map[string]bool{"C-1": true}); !hasPrefix(bad, "B-AUTH-1") {
		t.Fatalf("two cases under one pilot authority accepted: %v", bad)
	}
	m.Budgets.LiveDiskFloorGiB = 20
	if err := m.Validate(); !errors.Is(err, ErrManifest) {
		t.Fatal("a live floor below the pilot's 25 GiB was accepted")
	}
}

func hasPrefix(xs []string, p string) bool {
	for _, x := range xs {
		if strings.HasPrefix(x, p) {
			return true
		}
	}

	return false
}

// R5b-N1: a crash between the fsynced line and the anchor leaves exactly one
// extra, correctly chained entry: it is accepted and the anchor completed.
// Two extra entries are still refused.
func TestLedgerInterruptedAppendIsCompleted(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLedger(dir)
	for i := 0; i < 3; i++ {
		if _, err := l.Append(time.Now(), KindPreflight, "", map[string]int{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	anchor, _ := os.ReadFile(filepath.Join(dir, HeadFile))
	if _, err := l.Append(time.Now(), KindPreflight, "", map[string]int{"i": 3}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, HeadFile), anchor, 0o600) // the crash: the anchor rename never happened
	l2, err := OpenLedger(dir)
	if err != nil || len(l2.Entries()) != 4 {
		t.Fatalf("interrupted append not completed: %v", err)
	}
	if _, err := OpenLedger(dir); err != nil {
		t.Fatalf("the completed anchor does not verify: %v", err)
	}
	if _, err := l2.Append(time.Now(), KindPreflight, "", map[string]int{"i": 4}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, HeadFile), anchor, 0o600) // anchor two entries behind
	if _, err := OpenLedger(dir); !errors.Is(err, ErrLedger) {
		t.Fatalf("two entries beyond the anchor accepted: %v", err)
	}
}

// R5b-N2: a custody failure recorded before a restart still halts when the
// case root has become unreadable on resume.
func TestRecordedCustodyFailureStandsOnResume(t *testing.T) {
	w, s := newWorld(t, map[string]*script{}, "C-GONE")
	at := w.now
	for _, e := range []struct {
		kind string
		data any
	}{{KindPreflight, Health{OK: true}}, {KindCampaignStarted, map[string]any{"manifest_sha256": s.ManifestSHA, "protected_roots": w.roots}}} {
		if _, err := s.Ledger.Append(at, e.kind, "", e.data); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []struct {
		kind string
		data any
	}{{KindCaseStarted, map[string]any{}}, {KindCaseExited, map[string]any{"exit": 0}}, {KindCaseClassified, Classification{Outcome: OutcomePass}},
		{KindCleanupChecked, CleanupRecord{Final: true, Clean: true, Verdict: CleanupVerified}}, {KindCustody, CustodyRecord{OK: false}}} {
		if _, err := s.Ledger.Append(at, e.kind, "C-GONE", e.data); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.Run(context.Background())
	p, _ := s.Ledger.Replay()
	if !errors.Is(err, ErrHalted) || p.Halted == nil || !strings.Contains(p.Halted.Reason, "CUSTODY_FAIL") {
		t.Fatalf("run %v halt %+v", err, p.Halted)
	}
}

// R5-F2 residual: the host probe's "MUTATED:" source manifest is unsafe.
func TestMutatedSourceTreeNeverStartsACase(t *testing.T) {
	w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
	w.srcManifest = "MUTATED:arena/cmd/arena-gate/run.go"
	if _, err := s.Run(context.Background()); err == nil || len(w.ran) != 0 {
		t.Fatalf("run %v ran %v", err, w.ran)
	}
}

// R5c: on resume, an orphaned arena-gate of the interrupted case keeps the
// supervisor busy (no cleanup recovery under a live gate), recording nothing.
func TestResumeWaitsForAnOrphanedArenaGate(t *testing.T) {
	w, s := newWorld(t, map[string]*script{"C-1": {state: passState()}}, "C-1")
	for _, e := range []struct{ kind, id string }{{KindPreflight, ""}, {KindCampaignStarted, ""}, {KindCaseStarted, "C-1"}} {
		if _, err := s.Ledger.Append(w.now, e.kind, e.id, map[string]any{"manifest_sha256": s.ManifestSHA, "protected_roots": w.roots}); err != nil {
			t.Fatal(err)
		}
	}
	w.gateRunning = true
	before := len(s.Ledger.Entries())
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrBusy) || len(s.Ledger.Entries()) != before || len(w.destroy) != 0 {
		t.Fatalf("run %v entries %d -> %d destroy %v", err, before, len(s.Ledger.Entries()), w.destroy)
	}
}

// R5c: the read-only open accepts an interrupted append but never writes.
func TestReadOnlyLedgerOpenWritesNothing(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLedger(dir)
	for i := 0; i < 2; i++ {
		if _, err := l.Append(time.Now(), KindPreflight, "", map[string]int{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	anchor, _ := os.ReadFile(filepath.Join(dir, HeadFile))
	if _, err := l.Append(time.Now(), KindPreflight, "", map[string]int{"i": 2}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, HeadFile), anchor, 0o600)
	if r, err := OpenLedgerReadOnly(dir); err != nil || len(r.Entries()) != 3 {
		t.Fatalf("read-only open: %v", err)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, HeadFile)); string(now) != string(anchor) {
		t.Fatal("the read-only open rewrote the anchor")
	}
	if _, err := OpenLedgerReadOnly(filepath.Join(dir, "absent")); err != nil {
		t.Fatalf("absent campaign dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("the read-only open created the campaign dir")
	}
}

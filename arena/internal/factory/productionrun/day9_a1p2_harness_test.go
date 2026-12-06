package productionrun

// Day 9 A1 Phase 2 offline harness for the D9 pilot wiring. Every seam is a
// SYNTHETIC test double: nothing here is live Gate-A, a live guard, a live
// external DQ run or a live off-VM upload (all NOT_EXECUTED).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const (
	d9KubeContext = "kind-arena-day6"
	d9RefSetSHA   = "c977295f30da395110ffcb069ca73d907c13e823206641a842f2f26d3530842d"
)

// fakeGuard returns scripted guard verdicts per step (default: clean).
type fakeGuard struct {
	mu       sync.Mutex
	verdicts map[string]guardbridge.Verdict
	live     error
}

func (g *fakeGuard) Live(int64, string) error { g.mu.Lock(); defer g.mu.Unlock(); return g.live }
func (g *fakeGuard) Verdict(_ int64, step string, _, _ time.Time) guardbridge.Verdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	if v, ok := g.verdicts[step]; ok {
		return v
	}

	return guardbridge.Verdict{Outcome: "EXPERIMENT_EXITED", CleanupVerified: true}
}

// memStore is a write-once object store with distinct writer and reader
// principals; failKey makes one Put fail (C02).
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	failKey string
}

type memWriter struct{ s *memStore }
type memReader struct{ s *memStore }

func (memWriter) Principal() string { return "a1-synthetic-writer" }
func (w memWriter) Put(_ context.Context, key, localPath string, _ int64, _ string) error {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if w.s.failKey != "" && strings.Contains(key, w.s.failKey) {
		return errors.New("synthetic upload failure")
	}
	if _, ok := w.s.objects[key]; ok {
		return fmt.Errorf("%s exists (write-once)", key)
	}
	raw, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	w.s.objects[key] = raw

	return nil
}
func (memReader) Principal() string { return "a1-synthetic-reader" }
func (r memReader) Open(_ context.Context, key string) (io.ReadCloser, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	raw, ok := r.s.objects[key]
	if !ok {
		return nil, fmt.Errorf("%s not found", key)
	}

	return io.NopCloser(bytes.NewReader(append([]byte(nil), raw...))), nil
}

// templateInvoker stands in for the pinned external tools: it writes the
// sealed Day 8 K-H0 report and record (externaldq testdata), re-bound to the
// slot's identities as the real tools would produce them for this stage.
// mode: "" eligible, "ineligible", "missing" (writes nothing).
type templateInvoker struct {
	mode  string
	calls int
}

func (ti *templateInvoker) Run(_ context.Context, inv externaldq.Invocation) (externaldq.Outputs, error) {
	ti.calls++
	o, err := externaldq.Plan(inv)
	if err != nil || ti.mode == "missing" {
		return o, err
	}
	if err := os.MkdirAll(inv.OutDir, 0o700); err != nil {
		return o, err
	}
	read := func(name string) map[string]any {
		raw, err := os.ReadFile(filepath.Join("..", "externaldq", "testdata", "v1-K-H0", name))
		if err != nil {
			panic(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(err)
		}
		return m
	}
	x := inv.Expect
	ids := map[string]any{"episode_id": x.EpisodeID, "world_bundle_sha256": x.WorldBundleSHA256, "cluster_uid": x.ClusterUID,
		"gate_sha256": x.GateSHA256, "source_revision": x.SourceRevision, "runtime_image_digest": x.ImageDigest, "sha256sums_sha256": x.StageSealSHA256}
	dq := read("dq.json")
	for k, v := range dq["identities"].(map[string]any) {
		if _, set := ids[k]; !set {
			ids[k] = v
		}
	}
	dq["identities"] = ids
	dqRaw, _ := json.MarshalIndent(dq, "", " ")
	if err := os.WriteFile(o.DQOutputPath, dqRaw, 0o600); err != nil {
		return o, err
	}
	el := read("eligibility.json")
	el["identities"] = ids
	el["expected_identity"] = map[string]any{"episode_id": x.EpisodeID, "bundle": x.WorldBundleSHA256, "source": x.SourceRevision, "gate": x.GateSHA256, "image": x.ImageDigest}
	el["stage_seal_sha256"] = x.StageSealSHA256
	val := el["validator"].(map[string]any)
	argv := val["argv"].([]any)
	for i := range argv {
		if argv[i] == "--expect-cluster-uid" && i+1 < len(argv) {
			argv[i+1] = x.ClusterUID
		}
	}
	sum := sha256.Sum256(dqRaw)
	val["output_sha256"] = hex.EncodeToString(sum[:])
	if ti.mode == "ineligible" {
		el["training_eligibility"] = externaldq.ExternalIneligible
		el["reasons"] = []any{"SYNTHETIC_EXTERNAL_REFUSAL"}
	}
	elRaw, _ := json.MarshalIndent(el, "", " ")

	return o, os.WriteFile(o.EligibilityOutputPath, elRaw, 0o600)
}

// stageQualifier is a SYNTHETIC Gate-A stage writer (a port of slotgatea's
// own SYNTHETIC test helpers): it issues a canonical qualification receipt
// for the slot's binding with the qualification package's builders over
// provider.Fake and writes the sealed Day 8 stage layout. corrupt edits a
// document after sealing (G03); advance moves the controller clock first
// (budget tests).
type stageQualifier struct {
	clock   *campaignrun.FakeClock
	corrupt bool
	advance time.Duration
	calls   int
}

func (q *stageQualifier) Qualify(_ context.Context, req slotgatea.Request) error {
	q.calls++
	if q.advance > 0 {
		<-q.clock.After(q.advance)
	}
	got := req.Want
	issuedAt := q.clock.Now()
	att := "gatea-" + hx2([]byte(got.ActuatorID+"|"+got.Target.Service+"|"+got.WorldBundleSHA256))
	receipt, err := synReceipt(got, att, issuedAt)
	if err != nil {
		return err
	}
	build := map[string]string{"ArenaGateSHA256": got.BuildSHA256, "GeneratorSHA": got.Revision, "KubeContext": got.KubeContext, "ClusterUID": got.ClusterUID}
	identity := map[string]any{"build": build, "world_bundle_sha256": got.WorldBundleSHA256, "regime": "synthetic"}
	inst := string(fault.IdempotencyKeyFor(att, got.ActuatorID))
	ns, ref := "arena-d9-synthetic", "target/slot-gatea"
	doc := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	docs := map[string][]byte{
		slotgatea.DocResult: doc(map[string]any{"schema": "synthetic", "result": "COMPLETE",
			"guard": map[string]any{"outcome": "EXPERIMENT_EXITED", "cleanup_verified": true}, "namespace_present_after": false}),
		slotgatea.DocQualSteps: doc(map[string]any{"schema": "synthetic", "steps": []map[string]any{
			{"name": "WORLD_IDENTITY", "world_bundle_sha256": got.WorldBundleSHA256}, {"name": "QUALIFY_RETURNED", "exit": 0},
			{"name": "RECEIPT", "sha256": hx2(receipt), "result": "QUALIFIED"}, {"name": "DONE", "exit": 0}}}),
		slotgatea.DocAttemptBinding: doc(map[string]any{"attempt_id": att, "actuator_instance": inst, "binding": map[string]any{
			"family": got.Family, "actuator_id": got.ActuatorID, "target_identity": identity, "namespace": ns, "target_ref": ref,
			"params": got.Params, "attempt_id": att, "actuator_instance": inst}}),
		slotgatea.DocTarget: doc(map[string]any{"ref": ref, "target": map[string]any{"kind": got.Target.Kind, "namespace": ns,
			"deployment": got.Target.Service, "slot": got.Target.Slot, "container": "arena-node"}, "identity": identity}),
		slotgatea.ReceiptDoc(got.ActuatorID): receipt,
	}
	var paths []string
	for p := range docs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var seal strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&seal, "%s  ./%s\n", hx2(docs[p]), p)
	}
	docs[slotgatea.DocSeal] = []byte(seal.String())
	if q.corrupt {
		docs[slotgatea.DocResult] = append(docs[slotgatea.DocResult], ' ')
	}
	for p, b := range docs {
		fp := filepath.Join(req.EvidenceDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(fp), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(fp, b, 0o600); err != nil {
			return err
		}
	}

	return nil
}

func synReceipt(got slotgatea.Binding, episodeID string, issuedAt time.Time) ([]byte, error) {
	now := issuedAt.Add(-5 * time.Minute)
	clock := func() time.Time { return now }
	f := provider.NewFake(clock)
	fam, ok := slotgatea.FamilyFor(got.ActuatorID)
	if !ok {
		return nil, fmt.Errorf("unknown actuator %s", got.ActuatorID)
	}
	ref := provider.Ref("target/slot-gatea")
	if err := f.AddTarget(ref, fam.ProviderKind); err != nil {
		return nil, err
	}
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: f, Now: clock}
	if err := actuator.RegisterAll(reg, env); err != nil {
		return nil, err
	}
	rep, err := actuator.Qualify(context.Background(), got.ActuatorID, actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: ref, Now: clock,
		EpisodeID: episodeID, Params: got.Params, Traffic: func(context.Context, actuator.Phase) error {
			f.Exercise(ref, 5)
			now = now.Add(time.Second)
			return nil
		}})
	if err != nil || !rep.Passed {
		return nil, fmt.Errorf("synthetic qualification did not pass: %v", err)
	}
	att, ok := rep.Attestation()
	if !ok {
		return nil, errors.New("no attestation")
	}
	r, err := qualification.Issue(att, got.QualificationBinding(), issuedAt)
	if err != nil {
		return nil, err
	}

	return r.Canonical()
}

// d9Harness is one offline D9 pilot production root.
type d9Harness struct {
	*harness
	pilot   production.PilotSealed
	d9      *D9
	guard   *fakeGuard
	store   *memStore
	invoker *templateInvoker
}

// preregisteredPilot is the sealed pilot authority with a SYNTHETIC human
// pre-registered slot budget (the embedded authority's budget is UNSET and
// never runs, P1-A3-9). Decoded through production.DecodePilot, so every
// authority invariant still holds; its SHA-256 differs from the embedded one.
func preregisteredPilot(t *testing.T, gateA, slot, inter, epoch int64) production.PilotSealed {
	t.Helper()
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["slot_budget"] = map[string]any{"status": production.SlotBudgetPreregistered, "gate_a_max_seconds": gateA, "slot_max_seconds": slot,
		"inter_slot_max_seconds": inter, "epoch_max_seconds": epoch, "human_preregistration_sha256": hx("SYNTHETIC test pre-registration")}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatalf("synthetic pre-registered pilot: %v", err)
	}

	return p
}

// newD9Harness: authorization HEALTHY + the given pilot families (sorted),
// SKIP_RECORDED for the fault slots it does not admit.
// measuredDQ is a with its tool files in dir measured (our own tool source is
// measured, never pinned in source: Rule 6).
func measuredDQ(t testing.TB, a externaldq.Authority, dir string) externaldq.Authority {
	t.Helper()
	m, err := externaldq.MeasureTools(a, dir)
	if err != nil {
		t.Fatal(err)
	}

	return m
}

func newD9Harness(t *testing.T, families []string) *d9Harness {
	t.Helper()
	// Pre-registered (SYNTHETIC) budget: worst case of HEALTHY + one fault
	// family fits the 8 h cap (episodes are bounded at 3600 s anyway).
	pilot := preregisteredPilot(t, 3000, 3600, 300, 28800)
	view := PilotView(pilot)
	h := &harness{t: t, root: filepath.Join(t.TempDir(), "d9-pilot-root"), s: view}
	h.sim = NewSim(view, testRuntime, testCanary)
	h.sim.Pilot = &pilot.Authority
	h.recDir = filepath.Join(t.TempDir(), "unused-receipts")
	modes := []factory.EpisodeMode{factory.EpisodeModeHealthy}
	if len(families) > 0 {
		modes = append(modes, factory.EpisodeModeControlledFault)
	}
	h.auth = Authorization{Schema: AuthorizationSchema, Mode: ModeDryRun, CampaignID: view.Authority.CampaignID, ProductionAuthoritySHA256: pilot.SHA256,
		Runtime: testRuntime, Binaries: testBinaries, EpisodeModes: modes, FaultFamilies: families, ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded,
		QualificationMode: "NONE", FirstSequence: 1, AuthorizedBy: "test-human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	if len(families) > 0 {
		h.auth.CanaryReviewRef = "d9-pilot-authority/canary/REVIEW.md"
	}
	h.raw, _ = json.Marshal(h.auth)
	h.sha = hx2(h.raw)
	tools, _ := filepath.Abs(filepath.Join("..", "..", "..", "..", "tools", "data-quality", "v1"))
	d := &d9Harness{harness: h, pilot: pilot, guard: &fakeGuard{verdicts: map[string]guardbridge.Verdict{}}, store: &memStore{objects: map[string][]byte{}},
		invoker: &templateInvoker{}}
	d.d9 = &D9{Pilot: pilot, KubeContext: d9KubeContext, ExternalDQ: d.invoker, DQAuthority: measuredDQ(t, externaldq.AuthorityV1(), tools), Python: "/usr/bin/python3",
		DQToolDir: tools, Guard: d.guard, Uploader: memWriter{d.store}, Reader: memReader{d.store}, UploadPrefix: "train-a1-synthetic",
		EvaluatorPrivatePrefix: "evaluator-private-a1-synthetic"}

	return d
}

func (d *d9Harness) cfg(mutate func(*Config)) func(*Config) {
	return func(c *Config) {
		ref, _ := filepath.Abs(filepath.Join("..", "production", "novelty", "topology-reference-set-pre-v4.json"))
		c.Params, c.D9, c.ReceiptDir = nil, d.d9, ""
		c.Reference = factory.ReferenceSetSelection{Mode: factory.ReferenceSetFile, Path: ref, SHA256: d9RefSetSHA}
		if mutate != nil {
			mutate(c)
		}
	}
}

func (d *d9Harness) runD9(stopAfter int, mutate func(*Config)) (Result, error) {
	return d.run(stopAfter, d.cfg(mutate))
}

// slotSeq returns the pilot sequence of the first template slot with mode
// (and family, when given).
func (d *d9Harness) slotSeq(mode factory.EpisodeMode, family string) int64 {
	d.t.Helper()
	tmpl, err := d.pilot.Authority.Template(1)
	if err != nil {
		d.t.Fatal(err)
	}
	for _, s := range tmpl {
		if s.EpisodeMode == mode && (family == "" || s.FaultFamily == family) {
			return s.Sequence
		}
	}
	d.t.Fatalf("no %s %s slot", mode, family)

	return 0
}

func (d *d9Harness) entries(kind string) []Entry {
	d.t.Helper()
	_, l, err := Status(d.root, ModeDryRun)
	if err != nil {
		d.t.Fatal(err)
	}
	var out []Entry
	for _, e := range l.Entries() {
		if e.Kind == kind {
			out = append(out, e)
		}
	}

	return out
}

func (d *d9Harness) layout() production.Layout { return production.Layout{Root: d.root} }

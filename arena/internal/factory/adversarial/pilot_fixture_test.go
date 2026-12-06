// Pilot wiring fixture. Built only from exported seams:
// productionrun.{D9, PilotView, GuardSource, Sim}, production.LoadPilot,
// slotgatea, externaldq, guardbridge, custody, slotbudget. Every double is
// SYNTHETIC: nothing here is live Gate-A, a live guard, a live external DQ
// run or a live off-VM upload (all NOT_EXECUTED). The build tag keeps the
// default suite compiling on pre-D9 checkouts (IC1).
package adversarial

import (
	"bytes"
	"context"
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
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotbudget"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// ----- guard double -----

type a7Guard struct {
	mu       sync.Mutex
	verdicts map[string]guardbridge.Verdict // per step
	live     error
	liveOnce bool // live error only while the episode runs
	episode  bool
}

func (g *a7Guard) Live(int64, string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.liveOnce && !g.episode {
		return nil
	}
	return g.live
}

func (g *a7Guard) Verdict(_ int64, step string, _, _ time.Time) guardbridge.Verdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	if v, ok := g.verdicts[step]; ok {
		return v
	}
	return guardbridge.Verdict{Outcome: guardbridge.OutcomeExited, CleanupVerified: true}
}

// ----- off-VM store double -----

type a7Store struct {
	mu      sync.Mutex
	objects map[string][]byte
	// writer behaviour
	dropPut bool // Put returns nil but stores nothing
	// reader behaviour
	corruptRead bool // flip one byte on read
	writerName  string
	readerName  string
}

func newStore() *a7Store {
	return &a7Store{objects: map[string][]byte{}, writerName: "a7-synthetic-writer", readerName: "a7-synthetic-reader"}
}

type a7Writer struct{ s *a7Store }
type a7Reader struct{ s *a7Store }

func (w a7Writer) Principal() string { return w.s.writerName }
func (w a7Writer) Put(_ context.Context, key, localPath string, _ int64, _ string) error {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if _, ok := w.s.objects[key]; ok {
		return fmt.Errorf("%s exists (write-once)", key)
	}
	raw, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	if !w.s.dropPut {
		w.s.objects[key] = raw
	}
	return nil
}
func (r a7Reader) Principal() string { return r.s.readerName }
func (r a7Reader) Open(_ context.Context, key string) (io.ReadCloser, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	raw, ok := r.s.objects[key]
	if !ok {
		return nil, fmt.Errorf("%s not found", key)
	}
	out := append([]byte(nil), raw...)
	if r.s.corruptRead && len(out) > 0 {
		out[0] ^= 0x01
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

func (s *a7Store) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var k []string
	for key := range s.objects {
		k = append(k, key)
	}
	sort.Strings(k)
	return k
}

// ----- external DQ invoker double -----

// a7Invoker writes the sealed Day 8 K-H0 DQ report and eligibility record
// (externaldq testdata) re-bound to the slot's identities, as the pinned
// tools would for this stage. mode: "" eligible, "ineligible", "missing"
// (writes nothing), "error" (returns an error, writes nothing).
type a7Invoker struct {
	mode  string
	calls int
}

func (ti *a7Invoker) Run(_ context.Context, inv externaldq.Invocation) (externaldq.Outputs, error) {
	ti.calls++
	o, err := externaldq.Plan(inv)
	if err != nil {
		return o, err
	}
	switch ti.mode {
	case "missing":
		return o, nil
	case "error":
		return externaldq.Outputs{}, errors.New("a7 synthetic invoker failure")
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
	val["output_sha256"] = sha(dqRaw)
	if ti.mode == "ineligible" {
		el["training_eligibility"] = externaldq.ExternalIneligible
		el["reasons"] = []any{"A7_SYNTHETIC_EXTERNAL_REFUSAL"}
	}
	elRaw, _ := json.MarshalIndent(el, "", " ")
	return o, os.WriteFile(o.EligibilityOutputPath, elRaw, 0o600)
}

// ----- Gate-A qualifier double -----

// a7Qualifier writes a SYNTHETIC Day 8 Gate-A stage for the requested
// binding: a canonical qualification receipt issued with the exported
// qualification builders over provider.Fake, plus the stage documents and
// their SHA256SUMS seal. Knobs let a control make the stage lie.
type a7Qualifier struct {
	clock *campaignrun.FakeClock
	mu    sync.Mutex
	calls map[int64]int // by request (counted per call)
	total int

	fail        error                      // Qualify returns this, writes nothing
	nothing     bool                       // returns nil, writes nothing
	mutate      func(b *slotgatea.Binding) // the stage is bound to this instead of Want
	corrupt     bool                       // edit a document after sealing
	projection  bool                       // write json.Compact(receipt) instead of the canonical bytes
	issuedShift time.Duration              // receipt issued_at = now + shift
	advance     time.Duration              // move the clock first (budget)
	after       func(dir string)           // runs after the stage is written
	byWorld     map[string]int             // calls per world bundle
	lastWant    *slotgatea.Binding
}

func newQualifier(c *campaignrun.FakeClock) *a7Qualifier {
	return &a7Qualifier{clock: c, calls: map[int64]int{}, byWorld: map[string]int{}}
}

func (q *a7Qualifier) Qualify(_ context.Context, req slotgatea.Request) error {
	q.mu.Lock()
	q.total++
	q.byWorld[req.Want.WorldBundleSHA256]++
	w := req.Want
	q.lastWant = &w
	q.mu.Unlock()
	if q.advance > 0 {
		<-q.clock.After(q.advance)
	}
	if q.fail != nil {
		return q.fail
	}
	if q.nothing {
		return nil
	}
	got := req.Want
	got.Params = cloneParams(req.Want.Params)
	if q.mutate != nil {
		q.mutate(&got)
	}
	issuedAt := q.clock.Now().Add(q.issuedShift)
	att := "gatea-" + sha([]byte(got.ActuatorID+"|"+got.Target.Service+"|"+got.WorldBundleSHA256+"|a7"))
	receipt, err := a7Receipt(got, att, issuedAt)
	if err != nil {
		return err
	}
	if q.projection {
		var c bytes.Buffer
		_ = json.Compact(&c, receipt)
		receipt = c.Bytes()
	}
	build := map[string]string{"ArenaGateSHA256": got.BuildSHA256, "GeneratorSHA": got.Revision, "KubeContext": got.KubeContext, "ClusterUID": got.ClusterUID}
	identity := map[string]any{"build": build, "world_bundle_sha256": got.WorldBundleSHA256, "regime": "a7-synthetic"}
	inst := string(fault.IdempotencyKeyFor(att, got.ActuatorID))
	ns, ref := "arena-a7-synthetic", "target/slot-gatea"
	doc := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	docs := map[string][]byte{
		slotgatea.DocResult: doc(map[string]any{"schema": "synthetic", "result": "COMPLETE",
			"guard": map[string]any{"outcome": "EXPERIMENT_EXITED", "cleanup_verified": true}, "namespace_present_after": false}),
		slotgatea.DocQualSteps: doc(map[string]any{"schema": "synthetic", "steps": []map[string]any{
			{"name": "WORLD_IDENTITY", "world_bundle_sha256": got.WorldBundleSHA256}, {"name": "QUALIFY_RETURNED", "exit": 0},
			{"name": "RECEIPT", "sha256": sha(receipt), "result": "QUALIFIED"}, {"name": "DONE", "exit": 0}}}),
		slotgatea.DocAttemptBinding: doc(map[string]any{"attempt_id": att, "actuator_instance": inst, "binding": map[string]any{
			"family": got.Family, "actuator_id": got.ActuatorID, "target_identity": identity, "namespace": ns, "target_ref": ref,
			"params": got.Params, "attempt_id": att, "actuator_instance": inst}}),
		slotgatea.DocTarget: doc(map[string]any{"ref": ref, "target": map[string]any{"kind": got.Target.Kind, "namespace": ns,
			"deployment": got.Target.Service, "slot": got.Target.Slot, "container": "arena-node"}, "identity": identity}),
		slotgatea.ReceiptDoc(req.Want.ActuatorID): receipt,
	}
	var paths []string
	for p := range docs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var seal strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&seal, "%s  ./%s\n", sha(docs[p]), p)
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
	if q.after != nil {
		q.after(req.EvidenceDir)
	}
	return nil
}

func cloneParams(m map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// a7Receipt issues a canonical qualification receipt for got.
func a7Receipt(got slotgatea.Binding, episodeID string, issuedAt time.Time) ([]byte, error) {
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
	params := got.Params
	if len(params) != len(fam.Params) {
		// A stage that lies about its params still needs a passing harness
		// run; qualify at the declared params and bind the lie afterwards.
		params = map[string]int64{}
		for n, bd := range fam.Params {
			params[n] = bd.Min
		}
	}
	rep, err := actuator.Qualify(context.Background(), got.ActuatorID, actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: ref, Now: clock,
		EpisodeID: episodeID, Params: params, Traffic: func(context.Context, actuator.Phase) error {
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

// ----- D9 production root -----

type d9fx struct {
	*fx
	pilot production.PilotSealed
	d9    *productionrun.D9
	guard *a7Guard
	store *a7Store
	inv   *a7Invoker
	q     *a7Qualifier
	ref   factory.ReferenceSetSelection
}

// ----- TEST-ONLY pilot authority variant -----
//
// Authority revision 2 leaves slot_budget UNSET_PENDING_HUMAN_PREREGISTRATION
// and the controller refuses every pilot authorization until a human
// pre-registers it (P1-A3-9). To drive the wired controller offline the
// fixture decodes, IN MEMORY ONLY, a TEST-ONLY copy of the embedded authority
// whose slot_budget carries A7 SYNTHETIC values. It is NOT a human
// pre-registration and must never be used as one:
//   - the values are deliberately odd (4111/5999/599/28799 s) so they cannot
//     be mistaken for the c5 bounds or for any human choice;
//   - the pre-registration digest is the sha256 of a sentence saying so;
//   - nothing is written to disk (not even under t.TempDir());
//   - the variant's authority sha256 differs from the sealed one, so no
//     authorization pinned to it can ever authorize the sealed authority;
//   - every use asserts the embedded authority bytes are unchanged.
const (
	a7TestOnlyBudgetStatement = "A7 TEST-ONLY SYNTHETIC SLOT BUDGET - NOT A HUMAN PRE-REGISTRATION - OFFLINE NEGATIVE CONTROLS ONLY"
	a7TestOnlyGateAMaxS       = 4111
	a7TestOnlySlotMaxS        = 5999
	a7TestOnlyInterSlotMaxS   = 599
	a7TestOnlyEpochMaxS       = 28799
)

// testOnlyPilot returns the TEST-ONLY variant and the embedded authority.
func testOnlyPilot(t *testing.T) (variant, embedded production.PilotSealed) {
	t.Helper()
	embedded, err := production.LoadPilot()
	if err != nil {
		t.Fatalf("LoadPilot: %v", err)
	}
	before := sha(embedded.Raw)
	var m map[string]any
	if err := json.Unmarshal(embedded.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["slot_budget"] = map[string]any{"status": production.SlotBudgetPreregistered,
		"gate_a_max_seconds": a7TestOnlyGateAMaxS, "slot_max_seconds": a7TestOnlySlotMaxS,
		"inter_slot_max_seconds": a7TestOnlyInterSlotMaxS, "epoch_max_seconds": a7TestOnlyEpochMaxS,
		"human_preregistration_sha256": sha([]byte(a7TestOnlyBudgetStatement))}
	raw, _ := json.MarshalIndent(m, "", "  ")
	variant, err = production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatalf("TEST-ONLY pilot variant: %v", err)
	}
	again, err := production.LoadPilot()
	if err != nil || sha(again.Raw) != before || variant.SHA256 == embedded.SHA256 {
		t.Fatalf("TEST-ONLY variant must not alter or alias the embedded authority (embedded unchanged=%t, distinct sha=%t)",
			err == nil && sha(again.Raw) == before, variant.SHA256 != embedded.SHA256)
	}
	return variant, embedded
}

// tightBudget is an operator budget tighter than the TEST-ONLY authority
// budget (4111/5999/599/28799 s).
func tightBudget() slotbudget.Budget {
	return slotbudget.Budget{GateAMax: 3000 * time.Second, SlotMax: 3600 * time.Second, InterSlotMax: 300 * time.Second,
		EpochMax: 28740 * time.Second, Disk: slotbudget.DiskFloors{HardStopBytes: 60 << 30, PauseAtBoundaryBytes: 80 << 30, PerSlotWorstBytes: 1 << 30}}
}

// newD9Fx: an offline D9 pilot root. Authorization: HEALTHY plus families
// (SKIP_RECORDED for the fault slots it does not admit).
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

func newD9Fx(t *testing.T, families []string) *d9fx {
	t.Helper()
	pilot, _ := testOnlyPilot(t)
	return newD9FxWith(t, families, pilot)
}

// newD9FxWith builds the root on a given pilot authority (the embedded one
// for the P1-A3-9 control).
func newD9FxWith(t *testing.T, families []string, pilot production.PilotSealed) *d9fx {
	t.Helper()
	view := productionrun.PilotView(pilot)
	f := &fx{t: t, sealed: view, root: filepath.Join(t.TempDir(), "a7-d9-root"), recDir: filepath.Join(t.TempDir(), "a7-unused-receipts"),
		families: families}
	modes := []factory.EpisodeMode{factory.EpisodeModeHealthy}
	if len(families) > 0 {
		modes = append(modes, factory.EpisodeModeControlledFault)
	}
	f.auth = productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeDryRun, CampaignID: view.Authority.CampaignID,
		ProductionAuthoritySHA256: pilot.SHA256, Runtime: a7Runtime, Binaries: a7Binaries, EpisodeModes: modes, FaultFamilies: families,
		GateAReceipts: map[string]string{}, QualificationReceipts: map[string]string{},
		ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded, QualificationMode: string(factory.QualificationNone), FirstSequence: 1,
		AuthorizedBy: a7Human, AuthorizedAt: a7T0.Add(time.Hour)}
	if len(families) > 0 {
		f.auth.CanaryReviewRef = "a7-synthetic/d9/canary/REVIEW.md"
	}
	f.sealAuth()
	f.sim = productionrun.NewSim(view, a7Runtime, a7Canary)
	f.sim.Pilot = &pilot.Authority
	f.gate = newIdleGate(f.sim.Clock)
	f.Observer, f.Evidence = f.sim, f.sim
	f.Runner = gatedRunner{g: f.gate, inner: f.sim}
	f.Alive = func(campaignrun.LockInfo) bool { return false }

	refPath, _ := filepath.Abs(filepath.Join("..", "production", "novelty", "topology-reference-set-pre-v4.json"))
	refRaw, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatalf("reference set: %v", err)
	}
	tools, _ := filepath.Abs(filepath.Join("..", "..", "..", "..", "tools", "data-quality", "v1"))
	d := &d9fx{fx: f, pilot: pilot, guard: &a7Guard{verdicts: map[string]guardbridge.Verdict{}}, store: newStore(), inv: &a7Invoker{},
		ref: factory.ReferenceSetSelection{Mode: factory.ReferenceSetFile, Path: refPath, SHA256: sha(refRaw)}}
	d.q = newQualifier(f.sim.Clock)
	d.d9 = &productionrun.D9{Pilot: pilot, KubeContext: a7KubeContext, GateA: d.q, ExternalDQ: d.inv, DQAuthority: measuredDQ(t, externaldq.AuthorityV1(), tools),
		Python: "/usr/bin/python3", DQToolDir: tools, Budget: tightBudget(), Guard: d.guard, Uploader: a7Writer{d.store}, Reader: a7Reader{d.store},
		UploadPrefix: "a7-synthetic-offvm"}
	return d
}

func (d *d9fx) cfg(mutate func(*productionrun.Config)) func(*productionrun.Config) {
	return func(c *productionrun.Config) {
		c.Params, c.D9, c.ReceiptDir, c.Reference = nil, d.d9, "", d.ref
		if mutate != nil {
			mutate(c)
		}
	}
}

func (d *d9fx) runD9(stopAfter int, mutate func(*productionrun.Config)) (productionrun.Result, error) {
	return d.run(stopAfter, d.cfg(mutate))
}

// outcomeD9 runs once and summarises.
func (d *d9fx) outcomeD9(t *testing.T, stopAfter int, mutate func(*productionrun.Config)) outcome {
	t.Helper()
	return runOutcome(t, d.fx, stopAfter, d.cfg(mutate))
}

// pilotSeq returns the first template slot with mode (and family).
func (d *d9fx) pilotSeq(mode factory.EpisodeMode, family string) int64 {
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
	d.t.Skipf("BLOCKED: no %s %s pilot slot", mode, family)
	return 0
}

// kinds lists the ledger kinds recorded for seq, in order.
func (d *d9fx) kinds(seq int64) []string {
	_, l, err := d.status()
	if err != nil {
		return []string{"<status error: " + err.Error() + ">"}
	}
	var out []string
	for _, e := range l.Entries() {
		if e.Sequence == seq && e.Kind != productionrun.KindObservation {
			out = append(out, e.Kind)
		}
	}
	return out
}

func (d *d9fx) ledgerLen() int {
	_, l, err := d.status()
	if err != nil || l == nil {
		return -1
	}
	return l.Len()
}

func (d *d9fx) entry(seq int64, kind string) (productionrun.Entry, bool) {
	_, l, err := d.status()
	if err != nil {
		return productionrun.Entry{}, false
	}
	var got productionrun.Entry
	ok := false
	for _, e := range l.Entries() {
		if e.Sequence == seq && e.Kind == kind {
			got, ok = e, true
		}
	}
	return got, ok
}

func (d *d9fx) closing(seq int64) string {
	st, _, err := d.status()
	if err != nil {
		return "<status error>"
	}
	g := st.Gen(seq)
	if g == nil || g.Closing == nil {
		return "<open>"
	}
	return g.Closing.Outcome + "/" + g.Closing.OutcomeClass + "/" + string(g.Closing.StopRule)
}

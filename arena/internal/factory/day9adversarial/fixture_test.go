package day9adversarial

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Synthetic identities owned by A7 (deliberately not the authors' fixture
// values). None of them names a real build, cluster or ledger.
var (
	a7Runtime = production.Runtime{GeneratorSHA: strings.Repeat("a7", 20),
		ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
		ArenaImageDigest:     "sha256:" + strings.Repeat("7a", 32)}
	a7Binaries = productionrun.Binaries{ArenaGateSHA256: strings.Repeat("b1", 32), ArenaCtlSHA256: strings.Repeat("b2", 32),
		ArenaProductionSHA256: strings.Repeat("b3", 32)}
	a7Canary = canary.Authority{SourceManifestSHA256: strings.Repeat("c4", 32), ArenaGateSHA256: strings.Repeat("b1", 32),
		ArenaCtlSHA256: strings.Repeat("b2", 32), RuntimeImageID: "sha256:" + strings.Repeat("c5", 32),
		FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a7-frozen"}}}
	a7GateBuild   = qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("b1", 32), VCSRevision: strings.Repeat("a7", 20), GoVersion: "go1.22.12"}
	a7KubeContext = "kind-arena-day6"
	a7Human       = "a7-synthetic-human"
	a7T0          = time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
)

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func hsum(parts ...string) string { return sha([]byte(strings.Join(parts, "\x00"))) }

func h64(parts ...string) uint64 {
	s := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return binary.BigEndian.Uint64(s[:8])
}

// a7Judge: every candidate eligible, seed-derived fingerprints (novel with
// overwhelming probability) and generous targets for every wave-1 family.
type a7Judge struct{ families []production.FaultFamily }

func (j a7Judge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	s := strconv.FormatInt(seed, 10)
	n := func(k string, m uint64) int { return int(h64("a7", k, regime, s) % m) }
	fp := factory.TopologyFingerprint{Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hsum("x", regime, s),
		NormalizedTopologyFingerprint: hsum("n", regime, s), Features: factory.TopologyFeatures{ServiceCount: 8 + n("sc", 50), EdgeCount: 8 + n("ec", 90),
			SyncEdgeCount: 4 + n("se", 70), GraphDepth: 2 + n("gd", 25), MaxFanIn: 1 + n("fi", 9), MaxFanOut: 1 + n("fo", 9), QueueCount: n("q", 7),
			FanInHistogram: map[string]int{"1": n("h1", 25)}, FanOutHistogram: map[string]int{"1": n("h2", 25)}, WeisfeilerLehmanSHA: hsum("wl", regime, s)}}
	out := production.Judgment{Verdict: production.VerdictEligible, TargetMilliRPS: 4000, TargetPeakMilliRPS: 4000, SafePeakMilliRPS: 9000,
		WorldBundleSHA256: hsum("bundle", regime, s, profile), MaterializedBundleSHA256: hsum("mat", regime, s, profile), Fingerprint: &fp}
	for i := 0; i < 3; i++ {
		svc := fmt.Sprintf("svc-%03d", 1+int(h64("svc", s, strconv.Itoa(i))%30))
		for _, f := range j.families {
			slot := ""
			switch f.Family {
			case "DB_LOCK_CONTENTION":
				slot = "d0"
			case "REDIS_SLOW":
				slot = "d1"
			}
			out.Targets = append(out.Targets, production.TargetFact{Family: f.Family, Service: svc, Slot: slot, ExpectedRPS: 5,
				MinCallerTimeoutMs: 5000, WorstCallLatencyMs: 10})
		}
	}

	return out, nil
}

// receiptSet is one Gate-A credential per actuator, issued for a binding.
type receiptSet struct {
	canonical  map[string][]byte // actuator -> canonical credential bytes
	projection map[string][]byte // actuator -> json.Compact(canonical)
}

func issueReceipts(t *testing.T, ids []string, b qualification.Binding) receiptSet {
	t.Helper()
	rs := receiptSet{canonical: map[string][]byte{}, projection: map[string][]byte{}}
	for _, id := range ids {
		raw, err := productionrun.SimReceipt(id, b)
		if err != nil {
			t.Fatalf("SimReceipt %s: %v", id, err)
		}
		var c bytes.Buffer
		if err := json.Compact(&c, raw); err != nil {
			t.Fatal(err)
		}
		rs.canonical[id], rs.projection[id] = raw, c.Bytes()
	}

	return rs
}

func a7Binding(clusterUID string) qualification.Binding {
	return qualification.Binding{Build: a7GateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: a7KubeContext, ClusterUID: clusterUID}}
}

// idleGate makes the fake clock deterministic: After() advances logical time
// only once the episode runner is idle (bounded by a real-time cap), so the
// eager sim clock can never outrun a still-writing runner (the known IC1
// H24 RUNAWAY_EPISODE flake).
type idleGate struct {
	clock   *campaignrun.FakeClock
	mu      sync.Mutex
	running int
	idle    *sync.Cond
}

func newIdleGate(c *campaignrun.FakeClock) *idleGate {
	g := &idleGate{clock: c}
	g.idle = sync.NewCond(&g.mu)
	return g
}

func (g *idleGate) enter() { g.mu.Lock(); g.running++; g.mu.Unlock() }
func (g *idleGate) leave() { g.mu.Lock(); g.running--; g.idle.Broadcast(); g.mu.Unlock() }

func (g *idleGate) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		g.mu.Lock()
		for g.running > 0 && time.Now().Before(deadline) {
			g.mu.Unlock()
			time.Sleep(200 * time.Microsecond)
			g.mu.Lock()
		}
		g.mu.Unlock()
		ch <- <-g.clock.After(d)
	}()

	return ch
}

type gatedRunner struct {
	g     *idleGate
	inner productionrun.Runner
}

func (r gatedRunner) Run(ctx context.Context, p production.SlotPlan) error {
	r.g.enter()
	defer r.g.leave()
	return r.inner.Run(ctx, p)
}

// fx is one offline production root built only from exported API.
type fx struct {
	t        *testing.T
	root     string
	sealed   production.Sealed
	params   *production.SealedParametersFile
	sim      *productionrun.Sim
	gate     *idleGate
	recDir   string
	receipts receiptSet
	auth     productionrun.Authorization
	authRaw  []byte
	authSHA  string
	families []string

	// Overridable collaborators (default: the sim).
	Observer productionrun.Observer
	Runner   productionrun.Runner
	Evidence productionrun.Evidence
	Alive    campaignrun.Liveness
}

type fxOpt struct {
	modes    []factory.EpisodeMode
	families []string // nil = every wave-1 family of the sealed authority
	policy   string
	// receiptBinding overrides the binding the receipts are issued for.
	receiptBinding *qualification.Binding
	// paramsMutate edits the sealed parameters before they are decoded.
	paramsMutate func(*production.SealedParameters)
}

func healthyOnly() fxOpt {
	return fxOpt{modes: []factory.EpisodeMode{factory.EpisodeModeHealthy}, families: []string{}, policy: production.SlotPolicySkipRecorded}
}

func allModes() fxOpt {
	return fxOpt{modes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, policy: production.SlotPolicyPause}
}

func newFx(t *testing.T, o fxOpt) *fx {
	t.Helper()
	s, err := production.Load()
	if err != nil {
		t.Fatalf("production.Load: %v", err)
	}
	f := &fx{t: t, sealed: s, root: filepath.Join(t.TempDir(), "a7-production-root"), recDir: filepath.Join(t.TempDir(), "a7-receipts")}
	if err := os.MkdirAll(f.recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	all := []string{}
	for _, fam := range s.Authority.FaultFamilies {
		all = append(all, fam.Family)
	}
	sort.Strings(all)
	fams := o.families
	if fams == nil {
		fams = all
	}
	f.families = fams
	ids := []string{}
	for _, name := range all {
		fam, _ := s.Authority.Family(name)
		ids = append(ids, fam.ActuatorID)
	}
	b := a7Binding(s.Authority.Cohort.KubeSystemUID)
	if o.receiptBinding != nil {
		b = *o.receiptBinding
	}
	f.receipts = issueReceipts(t, ids, b)

	p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: production.CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: a7Binaries.ArenaGateSHA256, GeneratorSHA: a7Runtime.GeneratorSHA, KubeContext: a7KubeContext,
		ClusterUID: s.Authority.Cohort.KubeSystemUID, SealedBy: a7Human, SealedAt: a7T0}
	for _, name := range all {
		fam, _ := s.Authority.Family(name)
		p.Families = append(p.Families, production.SealedFamily{Family: name, ActuatorID: fam.ActuatorID, Params: fam.Ladder[0], LadderIndex: 0,
			ReceiptSHA256: sha(f.receipts.projection[fam.ActuatorID]), CalibrationSHA256: hsum("a7-calibration", name)})
	}
	if o.paramsMutate != nil {
		o.paramsMutate(&p)
	}
	rawParams, _ := json.Marshal(p)
	params, err := production.DecodeSealedParameters(rawParams, s)
	if err != nil {
		t.Fatalf("sealed parameters: %v", err)
	}
	f.params = &params

	gateA, canonicalPins := map[string]string{}, map[string]string{}
	for _, name := range fams {
		fam, _ := s.Authority.Family(name)
		if err := os.WriteFile(filepath.Join(f.recDir, fam.ActuatorID+".json"), f.receipts.canonical[fam.ActuatorID], 0o600); err != nil {
			t.Fatal(err)
		}
		gateA[fam.ActuatorID] = sha(f.receipts.projection[fam.ActuatorID])
		canonicalPins[fam.ActuatorID] = sha(f.receipts.canonical[fam.ActuatorID])
	}
	f.auth = productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeDryRun, CampaignID: production.CampaignID,
		ProductionAuthoritySHA256: s.SHA256, Runtime: a7Runtime, Binaries: a7Binaries, SealedParametersSHA256: params.SHA256,
		GateAReceipts: gateA, QualificationReceipts: canonicalPins, EpisodeModes: o.modes, FaultFamilies: fams,
		ControlledFaultSlotPolicy: o.policy, QualificationMode: string(factory.QualificationNone), FirstSequence: 1,
		AuthorizedBy: a7Human, AuthorizedAt: a7T0.Add(time.Hour)}
	if len(fams) > 0 {
		f.auth.CanaryReviewRef = "a7-synthetic/canary/REVIEW.md"
	} else {
		f.auth.GateAReceipts, f.auth.QualificationReceipts = map[string]string{}, map[string]string{}
	}
	f.sealAuth()

	f.sim = productionrun.NewSim(s, a7Runtime, a7Canary)
	f.gate = newIdleGate(f.sim.Clock)
	f.Observer, f.Evidence = f.sim, f.sim
	f.Runner = gatedRunner{g: f.gate, inner: f.sim}
	f.Alive = func(campaignrun.LockInfo) bool { return false }

	return f
}

// sealAuth re-pins the authorization after an edit.
func (f *fx) sealAuth() {
	f.authRaw, _ = json.Marshal(f.auth)
	f.authSHA = sha(f.authRaw)
}

func (f *fx) config(mutate func(*productionrun.Config)) productionrun.Config {
	cfg := productionrun.Config{Root: f.root, Mode: productionrun.ModeDryRun, Sealed: f.sealed, Runtime: a7Runtime, Params: f.params,
		Binaries: a7Binaries, Canary: a7Canary, Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty},
		ReceiptDir: f.recDir, GateBuild: a7GateBuild, Judge: a7Judge{families: f.sealed.Authority.FaultFamilies}, Disk: f.sim.Disk,
		PID: 7007, Host: "a7-offline", Now: f.sim.Clock.Now, After: f.gate.After, Alive: f.Alive}
	if mutate != nil {
		mutate(&cfg)
	}

	return cfg
}

func (f *fx) controller(mutate func(*productionrun.Config)) *productionrun.Controller {
	return &productionrun.Controller{Cfg: f.config(mutate), Observer: f.Observer, Runner: f.Runner, Evidence: f.Evidence}
}

// run invokes the controller once (stopAfter closed slots; 0 = until a stop).
func (f *fx) run(stopAfter int, mutate func(*productionrun.Config)) (productionrun.Result, error) {
	c := f.controller(func(cfg *productionrun.Config) {
		cfg.StopAfter = stopAfter
		if mutate != nil {
			mutate(cfg)
		}
	})

	return c.Run(context.Background(), f.auth, f.authSHA)
}

func (f *fx) status() (*productionrun.State, *productionrun.Ledger, error) {
	return productionrun.Status(f.root, productionrun.ModeDryRun)
}

func (f *fx) mustStatus() *productionrun.State {
	f.t.Helper()
	st, _, err := f.status()
	if err != nil {
		f.t.Fatalf("status: %v", err)
	}

	return st
}

func (f *fx) ledgerDir() string  { return filepath.Join(f.root, "ledger") }
func (f *fx) controlDir() string { return filepath.Join(f.root, "control") }
func (f *fx) latchPath() string  { return filepath.Join(f.controlDir(), "STOP") }

// latchRule reads the controller's STOP latch rule ("" when absent).
func (f *fx) latchRule() (string, string) {
	raw, err := os.ReadFile(f.latchPath())
	if err != nil {
		return "", ""
	}
	var l struct {
		Stop productionrun.Stop `json:"stop"`
	}
	_ = json.Unmarshal(raw, &l)

	return string(l.Stop.Rule), string(l.Stop.Class)
}

// humanReview renames the latch and any STOP request and removes a stale
// lock, as the documented human review does. It records nothing.
func (f *fx) humanReview(tag string) {
	f.t.Helper()
	for _, n := range []string{"STOP", "STOP-REQUEST.json"} {
		p := filepath.Join(f.controlDir(), n)
		if _, err := os.Stat(p); err == nil {
			if err := os.Rename(p, p+".reviewed-"+tag); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	_ = os.Remove(filepath.Join(f.controlDir(), "RUN.lock"))
}

// writeResolution writes a strict human resolution document (outside the
// production root) and returns its path and sha256.
func (f *fx) writeResolution(rule productionrun.RuleID, campaign string) (string, string) {
	f.t.Helper()
	return f.writeResolutionWith(rule, campaign, nil)
}

// resolutionV2 reports whether the checkout under test binds a resolution to
// the exact open stop (schema v2, contract §2 R01: rule + slot sequence +
// STOP ledger seq). Detected from the exported schema name so the suite also
// compiles and runs on v1 checkouts (IC1).
func resolutionV2() bool { return strings.HasSuffix(productionrun.ResolutionSchema, ".v2") }

// openStopRef derives, black-box from the ledger, the open stop's slot
// sequence and the ledger seq of the STOP entry that recorded it.
func (f *fx) openStopRef() (seq int64, ledgerSeq int64, ok bool) {
	st, l, err := f.status()
	if err != nil || st == nil || st.Unresolved == nil {
		return 0, 0, false
	}
	ledgerSeq = -1
	for _, e := range l.Entries() {
		if e.Kind != productionrun.KindStop {
			continue
		}
		var r productionrun.StopRecord
		if e.Decode(&r) == nil && r.Stop.Rule == st.Unresolved.Rule && r.Stop.Sequence == st.Unresolved.Sequence {
			ledgerSeq = e.Seq
		}
	}
	return st.Unresolved.Sequence, ledgerSeq, ledgerSeq >= 0
}

// writeResolutionWith writes a resolution document (outside the production
// root) as JSON. On a v2 checkout the genuine document carries
// resolved_sequence / resolved_stop_ledger_seq of the currently open stop;
// mut may then corrupt any field (negative controls).
func (f *fx) writeResolutionWith(rule productionrun.RuleID, campaign string, mut func(m map[string]any)) (string, string) {
	f.t.Helper()
	m := map[string]any{"schema": productionrun.ResolutionSchema, "campaign_id": campaign, "resolved_rule": string(rule),
		"resolved_by": a7Human, "resolved_at": a7T0.Add(2 * time.Hour), "note": "a7 synthetic resolution for a negative control"}
	if resolutionV2() {
		if seq, ls, ok := f.openStopRef(); ok {
			m["resolved_sequence"], m["resolved_stop_ledger_seq"] = seq, ls
		}
	}
	if mut != nil {
		mut(m)
	}
	raw, _ := json.Marshal(m)
	path := filepath.Join(f.t.TempDir(), "resolution-"+string(rule)+".json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		f.t.Fatal(err)
	}

	return path, sha(raw)
}

// genuineResume performs the documented, valid resume path.
func (f *fx) genuineResume(rule productionrun.RuleID) (string, string) {
	f.t.Helper()
	f.humanReview(string(rule))
	path, sum := f.writeResolution(rule, f.sealed.Authority.CampaignID)
	if err := f.controller(nil).Resume(path, sum, a7Human); err != nil {
		f.t.Fatalf("genuine resume of %s refused: %v", rule, err)
	}

	return path, sum
}

// appendRaw appends one hash-chained record through the exported ledger API
// (what any same-UID writer can do).
func (f *fx) appendRaw(kind string, seq int64, rec any) {
	f.t.Helper()
	l, err := productionrun.OpenLedger(f.ledgerDir(), productionrun.ModeDryRun)
	if err != nil {
		f.t.Fatalf("open ledger: %v", err)
	}
	if _, err := l.Append(kind, seq, rec, f.sim.Clock.Now()); err != nil {
		f.t.Fatalf("append %s: %v", kind, err)
	}
}

func (f *fx) runs(seq int64) int {
	// Sim.Runs is guarded by the sim's own mutex while running; reads happen
	// after Run returned.
	return f.sim.Runs[seq]
}

func (f *fx) totalRuns() int {
	n := 0
	for _, v := range f.sim.Runs {
		n += v
	}
	return n
}

// schedule returns the sealed schedule of epoch 1 (sealed on first run).
func (f *fx) schedule(epoch int64) production.Schedule {
	f.t.Helper()
	st := f.mustStatus()
	er, ok := st.Epochs[epoch]
	if !ok {
		f.t.Fatalf("epoch %d not sealed", epoch)
	}
	sc, err := productionrun.ReadSchedule(production.Layout{Root: f.root}, epoch, er.ScheduleSHA256)
	if err != nil {
		f.t.Fatal(err)
	}

	return sc
}

// firstSlot finds the first non-empty slot of epoch 1 with the given mode.
func firstSlot(sc production.Schedule, mode factory.EpisodeMode) (production.Slot, bool) {
	for _, s := range sc.Slots {
		if !s.Empty && s.EpisodeMode == mode && s.Runnable() {
			return s, true
		}
	}
	return production.Slot{}, false
}

func lastStop(st *productionrun.State) productionrun.Stop {
	if len(st.Stops) == 0 {
		return productionrun.Stop{}
	}
	return st.Stops[len(st.Stops)-1]
}

// strict is A7_STRICT=1: a FINDING fails the Go test (reproduction mode).
// In the default (recording) mode a FINDING is an explicit, recorded test
// result (an A7RESULT line with verdict=FINDING plus a "FINDING:" log line)
// and the Go test passes, so that a regression of a PASS control is the
// only thing that turns the suite red. The report lists every FINDING.
var strict = os.Getenv("A7_STRICT") == "1"

// result logs one machine-readable control line. pass=false is a FINDING.
func result(t *testing.T, id, expect, observed string, pass bool) {
	t.Helper()
	v := "PASS"
	if !pass {
		v = "FINDING"
	}
	t.Logf("A7RESULT id=%s expect=%q observed=%q verdict=%s", id, expect, observed, v)
	if !pass {
		if strict {
			t.Errorf("A7 strict: FINDING %s: expected %s; observed %s", id, expect, observed)
		} else {
			t.Logf("FINDING: %s: expected %s; observed %s", id, expect, observed)
		}
	}
}

// mustPass is for controls that are regressions if they ever fail (positive
// controls and refusals the current code is expected to make).
func mustPass(t *testing.T, id, expect, observed string, pass bool) {
	t.Helper()
	result(t, id, expect, observed, pass)
	if !pass && !strict {
		t.Errorf("A7 regression: %s: expected %s; observed %s", id, expect, observed)
	}
}

// note logs an observation that is neither PASS nor FINDING (design limits,
// BLOCKED controls).
func note(t *testing.T, id, verdict, expect, observed string) {
	t.Helper()
	t.Logf("A7RESULT id=%s expect=%q observed=%q verdict=%s", id, expect, observed, verdict)
}

func errString(err error) string {
	if err == nil {
		return "<nil>"
	}
	s := err.Error()
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}

// ----- evidence / observer wrappers -----

// evidenceTap wraps the sim's evidence reader and lets a control rewrite
// the manifest, archive evidence, sidecar or truth of chosen sequences.
type evidenceTap struct {
	inner    productionrun.Evidence
	manifest func(m *dataset.Manifest) error
	archive  func(ev *campaignrun.ArchiveEvidence)
	sidecar  func(s *factory.DQSidecar) error
	truth    func(r *experimenttruth.Record) error
}

func (e evidenceTap) Archive(runDir, episodeID string, m *dataset.Manifest) campaignrun.ArchiveEvidence {
	ev := e.inner.Archive(runDir, episodeID, m)
	if e.archive != nil {
		e.archive(&ev)
	}
	return ev
}

func (e evidenceTap) Manifest(runDir, episodeID string) (dataset.Manifest, string, error) {
	m, s, err := e.inner.Manifest(runDir, episodeID)
	if err == nil && e.manifest != nil {
		if err := e.manifest(&m); err != nil {
			return dataset.Manifest{}, "", err
		}
		raw, _ := json.Marshal(m)
		s = sha(raw)
	}
	return m, s, err
}

func (e evidenceTap) Sidecar(root, episodeID string) (factory.DQSidecar, string, error) {
	s, d, err := e.inner.Sidecar(root, episodeID)
	if err == nil && e.sidecar != nil {
		if err := e.sidecar(&s); err != nil {
			return factory.DQSidecar{}, "", err
		}
	}
	return s, d, err
}

func (e evidenceTap) ExperimentTruth(root, episodeID string) (experimenttruth.Record, string, error) {
	r, d, err := e.inner.ExperimentTruth(root, episodeID)
	if err == nil && e.truth != nil {
		if err := e.truth(&r); err != nil {
			return experimenttruth.Record{}, "", err
		}
	}
	return r, d, err
}

// observerTap rewrites chosen observations.
type observerTap struct {
	inner productionrun.Observer
	edit  func(phase string, o *campaignrun.Observation)
}

func (o observerTap) Observe(ctx context.Context, phase, floors string, withRoots bool) campaignrun.Observation {
	obs := o.inner.Observe(ctx, phase, floors, withRoots)
	if o.edit != nil {
		o.edit(phase, &obs)
	}
	return obs
}

// runnerHook runs fn inside the episode before the inner runner.
type runnerHook struct {
	inner productionrun.Runner
	fn    func(p production.SlotPlan)
}

func (r runnerHook) Run(ctx context.Context, p production.SlotPlan) error {
	if r.fn != nil {
		r.fn(p)
	}
	return r.inner.Run(ctx, p)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

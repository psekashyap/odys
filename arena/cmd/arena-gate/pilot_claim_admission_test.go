package main

// End-to-end tests of a D9_MULTISEED_PILOT_V1 claim through arena-gate's real
// command path (run -> setup -> execute -> prepareFactoryV4 ->
// ObserveEnvironment -> observed-cluster slot Gate-A admission), offline:
// the cluster is a fake kubectl runner that answers only the kube-system UID
// observation and fails every other call. The Gate-A envelopes are SYNTHETIC
// (pilotgatetest); none of this is live evidence.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate/pilotgatetest"
	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

const (
	d9KubeContext = "kind-arena-day6"
	d9DeclaredUID = "5e5e0006-0000-4000-8000-5e5e00000006"
)

// d9Build is the running arena-gate's (test) build identity: the pilot
// schedule below is derived for its revision (never the pilot build).
var d9Build = qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("ab", 32), GoVersion: "go1.22.12", VCSRevision: factoryGeneratorSHA}

var d9Runtime = production.Runtime{GeneratorSHA: factoryGeneratorSHA, ArenaImageRepository: "docker.io/library/arena-runtime",
	ArenaImageDigest: "sha256:" + strings.Repeat("a", 64)}

var (
	d9Once  sync.Once
	d9Sched production.Schedule
	d9Err   error
)

// d9Schedule is a real pilot schedule (real WorldJudge) for the test build.
func d9Schedule(t *testing.T) (production.PilotSealed, production.Schedule) {
	t.Helper()
	s, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	d9Once.Do(func() {
		d9Sched, d9Err = production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: d9Runtime, Epoch: 1,
			Judge: production.WorldJudge{Authority: s.Authority.JudgeAuthority(), Runtime: d9Runtime}})
	})
	if d9Err != nil {
		t.Fatal(d9Err)
	}

	return s, d9Sched
}

// fakeCluster answers the kube-system UID observation and refuses (and
// records) every other kubectl call: nothing can be deployed or mutated.
type fakeCluster struct {
	uid   string
	mu    sync.Mutex
	calls [][]string
}

func (f *fakeCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), args...))
	if strings.Join(args, " ") == "get namespace kube-system -o jsonpath={.metadata.uid}" {
		return kubectl.Result{Stdout: []byte(f.uid)}, nil
	}

	return kubectl.Result{}, errors.New("fake cluster: only the kube-system UID observation is answered")
}

// beyondObservation reports whether any kubectl call other than the UID
// observation was made.
func (f *fakeCluster) beyondObservation() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if strings.Join(c, " ") != "get namespace kube-system -o jsonpath={.metadata.uid}" {
			out = append(out, c)
		}
	}

	return out
}

// d9Case is one pilot run's on-disk inputs.
type d9Case struct {
	args    []string
	env     map[string]string
	cluster *fakeCluster
	cfgPath string
	// storeFile / otherReceipt: the pilot actuator's store file and another
	// genuine qualification receipt for the same binding (swap tests).
	storeFile    string
	otherReceipt []byte
}

type d9Opts struct {
	mode         factory.EpisodeMode
	observedUID  string
	envelopeUID  string // cluster the synthetic envelope is bound to
	swapStore    bool   // store holds a different qualification receipt
	nonRung      bool   // context + targets params set off the ladder
	forbidSeed   bool   // reseal the schedule with a forbidden seed for the slot
	noDeclaredID bool
}

func d9Setup(t *testing.T, o d9Opts) d9Case {
	t.Helper()
	s, sched := d9Schedule(t)
	if o.observedUID == "" {
		o.observedUID = d9DeclaredUID
	}
	if o.envelopeUID == "" {
		o.envelopeUID = d9DeclaredUID
	}
	idx := -1
	for i, sl := range sched.Slots {
		if !sl.Empty && sl.EpisodeMode == o.mode {
			idx = i

			break
		}
	}
	if idx < 0 {
		t.Fatalf("no %s slot", o.mode)
	}
	if o.forbidSeed {
		sched.Slots = append([]production.Slot(nil), sched.Slots...)
		sched.Slots[idx].Seed = 91000001
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	slot := sched.Slots[idx]
	l := production.Layout{Root: t.TempDir()}
	ref := factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}
	// The plan builder does not re-check seed provenance; arena-gate does.
	p, err := production.BuildPilotSlotPlan(s, raw, sha, l, slot.Sequence, ref)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{live.EnvKubeContext: d9KubeContext, live.EnvEpisodeJournal: t.TempDir(), live.EnvEpisodeArchive: t.TempDir(), EnvDatasetDir: t.TempDir()}
	storeDir := filepath.Join(t.TempDir(), "receipts")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var plan production.SlotPlan
	var storeFile string
	var other []byte
	args := []string{"run", "E1", storeDir, slot.EpisodeID, strconv.FormatInt(slot.Seed, 10)}
	if o.mode == factory.EpisodeModeControlledFault {
		fam, _ := s.Authority.Family(slot.Fault.Family)
		params := fam.Ladder[0]
		b := slotadmission.Binding{BuildSHA256: d9Build.ExecutableSHA256, GoVersion: d9Build.GoVersion, Revision: d9Build.VCSRevision,
			KubeContext: d9KubeContext, ClusterUID: o.envelopeUID, WorldBundleSHA256: slot.WorldBundleSHA256, ActuatorID: slot.Fault.ActuatorID,
			Family: slot.Fault.Family, Target: slotadmission.Target{Kind: slot.Fault.ProviderKind, Service: slot.Fault.TargetService, Slot: slot.Fault.TargetSlot},
			Params: params}
		envelope, qr, err := pilotgatetest.Envelope(b, time.Now().Add(-10*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(envelope)
		if plan, err = p.BindGateA(production.GateAParameters{ReceiptSHA256: hex.EncodeToString(sum[:]), Params: params}); err != nil {
			t.Fatal(err)
		}
		envPath := filepath.Join(t.TempDir(), "slot-gate-a-envelope.json")
		if err := os.WriteFile(envPath, envelope, 0o400); err != nil {
			t.Fatal(err)
		}
		env[pilotgate.EnvSlotGateAReceipt] = envPath
		if !o.noDeclaredID {
			env[pilotgate.EnvClusterUID] = d9DeclaredUID
		}
		// Another genuine qualification receipt (other issue time).
		_, qr2, err := pilotgatetest.Envelope(b, time.Now().Add(-20*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		other = qr2
		if o.swapStore {
			qr = qr2
		}
		st, err := qualification.OpenStore(storeDir, nil)
		if err != nil {
			t.Fatal(err)
		}
		storeFile = st.Path(slot.Fault.ActuatorID)
		if err := os.WriteFile(storeFile, qr, 0o600); err != nil {
			t.Fatal(err)
		}
		args = []string{"run", "E2", storeDir, slot.EpisodeID, strconv.FormatInt(slot.Seed, 10), slot.Fault.ActuatorID}
	} else {
		plan = *p.Plan
	}
	targets, ctx := plan.Files[0].Raw, plan.Context
	if o.nonRung {
		off := map[string]int64{}
		for k, v := range ctx.ControlledFault.Params {
			off[k] = v + 7
		}
		cf := *ctx.ControlledFault
		cf.Params = off
		ctx.ControlledFault = &cf
		var m map[string]any
		if err := json.Unmarshal(targets, &m); err != nil {
			t.Fatal(err)
		}
		m["episode"].(map[string]any)["faults"].(map[string]any)[cf.ActuatorID].(map[string]any)["params"] = off
		targets, _ = json.Marshal(m)
	}
	for _, f := range []struct {
		path string
		raw  []byte
	}{{l.SchedulePath(1), raw}, {plan.TargetsPath, targets}} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, f.raw, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{ctx.DQSidecarRoot, ctx.ExperimentTruthRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctxRaw, _ := json.Marshal(ctx)
	ctxPath := filepath.Join(t.TempDir(), "context.json")
	if err := os.WriteFile(ctxPath, ctxRaw, 0o400); err != nil {
		t.Fatal(err)
	}
	env[EnvFactoryV4Context] = ctxPath
	env[live.EnvTargets] = plan.TargetsPath

	return d9Case{args: args, env: env, cluster: &fakeCluster{uid: o.observedUID}, cfgPath: plan.TargetsPath, storeFile: storeFile, otherReceipt: other}
}

// d9Run runs arena-gate's real command path with the fake cluster.
func d9Run(t *testing.T, c d9Case) (int, string, string) {
	t.Helper()
	getenv := func(k string) string { return c.env[k] }
	d := deps{
		getenv: getenv,
		build:  func() (qualification.BuildIdentity, error) { return d9Build, nil },
		resolver: func(getenv func(string) string) (*live.Resolver, error) {
			cfg, err := live.LoadConfigFromEnv(getenv)
			if err != nil {
				return nil, err
			}
			return live.NewResolver(cfg, live.Deps{Kubectl: c.cluster, Now: time.Now, Getenv: getenv,
				Sleep: func(context.Context, time.Duration) error { return nil }})
		},
		timeout: 10 * time.Second,
	}

	return invoke(t, d, c.args...)
}

func TestD9PilotFaultClaimIsAdmittedAgainstTheObservedCluster(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeControlledFault})
	code, out, errOut := d9Run(t, c)
	if !strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") || !strings.Contains(out, "D9_SLOT_GATE_A_ADMITTED") ||
		!strings.Contains(out, "observed_cluster_uid="+d9DeclaredUID) {
		t.Fatalf("pilot fault claim not admitted: code=%d out=%s err=%s", code, out, errOut)
	}
	// After admission the run proceeds to the (fake) cluster, which refuses
	// everything, so the run itself fails later; the admission came first.
	if strings.Index(out, "D9_SLOT_GATE_A_ADMITTED") < strings.Index(out, "PRODUCTION_EPISODE_VERIFIED") {
		t.Fatal("admission line out of order")
	}
}

func TestD9PilotHealthyClaimNeedsNoGateA(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeHealthy})
	code, out, errOut := d9Run(t, c)
	if !strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") || strings.Contains(out, "D9_SLOT_GATE_A") || strings.Contains(out, "REFUSED") {
		t.Fatalf("pilot healthy claim: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestD9PilotRefusalsHappenBeforeAnyDeployment(t *testing.T) {
	for name, tc := range map[string]struct {
		o              d9Opts
		reason         string
		beforeObserved bool // refused in prepareFactoryV4, before any kubectl call
	}{
		"observed UID differs from declared": {d9Opts{mode: factory.EpisodeModeControlledFault, observedUID: "5e5e0007-0000-4000-8000-5e5e00000007"}, pilotgate.RefuseClusterUIDMismatch, false},
		"envelope bound to another cluster":  {d9Opts{mode: factory.EpisodeModeControlledFault, envelopeUID: "5e5e0007-0000-4000-8000-5e5e00000007"}, production.RefuseGateAAttestationRejected, false},
		"swapped receipt file in the store":  {d9Opts{mode: factory.EpisodeModeControlledFault, swapStore: true}, pilotgate.RefuseReceiptStoreMismatch, false},
		"cluster UID not declared":           {d9Opts{mode: factory.EpisodeModeControlledFault, noDeclaredID: true}, pilotgate.RefuseClusterUIDUndeclared, true},
		"non-rung param":                     {d9Opts{mode: factory.EpisodeModeControlledFault, nonRung: true}, production.RefuseParamsNotPredeclared, true},
		"forbidden seed":                     {d9Opts{mode: factory.EpisodeModeHealthy, forbidSeed: true}, production.RefuseSeedForbidden, true},
	} {
		c := d9Setup(t, tc.o)
		code, out, errOut := d9Run(t, c)
		if code == exitOK || !strings.Contains(out, "reason="+tc.reason) || strings.Contains(out, "D9_SLOT_GATE_A_ADMITTED") {
			t.Errorf("%s: code=%d out=%q err=%q (want reason=%s)", name, code, out, errOut, tc.reason)

			continue
		}
		if extra := c.cluster.beyondObservation(); len(extra) != 0 {
			t.Errorf("%s: kubectl reached beyond the UID observation: %v", name, extra)
		}
		if tc.beforeObserved && len(c.cluster.calls) != 0 {
			t.Errorf("%s: refused only after observing the cluster: %v", name, c.cluster.calls)
		}
	}
}

// A7-P3-F2: the receipt store used to be read by the observed-cluster
// admission and again by the episode registry. The registry now reads the
// admitted bytes (pinned), so a swap between the two points cannot reach it:
// the swapped file (garbage here) is never read again, hence no "rejected"
// line for it, and the run proceeds past the registry exactly as unswapped.
func TestD9PilotStoreSwapAfterAdmissionNeverReachesTheRegistry(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeControlledFault})
	garbage := []byte("{\"swapped\": true}\n")
	swapped := false
	pilotAdmissionHook = func() {
		if err := os.WriteFile(c.storeFile, garbage, 0o600); err != nil {
			t.Error(err)
		}
		swapped = true
	}
	defer func() { pilotAdmissionHook = nil }()
	code, out, errOut := d9Run(t, c)
	pilotAdmissionHook = nil
	onDisk, _ := os.ReadFile(c.storeFile)
	if !swapped || string(onDisk) != string(garbage) {
		t.Fatalf("swap did not happen: swapped=%v on disk %q", swapped, onDisk)
	}
	if !strings.Contains(out, "D9_SLOT_GATE_A_ADMITTED") || strings.Contains(out, "rejected\t") || strings.Contains(out, "REFUSED") {
		t.Fatalf("swapped store reached the registry: code=%d out=%q err=%q", code, out, errOut)
	}
	// Control: the store swapped BEFORE admission is refused by the
	// admission itself (RECEIPT_STORE_MISMATCH), before any deployment.
	c = d9Setup(t, d9Opts{mode: factory.EpisodeModeControlledFault})
	if err := os.WriteFile(c.storeFile, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, errOut = d9Run(t, c); !strings.Contains(out, "reason="+pilotgate.RefuseReceiptStoreMismatch) || len(c.cluster.beyondObservation()) != 0 {
		t.Fatalf("swap before admission: out=%q err=%q calls=%v", out, errOut, c.cluster.beyondObservation())
	}
}

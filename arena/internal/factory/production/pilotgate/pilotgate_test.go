package pilotgate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate/pilotgatetest"
	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Never the pilot build: these tests compute no real pilot candidate.
var testRuntime = production.Runtime{
	GeneratorSHA:         "0123456789abcdef0123456789abcdef01234567",
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:" + strings.Repeat("0", 64),
}

func hx(parts ...any) string {
	s := sha256.Sum256([]byte(fmt.Sprint(parts...)))

	return hex.EncodeToString(s[:])
}

// judge is a deterministic stand-in for WorldJudge: every world eligible,
// seed-unique fingerprints, eligible targets for the three pilot families.
type judge struct {
	dup map[int64]factory.TopologyFingerprint
}

func (j judge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	fp := factory.TopologyFingerprint{Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hx("x", seed),
		NormalizedTopologyFingerprint: hx("n", seed), Features: factory.TopologyFeatures{ServiceCount: 3 + int(seed%40), EdgeCount: 2 + int(seed%17),
			GraphDepth: 1 + int(seed%9), WeisfeilerLehmanSHA: hx("w", seed), AsyncProvider: []string{"kafka", "rabbitmq", "redis_streams"}[seed%3]}}
	if d, ok := j.dup[seed]; ok {
		fp = d
	}
	return production.Judgment{Verdict: production.VerdictEligible, WorldBundleSHA256: hx("b", regime, seed, profile), MaterializedBundleSHA256: hx("m", seed),
		Fingerprint: &fp, Targets: []production.TargetFact{
			{Family: "LATENCY_DEGRADATION", Service: "svc-001", ExpectedRPS: 5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10},
			{Family: "SERVICE_ERROR", Service: "svc-002", ExpectedRPS: 5},
			{Family: "REDIS_SLOW", Service: "svc-003", Slot: "d0", ExpectedRPS: 5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10},
		}}, nil
}

type fixture struct {
	s     production.PilotSealed
	sched production.Schedule
	path  string
	sha   string
}

func newFixture(t *testing.T, mutate func(*production.Schedule)) fixture {
	t.Helper()
	s, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: testRuntime, Epoch: 1, Judge: judge{}})
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(&sched)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "SCHEDULE.json")
	if err := os.WriteFile(path, raw, 0o444); err != nil {
		t.Fatal(err)
	}

	return fixture{s: s, sched: sched, path: path, sha: sha}
}

var receiptSHA = strings.Repeat("c", 64)

// input builds the arena-gate input of slot i (fault slots get rung 0 and
// receiptSHA as the pinned Gate-A receipt digest).
func (f fixture) input(t *testing.T, i int, env map[string]string) Input {
	t.Helper()
	sl := f.sched.Slots[i]
	seq := sl.Sequence
	a := f.s.Authority
	ctx := factory.CampaignContext{Schema: factory.CampaignContextSchemaV2, Program: a.Program, CampaignOrigin: a.CampaignID, CampaignGeneration: &seq,
		SelectionMode: factory.SelectionCampaignSampling, QualificationMode: factory.QualificationNone, CampaignAuthoritySHA256: f.s.SHA256,
		RuntimeCohortID: a.Cohort.ID, EpisodeMode: sl.EpisodeMode,
		ProductionSelection: &factory.ProductionSelectionRef{SchedulePath: f.path, ScheduleSHA256: f.sha, Sequence: seq}}
	claim := production.EpisodeClaim{EpisodeID: sl.EpisodeID, RunSeed: sl.Seed,
		World:         production.EpisodeSpec(a.JudgeAuthority(), f.sched.Runtime, sl.Regime, sl.Seed, sl.LoadProfile, sl.EpisodeID),
		BuildRevision: f.sched.Runtime.GeneratorSHA, ScenarioID: a.Contracts.HealthyScenario, FaultIDs: []string{}}
	if fl := sl.Fault; fl != nil {
		fam, _ := a.Family(fl.Family)
		params := fam.Ladder[0]
		ctx.ControlledFault = &factory.ControlledFaultPlan{Family: fl.Family, ActuatorID: fl.ActuatorID, TargetService: fl.TargetService, TargetSlot: fl.TargetSlot,
			ProviderKind: fl.ProviderKind, ProviderRef: fl.ProviderRef, Params: params, ExpectedCondition: fl.ExpectedCondition, SealedParametersSHA256: receiptSHA}
		claim.ScenarioID, claim.FaultIDs = a.Contracts.ControlledFaultScenario, []string{fl.ActuatorID}
		claim.FaultService, claim.FaultSlot, claim.FaultRef, claim.FaultKind, claim.FaultParams = fl.TargetService, fl.TargetSlot, fl.ProviderRef, fl.ProviderKind, params
	}
	s := f.s

	return Input{Context: ctx, Claim: claim, Build: qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("a", 64), GoVersion: "go1.22.12",
		VCSRevision: f.sched.Runtime.GeneratorSHA}, KubeContext: "kind-arena-day6", Getenv: func(k string) string { return env[k] },
		Now: func() time.Time { return time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC) }, Judge: judge{}, Sealed: &s}
}

func (f fixture) first(mode factory.EpisodeMode) int {
	for i, sl := range f.sched.Slots {
		if !sl.Empty && sl.EpisodeMode == mode {
			return i
		}
	}

	return -1
}

func TestVerifyAdmitsHealthyPilotClaim(t *testing.T) {
	f := newFixture(t, nil)
	sl, reason, err := Verify(f.input(t, f.first(factory.EpisodeModeHealthy), nil))
	if err != nil || reason != "" || sl.Empty {
		t.Fatalf("healthy pilot claim: %s %v", reason, err)
	}
}

func TestVerifyRefusals(t *testing.T) {
	f := newFixture(t, nil)
	h, fi := f.first(factory.EpisodeModeHealthy), f.first(factory.EpisodeModeControlledFault)
	other := (h + 2) % len(f.sched.Slots)
	day8 := func() factory.TopologyFingerprint {
		for _, m := range f.s.Base {
			if m.Source == production.SourceDay8 {
				return m.Fingerprint
			}
		}
		t.Fatal("no Day 8 corpus world")

		return factory.TopologyFingerprint{}
	}()
	forbidden := newFixture(t, func(s *production.Schedule) { s.Slots[h].Seed = 91000001 })
	notNovel := newFixture(t, func(s *production.Schedule) { fp := day8; s.Slots[h].Fingerprint = &fp })
	garbage := filepath.Join(t.TempDir(), "receipt.json")
	if err := os.WriteFile(garbage, []byte(`{"schema":"x"}`), 0o444); err != nil {
		t.Fatal(err)
	}
	gsum := sha256.Sum256([]byte(`{"schema":"x"}`))
	cases := map[string]struct {
		in   func() Input
		want string
	}{
		"wrong authority": {func() Input {
			in := f.input(t, h, nil)
			in.Context.CampaignAuthoritySHA256 = strings.Repeat("d", 64)
			return in
		}, production.RefuseAuthorityMismatch},
		"wrong seed": {func() Input {
			in := f.input(t, h, nil)
			in.Claim.RunSeed++
			return in
		}, production.RefuseEpisodeMismatch},
		"wrong slot": {func() Input {
			in := f.input(t, h, nil)
			seq := f.sched.Slots[other].Sequence
			in.Context.ProductionSelection.Sequence, in.Context.CampaignGeneration = seq, &seq
			return in
		}, ""},
		"forbidden seed": {func() Input {
			in := forbidden.input(t, h, nil)
			return in
		}, production.RefuseSeedForbidden},
		"non-novel world": {func() Input {
			in := notNovel.input(t, h, nil)
			in.Judge = judge{dup: map[int64]factory.TopologyFingerprint{notNovel.sched.Slots[h].Seed: day8}}
			return in
		}, production.RefuseWorldNotNovel},
		"fault without receipt": {func() Input { return f.input(t, fi, nil) }, production.RefuseGateAAttestationMissing},
		"fault receipt unreadable": {func() Input {
			return f.input(t, fi, map[string]string{EnvSlotGateAReceipt: filepath.Join(t.TempDir(), "absent.json")})
		}, production.RefuseGateAAttestationMissing},
		"fault receipt not the pinned one": {func() Input {
			return f.input(t, fi, map[string]string{EnvSlotGateAReceipt: garbage, EnvClusterUID: "5e5e0006-0000-4000-8000-5e5e00000006"})
		}, production.RefuseGateAAttestationRejected},
		"fault receipt pinned but cluster undeclared": {func() Input {
			in := f.input(t, fi, map[string]string{EnvSlotGateAReceipt: garbage})
			in.Context.ControlledFault.SealedParametersSHA256 = hex.EncodeToString(gsum[:])
			return in
		}, RefuseClusterUIDUndeclared},
		"D7 sealed schedule path": {func() Input {
			in := f.input(t, h, nil)
			in.Context.ProductionSelection.ScheduleSHA256 = "c4d9c6200e54c47553b9f98652e00dd7c6605fb95025e8c78257b46ae474b96d"
			return in
		}, production.RefuseScheduleInvalid},
	}
	for name, tc := range cases {
		_, reason, err := Verify(tc.in())
		if err == nil {
			t.Errorf("%s: accepted", name)

			continue
		}
		if tc.want != "" && reason != tc.want {
			t.Errorf("%s: refused %s, want %s (%v)", name, reason, tc.want, err)
		}
	}
}

func TestReceiptAttestorChecksPinBeforeAdmission(t *testing.T) {
	r := ReceiptAttestor{Receipt: []byte("x"), Now: time.Now}
	if err := r.AttestPilotGateA(production.PilotFaultBinding{ReceiptSHA256: receiptSHA}); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("pin mismatch: %v", err)
	}
}

const testUID = "5e5e0006-0000-4000-8000-5e5e00000006"

var testBuild = qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("a", 64), GoVersion: "go1.22.12", VCSRevision: testRuntime.GeneratorSHA}

// pendingFor verifies fault slot fi with a SYNTHETIC envelope bound to
// (world, target, rung 0, testBuild, kind-arena-day6, uid) and returns the
// pending admission and the store receipt.
func pendingFor(t *testing.T, f fixture, fi int, uid string) (*Pending, []byte) {
	t.Helper()
	sl := f.sched.Slots[fi]
	fam, _ := f.s.Authority.Family(sl.Fault.Family)
	b := slotadmission.Binding{BuildSHA256: testBuild.ExecutableSHA256, GoVersion: testBuild.GoVersion, Revision: testBuild.VCSRevision,
		KubeContext: "kind-arena-day6", ClusterUID: uid, WorldBundleSHA256: sl.WorldBundleSHA256, ActuatorID: sl.Fault.ActuatorID, Family: sl.Fault.Family,
		Target: slotadmission.Target{Kind: sl.Fault.ProviderKind, Service: sl.Fault.TargetService, Slot: sl.Fault.TargetSlot}, Params: fam.Ladder[0]}
	env, qr, err := pilotgatetest.Envelope(b, time.Date(2026, 10, 15, 11, 50, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "envelope.json")
	if err := os.WriteFile(p, env, 0o444); err != nil {
		t.Fatal(err)
	}
	in := f.input(t, fi, map[string]string{EnvSlotGateAReceipt: p, EnvClusterUID: testUID})
	sum := sha256.Sum256(env)
	in.Context.ControlledFault.SealedParametersSHA256 = hex.EncodeToString(sum[:])
	_, pending, reason, err := VerifyPending(in)
	if err != nil || pending == nil {
		t.Fatalf("fault slot with a pinned envelope: %s %v", reason, err)
	}

	return pending, qr
}

func TestAdmitObservedUsesTheObservedCluster(t *testing.T) {
	f := newFixture(t, nil)
	fi := f.first(factory.EpisodeModeControlledFault)
	observed := qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6", ClusterUID: testUID}
	p, qr := pendingFor(t, f, fi, testUID)
	if v, reason, err := p.AdmitObserved(observed, testBuild, qr, nil); err != nil || !v.Admitted() {
		t.Fatalf("matching envelope refused: %s %v", reason, err)
	}
	for name, tc := range map[string]struct {
		observed qualification.EnvironmentIdentity
		build    qualification.BuildIdentity
		store    []byte
		storeErr error
		want     string
	}{
		"observed cluster differs from declared": {qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6", ClusterUID: "5e5e0007-0000-4000-8000-5e5e00000007"}, testBuild, qr, nil, RefuseClusterUIDMismatch},
		"no observed cluster":                    {qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6"}, testBuild, qr, nil, RefuseClusterUIDMismatch},
		"observed context differs":               {qualification.EnvironmentIdentity{KubeContext: "kind-other", ClusterUID: testUID}, testBuild, qr, nil, production.RefuseGateAAttestationRejected},
		"other running build":                    {observed, qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("b", 64), GoVersion: "go1.22.12", VCSRevision: testRuntime.GeneratorSHA}, qr, nil, production.RefuseGateAAttestationRejected},
		"swapped store receipt":                  {observed, testBuild, append(append([]byte(nil), qr...), ' '), nil, RefuseReceiptStoreMismatch},
		"store receipt missing":                  {observed, testBuild, nil, os.ErrNotExist, RefuseReceiptStoreMismatch},
	} {
		if _, reason, err := p.AdmitObserved(tc.observed, tc.build, tc.store, tc.storeErr); err == nil || reason != tc.want {
			t.Errorf("%s: %s %v (want %s)", name, reason, err, tc.want)
		}
	}
	// An envelope bound to another cluster is refused even when declared
	// and observed agree with each other.
	other, qr2 := pendingFor(t, f, fi, "5e5e0007-0000-4000-8000-5e5e00000007")
	if _, reason, err := other.AdmitObserved(observed, testBuild, qr2, nil); err == nil || reason != production.RefuseGateAAttestationRejected {
		t.Fatalf("envelope bound to another cluster: %s %v", reason, err)
	}
}

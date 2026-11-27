package productionrun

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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var testRuntime = production.Runtime{GeneratorSHA: "fd139d4fa89e2925922474641e66d5c8f5c0aa37",
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:2c18156dad793e418265f9be04e16673e464448e053d32ca2a0fa924645fc051"}

var testBinaries = Binaries{ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64), ArenaProductionSHA256: strings.Repeat("3", 64)}

var testCanary = canary.Authority{SourceManifestSHA256: strings.Repeat("4", 64), ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64),
	RuntimeImageID: "sha256:" + strings.Repeat("5", 64), FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}}}

func hx(parts ...string) string {
	s := sha256.Sum256([]byte(fmt.Sprint(parts)))

	return hex.EncodeToString(s[:])
}

func h64(parts ...string) uint64 {
	s := sha256.Sum256([]byte(fmt.Sprint(parts)))

	return binary.BigEndian.Uint64(s[:8])
}

// fakeJudge: every world eligible, seed-unique fingerprints, targets for
// every family well inside the rules.
type fakeJudge struct{}

func (fakeJudge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	s := strconv.FormatInt(seed, 10)
	n := func(k string, m uint64) int { return int(h64(k, regime, s) % m) }
	fp := factory.TopologyFingerprint{Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hx("exact", regime, s),
		NormalizedTopologyFingerprint: hx("norm", regime, s), Features: factory.TopologyFeatures{ServiceCount: 10 + n("sc", 40), EdgeCount: 10 + n("ec", 80),
			SyncEdgeCount: 5 + n("se", 60), GraphDepth: 3 + n("gd", 20), MaxFanIn: 1 + n("fi", 8), MaxFanOut: 1 + n("fo", 8), QueueCount: n("q", 6),
			FanInHistogram: map[string]int{"1": n("h1", 20)}, FanOutHistogram: map[string]int{"1": n("h2", 20)}, WeisfeilerLehmanSHA: hx("wl", regime, s)}}
	j := production.Judgment{Verdict: production.VerdictEligible, TargetMilliRPS: 4000, TargetPeakMilliRPS: 4000, SafePeakMilliRPS: 9000,
		WorldBundleSHA256: hx("b", regime, s, profile), MaterializedBundleSHA256: hx("m", regime, s, profile), Fingerprint: &fp}
	for i := 0; i < 3; i++ {
		svc := fmt.Sprintf("svc-%03d", 1+int(h64("svc", s, strconv.Itoa(i))%20))
		j.Targets = append(j.Targets,
			production.TargetFact{Family: "LATENCY_DEGRADATION", Service: svc, ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50},
			production.TargetFact{Family: "SERVICE_ERROR", Service: svc, ExpectedRPS: 3},
			production.TargetFact{Family: "DB_LOCK_CONTENTION", Service: svc, Slot: "d0", ExpectedRPS: 3},
			production.TargetFact{Family: "REDIS_SLOW", Service: svc, Slot: "d1", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 50})
	}

	return j, nil
}

func sealedAuthority(t *testing.T) production.Sealed {
	t.Helper()
	s, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func sealedParams(t *testing.T, s production.Sealed) *production.SealedParametersFile {
	t.Helper()
	p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: production.CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: testBinaries.ArenaGateSHA256, GeneratorSHA: testRuntime.GeneratorSHA, KubeContext: "kind-arena-day6",
		ClusterUID: s.Authority.Cohort.KubeSystemUID, SealedBy: "test-human", SealedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
	for _, f := range []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"} {
		fam, _ := s.Authority.Family(f)
		index := 1
		if len(fam.Ladder) == 1 {
			index = 0
		}
		p.Families = append(p.Families, production.SealedFamily{Family: f, ActuatorID: fam.ActuatorID, Params: fam.Ladder[index], LadderIndex: index,
			ReceiptSHA256: receiptSHA(fam.ActuatorID), CalibrationSHA256: hx("cal", f)})
	}
	raw, _ := json.Marshal(p)
	out, err := production.DecodeSealedParameters(raw, s)
	if err != nil {
		t.Fatal(err)
	}

	return &out
}

var testGateBuild = qualification.BuildIdentity{ExecutableSHA256: testBinaries.ArenaGateSHA256, VCSRevision: testRuntime.GeneratorSHA, GoVersion: "go1.22.12"}

func receiptBytes(id string) []byte {
	raw, err := SimReceipt(id, qualification.Binding{Build: testGateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6", ClusterUID: "5e5e0006-0000-4000-8000-5e5e00000006"}})
	if err != nil {
		panic(err)
	}
	return raw
}

func receiptSHA(actuator string) string {
	var compact bytes.Buffer
	if err := json.Compact(&compact, receiptBytes(actuator)); err != nil {
		panic(err)
	}
	s := sha256.Sum256(compact.Bytes())

	return hex.EncodeToString(s[:])
}

// harness is one offline production root.
type harness struct {
	t      *testing.T
	root   string
	s      production.Sealed
	params *production.SealedParametersFile
	sim    *Sim
	auth   Authorization
	raw    []byte
	sha    string
	recDir string
}

func newHarness(t *testing.T, modes []factory.EpisodeMode, families []string, policy string) *harness {
	t.Helper()
	s := sealedAuthority(t)
	h := &harness{t: t, root: filepath.Join(t.TempDir(), "factory-v4-production-v1"), s: s, params: sealedParams(t, s)}
	h.sim = NewSim(s, testRuntime, testCanary)
	h.recDir = filepath.Join(t.TempDir(), "receipts")
	if err := os.MkdirAll(h.recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receipts := map[string]string{}
	canonical := map[string]string{}
	for _, f := range families {
		fam, _ := s.Authority.Family(f)
		if err := os.WriteFile(filepath.Join(h.recDir, fam.ActuatorID+".json"), receiptBytes(fam.ActuatorID), 0o400); err != nil {
			t.Fatal(err)
		}
		receipts[fam.ActuatorID] = receiptSHA(fam.ActuatorID)
		canonical[fam.ActuatorID] = hx2(receiptBytes(fam.ActuatorID))
	}
	h.auth = Authorization{Schema: AuthorizationSchema, Mode: ModeDryRun, CampaignID: production.CampaignID, ProductionAuthoritySHA256: s.SHA256,
		Runtime: testRuntime, Binaries: testBinaries, SealedParametersSHA256: h.params.SHA256, GateAReceipts: receipts, QualificationReceipts: canonical, EpisodeModes: modes,
		FaultFamilies: families, ControlledFaultSlotPolicy: policy, QualificationMode: "NONE", FirstSequence: 1,
		AuthorizedBy: "test-human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	if len(families) > 0 {
		h.auth.CanaryReviewRef = "factory-v4-production-v1-authority/canary/REVIEW.md"
	}
	h.raw, _ = json.Marshal(h.auth)
	h.sha = hx2(h.raw)

	return h
}

func hx2(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

var allFamilies = []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"}

func fullHarness(t *testing.T) *harness {
	return newHarness(t, []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, allFamilies, production.SlotPolicyPause)
}

func (h *harness) controller(mutate func(*Config)) *Controller {
	cfg := Config{Root: h.root, Mode: ModeDryRun, Sealed: h.s, Runtime: testRuntime, Params: h.params, Binaries: testBinaries, Canary: testCanary,
		Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}, ReceiptDir: h.recDir, GateBuild: testGateBuild, Judge: fakeJudge{}, Disk: h.sim.Disk,
		PID: 4242, Host: "dryrun", Now: h.sim.Clock.Now, After: h.sim.After,
		Alive: func(campaignrun.LockInfo) bool { return false }}
	if mutate != nil {
		mutate(&cfg)
	}

	return &Controller{Cfg: cfg, Observer: h.sim, Runner: h.sim, Evidence: h.sim}
}

func (h *harness) run(stopAfter int, mutate func(*Config)) (Result, error) {
	c := h.controller(func(cfg *Config) {
		cfg.StopAfter = stopAfter
		if mutate != nil {
			mutate(cfg)
		}
	})

	return c.Run(context.Background(), h.auth, h.sha)
}

func (h *harness) state() *State {
	h.t.Helper()
	st, _, err := Status(h.root, ModeDryRun)
	if err != nil {
		h.t.Fatal(err)
	}

	return st
}

// humanClear simulates the human review: rename the latch and any STOP
// request, remove a stale lock, and record a resolution of the open stop.
func (h *harness) humanResolve(rule RuleID) {
	h.t.Helper()
	ctl := filepath.Join(h.root, "control")
	for _, f := range []string{"STOP", "STOP-REQUEST.json"} {
		if _, err := os.Stat(filepath.Join(ctl, f)); err == nil {
			if err := os.Rename(filepath.Join(ctl, f), filepath.Join(ctl, f+".reviewed-"+string(rule))); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	_ = os.Remove(filepath.Join(ctl, "RUN.lock"))
	if rule == "" {
		return
	}
	st := h.state()
	if st.Unresolved == nil {
		h.t.Fatalf("resume %s: no unresolved stop", rule)
	}
	seq, ledgerSeq := st.Unresolved.Sequence, st.UnresolvedLedgerSeq
	res := Resolution{Schema: ResolutionSchema, CampaignID: production.CampaignID, ResolvedRule: rule, ResolvedSequence: &seq, ResolvedStopLedgerSeq: &ledgerSeq,
		ResolvedBy: "test-human", ResolvedAt: time.Date(2026, 10, 7, 2, 0, 0, 0, time.UTC), Note: "inspected"}
	raw, _ := json.Marshal(res)
	path := filepath.Join(h.t.TempDir(), "resolution.json")
	if err := os.WriteFile(path, raw, 0o400); err != nil {
		h.t.Fatal(err)
	}
	if err := h.controller(nil).Resume(path, hx2(raw), "test-human"); err != nil {
		h.t.Fatalf("resume %s: %v", rule, err)
	}
}

func (h *harness) writeStopRequest(reason string) {
	h.t.Helper()
	raw, _ := json.Marshal(StopRequest{Schema: StopRequestSchema, CampaignID: production.CampaignID, Reason: reason, RequestedBy: "test-human",
		RequestedAt: time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC), Note: "test"})
	if err := os.WriteFile(filepath.Join(h.root, "control", "STOP-REQUEST.json"), raw, 0o400); err != nil {
		h.t.Fatal(err)
	}
}

func lastStop(st *State) Stop {
	if len(st.Stops) == 0 {
		return Stop{}
	}

	return st.Stops[len(st.Stops)-1]
}

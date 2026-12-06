package campaignrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

var testRuntime = campaign.Runtime{
	GeneratorSHA:         "7441df30880c12e24784d37fd7dab44328503654",
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:f3c1408864041cc49a02e04e0b1eb5ff9cef4360962f2aaa939578e41472e7ea",
}

var testAuthority = canary.Authority{
	SourceManifestSHA256: strings.Repeat("1", 64), ArenaGateSHA256: strings.Repeat("2", 64), ArenaCtlSHA256: strings.Repeat("3", 64),
	RuntimeImageID: "sha256:" + strings.Repeat("4", 64),
	FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}, "dataset-v1.1-pre-v4": {"SHA256SUMS": "b"}},
}

const testPreview = "5555555555555555555555555555555555555555555555555555555555555555"

// The fixture: blocks PILOT G1-2 / MAIN G3-4 / EXTENSION G5-6.
var fixtureCells = []campaign.CellV2{
	{Generation: 1, Block: "PILOT_T", Regime: "small_sparse", LoadProfile: "HEALTHY_LOW"},
	{Generation: 2, Block: "PILOT_T", Regime: "small_sparse", LoadProfile: "HEALTHY_HIGH"},
	{Generation: 3, Block: "MAIN_T", Regime: "small_dense", LoadProfile: "HEALTHY_LOW"},
	{Generation: 4, Block: "MAIN_T", Regime: "small_sparse", LoadProfile: "HEALTHY_NORMAL"},
	{Generation: 5, Block: "EXT_T", Regime: "small_dense", LoadProfile: "HEALTHY_LOW"},
	{Generation: 6, Block: "EXT_T", Regime: "small_sparse", LoadProfile: "HEALTHY_NORMAL"},
}

var (
	fxOnce    sync.Once
	fxSealed  campaign.SealedConfigV2
	fxFreezes []*campaign.FreezeV2
	fxErr     error
)

func fixture(t *testing.T) (campaign.SealedConfigV2, []*campaign.FreezeV2) {
	t.Helper()
	fxOnce.Do(func() {
		base, err := campaign.LoadSealedConfigV2("D7F4_BOUNDED_16VCPU_CAMPAIGN_V1")
		if err != nil {
			fxErr = err

			return
		}
		c := base.Config
		c.CampaignID = "D7F4_TEST_CONTROLLER_V2"
		c.Bounds = campaign.BoundsV2{MinEpisodes: 2, TargetEpisodes: 4, MaxEpisodes: 6, MaxConcurrentWorlds: 1}
		c.SeedsPerCell = 4
		c.Blocks = []campaign.BlockV2{
			{Name: "PILOT_T", Kind: campaign.BlockKindPilot, FirstGeneration: 1, LastGeneration: 2, HumanReviewGateAfter: true, Requires: "test"},
			{Name: "MAIN_T", Kind: campaign.BlockKindMain, FirstGeneration: 3, LastGeneration: 4, HumanReviewGateAfter: true, Requires: "test"},
			{Name: "EXT_T", Kind: campaign.BlockKindExtension, FirstGeneration: 5, LastGeneration: 6, Requires: "test"},
		}
		c.Schedule = fixtureCells
		c.Controller.Acceptance.GreenWithReview.ExecutedMin = 2
		c.Controller.Acceptance.GreenComplete.ExecutedMin = 3
		c.Controller.Extension.RequiredCellIncludeMin = 1
		raw, err := json.Marshal(c)
		if err != nil {
			fxErr = err

			return
		}
		if fxSealed, fxErr = campaign.DecodeSealedConfigV2(raw, c.CampaignID, campaign.SealedNoveltyFile); fxErr != nil {
			return
		}
		fxFreezes, _, fxErr = campaign.SelectCampaignV2(fxSealed, testRuntime, 6)
	})
	if fxErr != nil {
		t.Fatal(fxErr)
	}

	return fxSealed, fxFreezes
}

type harness struct {
	t    *testing.T
	sim  *Sim
	ctl  *Controller
	root string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s, freezes := fixture(t)
	sim := NewSim(s, testAuthority)
	root := filepath.Join(t.TempDir(), "campaign")
	h := &harness{t: t, sim: sim, root: root}
	h.ctl = h.controller()
	h.ctl.Selector = PinnedSelector{Sealed: s, Freezes: freezes}

	return h
}

func (h *harness) controller() *Controller {
	s, freezes := fixture(h.t)

	return &Controller{
		Cfg: Config{Root: h.root, Mode: ModeDryRun, Sealed: s, PreviewSHA256: testPreview, Canary: testAuthority,
			ProtectedRoots: []string{"/sim/protected/a"}, Now: h.sim.Clock.Now, After: h.sim.Clock.After,
			Alive: func(LockInfo) bool { return false }, PID: 4242, Host: "offline-test"},
		Selector: PinnedSelector{Sealed: s, Freezes: freezes}, Observer: h.sim, Runner: h.sim, Evidence: h.sim,
	}
}

func authFor(t *testing.T, block string, review, high string, ext ...string) (Authorization, string) {
	t.Helper()
	s, _ := fixture(t)
	b, ok := s.Config.BlockNamed(block)
	if !ok {
		t.Fatalf("no block %s", block)
	}
	a := Authorization{Schema: AuthorizationSchema, Mode: ModeDryRun, CampaignID: s.Config.CampaignID, CampaignAuthoritySHA256: s.SHA256,
		SelectionPreviewSHA256: testPreview, Block: block, FirstGeneration: b.FirstGeneration, LastGeneration: b.LastGeneration,
		AuthorizedBy: "offline-test-human", AuthorizedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC), HighProfileDecision: high,
		PilotReviewRef: review, ExtensionJustification: ext}
	raw, _ := json.Marshal(a)
	sum := sha256.Sum256(raw)

	return a, hex.EncodeToString(sum[:])
}

func (h *harness) run(block, review, high string, ext ...string) (Result, error) {
	h.t.Helper()
	a, sha := authFor(h.t, block, review, high, ext...)

	return h.ctl.Run(context.Background(), a, sha)
}

func (h *harness) state() *State {
	h.t.Helper()
	s, _ := fixture(h.t)
	st, _, err := Status(s, h.root, ModeDryRun)
	if err != nil {
		h.t.Fatal(err)
	}

	return st
}

func wantStop(t *testing.T, err error, rule RuleID) {
	t.Helper()
	if err == nil || !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), string(rule)+" ") {
		t.Fatalf("want stop %s, got %v", rule, err)
	}
}

func (h *harness) latched(rule RuleID) {
	h.t.Helper()
	raw, err := os.ReadFile(h.ctl.LatchPath())
	if err != nil {
		h.t.Fatalf("no STOP latch: %v", err)
	}
	if !strings.Contains(string(raw), `"rule": "`+string(rule)+`"`) {
		h.t.Fatalf("latch is not %s: %s", rule, raw)
	}
}

// resolve is the human: write a resolution, rename the latch, resume.
func (h *harness) resolve(rule RuleID, g int64) {
	h.t.Helper()
	if err := os.Rename(h.ctl.LatchPath(), h.ctl.LatchPath()+".reviewed-"+string(rule)); err != nil {
		h.t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"schema": ResolutionSchema, "resolved_rule": rule, "generation": g, "decision": "CONTINUE"})
	path := filepath.Join(h.t.TempDir(), "resolution.json")
	if err := os.WriteFile(path, raw, 0o444); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if err := h.controller().Resume(path, hex.EncodeToString(sum[:]), "offline-test-human"); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) renameLatch() {
	h.t.Helper()
	if err := os.Rename(h.ctl.LatchPath(), h.ctl.LatchPath()+".reviewed"); err != nil {
		h.t.Fatal(err)
	}
}

// --- authorization blocks and bounds ---

func TestPilotEndsAtTheHumanGateAndMainNeedsItsOwnAuthorization(t *testing.T) {
	h := newHarness(t)
	res, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	if len(res.Closed) != 2 {
		t.Fatalf("pilot closed %v", res.Closed)
	}
	h.latched(T1)
	if h.state().Gen(3) != nil {
		t.Fatal("G3 touched without MAIN authorization")
	}
	// The terminal latch blocks everything until a human renames it.
	if _, err := h.run("MAIN_T", "pilot-review", HighInclude); err == nil {
		t.Fatal("ran with the block-complete latch present")
	}
	h.renameLatch()
	// The pilot authorization cannot reach G3: it ends the block again.
	if _, err := h.run("PILOT_T", "", HighInclude); !errors.Is(err, ErrStopped) {
		t.Fatalf("pilot authorization reused: %v", err)
	}
	if h.state().Gen(3) != nil {
		t.Fatal("G3 started under the PILOT authorization")
	}
	h.renameLatch()
	// MAIN without the pilot review reference is refused.
	if _, err := h.run("MAIN_T", "", HighInclude); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("MAIN without a review gate record: %v", err)
	}
	res, err = h.run("MAIN_T", "pilot-review-ref", HighInclude)
	wantStop(t, err, T1)
	if len(res.Closed) != 2 || h.state().LastClosed() != 4 {
		t.Fatalf("MAIN closed %v, last %d", res.Closed, h.state().LastClosed())
	}
	// G4 (TARGET) never silently continues into the extension.
	if h.state().Gen(5) != nil {
		t.Fatal("G5 touched without an EXTENSION authorization")
	}
	h.renameLatch()
	if _, err := h.run("EXT_T", "main-review", HighInclude, "small_dense/HEALTHY_LOW"); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("extension authorized without the sealed condition: %v", err)
	}
}

func TestMainIsRefusedBeforeThePilotIsClosed(t *testing.T) {
	h := newHarness(t)
	if _, err := h.run("MAIN_T", "pilot-review", HighInclude); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("MAIN before the pilot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.root, "generations")); err == nil {
		t.Fatal("a generation directory exists after a refused authorization")
	}
}

func TestExtensionNeedsTheSealedConditionAndItsOwnAuthority(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[3] = SimOutcome{RunnerError: "arena-gate exit 7"} // required cell small_dense/LOW loses its slot
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	h.renameLatch()
	_, err = h.run("MAIN_T", "pilot-review", HighInclude)
	wantStop(t, err, H27)
	h.resolve(H27, 3)
	_, err = h.run("MAIN_T", "pilot-review", HighInclude)
	wantStop(t, err, T1)
	if h.sim.Runs[3] != 1 {
		t.Fatalf("G3 ran %d times (no retry allowed)", h.sim.Runs[3])
	}
	h.renameLatch()
	// Wrong justification is refused; the exact deficient cell is accepted.
	if _, err := h.run("EXT_T", "main-review", HighInclude, "small_sparse/HEALTHY_LOW"); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("wrong extension justification accepted: %v", err)
	}
	cells, err := ExtensionEligibility(fxSealed, h.state())
	if err != nil || strings.Join(cells, ",") != "small_dense/HEALTHY_LOW" {
		t.Fatalf("eligibility %v %v", cells, err)
	}
	res, err := h.run("EXT_T", "main-review", HighInclude, "small_dense/HEALTHY_LOW")
	wantStop(t, err, T2)
	if len(res.Closed) != 2 || h.state().LastClosed() != 6 || !h.state().CampaignComplete {
		t.Fatalf("extension closed %v", res.Closed)
	}
	// MAX is absolute: nothing beyond G6 exists or can be selected.
	if _, err := fxSealed.Config.CellFor(7); err == nil {
		t.Fatal("G7 exists")
	}
	if _, _, _, err := h.ctl.Selector.Select(7); err == nil {
		t.Fatal("G7 selected")
	}
}

func TestHighClassSkipIsTheOnlyDeviationAndStillSelects(t *testing.T) {
	h := newHarness(t)
	_, err := h.run("PILOT_T", "", HighSkipAllRemaining)
	wantStop(t, err, T1)
	g2 := h.state().Gen(2)
	if g2.Outcome != OutcomeSkipped || g2.Selected == nil || g2.Started || h.sim.Runs[2] != 0 {
		t.Fatalf("G2 (HIGH) %+v runs %d", g2, h.sim.Runs[2])
	}
	if _, err := os.Stat(filepath.Join(h.root, "generations", "G000002", "selection", "FREEZE.json")); err != nil {
		t.Fatal("a skipped generation must still be selected (freeze written)")
	}
}

// --- safety latches and locks ---

func TestStopLatchBlocksExecution(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, "control"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.ctl.LatchPath(), []byte("human stop\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := h.run("PILOT_T", "", HighInclude); !errors.Is(err, ErrStopped) {
		t.Fatalf("ran with a latch: %v", err)
	}
	if len(h.sim.Runs) != 0 {
		t.Fatal("an episode ran with the STOP latch present")
	}
	if _, err := os.Stat(filepath.Join(h.root, "ledger", "campaign-ledger.jsonl")); err == nil {
		t.Fatal("the ledger was written while latched")
	}
}

func TestConcurrentControllerIsRefused(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, "control"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(filepath.Join(h.root, "control", "RUN.lock"), LockInfo{PID: 999, BootID: "b", Acquired: time.Now()}, func(LockInfo) bool { return false }); err != nil {
		t.Fatal(err)
	}
	// A live holder: H07, latch written, nothing run.
	h.ctl.Cfg.Alive = func(LockInfo) bool { return true }
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H07)
	h.latched(H07)
	if len(h.sim.Runs) != 0 {
		t.Fatal("ran beside another controller")
	}
	// Another controller seen by observation is H07 too.
	h2 := newHarness(t)
	h2.sim.Others = []string{"pid 31337 arena-factory-campaign-run run"}
	_, err = h2.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H07)
}

func TestRunLockRecoveryIsHumanOnly(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, "control"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(h.root, "control", "RUN.lock")
	if _, err := AcquireLock(lock, LockInfo{PID: 999, BootID: "old-boot", Acquired: time.Now()}, func(LockInfo) bool { return false }); err != nil {
		t.Fatal(err)
	}
	_, err := h.run("PILOT_T", "", HighInclude)
	if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "stale run lock") {
		t.Fatalf("stale lock: %v", err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("the stale lock was stolen or removed by the controller")
	}
	if len(h.sim.Runs) != 0 {
		t.Fatal("ran over a stale lock")
	}
	if err := os.Remove(lock); err != nil { // the human, after inspection
		t.Fatal(err)
	}
	_, err = h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
}

// --- restart safety ---

func TestRestartFromEveryPhaseNeverDuplicatesExecution(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		wantRule RuleID // "" = the generation completes on restart
		wantRuns int
	}{
		{KindSelected, "", 1}, {KindPlanned, "", 1}, {KindPreflightOK, "", 1},
		{KindStart, H30, 0}, {KindEpisodeReturned, H30, 1}, {KindArchiveVerified, H30, 1}, {KindCleanupVerified, H30, 1},
		{KindAdmission, H30, 1}, {KindDQVerified, H30, 1}, {KindPostflightOK, H30, 1},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			h := newHarness(t)
			h.ctl.crashAfter, h.ctl.crashGen = tc.kind, 1
			if _, err := h.run("PILOT_T", "", HighInclude); !errors.Is(err, errCrash) {
				t.Fatalf("crash not simulated: %v", err)
			}
			freeze, _ := os.ReadFile(filepath.Join(h.root, "generations", "G000001", "selection", "FREEZE.json"))
			// A killed process leaves its lock: the restart refuses until a
			// human removes it.
			h.ctl = h.controller()
			if _, err := h.run("PILOT_T", "", HighInclude); err == nil || !strings.Contains(err.Error(), "stale run lock") {
				t.Fatalf("restart over the dead lock: %v", err)
			}
			if err := os.Remove(filepath.Join(h.root, "control", "RUN.lock")); err != nil {
				t.Fatal(err)
			}
			_, err := h.run("PILOT_T", "", HighInclude)
			if tc.wantRule == "" {
				wantStop(t, err, T1)
				again, _ := os.ReadFile(filepath.Join(h.root, "generations", "G000001", "selection", "FREEZE.json"))
				if string(again) != string(freeze) {
					t.Fatal("the restart re-selected instead of re-verifying the write-once freeze")
				}
			} else {
				wantStop(t, err, tc.wantRule)
				if g := h.state().Gen(1); !g.Closed || g.Outcome != OutcomeStopped || g.StopRule != H30 {
					t.Fatalf("in-flight G1 not consumed: %+v", g)
				}
			}
			if h.sim.Runs[1] != tc.wantRuns {
				t.Fatalf("G1 executed %d times, want %d (no duplicate execution)", h.sim.Runs[1], tc.wantRuns)
			}
		})
	}
}

func TestNoAutomaticRetryAfterAFailedGeneration(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[1] = SimOutcome{RunnerError: "arena-gate exit 9"}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H27)
	if _, err := h.run("PILOT_T", "", HighInclude); !errors.Is(err, ErrStopped) {
		t.Fatalf("ran with an open stop: %v", err)
	}
	h.resolve(H27, 1)
	_, err = h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	if h.sim.Runs[1] != 1 || h.sim.Runs[2] != 1 {
		t.Fatalf("runs %v: the failed G1 must never be retried", h.sim.Runs)
	}
	if g := h.state().Gen(1); g.Outcome != OutcomeStopped || g.StopRule != H27 {
		t.Fatalf("G1 %+v", g)
	}
}

// --- evidence gates (one generation each) ---

func TestEvidenceGatesBlockTheNextGeneration(t *testing.T) {
	for name, tc := range map[string]struct {
		out  SimOutcome
		rule RuleID
	}{
		"cleanup incomplete":     {SimOutcome{LeakWorld: true}, H09},
		"envelope not clean":     {SimOutcome{EnvelopeNotClean: true}, H08},
		"archive incomplete":     {SimOutcome{Archive: "incomplete"}, H10},
		"archive unreadable":     {SimOutcome{Archive: "unreadable"}, H11},
		"checksum mismatch":      {SimOutcome{Archive: "checksum"}, H12},
		"manifest/sidecar":       {SimOutcome{ManifestSidecarMismatch: true}, H13},
		"verdict rewrite":        {SimOutcome{VerdictRewrite: true}, H16},
		"blind zero fill":        {SimOutcome{ZeroFill: true}, H17},
		"required MISSING":       {SimOutcome{MissingCPU: true}, H19},
		"collection failed":      {SimOutcome{CollectionFailed: true}, H18},
		"second live world":      {SimOutcome{SecondWorld: true}, H06},
		"TRAINABLE+EXCLUDE":      {SimOutcome{Fitness: "EXCLUDE", FitnessReasons: []string{"PROVENANCE_MISSING"}}, H03},
		"cleanup-failed verdict": {SimOutcome{Disposition: "NOT_TRAINABLE", ScientificReasons: []string{"CLEANUP_FAILED"}}, H08},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.sim.Outcomes[1] = tc.out
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, tc.rule)
			h.latched(tc.rule)
			if h.state().Gen(2) != nil {
				t.Fatal("G2 was touched after a blocking stop at G1")
			}
			if h.sim.Runs[2] != 0 {
				t.Fatal("G2 executed")
			}
		})
	}
}

func TestTrainableExcludeWithoutProvenanceDefectIsH33(t *testing.T) {
	_, stops := ClassifyOutcome(fxSealedOrLoad(t), 1, "HEALTHY_LOW", "TRAINABLE", "EXCLUDE", []string{"LOAD_PROFILE_RECORD_MISSING"}, nil)
	if len(stops) != 1 || stops[0].Rule != H33 {
		t.Fatalf("stops %v", stops)
	}
}

func fxSealedOrLoad(t *testing.T) campaign.SelectorConfigV2 {
	s, _ := fixture(t)

	return s.Config
}

func TestFrozenDatasetMutationBlocks(t *testing.T) {
	for ds, rule := range map[string]RuleID{"dataset-v1": H14, "dataset-v1.1-pre-v4": H15} {
		t.Run(ds, func(t *testing.T) {
			h := newHarness(t)
			h.sim.Frozen[ds]["SHA256SUMS"] = "mutated"
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, rule)
			if len(h.sim.Runs) != 0 {
				t.Fatal("ran over a mutated frozen dataset")
			}
		})
	}
}

func TestHostInotifyBelowTheAuthorityBlocksWithoutRemediation(t *testing.T) {
	h := newHarness(t)
	h.sim.Host.InotifyInstances = 512
	for n := range h.sim.Host.NodeInotify {
		h.sim.Host.NodeInotify[n] = 512
	}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H25)
	raw, _ := os.ReadFile(h.ctl.LatchPath())
	for _, want := range []string{"HOST_INOTIFY_PREFLIGHT=RED", "REQUIRED=1024", "HUMAN_ACTION_REQUIRED=YES", "current=512"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("latch lacks %s: %s", want, raw)
		}
	}
	if h.sim.Host.InotifyInstances != 512 || h.sim.Runs[1] != 0 {
		t.Fatal("the host value changed or an episode ran")
	}
	v := Inotify(fxSealed.Config, h.sim.Host)
	if v.Preflight != "RED" || !v.HumanActionRequired || v.AutoRemediation || v.Required != 1024 || v.Current != 512 {
		t.Fatalf("inotify verdict %+v", v)
	}
	// Exactly the authority on host and every node is GREEN.
	ok := NewSim(fxSealed, testAuthority).Host
	if v := Inotify(fxSealed.Config, ok); v.Preflight != "GREEN" || v.HumanActionRequired {
		t.Fatalf("authority value verdict %+v", v)
	}
}

func TestOtherHostFloorsBlock(t *testing.T) {
	for name, mutate := range map[string]func(*HostReport){
		"disk":          func(r *HostReport) { r.DiskFreeGiB = 5 },
		"memory":        func(r *HostReport) { r.MemAvailableGiB = 4 },
		"node pressure": func(r *HostReport) { r.Nodes[1].Pressure = []string{"DiskPressure"} },
		"node notready": func(r *HostReport) { r.Nodes[2].Ready = false },
		"prometheus":    func(r *HostReport) { r.PrometheusReady = false },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			mutate(&h.sim.Host)
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, H25)
		})
	}
	for name, tc := range map[string]struct {
		mutate func(*HostReport)
		rule   RuleID
	}{
		"cohort uid":    {func(r *HostReport) { r.KubeSystemUID = "other" }, H21},
		"cohort cpus":   {func(r *HostReport) { r.CPUs = 32 }, H21},
		"image missing": {func(r *HostReport) { r.ImageOnNodes["arena-day6-worker"] = "" }, H22},
		"probe error":   {func(r *HostReport) { r.Errors = []string{"kubectl: timeout"} }, H24},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.mutate(&h.sim.Host)
			_, err := h.run("PILOT_T", "", HighInclude)
			wantStop(t, err, tc.rule)
		})
	}
	h := newHarness(t)
	h.sim.PausedDay6 = false
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H23)
}

func TestUnauthorizedWritesAreRefusedAndDetected(t *testing.T) {
	h := newHarness(t)
	err := h.ctl.write(1, "/tmp/outside-the-campaign-root.json", []byte("x"))
	if s, ok := asStops(err); !ok || s[0].Rule != H26 {
		t.Fatalf("write outside root: %v", err)
	}
	if _, err := os.Stat("/tmp/outside-the-campaign-root.json"); err == nil {
		t.Fatal("the refused write happened")
	}
	if err := h.ctl.write(1, filepath.Join(Day7BRoot, "x"), nil); err == nil {
		t.Fatal("Day7B write accepted")
	}
	// A protected root changing between init and the next preflight.
	_, err = h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	h.renameLatch()
	h.sim.Roots["/sim/protected/a"] = "digest-changed"
	_, err = h.run("MAIN_T", "pilot-review", HighInclude)
	wantStop(t, err, H26)
}

func TestDay7BIsNeverAPathTheControllerTouches(t *testing.T) {
	h := newHarness(t)
	h.ctl.Cfg.ProtectedRoots = append(h.ctl.Cfg.ProtectedRoots, Day7BRoot+"/models")
	_, err := h.run("PILOT_T", "", HighInclude)
	if s, ok := asStops(err); !ok || s[0].Rule != H35 {
		t.Fatalf("Day7B protected root: %v", err)
	}
	if _, err := os.Stat(h.root); err == nil {
		t.Fatal("the campaign root was created for a Day7B configuration")
	}
	h2 := newHarness(t)
	h2.ctl.Cfg.Root = Day7BRoot + "/campaign"
	if _, err := h2.run("PILOT_T", "", HighInclude); err == nil {
		t.Fatal("a Day7B campaign root accepted")
	}
}

// --- ledger integrity ---

func TestLedgerRefusesSkippedDuplicateAndTamperedRecords(t *testing.T) {
	h := newHarness(t)
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1)
	path := filepath.Join(h.root, "ledger", "campaign-ledger.jsonl")
	l, err := OpenLedger(path, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := fixture(t)
	entries := l.Entries()
	var start Entry
	for _, e := range entries {
		if e.Kind == KindStart && e.Generation == 1 {
			start = e
		}
	}
	// A second START of an already executed episode is H29.
	dup := append(append([]Entry(nil), entries...), start)
	if _, err := DeriveState(s.Config, dup); err == nil || !strings.Contains(err.Error(), "H29") {
		t.Fatalf("duplicate START accepted: %v", err)
	}
	// Recording G4 while G3 is next (a skipped generation) is H29.
	skip := append(append([]Entry(nil), entries...), Entry{Kind: KindSelected, Generation: 4, Record: json.RawMessage(`{}`)})
	if _, err := DeriveState(s.Config, skip); err == nil || !strings.Contains(err.Error(), "H29") {
		t.Fatalf("skipped generation accepted: %v", err)
	}
	// Re-opening an accepted generation is H29.
	rerun := append(append([]Entry(nil), entries...), Entry{Kind: KindSelected, Generation: 1, Record: json.RawMessage(`{}`)})
	if _, err := DeriveState(s.Config, rerun); err == nil {
		t.Fatal("rerun of an accepted generation accepted")
	}
	// A flipped byte breaks the hash chain.
	raw, _ := os.ReadFile(path)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"generation":1`, `"generation":2`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(path, ModeDryRun); !errors.Is(err, ErrLedger) {
		t.Fatalf("tampered ledger accepted: %v", err)
	}
	// A dry-run ledger can never be extended by a live controller.
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(path, ModeLive); !errors.Is(err, ErrLedger) {
		t.Fatalf("dry-run ledger opened LIVE: %v", err)
	}
	h.renameLatch()
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"generation":1`, `"generation":2`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = h.run("MAIN_T", "pilot-review", HighInclude)
	wantStop(t, err, H29)
}

func TestDuplicateRunDirectoryIsRefused(t *testing.T) {
	h := newHarness(t)
	_, freezes := fixture(t)
	cid := "D7F4_TEST_CONTROLLER_V2-G000001"
	if freezes[0].CampaignID+"-G000001" != cid {
		t.Fatal("fixture id changed")
	}
	if err := os.MkdirAll(filepath.Join(h.root, "generations", "G000001", "run", cid), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H28)
	if h.sim.Runs[1] != 0 {
		t.Fatal("executed into an existing run directory")
	}
}

func TestAbortIsNeverResumed(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[1] = SimOutcome{SecondWorld: true}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H06)
	if err := os.Rename(h.ctl.LatchPath(), h.ctl.LatchPath()+".reviewed"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"schema": ResolutionSchema, "resolved_rule": H06, "generation": 1, "decision": "CONTINUE"})
	path := filepath.Join(t.TempDir(), "r.json")
	_ = os.WriteFile(path, raw, 0o444)
	sum := sha256.Sum256(raw)
	if err := h.controller().Resume(path, hex.EncodeToString(sum[:]), "human"); err == nil {
		t.Fatal("an ABORT was resumed")
	}
	if _, err := h.run("PILOT_T", "", HighInclude); err == nil {
		t.Fatal("an ABORTED campaign ran")
	}
}

// --- REVIEW / EXCLUDE / NOT_TRAINABLE ---

func TestOneReviewContinuesTwoConsecutivePause(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[1] = SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"TELEMETRY_COVERAGE_LOW"}}
	_, err := h.run("PILOT_T", "", HighSkipAllRemaining) // G2 (HIGH) skipped
	wantStop(t, err, T1)
	if c := h.state().Gen(1).ClosedRec.OutcomeClass; c != ClassReviewContinue {
		t.Fatalf("G1 class %s", c)
	}
	h2 := newHarness(t)
	h2.sim.Outcomes[1] = SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"TELEMETRY_COVERAGE_LOW"}}
	h2.sim.Outcomes[2] = SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"LOAD_PROFILE_NOT_QUALIFIED"}}
	_, err = h2.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H32) // HIGH not qualified (optional profile) and two consecutive REVIEW
}

func TestNotTrainableSingleContinuesConsecutiveStops(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[1] = SimOutcome{Disposition: "NOT_TRAINABLE", ScientificReasons: []string{"EFFECT_NOT_OBSERVED"}}
	h.sim.Outcomes[2] = SimOutcome{Disposition: "NOT_TRAINABLE", ScientificReasons: []string{"LOAD_NOT_REALIZED"}}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H32)
	if c := h.state().Gen(1).ClosedRec.OutcomeClass; c != ClassNotTrainableContinue {
		t.Fatalf("a single legitimate NOT_TRAINABLE must continue, got %s", c)
	}
}

func TestPatternThresholdsAreTheSealedOnes(t *testing.T) {
	s, _ := fixture(t)
	c := s.Config
	row := func(g int64, class, fitness string, reasons ...string) PatternRow {
		return PatternRow{Generation: g, Cell: "small_sparse/HEALTHY_LOW", Class: class, Fitness: fitness, Reasons: reasons}
	}
	inc := func(g int64) PatternRow {
		return PatternRow{Generation: g, Cell: "c/" + string(rune('a'+g)), Class: ClassInclude, Fitness: "INCLUDE"}
	}
	var ten []PatternRow
	for g := int64(1); g <= 10; g++ {
		ten = append(ten, inc(g))
	}
	if s := EvaluatePatterns(c, ten); len(s) != 0 {
		t.Fatalf("clean history stopped: %v", s)
	}
	// REVIEW fraction: 2/10 = 0.20 is allowed, 3/10 is not (non-adjacent).
	two := append([]PatternRow(nil), ten...)
	two[2] = PatternRow{Generation: 3, Cell: "x/1", Class: ClassReviewContinue, Fitness: "REVIEW", Reasons: []string{"TELEMETRY_COVERAGE_LOW"}}
	two[6] = PatternRow{Generation: 7, Cell: "x/2", Class: ClassReviewContinue, Fitness: "REVIEW", Reasons: []string{"LOAD_PROFILE_NOT_QUALIFIED"}}
	if s := EvaluatePatterns(c, two); len(s) != 0 {
		t.Fatalf("REVIEW 2/10 stopped: %v", s)
	}
	three := append([]PatternRow(nil), two...)
	three[9] = PatternRow{Generation: 10, Cell: "x/3", Class: ClassReviewContinue, Fitness: "REVIEW", Reasons: []string{"X_REASON"}}
	if s := EvaluatePatterns(c, three); !hasDetail(s, "REVIEW fraction") {
		t.Fatalf("REVIEW 3/10 not stopped: %v", s)
	}
	// EXCLUDE fraction 3/10 > 0.20 (NOT_TRAINABLE counts as EXCLUDE).
	ex := append([]PatternRow(nil), ten...)
	for i, g := range []int{1, 4, 7} {
		ex[g] = PatternRow{Generation: int64(g + 1), Cell: "n/" + string(rune('a'+i)), Class: ClassNotTrainableContinue, Fitness: "EXCLUDE", Reasons: []string{"R" + string(rune('a'+i))}}
	}
	if s := EvaluatePatterns(c, ex); !hasDetail(s, "EXCLUDE fraction") || !hasDetail(s, "NOT_TRAINABLE fraction") {
		t.Fatalf("EXCLUDE/NOT_TRAINABLE 3/10 not stopped: %v", s)
	}
	// Fractions are not evaluated before 8 executed generations.
	if s := EvaluatePatterns(c, []PatternRow{inc(1), row(2, ClassNotTrainableContinue, "EXCLUDE", "A"), inc(3)}); len(s) != 0 {
		t.Fatalf("fraction evaluated on 3 generations: %v", s)
	}
	// The same reason in a third episode stops.
	same := []PatternRow{row(1, ClassReviewContinue, "REVIEW", "R"), inc(2), {Generation: 3, Cell: "y/1", Class: ClassReviewContinue, Fitness: "REVIEW", Reasons: []string{"R"}}, inc(4), {Generation: 5, Cell: "y/2", Class: ClassReviewContinue, Fitness: "REVIEW", Reasons: []string{"R"}}}
	if s := EvaluatePatterns(c, same); !hasDetail(s, "reason R in 3") {
		t.Fatalf("same reason x3 not stopped: %v", s)
	}
	// Two NOT_TRAINABLE in one cell stop.
	cell := []PatternRow{row(1, ClassNotTrainableContinue, "EXCLUDE", "A"), inc(2), row(3, ClassNotTrainableContinue, "EXCLUDE", "B")}
	if s := EvaluatePatterns(c, cell); !hasDetail(s, "NOT_TRAINABLE (max 1)") {
		t.Fatalf("cell NOT_TRAINABLE x2 not stopped: %v", s)
	}
}

func hasDetail(stops []Stop, sub string) bool {
	for _, s := range stops {
		if s.Rule == H32 && strings.Contains(s.Detail, sub) {
			return true
		}
	}

	return false
}

// --- the scorecard ---

func TestScorecardIsDeterministicAndDerivedFromTheLedger(t *testing.T) {
	h := newHarness(t)
	h.sim.Outcomes[2] = SimOutcome{Fitness: "REVIEW", FitnessReasons: []string{"TELEMETRY_COVERAGE_LOW"}}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, T1) // a single continuable REVIEW (coverage) on HIGH continues
	s, _ := fixture(t)
	_, l, err := Status(s, h.root, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	a, err := BuildScorecard(s, l.Entries(), l.HeadSHA256(), false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := BuildScorecard(s, l.Entries(), l.HeadSHA256(), false)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatal("scorecard is not deterministic")
	}
	if a.Totals.ExecutedGenerations != 2 || a.Totals.Include.Count != 1 || a.Totals.Review.Count != 1 || a.Totals.ReviewStopCount != 0 {
		t.Fatalf("totals %+v", a.Totals)
	}
	r1 := a.Generations[0]
	if *r1.CPUState != "OBSERVED_VALUE" || *r1.TelemetryMissing != 0 || *r1.DatasetFitness != "INCLUDE" || r1.ArchiveResult != "VERIFIED" ||
		r1.CleanupResult != "COMPLETE" || *r1.ScientificVerdict != "TRAINABLE" || r1.OutcomeClass != ClassInclude || r1.RejectedCandidateReasons == nil {
		t.Fatalf("row 1 %+v", r1)
	}
	if a.Acceptance.Verdict != VerdictInProgress {
		t.Fatalf("acceptance %+v", a.Acceptance)
	}
}

func TestAcceptanceLevels(t *testing.T) {
	s, _ := fixture(t)
	c := s.Config
	f := func(v float64) *float64 { return &v }
	mk := func(exec, inc, rev, nt int) Scorecard {
		t := Totals{ExecutedGenerations: exec, Include: CountRate{inc, f(float64(inc) / float64(exec))}, Review: CountRate{rev, f(float64(rev) / float64(exec))},
			NotTrainable: CountRate{nt, f(float64(nt) / float64(exec))}, RegimeDistribution: map[string]*Distribution{}, ProfileDistribution: map[string]*Distribution{},
			CellDistribution: map[string]*Distribution{}}
		for _, r := range c.Regimes.Eligible {
			t.RegimeDistribution[r] = &Distribution{Include: 9}
		}
		for _, p := range []string{"HEALTHY_LOW", "HEALTHY_NORMAL"} {
			t.ProfileDistribution[p] = &Distribution{Include: 12}
		}
		for _, cell := range c.Schedule {
			t.CellDistribution[cell.Regime+"/"+cell.LoadProfile] = &Distribution{Include: 3}
		}
		t.MaxRegimeShare, t.MaxProfileShare = f(0.34), f(0.45)

		return Scorecard{Totals: t}
	}
	closed := &State{Gens: map[int64]*GenState{}, lastClosed: 4}
	if v := EvaluateAcceptance(c, mk(4, 4, 0, 0), closed, true).Verdict; v != VerdictGreenComplete {
		t.Fatalf("clean campaign %s", v)
	}
	if v := EvaluateAcceptance(c, mk(4, 3, 0, 1), closed, true).Verdict; v != VerdictRedAborted && v != VerdictGreenWithReview {
		t.Fatalf("one NOT_TRAINABLE in four: %s", v)
	}
	noisy := mk(36, 29, 4, 3)
	if v := EvaluateAcceptance(c, noisy, closed, true).Verdict; v == VerdictGreenComplete {
		t.Fatal("a noisy campaign passed GREEN_COMPLETE")
	}
	aborted := &State{Gens: map[int64]*GenState{}, Aborted: true, AbortStop: &Stop{Rule: H06}}
	if v := EvaluateAcceptance(c, mk(4, 4, 0, 0), aborted, true).Verdict; v != VerdictRedAborted {
		t.Fatalf("aborted campaign %s", v)
	}
	if v := EvaluateAcceptance(c, mk(4, 4, 0, 0), closed, false).Verdict; v != VerdictInProgress {
		t.Fatalf("open campaign %s", v)
	}
}

// --- outcome independence and the production selector ---

func TestSelectionIsIndependentOfEpisodeOutcomes(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: selects campaign generations under two outcome histories, generating every candidate world")
	}
	s, freezes := fixture(t)
	runWith := func(outcomes map[int64]SimOutcome) map[int64]string {
		h := newHarness(t)
		h.ctl.Selector = SealedSelector{Sealed: s, Runtime: testRuntime} // real derivation, no pin
		for g, o := range outcomes {
			h.sim.Outcomes[g] = o
		}
		_, _ = h.run("PILOT_T", "", HighInclude)
		h.renameLatchIfAny()
		_, _ = h.run("MAIN_T", "pilot-review", HighInclude)
		out := map[int64]string{}
		for g := int64(1); g <= 4; g++ {
			if raw, err := os.ReadFile(filepath.Join(h.root, "generations", fmtG(g), "selection", "FREEZE.json")); err == nil {
				sum := sha256.Sum256(raw)
				out[g] = hex.EncodeToString(sum[:])
			}
		}

		return out
	}
	good := runWith(nil)
	bad := runWith(map[int64]SimOutcome{
		1: {Disposition: "NOT_TRAINABLE", ScientificReasons: []string{"EFFECT_NOT_OBSERVED"}},
		2: {Fitness: "REVIEW", FitnessReasons: []string{"TELEMETRY_COVERAGE_LOW"}},
	})
	if len(good) != 4 {
		t.Fatalf("clean run selected %d generations", len(good))
	}
	for g, sha := range bad {
		if good[g] != sha {
			t.Fatalf("G%d selection changed with the outcomes of earlier generations", g)
		}
	}
	for g := int64(1); g <= 4; g++ {
		_, want, _ := freezes[g-1].Encode()
		if good[g] != want {
			t.Fatalf("G%d live selection differs from the offline preview", g)
		}
	}
}

func fmtG(g int64) string { return "G" + strings.Repeat("0", 6-len(itoa(g))) + itoa(g) }

func itoa(g int64) string {
	b, _ := json.Marshal(g)

	return string(b)
}

func (h *harness) renameLatchIfAny() {
	if _, err := os.Stat(h.ctl.LatchPath()); err == nil {
		h.renameLatch()
	}
}

func TestSealedSelectorRefusesAFreezeOffThePinnedPreview(t *testing.T) {
	s, freezes := fixture(t)
	p := Preview{Generations: make([]PreviewEntry, 6)}
	for i, f := range freezes {
		_, sha, _ := f.Encode()
		p.Generations[i] = PreviewEntry{Generation: int64(i + 1), FreezeSHA256: sha}
	}
	p.Generations[0].FreezeSHA256 = strings.Repeat("0", 64)
	h := newHarness(t)
	h.ctl.Selector = SealedSelector{Sealed: s, Runtime: testRuntime, Preview: &p}
	_, err := h.run("PILOT_T", "", HighInclude)
	wantStop(t, err, H02)
}

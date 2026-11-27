package productionrun

import (
	"bytes"
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// Continuous semantics: two full epochs run back to back with no block
// boundary, P-sequence identity, one ledger segment per epoch, evaluator
// truth for every slot and a sealed SHA256SUMS per slot.
func TestContinuousProductionRunsAcrossEpochs(t *testing.T) {
	h := fullHarness(t)
	res, err := h.run(48, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 48 || res.Closed[0] != 1 || res.Closed[47] != 48 {
		t.Fatalf("closed %v", res.Closed)
	}
	st := h.state()
	if st.NextSequence() != 49 || len(st.Epochs) != 2 || st.Unresolved != nil {
		t.Fatalf("state next=%d epochs=%d unresolved=%v", st.NextSequence(), len(st.Epochs), st.Unresolved)
	}
	for _, e := range []string{"E0001.jsonl", "E0002.jsonl"} {
		if _, err := os.Stat(filepath.Join(h.root, "ledger", e)); err != nil {
			t.Fatalf("ledger segment %s: %v", e, err)
		}
	}
	healthy, faulted := 0, 0
	for seq := int64(1); seq <= 48; seq++ {
		g := st.Gen(seq)
		if g == nil || !g.Closed || g.Closing.Outcome != OutcomeAccepted || g.Closing.OutcomeClass != ClassInclude {
			t.Fatalf("P%06d %+v", seq, g)
		}
		id := production.ProductionID(seq)
		if _, err := os.Stat(filepath.Join(h.root, "episodes", id, "SHA256SUMS")); err != nil {
			t.Fatalf("%s not sealed: %v", id, err)
		}
		rec, _, err := experimenttruth.Read(filepath.Join(h.root, "evaluator-private", id, "experiment-truth"), g.Selected.EpisodeID)
		if err != nil {
			t.Fatalf("%s truth: %v", id, err)
		}
		switch g.Selected.EpisodeMode {
		case factory.EpisodeModeHealthy:
			healthy++
			if rec.InjectionTime != nil {
				t.Fatal("healthy truth with injection")
			}
		case factory.EpisodeModeControlledFault:
			faulted++
			if rec.InjectionTime == nil || rec.RecoveryComplete == nil || rec.HarnessRecoveryRole != "EXPERIMENT_RESTORATION" {
				t.Fatalf("%s fault truth %+v", id, rec)
			}
		}
		if h.sim.Runs[seq] != 1 {
			t.Fatalf("%s ran %d times", id, h.sim.Runs[seq])
		}
	}
	if healthy != 28 || faulted != 20 {
		t.Fatalf("healthy %d faulted %d, want 28/20", healthy, faulted)
	}
	// The ledger never carries evaluator truth content, only its digest.
	raw, _ := os.ReadFile(filepath.Join(h.root, "ledger", "E0001.jsonl"))
	for _, tok := range []string{"injection_time", "recovery_start", "fault_target"} {
		if bytes.Contains(raw, []byte(tok)) {
			t.Fatalf("ledger carries %s", tok)
		}
	}
}

// Outcome independence: E0002 is the same bytes whether E0001's outcomes
// were all clean, full of NOT_TRAINABLE/REVIEW/EXCLUDE, or never executed.
func TestNextEpochIsIndependentOfOutcomes(t *testing.T) {
	clean := fullHarness(t)
	if _, err := clean.run(25, nil); err != nil {
		t.Fatal(err)
	}
	noisy := fullHarness(t)
	for seq := int64(1); seq <= 24; seq += 3 {
		noisy.sim.Outcomes[seq] = SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonEffectNotObserved)}}
	}
	noisy.sim.Outcomes[2] = SimOutcome{Fitness: string(factory.FitnessReview), FitnessReasons: []string{string(factory.DQLoadProfileNotQualified)}}
	// Let the noisy run continue: the thresholds only ever stop.
	noisy.s.Authority.Controller.ReviewThresholds.MaxNotTrainableFraction = 1
	noisy.s.Authority.Controller.ReviewThresholds.MaxExcludeFraction = 1
	noisy.s.Authority.Controller.ReviewThresholds.MaxReviewFraction = 1
	noisy.s.Authority.Controller.ReviewThresholds.SameReasonWindowLimit = 100
	noisy.s.Authority.Controller.ReviewThresholds.SameFamilyEffectNotObservedConsecutive = 100
	if _, err := noisy.run(25, nil); err != nil {
		t.Fatal(err)
	}
	read := func(h *harness, e int64) []byte {
		raw, err := os.ReadFile(production.Layout{Root: h.root}.SchedulePath(e))
		if err != nil {
			t.Fatal(err)
		}

		return raw
	}
	a2, b2 := read(clean, 2), read(noisy, 2)
	if !bytes.Equal(read(clean, 1), read(noisy, 1)) || !bytes.Equal(a2, b2) {
		t.Fatal("an epoch schedule depends on outcomes")
	}
	// Never-executed: seal E0002 straight from E0001's schedule hash.
	fresh := production.Layout{Root: filepath.Join(t.TempDir(), "fresh")}
	_, sha1, err := SealEpoch(fresh, clean.s, testRuntime, clean.params, 1, "", fakeJudge{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = SealEpoch(fresh, clean.s, testRuntime, clean.params, 2, sha1, fakeJudge{})
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := os.ReadFile(fresh.SchedulePath(2))
	if !bytes.Equal(c2, a2) {
		t.Fatal("E0002 differs when E0001 never ran")
	}
	if st := noisy.state(); st.Epochs[2].PriorScheduleSHA256 != sha1 {
		t.Fatal("ledger did not pin the prior schedule hash")
	}
}

// The selection authority is reached only through SealEpoch, whose inputs
// are authority, runtime, sealed parameters, epoch index and prior hash.
func TestSealEpochHasNoOutcomeInput(t *testing.T) {
	af, err := parser.ParseFile(token.NewFileSet(), "epoch.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range af.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		for _, bad := range []string{"dataset", "experimenttruth", "episodestore", "evaluator"} {
			if strings.HasSuffix(p, "/"+bad) {
				t.Fatalf("epoch.go imports %s", p)
			}
		}
	}
	src, _ := os.ReadFile("epoch.go")
	for _, bad := range []string{"Ledger", "State", "Sidecar", "Manifest", "Outcome"} {
		if bytes.Contains(src, []byte(bad)) {
			t.Fatalf("epoch.go references %s", bad)
		}
	}
}

// Restart safety: a crash right after any transition never re-runs a
// started episode, never loses a slot and never skips one silently.
func TestRestartAfterACrashAtEveryPhase(t *testing.T) {
	for _, kind := range []string{KindEpochSealed, KindSlotSelected, KindPlanned, KindPreflightOK, KindStart, KindObservation, KindEpisodeReturned,
		KindArchiveVerified, KindCleanupVerified, KindAdmission, KindTruthRecorded, KindDQVerified, KindPostflightOK, KindClosed} {
		t.Run(kind, func(t *testing.T) {
			h := fullHarness(t)
			const target = 3 // a CONTROLLED_FAULT slot
			_, err := h.run(0, func(c *Config) {
				c.CrashAfter, c.CrashAfterSequence = kind, target
				if kind == KindEpochSealed {
					c.CrashAfterSequence = 0
				}
			})
			if !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			// A crashed controller leaves a stale lock: the restart refuses
			// until a human inspects it.
			if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "stale") {
				t.Fatalf("restart over a stale lock: %v", err)
			}
			h.humanResolve("")
			res, err := h.run(4, nil)
			started := map[string]bool{KindStart: true, KindObservation: true, KindEpisodeReturned: true, KindArchiveVerified: true,
				KindCleanupVerified: true, KindAdmission: true, KindTruthRecorded: true, KindDQVerified: true, KindPostflightOK: true}
			st := h.state()
			switch {
			case started[kind]:
				if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "H30" || st.Gen(target).Closing.Outcome != OutcomeInterrupted {
					t.Fatalf("in-flight crash after %s: %v / %+v", kind, err, st.Gen(target))
				}
				h.humanResolve("H30")
				if _, err := h.run(2, nil); err != nil {
					t.Fatal(err)
				}
			default:
				if err != nil {
					t.Fatalf("pre-start crash after %s: %v (closed %v)", kind, err, res.Closed)
				}
			}
			st = h.state()
			want := 1
			if kind == KindStart {
				want = 0 // crashed after START, before the runner: consumed, never re-run
			}
			if h.sim.Runs[target] != want {
				t.Fatalf("P%06d ran %d times", target, h.sim.Runs[target])
			}
			if st.NextSequence() < target+2 {
				t.Fatalf("production did not continue past P%06d (next %d)", target, st.NextSequence())
			}
		})
	}
}

// Human STOP: honored at the next boundary, never interrupting the running
// episode; resumable after a human resolution.
func TestHumanStopIsHonoredAtTheBoundaryAndResumes(t *testing.T) {
	h := fullHarness(t)
	h.sim.Outcomes[5] = SimOutcome{OnRun: func() { h.writeStopRequest(ReasonHumanStop) }}
	_, err := h.run(0, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "S01" || lastStop(st).Class != ClassHumanStop {
		t.Fatalf("stop %v / %+v", err, lastStop(st))
	}
	if g := st.Gen(5); g == nil || g.Closing == nil || g.Closing.Outcome != OutcomeAccepted {
		t.Fatalf("the running episode was interrupted: %+v", g)
	}
	if st.Gen(6) != nil {
		t.Fatal("a slot was selected after the STOP request")
	}
	if _, err := os.Stat(filepath.Join(h.root, "control", "STOP-REQUEST.json")); err != nil {
		t.Fatal("the controller removed the human's STOP request")
	}
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) {
		t.Fatal("ran with the latch present")
	}
	h.humanResolve("S01")
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	if h.state().NextSequence() != 8 {
		t.Fatal("did not resume at P000006")
	}
}

// Dataset sufficiency is a human decision that ends the production under
// this authority: no resume, no further slot.
func TestDatasetSufficiencyEndsTheProduction(t *testing.T) {
	h := fullHarness(t)
	h.sim.Outcomes[2] = SimOutcome{OnRun: func() { h.writeStopRequest(ReasonDatasetSufficiency) }}
	_, err := h.run(0, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || !st.Terminated || lastStop(st).Rule != "S02" {
		t.Fatalf("%v %+v", err, lastStop(st))
	}
	h.humanResolve("")
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("terminated production ran: %v", err)
	}
	res := Resolution{}
	_ = res
	if err := h.controller(nil).Resume("/nonexistent", strings.Repeat("0", 64), "x"); err == nil {
		t.Fatal("resume of a terminated production accepted")
	}
}

func TestStopRequestPresentAtStartRefusesAndUnexpectedLatchAborts(t *testing.T) {
	h := fullHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, "control"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.writeStopRequest(ReasonHumanStop)
	if _, err := h.run(1, nil); !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "STOP request") {
		t.Fatalf("started with a STOP request present: %v", err)
	}
	h.humanResolve("")
	h.sim.Outcomes[2] = SimOutcome{OnRun: func() {
		_ = os.WriteFile(filepath.Join(h.root, "control", "STOP"), []byte("x"), 0o444)
	}}
	_, err := h.run(0, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || !st.Aborted || st.AbortStop.Rule != "H07" {
		t.Fatalf("foreign latch: %v %+v", err, st.AbortStop)
	}
}

func TestDiskFloors(t *testing.T) {
	f := sealedAuthority(t).Authority.Controller.Disk
	for free, want := range map[float64]string{111: DiskOK, 40: DiskOK, 39.9: DiskWarning, 25: DiskWarning, 24.9: DiskPause, 12: DiskPause, 11.9: DiskHardStop} {
		if got := DiskVerdict(f, free); got != want {
			t.Errorf("free %.1f: %s, want %s", free, got, want)
		}
	}
	// Warning: recorded once, the production continues.
	h := fullHarness(t)
	h.sim.DiskFreeGiB = 35
	if _, err := h.run(3, nil); err != nil {
		t.Fatal(err)
	}
	warnings := 0
	_, l, _ := Status(h.root, ModeDryRun)
	for _, e := range l.Entries() {
		if e.Kind == KindDiskWarning {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("%d DISK_WARNING records", warnings)
	}
	// Pause: at the boundary, before the next slot is selected (not consumed).
	h.sim.DiskFreeGiB = 20
	_, err := h.run(1, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "D01" || st.Gen(4) != nil {
		t.Fatalf("pause: %v %+v", err, lastStop(st))
	}
	h.sim.DiskFreeGiB = 111
	h.humanResolve("D01")
	// Hard stop: mid-episode, the episode is cancelled and the slot consumed.
	h.sim.Outcomes[4] = SimOutcome{DiskFreeDuring: 10}
	_, err = h.run(1, nil)
	st = h.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "D02" || st.Gen(4).Closing.Outcome != OutcomeStopped {
		t.Fatalf("hard stop: %v %+v", err, lastStop(st))
	}
}

// No observer may delete or prune evidence: the package has no deleting
// call outside the qualified lock release it reuses.
func TestNoObserverDeletes(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		var code []string
		for _, line := range strings.Split(string(src), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "//") {
				code = append(code, line)
			}
		}
		body := strings.Join(code, "\n")
		for _, bad := range []string{"os.Remove", "os.RemoveAll", "os.Truncate", ".Truncate(", "\"docker\"", "prune"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %s", f, bad)
			}
		}
	}
}

func TestAuthorizationNegatives(t *testing.T) {
	h := fullHarness(t)
	st := &State{Epochs: map[int64]EpochSealedRecord{}, Gens: map[int64]*GenState{}}
	ctx := AuthorizationContext{Sealed: h.s, Runtime: testRuntime, Params: h.params, Binaries: testBinaries, Mode: ModeDryRun, SHA256: h.sha}
	if err := h.auth.Validate(ctx, st); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		mut func(a *Authorization, c *AuthorizationContext, st *State)
	}{
		"MAIN_B2 authorization file": {func(_ *Authorization, c *AuthorizationContext, _ *State) {
			c.SHA256 = "de695ff3bc33094ddfbb58fe325b6bec52918b2a5d377d8257f7289c6e5e8b67"
		}},
		"PILOT_B1 authorization file": {func(_ *Authorization, c *AuthorizationContext, _ *State) {
			c.SHA256 = "f188bc773e87a88a0535813899ad78a301523dd2ff9273c3f2fdacad049ee8ca"
		}},
		"bounded campaign id": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.CampaignID = "D7F4_BOUNDED_16VCPU_CAMPAIGN_V1"
		}},
		"other authority": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.ProductionAuthoritySHA256 = strings.Repeat("9", 64)
		}},
		"other runtime": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.Runtime.GeneratorSHA = strings.Repeat("e", 40)
		}},
		"other binaries": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.Binaries.ArenaGateSHA256 = strings.Repeat("8", 64)
		}},
		"other params": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.SealedParametersSHA256 = strings.Repeat("7", 64)
		}},
		"live mode":            {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.Mode = ModeLive }},
		"no human":             {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.AuthorizedBy = "" }},
		"fault without canary": {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.CanaryReviewRef = "" }},
		"receipt not sealed": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.GateAReceipts["F-ERROR-RATE"] = strings.Repeat("6", 64)
		}},
		"deferred family": {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.FaultFamilies = []string{"BAD_DEPLOY"} }},
		"unsorted families": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.FaultFamilies = []string{"SERVICE_ERROR", "DB_LOCK_CONTENTION"}
		}},
		"no healthy": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.EpisodeModes = []factory.EpisodeMode{factory.EpisodeModeControlledFault}
		}},
		"unknown slot policy": {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.ControlledFaultSlotPolicy = "RETRY" }},
		"healthy with receipts": {func(a *Authorization, _ *AuthorizationContext, _ *State) {
			a.EpisodeModes = []factory.EpisodeMode{factory.EpisodeModeHealthy}
		}},
		"wrong first sequence": {func(a *Authorization, _ *AuthorizationContext, _ *State) { a.FirstSequence = 9 }},
		"aborted production": {func(_ *Authorization, _ *AuthorizationContext, st *State) {
			s := NewStop("H12", 1, "x", "y")
			st.Aborted, st.AbortStop = true, &s
		}},
		"terminated production": {func(_ *Authorization, _ *AuthorizationContext, st *State) {
			s := NewStop("S02", 1, "x", "y")
			st.Terminated, st.TerminalStop = true, &s
		}},
	} {
		a := h.auth
		a.GateAReceipts = map[string]string{}
		for k, v := range h.auth.GateAReceipts {
			a.GateAReceipts[k] = v
		}
		cc := ctx
		s2 := &State{Epochs: map[int64]EpochSealedRecord{}, Gens: map[int64]*GenState{}}
		c.mut(&a, &cc, s2)
		if err := a.Validate(cc, s2); !errors.Is(err, ErrAuthorization) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	// A last_generation / block field is not part of the schema at all.
	raw := bytes.Replace(h.raw, []byte(`"first_sequence":1`), []byte(`"first_sequence":1,"last_generation":40`), 1)
	if _, _, err := DecodeAuthorization(raw, hx2(raw)); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("bounded authorization field accepted: %v", err)
	}
	if _, _, err := DecodeAuthorization(h.raw, strings.Repeat("0", 64)); !errors.Is(err, ErrAuthorization) {
		t.Fatal("unpinned authorization accepted")
	}
}

// A HEALTHY-only authorization pauses at (or, by policy, records skipped)
// the first CONTROLLED_FAULT slot: the schedule itself never changes.
func TestHealthyOnlyAuthorizationAndSlotPolicy(t *testing.T) {
	h := newHarness(t, []factory.EpisodeMode{factory.EpisodeModeHealthy}, nil, production.SlotPolicyPause)
	_, err := h.run(0, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "H31" || st.NextSequence() != 3 {
		t.Fatalf("pause policy: %v %+v next=%d", err, lastStop(st), st.NextSequence())
	}
	h2 := newHarness(t, []factory.EpisodeMode{factory.EpisodeModeHealthy}, nil, production.SlotPolicySkipRecorded)
	if _, err := h2.run(24, nil); err != nil {
		t.Fatal(err)
	}
	st = h2.state()
	skipped := 0
	for seq := int64(1); seq <= 24; seq++ {
		g := st.Gen(seq)
		if g.Selected.EpisodeMode == factory.EpisodeModeControlledFault {
			if g.Closing.Outcome != OutcomeSkippedNotAuth || h2.sim.Runs[seq] != 0 {
				t.Fatalf("P%06d %+v", seq, g.Closing)
			}
			skipped++
		}
	}
	if skipped != 10 {
		t.Fatalf("skipped %d", skipped)
	}
}

func TestEvidenceGatesStopFailClosed(t *testing.T) {
	for name, c := range map[string]struct {
		out  SimOutcome
		rule RuleID
	}{
		"no truth":              {SimOutcome{NoTruth: true}, "F02"},
		"truth wrong target":    {SimOutcome{TruthWrongTarget: true}, "F02"},
		"mode evidence missing": {SimOutcome{DropCFRecord: true}, "F05"},
		"truth leak":            {SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonHiddenTruthLeak)}}, "F04"},
		"runner failed":         {SimOutcome{RunnerError: "boom"}, "H27"},
		"archive checksum":      {SimOutcome{Archive: "checksum"}, "H12"},
		"second world":          {SimOutcome{LeakWorld: true}, "H09"},
	} {
		t.Run(name, func(t *testing.T) {
			h := fullHarness(t)
			h.sim.Outcomes[3] = c.out // P000003 is a CONTROLLED_FAULT slot
			_, err := h.run(0, nil)
			st := h.state()
			if !errors.Is(err, ErrStopped) || lastStop(st).Rule != c.rule {
				t.Fatalf("%v / %+v", err, lastStop(st))
			}
			if g := st.Gen(3); g == nil || !g.Closed || g.Closing.Outcome != OutcomeStopped || h.sim.Runs[3] != 1 {
				t.Fatalf("slot not consumed exactly once: %+v", g)
			}
		})
	}
}

func TestOutcomePatternsOnlyStop(t *testing.T) {
	h := fullHarness(t)
	for _, seq := range []int64{1, 2, 4} { // healthy slots 1, 2 then 4 (3 is a fault slot)
		h.sim.Outcomes[seq] = SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonWorkloadNotObserved)}}
	}
	h.sim.Outcomes[3] = h.sim.Outcomes[1]
	_, err := h.run(0, nil)
	st := h.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "H32" {
		t.Fatalf("%v %+v", err, lastStop(st))
	}
	// The slot that tripped the rule is closed ACCEPTED (it ran and was
	// classified); nothing about the schedule changed.
	if g := st.Gen(lastStop(st).Sequence); g == nil || g.Closing.Outcome != OutcomeAccepted {
		t.Fatalf("pattern slot %+v", g)
	}
	// Family effect-not-observed pattern.
	h2 := fullHarness(t)
	enob := SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonEffectNotObserved)}}
	h2.s.Authority.Controller.ReviewThresholds.MaxConsecutiveNotTrainable = 100
	h2.s.Authority.Controller.ReviewThresholds.MaxNotTrainableFraction = 1
	h2.s.Authority.Controller.ReviewThresholds.SameReasonWindowLimit = 100
	var sched production.Schedule
	sched, _, _ = SealEpoch(production.Layout{Root: filepath.Join(t.TempDir(), "x")}, h2.s, testRuntime, h2.params, 1, "", fakeJudge{})
	fam := ""
	var hits []int64
	for _, sl := range sched.Slots {
		if sl.Fault == nil {
			continue
		}
		if fam == "" {
			fam = sl.Fault.Family
		}
		if sl.Fault.Family == fam && len(hits) < 2 {
			hits = append(hits, sl.Sequence)
			h2.sim.Outcomes[sl.Sequence] = enob
		}
	}
	_, err = h2.run(0, nil)
	st = h2.state()
	if !errors.Is(err, ErrStopped) || lastStop(st).Rule != "F03" || lastStop(st).Sequence != hits[1] {
		t.Fatalf("family pattern: %v %+v (hits %v)", err, lastStop(st), hits)
	}
}

func TestLedgerTamperingIsRefused(t *testing.T) {
	h := fullHarness(t)
	if _, err := h.run(26, nil); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.root, "ledger")
	seg1 := filepath.Join(dir, "E0001.jsonl")
	orig, _ := os.ReadFile(seg1)
	for name, mut := range map[string]func(){
		"flipped byte":   func() { b := append([]byte(nil), orig...); b[200] ^= 1; _ = os.WriteFile(seg1, b, 0o600) },
		"truncated line": func() { _ = os.WriteFile(seg1, orig[:len(orig)-5], 0o600) },
		"dropped line": func() {
			lines := bytes.SplitAfter(orig, []byte("\n"))
			_ = os.WriteFile(seg1, bytes.Join(append(lines[:3:3], lines[4:]...), nil), 0o600)
		},
		"missing segment": func() { _ = os.Rename(seg1, seg1+".gone") },
	} {
		mut()
		if _, err := OpenLedger(dir, ModeDryRun); !errors.Is(err, ErrLedger) {
			t.Errorf("%s: %v", name, err)
		}
		_ = os.Remove(seg1)
		_ = os.Rename(seg1+".gone", seg1)
		_ = os.WriteFile(seg1, orig, 0o600)
	}
	if _, err := OpenLedger(dir, ModeLive); !errors.Is(err, ErrLedger) {
		t.Fatal("a dry-run ledger opened in LIVE mode")
	}
	if _, err := OpenLedger(dir, ModeDryRun); err != nil {
		t.Fatalf("restored ledger: %v", err)
	}
}

func TestWatchdogIsObservationalAndDetectsHazards(t *testing.T) {
	h := fullHarness(t)
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	cfg := WatchConfig{Root: h.root, Mode: ModeDryRun, StallAfter: 0}
	cfg.Floors.Warning, cfg.Floors.Pause, cfg.Floors.Hard = 40, 25, 12
	procs := []Proc{{PID: 100, Exe: ControllerBinary, Argv: []string{"arena-factory-production", "run"}, SID: 100, TTY: 0, PPID: 1},
		{PID: 200, Exe: "tail", Argv: []string{"tail", "-F", "arena-gate-run.log"}, SID: 50, TTY: 34816, PPID: 49},
		{PID: 300, Exe: ControllerBinary, Argv: []string{"arena-factory-production", "watch"}, SID: 300, PPID: 1}}
	deps := WatchDeps{Processes: func() ([]Proc, error) { return procs, nil }, Worlds: func(context.Context) ([]string, error) { return nil, nil },
		Disk: func() (float64, error) { return 111, nil }}
	r := Watch(context.Background(), cfg, deps, func(campaignrun.LockInfo) bool { return true })
	if r.ControllerCount != 1 || !r.SessionDetached || r.Verdict != "GREEN" {
		t.Fatalf("green watch %+v", r)
	}
	procs = append(procs, Proc{PID: 101, Exe: ControllerBinary, Argv: []string{"x", "run"}, SID: 7, TTY: 34817, PPID: 6})
	deps.Worlds = func(context.Context) ([]string, error) { return []string{"arena-ep-a", "arena-ep-b"}, nil }
	deps.Disk = func() (float64, error) { return 11, nil }
	r = Watch(context.Background(), cfg, deps, func(campaignrun.LockInfo) bool { return true })
	joined := strings.Join(r.Alerts, "\n")
	for _, want := range []string{"CONTROLLER_COUNT=2", "CONCURRENT_WORLDS=2", "DISK_BELOW_HARD_STOP"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing alert %s in %v", want, r.Alerts)
		}
	}
	// One controller still attached to a terminal session.
	attached := []Proc{{PID: 101, Exe: ControllerBinary, Argv: []string{"x", "run"}, SID: 7, TTY: 34817, PPID: 6}}
	deps.Processes = func() ([]Proc, error) { return attached, nil }
	r2 := Watch(context.Background(), cfg, deps, func(campaignrun.LockInfo) bool { return true })
	if !strings.Contains(strings.Join(r2.Alerts, "\n"), "CONTROLLER_NOT_DETACHED") || r2.SessionDetached {
		t.Fatalf("attached controller not flagged: %v", r2.Alerts)
	}
	before := treeDigestForTest(t, h.root)
	if _, err := AppendWatchReport(h.root, r); err != nil {
		t.Fatal(err)
	}
	if after := treeDigestForTest(t, h.root); after != before {
		t.Fatal("the watchdog wrote outside watchdog/")
	}
}

func treeDigestForTest(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.Contains(p, string(filepath.Separator)+"watchdog"+string(filepath.Separator)) {
			return nil
		}
		raw, _ := os.ReadFile(p)
		b.WriteString(p + hx2(raw) + "\n")

		return nil
	})

	return b.String()
}

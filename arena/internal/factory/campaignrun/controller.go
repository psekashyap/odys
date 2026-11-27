package campaignrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

// Day7BRoot is never read, listed, stat'ed or written by any campaign
// tool; paths are compared as strings only (H35).
const Day7BRoot = "/home/odys/arena-day7-state/day7b"

// ErrStopped reports that the controller stopped or refused to act.
var ErrStopped = errors.New("campaignrun: stopped")

// Selector is the sealed selector as the controller uses it.
type Selector interface {
	// Select derives generation g's freeze (canonical bytes and SHA-256).
	Select(g int64) (campaign.FreezeV2, []byte, string, error)
	// Verify re-derives a freeze from the sealed inputs.
	Verify(raw []byte, sha string) (campaign.FreezeV2, error)
	// VerifyEpisode is arena-gate's campaign-sample admission.
	VerifyEpisode(claim campaign.EpisodeClaim) error
}

// Observer makes read-only observations. It never mutates anything.
type Observer interface {
	Observe(ctx context.Context, phase, floors string, cand *canary.Candidate, withRoots bool) Observation
}

// Evidence reads a finished episode's evidence read-only.
type Evidence interface {
	Archive(runDir, episodeID string, m *dataset.Manifest) ArchiveEvidence
	Manifest(runDir, episodeID string) (dataset.Manifest, string, error)
	Sidecar(sidecarRoot, episodeID string) (factory.DQSidecar, string, error)
}

// Config is the controller's sealed configuration.
type Config struct {
	Root           string
	Mode           string
	Sealed         campaign.SealedConfigV2
	PreviewSHA256  string
	Canary         canary.Authority
	ProtectedRoots []string
	Reference      *ReferenceSelection
	Now            func() time.Time
	// After is the poll clock (time.After by default; tests return an
	// already-fired channel so no test waits the sealed 15 s interval).
	After func(time.Duration) <-chan time.Time
	Alive Liveness
	PID   int
	Host  string
}

// Controller drives a bounded campaign one generation at a time.
type Controller struct {
	Cfg      Config
	Selector Selector
	Observer Observer
	Runner   canary.Runner
	Evidence Evidence

	ledger *Ledger
	st     *State

	// crashAfter/crashGen simulate a process death right after the named
	// ledger record (offline restart tests only): no STOP, no latch, and
	// the run lock is left behind exactly as a killed process leaves it.
	crashAfter string
	crashGen   int64
}

var errCrash = errors.New("campaignrun: simulated process death")

// Paths of the campaign root.
func (c *Controller) latchPath() string { return filepath.Join(c.Cfg.Root, "control", "STOP") }
func (c *Controller) lockPath() string  { return filepath.Join(c.Cfg.Root, "control", "RUN.lock") }
func (c *Controller) ledgerPath() string {
	return filepath.Join(c.Cfg.Root, "ledger", "campaign-ledger.jsonl")
}
func (c *Controller) genDir(g int64) string {
	return filepath.Join(c.Cfg.Root, "generations", fmt.Sprintf("G%06d", g))
}

// LatchPath is the campaign STOP latch.
func (c *Controller) LatchPath() string { return c.latchPath() }

func (c *Controller) now() time.Time {
	if c.Cfg.Now != nil {
		return c.Cfg.Now().UTC()
	}

	return time.Now().UTC()
}

func (c *Controller) after(d time.Duration) <-chan time.Time {
	if c.Cfg.After != nil {
		return c.Cfg.After(d)
	}

	return time.After(d)
}

func (c *Controller) limits() canary.Limits {
	p := c.Cfg.Sealed.Config.Controller

	return canary.Limits{MaxConcurrentWorlds: c.Cfg.Sealed.Config.Bounds.MaxConcurrentWorlds,
		MaxEpisodeDuration: time.Duration(p.MaxEpisodeDurationSeconds) * time.Second,
		CleanupGrace:       time.Duration(p.CleanupGraceSeconds) * time.Second,
		PollInterval:       time.Duration(p.PollIntervalSeconds) * time.Second}
}

// underDay7B reports whether path is Day7B, by string comparison only.
func underDay7B(path string) bool {
	clean := filepath.Clean(path)

	return clean == Day7BRoot || strings.HasPrefix(clean, Day7BRoot+string(filepath.Separator))
}

func within(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// checkPaths enforces H35 (Day7B) and the shape of the campaign root.
func (c *Controller) checkPaths() error {
	paths := append([]string{c.Cfg.Root}, c.Cfg.ProtectedRoots...)
	if c.Cfg.Reference != nil {
		paths = append(paths, c.Cfg.Reference.Path)
	}
	for _, p := range paths {
		if underDay7B(p) {
			return NewStop(H35, 0, "CONFIG", "path %s is under Day7B", p)
		}
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("%w: path %q must be absolute and clean", ErrStopped, p)
		}
	}
	for _, p := range c.Cfg.ProtectedRoots {
		if within(c.Cfg.Root, p) || within(p, c.Cfg.Root) {
			return NewStop(H26, 0, "CONFIG", "campaign root %s overlaps protected root %s", c.Cfg.Root, p)
		}
	}
	if c.Cfg.Mode != ModeLive && c.Cfg.Mode != ModeDryRun {
		return fmt.Errorf("%w: mode %q", ErrStopped, c.Cfg.Mode)
	}

	return nil
}

// write publishes one evidence file exactly once inside the campaign root
// (H26 outside it, H35 under Day7B). Re-publishing identical bytes after a
// restart is idempotent; different bytes are H02.
func (c *Controller) write(g int64, path string, raw []byte) error {
	if underDay7B(path) {
		return NewStop(H35, g, "WRITE", "refused write under Day7B: %s", path)
	}
	if !within(path, c.Cfg.Root) {
		return NewStop(H26, g, "WRITE", "refused write outside the campaign root: %s", path)
	}
	if old, err := os.ReadFile(path); err == nil {
		if bytes.Equal(old, raw) {
			return nil
		}

		return NewStop(H02, g, "WRITE", "write-once file %s already holds different bytes", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	return campaign.WriteOnce(path, raw, c.Cfg.ProtectedRoots...)
}

func (c *Controller) record(kind string, g int64, v any) error {
	if _, err := c.ledger.Append(kind, g, v, c.now()); err != nil {
		return NewStop(H24, g, kind, "ledger not writable: %v", err)
	}
	st, err := DeriveState(c.Cfg.Sealed.Config, c.ledger.Entries())
	if err != nil {
		return err
	}
	c.st = st
	if c.crashAfter == kind && c.crashGen == g {
		return errCrash
	}

	return nil
}

// latch writes the STOP latch exclusively; an existing latch is kept.
func (c *Controller) latch(s Stop) {
	raw, _ := json.MarshalIndent(map[string]any{"schema": LedgerSchema, "at": c.now(), "mode": c.Cfg.Mode, "stop": s}, "", "  ")
	_ = os.MkdirAll(filepath.Dir(c.latchPath()), 0o700)
	if f, err := os.OpenFile(c.latchPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444); err == nil {
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Close()
	}
}

// stop records the worst of stops in the ledger (when usable), latches it
// and returns it as the error.
func (c *Controller) stop(stops ...Stop) error {
	s := Worst(stops)
	if c.ledger != nil {
		_ = c.recordStop(s, stops)
	}
	c.latch(s)

	return fmt.Errorf("%w: %v", ErrStopped, s)
}

func (c *Controller) recordStop(primary Stop, all []Stop) error {
	_, err := c.ledger.Append(KindStop, primary.Generation, struct {
		Stop
		All []Stop `json:"all"`
	}{primary, all}, c.now())
	if err == nil {
		c.st, _ = DeriveState(c.Cfg.Sealed.Config, c.ledger.Entries())
	}

	return err
}

func asStops(err error) ([]Stop, bool) {
	var s Stop
	if errors.As(err, &s) {
		return []Stop{s}, true
	}

	return nil, false
}

// Result summarizes a run.
type Result struct {
	Closed []int64 `json:"closed"`
	Stop   *Stop   `json:"stop,omitempty"`
}

// Run drives the authorized block until it completes or a rule stops it.
func (c *Controller) Run(ctx context.Context, auth Authorization, authSHA256 string) (Result, error) {
	res := Result{Closed: []int64{}}
	if err := c.checkPaths(); err != nil {
		return res, err
	}
	if _, err := os.Stat(c.latchPath()); err == nil {
		return res, fmt.Errorf("%w: STOP latch %s exists; a human must review and rename it", ErrStopped, c.latchPath())
	}
	if err := os.MkdirAll(filepath.Join(c.Cfg.Root, "control"), 0o700); err != nil {
		return res, err
	}
	if err := os.MkdirAll(filepath.Join(c.Cfg.Root, "ledger"), 0o700); err != nil {
		return res, err
	}
	alive := c.Cfg.Alive
	if alive == nil {
		alive = ProcessAlive
	}
	lock, err := AcquireLock(c.lockPath(), LockInfo{PID: c.Cfg.PID, BootID: BootID(), Host: c.Cfg.Host, Acquired: c.now(), Mode: c.Cfg.Mode}, alive)
	switch {
	case errors.Is(err, ErrLockHeld):
		s := NewStop(H07, 0, "LOCK", "%v", err)
		c.latch(s) // the running controller sees the latch before its next transition

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	case err != nil:
		return res, fmt.Errorf("%w: %v", ErrStopped, err)
	}
	crashed := false
	defer func() {
		if !crashed {
			lock.Release()
		}
	}()

	c.ledger, err = OpenLedger(c.ledgerPath(), c.Cfg.Mode)
	if err != nil {
		s := NewStop(H29, 0, "LEDGER", "%v", err)
		c.latch(s)
		c.ledger = nil

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	}
	if c.st, err = DeriveState(c.Cfg.Sealed.Config, c.ledger.Entries()); err != nil {
		stops, _ := asStops(err)
		c.latch(stops[0])
		c.ledger = nil

		return res, fmt.Errorf("%w: %v", ErrStopped, err)
	}
	if c.st.Aborted {
		return res, fmt.Errorf("%w: the campaign is ABORTED (%s)", ErrStopped, c.st.AbortStop.Rule)
	}
	if c.st.Init == nil {
		roots := c.Observer.Observe(ctx, PhaseNameInit, "", nil, true).ProtectedRoots
		if err := c.record(KindCampaignInit, 0, InitRecord{CampaignID: c.Cfg.Sealed.Config.CampaignID, AuthoritySHA256: c.Cfg.Sealed.SHA256,
			PreviewSHA256: c.Cfg.PreviewSHA256, SelectorVersion: campaign.SelectorVersionV2, ProtectedRoots: roots}); err != nil {
			return res, c.fail(err)
		}
	}
	if c.st.Init.AuthoritySHA256 != c.Cfg.Sealed.SHA256 || c.st.Init.PreviewSHA256 != c.Cfg.PreviewSHA256 {
		return res, c.fail(NewStop(H02, 0, "INIT", "ledger authority %s / preview %s, controller %s / %s",
			c.st.Init.AuthoritySHA256, c.st.Init.PreviewSHA256, c.Cfg.Sealed.SHA256, c.Cfg.PreviewSHA256))
	}
	if gs := c.st.InFlight(); gs != nil {
		obs := c.Observer.Observe(ctx, canary.PhasePostflight, "", nil, false)

		return res, c.fail(NewStop(H30, gs.Generation, gs.Phase, "G%d started and never closed (worlds now %v); observed only, never re-run", gs.Generation, obs.Canary.Worlds))
	}
	if c.st.Unresolved != nil {
		return res, fmt.Errorf("%w: unresolved stop %s %s: record a human resolution with resume first", ErrStopped, c.st.Unresolved.Rule, c.st.Unresolved.Name)
	}
	if err := auth.Validate(c.Cfg.Sealed, c.Cfg.PreviewSHA256, c.Cfg.Mode, c.st); err != nil {
		return res, err
	}
	rec, recorded := c.st.Authorized[auth.Block]
	if recorded && rec.AuthorizationSHA256 != authSHA256 {
		return res, c.fail(NewStop(H31, 0, "AUTHORIZE", "block %s already authorized by %s, not %s", auth.Block, rec.AuthorizationSHA256, authSHA256))
	}
	if !recorded {
		if err := c.record(KindAuthorized, 0, AuthorizedRecord{Block: auth.Block, FirstGeneration: auth.FirstGeneration, LastGeneration: auth.LastGeneration,
			AuthorizationSHA256: authSHA256, AuthorizedBy: auth.AuthorizedBy, HighProfileDecision: auth.HighProfileDecision,
			PilotReviewRef: auth.PilotReviewRef, ExtensionJustification: auth.ExtensionJustification}); err != nil {
			return res, c.fail(err)
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return res, c.fail(NewStop(H24, c.st.NextGeneration(), "GATE", "controller cancelled: %v", err))
		}
		if _, err := os.Stat(c.latchPath()); err == nil {
			s := NewStop(H07, c.st.NextGeneration(), "GATE", "STOP latch appeared while running (another actor or controller)")

			return res, c.fail(s)
		}
		g := c.st.NextGeneration()
		if g > auth.LastGeneration || g > int64(c.Cfg.Sealed.Config.Bounds.MaxEpisodes) {
			return res, c.finishBlock(auth)
		}
		a, ok := c.st.AuthorizedFor(g)
		if !ok || a.Block != auth.Block {
			return res, c.fail(NewStop(H31, g, "GATE", "G%d is outside the authorized block %s", g, auth.Block))
		}
		if err := c.runGeneration(ctx, g, a); err != nil {
			if errors.Is(err, errCrash) {
				crashed = true

				return res, err
			}

			return res, c.fail(err)
		}
		res.Closed = append(res.Closed, g)
	}
}

// PhaseNameInit is the observation phase used to snapshot protected roots.
const PhaseNameInit = "INIT"

func (c *Controller) fail(err error) error {
	if errors.Is(err, errCrash) {
		return err
	}
	if stops, ok := asStops(err); ok {
		return c.stop(stops...)
	}
	var multi stopSet
	if errors.As(err, &multi) {
		return c.stop(multi...)
	}

	return c.stop(NewStop(H24, c.st.NextGeneration(), "CONTROLLER", "%v", err))
}

type stopSet []Stop

func (s stopSet) Error() string { return Worst(s).Error() }

func fired(stops []Stop) error {
	if len(stops) == 0 {
		return nil
	}

	return stopSet(stops)
}

func (c *Controller) finishBlock(auth Authorization) error {
	if !c.st.BlocksComplete[auth.Block] {
		_ = c.record(KindBlockComplete, 0, AuthorizedRecord{Block: auth.Block, FirstGeneration: auth.FirstGeneration, LastGeneration: auth.LastGeneration})
	}
	rule := T1
	if auth.LastGeneration >= int64(c.Cfg.Sealed.Config.Bounds.MaxEpisodes) {
		rule = T2
		if !c.st.CampaignComplete {
			_ = c.record(KindCampaignComplete, 0, AuthorizedRecord{Block: auth.Block})
		}
	}
	s := NewStop(rule, auth.LastGeneration, "BLOCK_END", "block %s (G%d-G%d) complete; the next block needs its own human authorization", auth.Block, auth.FirstGeneration, auth.LastGeneration)
	c.latch(s)

	return fmt.Errorf("%w: %v", ErrStopped, s)
}

func rejectedReasons(f campaign.FreezeV2) map[string]int {
	out := map[string]int{}
	for _, cand := range f.Candidates {
		switch {
		case cand.Verdict != campaign.VerdictEligible:
			out[cand.Verdict]++
		case cand.Novelty != nil && cand.Novelty.Verdict != campaign.NoveltyNovel:
			out[cand.Novelty.Verdict]++
		}
	}

	return out
}

func (c *Controller) runGeneration(ctx context.Context, g int64, a AuthorizedRecord) error {
	sc := c.Cfg.Sealed.Config
	cell, err := sc.CellFor(g)
	if err != nil {
		return NewStop(H31, g, "GATE", "%v", err)
	}
	dir := c.genDir(g)
	freezePath := filepath.Join(dir, "selection", "FREEZE.json")

	// SELECT (or re-verify the existing write-once freeze after a restart).
	var f campaign.FreezeV2
	if gs := c.st.Gen(g); gs == nil || gs.Selected == nil {
		ff, raw, sha, err := c.Selector.Select(g)
		switch {
		case errors.Is(err, campaign.ErrSelectionEmpty):
			return NewStop(H05, g, "SELECT", "%v", err)
		case errors.Is(err, ErrPreviewMismatch):
			return NewStop(H02, g, "SELECT", "%v", err)
		case err != nil:
			return NewStop(H01, g, "SELECT", "%v", err)
		}
		if err := c.write(g, freezePath, raw); err != nil {
			return err
		}
		if f, err = c.Selector.Verify(raw, sha); err != nil {
			return NewStop(H01, g, "SELECT", "%v", err)
		}
		if ff.Selected.CandidateID != f.Selected.CandidateID {
			return NewStop(H04, g, "SELECT", "verified freeze selects %s, selection said %s", f.Selected.CandidateID, ff.Selected.CandidateID)
		}
		if err := c.record(KindSelected, g, SelectedRecord{FreezePath: freezePath, FreezeSHA256: sha, CandidateID: f.Selected.CandidateID,
			EpisodeID: f.Selected.EpisodeID, Seed: f.Selected.Seed, Regime: f.Selected.Regime, LoadProfile: f.Selected.LoadProfile,
			CandidateCount: f.CandidateCount, EligibleCount: f.EligibleCount, NovelEligibleCount: f.NovelEligibleCount, DrawRank: f.Selected.DrawRank,
			NoveltyScore: f.Selected.NoveltyScore, NearestDuplicateScore: f.Selected.NearestDuplicateScore, NearestWorld: f.Selected.NearestWorld,
			NearestWorldSource: f.Selected.NearestWorldSource, NormalizedFingerprint: f.Selected.Fingerprint.NormalizedTopologyFingerprint,
			RejectedReasons: rejectedReasons(f)}); err != nil {
			return err
		}
	} else {
		raw, err := os.ReadFile(gs.Selected.FreezePath)
		if err != nil {
			return NewStop(H02, g, "SELECT", "recorded freeze unreadable: %v", err)
		}
		if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != gs.Selected.FreezeSHA256 {
			return NewStop(H02, g, "SELECT", "freeze %s no longer has its recorded sha256", gs.Selected.FreezePath)
		}
		if f, err = c.Selector.Verify(raw, gs.Selected.FreezeSHA256); err != nil {
			return NewStop(H01, g, "SELECT", "%v", err)
		}
	}
	freezeSHA := c.st.Gen(g).Selected.FreezeSHA256
	if f.CampaignID != sc.CampaignID || f.CampaignGeneration != g || f.Cell != cell || f.SelectorConfigSHA256 != c.Cfg.Sealed.SHA256 {
		return NewStop(H04, g, "SELECT", "freeze %s G%d cell %+v is not G%d's sealed cell %+v", f.CampaignID, f.CampaignGeneration, f.Cell, g, cell)
	}
	if f.RuntimeCohortID != sc.Cohort.ID {
		return NewStop(H21, g, "SELECT", "freeze cohort %s, sealed %s", f.RuntimeCohortID, sc.Cohort.ID)
	}

	// The only permitted deviation: a human class-level HIGH skip. The
	// generation was still selected (its freeze is in the history).
	if a.HighProfileDecision == HighSkipAllRemaining && !sc.IsRequiredProfile(cell.LoadProfile) {
		return c.record(KindSkipped, g, ClosedRecord{Outcome: OutcomeSkipped, OutcomeClass: ClassSkipped})
	}

	// PLAN.
	p, err := BuildPlan(c.Cfg.Sealed, f, freezePath, freezeSHA, dir, c.Cfg.Reference)
	if err != nil {
		return NewStop(H04, g, "PLAN", "%v", err)
	}
	if p.Candidate.Scenario != "E1" {
		return NewStop(H36, g, "PLAN", "scenario %q", p.Candidate.Scenario)
	}
	if c.st.Gen(g).Phase == PhaseSelected {
		sums := map[string]string{}
		for _, file := range p.Files {
			if err := c.write(g, file.Path, file.Raw); err != nil {
				return err
			}
			sum := sha256.Sum256(file.Raw)
			sums[filepath.Base(file.Path)] = hex.EncodeToString(sum[:])
		}
		if err := os.MkdirAll(p.DQSidecarRoot, 0o700); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(p.Candidate.RunDir), 0o700); err != nil {
			return err
		}
		if _, err := os.Stat(p.Candidate.RunDir); err == nil {
			return NewStop(H28, g, "PLAN", "run dir %s already exists", p.Candidate.RunDir)
		}
		if err := c.record(KindPlanned, g, PlannedRecord{RunDir: p.Candidate.RunDir, DQSidecarRoot: p.DQSidecarRoot,
			PlanSHA256: sums["RUN-PLAN.json"], TargetsSHA256: sums["targets.json"], ContextSHA256: sums["context.json"]}); err != nil {
			return err
		}
	} else {
		for _, file := range p.Files {
			if err := c.write(g, file.Path, file.Raw); err != nil { // identical bytes: idempotent; otherwise H02
				return err
			}
		}
	}

	// PREFLIGHT.
	obs := c.Observer.Observe(ctx, canary.PhasePreflight, FloorsPreflight, &p.Candidate, true)
	if stops := EvaluateObservation(sc, c.Cfg.Canary, c.limits(), obs, c.st.Init.ProtectedRoots, g, FloorsPreflight); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindPreflightOK, g, obs); err != nil {
		return err
	}

	// AUTHORITY_VERIFY and START.
	if err := c.Selector.VerifyEpisode(p.Claim); err != nil {
		id := H01
		var r *campaign.Refusal
		if errors.As(err, &r) {
			switch r.Reason {
			case campaign.RefuseEpisodeMismatch, campaign.RefuseSeedMismatch, campaign.RefuseRegimeMismatch,
				campaign.RefuseProfileMismatch, campaign.RefuseRuntimeMismatch, campaign.RefuseCellMismatch:
				id = H04
			case campaign.RefuseCohortMismatch:
				id = H21
			case campaign.RefuseFreezeTampered, campaign.RefuseSelectorStale, campaign.RefuseAuthorityMismatch:
				id = H02
			case campaign.RefuseCampaignMismatch, campaign.RefuseGenerationMismatch:
				id = H03
			}
		}

		return NewStop(id, g, "AUTHORITY_VERIFY", "%v", err)
	}
	if _, err := os.Stat(p.Candidate.RunDir); err == nil {
		return NewStop(H28, g, "AUTHORITY_VERIFY", "run dir %s exists before START", p.Candidate.RunDir)
	}
	if err := c.record(KindStart, g, StartRecord{EpisodeID: f.Selected.EpisodeID}); err != nil {
		return err
	}

	// EXECUTE under continuous observation.
	lim := c.limits()
	started := c.now()
	epCtx, cancel := context.WithTimeout(ctx, lim.MaxEpisodeDuration)
	done := make(chan error, 1)
	go func() { done <- c.Runner.Run(epCtx, p.Candidate) }()
	var runErr error
	var watch []Stop
loop:
	for {
		o := c.Observer.Observe(ctx, canary.PhaseEpisode, FloorsExecute, &p.Candidate, false)
		s := started
		o.Canary.EpisodeStarted = &s
		if stops := EvaluateObservation(sc, c.Cfg.Canary, lim, o, nil, g, FloorsExecute); len(stops) > 0 {
			watch = stops
			cancel()
			runErr = <-done

			break
		}
		_ = c.record(KindObservation, g, o)
		// A returned episode wins over the next poll tick, so the number
		// of observations does not depend on select's random choice.
		select {
		case runErr = <-done:
			break loop
		default:
		}
		select {
		case runErr = <-done:
			break loop
		case <-epCtx.Done():
			runErr = <-done
			watch = []Stop{NewStop(H24, g, "EXECUTE", "episode exceeded %s or the controller was cancelled; the episode was cancelled", lim.MaxEpisodeDuration)}

			break loop
		case <-c.after(lim.PollInterval):
		}
	}
	cancel()
	returned := c.now()
	retRec := ReturnedRecord{DurationSeconds: returned.Sub(started).Seconds()}
	if runErr != nil {
		retRec.RunnerError = runErr.Error()
	}
	if len(watch) > 0 {
		return fired(watch)
	}
	if err := c.record(KindEpisodeReturned, g, retRec); err != nil {
		return err
	}

	// CLEANUP wait (worlds gone within grace) happens before any verdict.
	for {
		o := c.Observer.Observe(ctx, canary.PhasePostflight, "", &p.Candidate, false)
		r := returned
		o.Canary.EpisodeReturned = &r
		if stops := EvaluateObservation(sc, c.Cfg.Canary, lim, o, nil, g, ""); len(stops) > 0 {
			return fired(stops)
		}
		if len(o.Canary.Worlds) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return NewStop(H24, g, "CLEANUP", "controller cancelled during cleanup: %v", ctx.Err())
		case <-c.after(lim.PollInterval):
		}
	}
	if runErr != nil {
		return NewStop(H27, g, "EXECUTE", "arena-gate failed: %v (no retry; slot consumed)", runErr)
	}

	// ARCHIVE.
	m, manifestSHA, merr := c.Evidence.Manifest(p.Candidate.RunDir, f.Selected.EpisodeID)
	var mp *dataset.Manifest
	if merr == nil {
		mp = &m
	}
	ev := c.Evidence.Archive(p.Candidate.RunDir, f.Selected.EpisodeID, mp)
	if merr != nil {
		return NewStop(H10, g, "ARCHIVE", "dataset manifest unreadable: %v", merr)
	}
	if stops := EvaluateArchive(g, ev); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindArchiveVerified, g, ArchiveRecord{ArchiveSHA256: ev.SHA256, Size: ev.Size, Members: ev.Members}); err != nil {
		return err
	}

	// CLEANUP records.
	if stops := EvaluateCleanup(g, ev, m.CleanupState); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindCleanupVerified, g, CleanupRecord{NamespaceGoneSeconds: c.now().Sub(returned).Seconds()}); err != nil {
		return err
	}

	// SCIENTIFIC_ADMISSION: the manifest is the verdict's only authority.
	if m.EpisodeID != f.Selected.EpisodeID || m.EpisodeSeed != f.Selected.Seed {
		return NewStop(H04, g, "ADMISSION", "manifest episode %s seed %d, selection %s seed %d", m.EpisodeID, m.EpisodeSeed, f.Selected.EpisodeID, f.Selected.Seed)
	}
	if m.EpisodeState != "ARCHIVED" || (m.Decision.Disposition != dataset.Trainable && m.Decision.Disposition != dataset.NotTrainable) {
		return NewStop(H10, g, "ADMISSION", "manifest state %s disposition %s", m.EpisodeState, m.Decision.Disposition)
	}
	reasons := make([]string, 0, len(m.Decision.Reasons))
	for _, r := range m.Decision.Reasons {
		reasons = append(reasons, string(r))
	}
	if err := c.record(KindAdmission, g, AdmissionRecord{ManifestSHA256: manifestSHA, Disposition: string(m.Decision.Disposition), Reasons: reasons}); err != nil {
		return err
	}

	// DQ.
	side, sideSHA, err := c.Evidence.Sidecar(p.DQSidecarRoot, f.Selected.EpisodeID)
	if err != nil {
		return NewStop(H13, g, "DQ", "DQ sidecar missing or invalid: %v", err)
	}
	metrics, stops := EvaluateDQ(sc, DQInput{Generation: g, Sidecar: side, ManifestSHA256: manifestSHA, Disposition: string(m.Decision.Disposition), Freeze: f})
	if len(stops) > 0 {
		return fired(stops)
	}
	fitReasons := make([]string, 0, len(side.FitnessReasons))
	for _, r := range side.FitnessReasons {
		fitReasons = append(fitReasons, string(r))
	}
	if err := c.record(KindDQVerified, g, DQRecord{SidecarSHA256: sideSHA, Fitness: string(side.DatasetFitness), Reasons: fitReasons, Telemetry: metrics}); err != nil {
		return err
	}

	// POSTFLIGHT.
	post := c.Observer.Observe(ctx, canary.PhasePostflight, FloorsPreflight, &p.Candidate, true)
	if stops := EvaluateObservation(sc, c.Cfg.Canary, lim, post, c.st.Init.ProtectedRoots, g, FloorsPreflight); len(stops) > 0 || len(post.Canary.Worlds) > 0 {
		if len(stops) == 0 {
			stops = []Stop{NewStop(H09, g, "POSTFLIGHT", "worlds %v present at postflight", post.Canary.Worlds)}
		}

		return fired(stops)
	}
	if err := c.record(KindPostflightOK, g, post); err != nil {
		return err
	}

	return c.accept(g, cell, string(m.Decision.Disposition), string(side.DatasetFitness), fitReasons, reasons)
}

// accept classifies the outcome, runs the cumulative checks, seals the
// generation's evidence and closes it.
func (c *Controller) accept(g int64, cell campaign.CellV2, disposition, fitness string, fitReasons, sciReasons []string) error {
	sc := c.Cfg.Sealed.Config
	class, stops := ClassifyOutcome(sc, g, cell.LoadProfile, disposition, fitness, fitReasons, sciReasons)

	// Cumulative verdict-rewrite review over every campaign sidecar.
	var sidecars []factory.DQSidecar
	authoritative := map[string]dataset.Disposition{}
	for h := int64(1); h <= g; h++ {
		gs := c.st.Gen(h)
		if gs == nil || gs.DQ == nil || gs.Admission == nil || gs.Selected == nil || gs.Planned == nil {
			continue
		}
		s, _, err := c.Evidence.Sidecar(gs.Planned.DQSidecarRoot, gs.Selected.EpisodeID)
		if err != nil {
			stops = append(stops, NewStop(H13, g, "GENERATION_ACCEPT", "G%d sidecar no longer readable: %v", h, err))

			continue
		}
		sidecars = append(sidecars, s)
		authoritative[gs.Selected.EpisodeID] = dataset.Disposition(gs.Admission.Disposition)
	}
	review, err := factory.ReviewCorpus(sidecars, authoritative)
	switch {
	case errors.Is(err, factory.ErrScientificVerdictRewrite):
		stops = append(stops, NewStop(H16, g, "GENERATION_ACCEPT", "%v", err))
	case err != nil:
		stops = append(stops, NewStop(H13, g, "GENERATION_ACCEPT", "cumulative DQ review: %v", err))
	case review.DuplicateNormalizedTopologies > 0:
		stops = append(stops, NewStop(H34, g, "GENERATION_ACCEPT", "%d duplicate normalized topologies across the campaign", review.DuplicateNormalizedTopologies))
	}

	// Outcome patterns over the executed history including this one.
	if class != ClassStopped {
		var rows []PatternRow
		for h := int64(1); h < g; h++ {
			gs := c.st.Gen(h)
			if gs == nil || gs.ClosedRec == nil || gs.DQ == nil {
				continue
			}
			hc, _ := sc.CellFor(h)
			rows = append(rows, PatternRow{Generation: h, Cell: hc.Regime + "/" + hc.LoadProfile, Class: gs.ClosedRec.OutcomeClass,
				Fitness: gs.DQ.Fitness, Reasons: append(append([]string{}, gs.DQ.Reasons...), gs.Admission.Reasons...)})
		}
		rows = append(rows, PatternRow{Generation: g, Cell: cell.Regime + "/" + cell.LoadProfile, Class: class, Fitness: fitness,
			Reasons: append(append([]string{}, fitReasons...), sciReasons...)})
		stops = append(stops, EvaluatePatterns(sc, rows)...)
	}

	sumsSHA, err := c.sealGeneration(g)
	if err != nil {
		return err
	}
	outcome := OutcomeAccepted
	closed := ClosedRecord{OutcomeClass: class, GenerationSumsSHA256: sumsSHA}
	if len(stops) > 0 {
		outcome, closed.OutcomeClass, closed.StopRule = OutcomeStopped, ClassStopped, Worst(stops).Rule
	}
	closed.Outcome = outcome
	if err := c.record(KindClosed, g, closed); err != nil {
		return err
	}
	if err := c.writeScorecard(g); err != nil {
		return err
	}

	return fired(stops)
}

// sealGeneration writes the generation's write-once SHA256SUMS.
func (c *Controller) sealGeneration(g int64) (string, error) {
	dir := c.genDir(g)
	var lines []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) == "SHA256SUMS" {
			return err
		}
		sum, _, err := sha256File(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		lines = append(lines, sum+"  "+rel)

		return nil
	})
	if err != nil {
		return "", NewStop(H24, g, "GENERATION_ACCEPT", "cannot seal generation evidence: %v", err)
	}
	sort.Strings(lines)
	raw := []byte(strings.Join(lines, "\n") + "\n")
	if err := c.write(g, filepath.Join(dir, "SHA256SUMS"), raw); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

func (c *Controller) writeScorecard(g int64) error {
	sc, err := BuildScorecard(c.Cfg.Sealed, c.ledger.Entries(), c.ledger.HeadSHA256(), false)
	if err != nil {
		return err
	}
	for _, row := range sc.Generations {
		if row.CampaignGeneration == g {
			raw, err := encodeJSON(row)
			if err != nil {
				return err
			}
			if err := c.write(g, filepath.Join(c.Cfg.Root, "scorecard", "rows", fmt.Sprintf("G%06d.json", g)), raw); err != nil {
				return err
			}
		}
	}
	raw, err := encodeJSON(sc)
	if err != nil {
		return err
	}

	return c.write(g, filepath.Join(c.Cfg.Root, "scorecard", fmt.Sprintf("SCORECARD-after-G%06d.json", g)), raw)
}

// Status derives the campaign state read-only (no lock, no write).
func Status(s campaign.SealedConfigV2, root, mode string) (*State, *Ledger, error) {
	l, err := OpenLedger(filepath.Join(root, "ledger", "campaign-ledger.jsonl"), mode)
	if err != nil {
		return nil, nil, err
	}
	st, err := DeriveState(s.Config, l.Entries())

	return st, l, err
}

// ResolutionSchema names a human stop-resolution record.
const ResolutionSchema = "arena.factory.campaign-stop-resolution.v1"

// Resume records a human resolution of the open non-ABORT stop. The latch
// must already have been renamed by the human; nothing else changes.
func (c *Controller) Resume(resolutionPath, resolutionSHA256, resolvedBy string) error {
	if err := c.checkPaths(); err != nil {
		return err
	}
	if _, err := os.Stat(c.latchPath()); err == nil {
		return fmt.Errorf("%w: rename the STOP latch (human review) before recording the resolution", ErrStopped)
	}
	alive := c.Cfg.Alive
	if alive == nil {
		alive = ProcessAlive
	}
	lock, err := AcquireLock(c.lockPath(), LockInfo{PID: c.Cfg.PID, BootID: BootID(), Host: c.Cfg.Host, Acquired: c.now(), Mode: c.Cfg.Mode}, alive)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStopped, err)
	}
	defer lock.Release()
	if c.ledger, err = OpenLedger(c.ledgerPath(), c.Cfg.Mode); err != nil {
		return err
	}
	if c.st, err = DeriveState(c.Cfg.Sealed.Config, c.ledger.Entries()); err != nil {
		return err
	}
	if c.st.Aborted {
		return fmt.Errorf("%w: a CAMPAIGN_ABORT (%s) is never resumed", ErrStopped, c.st.AbortStop.Rule)
	}
	if c.st.Unresolved == nil {
		return fmt.Errorf("%w: no open stop to resolve", ErrStopped)
	}
	raw, err := os.ReadFile(resolutionPath)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != resolutionSHA256 || strings.TrimSpace(resolvedBy) == "" {
		return fmt.Errorf("%w: resolution %s is not pinned by %s or names no human", ErrStopped, resolutionPath, resolutionSHA256)
	}
	var r struct {
		Schema       string `json:"schema"`
		ResolvedRule RuleID `json:"resolved_rule"`
		Generation   int64  `json:"generation"`
		Decision     string `json:"decision"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.Schema != ResolutionSchema || r.ResolvedRule != c.st.Unresolved.Rule || r.Decision != "CONTINUE" {
		return fmt.Errorf("%w: resolution must be %s for %s with decision CONTINUE", ErrStopped, ResolutionSchema, c.st.Unresolved.Rule)
	}

	return c.record(KindResume, r.Generation, ResumeRecord{ResolvedRule: r.ResolvedRule, ResolutionPath: resolutionPath, ResolutionSHA256: resolutionSHA256, ResolvedBy: resolvedBy})
}

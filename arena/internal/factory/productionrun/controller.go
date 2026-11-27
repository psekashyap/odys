package productionrun

import (
	"context"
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
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/factory/targetedcanary"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Day7BRoot is never read, listed, stat'ed or written (compared as a
// string only, H35).
const Day7BRoot = campaignrun.Day7BRoot

// ErrStopped reports that the controller stopped or refused to act.
var ErrStopped = errors.New("productionrun: stopped")

var errCrash = errors.New("productionrun: simulated crash")

// Observer makes read-only observations (campaignrun.HostProbe in LIVE).
type Observer interface {
	Observe(ctx context.Context, phase, floors string, withRoots bool) campaignrun.Observation
}

// HostProbeObserver adapts the qualified read-only host probe.
type HostProbeObserver struct{ Probe *campaignrun.HostProbe }

// Observe is one read-only observation.
func (h HostProbeObserver) Observe(ctx context.Context, phase, floors string, withRoots bool) campaignrun.Observation {
	return h.Probe.Observe(ctx, phase, floors, nil, withRoots)
}

// Runner runs one slot's episode (arena-gate in LIVE).
type Runner interface {
	Run(ctx context.Context, p production.SlotPlan) error
}

// Evidence reads a finished episode's evidence read-only.
type Evidence interface {
	Archive(runDir, episodeID string, m *dataset.Manifest) campaignrun.ArchiveEvidence
	Manifest(runDir, episodeID string) (dataset.Manifest, string, error)
	Sidecar(sidecarRoot, episodeID string) (factory.DQSidecar, string, error)
	ExperimentTruth(root, episodeID string) (experimenttruth.Record, string, error)
}

// FileEvidence is the LIVE evidence reader.
type FileEvidence struct{ campaignrun.FileEvidence }

// ExperimentTruth reads the evaluator-private record and its digest.
func (FileEvidence) ExperimentTruth(root, episodeID string) (experimenttruth.Record, string, error) {
	r, raw, err := experimenttruth.Read(root, episodeID)
	if err != nil {
		return experimenttruth.Record{}, "", err
	}

	return r, sha256Hex(raw), nil
}

// DiskProbe reads free GiB of the production disk.
type DiskProbe func() (float64, error)

// Config is the controller's configuration.
type Config struct {
	Root           string
	Mode           string
	Sealed         production.Sealed
	Runtime        production.Runtime
	Params         *production.SealedParametersFile
	Binaries       Binaries
	Canary         canary.Authority
	ProtectedRoots []string
	Reference      factory.ReferenceSetSelection
	// ReceiptDir is the Gate-A receipt store arena-gate loads.
	ReceiptDir string
	// GateBuild is measured from the arena-gate executable, never from a
	// receipt. Gate A's same-executable contract is mandatory in preflight.
	GateBuild qualification.BuildIdentity
	Judge     production.Judge
	Disk      DiskProbe
	PID       int
	Host      string
	Now       func() time.Time
	After     func(time.Duration) <-chan time.Time
	Alive     campaignrun.Liveness
	// StopAfter bounds one invocation to that many closed slots (offline
	// tests only; 0 = continuous).
	StopAfter int
	// CrashAfter simulates a crash right after recording that kind
	// (offline restart tests only).
	CrashAfter string
	// CrashAfterSequence restricts CrashAfter to one slot (0 = any).
	CrashAfterSequence int64
	// D9 enables the Day 9 pilot seams (nil: D7 behaviour). Sealed must
	// then be PilotView(D9.Pilot) and Params nil.
	D9 *D9
}

// Controller is the continuous production controller.
type Controller struct {
	Cfg      Config
	Observer Observer
	Runner   Runner
	Evidence Evidence
	ledger   *Ledger
	st       *State
	ownLatch bool
}

func (c *Controller) layout() production.Layout { return production.Layout{Root: c.Cfg.Root} }

// LatchPath is the controller's STOP latch.
func (c *Controller) LatchPath() string { return filepath.Join(c.Cfg.Root, "control", "STOP") }

// StopRequestPath is the human STOP request.
func (c *Controller) StopRequestPath() string {
	return filepath.Join(c.Cfg.Root, "control", "STOP-REQUEST.json")
}
func (c *Controller) lockPath() string  { return filepath.Join(c.Cfg.Root, "control", "RUN.lock") }
func (c *Controller) ledgerDir() string { return filepath.Join(c.Cfg.Root, "ledger") }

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
	p := c.Cfg.Sealed.Authority.Controller

	return canary.Limits{MaxConcurrentWorlds: c.Cfg.Sealed.Authority.Execution.MaxConcurrentWorlds,
		MaxEpisodeDuration: time.Duration(p.MaxEpisodeDurationSeconds) * time.Second,
		CleanupGrace:       time.Duration(p.CleanupGraceSeconds) * time.Second,
		PollInterval:       time.Duration(p.PollIntervalSeconds) * time.Second}
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkPaths refuses a root that is not absolute and clean, inside Day7B or
// overlapping a protected root (the immutable freeze, the bounded campaign).
func (c *Controller) checkPaths() error {
	r := c.Cfg.Root
	if !filepath.IsAbs(r) || filepath.Clean(r) != r {
		return fmt.Errorf("%w: root %q must be absolute and clean", ErrStopped, r)
	}
	if r == Day7BRoot || within(r, Day7BRoot) || within(Day7BRoot, r) {
		return fmt.Errorf("%w: %v", ErrStopped, NewStop("H35", 0, "PATHS", "root %s touches Day7B", r))
	}
	for _, p := range c.Cfg.ProtectedRoots {
		if within(r, p) || within(p, r) {
			return fmt.Errorf("%w: root %s overlaps protected root %s", ErrStopped, r, p)
		}
	}

	return nil
}

func (c *Controller) record(kind string, seq int64, v any) error {
	if c.ledger == nil {
		return fmt.Errorf("%w: no ledger", ErrStopped)
	}
	e, err := c.ledger.Append(kind, seq, v, c.now())
	var unsupported *json.UnsupportedValueError
	if errors.As(err, &unsupported) {
		// A4 spec 6.3.2: unmarshalable content is a DQ/schema defect, not a
		// ledger integrity failure.
		return NewStop("H20", seq, kind, "record payload is not representable: %v", err)
	}
	if err != nil {
		return NewStop("H29", seq, kind, "%v", err)
	}
	if err := writeHeadAnchor(c.Cfg.Root, c.Cfg.Mode, c.ledger, c.now()); err != nil {
		return NewStop("H29", seq, kind, "ledger head anchor: %v", err)
	}
	if err := c.st.apply(e); err != nil {
		return NewStop("H29", seq, kind, "%v", err)
	}
	if c.Cfg.CrashAfter == kind && (c.Cfg.CrashAfterSequence == 0 || c.Cfg.CrashAfterSequence == e.Sequence) {
		return errCrash
	}

	return nil
}

// latch writes the STOP latch exclusively; an existing latch is kept. A
// latch for a recorded stop anchors that STOP record (ledger seq and line
// SHA-256) outside the ledger (A7-F2, VerifyAnchors).
func (c *Controller) latch(s Stop) { c.latchAnchored(s, nil) }

func (c *Controller) latchAnchored(s Stop, recorded *Entry) {
	body := map[string]any{"schema": LedgerSchema, "at": c.now(), "mode": c.Cfg.Mode, "stop": s}
	if recorded != nil && c.ledger != nil {
		if sha, ok := c.ledger.EntrySHA256(recorded.Seq); ok {
			body["ledger_seq"], body["ledger_entry_sha256"] = recorded.Seq, sha
		}
	}
	raw, _ := json.MarshalIndent(body, "", "  ")
	_ = os.MkdirAll(filepath.Dir(c.LatchPath()), 0o700)
	if f, err := os.OpenFile(c.LatchPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444); err == nil {
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Sync()
		_ = f.Close()
		c.ownLatch = true
	}
}

// stop records the worst stop in the ledger (when usable), latches it and
// returns ErrStopped.
func (c *Controller) stop(stops ...Stop) error {
	s := Worst(stops)
	var recorded *Entry
	if c.ledger != nil {
		// A7-P3-F1: an unverified teardown (H08/H09) next to a more severe
		// stop is a ledger stop in its own right, recorded first; the worst
		// stop is recorded last and decides the class (never downgraded).
		for _, x := range stops {
			if (x.Rule == "H08" || x.Rule == "H09") && classRank[x.Class] > classRank[s.Class] {
				if err := c.record(KindStop, x.Sequence, StopRecord{Stop: x, All: []Stop{x}}); errors.Is(err, errCrash) {
					return err
				}
			}
		}
		err := c.record(KindStop, s.Sequence, StopRecord{Stop: s, All: stops})
		if errors.Is(err, errCrash) {
			return err
		}
		if es := c.ledger.Entries(); err == nil && len(es) > 0 && es[len(es)-1].Kind == KindStop {
			recorded = &es[len(es)-1]
		}
	}
	c.latchAnchored(s, recorded)

	return fmt.Errorf("%w: %v", ErrStopped, s)
}

func asStops(err error) ([]Stop, bool) {
	var s Stop
	if errors.As(err, &s) {
		return []Stop{s}, true
	}
	var set stopSet
	if errors.As(err, &set) {
		return set, true
	}

	return nil, false
}

func (c *Controller) fail(err error) error {
	if errors.Is(err, errCrash) {
		return err
	}
	if stops, ok := asStops(err); ok {
		return c.stop(stops...)
	}

	return c.stop(NewStop("H24", c.st.NextSequence(), "CONTROLLER", "%v", err))
}

// Result reports what one invocation did.
type Result struct {
	Closed []int64 `json:"closed"`
}

// Run drives the production until a stop. It is not bounded by any
// generation count.
func (c *Controller) Run(ctx context.Context, auth Authorization, authSHA256 string) (Result, error) {
	res := Result{Closed: []int64{}}
	if err := c.checkPaths(); err != nil {
		return res, err
	}
	if c.d9() {
		if err := c.checkD9(); err != nil {
			return res, err
		}
	}
	if _, err := os.Stat(c.LatchPath()); err == nil {
		return res, fmt.Errorf("%w: STOP latch %s exists; a human must review and rename it", ErrStopped, c.LatchPath())
	}
	if _, err := os.Stat(c.StopRequestPath()); err == nil {
		return res, fmt.Errorf("%w: STOP request %s is present; a human must rename it before the production runs", ErrStopped, c.StopRequestPath())
	}
	if err := os.MkdirAll(filepath.Join(c.Cfg.Root, "control"), 0o700); err != nil {
		return res, err
	}
	alive := c.Cfg.Alive
	if alive == nil {
		alive = ProcessAlive
	}
	lock, err := AcquireLock(c.lockPath(), campaignrun.LockInfo{PID: c.Cfg.PID, BootID: BootID(), Host: c.Cfg.Host, Acquired: c.now(), Mode: c.Cfg.Mode}, alive)
	switch {
	case errors.Is(err, ErrLockHeld):
		s := NewStop("H07", 0, "LOCK", "%v", err)
		c.latch(s)

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	case err != nil:
		return res, fmt.Errorf("%w: %v", ErrStopped, err)
	}
	crashed := false
	defer func() {
		if !crashed {
			_ = lock.Release()
		}
	}()

	if c.ledger, err = OpenLedger(c.ledgerDir(), c.Cfg.Mode); err != nil {
		s := NewStop("H29", 0, "LEDGER", "%v", err)
		c.ledger = nil
		c.latch(s)

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	}
	if err := VerifyAnchors(c.Cfg.Root, c.ledger); err != nil {
		s := NewStop("H29", 0, "ANCHOR", "%v", err)
		c.ledger = nil
		c.latch(s)

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	}
	if c.st, err = DeriveState(c.ledger.Entries()); err != nil {
		s := NewStop("H29", 0, "LEDGER", "%v", err)
		c.ledger = nil
		c.latch(s)

		return res, fmt.Errorf("%w: %v", ErrStopped, s)
	}
	if rs := c.st.ReplayStop; rs != nil {
		// R01 found by replay: record it (the chain itself is intact) and
		// latch, so the ABORT survives the document reappearing.
		return res, c.fail(*rs)
	}
	if c.st.Aborted {
		return res, fmt.Errorf("%w: the production is ABORTED (%s)", ErrStopped, c.st.AbortStop.Rule)
	}
	if c.st.Terminated {
		return res, fmt.Errorf("%w: the production ended by %s", ErrStopped, c.st.TerminalStop.Rule)
	}
	a := c.Cfg.Sealed.Authority
	if c.st.Init == nil {
		if c.ledger.Segment() == 0 {
			if err := c.ledger.OpenSegment(1, c.now()); err != nil {
				return res, c.fail(NewStop("H29", 0, "INIT", "%v", err))
			}
			if err := writeHeadAnchor(c.Cfg.Root, c.Cfg.Mode, c.ledger, c.now()); err != nil {
				return res, c.fail(NewStop("H29", 0, "INIT", "ledger head anchor: %v", err))
			}
		}
		roots := c.Observer.Observe(ctx, campaignrun.PhaseNameInit, "", true).ProtectedRoots
		paramsSHA := ""
		if c.Cfg.Params != nil {
			paramsSHA = c.Cfg.Params.SHA256
		}
		selector := production.SelectorVersion
		if c.d9() {
			selector = c.Cfg.D9.Pilot.Authority.Selector()
		}
		if err := c.record(KindProductionInit, 0, InitRecord{CampaignID: a.CampaignID, AuthoritySHA256: c.Cfg.Sealed.SHA256,
			SelectorVersion: selector, Runtime: c.Cfg.Runtime, SealedParametersSHA256: paramsSHA,
			HistoricalLedgerHeadSHA256: a.HistoricalRefusals.HistoricalLedgerHeadSHA256, ProtectedRoots: roots}); err != nil {
			return res, c.fail(err)
		}
	}
	wantParams := ""
	if c.Cfg.Params != nil {
		wantParams = c.Cfg.Params.SHA256
	}
	if in := c.st.Init; in.AuthoritySHA256 != c.Cfg.Sealed.SHA256 || in.Runtime != c.Cfg.Runtime || (!c.d9() && c.Cfg.Params == nil) || in.SealedParametersSHA256 != wantParams {
		return res, c.fail(NewStop("H02", 0, "INIT", "ledger authority %s / runtime %+v / params %s are not the controller's", in.AuthoritySHA256, in.Runtime, in.SealedParametersSHA256))
	}
	if g := c.st.InFlight(); g != nil && g.Consumed() {
		obs := c.Observer.Observe(ctx, canary.PhasePostflight, "", false)
		seq := g.Sequence
		closing := ClosedRecord{Outcome: OutcomeInterrupted, OutcomeClass: ClassStoppedOutcome, StopRule: "H30", EpisodeMode: g.Selected.EpisodeMode, FaultFamily: g.Selected.FaultFamily}
		if err := c.record(KindClosed, seq, closing); err != nil {
			return res, c.fail(err)
		}

		return res, c.fail(NewStop("H30", seq, g.Phase, "P%06d started and never closed (worlds now %v); the slot is consumed, never re-run", seq, obs.Canary.Worlds))
	}
	if c.st.Unresolved != nil {
		return res, fmt.Errorf("%w: unresolved stop %s %s: record a human resolution with resume first", ErrStopped, c.st.Unresolved.Rule, c.st.Unresolved.Name)
	}
	actx := AuthorizationContext{Sealed: c.Cfg.Sealed, Runtime: c.Cfg.Runtime, Params: c.Cfg.Params, Binaries: c.Cfg.Binaries, Mode: c.Cfg.Mode, SHA256: authSHA256, D9: c.d9(),
		Compound: c.d9() && c.Cfg.D9.Pilot.Authority.IsDependentCompound()}
	if err := auth.Validate(actx, c.st); err != nil {
		return res, err
	}
	if c.d9() {
		// E5: the worst case of every slot this authorization admits must
		// fit the epoch cap; refused before any authorization record.
		if err := c.authorizeEpochBudget(auth); err != nil {
			return res, err
		}
		// Gate-A-only scope: exactly one fault family and SKIP_RECORDED, so
		// nothing but that family's first fault slot Gate-A can run (HEALTHY
		// slots, which every authorization names, are skipped at selection).
		// C14-COMPOUND: a revision-4 compound authority never runs Gate-A
		// only (its first stage is a revision-3 single-family authority).
		if c.Cfg.D9.StopAfterGateA && c.Cfg.D9.Pilot.Authority.IsDependentCompound() {
			return res, fmt.Errorf("%w: a Gate-A-only run of a revision-4 compound authority is refused", ErrAuthorization)
		}
		if c.Cfg.D9.StopAfterGateA && (!auth.authorizesMode(factory.EpisodeModeControlledFault) || len(auth.FaultFamilies) != 1 ||
			auth.ControlledFaultSlotPolicy != production.SlotPolicySkipRecorded) {
			return res, fmt.Errorf("%w: a Gate-A-only run authorizes CONTROLLED_FAULT for exactly one fault family under SKIP_RECORDED, got modes %v families %v policy %s",
				ErrAuthorization, auth.EpisodeModes, auth.FaultFamilies, auth.ControlledFaultSlotPolicy)
		}
	}
	recorded := false
	for _, r := range c.st.Authorizations {
		recorded = recorded || r.AuthorizationSHA256 == authSHA256
	}
	if !recorded {
		if err := c.record(KindAuthorized, 0, AuthorizedRecord{AuthorizationSHA256: authSHA256, AuthorizedBy: auth.AuthorizedBy,
			FirstSequence: auth.FirstSequence, EpisodeModes: auth.EpisodeModes, FaultFamilies: auth.FaultFamilies,
			SlotPolicy: auth.ControlledFaultSlotPolicy, CanaryReviewRef: auth.CanaryReviewRef, QualificationMode: auth.QualificationMode,
			CompoundPairs: auth.CompoundPairs}); err != nil {
			return res, c.fail(err)
		}
	}
	if err := c.checkGateBuild(c.st.NextSequence()); err != nil {
		return res, c.fail(err)
	}
	if err := c.auditCredentials(auth); err != nil {
		return res, c.fail(err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return res, c.fail(NewStop("H24", c.st.NextSequence(), "LOOP", "controller cancelled: %v", err))
		}
		if _, err := os.Stat(c.LatchPath()); err == nil && !c.ownLatch {
			return res, c.fail(NewStop("H07", c.st.NextSequence(), "LOOP", "STOP latch appeared while running (another actor); a human stop is a STOP-REQUEST, never a latch"))
		}
		if c.Cfg.StopAfter > 0 && len(res.Closed) >= c.Cfg.StopAfter {
			return res, nil
		}
		seq := c.st.NextSequence()
		if c.st.Gen(seq) == nil {
			if err := c.boundary(seq); err != nil {
				return res, c.fail(err)
			}
		}
		if err := c.ensureEpoch(seq); err != nil {
			if errors.Is(err, errCrash) {
				crashed = true

				return res, err
			}

			return res, c.fail(err)
		}
		if err := c.runSlot(ctx, seq, auth); err != nil {
			if errors.Is(err, errCrash) {
				crashed = true

				return res, err
			}

			return res, c.fail(err)
		}
		res.Closed = append(res.Closed, seq)
	}
}

// boundary is the between-slots check: a human STOP request is honored
// here (never mid-episode), and the disk floors are applied.
func (c *Controller) boundary(seq int64) error {
	if req, sha, _ := ReadStopRequest(c.StopRequestPath(), c.Cfg.Sealed.Authority.CampaignID); req != nil {
		if err := c.record(KindStopRequestHonored, seq, StopRequestRecord{RequestSHA256: sha, Reason: req.Reason, RequestedBy: req.RequestedBy}); err != nil {
			return err
		}
		id := RuleID("S01")
		if req.Reason == ReasonDatasetSufficiency {
			id = "S02"
		}

		return NewStop(id, seq, "BOUNDARY", "%s requested by %q: %s", req.Reason, req.RequestedBy, req.Note)
	}
	if c.d9() {
		// E6: every closed slot's sealed trees are off-VM and read back
		// before the next slot starts (C02 pauses).
		if err := c.uploadPending(seq); err != nil {
			return err
		}
		// E5: the next slot's worst case must fit the epoch (B02).
		if err := c.admitNextSlot(seq); err != nil {
			return err
		}
	}

	return c.disk(seq, true)
}

// disk applies the sealed floors: below hard-stop always stops; below the
// pause floor stops at a boundary; below warning is recorded once.
func (c *Controller) disk(seq int64, atBoundary bool) error {
	if c.Cfg.Disk == nil {
		return NewStop("H24", seq, "DISK", "no disk probe configured")
	}
	free, err := c.Cfg.Disk()
	if err != nil {
		return NewStop("H24", seq, "DISK", "%v", err)
	}
	f := c.Cfg.Sealed.Authority.Controller.Disk
	switch DiskVerdict(f, free) {
	case DiskHardStop:
		return NewStop("D02", seq, "DISK", "free %.1f GiB below the %.0f GiB hard-stop floor", free, f.HardStopFreeGiB)
	case DiskPause:
		if atBoundary {
			return NewStop("D01", seq, "DISK", "free %.1f GiB below the %.0f GiB pause floor: paused at the slot boundary", free, f.PauseAtBoundaryFreeGiB)
		}
	case DiskWarning:
		if atBoundary && !c.st.DiskWarned {
			return c.record(KindDiskWarning, seq, DiskWarningRecord{FreeGiB: free, WarningFloor: f.WarningFreeGiB})
		}
	default:
		if atBoundary && c.st.DiskWarned {
			return c.record(KindDiskWarning, seq, DiskWarningRecord{FreeGiB: free, WarningFloor: f.WarningFreeGiB, Cleared: true})
		}
	}

	return nil
}

// ensureEpoch seals seq's epoch when it is not sealed yet. Its inputs are
// the sealed authority, the runtime, the sealed parameters, the epoch index
// and the prior schedule digest the ledger pinned -- nothing else.
func (c *Controller) ensureEpoch(seq int64) error {
	epoch, _ := production.EpochOf(seq)
	if c.d9() {
		pa := c.Cfg.D9.Pilot.Authority
		if last := pa.PilotSequenceOf(int64(pa.Epoch.MaxEpochs), pa.Epoch.Size-1); seq > last {
			return NewStop("H31", seq, "EPOCH", "the pilot authority's %d epoch(s) (P%06d..P%06d) are complete", pa.Epoch.MaxEpochs, 1, last)
		}
	}
	if _, ok := c.st.Epochs[epoch]; ok {
		return nil
	}
	if c.ledger.Segment() < epoch {
		if err := c.ledger.OpenSegment(epoch, c.now()); err != nil {
			return NewStop("H29", seq, "EPOCH", "%v", err)
		}
		if err := writeHeadAnchor(c.Cfg.Root, c.Cfg.Mode, c.ledger, c.now()); err != nil {
			return NewStop("H29", seq, "EPOCH", "ledger head anchor: %v", err)
		}
	}
	prior := ""
	if epoch > 1 {
		p, ok := c.st.Epochs[epoch-1]
		if !ok {
			return NewStop("E02", seq, "EPOCH", "epoch %d is not sealed", epoch-1)
		}
		prior = p.ScheduleSHA256
	}
	judge := c.Cfg.Judge
	if judge == nil {
		judge = production.WorldJudge{Authority: c.Cfg.Sealed.Authority, Runtime: c.Cfg.Runtime}
	}
	var sched production.Schedule
	var sha string
	var err error
	wantStatus := production.StatusSealed
	if c.d9() {
		if c.Cfg.Judge == nil {
			judge = c.Cfg.D9.Pilot.Authority.WorldJudge(c.Cfg.Runtime)
		}
		sched, sha, err = SealPilotEpoch(c.layout(), c.Cfg.D9.Pilot, c.Cfg.Runtime, epoch, judge)
		wantStatus = production.StatusPilotSealed
	} else {
		sched, sha, err = SealEpoch(c.layout(), c.Cfg.Sealed, c.Cfg.Runtime, c.Cfg.Params, epoch, prior, judge)
	}
	if err != nil {
		if errors.Is(err, ErrWriteOnce) {
			return NewStop("H02", seq, "EPOCH", "%v", err)
		}

		return NewStop("E02", seq, "EPOCH", "%v", err)
	}
	if sched.Status != wantStatus {
		return NewStop("E02", seq, "EPOCH", "epoch %d schedule is %s", epoch, sched.Status)
	}
	empty := 0
	for _, s := range sched.Slots {
		if s.Empty {
			empty++
		}
	}

	return c.record(KindEpochSealed, 0, EpochSealedRecord{Epoch: epoch, EpochID: sched.EpochID, SchedulePath: c.layout().SchedulePath(epoch),
		ScheduleSHA256: sha, PriorScheduleSHA256: sched.PriorScheduleSHA256, Status: sched.Status, EmptySlots: empty})
}

func (c *Controller) closeSlot(seq int64, r ClosedRecord, seal bool) error {
	if seal && c.d9() {
		return c.closeCustody(seq, r)
	}
	if seal {
		sum, err := c.sealSlot(seq)
		if err != nil {
			return NewStop("H24", seq, "SEAL", "%v", err)
		}
		r.SumsSHA256 = sum
	}

	return c.record(KindClosed, seq, r)
}

// sealSlot writes SHA256SUMS over the slot's episode and evaluator-private
// trees (write-once).
func (c *Controller) sealSlot(seq int64) (string, error) {
	l := c.layout()
	var lines []string
	for _, root := range []string{l.EpisodeDir(seq), l.PrivateDir(seq)} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || d.IsDir() || d.Name() == "SHA256SUMS" {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(c.Cfg.Root, path)
			lines = append(lines, sha256Hex(raw)+"  "+rel)

			return nil
		})
		if err != nil {
			return "", err
		}
	}
	sort.Strings(lines)
	raw := []byte(strings.Join(lines, "\n") + "\n")
	if err := writeOnce(filepath.Join(l.EpisodeDir(seq), "SHA256SUMS"), raw); err != nil {
		return "", err
	}

	return sha256Hex(raw), nil
}

// runSlot drives one slot through its only legal phase sequence.
func (c *Controller) runSlot(ctx context.Context, seq int64, auth Authorization) error {
	a := c.Cfg.Sealed.Authority
	epoch, _ := production.EpochOf(seq)
	er := c.st.Epochs[epoch]
	sched, err := c.readSchedule(epoch, er.ScheduleSHA256)
	if err != nil {
		return NewStop("H02", seq, "SELECT", "sealed schedule %s: %v", er.SchedulePath, err)
	}
	slot, ok := sched.SlotFor(seq)
	if !ok {
		return NewStop("H04", seq, "SELECT", "P%06d is not in %s", seq, sched.EpochID)
	}
	if g := c.st.Gen(seq); g == nil || g.Phase == PhaseNone {
		if err := c.record(KindSlotSelected, seq, SelectedRecord{EpochID: sched.EpochID, SlotIndex: slot.SlotIndex, EpisodeMode: slot.EpisodeMode,
			FaultFamily: slot.FaultFamily, CandidateID: slot.CandidateID, EpisodeID: slot.EpisodeID, Seed: slot.Seed, Regime: slot.Regime,
			LoadProfile: slot.LoadProfile, Empty: slot.Empty, Runnable: slot.Runnable(), WorldBundleSHA256: slot.WorldBundleSHA256,
			CompoundFamily: slot.CompoundFamily}); err != nil {
			return err
		}
	}
	base := ClosedRecord{EpisodeMode: slot.EpisodeMode, FaultFamily: slot.FaultFamily, OutcomeClass: ClassNotExecuted, WorldBundleSHA256: slot.WorldBundleSHA256}
	if slot.Empty {
		base.Outcome = OutcomeEmpty
		if err := c.closeSlot(seq, base, false); err != nil {
			return err
		}
		if n := c.st.EmptyStreak; n >= a.Controller.EmptySlotReviewAfterConsecutive {
			return NewStop("E01", seq, "SELECT", "%d consecutive empty slots: the template's cells may be exhausting novel worlds", n)
		}

		return nil
	}
	rec, _ := c.st.Authorization(seq)
	// A D9 pilot fault slot is runnable once its own Gate-A binds the
	// parameter (the schedule never seals one).
	runnable := slot.Runnable() || (c.d9() && slot.Fault != nil && !slot.Empty)
	// LW-1 Gate-A-only scope: no episode is authorized, so a HEALTHY slot is
	// never run (recorded skipped; the authorization is SKIP_RECORDED).
	gateAOnly := c.d9() && c.Cfg.D9.StopAfterGateA && slot.EpisodeMode != factory.EpisodeModeControlledFault
	if !runnable || !rec.admitsSlot(slot.EpisodeMode, slot.FaultFamily, slot.CompoundFamily) || gateAOnly {
		if rec.SlotPolicy == production.SlotPolicySkipRecorded {
			base.Outcome = OutcomeSkippedNotAuth

			return c.closeSlot(seq, base, false)
		}

		return NewStop("H31", seq, "SELECT", "%s %s %s is not admitted by authorization %s (runnable=%t)", slot.ProductionID, slot.EpisodeMode, slot.FaultFamily, rec.AuthorizationSHA256, runnable)
	}
	if slot.EpisodeMode == factory.EpisodeModeHealthy && slot.Fault != nil || slot.EpisodeMode == factory.EpisodeModeControlledFault && slot.Fault == nil {
		return NewStop("H36", seq, "SELECT", "%s mode %s with fault plan %v", slot.ProductionID, slot.EpisodeMode, slot.Fault != nil)
	}
	// C14-COMPOUND: member B exists exactly on a compound slot of a
	// revision-4 compound authority, of a D9 run.
	if slot.IsCompound() != (slot.FaultB != nil) || (slot.IsCompound() && (!c.d9() || !c.Cfg.D9.Pilot.Authority.IsDependentCompound())) {
		return NewStop("H36", seq, "SELECT", "%s compound family %q with member B %v outside a revision-4 compound run", slot.ProductionID, slot.CompoundFamily, slot.FaultB != nil)
	}

	// PLAN (write-once; a re-plan after a stop must reproduce the bytes).
	// D9: A3's pilot plan; a fault slot has no runnable plan until its own
	// world-bound Gate-A admits a predeclared rung (E2, BindGateA is the
	// only path to a fault episode).
	paramsSHA := sched.SealedParametersSHA256
	var gateA, gateAB *GateAVerdictRecord
	var plan production.SlotPlan
	if c.d9() {
		pp, err := c.pilotPlan(seq, epoch, er.ScheduleSHA256)
		if err != nil {
			return NewStop("H04", seq, "PLAN", "%v", err)
		}
		if pp.AwaitingGateA() && pp.IsCompound() {
			// C14-COMPOUND: Gate-A of member A, then of member B, both
			// receipts bound; the gap counts from B's verdict.
			if plan, slot, gateA, gateAB, err = c.compoundGateA(ctx, seq, pp, slot, base); err != nil {
				return err
			}
			paramsSHA = gateA.ReceiptSHA256
			if err := c.awaitGateAGap(ctx, seq, base); err != nil {
				return err
			}
		} else if pp.AwaitingGateA() {
			// NF-GATE: an episode target that could never be built (no
			// Kafka world topic, no approved F-BAD-DEPLOY binding) refuses
			// before any Gate-A world (slot not consumed). The Gate-A-only
			// scope plans no episode.
			bd := c.episodeBadDeploy(pp)
			if !c.Cfg.D9.StopAfterGateA {
				if err := pp.CheckEpisodeTarget(bd); err != nil {
					return NewStop("H04", seq, "PLAN", "%v", err)
				}
			}
			v, rung, err := c.gateASubPhase(ctx, seq, pp, base)
			if err != nil {
				return err
			}
			gateA = v
			if plan, err = pp.BindGateA(production.GateAParameters{ReceiptSHA256: v.ReceiptSHA256, Params: rung, BadDeploy: bd}); err != nil {
				return c.closeConsumed(seq, base, NewStop("G02", seq, "PLAN", "admitted Gate-A does not bind a predeclared rung: %v", err))
			}
			slot = boundSlot(slot, rung)
			paramsSHA = v.ReceiptSHA256
			// C12: a gated episode never starts inside the pre-registered
			// Gate-A gap. The wait comes before anything of the episode is
			// written, and the preflight before START is fresh after it.
			if err := c.awaitGateAGap(ctx, seq, base); err != nil {
				return err
			}
		} else if pp.Plan != nil {
			plan = *pp.Plan
		} else {
			return NewStop("H04", seq, "PLAN", "pilot plan for %s has neither a plan nor a pending fault", pp.ProductionID)
		}
	} else if plan, err = production.BuildSlotPlan(c.Cfg.Sealed, sched, er.ScheduleSHA256, c.layout(), seq, factory.QualificationMode(rec.QualificationMode), c.Cfg.Reference); err != nil {
		return NewStop("H04", seq, "PLAN", "%v", err)
	}
	wantScenario := a.Contracts.HealthyScenario
	if slot.EpisodeMode == factory.EpisodeModeControlledFault {
		wantScenario = a.Contracts.ControlledFaultScenario
	}
	if slot.IsCompound() {
		// C14-COMPOUND: the compound harness scenario with [A, B].
		wantScenario = c.Cfg.D9.Pilot.Authority.Compound.HarnessScenario
		if len(plan.FaultIDs) != 2 || plan.FaultIDs[0] != slot.Fault.ActuatorID || plan.FaultIDs[1] != slot.FaultB.ActuatorID || gateAB == nil {
			return NewStop("H36", seq, "PLAN", "compound plan faults %v for members %s, %s", plan.FaultIDs, slot.Fault.ActuatorID, slot.FaultB.ActuatorID)
		}
	}
	if plan.ScenarioID != wantScenario {
		return NewStop("H36", seq, "PLAN", "scenario %q for a %s slot", plan.ScenarioID, slot.EpisodeMode)
	}
	for _, f := range plan.Files {
		if err := writeOnce(f.Path, f.Raw); err != nil {
			return NewStop("H02", seq, "PLAN", "%v", err)
		}
	}
	for _, d := range []string{plan.DQSidecarRoot, plan.ExperimentTruthRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if ph := c.st.Gen(seq).Phase; ph == PhaseSelected || ph == PhaseGateAAdmitted || ph == PhaseGateABAdmitted {
		if _, err := os.Stat(plan.RunDir); err == nil {
			return NewStop("H28", seq, "PLAN", "run dir %s already exists", plan.RunDir)
		}
		if err := c.record(KindPlanned, seq, PlannedRecord{RunDir: plan.RunDir, DQSidecarRoot: plan.DQSidecarRoot, ExperimentTruthRoot: plan.ExperimentTruthRoot,
			ScenarioID: plan.ScenarioID, FaultIDs: plan.FaultIDs, TargetsSHA256: sha256Hex(plan.Files[0].Raw), ContextSHA256: sha256Hex(plan.Files[1].Raw)}); err != nil {
			return err
		}
	}

	// PREFLIGHT (always fresh, also after a resume).
	obs := c.Observer.Observe(ctx, canary.PhasePreflight, campaignrun.FloorsPreflight, true)
	if stops := EvaluateObservation(a, c.Cfg.Canary, c.limits(), obs, c.st.Init.ProtectedRoots, seq, campaignrun.FloorsPreflight); len(stops) > 0 {
		return fired(stops)
	}
	if len(obs.Canary.Worlds) > 0 {
		return NewStop("H06", seq, "PREFLIGHT", "worlds %v present before START", obs.Canary.Worlds)
	}
	if err := c.disk(seq, true); err != nil {
		return err
	}
	credDir, credSHA, credB := CredentialDir(plan.RunDir), "", ""
	if c.d9() && slot.IsCompound() {
		// C14-COMPOUND: both members' admitted receipts, each from its own
		// Gate-A stage.
		var err error
		if credSHA, credB, err = c.compoundCredentials(seq, slot, plan, gateA, gateAB, base); err != nil {
			return err
		}
	} else if c.d9() {
		// D9: the gate is handed exactly the qualification receipt the
		// slot's own Gate-A admitted (no directory for HEALTHY).
		if slot.Fault != nil {
			raw, err := os.ReadFile(filepath.Join(GateAEvidenceDir(plan.RunDir), filepath.FromSlash(slotgatea.ReceiptDoc(slot.Fault.ActuatorID))))
			if err != nil || sha256Hex(raw) != gateA.QualificationReceiptSHA256 {
				return c.closeConsumed(seq, base, NewStop("G03", seq, "PREFLIGHT", "admitted Gate-A receipt changed or vanished after admission: %v", err))
			}
			if err := writeOnce(filepath.Join(credDir, slot.Fault.ActuatorID+".json"), raw); err != nil {
				return c.closeConsumed(seq, base, NewStop("G03", seq, "PREFLIGHT", "per-slot credential copy: %v", err))
			}
			credSHA = sha256Hex(raw)
		}
	} else if err := os.MkdirAll(credDir, 0o700); err != nil {
		return NewStop("H24", seq, "PREFLIGHT", "credential dir: %v", err)
	}
	if slot.Fault != nil && !c.d9() {
		raw, err := c.admitReceipt(seq, slot, auth)
		if err != nil {
			return err
		}
		// A7-F4: the gate gets a write-once copy of exactly these bytes.
		if err := writeOnce(filepath.Join(credDir, slot.Fault.ActuatorID+".json"), raw); err != nil {
			return NewStop("F01", seq, "PREFLIGHT", "per-slot credential copy: %v", err)
		}
		credSHA = sha256Hex(raw)
	}
	if req, _, _ := ReadStopRequest(c.StopRequestPath(), a.CampaignID); req != nil {
		// A request that arrived during planning stops before START.
		return c.boundary(seq)
	}
	pre := observationRecord(obs)
	pre.CredentialSHA256, pre.CredentialBSHA256 = credSHA, credB
	if err := c.record(KindPreflightOK, seq, pre); err != nil {
		return err
	}

	// START.
	if _, err := os.Stat(plan.RunDir); err == nil {
		return NewStop("H28", seq, "START", "run dir %s exists before START", plan.RunDir)
	}
	start := StartRecord{EpisodeID: slot.EpisodeID}
	if gateA != nil {
		gap, err := c.startGateAGap(seq, base)
		if err != nil {
			return err
		}
		start.GateAGap = gap
	}
	if err := c.record(KindStart, seq, start); err != nil {
		return err
	}
	// From here the slot is consumed: any stop closes it STOPPED first (no
	// automatic retry, ever).
	if err := c.execute(ctx, seq, slot, plan, paramsSHA, base, credSHA, credB, gateAB); err != nil {
		if errors.Is(err, errCrash) {
			return err
		}
		// A rolling-pattern stop is raised after the slot closed ACCEPTED.
		var ps errPatternStop
		if errors.As(err, &ps) {
			return ps.error
		}
		stops, ok := asStops(err)
		if !ok {
			stops = []Stop{NewStop("H24", seq, "EXECUTE", "%v", err)}
		}
		closing := base
		closing.Outcome, closing.OutcomeClass, closing.StopRule = OutcomeStopped, ClassStoppedOutcome, Worst(stops).Rule
		if cerr := c.closeSlot(seq, closing, true); cerr != nil {
			return cerr
		}

		return fired(stops)
	}

	return nil
}

// checkGateBuild binds the measured arena-gate executable to the
// authorization for every slot, HEALTHY included (A7-F5, audit matrix #1):
// the measured executable is the authorized binary and the sealed one, it
// is not vcs_modified, and its revision is the authorized runtime's and the
// sealed parameters'. Checked at run start, before any slot. A mismatch is
// source-authority drift: H22 (ABORT), as for an observed gate drift.
func (c *Controller) checkGateBuild(seq int64) error {
	b, p := c.Cfg.GateBuild, c.Cfg.Params
	var why []string
	d7 := !c.d9()
	if b.ExecutableSHA256 == "" || b.ExecutableSHA256 != c.Cfg.Binaries.ArenaGateSHA256 || (d7 && (p == nil || b.ExecutableSHA256 != p.Params.ArenaGateSHA256)) {
		why = append(why, fmt.Sprintf("measured executable %q is not the authorized/sealed arena-gate %q", b.ExecutableSHA256, c.Cfg.Binaries.ArenaGateSHA256))
	}
	if b.VCSModified {
		why = append(why, "measured arena-gate is vcs_modified=true")
	}
	if b.VCSRevision == "" || b.VCSRevision != c.Cfg.Runtime.GeneratorSHA || (d7 && (p == nil || b.VCSRevision != p.Params.GeneratorSHA)) {
		why = append(why, fmt.Sprintf("measured revision %q is not the authorized runtime/sealed generator %q", b.VCSRevision, c.Cfg.Runtime.GeneratorSHA))
	}
	// A7-F13: the canary authority the observations are compared against
	// must name the authorized binaries, or a drifted observation could
	// match a drifted reference.
	if c.Cfg.Canary.ArenaGateSHA256 != c.Cfg.Binaries.ArenaGateSHA256 || c.Cfg.Canary.ArenaCtlSHA256 != c.Cfg.Binaries.ArenaCtlSHA256 {
		why = append(why, fmt.Sprintf("canary authority gate/ctl %q/%q are not the authorized binaries %q/%q",
			c.Cfg.Canary.ArenaGateSHA256, c.Cfg.Canary.ArenaCtlSHA256, c.Cfg.Binaries.ArenaGateSHA256, c.Cfg.Binaries.ArenaCtlSHA256))
	}
	if len(why) > 0 {
		return NewStop("H22", seq, "RUN_PREFLIGHT", "%s", strings.Join(why, "; "))
	}

	return nil
}

// auditCredentials is the run-start Gate-A credential audit (Day 9 A1, H27
// audit contributing cause #1). For an authorization that admits
// CONTROLLED_FAULT it checks every authorized family's credential with the
// per-slot checkReceipt and records the result in the ledger
// (GATE_A_CREDENTIAL_AUDIT) whenever it changes; status and the watchdog
// report a rejected store. It does not stop the run: HEALTHY episodes do
// not depend on credentials, and every fault slot still refuses with F01
// at its own PREFLIGHT before EPISODE_START (slot not consumed). In R4 the
// rejected store was invisible while P000001/P000002 ran; now it is
// recorded before the first slot.
func (c *Controller) auditCredentials(auth Authorization) error {
	if c.d9() {
		return nil // D9: no global credential store; per-slot Gate-A (E2)
	}
	fault := false
	for _, m := range auth.EpisodeModes {
		fault = fault || m == factory.EpisodeModeControlledFault
	}
	if !fault {
		return nil
	}
	seq := c.st.NextSequence()
	rejected := map[string]string{}
	for _, f := range auth.FaultFamilies {
		fam, ok := c.Cfg.Sealed.Authority.Family(f)
		if !ok {
			rejected[f] = "not in the sealed authority"
			continue
		}
		slot := production.Slot{Fault: &production.SlotFault{Family: f, ActuatorID: fam.ActuatorID}}
		if err := c.checkReceipt(seq, slot, auth); err != nil {
			rejected[f] = err.Error()
		}
	}
	if len(rejected) == 0 && len(c.st.CredentialsRejected) == 0 {
		return nil
	}
	if len(rejected) > 0 && sameStrings(rejected, c.st.CredentialsRejected) {
		return nil
	}

	return c.record(KindCredentialAudit, seq, CredentialAuditRecord{Families: auth.FaultFamilies, Rejected: rejected})
}

func sameStrings(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}

	return true
}

func (c *Controller) checkReceipt(seq int64, slot production.Slot, auth Authorization) error {
	_, err := c.admitReceipt(seq, slot, auth)

	return err
}

// CredentialDir is the per-slot, write-once directory holding the exact
// credential bytes the controller admitted at PREFLIGHT (A7-F4). The gate
// is handed this directory, never the mutable receipt store; it is empty
// for a HEALTHY slot.
func CredentialDir(runDir string) string { return filepath.Join(filepath.Dir(runDir), "credentials") }

// admitReceipt is checkReceipt returning the admitted bytes.
func (c *Controller) admitReceipt(seq int64, slot production.Slot, auth Authorization) ([]byte, error) {
	want := auth.QualificationReceipts[slot.Fault.ActuatorID]
	if c.Cfg.ReceiptDir == "" || want == "" {
		return nil, NewStop("F01", seq, "PREFLIGHT", "no Gate-A receipt pinned for %s", slot.Fault.ActuatorID)
	}
	raw, err := os.ReadFile(filepath.Join(c.Cfg.ReceiptDir, slot.Fault.ActuatorID+".json"))
	if err != nil || sha256Hex(raw) != want {
		return nil, NewStop("F01", seq, "PREFLIGHT", "Gate-A receipt of %s is absent or not the authorized %s: %v", slot.Fault.ActuatorID, want, err)
	}
	p := c.Cfg.Params
	if p == nil || p.Params.ClusterUID != c.Cfg.Sealed.Authority.Cohort.KubeSystemUID || c.Cfg.GateBuild.VCSModified || c.Cfg.GateBuild.ExecutableSHA256 != c.Cfg.Binaries.ArenaGateSHA256 ||
		c.Cfg.GateBuild.ExecutableSHA256 != p.Params.ArenaGateSHA256 || c.Cfg.GateBuild.VCSRevision != c.Cfg.Runtime.GeneratorSHA ||
		c.Cfg.GateBuild.VCSRevision != p.Params.GeneratorSHA {
		return nil, NewStop("F01", seq, "PREFLIGHT", "Gate-A same-executable/source binding mismatch")
	}
	sealed, ok := p.For(slot.Fault.Family)
	if !ok || sealed.ActuatorID != slot.Fault.ActuatorID || auth.GateAReceipts[slot.Fault.ActuatorID] != sealed.ReceiptSHA256 {
		return nil, NewStop("F01", seq, "PREFLIGHT", "Gate-A family/projection binding mismatch")
	}
	if err := targetedcanary.ValidateReceiptProjection(raw, sealed.ReceiptSHA256); err != nil {
		return nil, NewStop("F01", seq, "PREFLIGHT", "%v", err)
	}
	binding := qualification.Binding{Build: c.Cfg.GateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: p.Params.KubeContext, ClusterUID: p.Params.ClusterUID}}
	if err := qualification.AdmitEpisodeReceipt(raw, slot.Fault.ActuatorID, binding); err != nil {
		return nil, NewStop("F01", seq, "PREFLIGHT", "Gate-A credential admission refused: %v", err)
	}

	return raw, nil
}

// ObservationRecord is the compact ledger form of one observation.
type ObservationRecord struct {
	Phase           string   `json:"phase"`
	Worlds          []string `json:"worlds"`
	DiskFreeGiB     *float64 `json:"disk_free_gib,omitempty"`
	MemAvailableGiB *float64 `json:"mem_available_gib,omitempty"`
	Errors          []string `json:"errors,omitempty"`
	// CredentialSHA256 (PREFLIGHT_OK of a fault slot) is the sha256 of the
	// admitted credential handed to the gate via CredentialDir.
	CredentialSHA256 string `json:"credential_sha256,omitempty"`
	// CredentialBSHA256 is member B's (C14-COMPOUND compound slot only).
	CredentialBSHA256 string `json:"credential_b_sha256,omitempty"`
}

func observationRecord(o campaignrun.Observation) ObservationRecord {
	r := ObservationRecord{Phase: o.Canary.Phase, Worlds: o.Canary.Worlds, Errors: o.Canary.Errors}
	if h := o.Host; h != nil {
		d, m := h.DiskFreeGiB, h.MemAvailableGiB
		r.DiskFreeGiB, r.MemAvailableGiB = &d, &m
	}

	return r
}

// execute runs the episode under continuous observation and verifies its
// evidence. Every stop it returns consumes the slot.
func (c *Controller) execute(ctx context.Context, seq int64, slot production.Slot, plan production.SlotPlan, paramsSHA string, base ClosedRecord, credSHA, credB string, gateAB *GateAVerdictRecord) error {
	a := c.Cfg.Sealed.Authority
	lim := c.limits()
	started := c.now()
	epCtx, cancel := context.WithTimeout(ctx, lim.MaxEpisodeDuration)
	done := make(chan error, 1)
	go func() { done <- c.Runner.Run(epCtx, plan) }()
	var runErr error
	var watch []Stop
loop:
	for {
		o := c.Observer.Observe(ctx, canary.PhaseEpisode, campaignrun.FloorsExecute, false)
		s := started
		o.Canary.EpisodeStarted = &s
		stops := EvaluateObservation(a, c.Cfg.Canary, lim, o, nil, seq, campaignrun.FloorsExecute)
		if err := c.disk(seq, false); err != nil {
			if ds, ok := asStops(err); ok {
				stops = append(stops, ds...)
			}
		}
		stops = append(stops, c.d9EpisodeWatch(seq)...)
		if len(stops) > 0 {
			watch = stops
			cancel()
			runErr = <-done

			break
		}
		if err := c.record(KindObservation, seq, observationRecord(o)); err != nil {
			cancel()
			<-done

			return err
		}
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
			watch = []Stop{NewStop("H24", seq, "EXECUTE", "episode exceeded %s or the controller was cancelled; the episode was cancelled", lim.MaxEpisodeDuration)}

			break loop
		case <-c.after(lim.PollInterval):
		}
	}
	cancel()
	returned := c.now()
	ret := ReturnedRecord{DurationSeconds: returned.Sub(started).Seconds()}
	if runErr != nil {
		ret.RunnerError = runErr.Error()
	}
	if len(watch) > 0 {
		// A5 STOP-CLEANUP-SPEC section 6 (A7-P2-F1, D7 and D9): a mid-episode
		// stop never closes the slot before the episode's world teardown is
		// verified; unverifiable cleanup adds H08/H09 (PAUSE). Otherwise a
		// routine PAUSE leaves a world that ABORTs the next preflight (H06).
		return fired(c.afterStopCleanup(ctx, seq, lim, returned, watch))
	}
	if c.d9() {
		// A7-P2-F2: the budget is re-checked after the runner returned (a
		// clock jump past a bound between two polls is still a B01/B02).
		if bs := c.d9BudgetStops(seq, "EXECUTE"); len(bs) > 0 {
			return fired(c.afterStopCleanup(ctx, seq, lim, returned, bs))
		}
		// E4: the guard's verdict for the episode step, after the runner
		// returned and before EPISODE_RETURNED (B03 breach, B04 missing).
		// A B04 means the guard's own cleanup view is unknown: verify it.
		if gv := c.Cfg.D9.Guard.Verdict(seq, GuardStepEpisode, started, c.now()); !gv.OK() {
			stops := []Stop{NewStop(guardRule(gv.RuleID), seq, "EXECUTE", "guard %s: %v", gv.Outcome, gv.Reasons)}
			return fired(c.afterStopCleanup(ctx, seq, lim, returned, stops))
		}
	}
	if err := c.record(KindEpisodeReturned, seq, ret); err != nil {
		return err
	}
	for {
		o := c.Observer.Observe(ctx, canary.PhasePostflight, "", false)
		r := returned
		o.Canary.EpisodeReturned = &r
		if stops := EvaluateObservation(a, c.Cfg.Canary, lim, o, nil, seq, ""); len(stops) > 0 {
			return fired(stops)
		}
		if len(o.Canary.Worlds) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return NewStop("H24", seq, "CLEANUP", "controller cancelled during cleanup: %v", ctx.Err())
		case <-c.after(lim.PollInterval):
		}
	}
	if runErr != nil {
		return NewStop("H27", seq, "EXECUTE", "arena-gate failed: %v (no retry; slot consumed)", runErr)
	}
	// A7-F4: the admitted credential must be unchanged after the episode,
	// both the per-slot copy the gate loaded and the receipt store entry.
	if slot.Fault != nil {
		store := filepath.Join(c.Cfg.ReceiptDir, slot.Fault.ActuatorID+".json")
		if c.d9() {
			store = filepath.Join(GateAEvidenceDir(plan.RunDir), filepath.FromSlash(slotgatea.ReceiptDoc(slot.Fault.ActuatorID)))
		}
		for _, p := range []string{filepath.Join(CredentialDir(plan.RunDir), slot.Fault.ActuatorID+".json"), store} {
			if raw, err := os.ReadFile(p); err != nil || sha256Hex(raw) != credSHA {
				return NewStop("F01", seq, "POSTFLIGHT", "admitted credential %s changed or vanished during the episode (admitted %s): %v", p, credSHA, err)
			}
		}
		if err := checkCompoundCredentials(seq, slot, plan, credB); err != nil {
			return err
		}
	}

	// ARCHIVE.
	m, manifestSHA, merr := c.Evidence.Manifest(plan.RunDir, slot.EpisodeID)
	var mp *dataset.Manifest
	if merr == nil {
		mp = &m
	}
	ev := c.Evidence.Archive(plan.RunDir, slot.EpisodeID, mp)
	if merr != nil {
		return NewStop("H10", seq, "ARCHIVE", "dataset manifest unreadable: %v", merr)
	}
	if stops := mapCampaign(seq, campaignrun.EvaluateArchive(seq, ev)); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindArchiveVerified, seq, ArchiveRecord{ArchiveSHA256: ev.SHA256, Size: ev.Size, Members: ev.Members}); err != nil {
		return err
	}
	if stops := mapCampaign(seq, campaignrun.EvaluateCleanup(seq, ev, m.CleanupState)); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindCleanupVerified, seq, CleanupRecord{NamespaceGoneSeconds: c.now().Sub(returned).Seconds()}); err != nil {
		return err
	}

	// SCIENTIFIC ADMISSION: the manifest is the verdict's only authority.
	if m.EpisodeID != slot.EpisodeID || m.EpisodeSeed != slot.Seed {
		return NewStop("H04", seq, "ADMISSION", "manifest episode %s seed %d, slot %s seed %d", m.EpisodeID, m.EpisodeSeed, slot.EpisodeID, slot.Seed)
	}
	if m.EpisodeState != "ARCHIVED" || (m.Decision.Disposition != dataset.Trainable && m.Decision.Disposition != dataset.NotTrainable) {
		return NewStop("H10", seq, "ADMISSION", "manifest state %s disposition %s", m.EpisodeState, m.Decision.Disposition)
	}
	sci := make([]string, 0, len(m.Decision.Reasons))
	for _, r := range m.Decision.Reasons {
		sci = append(sci, string(r))
		// A4 spec 6.5.1 (A7-F8): a truth leak refuses whatever the disposition.
		if r == dataset.ReasonHiddenTruthLeak {
			return NewStop("F04", seq, "ADMISSION", "manifest lists %s (disposition %s): evaluator truth reached the BrainView", r, m.Decision.Disposition)
		}
	}
	// A4 spec 6.5.2: TRAINABLE with reasons is self-contradictory.
	if m.Decision.Disposition == dataset.Trainable && len(m.Decision.Reasons) > 0 {
		return NewStop("H16", seq, "ADMISSION", "TRAINABLE manifest lists reasons %v", sci)
	}
	if err := c.record(KindAdmission, seq, AdmissionRecord{ManifestSHA256: manifestSHA, Disposition: string(m.Decision.Disposition), Reasons: sci}); err != nil {
		return err
	}

	// EVALUATOR TRUTH (evaluator-private; the ledger keeps its digest only).
	truth, truthSHA, err := c.Evidence.ExperimentTruth(plan.ExperimentTruthRoot, slot.EpisodeID)
	if err != nil {
		return NewStop("F02", seq, "TRUTH", "experiment truth missing or invalid: %v", err)
	}
	remediationMode := ""
	if c.Cfg.D9 != nil {
		remediationMode = c.Cfg.D9.FactoryAutoRemediation
	}
	if stops := EvaluateTruthWithRemediation(seq, slot, paramsSHA, a.CampaignID, remediationMode, truth); len(stops) > 0 {
		return fired(stops)
	}
	receiptB := ""
	if gateAB != nil {
		receiptB = gateAB.ReceiptSHA256
	}
	if stops := evaluateCompoundTruth(seq, slot, receiptB, truth); len(stops) > 0 {
		return fired(stops)
	}
	if err := c.record(KindTruthRecorded, seq, TruthRecord{ExperimentTruthSHA256: truthSHA, InjectionRecorded: truth.InjectionTime != nil,
		RecoveryVerified: truth.RecoveryComplete != nil}); err != nil {
		return err
	}

	// DQ.
	side, sideSHA, err := c.Evidence.Sidecar(plan.DQSidecarRoot, slot.EpisodeID)
	if err != nil {
		return NewStop("H13", seq, "DQ", "DQ sidecar missing or invalid: %v", err)
	}
	rec, _ := c.st.Authorization(seq)
	metrics, stops := EvaluateDQ(DQInput{Sequence: seq, Slot: slot, Sealed: c.Cfg.Sealed, Runtime: c.Cfg.Runtime,
		QualificationMode: factory.QualificationMode(rec.QualificationMode), Sidecar: side, ManifestSHA256: manifestSHA, Disposition: string(m.Decision.Disposition),
		RequireReferenceSet: c.d9()})
	if len(stops) > 0 {
		return fired(stops)
	}
	fit := make([]string, 0, len(side.FitnessReasons))
	for _, r := range side.FitnessReasons {
		fit = append(fit, string(r))
	}
	dq := DQRecord{SidecarSHA256: sideSHA, Fitness: string(side.DatasetFitness), Reasons: fit, Telemetry: metrics}
	if cf := side.ControlledFaultLoad; cf != nil {
		dq.ControlledFaultLoadQualified = string(cf.Verdict)
	}
	if err := c.record(KindDQVerified, seq, dq); err != nil {
		return err
	}
	// D9 E3: the external DQ + eligibility verdict over the sealed stage
	// decides eligibility; the internal disposition is recorded only.
	decision := string(m.Decision.Disposition)
	if c.d9() {
		ext, err := c.externalAdmission(ctx, seq, slot, plan, decision)
		if err != nil {
			return err
		}
		decision = ext
	}

	// POSTFLIGHT.
	post := c.Observer.Observe(ctx, canary.PhasePostflight, campaignrun.FloorsPreflight, true)
	if stops := EvaluateObservation(a, c.Cfg.Canary, lim, post, c.st.Init.ProtectedRoots, seq, campaignrun.FloorsPreflight); len(stops) > 0 || len(post.Canary.Worlds) > 0 {
		if len(stops) == 0 {
			stops = []Stop{NewStop("H09", seq, "POSTFLIGHT", "worlds %v present at postflight", post.Canary.Worlds)}
		}

		return fired(stops)
	}
	if err := c.record(KindPostflightOK, seq, observationRecord(post)); err != nil {
		return err
	}

	// ACCEPT: classify, close, then the rolling stop rules (which only stop).
	class, stops := ClassifyOutcome(a, seq, decision, string(side.DatasetFitness), fit, sci)
	if len(stops) > 0 {
		return fired(stops)
	}
	// Q01: a gated episode is REVIEW until quiescence tolerances are
	// pre-registered and met; it is closed REVIEW_CONTINUE (never INCLUDE)
	// and the production stops for a human.
	var q01 *Stop
	if g := c.st.Gen(seq); c.d9() && g.GateAStarted && g.IsCompound() && c.Cfg.D9.CompoundQuiescence != nil {
		// C14-COMPOUND: the pre-registered q01c contract judges the sealed
		// compound episode stage (q01 never judges a compound slot).
		if err := c.evaluateCompoundQ01(seq, slot, plan); err != nil {
			return err
		}
	} else if g := c.st.Gen(seq); c.d9() && g.GateAStarted && !g.IsCompound() && c.Cfg.D9.QuiescenceTolerances != nil {
		// C10: the pre-registered Q01 contract judges the sealed episode
		// stage; its record replaces the Gate-A placeholder.
		if err := c.evaluateQ01(seq, slot, plan); err != nil {
			return err
		}
	}
	if g := c.st.Gen(seq); c.d9() && g.GateAStarted && (g.Quiescence == nil || !g.Quiescence.Established) {
		reasons := []string{"no quiescence record"}
		if g.Quiescence != nil {
			reasons = g.Quiescence.Reasons
		}
		s := NewStop("Q01", seq, "SLOT_ACCEPT", "gated episode is REVIEW, never INCLUDE: %v", reasons)
		q01 = &s
		if class == ClassInclude {
			class = ClassReviewContinue
		}
	}
	// A7-P2-F2: and once more right before the slot is closed ACCEPTED.
	if bs := c.d9BudgetStops(seq, "SLOT_ACCEPT"); len(bs) > 0 {
		return fired(bs)
	}
	// C11 LOCAL-RESEARCH-1: a slot every canonical gate closed INCLUDE is
	// closed REVIEW_CONTINUE with LocalResearchWithheld; local research never
	// records a canonical INCLUDE.
	var local []string
	if c.d9() && c.Cfg.D9.LocalResearch != nil && class == ClassInclude {
		class, local = ClassReviewContinue, []string{LocalResearchWithheld}
	}
	closing := base
	closing.Outcome, closing.OutcomeClass, closing.Disposition, closing.Fitness = OutcomeAccepted, class, decision, string(side.DatasetFitness)
	closing.Reasons = append(append(append([]string{}, fit...), sci...), local...)
	closing.LocalResearchWithheld = len(local) > 0
	if err := c.closeSlot(seq, closing, true); err != nil {
		return err
	}
	if q01 != nil {
		return errPatternStop{fired([]Stop{*q01})}
	}
	if stops := EvaluatePatterns(a, c.st.Rows); len(stops) > 0 {
		// The slot is already closed ACCEPTED; the pattern only stops.
		return errPatternStop{fired(stops)}
	}

	return nil
}

// errPatternStop marks a stop raised after the slot closed.
type errPatternStop struct{ error }

func (e errPatternStop) Unwrap() error { return e.error }

func mapCampaign(seq int64, in []campaignrun.Stop) []Stop {
	var out []Stop
	for _, s := range in {
		id := RuleID(s.Rule)
		if !Known(id) {
			id = "H24"
		}
		out = append(out, NewStop(id, seq, s.Phase, "%s", s.Detail))
	}

	return out
}

// Resume records a human resolution of the open non-ABORT, non-terminal
// stop. The latch must already be renamed and the STOP request removed.
func (c *Controller) Resume(resolutionPath, resolutionSHA256, resolvedBy string) error {
	if err := c.checkPaths(); err != nil {
		return err
	}
	if _, err := os.Stat(c.LatchPath()); err == nil {
		return fmt.Errorf("%w: rename the STOP latch (human review) before recording the resolution", ErrStopped)
	}
	if _, err := os.Stat(c.StopRequestPath()); err == nil {
		return fmt.Errorf("%w: rename the STOP request before resuming", ErrStopped)
	}
	// A7-F12: the resolution is a ledger write; it takes the single-writer
	// run lock like Run, so it can never race a live controller.
	alive := c.Cfg.Alive
	if alive == nil {
		alive = ProcessAlive
	}
	lock, err := AcquireLock(c.lockPath(), campaignrun.LockInfo{PID: c.Cfg.PID, BootID: BootID(), Host: c.Cfg.Host, Acquired: c.now(), Mode: c.Cfg.Mode}, alive)
	if err != nil {
		return fmt.Errorf("%w: resume needs the run lock: %v", ErrStopped, err)
	}
	defer func() { _ = lock.Release() }()
	l, err := OpenLedger(c.ledgerDir(), c.Cfg.Mode)
	if err != nil {
		return err
	}
	if err := VerifyAnchors(c.Cfg.Root, l); err != nil {
		return fmt.Errorf("%w: %v", ErrStopped, err)
	}
	st, err := DeriveState(l.Entries())
	if err != nil {
		return err
	}
	if st.Aborted || st.Terminated {
		return fmt.Errorf("%w: the production is ABORTED or ended; it never resumes under this authority", ErrStopped)
	}
	if st.Unresolved == nil {
		return fmt.Errorf("%w: no unresolved stop to resolve", ErrStopped)
	}
	// The same verification ledger replay applies to the recorded RESUME.
	r, err := VerifyResolution(resolutionPath, resolutionSHA256, st.Unresolved.Rule, resolvedBy, st.Unresolved, st.UnresolvedLedgerSeq, c.Cfg.Sealed.Authority.CampaignID)
	if err != nil {
		return fmt.Errorf("%w: resolution does not resolve the open stop %v: %v", ErrStopped, st.Unresolved, err)
	}
	c.ledger, c.st = l, st
	if c.ledger.Segment() == 0 {
		return fmt.Errorf("%w: empty ledger", ErrStopped)
	}

	return c.record(KindResume, st.NextSequence(), ResumeRecord{ResolvedRule: r.ResolvedRule, ResolutionPath: resolutionPath, ResolutionSHA256: resolutionSHA256, ResolvedBy: resolvedBy})
}

// Status is the ledger-derived production state, read-only.
func Status(root, mode string) (*State, *Ledger, error) {
	l, err := OpenLedger(filepath.Join(root, "ledger"), mode)
	if err != nil {
		return nil, nil, err
	}
	if err := VerifyAnchors(root, l); err != nil {
		return nil, l, err
	}
	st, err := DeriveState(l.Entries())

	return st, l, err
}

// afterStopCleanup verifies the teardown of an episode stopped by stops. A
// verified teardown keeps stops; an unverified one makes the cleanup stop
// (H08/H09, PAUSE or worse) the slot's recorded stop, naming the stop that
// interrupted the episode (A5 STOP-CLEANUP-SPEC section 6, A7-P2-F1).
func (c *Controller) afterStopCleanup(ctx context.Context, seq int64, lim canary.Limits, returned time.Time, stops []Stop) []Stop {
	cs := c.verifyCleanup(ctx, seq, lim, returned)
	if len(cs) == 0 {
		return stops
	}
	cause := Worst(stops)
	for i := range cs {
		cs[i].Detail = fmt.Sprintf("%s (episode stopped by %s: %s)", cs[i].Detail, cause.Rule, cause.Detail)
	}
	// A7-P3-F1: a cleanup failure never downgrades the stop. An interrupting
	// stop of a more severe class (ABORT, REVIEW) is kept and recorded with
	// the cleanup stops; Worst() keeps its class. At equal class the cleanup
	// stop is the recorded one (Worst's rule-id tie-break would otherwise
	// hide it behind the interrupting PAUSE, A7 E5h/E4e); its detail names
	// the interrupting stop.
	if classRank[cause.Class] < classRank[Worst(cs).Class] {
		return append(append([]Stop{}, stops...), cs...)
	}

	return cs
}

// verifyCleanup waits, under the observation rules, until the stopped
// episode's worlds are gone (D9). It returns nil once cleanup is verified;
// a stuck world is H09 after the cleanup grace (canary rule), and any
// cleanup that cannot be verified (observation failure, cancellation) is
// H08/H09 alongside the observation stop. All are PAUSE or worse.
func (c *Controller) verifyCleanup(ctx context.Context, seq int64, lim canary.Limits, returned time.Time) []Stop {
	a := c.Cfg.Sealed.Authority
	for {
		o := c.Observer.Observe(ctx, canary.PhasePostflight, "", false)
		r := returned
		o.Canary.EpisodeReturned = &r
		if stops := EvaluateObservation(a, c.Cfg.Canary, lim, o, nil, seq, ""); len(stops) > 0 {
			for _, s := range stops {
				if s.Rule == "H08" || s.Rule == "H09" {
					return stops
				}
			}

			return append(stops, NewStop("H08", seq, "CLEANUP", "cleanup of the stopped episode could not be verified: %s", Worst(stops).Detail))
		}
		if len(o.Canary.Worlds) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return []Stop{NewStop("H09", seq, "CLEANUP", "cleanup of the stopped episode not verified before cancellation: worlds %v", o.Canary.Worlds)}
		case <-c.after(lim.PollInterval):
		}
	}
}

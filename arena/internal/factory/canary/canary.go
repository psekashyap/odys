// Package canary is the Factory-v4 canary safety controller.
//
// The Day-6 campaign watchdog is stopped and is not reused: a Factory-v4
// canary runs only under this controller, which drives a run plan's
// candidates strictly sequentially -- at most one live arena world at any
// instant -- and stops before the next candidate on the first violation.
// A violation also writes a STOP latch; while it exists the controller
// refuses to start, so a failure is never silently retried.
//
// It detects, at minimum:
//
//	UNEXPECTED_CONCURRENT_WORLDS  more arena worlds than the phase allows
//	STUCK_NAMESPACE_CLEANUP       a world still present (or terminating)
//	                              past the cleanup grace after its episode
//	ARCHIVE_FINALIZATION_FAILED   no complete, digested episode archive
//	SIDECAR_PRODUCTION_FAILED     no valid Factory-v4 DQ sidecar
//	SCIENTIFIC_VERDICT_REWRITTEN  the sidecar's verdict is not the manifest's
//	AUTHORITY_MISMATCH            source/binary/image differs from the
//	                              sealed canary authority
//	FROZEN_DATASET_MUTATION       a frozen dataset's digests changed
//	RUNAWAY_EPISODE               an episode exceeded its wall-clock limit
//	OLD_CAMPAIGN_NOT_PAUSED       the Day-6 campaign is not paused, or its
//	                              supervisor runs
//	OBSERVATION_FAILED            the controller could not observe; it
//	                              fails closed rather than assume safety
//
// Evaluate is pure; the Controller only gathers observations through a
// Probe and runs episodes through a Runner, so every rule is testable
// without a cluster.
package canary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Schema names the controller's ledger records and run plans.
const (
	LedgerSchema  = "arena.factory.canary-ledger.v1"
	RunPlanSchema = "arena.factory.canary-run-plan.v1"
)

// Violation codes.
const (
	ViolationConcurrentWorlds     = "UNEXPECTED_CONCURRENT_WORLDS"
	ViolationStuckCleanup         = "STUCK_NAMESPACE_CLEANUP"
	ViolationArchiveFinalization  = "ARCHIVE_FINALIZATION_FAILED"
	ViolationSidecarProduction    = "SIDECAR_PRODUCTION_FAILED"
	ViolationVerdictRewritten     = "SCIENTIFIC_VERDICT_REWRITTEN"
	ViolationAuthorityMismatch    = "AUTHORITY_MISMATCH"
	ViolationFrozenDatasetMutated = "FROZEN_DATASET_MUTATION"
	ViolationRunawayEpisode       = "RUNAWAY_EPISODE"
	ViolationOldCampaignActive    = "OLD_CAMPAIGN_NOT_PAUSED"
	ViolationObservationFailed    = "OBSERVATION_FAILED"
	ViolationEpisodeFailed        = "EPISODE_RUNNER_FAILED"
)

// Phases of the controller. A world may exist only while an episode runs.
const (
	PhasePreflight  = "PREFLIGHT"
	PhaseEpisode    = "EPISODE_RUNNING"
	PhasePostflight = "POSTFLIGHT"
)

// ErrStopped reports that the controller stopped on a violation, or
// refused to start because the STOP latch exists.
var ErrStopped = errors.New("canary: stopped by the safety controller")

// Authority is the sealed identity a canary may run under.
type Authority struct {
	SourceManifestSHA256 string `json:"source_manifest_sha256"`
	ArenaGateSHA256      string `json:"arena_gate_sha256"`
	ArenaCtlSHA256       string `json:"arena_ctl_sha256"`
	RuntimeImageID       string `json:"runtime_image_id"`
	// FrozenDatasets maps a frozen dataset name to the expected SHA-256 of
	// each of its files (relative path -> digest).
	FrozenDatasets map[string]map[string]string `json:"frozen_datasets"`
}

// Limits are the controller's bounds.
type Limits struct {
	// MaxConcurrentWorlds is the most arena worlds allowed while an
	// episode runs (1); none are allowed outside an episode.
	MaxConcurrentWorlds int `json:"max_concurrent_worlds"`
	// MaxEpisodeDuration bounds one episode's wall clock; the controller
	// cancels the episode and stops beyond it.
	MaxEpisodeDuration time.Duration `json:"max_episode_duration"`
	// CleanupGrace bounds how long the world may take to disappear after
	// its episode returned.
	CleanupGrace time.Duration `json:"cleanup_grace"`
	// PollInterval spaces observations while an episode runs and while
	// cleanup is awaited.
	PollInterval time.Duration `json:"poll_interval"`
}

// DefaultLimits: one world; the 45-minute Day-6 episode gate plus margin;
// ten minutes for namespace deletion; observation every 15 s.
func DefaultLimits() Limits {
	return Limits{MaxConcurrentWorlds: 1, MaxEpisodeDuration: 60 * time.Minute, CleanupGrace: 10 * time.Minute, PollInterval: 15 * time.Second}
}

// Observation is one look at everything the rules read. Pointer fields
// are nil when not observed in this phase; an observation the probe could
// not make is recorded in Errors and fails closed.
type Observation struct {
	At    time.Time `json:"at"`
	Phase string    `json:"phase"`
	// Worlds are the arena world namespaces present; Terminating those
	// among them being deleted.
	Worlds      []string `json:"worlds"`
	Terminating []string `json:"terminating"`

	SourceManifestSHA256 string                       `json:"source_manifest_sha256"`
	ArenaGateSHA256      string                       `json:"arena_gate_sha256"`
	ArenaCtlSHA256       string                       `json:"arena_ctl_sha256"`
	RuntimeImageID       string                       `json:"runtime_image_id"`
	FrozenDatasets       map[string]map[string]string `json:"frozen_datasets"`

	OldCampaignPaused     bool `json:"old_campaign_paused"`
	OldSupervisorRunning  bool `json:"old_supervisor_running"`
	OtherArenaGateRunning bool `json:"other_arena_gate_running"`

	// EpisodeStarted is set while an episode runs.
	EpisodeStarted *time.Time `json:"episode_started,omitempty"`
	// EpisodeReturned is when the runner returned (postflight).
	EpisodeReturned *time.Time `json:"episode_returned,omitempty"`

	// Postflight evidence of the finished episode.
	Evidence *EpisodeEvidence `json:"evidence,omitempty"`

	Errors []string `json:"errors,omitempty"`
}

// EpisodeEvidence is what a finished episode left behind.
type EpisodeEvidence struct {
	EpisodeID         string `json:"episode_id"`
	ManifestRead      bool   `json:"manifest_read"`
	ManifestError     string `json:"manifest_error,omitempty"`
	ArchiveComplete   bool   `json:"archive_complete"`
	ArchiveSHA256     string `json:"archive_sha256"`
	ManifestVerdict   string `json:"manifest_verdict"`
	SidecarValid      bool   `json:"sidecar_valid"`
	SidecarError      string `json:"sidecar_error,omitempty"`
	SidecarVerdict    string `json:"sidecar_verdict"`
	SidecarManifestOK bool   `json:"sidecar_manifest_sha256_matches"`
}

// Violation is one broken rule.
type Violation struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func equalDigests(want, got map[string]map[string]string) []string {
	var diffs []string
	for name, files := range want {
		obs := got[name]
		for path, digest := range files {
			if obs[path] != digest {
				diffs = append(diffs, fmt.Sprintf("%s/%s: %q != sealed %q", name, path, obs[path], digest))
			}
		}
		for path := range obs {
			if _, ok := files[path]; !ok {
				diffs = append(diffs, fmt.Sprintf("%s/%s: unexpected file", name, path))
			}
		}
	}
	sort.Strings(diffs)

	return diffs
}

// Evaluate applies every rule to one observation. It is pure.
func Evaluate(a Authority, l Limits, o Observation) []Violation {
	var out []Violation
	add := func(code, format string, args ...any) {
		out = append(out, Violation{Code: code, Detail: fmt.Sprintf(format, args...)})
	}
	for _, e := range o.Errors {
		add(ViolationObservationFailed, "%s", e)
	}

	// Authority and frozen state: every phase.
	if o.SourceManifestSHA256 != a.SourceManifestSHA256 || o.ArenaGateSHA256 != a.ArenaGateSHA256 ||
		o.ArenaCtlSHA256 != a.ArenaCtlSHA256 || o.RuntimeImageID != a.RuntimeImageID || a.RuntimeImageID == "" {
		add(ViolationAuthorityMismatch, "source %s gate %s ctl %s image %s; sealed source %s gate %s ctl %s image %s",
			o.SourceManifestSHA256, o.ArenaGateSHA256, o.ArenaCtlSHA256, o.RuntimeImageID,
			a.SourceManifestSHA256, a.ArenaGateSHA256, a.ArenaCtlSHA256, a.RuntimeImageID)
	}
	if len(a.FrozenDatasets) == 0 {
		add(ViolationFrozenDatasetMutated, "the authority seals no frozen dataset")
	}
	for _, d := range equalDigests(a.FrozenDatasets, o.FrozenDatasets) {
		add(ViolationFrozenDatasetMutated, "%s", d)
	}
	if !o.OldCampaignPaused || o.OldSupervisorRunning {
		add(ViolationOldCampaignActive, "paused=%t supervisor_running=%t", o.OldCampaignPaused, o.OldSupervisorRunning)
	}

	// Worlds.
	allowed := 0
	if o.Phase == PhaseEpisode {
		allowed = l.MaxConcurrentWorlds
	}
	switch o.Phase {
	case PhasePreflight:
		if len(o.Worlds) > 0 {
			add(ViolationConcurrentWorlds, "%d arena world(s) exist before the episode: %v", len(o.Worlds), o.Worlds)
		}
		if o.OtherArenaGateRunning {
			add(ViolationConcurrentWorlds, "another arena-gate run is already running")
		}
	case PhaseEpisode:
		if len(o.Worlds) > allowed {
			add(ViolationConcurrentWorlds, "%d arena worlds while one episode runs (max %d): %v", len(o.Worlds), allowed, o.Worlds)
		}
		if o.EpisodeStarted != nil && o.At.Sub(*o.EpisodeStarted) > l.MaxEpisodeDuration {
			add(ViolationRunawayEpisode, "episode running %s > %s", o.At.Sub(*o.EpisodeStarted).Round(time.Second), l.MaxEpisodeDuration)
		}
	case PhasePostflight:
		if o.EpisodeReturned != nil && len(o.Worlds) > 0 && o.At.Sub(*o.EpisodeReturned) > l.CleanupGrace {
			add(ViolationStuckCleanup, "%d world(s) present %s after the episode (terminating %v): %v",
				len(o.Worlds), o.At.Sub(*o.EpisodeReturned).Round(time.Second), o.Terminating, o.Worlds)
		}
		if len(o.Worlds) > l.MaxConcurrentWorlds {
			add(ViolationConcurrentWorlds, "%d arena worlds after one episode: %v", len(o.Worlds), o.Worlds)
		}
		if ev := o.Evidence; ev != nil {
			if !ev.ManifestRead || !ev.ArchiveComplete || ev.ArchiveSHA256 == "" {
				add(ViolationArchiveFinalization, "episode %s: manifest_read=%t archive_complete=%t archive_sha256=%q %s",
					ev.EpisodeID, ev.ManifestRead, ev.ArchiveComplete, ev.ArchiveSHA256, ev.ManifestError)
			}
			if !ev.SidecarValid {
				add(ViolationSidecarProduction, "episode %s: %s", ev.EpisodeID, ev.SidecarError)
			} else if ev.ManifestRead && (ev.SidecarVerdict != ev.ManifestVerdict || !ev.SidecarManifestOK) {
				add(ViolationVerdictRewritten, "episode %s: sidecar verdict %q, manifest %q, manifest digest match %t",
					ev.EpisodeID, ev.SidecarVerdict, ev.ManifestVerdict, ev.SidecarManifestOK)
			}
		}
	default:
		add(ViolationObservationFailed, "unknown phase %q", o.Phase)
	}

	return out
}

// Candidate is one planned canary episode.
type Candidate struct {
	ID          string `json:"candidate_id"`
	EpisodeID   string `json:"episode_id"`
	Regime      string `json:"regime"`
	Seed        int64  `json:"seed"`
	LoadProfile string `json:"load_profile"`
	// Scenario is the Gate-B catalogue scenario (E1: healthy).
	Scenario string `json:"scenario"`
	// TargetsPath is the candidate's live episode configuration
	// (ARENA_QUALIFY_TARGETS), ContextPath its Factory-v4 campaign context
	// (ARENA_FACTORY_V4_CONTEXT), RunDir its evidence directory.
	TargetsPath string `json:"targets_path"`
	ContextPath string `json:"context_path"`
	RunDir      string `json:"run_dir"`
}

// RunPlan is the ordered candidate list.
type RunPlan struct {
	Schema     string      `json:"schema"`
	Candidates []Candidate `json:"candidates"`
}

// Probe observes the cluster, host and files. It never mutates anything.
type Probe interface {
	Observe(ctx context.Context, phase string, c *Candidate) Observation
}

// Runner runs exactly one episode and returns when it is over (or its
// context is cancelled, which must stop it).
type Runner interface {
	Run(ctx context.Context, c Candidate) error
}

// Controller drives a run plan safely.
type Controller struct {
	Authority Authority
	Limits    Limits
	Probe     Probe
	Runner    Runner
	// LatchPath is the STOP latch; LedgerPath the append-only JSONL ledger.
	LatchPath  string
	LedgerPath string
	Now        func() time.Time
	Sleep      func(context.Context, time.Duration) error
}

// Result summarizes a run.
type Result struct {
	Completed  []string    `json:"completed"`
	StoppedAt  string      `json:"stopped_at,omitempty"`
	Violations []Violation `json:"violations,omitempty"`
}

func (c *Controller) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now().UTC()
}

func (c *Controller) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Controller) record(kind string, v any) error {
	f, err := os.OpenFile(c.LedgerPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := json.Marshal(map[string]any{"schema": LedgerSchema, "at": c.now(), "kind": kind, "record": v})
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))

	return err
}

// latch writes the STOP latch exclusively; an existing latch is kept.
func (c *Controller) latch(candidate string, vs []Violation) {
	raw, _ := json.MarshalIndent(map[string]any{"schema": LedgerSchema, "at": c.now(), "candidate": candidate, "violations": vs}, "", "  ")
	if f, err := os.OpenFile(c.LatchPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444); err == nil {
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Close()
	}
}

// stop records and latches the violations and returns ErrStopped.
func (c *Controller) stop(res *Result, candidate string, vs []Violation) (Result, error) {
	res.StoppedAt = candidate
	res.Violations = vs
	_ = c.record("STOP", map[string]any{"candidate": candidate, "violations": vs})
	c.latch(candidate, vs)

	return *res, fmt.Errorf("%w at %s: %v", ErrStopped, candidate, vs)
}

func (c *Controller) check(phase string, cand *Candidate, extra func(*Observation)) (Observation, []Violation) {
	o := c.Probe.Observe(context.Background(), phase, cand)
	if extra != nil {
		extra(&o)
	}
	vs := Evaluate(c.Authority, c.Limits, o)
	_ = c.record("OBSERVATION", map[string]any{"observation": o, "violations": vs})

	return o, vs
}

// Run drives the plan: for each candidate in order, a preflight with no
// world present, the episode under continuous observation, and a
// postflight that waits for the world to disappear and verifies the
// archive and sidecar. The first violation cancels the running episode,
// writes the STOP latch and returns ErrStopped before the next candidate.
func (c *Controller) Run(ctx context.Context, plan RunPlan) (Result, error) {
	res := Result{Completed: []string{}}
	if plan.Schema != RunPlanSchema || len(plan.Candidates) == 0 {
		return res, fmt.Errorf("canary: run plan schema %q with %d candidates", plan.Schema, len(plan.Candidates))
	}
	if c.LatchPath == "" || c.LedgerPath == "" || !filepath.IsAbs(c.LatchPath) || !filepath.IsAbs(c.LedgerPath) {
		return res, errors.New("canary: absolute latch and ledger paths are required")
	}
	if c.Limits.MaxConcurrentWorlds != 1 {
		return res, fmt.Errorf("canary: a canary runs at most one live world, not %d", c.Limits.MaxConcurrentWorlds)
	}
	if _, err := os.Stat(c.LatchPath); err == nil {
		return res, fmt.Errorf("%w: STOP latch %s exists; a human must review and remove it", ErrStopped, c.LatchPath)
	}
	seen := map[string]bool{}
	for _, cand := range plan.Candidates {
		if cand.ID == "" || cand.EpisodeID == "" || seen[cand.EpisodeID] {
			return res, fmt.Errorf("canary: candidate %+v has no identity or repeats an episode", cand)
		}
		seen[cand.EpisodeID] = true
	}

	for i := range plan.Candidates {
		cand := plan.Candidates[i]
		if err := ctx.Err(); err != nil {
			return c.stop(&res, cand.ID, []Violation{{Code: ViolationObservationFailed, Detail: "controller cancelled: " + err.Error()}})
		}

		if _, vs := c.check(PhasePreflight, &cand, nil); len(vs) > 0 {
			return c.stop(&res, cand.ID, vs)
		}

		// Episode under observation.
		started := c.now()
		episodeCtx, cancel := context.WithTimeout(ctx, c.Limits.MaxEpisodeDuration)
		done := make(chan error, 1)
		go func() { done <- c.Runner.Run(episodeCtx, cand) }()
		var runErr error
		var watchViolations []Violation
	watch:
		for {
			if _, vs := c.check(PhaseEpisode, &cand, func(o *Observation) { s := started; o.EpisodeStarted = &s }); len(vs) > 0 {
				watchViolations = vs
				cancel()
				runErr = <-done

				break
			}
			timer := time.NewTimer(c.Limits.PollInterval)
			select {
			case runErr = <-done:
				timer.Stop()

				break watch
			case <-episodeCtx.Done():
				timer.Stop()
				// The runner must stop when its context ends.
				runErr = <-done
				detail := fmt.Sprintf("episode exceeded %s and was cancelled", c.Limits.MaxEpisodeDuration)
				code := ViolationRunawayEpisode
				if ctx.Err() != nil {
					code, detail = ViolationObservationFailed, "controller cancelled during the episode: "+ctx.Err().Error()
				}
				watchViolations = []Violation{{Code: code, Detail: detail}}

				break watch
			case <-timer.C:
			}
		}
		cancel()
		returned := c.now()
		if len(watchViolations) > 0 {
			return c.stop(&res, cand.ID, watchViolations)
		}
		if runErr != nil {
			// The scientific outcome is the manifest's; a runner error is
			// still a stop -- the canary must be reviewed, not retried.
			_ = c.record("RUNNER_ERROR", map[string]any{"candidate": cand.ID, "error": runErr.Error()})
		}

		// Postflight: wait for the world to go, then verify the evidence.
		var post []Violation
		for {
			o, vs := c.check(PhasePostflight, &cand, func(o *Observation) { r := returned; o.EpisodeReturned = &r })
			post = vs
			if len(vs) > 0 || len(o.Worlds) == 0 {
				break
			}
			if err := c.sleep(ctx, c.Limits.PollInterval); err != nil {
				post = []Violation{{Code: ViolationObservationFailed, Detail: "controller cancelled during cleanup: " + err.Error()}}

				break
			}
		}
		if runErr != nil {
			post = append(post, Violation{Code: ViolationEpisodeFailed, Detail: runErr.Error()})
		}
		if len(post) > 0 {
			return c.stop(&res, cand.ID, post)
		}
		res.Completed = append(res.Completed, cand.ID)
		_ = c.record("CANDIDATE_COMPLETE", map[string]any{"candidate": cand.ID, "episode_id": cand.EpisodeID})
	}

	return res, nil
}

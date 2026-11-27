package qualsup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// CaseRunner runs one case process (`d9-gatea` / `d9-run` of the measured
// arena-factory-production) to completion or until ctx ends (then the
// process is interrupted and unwinds through its own teardown).
type CaseRunner interface {
	Run(ctx context.Context, c Case, log io.Writer) (exit int, err error)
}

// Observer is the read-only host/cluster observation between cases.
type Observer interface {
	Observe(ctx context.Context) campaignrun.Observation
}

// Recoverer runs the one destructive recovery action: the pinned
// `arena-ctl destroy <namespace>` for exactly one case-attributed namespace.
type Recoverer interface {
	Destroy(ctx context.Context, namespace string, log io.Writer) error
}

// Custodian uploads one sealed tree and reads it back independently.
type Custodian interface {
	Upload(ctx context.Context, dir, manifestSHA256, prefix string) custody.UploadVerdict
}

// Supervisor runs a manifest's cases.
type Supervisor struct {
	M           Manifest
	ManifestSHA string
	Ledger      *Ledger
	Runner      CaseRunner
	Inspector   Inspector
	Observer    Observer
	Forensics   Forensics
	Recoverer   Recoverer
	Custodian   Custodian
	Now         func() time.Time
	// Sleep waits (nil: a real timer bounded by ctx).
	Sleep func(ctx context.Context, d time.Duration) error
	Out   io.Writer
}

// ErrBusy reports that a case process is still running (another arena
// controller is present): nothing is started and nothing is recorded.
var ErrBusy = errors.New("qualsup: a case process is still running")

// ErrHalted reports a campaign that halted earlier; it stays halted (a new,
// reviewed manifest version is the only way on).
var ErrHalted = errors.New("qualsup: campaign halted")

func (s *Supervisor) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}

	return time.Now().UTC()
}

func (s *Supervisor) sleep(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (s *Supervisor) logf(format string, args ...any) {
	if s.Out != nil {
		fmt.Fprintf(s.Out, format+"\n", args...)
	}
}

func (s *Supervisor) record(kind, caseID string, data any) error {
	_, err := s.Ledger.Append(s.now(), kind, caseID, data)

	return err
}

func (s *Supervisor) halt(reason, caseID string) error {
	s.logf("HALT %s %s", caseID, reason)
	if err := s.record(KindHalt, caseID, HaltRecord{Reason: reason, CaseID: caseID}); err != nil {
		return err
	}

	return fmt.Errorf("%w: %s", ErrHalted, reason)
}

// Health is one environment check between cases.
type Health struct {
	OK             bool              `json:"ok"`
	Problems       []string          `json:"problems,omitempty"`
	Worlds         []string          `json:"worlds,omitempty"`
	Controllers    []string          `json:"other_controllers,omitempty"`
	ClusterUID     string            `json:"cluster_uid"`
	DiskFreeGiB    float64           `json:"disk_free_gib"`
	ProtectedRoots map[string]string `json:"protected_roots,omitempty"`
	HostErrors     []string          `json:"host_errors,omitempty"`
	// ArenaGateRunning: another arena-gate process is running (an orphan of
	// an interrupted case keeps its world in use).
	ArenaGateRunning bool `json:"arena_gate_running"`
}

// health evaluates an observation against the manifest; base is the
// campaign-start protected-root digests (nil at the first check).
func (s *Supervisor) health(ctx context.Context, base map[string]string) Health {
	o := s.Observer.Observe(ctx)
	h := Health{Worlds: o.Canary.Worlds, Controllers: o.OtherControllers, ProtectedRoots: o.ProtectedRoots}
	if o.Host != nil {
		h.ClusterUID, h.DiskFreeGiB, h.HostErrors = o.Host.KubeSystemUID, o.Host.DiskFreeGiB, o.Host.Errors
	}
	bad := func(format string, args ...any) { h.Problems = append(h.Problems, fmt.Sprintf(format, args...)) }
	if o.Host == nil {
		bad("no host report")
	}
	if h.ClusterUID != s.M.Cluster.ClusterUID {
		bad("observed cluster UID %q, the manifest names %q", h.ClusterUID, s.M.Cluster.ClusterUID)
	}
	if h.DiskFreeGiB < s.M.Budgets.LiveDiskFloorGiB {
		bad("free disk %.1f GiB below the live floor %.1f GiB", h.DiskFreeGiB, s.M.Budgets.LiveDiskFloorGiB)
	}
	if len(h.Worlds) > 0 {
		bad("world namespaces present: %v", h.Worlds)
	}
	if len(h.Controllers) > 0 {
		bad("other arena controllers running: %v", h.Controllers)
	}
	if len(h.HostErrors) > 0 {
		bad("host probe errors: %v", h.HostErrors)
	}
	// R5-F2: a failed namespace listing (or any observation error) never
	// reads as "no worlds".
	if len(o.Canary.Errors) > 0 {
		bad("observation errors: %v", o.Canary.Errors)
	}
	// R5b / R5-F2 residual: the host probe reports a mutated source tree and
	// other arena processes as observation fields, not as errors.
	if strings.HasPrefix(o.Canary.SourceManifestSHA256, "MUTATED:") {
		bad("the source tree is mutated: %s", o.Canary.SourceManifestSHA256)
	}
	h.ArenaGateRunning = o.Canary.OtherArenaGateRunning
	if o.Canary.OtherArenaGateRunning || o.Canary.OldSupervisorRunning {
		bad("another arena-gate or the old campaign supervisor is running")
	}
	for p, sum := range base {
		if o.ProtectedRoots[p] != sum {
			bad("protected root %s changed (%s -> %s)", p, sum, o.ProtectedRoots[p])
		}
	}
	h.OK = len(h.Problems) == 0

	return h
}

// caseSteps are the post-run steps the ledger already records for a case.
type caseSteps struct {
	started, exited, classified, cleanupDone, custodyDone, sealed, advanced bool
	custodyOK                                                               bool
	exit                                                                    int
	class                                                                   Classification
	cleanup                                                                 CleanupRecord
}

func (s *Supervisor) stepsOf(caseID string) caseSteps {
	var st caseSteps
	for _, e := range s.Ledger.Entries() {
		if e.CaseID != caseID {
			continue
		}
		switch e.Kind {
		case KindCaseStarted:
			st.started = true
		case KindCaseExited:
			st.exited = true
			var r struct {
				Exit int `json:"exit"`
			}
			_ = json.Unmarshal(e.Data, &r)
			st.exit = r.Exit
		case KindCaseClassified:
			st.classified = true
			_ = json.Unmarshal(e.Data, &st.class)
		case KindCleanupChecked:
			var r CleanupRecord
			if json.Unmarshal(e.Data, &r) == nil && r.Final {
				st.cleanupDone, st.cleanup = true, r
			}
		case KindCustody:
			var r CustodyRecord
			_ = json.Unmarshal(e.Data, &r)
			st.custodyDone, st.custodyOK = true, r.OK
		case KindCaseSealed:
			st.sealed = true
		case KindAdvance:
			st.advanced = true
		}
	}

	return st
}

// CleanupRecord is one cleanup verification.
type CleanupRecord struct {
	Clean bool `json:"clean"`
	// Final: the last check of the case (after any recovery).
	Final     bool                `json:"final"`
	Recovered bool                `json:"recovered"`
	Worlds    []string            `json:"worlds,omitempty"`
	Case      []string            `json:"case_namespaces,omitempty"`
	Foreign   []string            `json:"unattributed_worlds,omitempty"`
	Cause     string              `json:"root_cause,omitempty"`
	Why       []string            `json:"why,omitempty"`
	Evidence  []NamespaceEvidence `json:"evidence,omitempty"`
	Faults    []FaultRecord       `json:"faults,omitempty"`
	// ProbeErrors are the host probe's own errors (never "clean").
	ProbeErrors []string `json:"probe_errors,omitempty"`
	Verdict     string   `json:"verdict"`
}

// Cleanup verdicts.
const (
	CleanupVerified   = "CLEANUP_VERIFIED"
	CleanupRecovered  = "CLEANUP_RECOVERED"
	CleanupUnresolved = "FAILED_CLEANUP_UNRESOLVED"
)

// RecoveryRecord is one recovery attempt.
type RecoveryRecord struct {
	Action    string `json:"action"`
	Namespace string `json:"namespace,omitempty"`
	Attempt   int    `json:"attempt"`
	Result    string `json:"result"`
}

// Summary is a run's result.
type Summary struct {
	Cases    map[string]string `json:"cases"`
	Halted   string            `json:"halted,omitempty"`
	Ended    bool              `json:"ended"`
	Deadline time.Time         `json:"deadline"`
}

// Run executes every unconsumed case in manifest order, advancing only
// when it is safe, and halts otherwise. A halted or quarantined campaign
// never runs again.
func (s *Supervisor) Run(ctx context.Context) (Summary, error) {
	sum := Summary{Cases: map[string]string{}}
	p, err := s.Ledger.Replay()
	if err != nil {
		return sum, err
	}
	if p.ManifestSHA256 != "" && p.ManifestSHA256 != s.ManifestSHA {
		return sum, fmt.Errorf("%w: the campaign ledger belongs to manifest %s", ErrManifest, p.ManifestSHA256)
	}
	if p.Halted != nil || p.Quarantined {
		return sum, fmt.Errorf("%w earlier (%+v); a new reviewed manifest version is required", ErrHalted, p.Halted)
	}
	if p.Ended {
		sum.Ended = true

		return sum, nil
	}
	start := p.Started
	var base map[string]string
	if p.ManifestSHA256 == "" {
		h := s.health(ctx, nil)
		if err := s.record(KindPreflight, "", h); err != nil {
			return sum, err
		}
		if !h.OK {
			return sum, fmt.Errorf("qualsup: campaign preflight refused: %s", strings.Join(h.Problems, "; "))
		}
		start = s.now()
		if err := s.record(KindCampaignStarted, "", map[string]any{"manifest_sha256": s.ManifestSHA, "deadline": s.M.Deadline(start),
			"protected_roots": h.ProtectedRoots}); err != nil {
			return sum, err
		}
		base = h.ProtectedRoots
	} else {
		base = s.campaignBase()
	}
	deadline := s.M.Deadline(start)
	sum.Deadline = deadline
	for _, c := range s.M.Cases {
		st := s.stepsOf(c.CaseID)
		if st.advanced {
			sum.Cases[c.CaseID] = st.class.Outcome
			continue
		}
		if !st.started {
			if s.now().Add(time.Duration(s.M.Budgets.CaseMaxSeconds) * time.Second).After(deadline) {
				return sum, s.halt(fmt.Sprintf("BUDGET_EXHAUSTED: case %s cannot finish before the campaign deadline %s", c.CaseID, deadline.Format(time.RFC3339)), c.CaseID)
			}
			if err := ctx.Err(); err != nil {
				return sum, err
			}
			h := s.health(ctx, base)
			if !h.OK {
				if len(h.Controllers) > 0 && len(h.Problems) == 1 {
					return sum, fmt.Errorf("%w: %v", ErrBusy, h.Controllers)
				}
				if err := s.record(KindPreflight, c.CaseID, h); err != nil {
					return sum, err
				}

				return sum, s.halt("ENVIRONMENT_UNSAFE before "+c.CaseID+": "+strings.Join(h.Problems, "; "), c.CaseID)
			}
			if _, err := os.Lstat(c.Root); err == nil {
				return sum, s.halt(fmt.Sprintf("CASE_ROOT_EXISTS: %s exists before the case (a root is never reused)", c.Root), c.CaseID)
			}
			if err := s.record(KindCaseStarted, c.CaseID, map[string]any{"kind": c.Kind, "family": c.Family, "world_group": c.WorldGroup, "root": c.Root,
				"config_sha256": c.Config.SHA256, "authorization_sha256": c.Authorization.SHA256}); err != nil {
				return sum, err
			}
			s.logf("CASE_STARTED %s %s %s", c.CaseID, c.Kind, c.Family)
			exit, runErr := s.runCase(ctx, c)
			msg := ""
			if runErr != nil {
				msg = runErr.Error()
			}
			if err := s.record(KindCaseExited, c.CaseID, map[string]any{"exit": exit, "error": msg}); err != nil {
				return sum, err
			}
			st = s.stepsOf(c.CaseID)
		} else {
			// A started case is never started again (resume after a
			// supervisor restart): its process may still be running.
			// R5c: an orphaned arena-gate of the interrupted case is busy too
			// (its world is still in use: no cleanup recovery under it).
			if h := s.health(ctx, base); len(h.Controllers) > 0 || h.ArenaGateRunning {
				return sum, fmt.Errorf("%w: controllers %v, arena-gate running %t (case %s was started before this supervisor)", ErrBusy, h.Controllers, h.ArenaGateRunning, c.CaseID)
			}
		}
		outcome, err := s.postRun(ctx, c, st, base)
		sum.Cases[c.CaseID] = outcome
		if err != nil {
			if errors.Is(err, ErrHalted) {
				sum.Halted = err.Error()
			}

			return sum, err
		}
	}
	if err := s.record(KindCampaignEnded, "", map[string]any{"cases": sum.Cases}); err != nil {
		return sum, err
	}
	sum.Ended = true

	return sum, nil
}

func (s *Supervisor) campaignBase() map[string]string {
	for _, e := range s.Ledger.Entries() {
		if e.Kind == KindCampaignStarted {
			var r struct {
				Protected map[string]string `json:"protected_roots"`
			}
			_ = json.Unmarshal(e.Data, &r)

			return r.Protected
		}
	}

	return nil
}

func (s *Supervisor) caseDir(c Case) string { return filepath.Join(s.M.CampaignDir, "cases", c.CaseID) }

func (s *Supervisor) runCase(ctx context.Context, c Case) (int, error) {
	if err := os.MkdirAll(s.caseDir(c), 0o700); err != nil {
		return -1, err
	}
	logf, err := os.OpenFile(filepath.Join(s.caseDir(c), "case-process.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return -1, err
	}
	defer logf.Close()
	cctx, cancel := context.WithTimeout(ctx, time.Duration(s.M.Budgets.CaseMaxSeconds)*time.Second)
	defer cancel()

	return s.Runner.Run(cctx, c, logf)
}

// postRun classifies, verifies cleanup (with bounded recovery), preserves
// the evidence (custody completion and the sealed case record) BEFORE any
// halt decision (R5-F4), then applies the halt rules, checks the
// environment and advances. Every step already in the ledger is skipped.
func (s *Supervisor) postRun(ctx context.Context, c Case, st caseSteps, base map[string]string) (string, error) {
	cs, inspErr := s.Inspector.Inspect(c.Root)
	class := st.class
	if !st.classified {
		class = Classify(c.Kind, cs, inspErr)
		if !st.exited {
			class.Reasons = append(class.Reasons, "the supervisor stopped while the case ran (interrupted; the case is consumed and never re-run)")
		}
		// R5-F6: a case process that exited non-zero without consuming a
		// slot is a refused start (an engineering failure), whatever the root
		// says, so repeated refused starts trip the systemic halt.
		if st.exited && st.exit != 0 && !anyConsumed(cs) && rank[class.Outcome] < rank[OutcomeEngineeringFail] {
			class.Outcome = OutcomeEngineeringFail
			class.Reasons = append(class.Reasons, fmt.Sprintf("the case process exited %d without consuming a slot (refused start)", st.exit))
		}
		if err := s.record(KindCaseClassified, c.CaseID, class); err != nil {
			return class.Outcome, err
		}
		s.logf("CASE_CLASSIFIED %s %s %v", c.CaseID, class.Outcome, class.Rules)
	}
	// Cleanup is verified for every outcome, before any halt.
	cl := st.cleanup
	if !st.cleanupDone {
		var err error
		if cl, err = s.cleanup(ctx, c); err != nil {
			return class.Outcome, err
		}
	}
	// Evidence is preserved before any halt decision: a halted campaign
	// never returns to a case.
	custodyOK := st.custodyOK
	if !st.custodyDone && inspErr == nil {
		rec, ok := s.completeCustody(ctx, c, cs)
		if err := s.record(KindCustody, c.CaseID, rec); err != nil {
			return class.Outcome, err
		}
		custodyOK = ok
	} else if !st.custodyDone && inspErr != nil {
		custodyOK = true // no root and nothing recorded: nothing sealed to upload (R5b-N2: a recorded failure stands)
	}
	if !st.sealed {
		seal, err := s.sealCase(c, cs, class, cl)
		if err != nil {
			return class.Outcome, s.halt("CASE_SEAL_FAILED "+c.CaseID+": "+err.Error(), c.CaseID)
		}
		if err := s.record(KindCaseSealed, c.CaseID, map[string]any{"seal_sha256": seal}); err != nil {
			return class.Outcome, err
		}
	}
	if cl.Verdict == CleanupUnresolved {
		if err := s.record(KindQuarantine, c.CaseID, map[string]any{"cluster_uid": s.M.Cluster.ClusterUID, "worlds": cl.Worlds, "cause": cl.Cause,
			"note": "no other environment is proven independent: live execution pauses; offline forensics continue"}); err != nil {
			return class.Outcome, err
		}

		return class.Outcome, s.halt("FAILED_CLEANUP_UNRESOLVED after "+c.CaseID+": "+cl.Cause, c.CaseID)
	}
	if !custodyOK {
		return class.Outcome, s.halt("CUSTODY_FAIL completing custody of "+c.CaseID+" (evidence must be preserved before advancing)", c.CaseID)
	}
	p, err := s.Ledger.Replay()
	if err != nil {
		return class.Outcome, err
	}
	switch {
	case class.Outcome == OutcomeAbort && p.Aborts > s.M.GlobalStop.MaxAborts:
		return class.Outcome, s.halt("ABORT in "+c.CaseID+": "+strings.Join(class.Reasons, "; "), c.CaseID)
	case class.Outcome == OutcomeEnvironmentHazard:
		return class.Outcome, s.halt("ENVIRONMENT_HAZARD in "+c.CaseID+": "+strings.Join(class.Reasons, "; "), c.CaseID)
	case class.Outcome == OutcomeCustodyFail:
		return class.Outcome, s.halt("CUSTODY_FAIL in "+c.CaseID+" (systemic: evidence cannot be preserved)", c.CaseID)
	case class.HumanStop:
		return class.Outcome, s.halt("HUMAN_STOP honoured in "+c.CaseID+" (S01 in a pilot case: the campaign stops for the human)", c.CaseID)
	case p.EngineeringStreak >= s.M.GlobalStop.MaxConsecutiveEngineeringFailures:
		return class.Outcome, s.halt(fmt.Sprintf("SYSTEMIC_ENGINEERING_FAILURE: %d consecutive engineering failures", p.EngineeringStreak), c.CaseID)
	case p.AdmissionStreak >= s.M.GlobalStop.MaxConsecutiveAdmissionRefusals:
		return class.Outcome, s.halt(fmt.Sprintf("SYSTEMIC_ADMISSION_FAILURE: %d consecutive external DQ refusals (scientific collection halts)", p.AdmissionStreak), c.CaseID)
	}
	h := s.health(ctx, base)
	if !h.OK {
		if err := s.record(KindPreflight, c.CaseID, h); err != nil {
			return class.Outcome, err
		}

		return class.Outcome, s.halt("ENVIRONMENT_UNSAFE after "+c.CaseID+": "+strings.Join(h.Problems, "; "), c.CaseID)
	}
	if err := s.record(KindAdvance, c.CaseID, map[string]any{"outcome": class.Outcome, "cleanup": cl.Verdict}); err != nil {
		return class.Outcome, err
	}
	s.logf("ADVANCE %s %s cleanup=%s", c.CaseID, class.Outcome, cl.Verdict)

	return class.Outcome, nil
}

func anyConsumed(cs CaseState) bool {
	for _, s := range cs.Slots {
		if s.Consumed {
			return true
		}
	}

	return false
}

// cleanup verifies that no world is left and runs bounded, allowlisted,
// case-scoped recovery when one is. A world the case's own stages do not
// name is never acted on (it makes the environment unsafe).
func (s *Supervisor) cleanup(ctx context.Context, c Case) (CleanupRecord, error) {
	allowed := map[string]bool{}
	for _, a := range s.M.Recovery.Allowlist {
		allowed[a] = true
	}
	mine := CaseNamespaces(c.Root)
	re := regexp.MustCompile(s.M.Host.WorldNamespaceRE)
	eval := func(final, recovered bool) CleanupRecord {
		o := s.Observer.Observe(ctx)
		r := CleanupRecord{Final: final, Recovered: recovered, Worlds: o.Canary.Worlds, Case: mine, Faults: FaultJournal(c.Root)}
		for _, w := range r.Worlds {
			if !contains(mine, w) || !re.MatchString(w) {
				r.Foreign = append(r.Foreign, w)
			}
		}
		// Forensics for every present world, and an independent re-check
		// of every namespace the case created (the host probe filters by
		// the world regex; the forensics read does not).
		var causes, why []string
		for _, w := range dedupe(sortedCopy(append(append([]string{}, r.Worlds...), mine...))) {
			ev := s.Forensics.Collect(ctx, w)
			cause, w2 := RootCause(ev, nil)
			if cause == CauseClean {
				continue
			}
			r.Evidence = append(r.Evidence, ev)
			causes, why = append(causes, cause), append(why, w2...)
		}
		r.ProbeErrors = o.Canary.Errors
		r.Clean = len(r.Worlds) == 0 && len(r.Evidence) == 0 && len(r.ProbeErrors) == 0
		if len(r.ProbeErrors) > 0 {
			causes, why = append(causes, CauseCollectionFailed), append(why, "host probe errors: "+strings.Join(r.ProbeErrors, "; "))
		}
		// A fault the journal does not record as removed is harmless only
		// when its world namespace is verified absent (in-namespace actuators).
		for _, f := range r.Faults {
			if !f.Removed {
				why = append(why, fmt.Sprintf("journal %s records no removal (world namespace verified absent: %t)", f.Path, r.Clean))
			}
		}
		switch {
		case r.Clean && recovered:
			r.Verdict, r.Cause = CleanupRecovered, CauseClean
		case r.Clean:
			r.Verdict, r.Cause = CleanupVerified, CauseClean
		case len(r.Foreign) > 0:
			r.Verdict, r.Cause = CleanupUnresolved, "UNATTRIBUTED_WORLD"
		default:
			r.Verdict, r.Cause = CleanupUnresolved, strings.Join(dedupe(sortedCopy(causes)), "+")
			if r.Cause == "" {
				r.Cause = CauseUnknown
			}
		}
		r.Why = why

		return r
	}
	r := eval(false, false)
	if r.Clean || len(r.Foreign) > 0 {
		// Clean, or a world this case did not create: never act on it.
		r.Final = true

		return r, s.record(KindCleanupChecked, c.CaseID, r)
	}
	if err := s.record(KindCleanupChecked, c.CaseID, r); err != nil {
		return r, err
	}
	wait := func() (bool, error) {
		end := s.now().Add(time.Duration(s.M.Recovery.WaitSeconds) * time.Second)
		for s.now().Before(end) {
			if err := s.sleep(ctx, time.Duration(s.M.Recovery.PollSeconds)*time.Second); err != nil {
				return false, err
			}
			if o := s.Observer.Observe(ctx); len(o.Canary.Worlds) == 0 && len(o.Canary.Errors) == 0 {
				return true, nil
			}
		}

		return false, nil
	}
	recovered := false
	if allowed[ActionWait] {
		gone, err := wait()
		res := map[bool]string{true: "WORLDS_GONE", false: "WORLDS_STILL_PRESENT"}[gone]
		if rerr := s.record(KindRecoveryAttempt, c.CaseID, RecoveryRecord{Action: ActionWait, Attempt: 1, Result: res}); rerr != nil {
			return r, rerr
		}
		if err != nil {
			return r, err
		}
		recovered = gone
	}
	for attempt := 1; !recovered && allowed[ActionDestroy] && attempt <= s.M.Recovery.MaxDestroyAttempts; attempt++ {
		for _, ns := range s.Observer.Observe(ctx).Canary.Worlds {
			if !contains(mine, ns) || !re.MatchString(ns) {
				continue
			}
			res := "DESTROY_RETURNED"
			logf, err := os.OpenFile(filepath.Join(s.caseDir(c), "recovery.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
			if err != nil {
				res = "NO_RECOVERY_LOG: " + err.Error()
			} else {
				if derr := s.Recoverer.Destroy(ctx, ns, logf); derr != nil {
					res = "DESTROY_FAILED: " + derr.Error()
				}
				logf.Close()
			}
			if err := s.record(KindRecoveryAttempt, c.CaseID, RecoveryRecord{Action: ActionDestroy, Namespace: ns, Attempt: attempt, Result: res}); err != nil {
				return r, err
			}
		}
		gone, err := wait()
		if err != nil {
			return r, err
		}
		recovered = gone
	}
	final := eval(true, recovered)

	return final, s.record(KindCleanupChecked, c.CaseID, final)
}

func sortedCopy(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)

	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}

	return false
}

// CustodyRecord is the supervisor's custody completion of one case.
type CustodyRecord struct {
	Trees []CustodyTree `json:"trees"`
	OK    bool          `json:"ok"`
}

// CustodyTree is one sealed tree's upload and read-back.
type CustodyTree struct {
	Slot        string   `json:"slot"`
	Tree        string   `json:"tree"`
	Manifest    string   `json:"manifest_sha256"`
	By          string   `json:"by"`
	RuleID      string   `json:"rule_id,omitempty"`
	Reasons     []string `json:"reasons,omitempty"`
	ReadBackBy  string   `json:"read_back_by,omitempty"`
	ObjectCount int      `json:"objects"`
}

// completeCustody uploads every closed slot's sealed trees that the case
// controller did not upload (D9-037: a stopped root never reaches its next
// boundary), to a case-scoped prefix, and reads them back independently.
func (s *Supervisor) completeCustody(ctx context.Context, c Case, cs CaseState) (CustodyRecord, bool) {
	rec := CustodyRecord{OK: true}
	l := production.Layout{Root: c.Root}
	for _, sl := range cs.Slots {
		if !sl.Closed {
			continue
		}
		pid := production.ProductionID(sl.Sequence)
		// C10 TRAIN-ROOT-LEAK-1: both sealed trees are evaluator-class (the
		// episode stage carries evaluator truth); neither goes to the
		// training-readable prefix.
		base := s.M.Custody.EvaluatorPrivatePrefix + "/" + s.M.CampaignID + "/" + c.CaseID + "/" + pid
		for _, t := range []struct{ name, dir, sha, prefix string }{
			{"episode", l.EpisodeDir(sl.Sequence), sl.EpisodeSeal, base + "/episode"},
			{"private", l.PrivateDir(sl.Sequence), sl.PrivateSeal, base + "/private"},
		} {
			if t.sha == "" {
				continue
			}
			ct := CustodyTree{Slot: pid, Tree: t.name, Manifest: t.sha}
			if sl.Uploaded {
				ct.By = "CASE_CONTROLLER"
				rec.Trees = append(rec.Trees, ct)
				continue
			}
			v := s.Custodian.Upload(ctx, t.dir, t.sha, t.prefix)
			ct.By, ct.RuleID, ct.Reasons, ct.ObjectCount = "SUPERVISOR", v.RuleID, v.Reasons, len(v.Receipts)
			if len(v.Receipts) > 0 {
				ct.ReadBackBy = v.Receipts[0].ReaderPrincipal
			}
			if !v.OK() {
				rec.OK = false
			}
			rec.Trees = append(rec.Trees, ct)
		}
	}

	return rec, rec.OK
}

// sealCase writes the case record (case state, classification, cleanup,
// scorecard) and seals it with custody.SealSlot.
func (s *Supervisor) sealCase(c Case, cs CaseState, class Classification, cl CleanupRecord) (string, error) {
	dir := filepath.Join(s.caseDir(c), "record")
	if _, err := os.Lstat(dir); err == nil {
		return "", fmt.Errorf("%s exists (a case record is sealed once)", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sc := BuildScorecard(s.M, c, cs, class, cl, s.Ledger.Entries())
	files := map[string]any{"CASE-STATE.json": cs, "CLASSIFICATION.json": class, "CLEANUP.json": cl, "SCORECARD.json": sc}
	if s.M.LocalResearch != nil {
		// C11: the local-research classification, in its own schema and file.
		files["LOCAL-RESEARCH-ELIGIBILITY.json"] = LocalResearchEligibility(cs, custodiedSlots(c.CaseID, s.Ledger.Entries()))
	}
	for name, v := range files {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o444); err != nil {
			return "", err
		}
	}
	_, sha, err := custody.SealSlot(dir)
	if err != nil {
		return "", err
	}
	if v := custody.Reverify(dir, sha); !v.OK() {
		return "", fmt.Errorf("case record re-verify: %v", v.Reasons)
	}

	return sha, nil
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

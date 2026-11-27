// Package experimenttruth is the evaluator-private experiment truth of one
// production episode: its episode mode and, for a CONTROLLED_FAULT episode,
// the fault family, target, configuration, expected experimental
// condition and the evaluator-only injection and harness-recovery instants.
//
// The record is written once, read-only, under the episode's
// evaluator-private root (never the archive, the dataset directory, the
// journal or any snapshot brain/ tree). It is EVALUATOR-class: no
// Brain-facing package may import this package (pinned by the snapshot and
// brainexport import-boundary tests), and harness recovery recorded here is
// EXPERIMENT_RESTORATION, never Brain remediation.
package experimenttruth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// Schema identifies the record.
const Schema = "arena.factory.experiment-truth.v1"

// Experiment-restoration semantics (decision: harness recovery never counts
// as Brain remediation success).
const (
	BrainRemediationUnderTest = "NO"
	HarnessRecoveryRole       = "EXPERIMENT_RESTORATION"
)

// FACTORY_AUTO_REMEDIATION roles. A run configuration without the key keeps
// HarnessRecoveryRole exactly (and records no mode). With the key, the
// record names the mode and the role it implies; the Brain is never the
// remediator under test in either case.
const (
	// HarnessRecoveryRoleFactoryRemediation: mode true, the Factory applied
	// its catalogued application remediation before experiment restoration.
	HarnessRecoveryRoleFactoryRemediation = "FACTORY_REMEDIATION+EXPERIMENT_RESTORATION"
	// HarnessRecoveryRoleBrainValidation: mode false, explicitly configured.
	HarnessRecoveryRoleBrainValidation = "BRAIN_VALIDATION_NO_FACTORY_REMEDIATION"
)

// RestorationRoles is the (brain_remediation_under_test,
// harness_recovery_role) pair for a recorded mode: "" (key absent),
// "true" or "false". Anything else is invalid.
func RestorationRoles(mode string) (string, string, error) {
	switch mode {
	case "":
		return BrainRemediationUnderTest, HarnessRecoveryRole, nil
	case "true":
		return BrainRemediationUnderTest, HarnessRecoveryRoleFactoryRemediation, nil
	case "false":
		return BrainRemediationUnderTest, HarnessRecoveryRoleBrainValidation, nil
	}

	return "", "", fmt.Errorf("%w: factory_auto_remediation %q", ErrInvalid, mode)
}

// Lifecycle stages recorded inside the episode (the controller records the
// generation-level stages in its ledger).
const (
	StageWorldReady              = "WORLD_READY"
	StageBaselineStart           = "BASELINE_START"
	StageBaselineCaptured        = "BASELINE_CAPTURED"
	StageInjectionStart          = "FAULT_INJECTION_START"
	StageInjectionConfirmed      = "FAULT_INJECTION_CONFIRMED"
	StageObservationStart        = "FAULT_OBSERVATION_START"
	StageObservationComplete     = "FAULT_OBSERVATION_WINDOW_COMPLETE"
	StageEvaluatorTruthRecorded  = "EVALUATOR_TRUTH_RECORDED"
	StageHarnessRecoveryStart    = "HARNESS_RECOVERY_START"
	StageHarnessRecoveryComplete = "HARNESS_RECOVERY_COMPLETE"
)

var (
	// ErrInvalid reports a malformed record or input.
	ErrInvalid = errors.New("experimenttruth: invalid experiment truth")
	// ErrCollision reports an attempt to replace a different written record.
	ErrCollision = errors.New("experimenttruth: record collision")

	episodePattern = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
)

// Target is the fault's real target.
type Target struct {
	Service      string `json:"service"`
	Slot         string `json:"slot,omitempty"`
	ProviderKind string `json:"provider_kind"`
	ProviderRef  string `json:"provider_ref"`
}

// Config is the fault's configuration as planned and as scheduled.
type Config struct {
	ActuatorID             string           `json:"actuator_id"`
	Params                 map[string]int64 `json:"params"`
	SealedParametersSHA256 string           `json:"sealed_parameters_sha256"`
	RecoveryMode           string           `json:"recovery_mode"`
	PlannedOffsetNS        int64            `json:"planned_offset_ns"`
	OnsetShiftNS           int64            `json:"onset_shift_ns"`
	ScheduledOffsetNS      int64            `json:"scheduled_offset_ns"`
	TTLNS                  int64            `json:"ttl_ns"`
}

// Event is one lifecycle stage. AtIsUpperBound marks an instant known only
// as an upper bound (WORLD_READY precedes the baseline start).
type Event struct {
	Stage          string    `json:"stage"`
	At             time.Time `json:"at"`
	AtIsUpperBound bool      `json:"at_is_upper_bound,omitempty"`
}

// Record is one episode's experiment truth.
type Record struct {
	Schema      string              `json:"schema"`
	CampaignID  string              `json:"campaign_id"`
	Sequence    int64               `json:"sequence"`
	EpisodeID   string              `json:"episode_id"`
	EpisodeMode factory.EpisodeMode `json:"episode_mode"`
	// FaultFamily .. RecoveryComplete are CONTROLLED_FAULT only.
	FaultFamily                   string     `json:"fault_family,omitempty"`
	FaultTarget                   *Target    `json:"fault_target,omitempty"`
	FaultConfig                   *Config    `json:"fault_config,omitempty"`
	ExpectedExperimentalCondition string     `json:"expected_experimental_condition,omitempty"`
	InjectionTime                 *time.Time `json:"injection_time,omitempty"`
	InjectionConfirmed            bool       `json:"injection_confirmed"`
	FaultRemovedAt                *time.Time `json:"fault_removed_at,omitempty"`
	RecoveryStart                 *time.Time `json:"recovery_start,omitempty"`
	RecoveryComplete              *time.Time `json:"recovery_complete,omitempty"`
	RecoveryOutcome               string     `json:"recovery_outcome,omitempty"`
	FaultOutcome                  string     `json:"fault_outcome,omitempty"`
	Lifecycle                     []Event    `json:"lifecycle"`
	WindowStart                   time.Time  `json:"observation_window_start"`
	WindowEnd                     time.Time  `json:"observation_window_end"`
	TruthSeal                     string     `json:"truth_seal"`
	ScenarioDigest                string     `json:"scenario_digest"`
	ScientificManifestSHA256      string     `json:"scientific_manifest_sha256"`
	BrainRemediationUnderTest     string     `json:"brain_remediation_under_test"`
	HarnessRecoveryRole           string     `json:"harness_recovery_role"`
	// FactoryAutoRemediation is the run's recorded mode, "true" or
	// "false"; absent when the run configuration had no such key.
	FactoryAutoRemediation string `json:"factory_auto_remediation,omitempty"`
	// CompoundMemberB (C14-COMPOUND) is member B's truth on a compound
	// slot; the top-level fault fields are member A's. Absent otherwise.
	CompoundMemberB *MemberTruth `json:"compound_member_b,omitempty"`
}

// MemberTruth is one compound member's experiment truth.
type MemberTruth struct {
	FaultFamily                   string     `json:"fault_family"`
	FaultTarget                   Target     `json:"fault_target"`
	FaultConfig                   Config     `json:"fault_config"`
	ExpectedExperimentalCondition string     `json:"expected_experimental_condition"`
	InjectionTime                 *time.Time `json:"injection_time,omitempty"`
	InjectionConfirmed            bool       `json:"injection_confirmed"`
	FaultRemovedAt                *time.Time `json:"fault_removed_at,omitempty"`
	RecoveryStart                 *time.Time `json:"recovery_start,omitempty"`
	RecoveryComplete              *time.Time `json:"recovery_complete,omitempty"`
	RecoveryOutcome               string     `json:"recovery_outcome,omitempty"`
	FaultOutcome                  string     `json:"fault_outcome,omitempty"`
	EffectEnd                     *time.Time `json:"effect_end,omitempty"`
}

// Validate checks the record's internal consistency.
func (r Record) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
	}
	if r.Schema != Schema || r.CampaignID == "" || r.Sequence < 1 || !episodePattern.MatchString(r.EpisodeID) {
		return bad("identity schema %q campaign %q sequence %d episode %q", r.Schema, r.CampaignID, r.Sequence, r.EpisodeID)
	}
	if brain, role, err := RestorationRoles(r.FactoryAutoRemediation); err != nil ||
		r.BrainRemediationUnderTest != brain || r.HarnessRecoveryRole != role {
		return bad("harness recovery role %q / %q does not match factory_auto_remediation %q", r.BrainRemediationUnderTest, r.HarnessRecoveryRole, r.FactoryAutoRemediation)
	}
	if r.WindowStart.IsZero() || !r.WindowEnd.After(r.WindowStart) || r.TruthSeal == "" || r.ScenarioDigest == "" || r.ScientificManifestSHA256 == "" {
		return bad("window / seal / scenario / manifest binding")
	}
	if r.Lifecycle == nil {
		return bad("lifecycle must be a list")
	}
	switch r.EpisodeMode {
	case factory.EpisodeModeHealthy:
		if r.FaultFamily != "" || r.FaultTarget != nil || r.FaultConfig != nil || r.ExpectedExperimentalCondition != "" ||
			r.InjectionTime != nil || r.InjectionConfirmed || r.RecoveryStart != nil || r.RecoveryComplete != nil || r.FaultRemovedAt != nil {
			return bad("a HEALTHY record carries no fault truth")
		}
	case factory.EpisodeModeControlledFault:
		if r.FaultFamily == "" || r.FaultTarget == nil || r.FaultConfig == nil || r.ExpectedExperimentalCondition == "" {
			return bad("a CONTROLLED_FAULT record needs family, target, config and expected condition")
		}
		c := r.FaultConfig
		if c.ActuatorID == "" || len(c.Params) == 0 || c.TTLNS <= 0 || c.ScheduledOffsetNS != c.PlannedOffsetNS+c.OnsetShiftNS {
			return bad("fault config %+v", c)
		}
		if r.InjectionTime != nil {
			if r.InjectionTime.Before(r.WindowStart) || !r.InjectionTime.Before(r.WindowEnd) {
				return bad("injection %s outside the window", r.InjectionTime)
			}
		}
		if r.RecoveryStart != nil && (r.InjectionTime == nil || r.RecoveryStart.Before(*r.InjectionTime)) {
			return bad("harness recovery started before injection")
		}
		if r.RecoveryComplete != nil && (r.RecoveryStart == nil || r.RecoveryComplete.Before(*r.RecoveryStart)) {
			return bad("harness recovery completed before it started")
		}
	default:
		return bad("episode mode %q", r.EpisodeMode)
	}
	if b := r.CompoundMemberB; b != nil {
		c := b.FaultConfig
		if r.EpisodeMode != factory.EpisodeModeControlledFault || b.FaultFamily == "" || b.FaultFamily == r.FaultFamily || b.ExpectedExperimentalCondition == "" ||
			c.ActuatorID == "" || len(c.Params) == 0 || c.TTLNS <= 0 || c.ScheduledOffsetNS != c.PlannedOffsetNS+c.OnsetShiftNS ||
			(r.FaultConfig != nil && (c.ActuatorID == r.FaultConfig.ActuatorID || c.SealedParametersSHA256 == r.FaultConfig.SealedParametersSHA256)) {
			return bad("compound member B %+v", b)
		}
		if b.InjectionTime != nil && (b.InjectionTime.Before(r.WindowStart) || !b.InjectionTime.Before(r.WindowEnd) ||
			(r.InjectionTime != nil && !b.InjectionTime.After(*r.InjectionTime))) {
			return bad("member B injection %s outside the window or not after member A's", b.InjectionTime)
		}
	}
	for i, e := range r.Lifecycle {
		if e.Stage == "" || e.At.IsZero() || (i > 0 && e.At.Before(r.Lifecycle[i-1].At)) {
			return bad("lifecycle event %d %+v out of order", i, e)
		}
	}

	return nil
}

// Encode is the record's canonical bytes.
func Encode(r Record) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(r)

	return buf.Bytes(), err
}

// Path is the record's path under root.
func Path(root, episodeID string) string { return filepath.Join(root, episodeID+".json") }

// Write writes the record once, read-only. An identical re-write is a no-op;
// a different one is a collision. root must already exist.
func Write(root string, r Record) (string, error) {
	raw, err := Encode(r)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", fmt.Errorf("%w: root %q", ErrInvalid, root)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: root %q is not an existing directory", ErrInvalid, root)
	}
	p := Path(root, r.EpisodeID)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if errors.Is(err, os.ErrExist) {
		old, rerr := os.ReadFile(p)
		if rerr == nil && bytes.Equal(old, raw) {
			return p, nil
		}

		return "", fmt.Errorf("%w: %s", ErrCollision, p)
	}
	if err != nil {
		return "", err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return "", err
	}

	return p, f.Close()
}

// Read strictly decodes and validates a record.
func Read(root, episodeID string) (Record, []byte, error) {
	raw, err := os.ReadFile(Path(root, episodeID))
	if err != nil {
		return Record{}, nil, err
	}
	r, err := Decode(raw)

	return r, raw, err
}

// Decode strictly decodes and validates record bytes.
func Decode(raw []byte) (Record, error) {
	var r Record
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Record{}, fmt.Errorf("%w: trailing data", ErrInvalid)
	}

	return r, r.Validate()
}

// FaultRun is what the harness reports about the one fault of a run.
type FaultRun struct {
	RecoveryMode        string
	AppliedAt           time.Time
	RecoveryRequestedAt time.Time
	RemovedAt           time.Time
	Outcome             string
	// InjectStartedAt / ActuationConfirmedAt are the inject and
	// observe-actuation step instants; ActuationApplied whether the
	// actuation was observed applied.
	InjectStartedAt      time.Time
	ActuationConfirmedAt time.Time
	ActuationApplied     bool
	// EffectEnd is when the fault's effect phase closed (window complete);
	// EffectRecordedAt when the effect verdict was journaled.
	EffectEnd        time.Time
	EffectRecordedAt time.Time
	// RecoveryEnd / RecoveryOutcome are the recovery phase's close and
	// verdict (RECOVERED when the harness restoration was verified).
	RecoveryEnd     time.Time
	RecoveryOutcome string
	PlannedOffset   time.Duration
	OnsetShift      time.Duration
	TTL             time.Duration
}

// Input assembles one record.
type Input struct {
	CampaignID               string
	Sequence                 int64
	EpisodeID                string
	Context                  factory.CampaignContext
	WindowStart, WindowEnd   time.Time
	BaselineStart            time.Time
	BaselineEnd              time.Time
	TruthSeal                string
	ScenarioDigest           string
	ScientificManifestSHA256 string
	// Fault is the run's one fault (CONTROLLED_FAULT only).
	Fault *FaultRun
	// FaultB is member B's run on a C14-COMPOUND compound slot (required
	// exactly when the context carries controlled_fault_b).
	FaultB *FaultRun
	// FactoryAutoRemediation is the mode the run recorded ("" when its
	// configuration had no factory_auto_remediation key).
	FactoryAutoRemediation string
}

// Build assembles the record from the sealed plan (context) and the run's
// own journaled instants. Nothing is synthesized: an instant the run did
// not reach is absent.
func Build(in Input) (Record, error) {
	brain, role, err := RestorationRoles(in.FactoryAutoRemediation)
	if err != nil {
		return Record{}, err
	}
	r := Record{Schema: Schema, CampaignID: in.CampaignID, Sequence: in.Sequence, EpisodeID: in.EpisodeID, EpisodeMode: in.Context.EpisodeMode,
		WindowStart: in.WindowStart.UTC(), WindowEnd: in.WindowEnd.UTC(), TruthSeal: in.TruthSeal, ScenarioDigest: in.ScenarioDigest,
		ScientificManifestSHA256: in.ScientificManifestSHA256, BrainRemediationUnderTest: brain,
		HarnessRecoveryRole: role, FactoryAutoRemediation: in.FactoryAutoRemediation, Lifecycle: []Event{}}
	add := func(stage string, at time.Time, upper bool) {
		if !at.IsZero() {
			r.Lifecycle = append(r.Lifecycle, Event{Stage: stage, At: at.UTC(), AtIsUpperBound: upper})
		}
	}
	add(StageWorldReady, in.BaselineStart, true)
	add(StageBaselineStart, in.BaselineStart, false)
	add(StageBaselineCaptured, in.BaselineEnd, false)
	ptr := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		u := t.UTC()

		return &u
	}
	switch in.Context.EpisodeMode {
	case factory.EpisodeModeHealthy:
		if in.Fault != nil {
			return Record{}, fmt.Errorf("%w: a HEALTHY run reported a fault", ErrInvalid)
		}
	case factory.EpisodeModeControlledFault:
		cf := in.Context.ControlledFault
		f := in.Fault
		if cf == nil || f == nil {
			return Record{}, fmt.Errorf("%w: a CONTROLLED_FAULT run needs its plan and its fault report", ErrInvalid)
		}
		r.FaultFamily, r.ExpectedExperimentalCondition = cf.Family, cf.ExpectedCondition
		r.FaultTarget = &Target{Service: cf.TargetService, Slot: cf.TargetSlot, ProviderKind: cf.ProviderKind, ProviderRef: cf.ProviderRef}
		params := map[string]int64{}
		for k, v := range cf.Params {
			params[k] = v
		}
		r.FaultConfig = &Config{ActuatorID: cf.ActuatorID, Params: params, SealedParametersSHA256: cf.SealedParametersSHA256, RecoveryMode: f.RecoveryMode,
			PlannedOffsetNS: int64(f.PlannedOffset), OnsetShiftNS: int64(f.OnsetShift), ScheduledOffsetNS: int64(f.PlannedOffset + f.OnsetShift), TTLNS: int64(f.TTL)}
		r.InjectionTime, r.FaultRemovedAt = ptr(f.AppliedAt), ptr(f.RemovedAt)
		r.InjectionConfirmed = f.ActuationApplied
		r.RecoveryStart = ptr(f.RecoveryRequestedAt)
		if f.RecoveryOutcome == "RECOVERED" {
			r.RecoveryComplete = ptr(f.RecoveryEnd)
		}
		r.RecoveryOutcome, r.FaultOutcome = f.RecoveryOutcome, f.Outcome
		add(StageInjectionStart, f.InjectStartedAt, false)
		if f.ActuationApplied {
			add(StageInjectionConfirmed, f.ActuationConfirmedAt, false)
		}
		add(StageObservationStart, f.AppliedAt, false)
		add(StageObservationComplete, f.EffectEnd, false)
		add(StageEvaluatorTruthRecorded, f.EffectRecordedAt, false)
		add(StageHarnessRecoveryStart, f.RecoveryRequestedAt, false)
		if r.RecoveryComplete != nil {
			add(StageHarnessRecoveryComplete, *r.RecoveryComplete, false)
		}
	}
	cb, fb := in.Context.ControlledFaultB, in.FaultB
	switch {
	case cb == nil && fb == nil:
	case cb == nil || fb == nil || in.Context.EpisodeMode != factory.EpisodeModeControlledFault:
		return Record{}, fmt.Errorf("%w: member B needs both its compound plan and its fault report", ErrInvalid)
	default:
		params := map[string]int64{}
		for k, v := range cb.Params {
			params[k] = v
		}
		b := &MemberTruth{FaultFamily: cb.Family, ExpectedExperimentalCondition: cb.ExpectedCondition,
			FaultTarget: Target{Service: cb.TargetService, Slot: cb.TargetSlot, ProviderKind: cb.ProviderKind, ProviderRef: cb.ProviderRef},
			FaultConfig: Config{ActuatorID: cb.ActuatorID, Params: params, SealedParametersSHA256: cb.SealedParametersSHA256, RecoveryMode: fb.RecoveryMode,
				PlannedOffsetNS: int64(fb.PlannedOffset), OnsetShiftNS: int64(fb.OnsetShift), ScheduledOffsetNS: int64(fb.PlannedOffset + fb.OnsetShift), TTLNS: int64(fb.TTL)},
			InjectionTime: ptr(fb.AppliedAt), InjectionConfirmed: fb.ActuationApplied, FaultRemovedAt: ptr(fb.RemovedAt),
			RecoveryStart: ptr(fb.RecoveryRequestedAt), RecoveryOutcome: fb.RecoveryOutcome, FaultOutcome: fb.Outcome, EffectEnd: ptr(fb.EffectEnd)}
		if fb.RecoveryOutcome == "RECOVERED" {
			b.RecoveryComplete = ptr(fb.RecoveryEnd)
		}
		r.CompoundMemberB = b
	}
	sortEvents(r.Lifecycle)

	return r, r.Validate()
}

// sortEvents orders the lifecycle by instant, keeping the stage order for
// equal instants (a stable insertion sort; the list is short).
func sortEvents(ev []Event) {
	for i := 1; i < len(ev); i++ {
		for j := i; j > 0 && ev[j].At.Before(ev[j-1].At); j-- {
			ev[j], ev[j-1] = ev[j-1], ev[j]
		}
	}
}

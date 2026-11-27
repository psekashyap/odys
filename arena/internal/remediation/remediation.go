// Package remediation is the Factory's optional APPLICATION remediation: the
// action an operator or SRE would take against the faulted workload once its
// effect has been established (undo a bad rollout, restart a workload), as
// distinct from fault removal.
//
// Fault removal at TTL / effect-observed and the bad-deploy rollback to the
// pinned good digest are EXPERIMENT RESTORATION (safety) and are not part of
// this package: they always run, in both modes, after any remediation.
//
// The mode (FACTORY_AUTO_REMEDIATION) is fixed when a Controller is built and
// recorded in the run's result. There is no setter and no runtime switch.
// With the mode false (the default, Brain-validation runs) Decide never
// selects an action and nothing is executed.
package remediation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// ModeKey is the name of the mode.
const ModeKey = "FACTORY_AUTO_REMEDIATION"

// ConfigKey is the optional Day 9 run-configuration key carrying the mode
// ("true" | "false"); absent means no remediation controller at all.
const ConfigKey = "factory_auto_remediation"

// EnvMode is the episode-stage environment variable the run configuration's
// mode reaches arena-gate through. Unset or empty: no controller.
const EnvMode = "ARENA_FACTORY_AUTO_REMEDIATION"

// CatalogueConfigKey is the optional Day 9 run-configuration key selecting
// the catalogue version; absent means v1 (today's catalogue).
const CatalogueConfigKey = "factory_remediation_catalogue"

// EnvCatalogue is the episode-stage environment variable the selected
// catalogue version reaches arena-gate through. Unset or empty: v1, and the
// scenario names no catalogue (its bytes unchanged).
const EnvCatalogue = "ARENA_FACTORY_REMEDIATION_CATALOGUE"

// Mode is FACTORY_AUTO_REMEDIATION. The zero value is false.
type Mode bool

// ErrInvalidMode reports a mode value other than exactly "true" or "false".
var ErrInvalidMode = errors.New("remediation: invalid " + ModeKey)

// ParseMode accepts exactly "true" or "false".
func ParseMode(s string) (Mode, error) {
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}

	return false, fmt.Errorf("%w: %q (want \"true\" or \"false\")", ErrInvalidMode, s)
}

func (m Mode) String() string {
	if m {
		return "true"
	}

	return "false"
}

// Action is one catalogued remediation action.
type Action string

const (
	// ActionRolloutUndo: kubectl rollout undo deployment/<target>.
	ActionRolloutUndo Action = "rollout_undo"
	// ActionRestartWorkload: kubectl rollout restart deployment/<target>.
	ActionRestartWorkload Action = "restart_workload"
	// ActionPlatformSelfHeal: no Factory action; Kubernetes restarts the
	// workload itself. Recorded as an observation only.
	ActionPlatformSelfHeal Action = "platform_self_heal"
	// ActionNone: no supported application remediation.
	ActionNone Action = "none"
)

// Reason is why Decide selected, or did not select, an action.
type Reason string

const (
	ReasonSelected          Reason = "ACTION_SELECTED"
	ReasonModeDisabled      Reason = "MODE_DISABLED_BRAIN_VALIDATION"
	ReasonEffectNotObserved Reason = "EFFECT_NOT_OBSERVED"
	ReasonPlatformSelfHeal  Reason = "PLATFORM_SELF_HEAL"
	ReasonNotSupported      Reason = "NOT_SUPPORTED"
	ReasonInvalidTarget     Reason = "INVALID_TARGET"
	// ReasonObserveOnly: a catalogue-v2 observe_only entry. The decision
	// (its catalogued action) is recorded and nothing is executed, so the
	// faulted target -- and the episode's evidence -- is never replaced.
	ReasonObserveOnly Reason = "OBSERVE_ONLY_EVIDENCE_PRESERVING"
)

// CatalogueVersion identifies the v1 catalogue contract below. It stays the
// default: a controller built by NewController, and every scenario that
// names no catalogue, runs v1 byte for byte.
const CatalogueVersion = "arena.remediation-catalogue.v1"

// CatalogueVersionV2 is the evidence-preserving catalogue
// (REVIEW-RESTART-WORKLOAD-REMEDIATION-M3-r1 option 1): v1 with the four
// restart_workload entries observe_only. A rollout restart of a replicas-1
// target replaces the pod holding the fault, which DB5-010 fails as
// TARGET_REPLACED (the episode INVALID); under v2 the decision is recorded
// and nothing is executed. Every other entry is v1's.
const CatalogueVersionV2 = "arena.remediation-catalogue.v2"

// Entry maps one actuator to its remediation action. ObserveOnly (v2 only;
// omitted from v1's canonical bytes, so v1's digest is unchanged) records
// the action without executing it.
type Entry struct {
	ActuatorID  string `json:"actuator_id"`
	Action      Action `json:"action"`
	ObserveOnly bool   `json:"observe_only,omitempty"`
}

// catalogue is data: one entry per actuator, sorted by ID. An actuator
// that is absent is NOT_SUPPORTED.
var catalogue = []Entry{
	{ActuatorID: "F-BAD-DEPLOY", Action: ActionRolloutUndo},
	{ActuatorID: "F-ERROR-RATE", Action: ActionRestartWorkload},
	{ActuatorID: "F-KAFKA-CONSUMER-SLOWDOWN", Action: ActionRestartWorkload},
	{ActuatorID: "F-MINIO-LATENCY", Action: ActionNone},
	{ActuatorID: "F-PG-LOCK-CONTENTION", Action: ActionNone},
	{ActuatorID: "F-POD-CRASH", Action: ActionPlatformSelfHeal},
	{ActuatorID: "F-RABBIT-CONSUMER-SLOWDOWN", Action: ActionRestartWorkload},
	{ActuatorID: "F-REDIS-LATENCY", Action: ActionNone},
	{ActuatorID: "F-SERVICE-LATENCY", Action: ActionRestartWorkload},
}

// catalogueV2 is catalogue with every restart_workload entry observe_only.
var catalogueV2 = func() []Entry {
	out := append([]Entry(nil), catalogue...)
	for i := range out {
		out[i].ObserveOnly = out[i].Action == ActionRestartWorkload
	}

	return out
}()

// ErrUnknownCatalogue reports a catalogue version this build does not carry.
var ErrUnknownCatalogue = errors.New("remediation: unknown catalogue version")

func entriesFor(version string) ([]Entry, error) {
	switch version {
	case CatalogueVersion:
		return catalogue, nil
	case CatalogueVersionV2:
		return catalogueV2, nil
	}

	return nil, fmt.Errorf("%w: %q (want %s or %s)", ErrUnknownCatalogue, version, CatalogueVersion, CatalogueVersionV2)
}

// CheckCatalogueVersion accepts exactly the catalogue versions this build
// carries.
func CheckCatalogueVersion(version string) error {
	_, err := entriesFor(version)

	return err
}

// Catalogue returns a copy of the v1 catalogue.
func Catalogue() []Entry { return append([]Entry(nil), catalogue...) }

// CatalogueFor returns a copy of the named catalogue.
func CatalogueFor(version string) ([]Entry, error) {
	e, err := entriesFor(version)

	return append([]Entry(nil), e...), err
}

// CatalogueDigest is the sha256 of the canonical v1 catalogue.
func CatalogueDigest() string { return digestOf(CatalogueVersion, catalogue) }

// CatalogueDigestFor is the sha256 of the named canonical catalogue ("" for
// an unknown version).
func CatalogueDigestFor(version string) string {
	e, err := entriesFor(version)
	if err != nil {
		return ""
	}

	return digestOf(version, e)
}

func digestOf(version string, entries []Entry) string {
	b, _ := json.Marshal(struct {
		Version string  `json:"version"`
		Entries []Entry `json:"entries"`
	}{version, entries})
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

func lookup(entries []Entry, actuatorID string) (Entry, bool) {
	for _, e := range entries {
		if e.ActuatorID == actuatorID {
			return e, true
		}
	}

	return Entry{ActuatorID: actuatorID, Action: ActionNone}, false
}

// Decision is the outcome of Decide. Execute is true only when an action
// must be run through the Executor.
type Decision struct {
	ActuatorID string `json:"actuator_id"`
	Target     string `json:"target"`
	Action     Action `json:"action"`
	Execute    bool   `json:"execute"`
	Reason     Reason `json:"reason"`
}

// Record is the journal record of one executed (or refused) action.
type Record struct {
	Action     Action    `json:"action"`
	Namespace  string    `json:"namespace"`
	Target     string    `json:"target"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	// RC is 0 on success, 1 when the executor failed, 2 when refused
	// before anything ran.
	RC    int    `json:"rc"`
	Error string `json:"error,omitempty"`
}

// Outcomes of one fault's remediation.
const (
	OutcomeNoAction  = "NO_ACTION"
	OutcomeSucceeded = "SUCCEEDED"
	OutcomeFailed    = "FAILED"
	OutcomeRefused   = "REFUSED"
)

// Event names, in the order a remediated fault records them.
const (
	EventStarted           = "REMEDIATION_STARTED"
	EventFinished          = "REMEDIATION_FINISHED"
	EventRecoveryRequested = "RECOVERY_REQUESTED"
)

// Event is one ordered journal event of a fault's remediation.
type Event struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// FaultRemediation is one fault's remediation record.
type FaultRemediation struct {
	FaultID  string   `json:"fault_id"`
	Decision Decision `json:"decision"`
	Record   *Record  `json:"record,omitempty"`
	Outcome  string   `json:"outcome"`
	Events   []Event  `json:"events,omitempty"`
	// Handoff is the ODYS recovery handoff record; nil unless the run has a
	// handoff and the catalogue selected an action (handoff.go).
	Handoff *HandoffRecord `json:"handoff,omitempty"`
	// PreInterventionSHA256 is the persisted pre-intervention record's
	// sha256 (InterventionAudit.Before); AuditError says why the outcome
	// record could not be written after the action.
	PreInterventionSHA256 string `json:"pre_intervention_sha256,omitempty"`
	AuditError            string `json:"audit_error,omitempty"`
}

// Report is the run's remediation record.
type Report struct {
	Mode             Mode               `json:"factory_auto_remediation"`
	CatalogueVersion string             `json:"catalogue_version"`
	CatalogueDigest  string             `json:"catalogue_digest"`
	Faults           []FaultRemediation `json:"faults,omitempty"`
}

// Executor runs one allowlisted action against one deployment of one
// namespace.
type Executor interface {
	Run(ctx context.Context, action Action, namespace, deployment string) error
}

// ErrRefused reports an action, namespace or target that is not allowed.
var ErrRefused = errors.New("remediation: refused")

var (
	worldNamespaceRe = regexp.MustCompile(`^arena-[a-z0-9]([a-z0-9-]{0,55}[a-z0-9])?$`)
	targetRe         = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// CheckWorldNamespace refuses any namespace that is not an arena-* world
// namespace name. Live ownership is checked again by the executor.
func CheckWorldNamespace(ns string) error {
	if !worldNamespaceRe.MatchString(ns) {
		return fmt.Errorf("%w: namespace %q is not an arena world namespace", ErrRefused, ns)
	}

	return nil
}

// executable is the verb allowlist the Controller will hand an Executor.
func executable(a Action) bool { return a == ActionRolloutUndo || a == ActionRestartWorkload }

// Controller decides and executes remediation for one run under a mode
// fixed at construction.
type Controller struct {
	mode      Mode
	exec      Executor
	catalogue string
	entries   []Entry
}

// NewController builds a Controller over the v1 catalogue. An executor is
// required when the mode is true; with the mode false it is never used.
func NewController(mode Mode, exec Executor) (*Controller, error) {
	return NewControllerWithCatalogue(mode, exec, CatalogueVersion)
}

// NewControllerWithCatalogue builds a Controller over an explicitly selected
// catalogue version (CatalogueVersion or CatalogueVersionV2).
func NewControllerWithCatalogue(mode Mode, exec Executor, version string) (*Controller, error) {
	entries, err := entriesFor(version)
	if err != nil {
		return nil, err
	}
	if bool(mode) && exec == nil {
		return nil, fmt.Errorf("remediation: %s=true requires an executor", ModeKey)
	}

	return &Controller{mode: mode, exec: exec, catalogue: version, entries: entries}, nil
}

// Mode is the configured mode. It cannot change after construction.
func (c *Controller) Mode() Mode { return c.mode }

// CatalogueVersion is the catalogue the controller decides by.
func (c *Controller) CatalogueVersion() string { return c.catalogue }

// NewReport is the empty run report under this controller's identity.
func (c *Controller) NewReport() *Report {
	return &Report{Mode: c.mode, CatalogueVersion: c.catalogue, CatalogueDigest: digestOf(c.catalogue, c.entries)}
}

// Decide returns the action for a fault whose EFFECT phase has closed, or
// the recorded reason for no action.
func (c *Controller) Decide(effectObserved bool, actuatorID, target string) Decision {
	d := Decision{ActuatorID: actuatorID, Target: target, Action: ActionNone}
	if !c.mode {
		d.Reason = ReasonModeDisabled

		return d
	}
	if !effectObserved {
		d.Reason = ReasonEffectNotObserved

		return d
	}
	e, ok := lookup(c.entries, actuatorID)
	action := e.Action
	d.Action = action
	switch {
	case !ok || action == ActionNone:
		d.Reason = ReasonNotSupported
	case action == ActionPlatformSelfHeal:
		d.Reason = ReasonPlatformSelfHeal
	case e.ObserveOnly:
		d.Reason = ReasonObserveOnly
	case !targetRe.MatchString(target):
		d.Reason = ReasonInvalidTarget
	default:
		d.Execute, d.Reason = true, ReasonSelected
	}

	return d
}

// Execute runs a selected decision in the episode's world namespace and
// returns its journal record. It never runs anything when the mode is
// false or the decision did not select an executable action.
func (c *Controller) Execute(ctx context.Context, now func() time.Time, namespace string, d Decision) Record {
	rec := Record{Action: d.Action, Namespace: namespace, Target: d.Target, StartedAt: now().UTC()}
	var err error
	switch {
	case !bool(c.mode) || !d.Execute || !executable(d.Action) || !targetRe.MatchString(d.Target) || c.observeOnly(d.ActuatorID):
		err = fmt.Errorf("%w: action %q is not executable", ErrRefused, d.Action)
	default:
		err = CheckWorldNamespace(namespace)
	}
	if err != nil {
		rec.RC, rec.Error, rec.FinishedAt = 2, err.Error(), now().UTC()

		return rec
	}
	if err := c.exec.Run(ctx, d.Action, namespace, d.Target); err != nil {
		rec.RC, rec.Error = 1, err.Error()
		if errors.Is(err, ErrRefused) {
			rec.RC = 2
		}
	}
	rec.FinishedAt = now().UTC()

	return rec
}

// observeOnly reports whether the controller's catalogue makes the actuator
// observe_only: a forged decision for it is refused like any other.
func (c *Controller) observeOnly(actuatorID string) bool {
	e, _ := lookup(c.entries, actuatorID)

	return e.ObserveOnly
}

// Outcome classifies a record.
func Outcome(rec Record) string {
	switch rec.RC {
	case 0:
		return OutcomeSucceeded
	case 2:
		return OutcomeRefused
	}

	return OutcomeFailed
}

// Package fault freezes the Day-5 fault actuator contract, the actuator
// registry with its qualification gates, and the restart-safe controller
// that journals every intervention in the control-state store.
//
// CP3 contains no concrete production actuator. The contract is proven
// entirely with provider.Fake and controlstate.Fake through the generic
// suite in contract.go.
package fault

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// RecoveryMode is declared at registration and never inferred. The persisted
// type lives in controlstate because every journal record carries it.
type RecoveryMode = controlstate.RecoveryMode

const (
	TargetNativeTTL     = controlstate.TargetNativeTTL
	ExternalLeaseTTL    = controlstate.ExternalLeaseTTL
	ControllerReconcile = controlstate.ControllerReconcile
)

// Actuator is the frozen fault actuator contract.
//
//   - Prepare validates the spec against the provider handle and returns a
//     restart-safe FaultHandle. It must not mutate the target.
//   - Inject applies the mutation. It is idempotent by the handle's
//     idempotency key: any number of calls, from any process, lands at most
//     one mutation.
//   - ObserveActuation asks the target whether the mutation is in place now.
//   - ObserveEffect asks whether the mutation produced observable evidence on
//     the affected path during the window. A landed mutation alone is never
//     evidence that the path was exercised.
//   - Recover removes the mutation. It is idempotent and safe to repeat.
//   - VerifyRecovery asks whether the path was observed healthy again, with
//     the mutation absent, during the window.
//
// Actuators hold no per-fault in-memory state: every call must work on a
// fresh actuator instance given only the FaultHandle, so a controller may
// restart between any two calls. Provider access goes exclusively through
// provider.Handle, re-resolved from the handle's opaque Ref.
//
// Status results reuse the episode outcome enumerations. An unreachable
// target is reported as an UNVERIFIABLE status, not as an error; errors are
// reserved for contract violations and cancelled contexts.
type Actuator interface {
	Prepare(ctx context.Context, spec FaultSpec, ph provider.Handle) (FaultHandle, error)
	Inject(ctx context.Context, h FaultHandle) (episode.ActuationStatus, error)
	ObserveActuation(ctx context.Context, h FaultHandle) (episode.ActuationStatus, Evidence, error)
	ObserveEffect(ctx context.Context, h FaultHandle, w ObservationWindow) (episode.EffectStatus, Evidence, error)
	Recover(ctx context.Context, h FaultHandle) error
	VerifyRecovery(ctx context.Context, h FaultHandle, w ObservationWindow) (episode.RecoveryOutcome, Evidence, error)
}

// InjectionResult is the actuation verdict plus identity captured by the
// provider at the exact mutation boundary. The identity must never be
// reconstructed from a later inspection, because the target may already
// have been replaced.
type InjectionResult struct {
	Status              episode.ActuationStatus
	TargetIdentity      string
	TargetIdentityKnown bool
}

// BoundaryActuator is the controller-facing extension implemented by the
// production actuator base. Actuator remains source-compatible for existing
// qualification subjects; controllers fail closed when a per-instance
// identity cannot be obtained through this boundary.
type BoundaryActuator interface {
	InjectAtBoundary(ctx context.Context, h FaultHandle) (InjectionResult, error)
}

// IdempotencyKeyFor derives the deterministic idempotency key of one fault in
// one episode. A restarted controller derives the identical key.
func IdempotencyKeyFor(episodeID, faultID string) provider.MutationKey {
	return provider.MutationKey(episodeID + "/" + faultID)
}

// FaultSpec is what the controller asks an actuator to prepare.
type FaultSpec struct {
	EpisodeID      string
	FaultID        string
	IdempotencyKey provider.MutationKey
	Params         map[string]int64
	// Deadline is the absolute instant by which the fault must be cleared.
	Deadline time.Time
}

func (s FaultSpec) Validate() error {
	bad := func(detail string) error {
		return &ContractError{Kind: ContractInvalidSpec, FaultID: s.FaultID, Detail: detail}
	}

	if !controlstate.ValidEpisodeID(s.EpisodeID) {
		return bad("invalid episode id")
	}
	if !episode.ValidFaultID(s.FaultID) {
		return bad("invalid fault id")
	}
	if !s.IdempotencyKey.Valid() {
		return bad("invalid idempotency key")
	}
	if err := provider.ValidateParams(s.Params); err != nil {
		return bad(err.Error())
	}
	if s.Deadline.IsZero() {
		return bad("deadline must be an absolute instant")
	}

	return nil
}

// FaultHandle is the stable, non-secret identity of one prepared fault. It is
// exactly reconstructible from a control-state record, so no in-memory handle
// has to survive a controller restart.
type FaultHandle struct {
	EpisodeID      string
	FaultID        string
	IdempotencyKey provider.MutationKey
	ProviderKind   provider.Kind
	ProviderRef    provider.Ref
	RecoveryMode   RecoveryMode
	Params         map[string]int64
	Deadline       time.Time
}

func (h FaultHandle) Validate() error {
	bad := func(detail string) error {
		return &ContractError{Kind: ContractInvalidHandle, FaultID: h.FaultID, Detail: detail}
	}

	if !controlstate.ValidEpisodeID(h.EpisodeID) || !episode.ValidFaultID(h.FaultID) || !h.IdempotencyKey.Valid() {
		return bad("invalid identity")
	}
	if !h.ProviderKind.Valid() {
		return bad("invalid provider kind")
	}
	if err := provider.ValidateRef(h.ProviderRef); err != nil {
		return bad(err.Error())
	}
	if !h.RecoveryMode.Valid() {
		return bad("undeclared recovery mode")
	}
	if err := provider.ValidateParams(h.Params); err != nil {
		return bad(err.Error())
	}
	if h.Deadline.IsZero() {
		return bad("deadline must be an absolute instant")
	}

	return nil
}

// HandleFromRecord rebuilds the FaultHandle from its persisted record.
func HandleFromRecord(rec controlstate.Record) FaultHandle {
	return FaultHandle{
		EpisodeID:      rec.EpisodeID,
		FaultID:        rec.FaultID,
		IdempotencyKey: provider.MutationKey(rec.IdempotencyKey),
		ProviderKind:   rec.ProviderKind,
		ProviderRef:    rec.ProviderRef,
		RecoveryMode:   rec.RecoveryMode,
		Params:         cloneParams(rec.Params),
		Deadline:       rec.Deadline,
	}
}

// ObservationWindow is a half-open absolute interval [Start, End).
type ObservationWindow struct {
	Start time.Time
	End   time.Time
}

func (w ObservationWindow) Validate() error {
	if w.Start.IsZero() || !w.End.After(w.Start) {
		return &ContractError{Kind: ContractInvalidWindow, Detail: "window must be a non-empty absolute interval"}
	}

	return nil
}

type EvidenceKind string

const (
	EvidenceActuation EvidenceKind = "ACTUATION"
	EvidenceEffect    EvidenceKind = "EFFECT"
	EvidenceRecovery  EvidenceKind = "RECOVERY"
)

// Unit is the unit of one evidence observation. Values are integers so
// evidence is exact and deterministic.
type Unit string

const (
	UnitCount        Unit = "COUNT"
	UnitMilliseconds Unit = "MILLISECONDS"
	UnitBool         Unit = "BOOL" // 0 or 1
	UnitPPM          Unit = "PPM"  // parts per million, for ratios
)

var knownUnits = map[Unit]bool{UnitCount: true, UnitMilliseconds: true, UnitBool: true, UnitPPM: true}

// Observation is one named measurement. There is deliberately no free-text
// field anywhere in Evidence.
type Observation struct {
	Signal string
	Value  int64
	Unit   Unit
}

// MaxObservations bounds evidence size.
const MaxObservations = 16

var signalPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// Evidence is the compact, structured support for one reported status.
type Evidence struct {
	Kind           EvidenceKind
	FaultID        string
	IdempotencyKey provider.MutationKey
	ObservedAt     time.Time
	// Window is zero for ACTUATION evidence and required otherwise.
	Window       ObservationWindow
	Observations []Observation
	// ClearedAt is when the target reported the mutation actually stopped
	// being in effect, zero when the target cannot date it. It is the
	// fault's real removal instant, which is not the instant some later
	// caller observed the absence (DB5-008).
	ClearedAt time.Time
	// TargetIdentity is the target instance this evidence came from, empty
	// for a target that does not report one. Evidence from an instance
	// other than the one the mutation was applied to describes a process
	// that never held the fault (DB5-010).
	TargetIdentity string
}

var evidenceNeedsWindow = map[EvidenceKind]bool{
	EvidenceActuation: false,
	EvidenceEffect:    true,
	EvidenceRecovery:  true,
}

func (e Evidence) Validate() error {
	bad := func(detail string) error {
		return &ContractError{Kind: ContractInvalidEvidence, FaultID: e.FaultID, Detail: detail}
	}

	needsWindow, ok := evidenceNeedsWindow[e.Kind]
	if !ok {
		return bad(fmt.Sprintf("unknown kind %q", e.Kind))
	}
	if !episode.ValidFaultID(e.FaultID) || !e.IdempotencyKey.Valid() || e.ObservedAt.IsZero() {
		return bad("missing identity or observation instant")
	}
	if needsWindow {
		if err := e.Window.Validate(); err != nil {
			return bad("window required")
		}
	} else if e.Window != (ObservationWindow{}) {
		return bad("actuation evidence carries no window")
	}
	if len(e.Observations) == 0 || len(e.Observations) > MaxObservations {
		return bad(fmt.Sprintf("needs 1..%d observations", MaxObservations))
	}
	seen := map[string]bool{}
	for _, o := range e.Observations {
		if !signalPattern.MatchString(o.Signal) || seen[o.Signal] {
			return bad(fmt.Sprintf("invalid or duplicate signal %q", o.Signal))
		}
		seen[o.Signal] = true
		if !knownUnits[o.Unit] {
			return bad(fmt.Sprintf("unknown unit %q", o.Unit))
		}
		if o.Unit == UnitBool && o.Value != 0 && o.Value != 1 {
			return bad("bool observation must be 0 or 1")
		}
	}

	return nil
}

type ContractErrorKind string

const (
	ContractInvalidSpec      ContractErrorKind = "INVALID_SPEC"
	ContractInvalidHandle    ContractErrorKind = "INVALID_HANDLE"
	ContractInvalidWindow    ContractErrorKind = "INVALID_WINDOW"
	ContractInvalidEvidence  ContractErrorKind = "INVALID_EVIDENCE"
	ContractProviderMismatch ContractErrorKind = "PROVIDER_MISMATCH"
	ContractModeMismatch     ContractErrorKind = "RECOVERY_MODE_MISMATCH"
	ContractNotResolved      ContractErrorKind = "ACTUATOR_NOT_RESOLVED"
	ContractIllegalReport    ContractErrorKind = "ILLEGAL_REPORT"
)

// ContractError is the typed actuator-contract error. Match a class with
// errors.Is against the Err* sentinels.
type ContractError struct {
	Kind    ContractErrorKind
	FaultID string
	Detail  string
}

var (
	ErrInvalidSpec      = &ContractError{Kind: ContractInvalidSpec}
	ErrInvalidHandle    = &ContractError{Kind: ContractInvalidHandle}
	ErrInvalidWindow    = &ContractError{Kind: ContractInvalidWindow}
	ErrInvalidEvidence  = &ContractError{Kind: ContractInvalidEvidence}
	ErrProviderMismatch = &ContractError{Kind: ContractProviderMismatch}
	ErrModeMismatch     = &ContractError{Kind: ContractModeMismatch}
	ErrNotResolved      = &ContractError{Kind: ContractNotResolved}
	ErrIllegalReport    = &ContractError{Kind: ContractIllegalReport}
)

func (e *ContractError) Error() string {
	return fmt.Sprintf("fault contract %s (fault %q): %s", e.Kind, e.FaultID, e.Detail)
}

func (e *ContractError) Is(target error) bool {
	var t *ContractError
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}

func cloneParams(p map[string]int64) map[string]int64 {
	if p == nil {
		return nil
	}
	out := make(map[string]int64, len(p))
	for k, v := range p {
		out[k] = v
	}

	return out
}

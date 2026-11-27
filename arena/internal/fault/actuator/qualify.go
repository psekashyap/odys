package actuator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Phase tells the traffic hook which side of the fault it is driving.
type Phase string

const (
	PhaseFaulted   Phase = "FAULTED"
	PhaseRecovered Phase = "RECOVERED"
)

// QualificationEnv is everything an exact-ID qualification run needs. The
// registry is the only way to reach the actuator: the harness resolves it
// through Registry.ResolveForQualification and has no gate-free path.
//
// A real run supplies a Resolver over the Kind/provisional target, a Traffic
// hook that drives real load through the affected path, and the wall clock.
// Fake runs (contract tests) prove the harness itself and can only ever
// demonstrate CONTRACT_VERIFIED.
type QualificationEnv struct {
	Registry  *fault.Registry
	Resolver  provider.Resolver
	Ref       provider.Ref
	Now       func() time.Time
	EpisodeID string
	// Params overrides the default fault parameters when non-nil.
	Params map[string]int64
	// FaultTTL is the absolute deadline offset for the fault; default 5m.
	FaultTTL time.Duration
	// Traffic drives load through the affected path for one phase and returns
	// once the phase's observation is complete.
	Traffic func(ctx context.Context, phase Phase) error

	// StabilizeRecovery, when set, runs once after Recover returned and
	// before the formal recovery window opens. It separates dataplane
	// stabilization from control-plane reconciliation: it must observe the
	// affected path settle (never merely sleep), be strictly bounded inside
	// ctx, and fail closed when the path does not settle. It is part of the
	// single qualification attempt, never a retry of it, and its success is
	// not recovery: the formal VerifyRecovery window must still hold. Nil
	// leaves the sequence exactly as before (F1-F5).
	StabilizeRecovery func(ctx context.Context, key provider.MutationKey) (Diagnostic, error)
	// DescribeRecoveryWindow, when set, summarizes the formal recovery
	// window's observations for the failure path only. It never affects the
	// verdict.
	DescribeRecoveryWindow func(ctx context.Context, key provider.MutationKey, w fault.ObservationWindow) Diagnostic
}

// Diagnostic is a structured, non-secret record of one phase of a run. It is
// operator evidence only: it never enters an attestation or a receipt.
type Diagnostic struct {
	Phase  string
	Fields []DiagnosticField
}

// DiagnosticField is one named value of a Diagnostic.
type DiagnosticField struct {
	Name  string
	Value string
}

// Add appends one field.
func (d *Diagnostic) Add(name string, value any) {
	d.Fields = append(d.Fields, DiagnosticField{Name: name, Value: fmt.Sprint(value)})
}

// String renders the diagnostic on one line as phase name=value ....
func (d Diagnostic) String() string {
	out := d.Phase
	for _, f := range d.Fields {
		out += " " + f.Name + "=" + f.Value
	}

	return out
}

// Step is one asserted qualification step and its outcome.
type Step struct {
	Name     string
	Status   string
	Evidence *fault.Evidence
}

// QualificationReport records every step. Passed is true only if every step
// held; a report can only ever support a promotion decision by the user.
type QualificationReport struct {
	ID     string
	Mode   fault.RecoveryMode
	Steps  []Step
	Passed bool
	// Diagnostics are the run's structured phase records (dataplane
	// stabilization, formal recovery failure). They are not steps and never
	// enter the attestation.
	Diagnostics []Diagnostic

	// attestation is set only by an exact-ID run through the
	// QUALIFICATION_HARNESS gate in which every step held.
	attestation Attestation
}

// Attestation returns the harness's own record of a passed F1-F6 run. It is
// absent for a failed run, for a provider-qualification (IMPLEMENTED_
// UNVERIFIED) run and for any report not produced by the harness.
func (r QualificationReport) Attestation() (Attestation, bool) {
	return r.attestation.clone(), r.attestation.valid
}

// Attestation is what a passed exact-ID qualification run observed. Its
// fields are unexported and only the harness constructs a valid one (the zero
// value is invalid), so it is the one input a qualification receipt can be
// issued from: no caller can assemble a "passed" attestation by naming an
// actuator.
type Attestation struct {
	valid      bool
	id         string
	provider   provider.Kind
	operation  provider.Operation
	mode       fault.RecoveryMode
	definition string
	ref        provider.Ref
	episodeID  string
	params     map[string]int64
	steps      []Step
}

func (a Attestation) Valid() bool                      { return a.valid }
func (a Attestation) ActuatorID() string               { return a.id }
func (a Attestation) Provider() provider.Kind          { return a.provider }
func (a Attestation) Operation() provider.Operation    { return a.operation }
func (a Attestation) RecoveryMode() fault.RecoveryMode { return a.mode }
func (a Attestation) DefinitionSHA256() string         { return a.definition }
func (a Attestation) TargetRef() provider.Ref          { return a.ref }
func (a Attestation) EpisodeID() string                { return a.episodeID }
func (a Attestation) Params() map[string]int64         { return cloneInt64s(a.params) }
func (a Attestation) Steps() []Step                    { return a.clone().steps }

func (a Attestation) clone() Attestation {
	out := a
	out.params = cloneInt64s(a.params)
	out.steps = make([]Step, 0, len(a.steps))
	for _, s := range a.steps {
		if s.Evidence != nil {
			ev := *s.Evidence
			ev.Observations = append([]fault.Observation(nil), s.Evidence.Observations...)
			s.Evidence = &ev
		}
		out.steps = append(out.steps, s)
	}

	return out
}

func cloneInt64s(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}

	return out
}

// ReceiptDefinitionSHA256 is the definition digest a receipt binds to, for
// every actuator a receipt may qualify: F1-F6 and the provider actuators
// qualified through the operator opt-in provider path.
func ReceiptDefinitionSHA256(id string) (Definition, string, bool) {
	if def, ok := definitionFor(id); ok {
		return def, definitionDigest(def), true
	}
	if def, ok := unverifiedDefinitionFor(id); ok {
		return def, definitionDigest(def), true
	}

	return Definition{}, "", false
}

// IsProviderActuator reports whether id is one of the provider actuators
// (Kafka, RabbitMQ, MinIO) that start IMPLEMENTED_UNVERIFIED.
func IsProviderActuator(id string) bool {
	_, ok := unverifiedDefinitionFor(id)

	return ok
}

// DefinitionSHA256 identifies the provider capability an F1-F6 actuator
// declares: ID, provider kind, operation, parameter bounds, recovery mode and
// affected signal. A receipt binds to it, so a changed definition invalidates
// earlier qualifications. It is not defined for IMPLEMENTED_UNVERIFIED
// actuators, which no receipt can qualify.
func DefinitionSHA256(id string) (string, bool) {
	def, ok := definitionFor(id)
	if !ok {
		return "", false
	}

	return definitionDigest(def), true
}

func definitionDigest(d Definition) string {
	type bound struct {
		Name string `json:"name"`
		Min  int64  `json:"min"`
		Max  int64  `json:"max"`
	}
	bounds := make([]bound, 0, len(d.Requirements.Params))
	for n, b := range d.Requirements.Params {
		bounds = append(bounds, bound{Name: n, Min: b.Min, Max: b.Max})
	}
	sort.Slice(bounds, func(i, j int) bool { return bounds[i].Name < bounds[j].Name })
	canonical, err := json.Marshal(struct {
		ID             string  `json:"id"`
		Provider       string  `json:"provider"`
		Operation      string  `json:"operation"`
		Params         []bound `json:"params"`
		RecoveryMode   string  `json:"recovery_mode"`
		AffectedSignal string  `json:"affected_signal"`
	}{d.ID, string(d.Requirements.Provider), string(d.Requirements.Operation), bounds, string(d.RecoveryMode), d.AffectedSignal})
	if err != nil {
		panic(err) // fixed struct of strings and integers
	}
	sum := sha256.Sum256(canonical)

	return hex.EncodeToString(sum[:])
}

// Qualification step names.
const (
	StepPrepare          = "prepare"
	StepInject           = "inject"
	StepObserveActuation = "observe_actuation"
	StepObserveEffect    = "observe_effect"
	StepRecover          = "recover"
	StepVerifyRecovery   = "verify_recovery"
)

// StatusDataplaneNotStabilized is the recover step's status when the control
// plane reconciled but the affected path never settled within its bound.
const StatusDataplaneNotStabilized = "DATAPLANE_NOT_STABILIZED"

// StepCleanupRecover is the cleanup a failed or cancelled qualification runs
// to remove the mutation it applied.
const StepCleanupRecover = "cleanup_recover"

// cleanupBudget bounds that cleanup. It is detached from the run's own
// context, because a cancelled or signalled run is exactly when a landed
// mutation must still be removed.
const cleanupBudget = 2 * time.Minute

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
}

// Diagnostic phases.
const (
	PhaseDataplaneStabilization = "dataplane_stabilization"
	PhaseFormalRecovery         = "formal_recovery"
)

// defaultParams picks a value inside each declared bound: the minimum, so a
// default run is the mildest bounded fault.
func defaultParams(d Definition) map[string]int64 {
	p := make(map[string]int64, len(d.Requirements.Params))
	for n, b := range d.Requirements.Params {
		p[n] = b.Min
	}

	return p
}

// Qualify runs the exact-ID qualification sequence for one actuator:
// Prepare, Inject, ObserveActuation, ObserveEffect, Recover, VerifyRecovery.
// It stops at the first failed step and returns the report so far.
func Qualify(ctx context.Context, id string, env QualificationEnv) (QualificationReport, error) {
	def, ok := definitionFor(id)
	if !ok {
		return QualificationReport{ID: id}, fmt.Errorf("qualification: no F1-F6 actuator with exact id %q", id)
	}

	return qualify(ctx, id, def, env, true, func(r *fault.Registry) (fault.Resolved, error) {
		return r.ResolveForQualification(id)
	})
}

// QualifyProviderUnverified runs the same exact-ID sequence for one
// IMPLEMENTED_UNVERIFIED actuator through the registry's provider-
// qualification gate, which requires an operator opt-in bound to that exact
// ID. It is the only legal real-provider path for those actuators. A passing
// run carries an attestation, exactly like F1-F6: the operator's opt-in is
// the promotion decision, and the receipt it may produce is what the episode
// registry later promotes from. The report itself never changes a
// registered state.
func QualifyProviderUnverified(ctx context.Context, id string, optIn fault.OperatorOptIn, env QualificationEnv) (QualificationReport, error) {
	def, ok := unverifiedDefinitionFor(id)
	if !ok {
		return QualificationReport{ID: id}, fmt.Errorf("provider qualification: no IMPLEMENTED_UNVERIFIED actuator with exact id %q", id)
	}

	return qualify(ctx, id, def, env, true, func(r *fault.Registry) (fault.Resolved, error) {
		return r.ResolveForProviderQualification(id, optIn)
	})
}

func qualify(
	ctx context.Context,
	id string,
	def Definition,
	env QualificationEnv,
	attest bool,
	resolve func(*fault.Registry) (fault.Resolved, error),
) (rep QualificationReport, err error) {
	rep = QualificationReport{ID: id}

	if env.Registry == nil || env.Resolver == nil || env.Now == nil || env.Traffic == nil {
		return rep, fmt.Errorf("qualification %s: registry, resolver, clock and traffic hook are required", id)
	}

	// Registry gating is not bypassed: exact ID through the qualification gate.
	res, err := resolve(env.Registry)
	if err != nil {
		return rep, fmt.Errorf("qualification %s: %w", id, err)
	}
	if res.Descriptor().RecoveryMode != def.RecoveryMode || res.Descriptor().Provider != def.Requirements.Provider {
		return rep, fmt.Errorf("qualification %s: registered descriptor differs from the actuator definition", id)
	}
	act := res.Actuator()
	rep.Mode = def.RecoveryMode

	ph, err := env.Resolver.Resolve(ctx, env.Ref)
	if err != nil {
		return rep, fmt.Errorf("qualification %s: resolve target: %w", id, err)
	}

	episodeID := env.EpisodeID
	if episodeID == "" {
		episodeID = "ep-qualify"
	}
	ttl := env.FaultTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	params := env.Params
	if params == nil {
		params = defaultParams(def)
	}

	step := func(name, status string, ev *fault.Evidence) {
		rep.Steps = append(rep.Steps, Step{Name: name, Status: status, Evidence: ev})
	}
	fail := func(name string, format string, args ...any) (QualificationReport, error) {
		return rep, fmt.Errorf("qualification %s step %s: %s", id, name, fmt.Sprintf(format, args...))
	}

	spec := fault.FaultSpec{
		EpisodeID:      episodeID,
		FaultID:        id,
		IdempotencyKey: fault.IdempotencyKeyFor(episodeID, id),
		Params:         params,
		Deadline:       env.Now().Add(ttl),
	}
	h, err := act.Prepare(ctx, spec, ph)
	if err != nil {
		return fail(StepPrepare, "%v", err)
	}
	if h.RecoveryMode != def.RecoveryMode {
		return fail(StepPrepare, "handle mode %s, want %s", h.RecoveryMode, def.RecoveryMode)
	}
	step(StepPrepare, "OK", nil)

	boundaryIdentity := ""
	boundaryIdentityKnown := false
	var st episode.ActuationStatus
	if boundary, ok := act.(fault.BoundaryActuator); ok {
		injected, injectErr := boundary.InjectAtBoundary(ctx, h)
		st, err = injected.Status, injectErr
		boundaryIdentity, boundaryIdentityKnown = injected.TargetIdentity, injected.TargetIdentityKnown
	} else {
		st, err = act.Inject(ctx, h)
	}
	// Inject may have landed even when it reports an error or an
	// unverifiable status, so from here on the mutation is this run's to
	// remove however the run ends (DB5-005).
	mutated := true
	recovered := false
	defer func() {
		if !mutated || recovered {
			return
		}
		cctx, cancel := cleanupContext(ctx)
		defer cancel()

		cerr := act.Recover(cctx, h)
		status := "OK"
		if cerr == nil {
			// Removal is claimed only when the target reports the mutation
			// is no longer there.
			if as, _, oerr := act.ObserveActuation(cctx, h); oerr != nil {
				cerr = oerr
			} else if as != episode.ActuationNotApplied {
				cerr = fmt.Errorf("the target still reports the fault as %s", as)
			}
		}
		if cerr != nil {
			status = "FAILED"
			// A cleanup failure never replaces the failure that caused it:
			// both are reported, and the run cannot pass.
			err = errors.Join(err, fmt.Errorf("qualification %s cleanup: %w", id, cerr))
			rep.Passed = false
		}
		rep.Steps = append(rep.Steps, Step{Name: StepCleanupRecover, Status: status})
	}()

	if err != nil {
		return fail(StepInject, "%v", err)
	}
	step(StepInject, string(st), nil)
	if st != episode.ActuationApplied {
		return fail(StepInject, "status %s, want %s", st, episode.ActuationApplied)
	}

	as, aev, err := act.ObserveActuation(ctx, h)
	if err != nil {
		return fail(StepObserveActuation, "%v", err)
	}
	step(StepObserveActuation, string(as), &aev)
	if as != episode.ActuationApplied {
		return fail(StepObserveActuation, "status %s, want %s", as, episode.ActuationApplied)
	}
	if mutationIdentityChanged(boundaryIdentity, boundaryIdentityKnown, aev.TargetIdentity) {
		return fail(StepObserveActuation, "target identity is not continuous with Apply")
	}

	win, err := observe(ctx, env, PhaseFaulted)
	if err != nil {
		return fail(StepObserveEffect, "%v", err)
	}
	es, eev, err := act.ObserveEffect(ctx, h, win)
	if err != nil {
		return fail(StepObserveEffect, "%v", err)
	}
	step(StepObserveEffect, string(es), &eev)
	if es != episode.EffectObserved {
		return fail(StepObserveEffect, "status %s, want %s", es, episode.EffectObserved)
	}
	if mutationIdentityChanged(boundaryIdentity, boundaryIdentityKnown, eev.TargetIdentity) {
		return fail(StepObserveEffect, "target identity is not continuous with Apply")
	}

	if err := act.Recover(ctx, h); err != nil {
		return fail(StepRecover, "%v", err)
	}
	// Control-plane reconciliation is done; the formal window may open only
	// once the dataplane has been observed to settle. A failure here is the
	// recovery not having begun, never a recovery, and there is no retry.
	if env.StabilizeRecovery != nil {
		diag, err := env.StabilizeRecovery(ctx, h.IdempotencyKey)
		rep.Diagnostics = append(rep.Diagnostics, diag)
		if err != nil {
			step(StepRecover, StatusDataplaneNotStabilized, nil)

			return fail(StepRecover, "%v [%s]", err, diag)
		}
	}
	step(StepRecover, "OK", nil)
	recovered = true

	win, err = observe(ctx, env, PhaseRecovered)
	if err != nil {
		return fail(StepVerifyRecovery, "%v", err)
	}
	rs, rev, err := act.VerifyRecovery(ctx, h, win)
	if err != nil {
		return fail(StepVerifyRecovery, "%v", err)
	}
	step(StepVerifyRecovery, string(rs), &rev)
	if rs != episode.RecoveryRecovered {
		diag := recoveryDiagnostic(ctx, env, h.IdempotencyKey, win, rev)
		rep.Diagnostics = append(rep.Diagnostics, diag)

		return fail(StepVerifyRecovery, "outcome %s, want %s [%s]", rs, episode.RecoveryRecovered, diag)
	}
	if mutationIdentityChanged(boundaryIdentity, boundaryIdentityKnown, rev.TargetIdentity) {
		return fail(StepVerifyRecovery, "target identity is not continuous with Apply")
	}

	rep.Passed = true
	if attest && (res.Gate() == fault.GateQualification || res.Gate() == fault.GateProviderQualification) {
		rep.attestation = Attestation{
			valid: true, id: id, provider: def.Requirements.Provider, operation: def.Requirements.Operation,
			mode: def.RecoveryMode, definition: definitionDigest(def), ref: ph.Ref(), episodeID: episodeID,
			params: cloneInt64s(params), steps: rep.Steps,
		}.clone()
	}

	return rep, nil
}

func mutationIdentityChanged(boundary string, known bool, observed string) bool {
	if !known {
		return observed != ""
	}

	return boundary != "" && observed != "" && boundary != observed
}

// recoveryDiagnostic records why a formal recovery window failed: the
// verdict's own observations plus, when the environment can describe the
// window, its per-probe detail.
func recoveryDiagnostic(ctx context.Context, env QualificationEnv, key provider.MutationKey, w fault.ObservationWindow, ev fault.Evidence) Diagnostic {
	d := Diagnostic{Phase: PhaseFormalRecovery}
	if env.DescribeRecoveryWindow != nil {
		d = env.DescribeRecoveryWindow(ctx, key, w)
		d.Phase = PhaseFormalRecovery
	}
	d.Add("window_ms", w.End.Sub(w.Start).Milliseconds())
	for _, o := range ev.Observations {
		d.Add("verdict_"+o.Signal, o.Value)
	}

	return d
}

// observe runs the traffic hook and returns the window it spanned.
func observe(ctx context.Context, env QualificationEnv, phase Phase) (fault.ObservationWindow, error) {
	start := env.Now()
	if err := env.Traffic(ctx, phase); err != nil {
		return fault.ObservationWindow{}, fmt.Errorf("traffic %s: %w", phase, err)
	}
	w := fault.ObservationWindow{Start: start, End: env.Now()}
	if err := w.Validate(); err != nil {
		return w, fmt.Errorf("traffic %s produced no observation window: %w", phase, err)
	}

	return w, nil
}

func unverifiedDefinitionFor(id string) (Definition, bool) {
	for _, r := range UnverifiedRegistrations() {
		if r.Definition.ID == id {
			return r.Definition, true
		}
	}

	return Definition{}, false
}

func definitionFor(id string) (Definition, bool) {
	for _, r := range Registrations() {
		if r.Definition.ID == id {
			return r.Definition, true
		}
	}

	return Definition{}, false
}

// Exact-ID harnesses, one per actuator. Each pins its own ID so a run can
// never resolve a different actuator.
func QualifyF1(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorPodCrash, env)
}

func QualifyF2(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorServiceLatency, env)
}

func QualifyF3(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorErrorRate, env)
}

func QualifyF4(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorPostgresLock, env)
}

func QualifyF5(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorRedisLatency, env)
}

func QualifyF6(ctx context.Context, env QualificationEnv) (QualificationReport, error) {
	return Qualify(ctx, ActuatorBadDeploy, env)
}

// Exact-ID provider-qualification harnesses. Each pins its own ID.
func QualifyKafkaConsumerSlowdown(ctx context.Context, optIn fault.OperatorOptIn, env QualificationEnv) (QualificationReport, error) {
	return QualifyProviderUnverified(ctx, ActuatorKafkaConsumerSlowdown, optIn, env)
}

func QualifyRabbitConsumerSlowdown(ctx context.Context, optIn fault.OperatorOptIn, env QualificationEnv) (QualificationReport, error) {
	return QualifyProviderUnverified(ctx, ActuatorRabbitConsumerSlowdown, optIn, env)
}

func QualifyMinIOLatency(ctx context.Context, optIn fault.OperatorOptIn, env QualificationEnv) (QualificationReport, error) {
	return QualifyProviderUnverified(ctx, ActuatorMinIOLatency, optIn, env)
}

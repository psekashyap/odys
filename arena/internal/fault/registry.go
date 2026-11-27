package fault

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// QualificationState is how far an actuator has been proven.
type QualificationState string

const (
	// ContractVerified: compiles and passes the generic fake contract suite;
	// never proven against a real provider.
	ContractVerified QualificationState = "CONTRACT_VERIFIED"
	// ImplementedUnverified: provider plumbing exists but the provider call
	// has never been executed or qualified.
	ImplementedUnverified QualificationState = "IMPLEMENTED_UNVERIFIED"
	// Qualified: proven against a real provider.
	Qualified QualificationState = "QUALIFIED"
)

var knownQualificationStates = map[QualificationState]bool{
	ContractVerified:      true,
	ImplementedUnverified: true,
	Qualified:             true,
}

func (s QualificationState) Valid() bool { return knownQualificationStates[s] }

// Gate names one of the four, and only four, paths to an actuator.
type Gate string

const (
	// GateEpisodePlan is ordinary EpisodePlan selection and admission.
	GateEpisodePlan Gate = "EPISODE_PLAN"
	// GateQualification is the normal qualification harness, by exact ID.
	GateQualification Gate = "QUALIFICATION_HARNESS"
	// GateProviderQualification is the provider-qualification path, by
	// exact ID, with explicit operator opt-in. Never reachable from a plan.
	GateProviderQualification Gate = "PROVIDER_QUALIFICATION"
	// GateFactoryEpisode is FACTORY episode selection: the EpisodePlan path of
	// a registry built by NewFactoryRegistry. It admits the contract-verified
	// F1-F6 actuators without a Gate-A receipt (FACTORY makes no qualification
	// claim; the caller checks capability, parameters, target, binding and
	// duration directly). An IMPLEMENTED_UNVERIFIED provider actuator is
	// admitted only with an explicit operator opt-in for that exact ID given
	// to NewFactoryRegistry (never by default, never by a receipt).
	GateFactoryEpisode Gate = "FACTORY_EPISODE"
)

// gateAdmits is the complete gating policy as data.
var gateAdmits = map[Gate]map[QualificationState]bool{
	GateEpisodePlan: {
		Qualified: true,
	},
	GateQualification: {
		ContractVerified: true,
		Qualified:        true, // re-qualification
	},
	GateProviderQualification: {
		ImplementedUnverified: true,
	},
	GateFactoryEpisode: {
		ContractVerified: true,
		Qualified:        true,
	},
}

// Descriptor is what an actuator declares at registration. RecoveryMode is
// declared here and nowhere inferred.
type Descriptor struct {
	ID            string
	Provider      provider.Kind
	RecoveryMode  RecoveryMode
	Qualification QualificationState
}

func (d Descriptor) Validate() error {
	bad := func(detail string) error {
		return &RegistryError{Kind: RegistryInvalidDescriptor, ID: d.ID, Detail: detail}
	}

	if !episode.ValidFaultID(d.ID) {
		return bad("invalid actuator id")
	}
	if !d.Provider.Valid() {
		return bad("invalid provider kind")
	}
	if !d.RecoveryMode.Valid() {
		return bad(fmt.Sprintf("recovery mode %q is not declared", d.RecoveryMode))
	}
	if !d.Qualification.Valid() {
		return bad(fmt.Sprintf("unknown qualification state %q", d.Qualification))
	}

	return nil
}

// Resolved is an actuator obtained through a gate. Its fields are
// unexported: the only way to hold a usable Resolved is to pass a gate.
type Resolved struct {
	desc Descriptor
	act  Actuator
	gate Gate
}

func (r Resolved) Descriptor() Descriptor { return r.desc }
func (r Resolved) Actuator() Actuator     { return r.act }
func (r Resolved) Gate() Gate             { return r.gate }

// OperatorOptIn is the explicit operator consent the provider-qualification
// path requires. It is bound to one exact actuator ID; its zero value is not
// consent.
type OperatorOptIn struct {
	operator   string
	actuatorID string
}

var operatorPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

func NewOperatorOptIn(operator, actuatorID string) (OperatorOptIn, error) {
	if !operatorPattern.MatchString(operator) || !episode.ValidFaultID(actuatorID) {
		return OperatorOptIn{}, &RegistryError{
			Kind:   RegistryOptInRequired,
			ID:     actuatorID,
			Gate:   GateProviderQualification,
			Detail: "opt-in needs a named operator and an exact actuator id",
		}
	}

	return OperatorOptIn{operator: operator, actuatorID: actuatorID}, nil
}

func (o OperatorOptIn) Operator() string { return o.operator }

// Registry holds every registered actuator with its declared qualification
// state. Its exported method set is pinned by TestRegistryMethodSetIsPinned:
// there is no enumeration of actuators and no gate-free lookup.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]Resolved
	// episodeGate is the gate SelectForEpisode and AdmitPlan apply. It is
	// fixed at construction: GateEpisodePlan (NewRegistry, QUALIFY / Gate B)
	// or GateFactoryEpisode (NewFactoryRegistry). Nothing changes it later.
	episodeGate Gate
	// factoryOptIn: the exact provider actuator IDs an operator opted in to
	// for FACTORY episodes (NewFactoryRegistry only).
	factoryOptIn map[string]string
}

func NewRegistry() *Registry {
	return &Registry{entries: map[string]Resolved{}, episodeGate: GateEpisodePlan}
}

// NewFactoryRegistry is the FACTORY episode registry: its EpisodePlan
// selection goes through GateFactoryEpisode instead of GateEpisodePlan.
// Descriptors keep their declared state (no actuator is promoted), and every
// Resolved it yields carries GateFactoryEpisode, so a FACTORY selection is
// never mistaken for a qualified one.
func NewFactoryRegistry(optIns ...OperatorOptIn) *Registry {
	r := &Registry{entries: map[string]Resolved{}, episodeGate: GateFactoryEpisode, factoryOptIn: map[string]string{}}
	for _, o := range optIns {
		if o.operator != "" && o.actuatorID != "" {
			r.factoryOptIn[o.actuatorID] = o.operator
		}
	}

	return r
}

// EpisodeGate reports which gate this registry's EpisodePlan path applies.
func (r *Registry) EpisodeGate() Gate { return r.episodeGate }

func (r *Registry) Register(d Descriptor, a Actuator) error {
	if err := d.Validate(); err != nil {
		return err
	}
	if a == nil {
		return &RegistryError{Kind: RegistryInvalidDescriptor, ID: d.ID, Detail: "nil actuator"}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.entries[d.ID]; ok {
		return &RegistryError{Kind: RegistryDuplicate, ID: d.ID, Detail: "already registered"}
	}
	r.entries[d.ID] = Resolved{desc: d, act: a}

	return nil
}

// Descriptor returns registration metadata only; it never yields an actuator.
func (r *Registry) Descriptor(id string) (Descriptor, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	e, ok := r.entries[id]
	if !ok {
		return Descriptor{}, unknownActuator(id, "")
	}

	return e.desc, nil
}

// QualifiedIDs lists the IDs ordinary EpisodePlans may schedule.
func (r *Registry) QualifiedIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var ids []string
	for id, e := range r.entries {
		if gateAdmits[GateEpisodePlan][e.desc.Qualification] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	return ids
}

// SelectForEpisode is ordinary selection through the registry's episode gate:
// QUALIFIED only for NewRegistry; CONTRACT_VERIFIED or QUALIFIED for
// NewFactoryRegistry.
func (r *Registry) SelectForEpisode(id string) (Resolved, error) {
	return r.through(r.episodeGate, id)
}

// ResolveForQualification is the normal qualification harness. It resolves
// one exact ID and admits CONTRACT_VERIFIED (and QUALIFIED for
// re-qualification), never IMPLEMENTED_UNVERIFIED.
func (r *Registry) ResolveForQualification(id string) (Resolved, error) {
	return r.through(GateQualification, id)
}

// ResolveForProviderQualification resolves one exact IMPLEMENTED_UNVERIFIED
// actuator for provider qualification. It requires an operator opt-in bound
// to that same ID. Nothing on the EpisodePlan path reaches it.
func (r *Registry) ResolveForProviderQualification(id string, optIn OperatorOptIn) (Resolved, error) {
	if optIn.operator == "" || optIn.actuatorID != id {
		return Resolved{}, &RegistryError{
			Kind:   RegistryOptInRequired,
			ID:     id,
			Gate:   GateProviderQualification,
			Detail: "explicit operator opt-in for this exact id is required",
		}
	}

	return r.through(GateProviderQualification, id)
}

func (r *Registry) through(gate Gate, id string) (Resolved, error) {
	r.mu.RLock()
	e, ok := r.entries[id]
	r.mu.RUnlock()

	if !ok {
		return Resolved{}, unknownActuator(id, gate)
	}
	optedIn := gate == GateFactoryEpisode && gate == r.episodeGate && e.desc.Qualification == ImplementedUnverified &&
		r.factoryOptIn[id] != ""
	if !gateAdmits[gate][e.desc.Qualification] && !optedIn {
		return Resolved{}, &RegistryError{
			Kind:   RegistryQualificationRejected,
			ID:     id,
			State:  e.desc.Qualification,
			Gate:   gate,
			Detail: "qualification state not admitted by this gate",
		}
	}
	e.gate = gate

	return e, nil
}

// AdmittedPlan is an EpisodePlan that passed structural validation and
// registry admission. Only Registry.AdmitPlan constructs one.
type AdmittedPlan struct {
	plan      episode.EpisodePlan
	actuators map[string]Resolved
}

// AdmitPlan is EpisodePlan admission. It first runs the unchanged CP2
// structural Validate, then gates every scheduled fault ID through the
// registry's episode gate (GateEpisodePlan: QUALIFIED only; or, for a
// NewFactoryRegistry, GateFactoryEpisode). Validate stays structural; admission is
// qualification gating only.
func (r *Registry) AdmitPlan(p episode.EpisodePlan) (AdmittedPlan, error) {
	if err := p.Validate(); err != nil {
		return AdmittedPlan{}, err
	}

	actuators := make(map[string]Resolved, len(p.Faults))
	for _, f := range p.Faults {
		res, err := r.SelectForEpisode(f.FaultID)
		if err != nil {
			return AdmittedPlan{}, err
		}
		actuators[f.FaultID] = res
	}

	p.Faults = append([]episode.FaultSchedule(nil), p.Faults...)

	return AdmittedPlan{plan: p, actuators: actuators}, nil
}

func (a AdmittedPlan) Plan() episode.EpisodePlan {
	p := a.plan
	p.Faults = append([]episode.FaultSchedule(nil), a.plan.Faults...)

	return p
}

func (a AdmittedPlan) Actuator(faultID string) (Resolved, bool) {
	res, ok := a.actuators[faultID]

	return res, ok
}

func (a AdmittedPlan) NewEpisode() (*episode.Episode, error) {
	if a.plan.ID == "" {
		return nil, &RegistryError{Kind: RegistryQualificationRejected, Gate: GateEpisodePlan, Detail: "plan was not admitted"}
	}

	return a.plan.NewEpisode()
}

type RegistryErrorKind string

const (
	RegistryUnknownActuator       RegistryErrorKind = "UNKNOWN_ACTUATOR"
	RegistryQualificationRejected RegistryErrorKind = "QUALIFICATION_REJECTED"
	RegistryOptInRequired         RegistryErrorKind = "OPERATOR_OPT_IN_REQUIRED"
	RegistryDuplicate             RegistryErrorKind = "DUPLICATE_ACTUATOR"
	RegistryInvalidDescriptor     RegistryErrorKind = "INVALID_DESCRIPTOR"
)

// RegistryError is the typed registry/gating error. Match a class with
// errors.Is against the Err* sentinels.
type RegistryError struct {
	Kind   RegistryErrorKind
	ID     string
	State  QualificationState
	Gate   Gate
	Detail string
}

var (
	ErrUnknownActuator       = &RegistryError{Kind: RegistryUnknownActuator}
	ErrQualificationRejected = &RegistryError{Kind: RegistryQualificationRejected}
	ErrOptInRequired         = &RegistryError{Kind: RegistryOptInRequired}
	ErrDuplicateActuator     = &RegistryError{Kind: RegistryDuplicate}
	ErrInvalidDescriptor     = &RegistryError{Kind: RegistryInvalidDescriptor}
)

func unknownActuator(id string, gate Gate) error {
	return &RegistryError{Kind: RegistryUnknownActuator, ID: id, Gate: gate, Detail: "no actuator registered under this exact id"}
}

func (e *RegistryError) Error() string {
	return fmt.Sprintf("fault registry %s (actuator %q, state %q, gate %q): %s", e.Kind, e.ID, e.State, e.Gate, e.Detail)
}

func (e *RegistryError) Is(target error) bool {
	var t *RegistryError
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}

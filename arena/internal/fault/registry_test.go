package fault

import (
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

const (
	idQualified   = "F-TEST-QUALIFIED"
	idContract    = "F-TEST-CONTRACT"
	idUnverified  = "F-TEST-UNVERIFIED"
	idQualified2  = "F-TEST-QUALIFIED-TWO"
	testOperator  = "operator.alice"
	unknownFaultT = "F-TEST-UNKNOWN"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()

	r := NewRegistry()
	for id, state := range map[string]QualificationState{
		idQualified:  Qualified,
		idQualified2: Qualified,
		idContract:   ContractVerified,
		idUnverified: ImplementedUnverified,
	} {
		d := Descriptor{ID: id, Provider: provider.KindRedis, RecoveryMode: ControllerReconcile, Qualification: state}
		if err := r.Register(d, newRef(id, provider.KindRedis, ControllerReconcile, ContractEnv{}, flawNone)); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}

	return r
}

func faultedPlan(ids ...string) episode.EpisodePlan {
	p := episode.EpisodePlan{
		ID:                "plan-1",
		Arm:               episode.ArmFaulted,
		Traffic:           trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10},
		ObservationWindow: 10 * time.Minute,
	}
	for _, id := range ids {
		p.Faults = append(p.Faults, episode.FaultSchedule{FaultID: id, Offset: time.Minute, TTL: time.Minute, Expected: episode.ExpectedRequired})
	}
	if len(ids) >= 2 {
		p.Relationship = episode.RelationshipIndependent
	}

	return p
}

func expectRegistryError(t *testing.T, err error, kind RegistryErrorKind, sentinel error) *RegistryError {
	t.Helper()

	var re *RegistryError
	if !errors.As(err, &re) || re.Kind != kind || !errors.Is(err, sentinel) {
		t.Fatalf("error %v, want typed %s", err, kind)
	}

	return re
}

func TestAdmitPlanAcceptsQualified(t *testing.T) {
	r := testRegistry(t)

	admitted, err := r.AdmitPlan(faultedPlan(idQualified, idQualified2))
	if err != nil {
		t.Fatalf("AdmitPlan: %v", err)
	}
	for _, id := range []string{idQualified, idQualified2} {
		res, ok := admitted.Actuator(id)
		if !ok || res.Gate() != GateEpisodePlan || res.Descriptor().Qualification != Qualified || res.Actuator() == nil {
			t.Fatalf("admitted %s: %+v %v", id, res.Descriptor(), ok)
		}
	}
	ep, err := admitted.NewEpisode()
	if err != nil || ep == nil {
		t.Fatalf("admitted NewEpisode: %v", err)
	}
}

func TestAdmitPlanRejectsContractVerified(t *testing.T) {
	r := testRegistry(t)

	_, err := r.AdmitPlan(faultedPlan(idContract))
	re := expectRegistryError(t, err, RegistryQualificationRejected, ErrQualificationRejected)
	if re.ID != idContract || re.State != ContractVerified || re.Gate != GateEpisodePlan {
		t.Fatalf("error fields %+v", re)
	}
}

func TestAdmitPlanRejectsImplementedUnverified(t *testing.T) {
	r := testRegistry(t)

	_, err := r.AdmitPlan(faultedPlan(idUnverified))
	re := expectRegistryError(t, err, RegistryQualificationRejected, ErrQualificationRejected)
	if re.State != ImplementedUnverified || re.Gate != GateEpisodePlan {
		t.Fatalf("error fields %+v", re)
	}

	// One unqualified fault poisons an otherwise qualified plan.
	_, err = r.AdmitPlan(faultedPlan(idQualified, idUnverified))
	expectRegistryError(t, err, RegistryQualificationRejected, ErrQualificationRejected)
}

func TestAdmitPlanRejectsUnknownActuator(t *testing.T) {
	r := testRegistry(t)

	_, err := r.AdmitPlan(faultedPlan(unknownFaultT))
	re := expectRegistryError(t, err, RegistryUnknownActuator, ErrUnknownActuator)
	if re.ID != unknownFaultT {
		t.Fatalf("error fields %+v", re)
	}
}

// Admission runs the CP2 structural Validate unchanged, first, and
// Validate itself never consults a registry.
func TestAdmitPlanKeepsValidateStructural(t *testing.T) {
	r := testRegistry(t)

	unregistered := faultedPlan(unknownFaultT)
	if err := unregistered.Validate(); err != nil {
		t.Fatalf("Validate consulted qualification: %v", err)
	}

	malformed := faultedPlan(idUnverified)
	malformed.Arm = episode.ArmHealthy
	malformed.Variant = episode.VariantSteady
	_, err := r.AdmitPlan(malformed)
	if !errors.Is(err, episode.ErrHealthyPlanWithFaults) {
		t.Fatalf("structural error must win over gating: %v", err)
	}
	var re *RegistryError
	if errors.As(err, &re) {
		t.Fatalf("structural failure reported as registry error: %v", err)
	}
}

func TestAdmitPlanHealthyArm(t *testing.T) {
	healthy := episode.EpisodePlan{
		ID:                "healthy-1",
		Arm:               episode.ArmHealthy,
		Variant:           episode.VariantSteady,
		Traffic:           trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10},
		ObservationWindow: 10 * time.Minute,
	}

	admitted, err := NewRegistry().AdmitPlan(healthy)
	if err != nil {
		t.Fatalf("healthy plan: %v", err)
	}
	if _, err := admitted.NewEpisode(); err != nil {
		t.Fatalf("healthy NewEpisode: %v", err)
	}
}

func TestAdmittedPlanIsOnlyRegistryConstructed(t *testing.T) {
	if _, err := (AdmittedPlan{}).NewEpisode(); !errors.Is(err, ErrQualificationRejected) {
		t.Fatalf("zero AdmittedPlan built an episode: %v", err)
	}

	typ := reflect.TypeOf(AdmittedPlan{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).IsExported() {
			t.Fatalf("AdmittedPlan exposes field %s", typ.Field(i).Name)
		}
	}
	typ = reflect.TypeOf(Resolved{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).IsExported() {
			t.Fatalf("Resolved exposes field %s", typ.Field(i).Name)
		}
	}

	r := testRegistry(t)
	admitted, err := r.AdmitPlan(faultedPlan(idQualified))
	if err != nil {
		t.Fatal(err)
	}
	p := admitted.Plan()
	p.Faults[0].FaultID = idUnverified
	if res, ok := admitted.Actuator(idQualified); !ok || admitted.Plan().Faults[0].FaultID != idQualified || res.Descriptor().ID != idQualified {
		t.Fatal("mutating a returned plan changed the admitted plan")
	}
}

func TestQualificationHarnessExactIDAcceptsContractVerified(t *testing.T) {
	r := testRegistry(t)

	res, err := r.ResolveForQualification(idContract)
	if err != nil {
		t.Fatalf("ResolveForQualification(CONTRACT_VERIFIED): %v", err)
	}
	if res.Gate() != GateQualification || res.Descriptor().Qualification != ContractVerified {
		t.Fatalf("resolved %+v via %s", res.Descriptor(), res.Gate())
	}
	if _, err := r.ResolveForQualification(idQualified); err != nil {
		t.Fatalf("re-qualification of QUALIFIED: %v", err)
	}

	_, err = r.ResolveForQualification(idUnverified)
	re := expectRegistryError(t, err, RegistryQualificationRejected, ErrQualificationRejected)
	if re.Gate != GateQualification || re.State != ImplementedUnverified {
		t.Fatalf("error fields %+v", re)
	}
}

// The qualification harness resolves one exact ID and nothing else: no
// normalisation, no prefix, no pattern, no enumeration.
func TestQualificationHarnessIsNotAGeneralSelector(t *testing.T) {
	r := testRegistry(t)

	for _, id := range []string{
		"", "f-test-contract", " F-TEST-CONTRACT", "F-TEST-CONTRACT ", "F-TEST", "F-TEST-*",
		"F-TEST-CONTRAC", "F-TEST-CONTRACT-", ".*", "*", "CONTRACT_VERIFIED",
	} {
		_, err := r.ResolveForQualification(id)
		expectRegistryError(t, err, RegistryUnknownActuator, ErrUnknownActuator)
	}

	if got := r.QualifiedIDs(); !reflect.DeepEqual(got, []string{idQualified, idQualified2}) {
		t.Fatalf("QualifiedIDs = %v, want only QUALIFIED ids", got)
	}
}

func TestProviderQualificationRequiresOperatorOptIn(t *testing.T) {
	r := testRegistry(t)

	_, err := r.ResolveForProviderQualification(idUnverified, OperatorOptIn{})
	expectRegistryError(t, err, RegistryOptInRequired, ErrOptInRequired)

	other, err := NewOperatorOptIn(testOperator, idQualified)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.ResolveForProviderQualification(idUnverified, other)
	expectRegistryError(t, err, RegistryOptInRequired, ErrOptInRequired)

	for _, bad := range [][2]string{{"", idUnverified}, {"Operator Alice", idUnverified}, {testOperator, ""}, {testOperator, "not-an-id"}} {
		_, err := NewOperatorOptIn(bad[0], bad[1])
		expectRegistryError(t, err, RegistryOptInRequired, ErrOptInRequired)
	}

	optIn, err := NewOperatorOptIn(testOperator, idUnverified)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.ResolveForProviderQualification(idUnverified, optIn)
	if err != nil {
		t.Fatalf("opted-in provider qualification: %v", err)
	}
	if res.Gate() != GateProviderQualification || res.Descriptor().Qualification != ImplementedUnverified {
		t.Fatalf("resolved %+v via %s", res.Descriptor(), res.Gate())
	}
	if optIn.Operator() != testOperator {
		t.Fatalf("operator %q", optIn.Operator())
	}

	// The provider path is for IMPLEMENTED_UNVERIFIED only.
	for _, id := range []string{idContract, idQualified} {
		o, err := NewOperatorOptIn(testOperator, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.ResolveForProviderQualification(id, o)
		expectRegistryError(t, err, RegistryQualificationRejected, ErrQualificationRejected)
	}

	unknown, err := NewOperatorOptIn(testOperator, unknownFaultT)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.ResolveForProviderQualification(unknownFaultT, unknown)
	expectRegistryError(t, err, RegistryUnknownActuator, ErrUnknownActuator)
}

func TestImplementedUnverifiedCannotEnterEpisodePlan(t *testing.T) {
	r := testRegistry(t)

	if _, err := r.SelectForEpisode(idUnverified); !errors.Is(err, ErrQualificationRejected) {
		t.Fatalf("SelectForEpisode: %v", err)
	}
	if _, err := r.SelectForEpisode(idContract); !errors.Is(err, ErrQualificationRejected) {
		t.Fatalf("SelectForEpisode(CONTRACT_VERIFIED): %v", err)
	}
	for _, p := range []episode.EpisodePlan{
		faultedPlan(idUnverified),
		faultedPlan(idQualified, idUnverified),
		faultedPlan(idUnverified, idQualified),
	} {
		if _, err := r.AdmitPlan(p); !errors.Is(err, ErrQualificationRejected) {
			t.Fatalf("AdmitPlan(%v): %v", p.Faults, err)
		}
	}
	for _, id := range r.QualifiedIDs() {
		if id == idUnverified || id == idContract {
			t.Fatalf("QualifiedIDs lists %s", id)
		}
	}

	// Structurally, no ordinary path can carry an operator opt-in.
	optInType := reflect.TypeOf(OperatorOptIn{})
	for _, name := range []string{"SelectForEpisode", "AdmitPlan", "QualifiedIDs", "ResolveForQualification"} {
		m, ok := reflect.TypeOf(r).MethodByName(name)
		if !ok {
			t.Fatalf("missing method %s", name)
		}
		for i := 0; i < m.Type.NumIn(); i++ {
			if m.Type.In(i) == optInType {
				t.Fatalf("%s accepts an operator opt-in", name)
			}
		}
	}
}

// TestRegistryMethodSetIsPinned makes "no general unqualified selection
// path" permanent: adding any exported registry method, or any new way to
// obtain a Resolved, fails here and forces a gating review.
func TestRegistryMethodSetIsPinned(t *testing.T) {
	want := []string{
		"AdmitPlan", "Descriptor", "EpisodeGate", "QualifiedIDs", "Register",
		"ResolveForProviderQualification", "ResolveForQualification", "SelectForEpisode",
	}

	typ := reflect.TypeOf(&Registry{})
	var got []string
	resolvedType := reflect.TypeOf(Resolved{})
	var gates []string
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		got = append(got, m.Name)
		for j := 0; j < m.Type.NumOut(); j++ {
			if m.Type.Out(j) == resolvedType {
				gates = append(gates, m.Name)
			}
		}
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Registry methods %v, want exactly %v", got, want)
	}
	wantGates := []string{"ResolveForProviderQualification", "ResolveForQualification", "SelectForEpisode"}
	if !reflect.DeepEqual(gates, wantGates) {
		t.Fatalf("methods yielding Resolved %v, want exactly the three gates %v", gates, wantGates)
	}
}

func TestGatePolicyMatrix(t *testing.T) {
	want := map[Gate]map[QualificationState]bool{
		GateEpisodePlan:           {Qualified: true, ContractVerified: false, ImplementedUnverified: false},
		GateQualification:         {Qualified: true, ContractVerified: true, ImplementedUnverified: false},
		GateProviderQualification: {Qualified: false, ContractVerified: false, ImplementedUnverified: true},
		GateFactoryEpisode:        {Qualified: true, ContractVerified: true, ImplementedUnverified: false},
	}
	if len(gateAdmits) != len(want) {
		t.Fatalf("%d gates, want %d", len(gateAdmits), len(want))
	}
	for gate, states := range want {
		for state, admit := range states {
			if gateAdmits[gate][state] != admit {
				t.Errorf("gate %s state %s admit=%v, want %v", gate, state, gateAdmits[gate][state], admit)
			}
		}
	}
	if len(knownQualificationStates) != 3 {
		t.Fatalf("%d qualification states, want exactly 3", len(knownQualificationStates))
	}
}

func TestRegisterValidatesDeclaration(t *testing.T) {
	act := newRef(idQualified, provider.KindRedis, ControllerReconcile, ContractEnv{}, flawNone)
	good := Descriptor{ID: idQualified, Provider: provider.KindRedis, RecoveryMode: ControllerReconcile, Qualification: Qualified}

	bad := map[string]Descriptor{}
	d := good
	d.ID = "bad id"
	bad["id"] = d
	d = good
	d.Provider = "Redis!"
	bad["provider"] = d
	d = good
	d.RecoveryMode = ""
	bad["undeclared recovery mode"] = d
	d = good
	d.RecoveryMode = "SELF_HEALING"
	bad["unknown recovery mode"] = d
	d = good
	d.Qualification = "MOSTLY_QUALIFIED"
	bad["qualification"] = d

	for name, d := range bad {
		err := NewRegistry().Register(d, act)
		expectRegistryError(t, err, RegistryInvalidDescriptor, ErrInvalidDescriptor)
		_ = name
	}

	r := NewRegistry()
	expectRegistryError(t, r.Register(good, nil), RegistryInvalidDescriptor, ErrInvalidDescriptor)
	if err := r.Register(good, act); err != nil {
		t.Fatal(err)
	}
	expectRegistryError(t, r.Register(good, act), RegistryDuplicate, ErrDuplicateActuator)

	got, err := r.Descriptor(idQualified)
	if err != nil || got != good {
		t.Fatalf("Descriptor = %+v, %v", got, err)
	}
	_, err = r.Descriptor(unknownFaultT)
	expectRegistryError(t, err, RegistryUnknownActuator, ErrUnknownActuator)
}

func TestRegistryErrorClassesAreDistinct(t *testing.T) {
	sentinels := []error{ErrUnknownActuator, ErrQualificationRejected, ErrOptInRequired, ErrDuplicateActuator, ErrInvalidDescriptor}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) = %v", a, b, errors.Is(a, b))
			}
		}
	}
	// A registry error is never mistaken for a contract or plan error.
	if errors.Is(ErrUnknownActuator, ErrInvalidSpec) || errors.Is(ErrUnknownActuator, episode.ErrMalformedPlan) {
		t.Fatal("registry error matches a foreign class")
	}
}

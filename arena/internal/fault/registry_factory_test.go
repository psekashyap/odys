package fault

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// factoryTestRegistry is testRegistry's actuator set in a NewFactoryRegistry.
func factoryTestRegistry(t *testing.T) *Registry {
	t.Helper()

	r := NewFactoryRegistry()
	for id, state := range map[string]QualificationState{
		idQualified:  Qualified,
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

// TestFactoryRegistryAdmitsContractVerifiedWithoutPromotion: FACTORY admits a
// contract-verified actuator with no receipt, keeps its declared state and
// marks the selection FACTORY_EPISODE, never EPISODE_PLAN.
func TestFactoryRegistryAdmitsContractVerifiedWithoutPromotion(t *testing.T) {
	r := factoryTestRegistry(t)
	if r.EpisodeGate() != GateFactoryEpisode {
		t.Fatalf("episode gate %s", r.EpisodeGate())
	}
	admitted, err := r.AdmitPlan(faultedPlan(idContract))
	if err != nil {
		t.Fatalf("AdmitPlan: %v", err)
	}
	res, ok := admitted.Actuator(idContract)
	if !ok || res.Gate() != GateFactoryEpisode || res.Descriptor().Qualification != ContractVerified {
		t.Fatalf("admitted %+v gate %s ok %v", res.Descriptor(), res.Gate(), ok)
	}
	if ids := r.QualifiedIDs(); len(ids) != 1 || ids[0] != idQualified {
		t.Fatalf("QualifiedIDs %v: a FACTORY registry must not report a contract-verified actuator as qualified", ids)
	}
}

// TestFactoryRegistryAdmitsImplementedUnverified: a provider actuator is
// admitted by FACTORY, alone or in a plan, at its own state (never promoted).
func TestFactoryRegistryAdmitsImplementedUnverified(t *testing.T) {
	r := factoryTestRegistry(t)
	for _, plan := range [][]string{{idUnverified}, {idContract, idUnverified}} {
		admitted, err := r.AdmitPlan(faultedPlan(plan...))
		if err != nil {
			t.Fatalf("AdmitPlan %v: %v", plan, err)
		}
		res, ok := admitted.Actuator(idUnverified)
		if !ok || res.Gate() != GateFactoryEpisode || res.Descriptor().Qualification != ImplementedUnverified {
			t.Fatalf("admitted %+v gate %s ok %v", res.Descriptor(), res.Gate(), ok)
		}
	}
	_, err := r.AdmitPlan(faultedPlan(unknownFaultT))
	expectRegistryError(t, err, RegistryUnknownActuator, ErrUnknownActuator)
}

// TestOrdinaryRegistryIsUnchangedByTheFactoryGate: NewRegistry still applies
// EPISODE_PLAN (QUALIFIED only), so QUALIFY / Gate B keep their meaning.
func TestOrdinaryRegistryIsUnchangedByTheFactoryGate(t *testing.T) {
	r := testRegistry(t)
	if r.EpisodeGate() != GateEpisodePlan {
		t.Fatalf("episode gate %s", r.EpisodeGate())
	}
	if _, err := r.SelectForEpisode(idContract); err == nil {
		t.Fatal("EPISODE_PLAN admitted a contract-verified actuator")
	}
	var zero Registry
	if _, err := zero.SelectForEpisode(idQualified); err == nil {
		t.Fatal("a zero Registry (no episode gate) selected an actuator")
	}
}

// TestFactoryAdmitsProviderActuatorsOnlyThroughTheFactoryGate: an
// IMPLEMENTED_UNVERIFIED actuator is FACTORY-selectable without any opt-in,
// never on an ordinary registry, never through another gate, and never
// becomes QUALIFIED by it.
func TestFactoryAdmitsProviderActuatorsOnlyThroughTheFactoryGate(t *testing.T) {
	reg := func() *Registry {
		r := NewFactoryRegistry()
		d := Descriptor{ID: idUnverified, Provider: provider.KindRedis, RecoveryMode: ControllerReconcile, Qualification: ImplementedUnverified}
		if err := r.Register(d, newRef(idUnverified, provider.KindRedis, ControllerReconcile, ContractEnv{}, flawNone)); err != nil {
			t.Fatal(err)
		}

		return r
	}
	res, err := reg().SelectForEpisode(idUnverified)
	if err != nil || res.Gate() != GateFactoryEpisode || res.Descriptor().Qualification != ImplementedUnverified {
		t.Fatalf("factory selection: %v gate %s state %s", err, res.Gate(), res.Descriptor().Qualification)
	}
	if _, err := reg().ResolveForQualification(idUnverified); err == nil {
		t.Fatal("the FACTORY registry opened the qualification gate")
	}
	if _, err := testRegistry(t).SelectForEpisode(idUnverified); err == nil {
		t.Fatal("the ordinary registry admitted a provider actuator")
	}
	if ids := reg().QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("the FACTORY registry made %v QUALIFIED", ids)
	}
}

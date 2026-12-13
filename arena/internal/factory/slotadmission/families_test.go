package slotadmission_test

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// The nine IDs and family names are DAY9-SOURCE-LINEAGE-MAP.md §4 and the
// "family" carried by the 13 recorded Gate-A attempt bindings.
var wantNine = []struct {
	id, family, kind string
	mode             fault.RecoveryMode
	state            fault.QualificationState
	slot             slotadmission.SlotRule
	params           map[string]actuator.ParamBound
}{
	{"F-POD-CRASH", "POD_CRASH_RESTART", "kubernetes", fault.ControllerReconcile, fault.ContractVerified, slotadmission.SlotNone,
		map[string]actuator.ParamBound{"pod_count": {Min: 1, Max: 1}}},
	{"F-SERVICE-LATENCY", "LATENCY_DEGRADATION", "workload_control", fault.TargetNativeTTL, fault.ContractVerified, slotadmission.SlotNone,
		map[string]actuator.ParamBound{"latency_ms": {Min: 1, Max: 30000}}},
	{"F-ERROR-RATE", "SERVICE_ERROR", "workload_control", fault.TargetNativeTTL, fault.ContractVerified, slotadmission.SlotNone,
		map[string]actuator.ParamBound{"error_ppm": {Min: 1, Max: 1000000}}},
	{"F-PG-LOCK-CONTENTION", "DB_LOCK_CONTENTION", "postgresql", fault.TargetNativeTTL, fault.ContractVerified, slotadmission.SlotDatastore,
		map[string]actuator.ParamBound{"hold_ms": {Min: 100, Max: 300000}, "lock_rows": {Min: 1, Max: 100}}},
	{"F-REDIS-LATENCY", "REDIS_SLOW", "redis", fault.TargetNativeTTL, fault.ContractVerified, slotadmission.SlotDatastore,
		map[string]actuator.ParamBound{"latency_ms": {Min: 1, Max: 10000}}},
	{"F-BAD-DEPLOY", "BAD_DEPLOY", "kubernetes", fault.ControllerReconcile, fault.ContractVerified, slotadmission.SlotNone,
		map[string]actuator.ParamBound{"bad_variant": {Min: 1, Max: 16}, "restore_on_recover": {Min: 1, Max: 1}}},
	{"F-KAFKA-CONSUMER-SLOWDOWN", "KAFKA_CONSUMER_SLOWDOWN", "kafka", fault.ControllerReconcile, fault.ImplementedUnverified, slotadmission.SlotQueueOptional,
		map[string]actuator.ParamBound{"partition": {Min: -1, Max: 1 << 20}}},
	{"F-RABBIT-CONSUMER-SLOWDOWN", "RABBIT_CONSUMER_SLOWDOWN", "rabbitmq", fault.TargetNativeTTL, fault.ImplementedUnverified, slotadmission.SlotQueue,
		map[string]actuator.ParamBound{"delay_ms": {Min: 1, Max: 10000}}},
	{"F-MINIO-LATENCY", "MINIO_LATENCY", "minio", fault.TargetNativeTTL, fault.ImplementedUnverified, slotadmission.SlotDatastore,
		map[string]actuator.ParamBound{"latency_ms": {Min: 1, Max: 10000}}},
}

func TestFamiliesTableIsTheNineFromSource(t *testing.T) {
	fams := slotadmission.Families()
	if len(fams) != len(wantNine) {
		t.Fatalf("%d families, want 9", len(fams))
	}
	defs := map[string]actuator.Registration{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		defs[r.Definition.ID] = r
	}
	if len(defs) != 9 {
		t.Fatalf("source registers %d actuators, the table assumes 9", len(defs))
	}
	for i, w := range wantNine {
		f := fams[i]
		if f.ActuatorID != w.id || f.Family != w.family || f.TargetKind != w.kind || string(f.ProviderKind) != w.kind ||
			f.RecoveryMode != w.mode || f.RegistryState != w.state || f.Slot != w.slot || !reflect.DeepEqual(f.Params, w.params) {
			t.Errorf("family %d = %+v, want %+v", i, f, w)
		}
		if f.LiveEnabled {
			t.Errorf("%s: LiveEnabled must be false on the Day 9 candidate", f.ActuatorID)
		}
		// Read from the registered definition, not copied.
		r := defs[f.ActuatorID]
		d := r.Definition
		if f.Operation != d.Requirements.Operation || f.AffectedSignal != d.AffectedSignal || f.ProviderKind != d.Requirements.Provider ||
			!reflect.DeepEqual(f.Params, d.Requirements.Params) || f.RegistryState != r.Descriptor().Qualification {
			t.Errorf("%s: table differs from the registered definition", f.ActuatorID)
		}
		_, digest, ok := actuator.ReceiptDefinitionSHA256(f.ActuatorID)
		if !ok || f.DefinitionSHA256 != digest || len(digest) != 64 {
			t.Errorf("%s: definition digest %q", f.ActuatorID, f.DefinitionSHA256)
		}
		if got, ok := slotadmission.FamilyFor(f.ActuatorID); !ok || got.Family != f.Family {
			t.Errorf("%s: FamilyFor", f.ActuatorID)
		}
		if f.RegistryState == fault.Qualified {
			t.Errorf("%s: QUALIFIED in source", f.ActuatorID)
		}
	}
	if _, ok := slotadmission.FamilyFor("F-NO-SUCH"); ok {
		t.Fatal("unknown actuator has a family")
	}
	// Mutating a returned table never changes the source.
	fams[0].Params["pod_count"] = actuator.ParamBound{Min: 0, Max: 99}
	if f, _ := slotadmission.FamilyFor(actuator.ActuatorPodCrash); f.Params["pod_count"].Max != 1 {
		t.Fatal("Families returned a shared map")
	}
}

// The three provider families stay registry-disabled: an ordinary episode
// registry built by the source never offers them to EPISODE_PLAN selection.
func TestUnverifiedFamiliesStayRegistryDisabled(t *testing.T) {
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: provider.NewFake(nil), Now: nil}
	if err := actuator.RegisterAll(reg, env); err != nil {
		t.Fatal(err)
	}
	if err := actuator.RegisterUnverified(reg, env); err != nil {
		t.Fatal(err)
	}
	if ids := reg.QualifiedIDs(); len(ids) != 0 {
		t.Fatalf("source registry offers %v to EPISODE_PLAN", ids)
	}
	for _, id := range []string{actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency} {
		if _, err := reg.SelectForEpisode(id); err == nil {
			t.Errorf("%s selectable for an episode", id)
		}
		if _, err := reg.ResolveForQualification(id); err == nil {
			t.Errorf("%s reachable from the normal qualification gate", id)
		}
		d, err := reg.Descriptor(id)
		if err != nil || d.Qualification != fault.ImplementedUnverified {
			t.Errorf("%s descriptor %+v %v", id, d, err)
		}
	}
}

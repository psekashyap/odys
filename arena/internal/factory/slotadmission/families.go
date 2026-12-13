package slotadmission

import (
	"sort"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// SlotRule says what Target.Slot must look like for a family.
type SlotRule string

const (
	// SlotNone: the target is a whole workload; Slot must be empty.
	SlotNone SlotRule = "NONE"
	// SlotDatastore: Slot must be a service-local datastore slot dN.
	SlotDatastore SlotRule = "DATASTORE_dN"
	// SlotQueue: Slot must be a service-local queue slot qN.
	SlotQueue SlotRule = "QUEUE_qN"
	// SlotQueueOptional: Slot is empty or a queue slot qN (Kafka: the fetch
	// pause is addressed by topic; the recorded K-G1 stage has q0).
	SlotQueueOptional SlotRule = "QUEUE_qN_OPTIONAL"
)

// Family is one of the nine recorded actuator families, as the current source
// declares it. Every field except Family, Slot, Blockers and LiveEnabled is
// read from the registered actuator Definition at call time, never copied.
type Family struct {
	ActuatorID string
	// Family is the production fault-family name the recorded Gate-A attempt
	// bindings carried (live-ATTEMPT-BINDING.json "family").
	Family       string
	ProviderKind provider.Kind
	Operation    provider.Operation
	// Params are the declared inclusive bounds. Every one is required: a
	// Binding that omits one is refused, never defaulted.
	Params         map[string]actuator.ParamBound
	RecoveryMode   fault.RecoveryMode
	AffectedSignal string
	// TargetKind is the live target kind a Gate-A target of this family has
	// (live-TARGET.json target.kind). It equals ProviderKind.
	TargetKind string
	Slot       SlotRule
	// RegistryState is the state the source registers the actuator with:
	// CONTRACT_VERIFIED (F1-F6) or IMPLEMENTED_UNVERIFIED. It is never
	// QUALIFIED in source.
	RegistryState fault.QualificationState
	// DefinitionSHA256 is the receipt definition digest of the current
	// source (actuator.ReceiptDefinitionSHA256).
	DefinitionSHA256 string
	// LiveEnabled is false for every family: live Gate-A on the
	// current candidate is NOT_EXECUTED, and nothing here enables it.
	LiveEnabled bool
	// Blockers are the known live blockers carried from the recorded campaign.
	Blockers []string
}

// familyMeta is the only data this package adds to the source definitions.
// Family names are the ones the 13 recorded Gate-A attempt bindings carried.
var familyMeta = map[string]struct {
	family   string
	slot     SlotRule
	blockers []string
}{
	actuator.ActuatorPodCrash: {"POD_CRASH_RESTART", SlotNone, []string{
		"historically NOT_QUALIFIED before Day 8 S1-G3; KCR-1 (POD_CRASH on a Kafka consumer): broker-side committed-offset lag fallback covers rebalance and not-yet-rejoined, but no lag is reported while the consumer process is down (in-process sampler; DEF-011/R4)",
	}},
	actuator.ActuatorServiceLatency: {"LATENCY_DEGRADATION", SlotNone, nil},
	actuator.ActuatorErrorRate: {"SERVICE_ERROR", SlotNone, []string{
		"R11b: fault/live liveDefaults supplies error_ppm=500000 when a Gate-A config omits it (legacy ep-qualify path); slotgatea refuses a Binding without every declared param",
		"Day 8 qualification rests on one 30 s effect window (S1-G9)",
	}},
	actuator.ActuatorPostgresLock: {"DB_LOCK_CONTENTION", SlotDatastore, []string{
		"episodes BLOCKED: the ClusterIP attach needs the forbidden host route (cp-prep coverage matrix); route v2 (ARENA_EPISODE_PG_ROUTE=portforward, a loopback kubectl port-forward as Gate-A uses) is implemented on the nine-family branch but unapproved for scientific use",
	}},
	actuator.ActuatorRedisLatency: {"REDIS_SLOW", SlotDatastore, nil},
	actuator.ActuatorBadDeploy: {"BAD_DEPLOY", SlotNone, []string{
		"DEF-010: only the strict BadDeployBinding path (pinned good/bad digests) may be Gate-A qualified; needs an immutable safe bad image per candidate",
	}},
	actuator.ActuatorKafkaConsumerSlowdown: {"KAFKA_CONSUMER_SLOWDOWN", SlotQueueOptional, []string{
		"IMPLEMENTED_UNVERIFIED: registry-disabled, provider-qualification opt-in only",
		"R4/KCR-1: queue_depth is in-process only (broker-side committed-offset fallback when the session cannot answer); no lag while the consumer process is down; topic not cross-checked between Gate-A and episode; fetch pause has no TTL (CONTROLLER_RECONCILE)",
	}},
	actuator.ActuatorRabbitConsumerSlowdown: {"RABBIT_CONSUMER_SLOWDOWN", SlotQueue, []string{
		"IMPLEMENTED_UNVERIFIED: registry-disabled, provider-qualification opt-in only",
		"D4-BLK-1: app and DLQ publishers share a recovering session (offline-tested, not live-verified); the consumer does not reconnect in-process, a lost connection exits the process for a container restart; broker replacement during a run still recorded BLOCKED_BY_DAY4",
	}},
	actuator.ActuatorMinIOLatency: {"MINIO_LATENCY", SlotDatastore, []string{
		"IMPLEMENTED_UNVERIFIED: registry-disabled, provider-qualification opt-in only",
		"D4-BLK-4: MinIO image digest not anonymously pullable (recorded BLOCKED_BY_DAY4)",
	}},
}

// Families returns the nine actuator families in a fixed order (F1-F6, then
// the three IMPLEMENTED_UNVERIFIED ones), read from the registered source
// definitions.
func Families() []Family {
	regs := append(actuator.Registrations(), actuator.UnverifiedRegistrations()...)
	out := make([]Family, 0, len(regs))
	for _, r := range regs {
		d := r.Definition
		m, ok := familyMeta[d.ID]
		if !ok {
			// A new registration without a family mapping is not one of the
			// nine; it is never silently admitted.
			continue
		}
		params := make(map[string]actuator.ParamBound, len(d.Requirements.Params))
		for k, v := range d.Requirements.Params {
			params[k] = v
		}
		_, digest, _ := actuator.ReceiptDefinitionSHA256(d.ID)
		out = append(out, Family{
			ActuatorID: d.ID, Family: m.family, ProviderKind: d.Requirements.Provider, Operation: d.Requirements.Operation,
			Params: params, RecoveryMode: d.RecoveryMode, AffectedSignal: d.AffectedSignal,
			TargetKind: string(d.Requirements.Provider), Slot: m.slot, RegistryState: r.Descriptor().Qualification,
			DefinitionSHA256: digest, LiveEnabled: false, Blockers: append([]string(nil), m.blockers...),
		})
	}

	return out
}

// FamilyFor returns the family of an exact actuator ID.
func FamilyFor(actuatorID string) (Family, bool) {
	for _, f := range Families() {
		if f.ActuatorID == actuatorID {
			return f, true
		}
	}

	return Family{}, false
}

// ParamNames lists a family's declared parameter names, sorted.
func (f Family) ParamNames() []string {
	n := make([]string, 0, len(f.Params))
	for k := range f.Params {
		n = append(n, k)
	}
	sort.Strings(n)

	return n
}

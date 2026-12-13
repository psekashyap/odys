package calibration

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// TargetIdentity is evaluator-private immutable input, recomputed from the
// NORMAL generated world rather than accepted as an eligibility assertion.
type TargetIdentity struct {
	Build             Build                 `json:"build"`
	WorldID           string                `json:"world_id"`
	RuntimeImage      string                `json:"runtime_image"`
	NamespaceUID      string                `json:"namespace_uid"`
	Regime            string                `json:"regime"`
	Seed              int64                 `json:"seed"`
	WorldBundleSHA256 string                `json:"world_bundle_sha256"`
	Fact              production.TargetFact `json:"production_target_fact"`
	// ServiceDeploySHA and BuildProvenance are copied from the deployed
	// world artifact and re-derived here; they are never trusted as given.
	ServiceDeploySHA map[string]string    `json:"service_deploy_sha"`
	BuildProvenance  WorldBuildProvenance `json:"build_provenance"`
}

func digest(v any) string { raw, _ := json.Marshal(v); return hexDigest(raw) }

func (t QualificationTarget) validateIdentity(s production.Sealed, family string) error {
	i := t.Identity
	sha64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha40 := regexp.MustCompile(`^[0-9a-f]{40}$`)
	uid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	if !sha64.MatchString(i.Build.ArenaGateSHA256) || !sha40.MatchString(i.Build.GeneratorSHA) ||
		i.Build.KubeContext != s.Authority.Cohort.KubeContext || i.Build.ClusterUID != s.Authority.Cohort.KubeSystemUID ||
		!regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]+@sha256:[0-9a-f]{64}$`).MatchString(i.RuntimeImage) || !uid.MatchString(i.NamespaceUID) || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`).MatchString(i.WorldID) ||
		!regexp.MustCompile(s.Authority.Cohort.WorldNamespacePattern).MatchString(t.Target.Namespace) ||
		t.Target.Namespace != "arena-"+i.WorldID || t.Target.Deployment != i.Fact.Service || t.Target.Container != "arena-node" || t.Target.Slot != i.Fact.Slot ||
		i.Fact.Family != family || t.Target.EnableRuntimeControl || t.Target.ProbeURL != "" || t.PhaseSec < 30 {
		return fmt.Errorf("%w: incomplete or inconsistent target/build/world identity", ErrGateA)
	}
	bundle, err := worldgen.Generate(production.GenerationInput(s.Authority, production.Runtime{GeneratorSHA: i.Build.GeneratorSHA}, i.Regime, i.Seed, "HEALTHY_NORMAL"))
	if err != nil {
		return fmt.Errorf("%w: generated target world: %v", ErrGateA, err)
	}
	if bundle.WorldBundleSHA256 != i.WorldBundleSHA256 {
		return fmt.Errorf("%w: world hash mismatch", ErrGateA)
	}
	if err := i.BuildProvenance.check(i); err != nil {
		return err
	}
	identities, err := expectedServiceDeployIdentities(bundle, i.RuntimeImage, i.Build.GeneratorSHA)
	if err != nil {
		return err
	}
	if err := checkRecordedDeployIdentities(identities, i.ServiceDeploySHA); err != nil {
		return err
	}
	facts, err := production.TargetFacts(bundle)
	if err != nil {
		return err
	}
	fam, _ := s.Authority.Family(family)
	for _, rung := range fam.Ladder {
		found := false
		for _, f := range production.EligibleTargets(fam, rung, facts) {
			if f == i.Fact {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%w: target not production-eligible at rung %v (rate/slot/call timeout/worst-call bound)", ErrGateA, rung)
		}
	}
	return nil
}

// AttemptBinding excludes output paths. Moving a receipt cannot create a new
// scientific attempt. Each rung's ID binds exact params and the target/build.
type AttemptBinding struct {
	AuthoritySHA256  string           `json:"authority_sha256"`
	Family           string           `json:"family"`
	ActuatorID       string           `json:"actuator_id"`
	TargetSHA256     string           `json:"target_sha256"`
	Identity         TargetIdentity   `json:"target_identity"`
	Namespace        string           `json:"namespace"`
	TargetRef        string           `json:"target_ref"`
	RungIndex        int              `json:"rung_index"`
	Params           map[string]int64 `json:"params"`
	AttemptID        string           `json:"attempt_id"`
	ActuatorInstance string           `json:"actuator_instance"`
}

func (p Plan) Binding(idx int) AttemptBinding {
	b := AttemptBinding{AuthoritySHA256: p.AuthoritySHA256, Family: p.Family, ActuatorID: p.ActuatorID, TargetSHA256: digest(p.Target), Identity: p.Target.Identity, Namespace: p.Target.Target.Namespace, TargetRef: p.Target.Ref, RungIndex: idx, Params: p.Rungs[idx].Params}
	b.AttemptID = "gatea-" + digest(b)
	b.ActuatorInstance = string(fault.IdempotencyKeyFor(b.AttemptID, p.ActuatorID))
	return b
}

func sameBinding(a, b AttemptBinding) bool { return digest(a) == digest(b) }

// StateObservation is collected through private runtime inventory (or the
// PostgreSQL advisory-lock markers), never inferred from HTTP success.
type StateObservation struct {
	Binding           AttemptBinding  `json:"binding"`
	StartedAt         time.Time       `json:"started_at"`
	EndedAt           time.Time       `json:"ended_at"`
	NamespaceUID      string          `json:"namespace_uid"`
	PodUID            string          `json:"pod_uid"`
	WorldBundleSHA256 string          `json:"world_bundle_sha256"`
	TelemetryHealthy  bool            `json:"telemetry_healthy"`
	ActiveActuators   *int            `json:"active_actuators"`
	LeftoverState     *int            `json:"leftover_actuator_state"`
	Raw               json.RawMessage `json:"raw_observation"`
}

func (o StateObservation) Check(b AttemptBinding) error {
	if !sameBinding(o.Binding, b) || o.StartedAt.IsZero() || o.EndedAt.Before(o.StartedAt) ||
		o.NamespaceUID != b.Identity.NamespaceUID || o.PodUID == "" || o.WorldBundleSHA256 != b.Identity.WorldBundleSHA256 ||
		!o.TelemetryHealthy || o.ActiveActuators == nil || *o.ActiveActuators != 0 || o.LeftoverState == nil || *o.LeftoverState != 0 || len(o.Raw) == 0 {
		return fmt.Errorf("%w: fault-free target state/identity not proven", ErrGateA)
	}
	var raw stateRaw
	if err := json.Unmarshal(o.Raw, &raw); err != nil || raw.NamespaceUID != o.NamespaceUID || raw.PodUID != o.PodUID || raw.WorldBundleSHA256 != o.WorldBundleSHA256 || len(raw.Worlds) != 1 || raw.Worlds[0] != b.Namespace {
		return fmt.Errorf("%w: raw state identity mismatch", ErrGateA)
	}
	if b.Family == "DB_LOCK_CONTENTION" {
		if raw.Postgres == nil || raw.Postgres.Active != 0 || raw.Postgres.KeyHeld || !raw.Postgres.RowPresent {
			return fmt.Errorf("%w: held/missing PostgreSQL scope", ErrGateA)
		}
	} else {
		if raw.Inventory == nil {
			return fmt.Errorf("%w: missing intervention inventory", ErrGateA)
		}
		for _, entry := range *raw.Inventory {
			if entry.Status.Active {
				return fmt.Errorf("%w: active runtime fault", ErrGateA)
			}
		}
	}
	return nil
}

func (o StateObservation) unused(b AttemptBinding) bool {
	var raw stateRaw
	if json.Unmarshal(o.Raw, &raw) != nil {
		return false
	}
	if b.Family == "DB_LOCK_CONTENTION" {
		return raw.Postgres != nil && !raw.Postgres.KeyApplied
	}
	if raw.Inventory == nil {
		return false
	}
	for _, e := range *raw.Inventory {
		if e.Spec.Key == b.ActuatorInstance {
			return false
		}
	}
	return true
}

func (o StateObservation) restored(b AttemptBinding) bool {
	var raw stateRaw
	if json.Unmarshal(o.Raw, &raw) != nil {
		return false
	}
	if b.Family == "DB_LOCK_CONTENTION" {
		return raw.Postgres != nil && raw.Postgres.KeyApplied && raw.Postgres.KeyReleased && !raw.Postgres.KeyHeld
	}
	if raw.Inventory == nil {
		return false
	}
	for _, e := range *raw.Inventory {
		if e.Spec.Key == b.ActuatorInstance {
			op := map[string]intervention.Operation{"LATENCY_DEGRADATION": intervention.ServiceLatency, "SERVICE_ERROR": intervention.ServiceErrorRate, "REDIS_SLOW": intervention.DatastoreLatency}[b.Family]
			return e.Spec.Operation == op && e.Spec.Slot == b.Identity.Fact.Slot && (b.Family != "REDIS_SLOW" || e.Spec.ProviderKind == "redis") && e.Status.EndedAt.Before(o.EndedAt) && e.Status.Found && !e.Status.Active && !e.Status.EndedAt.IsZero() && string(e.Status.Cause) == "REMOVED" && sameParams(e.Spec.Params, b.Params)
		}
	}
	return false
}

// The end snapshot contains ended/expired intervention history as well as
// active keys. A fault briefly applied and cleared during the baseline must
// not disappear between the two observations.
func baselineFaultFreeWindow(before, after StateObservation, b AttemptBinding) bool {
	var raw stateRaw
	if json.Unmarshal(after.Raw, &raw) != nil {
		return false
	}
	if b.Family == "DB_LOCK_CONTENTION" {
		return raw.Postgres != nil && (raw.Postgres.LastAppliedAt.IsZero() || !raw.Postgres.LastAppliedAt.After(before.EndedAt))
	}
	if raw.Inventory == nil {
		return false
	}
	for _, entry := range *raw.Inventory {
		if !entry.Status.AppliedAt.IsZero() && entry.Status.AppliedAt.Before(after.EndedAt) && (entry.Status.EndedAt.IsZero() || entry.Status.EndedAt.After(before.EndedAt)) {
			return false
		}
	}
	return true
}

type AttemptReceipt struct {
	TargetConfig json.RawMessage `json:"target_config"`
	TargetPodUID string          `json:"target_pod_uid"`
	Binding      AttemptBinding  `json:"attempt_binding"`
	StartedAt    time.Time       `json:"started_at"`
	EndedAt      time.Time       `json:"ended_at"`
	Receipt      json.RawMessage `json:"receipt"`
}

func (c CleanupProof) check(b AttemptBinding, restoredAt time.Time, final bool) error {
	if c.Schema != CleanupSchema || !sameBinding(c.Binding, b) || c.ObservedAt.IsZero() || !c.ObservedAt.After(restoredAt) ||
		c.ObservedBy == "" || c.WorldsAfter == nil || c.ActuatorActive == nil || *c.ActuatorActive || !c.TargetRestored || c.RestorationSHA256 == "" || c.Final != final {
		return fmt.Errorf("%w: cleanup not bound after exact-attempt restoration", ErrGateA)
	}
	if final && (!c.WorldCleanupComplete || len(c.WorldsAfter) != 0) {
		return fmt.Errorf("%w: zero-world teardown not proven", ErrGateA)
	}
	if !final && (len(c.WorldsAfter) != 1 || c.WorldsAfter[0] != b.Namespace || c.State == nil || c.State.Check(b) != nil || !c.State.StartedAt.After(restoredAt) || !c.ObservedAt.After(c.State.EndedAt) || !c.State.restored(b)) {
		return fmt.Errorf("%w: rung cleanup target/state mismatch", ErrGateA)
	}
	return nil
}

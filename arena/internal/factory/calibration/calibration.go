// Package calibration is the Gate-A calibration mechanism of the wave-1
// controlled-fault families (decision D2).
//
// For each family the sealed production authority predeclares a parameter
// ladder (strictly increasing severity) and an effect receipt criterion.
// Gate A runs the ladder in ascending order against one fixed qualification
// target, rung by rung -- a baseline receipt (the target exercised and
// healthy with no fault), then the unchanged arena-gate exact-ID
// qualification (injection, effect and deterministic-restoration receipt)
// -- and stops at the first rung whose evidence meets the predeclared
// criterion: the least-severe sufficient setting. A zero-world cleanup proof
// closes the calibration. Sealing copies the selected rung into the
// production's sealed parameter file; nothing afterwards ever adapts
// severity, and no production or canary outcome is an input.
package calibration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Schemas.
const (
	PlanSchema        = "arena.factory.gate-a-ladder-plan.v2"
	BaselineSchema    = "arena.factory.gate-a-baseline.v2"
	CalibrationSchema = "arena.factory.gate-a-calibration.v2"
	CleanupSchema     = "arena.factory.gate-a-cleanup-proof.v2"
)

// Baseline floors: the target's baseline must be exercised at the
// production minimum rate and healthy.
const (
	MinBaselineRequests = 30
)

// ErrGateA reports unusable Gate-A input or evidence.
var ErrGateA = errors.New("gatea: refused")

// QualificationTarget is the one fixed target a family's ladder runs
// against (a live Gate-A target: literal namespace and deployment).
type QualificationTarget struct {
	Ref    string      `json:"ref"`
	Target live.Target `json:"target"`
	// PhaseSec is the qualification traffic phase per observation.
	PhaseSec int            `json:"phase_sec"`
	Identity TargetIdentity `json:"identity"`
}

// Rung is one ladder rung's run inputs.
type Rung struct {
	Index   int              `json:"ladder_index"`
	Params  map[string]int64 `json:"params"`
	Targets json.RawMessage  `json:"targets_config"`
	// ReceiptDir is where this rung's arena-gate receipt is written.
	ReceiptDir string `json:"receipt_dir"`
}

// Plan is a family's predeclared ladder run plan.
type Plan struct {
	Schema          string                   `json:"schema"`
	CampaignID      string                   `json:"campaign_id"`
	AuthoritySHA256 string                   `json:"production_authority_sha256"`
	Family          string                   `json:"fault_family"`
	ActuatorID      string                   `json:"actuator_id"`
	EffectReceipt   production.EffectReceipt `json:"effect_receipt"`
	Target          QualificationTarget      `json:"target"`
	Rungs           []Rung                   `json:"rungs"`
	Order           string                   `json:"order"`
}

// BuildPlan derives a family's ladder plan. Every rung's targets file is a
// valid live Gate-A configuration naming exactly that rung's parameters.
func BuildPlan(s production.Sealed, family string, t QualificationTarget, receiptRoot string) (Plan, error) {
	fam, ok := s.Authority.Family(family)
	if !ok {
		return Plan{}, fmt.Errorf("%w: %s is not an admitted wave-1 family", ErrGateA, family)
	}
	if err := t.validateIdentity(s, family); err != nil {
		return Plan{}, err
	}
	if string(t.Target.Kind) != fam.ProviderKind {
		return Plan{}, fmt.Errorf("%w: target kind %s, %s needs %s", ErrGateA, t.Target.Kind, family, fam.ProviderKind)
	}
	if err := provider.ValidateRef(provider.Ref(t.Ref)); err != nil {
		return Plan{}, fmt.Errorf("%w: %v", ErrGateA, err)
	}
	p := Plan{Schema: PlanSchema, CampaignID: s.Authority.CampaignID, AuthoritySHA256: s.SHA256, Family: family, ActuatorID: fam.ActuatorID,
		EffectReceipt: fam.EffectReceipt, Target: t,
		Order: "ascending severity; stop at the first rung whose baseline, injection, effect and restoration receipts all meet the predeclared criterion"}
	for i, rung := range fam.Ladder {
		cfg := live.Config{Targets: map[provider.Ref]live.Target{provider.Ref(t.Ref): t.Target},
			Qualify: map[string]provider.Ref{fam.ActuatorID: provider.Ref(t.Ref)},
			Params:  map[string]map[string]int64{fam.ActuatorID: rung}, PhaseSec: t.PhaseSec}
		p.Rungs = append(p.Rungs, Rung{Index: i, Params: rung})
		cfg.QualificationAttemptID = p.Binding(i).AttemptID
		p.Rungs = p.Rungs[:i]
		if err := cfg.Validate(); err != nil {
			return Plan{}, fmt.Errorf("%w: rung %d targets: %v", ErrGateA, i, err)
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return Plan{}, err
		}
		p.Rungs = append(p.Rungs, Rung{Index: i, Params: rung, Targets: raw, ReceiptDir: fmt.Sprintf("%s/%s/rung-%d", receiptRoot, family, i)})
	}

	return p, nil
}

// Validate refuses any plan whose thresholds, parameters or target config
// differ from a reconstruction under the embedded sealed authority.
func (p Plan) Validate() error {
	s, err := production.Load()
	if err != nil {
		return err
	}
	if len(p.Rungs) == 0 {
		return fmt.Errorf("%w: no ladder rungs", ErrGateA)
	}
	root := filepath.Dir(filepath.Dir(p.Rungs[0].ReceiptDir))
	want, err := BuildPlan(s, p.Family, p.Target, root)
	if err != nil {
		return err
	}
	gotRaw, _ := json.Marshal(p)
	wantRaw, _ := json.Marshal(want)
	if !bytes.Equal(gotRaw, wantRaw) {
		return fmt.Errorf("%w: plan differs from sealed authority", ErrGateA)
	}
	return nil
}

// Baseline is a rung's baseline receipt: the target exercised with no
// fault, at >= the production minimum rate, healthy.
type Baseline struct {
	Schema          string           `json:"schema"`
	Family          string           `json:"fault_family"`
	LadderIndex     int              `json:"ladder_index"`
	TargetRef       string           `json:"target_ref"`
	Requests        int              `json:"requests"`
	Errors          int              `json:"errors"`
	TransportErrors int              `json:"transport_errors"`
	DurationSeconds float64          `json:"duration_seconds"`
	P50LatencyMs    float64          `json:"p50_latency_ms"`
	P95LatencyMs    float64          `json:"p95_latency_ms"`
	ObservedAt      time.Time        `json:"observed_at"`
	StateBefore     StateObservation `json:"state_before"`
	StateAfter      StateObservation `json:"state_after"`
}

// Check validates the baseline against the floors.
func (b Baseline) Check() []string {
	var out []string
	if b.Schema != BaselineSchema {
		out = append(out, "baseline schema")
	}
	if b.TransportErrors != 0 {
		out = append(out, "baseline transport/collection failure")
	}
	if b.Errors < 0 || b.Errors > b.Requests || b.ObservedAt.IsZero() || math.IsNaN(b.DurationSeconds) || math.IsInf(b.DurationSeconds, 0) {
		out = append(out, "invalid baseline counts, timestamp or duration")
	}
	if b.Requests < MinBaselineRequests {
		out = append(out, fmt.Sprintf("baseline %d requests < %d", b.Requests, MinBaselineRequests))
	}
	if b.DurationSeconds <= 0 || float64(b.Requests)/b.DurationSeconds < 1 {
		out = append(out, "baseline target rate below 1 request/second")
	}

	return out
}

// Receipt is the subset of an arena-gate qualification receipt Gate A reads
// (internal/fault/qualification wire format).
type Receipt struct {
	EpisodeID  string `json:"qualification_episode_id"`
	Schema     string `json:"schema"`
	ActuatorID string `json:"actuator_id"`
	Result     string `json:"result"`
	TargetRef  string `json:"target_ref"`
	Params     []struct {
		Name  string `json:"name"`
		Value int64  `json:"value"`
	} `json:"params"`
	Steps []struct {
		Name     string `json:"name"`
		Status   string `json:"status"`
		Evidence *struct {
			Kind           string    `json:"kind"`
			IdempotencyKey string    `json:"idempotency_key"`
			FaultID        string    `json:"fault_id"`
			ObservedAt     time.Time `json:"observed_at"`
			WindowStart    time.Time `json:"window_start"`
			WindowEnd      time.Time `json:"window_end"`
			Observations   []struct {
				Signal string  `json:"signal"`
				Value  float64 `json:"value"`
			} `json:"observations"`
		} `json:"evidence"`
	} `json:"steps"`
	Binding struct {
		Build struct {
			ExecutableSHA256 string `json:"executable_sha256"`
			VCSRevision      string `json:"vcs_revision"`
			VCSModified      bool   `json:"vcs_modified"`
		} `json:"build"`
		Environment struct {
			KubeContext string `json:"kube_context"`
			ClusterUID  string `json:"cluster_uid"`
		} `json:"environment"`
	} `json:"binding"`
	IssuedAt time.Time `json:"issued_at"`
}

func (r Receipt) step(name string) (string, map[string]float64) {
	for _, s := range r.Steps {
		if s.Name == name {
			obs := map[string]float64{}
			if s.Evidence != nil {
				for _, o := range s.Evidence.Observations {
					obs[o.Signal] = o.Value
				}
			}

			return s.Status, obs
		}
	}

	return "", nil
}

// Build is the build and environment Gate A must have run with.
type Build struct {
	ArenaGateSHA256 string
	GeneratorSHA    string
	KubeContext     string
	ClusterUID      string
}

// RungResult is one rung's evaluated evidence.
type RungResult struct {
	AttemptReceiptSHA256 string           `json:"attempt_receipt_sha256"`
	Index                int              `json:"ladder_index"`
	Params               map[string]int64 `json:"params"`
	Baseline             *Baseline        `json:"baseline"`
	BaselineOK           bool             `json:"baseline_ok"`
	ReceiptSHA256        string           `json:"receipt_sha256,omitempty"`
	ReceiptRaw           json.RawMessage  `json:"qualification_receipt,omitempty"`
	InjectionOK          bool             `json:"injection_ok"`
	ExercisedOps         float64          `json:"effect_exercised_ops"`
	AffectedOps          float64          `json:"effect_affected_ops"`
	AffectedFraction     float64          `json:"effect_affected_fraction"`
	EffectMet            bool             `json:"effect_criterion_met"`
	RestorationOK        bool             `json:"deterministic_restoration_ok"`
	Passed               bool             `json:"passed"`
	Failures             []string         `json:"failures"`
	RestoredAt           time.Time        `json:"restored_at"`
	Cleanup              *CleanupProof    `json:"cleanup,omitempty"`
}

// EvaluateRung judges one rung's baseline and receipt against the
// predeclared criterion.
func EvaluateRung(p Plan, b Build, idx int, base *Baseline, receiptRaw []byte) RungResult {
	if err := p.Validate(); err != nil {
		return RungResult{Index: idx, Failures: []string{err.Error()}}
	}
	if idx < 0 || idx >= len(p.Rungs) {
		return RungResult{Index: idx, Failures: []string{"rung index outside plan"}}
	}
	r := RungResult{Index: idx, Params: p.Rungs[idx].Params, Baseline: base, Failures: []string{}}
	fail := func(format string, args ...any) { r.Failures = append(r.Failures, fmt.Sprintf(format, args...)) }
	if base == nil {
		fail("no baseline receipt")
	} else if f := base.Check(); len(f) > 0 {
		r.Failures = append(r.Failures, f...)
	} else if !baselineFaultFreeWindow(base.StateBefore, base.StateAfter, p.Binding(idx)) || !base.StateBefore.unused(p.Binding(idx)) || !base.StateAfter.unused(p.Binding(idx)) || base.StateBefore.PodUID != base.StateAfter.PodUID || base.StateBefore.Check(p.Binding(idx)) != nil || base.StateAfter.Check(p.Binding(idx)) != nil || !base.StateAfter.StartedAt.After(base.StateBefore.EndedAt) || base.ObservedAt.Before(base.StateAfter.EndedAt) {
		fail("baseline active fault or target identity/binding not proven")
	} else if base.Family != p.Family || base.LadderIndex != idx || base.TargetRef != p.Target.Ref {
		fail("baseline is for %s rung %d target %s", base.Family, base.LadderIndex, base.TargetRef)
	} else {
		r.BaselineOK = true
	}
	if receiptRaw == nil {
		fail("no qualification receipt")
		r.Passed = false

		return r
	}
	sum := sha256.Sum256(receiptRaw)
	r.AttemptReceiptSHA256 = hex.EncodeToString(sum[:])
	r.ReceiptRaw = append(json.RawMessage(nil), receiptRaw...)
	var envelope AttemptReceipt
	if err := json.Unmarshal(receiptRaw, &envelope); err != nil || !sameBinding(envelope.Binding, p.Binding(idx)) || b != p.Target.Identity.Build || envelope.StartedAt.IsZero() || !envelope.EndedAt.After(envelope.StartedAt) || base == nil || envelope.StartedAt.Before(base.ObservedAt) {
		fail("attempt receipt binding/build/time mismatch")
		return r
	}
	r.ReceiptSHA256 = hexDigest(envelope.Receipt)
	cfg, err := live.LoadConfig(bytes.NewReader(envelope.TargetConfig))
	if err != nil || envelope.TargetPodUID != base.StateBefore.PodUID {
		fail("receipt target config/pod mismatch")
		return r
	}
	target, ok := cfg.Targets[provider.Ref(p.Target.Ref)]
	if !ok {
		fail("receipt target config missing")
		return r
	}
	// Only the owned ephemeral port-forward URL and resolved pod name vary.
	target.ProbeURL = p.Target.Target.ProbeURL
	target.Pod = p.Target.Target.Pod
	cfg.Targets[provider.Ref(p.Target.Ref)] = target
	expected, err := live.LoadConfig(bytes.NewReader(p.Rungs[idx].Targets))
	if err != nil || digest(cfg) != digest(expected) {
		fail("receipt target config differs from bound target/rung")
		return r
	}
	var rc Receipt
	if err := json.NewDecoder(bytes.NewReader(envelope.Receipt)).Decode(&rc); err != nil {
		fail("receipt: %v", err)

		return r
	}
	if rc.EpisodeID != p.Binding(idx).AttemptID || rc.IssuedAt.Before(envelope.StartedAt) || rc.IssuedAt.After(envelope.EndedAt) || rc.Schema != "arena.fault.qualification.receipt.v1" || rc.ActuatorID != p.ActuatorID || rc.Result != "QUALIFIED" || rc.TargetRef != p.Target.Ref {
		fail("receipt %s %s %s target %s", rc.Schema, rc.ActuatorID, rc.Result, rc.TargetRef)
	}
	params := map[string]int64{}
	for _, x := range rc.Params {
		if _, exists := params[x.Name]; exists {
			fail("duplicate receipt parameter %s", x.Name)
		}
		params[x.Name] = x.Value
	}
	seenSteps := map[string]bool{}
	for _, step := range rc.Steps {
		if seenSteps[step.Name] {
			fail("duplicate receipt step %s", step.Name)
		}
		seenSteps[step.Name] = true
		if step.Evidence != nil {
			if step.Evidence.IdempotencyKey != p.Binding(idx).ActuatorInstance || step.Evidence.FaultID != p.ActuatorID || step.Evidence.ObservedAt.Before(envelope.StartedAt) || step.Evidence.ObservedAt.After(envelope.EndedAt) {
				fail("step %s names another actuator instance/time", step.Name)
			}
			seenSignals := map[string]bool{}
			for _, o := range step.Evidence.Observations {
				if seenSignals[o.Signal] || math.IsNaN(o.Value) || math.IsInf(o.Value, 0) || o.Value < 0 {
					fail("invalid or duplicate observation %s", o.Signal)
				}
				seenSignals[o.Signal] = true
			}
		}
	}
	if !sameParams(params, p.Rungs[idx].Params) {
		fail("receipt params %v are not rung %d %v", params, idx, p.Rungs[idx].Params)
	}
	bi := rc.Binding
	if bi.Build.ExecutableSHA256 != b.ArenaGateSHA256 || bi.Build.VCSModified || bi.Build.VCSRevision != b.GeneratorSHA ||
		bi.Environment.KubeContext != b.KubeContext || bi.Environment.ClusterUID != b.ClusterUID {
		fail("receipt binding %+v is not the production build/cohort", bi)
	}
	if st, obs := rc.step("observe_actuation"); st == "APPLIED" && obs["mutation_present"] == 1 && obs["mutation_applied"] == 1 {
		r.InjectionOK = len(r.Failures) == 0
	} else {
		fail("injection receipt %s %v", st, obs)
	}
	identityValid := len(r.Failures) == 0
	st, obs := rc.step("observe_effect")
	r.ExercisedOps, r.AffectedOps = obs["exercised_ops"], obs[p.EffectReceipt.AffectedSignal]
	if r.ExercisedOps > 0 {
		r.AffectedFraction = r.AffectedOps / r.ExercisedOps
	}
	if st == "OBSERVED" && r.AffectedOps <= r.ExercisedOps && r.AffectedOps >= float64(p.EffectReceipt.MinAffectedOps) && r.AffectedFraction >= p.EffectReceipt.MinAffectedFraction {
		r.EffectMet = true
	} else {
		fail("effect %s: %v affected of %v exercised (criterion >= %d and >= %.2f)", st, r.AffectedOps, r.ExercisedOps, p.EffectReceipt.MinAffectedOps, p.EffectReceipt.MinAffectedFraction)
	}
	st, obs = rc.step("verify_recovery")
	_, presenceRecorded := obs["mutation_present"]
	_, affectedRecorded := obs[p.EffectReceipt.AffectedSignal]
	if st == "RECOVERED" && identityValid && presenceRecorded && affectedRecorded && obs["mutation_present"] == 0 && obs[p.EffectReceipt.AffectedSignal] == 0 && obs["exercised_ops"] > 0 {
		r.RestorationOK = true
		for _, step := range rc.Steps {
			if step.Name == "verify_recovery" && step.Evidence != nil {
				r.RestoredAt = step.Evidence.ObservedAt
			}
		}
	} else {
		fail("restoration receipt %s %v", st, obs)
	}
	r.Passed = r.BaselineOK && r.InjectionOK && r.EffectMet && r.RestorationOK && len(r.Failures) == 0

	return r
}

func sameParams(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}

	return true
}

// CleanupProof is the zero-world proof that closes a calibration.
type CleanupProof struct {
	PreviousCleanupSHA256 string            `json:"previous_cleanup_sha256,omitempty"`
	Binding               AttemptBinding    `json:"attempt_binding"`
	ActuatorActive        *bool             `json:"actuator_active"`
	TargetRestored        bool              `json:"target_restored"`
	WorldCleanupComplete  bool              `json:"world_cleanup_complete"`
	Final                 bool              `json:"final"`
	RestorationSHA256     string            `json:"restoration_sha256"`
	State                 *StateObservation `json:"state,omitempty"`
	Schema                string            `json:"schema"`
	WorldsAfter           []string          `json:"arena_worlds_after"`
	ObservedAt            time.Time         `json:"observed_at"`
	ObservedBy            string            `json:"observed_by"`
}

// Calibration is one family's complete Gate-A ladder calibration.
type Calibration struct {
	Plan            Plan         `json:"plan"`
	Schema          string       `json:"schema"`
	CampaignID      string       `json:"campaign_id"`
	AuthoritySHA256 string       `json:"production_authority_sha256"`
	Family          string       `json:"fault_family"`
	ActuatorID      string       `json:"actuator_id"`
	ArenaGateSHA256 string       `json:"arena_gate_sha256"`
	GeneratorSHA    string       `json:"generator_sha"`
	ClusterUID      string       `json:"cluster_uid"`
	Rungs           []RungResult `json:"rungs"`
	SelectedIndex   *int         `json:"selected_ladder_index"`
	Cleanup         CleanupProof `json:"cleanup_proof"`
	Verdict         string       `json:"verdict"`
}

// Calibration verdicts.
const (
	VerdictSealable    = "SEALABLE"
	VerdictNoRungMet   = "NO_RUNG_MET_CRITERION"
	VerdictIncomplete  = "INCOMPLETE"
	VerdictCleanupOpen = "CLEANUP_NOT_PROVEN"
)

// Calibrate selects the least-severe rung from rung results evaluated in
// ascending order. A rung may follow only a failed lower rung; the first
// passing rung is selected and no higher rung may have been run.
func Calibrate(p Plan, b Build, results []RungResult, cleanup CleanupProof) (Calibration, error) {
	if err := p.Validate(); err != nil {
		return Calibration{}, err
	}
	if b != p.Target.Identity.Build {
		return Calibration{}, fmt.Errorf("%w: plan/build mismatch", ErrGateA)
	}
	c := Calibration{Plan: p, Schema: CalibrationSchema, CampaignID: p.CampaignID, AuthoritySHA256: p.AuthoritySHA256, Family: p.Family, ActuatorID: p.ActuatorID,
		ArenaGateSHA256: b.ArenaGateSHA256, GeneratorSHA: b.GeneratorSHA, ClusterUID: b.ClusterUID, Rungs: results, Cleanup: cleanup}
	for i, r := range results {
		if r.Index != i || i >= len(p.Rungs) {
			return Calibration{}, fmt.Errorf("%w: rung results must be the ladder in ascending order from rung 0", ErrGateA)
		}
		// Evaluated booleans in an input file are never evidence. Recompute
		// them from the retained, hash-bound qualification receipt.
		checked := EvaluateRung(p, b, i, r.Baseline, r.ReceiptRaw)
		if checked.Passed != r.Passed || checked.ReceiptSHA256 != r.ReceiptSHA256 || checked.AttemptReceiptSHA256 != r.AttemptReceiptSHA256 || !sameParams(r.Params, p.Rungs[i].Params) {
			return Calibration{}, fmt.Errorf("%w: rung %d result does not match its receipt", ErrGateA, i)
		}
		checked.Cleanup = r.Cleanup
		if r.Cleanup == nil || r.Cleanup.check(p.Binding(i), checked.RestoredAt, false) != nil || r.Cleanup.RestorationSHA256 != checked.AttemptReceiptSHA256 || !checked.RestorationOK || r.Cleanup.State.PodUID != r.Baseline.StateBefore.PodUID {
			return Calibration{}, fmt.Errorf("%w: rung %d cleanup/restoration not proven", ErrGateA, i)
		}
		c.Rungs[i] = checked
		if i > 0 && (c.Rungs[i-1].Passed || r.Baseline.StateBefore.StartedAt.Before(c.Rungs[i-1].Cleanup.ObservedAt)) {
			return Calibration{}, fmt.Errorf("%w: prior rung not failed/cleaned before next baseline", ErrGateA)
		}
		if r.Passed {
			if i != len(results)-1 {
				return Calibration{}, fmt.Errorf("%w: rung %d passed but a more severe rung was run after it", ErrGateA, i)
			}
			idx := i
			c.SelectedIndex = &idx
		}
	}
	switch {
	case len(results) == 0:
		c.Verdict = VerdictIncomplete
	case cleanup.check(p.Binding(len(results)-1), results[len(results)-1].Cleanup.ObservedAt, true) != nil || cleanup.PreviousCleanupSHA256 != digest(results[len(results)-1].Cleanup) || cleanup.RestorationSHA256 != results[len(results)-1].AttemptReceiptSHA256:
		c.Verdict = VerdictCleanupOpen
	case c.SelectedIndex != nil:
		c.Verdict = VerdictSealable
	case len(results) == len(p.Rungs):
		c.Verdict = VerdictNoRungMet
	default:
		c.Verdict = VerdictIncomplete
	}

	return c, nil
}

// Seal writes the production's sealed parameter file from sealable
// calibrations only (a family whose ladder met no criterion gets no sealed
// parameter and its production slots never run).
func Seal(s production.Sealed, b Build, cals []Calibration, calRaws map[string][]byte, sealedBy string, at time.Time) (production.SealedParameters, error) {
	p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: s.Authority.CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: b.ArenaGateSHA256, GeneratorSHA: b.GeneratorSHA, KubeContext: b.KubeContext, ClusterUID: b.ClusterUID,
		SealedBy: sealedBy, SealedAt: at.UTC()}
	for _, c := range cals {
		if c.Verdict != VerdictSealable || c.SelectedIndex == nil {
			continue
		}
		if c.AuthoritySHA256 != s.SHA256 || c.ArenaGateSHA256 != b.ArenaGateSHA256 || c.GeneratorSHA != b.GeneratorSHA || c.ClusterUID != b.ClusterUID {
			return production.SealedParameters{}, fmt.Errorf("%w: calibration of %s is bound to another authority/build/cohort", ErrGateA, c.Family)
		}
		raw, ok := calRaws[c.Family]
		if !ok {
			return production.SealedParameters{}, fmt.Errorf("%w: calibration record bytes of %s", ErrGateA, c.Family)
		}
		var stored Calibration
		if err := json.Unmarshal(raw, &stored); err != nil {
			return production.SealedParameters{}, fmt.Errorf("%w: calibration bytes: %v", ErrGateA, err)
		}
		canonical, _ := json.Marshal(c)
		storedCanonical, _ := json.Marshal(stored)
		if !bytes.Equal(canonical, storedCanonical) || c.Schema != CalibrationSchema || c.CampaignID != s.Authority.CampaignID {
			return production.SealedParameters{}, fmt.Errorf("%w: calibration bytes/binding mismatch", ErrGateA)
		}
		// Rebuild the receipt plan from the sealed authority, not from an
		// operator-supplied threshold or a claimed calibration verdict.
		fam, admitted := s.Authority.Family(c.Family)
		if !admitted || c.ActuatorID != fam.ActuatorID || len(c.Rungs) == 0 || c.Rungs[0].Baseline == nil {
			return production.SealedParameters{}, fmt.Errorf("%w: invalid calibration family", ErrGateA)
		}
		plan := c.Plan
		if err := plan.Validate(); err != nil {
			return production.SealedParameters{}, err
		}

		verified, err := Calibrate(plan, b, c.Rungs, c.Cleanup)
		if err != nil || verified.Verdict != VerdictSealable || verified.SelectedIndex == nil || *verified.SelectedIndex != *c.SelectedIndex {
			return production.SealedParameters{}, fmt.Errorf("%w: calibration evidence failed revalidation: %v", ErrGateA, err)
		}
		sum := sha256.Sum256(raw)
		r := c.Rungs[*c.SelectedIndex]
		p.Families = append(p.Families, production.SealedFamily{Family: c.Family, ActuatorID: c.ActuatorID, Params: r.Params, LadderIndex: r.Index,
			ReceiptSHA256: r.ReceiptSHA256, CalibrationSHA256: hex.EncodeToString(sum[:])})
	}
	sort.Slice(p.Families, func(i, j int) bool { return p.Families[i].Family < p.Families[j].Family })

	return p, p.Validate(s)
}

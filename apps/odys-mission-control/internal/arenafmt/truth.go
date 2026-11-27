package arenafmt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
)

// ErrSealMismatch: the canonical truth does not hash to the recorded seal.
var ErrSealMismatch = errors.New("arenafmt: truth seal mismatch")

// Truth mirrors evaluator.canonicalTruth, the sealed wire form. Field order
// is the struct order, durations are integer nanoseconds and every array is
// [] (never null) in canonical bytes.
type Truth struct {
	SchemaVersion       string             `json:"schema_version"`
	EpisodeID           string             `json:"episode_id"`
	PlanID              string             `json:"plan_id"`
	Arm                 string             `json:"arm"`
	Variant             string             `json:"variant"`
	Traffic             TruthTraffic       `json:"traffic"`
	ObservationWindowNS int64              `json:"observation_window_ns"`
	Relationship        string             `json:"relationship"`
	Faults              []TruthFault       `json:"faults"`
	Seeds               TruthSeeds         `json:"seeds"`
	World               TruthWorld         `json:"world"`
	SlotMappings        []TruthSlotMapping `json:"slot_mappings"`
}

// TruthTraffic mirrors evaluator.canonicalTraffic.
type TruthTraffic struct {
	Kind            string  `json:"kind"`
	BaseRPS         float64 `json:"base_rps"`
	PeakRPS         float64 `json:"peak_rps"`
	BurstDurationNS int64   `json:"burst_duration_ns"`
	BurstPeriodNS   int64   `json:"burst_period_ns"`
	RampDurationNS  int64   `json:"ramp_duration_ns"`
}

// TruthFault mirrors evaluator.canonicalFault.
type TruthFault struct {
	FaultID      string       `json:"fault_id"`
	OffsetNS     int64        `json:"offset_ns"`
	TTLNS        int64        `json:"ttl_ns"`
	Expected     string       `json:"expected"`
	Target       TruthTarget  `json:"target"`
	RecoveryMode string       `json:"recovery_mode"`
	Params       []TruthParam `json:"params"`
}

// TruthTarget mirrors evaluator.canonicalTarget.
type TruthTarget struct {
	Service      string `json:"service"`
	Slot         string `json:"slot"`
	ProviderKind string `json:"provider_kind"`
	ProviderRef  string `json:"provider_ref"`
}

// TruthParam mirrors evaluator.canonicalParam.
type TruthParam struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

// TruthSeeds mirrors evaluator.canonicalSeeds.
type TruthSeeds struct {
	World   int64 `json:"world"`
	Episode int64 `json:"episode"`
}

// TruthWorld mirrors evaluator.canonicalWorld.
type TruthWorld struct {
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
	WorldTruthSHA256  string `json:"world_truth_sha256"`
	GeneratorSHA      string `json:"generator_sha"`
}

// TruthSlotMapping mirrors evaluator.canonicalSlotMapping.
type TruthSlotMapping struct {
	Service string             `json:"service"`
	Slots   []TruthSlotBinding `json:"slots"`
}

// TruthSlotBinding mirrors evaluator.canonicalSlotBinding.
type TruthSlotBinding struct {
	Slot    string   `json:"slot"`
	Targets []string `json:"targets"`
}

// Rules mirrored from evaluator/truth.go, episode/plan.go,
// trafficprofile and fault/provider.
var (
	sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	servicePattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	slotPattern      = regexp.MustCompile(`^[cqdr][0-9]{1,4}$`)
	targetPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)
	faultIDPattern   = regexp.MustCompile(`^F-[A-Z0-9]+(-[A-Z0-9]+)*$`)
	kindPattern      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	refPattern       = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?(/[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?){0,3}$`)
	paramNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

	healthyVariantTraffic = map[string][]string{
		"STEADY": {"LOW", "NORMAL"}, "HIGH_LOAD": {"HIGH_SAFE"}, "BURSTY": {"BURST"}, "RAMPING": {"RAMP"},
	}
	trafficKinds  = map[string]bool{"LOW": true, "NORMAL": true, "HIGH_SAFE": true, "BURST": true, "RAMP": true}
	expected      = map[string]bool{"REQUIRED": true, "PERMITTED": true}
	recoveryModes = map[string]bool{"TARGET_NATIVE_TTL": true, "EXTERNAL_LEASE_TTL": true, "CONTROLLER_RECONCILE": true}
)

const (
	maxRequestsPerSecond = 100
	maxParams            = 16
	maxRefLength         = 200
)

// normalized mirrors evaluator.EvaluatorTruth.normalized on the wire form:
// params by name, faults by (offset, id), slots by kind letter then number,
// mappings by service; every slice non-nil.
func (t Truth) normalized() Truth {
	out := t
	out.Faults = make([]TruthFault, 0, len(t.Faults))
	for _, f := range t.Faults {
		f.Params = append([]TruthParam{}, f.Params...)
		sort.Slice(f.Params, func(i, j int) bool { return f.Params[i].Name < f.Params[j].Name })
		out.Faults = append(out.Faults, f)
	}
	sort.SliceStable(out.Faults, func(i, j int) bool {
		a, b := out.Faults[i], out.Faults[j]
		if a.OffsetNS != b.OffsetNS {
			return a.OffsetNS < b.OffsetNS
		}

		return a.FaultID < b.FaultID
	})
	out.SlotMappings = make([]TruthSlotMapping, 0, len(t.SlotMappings))
	for _, m := range t.SlotMappings {
		slots := make([]TruthSlotBinding, 0, len(m.Slots))
		for _, s := range m.Slots {
			slots = append(slots, TruthSlotBinding{Slot: s.Slot, Targets: append([]string{}, s.Targets...)})
		}
		sort.SliceStable(slots, func(i, j int) bool { return slotLess(slots[i].Slot, slots[j].Slot) })
		out.SlotMappings = append(out.SlotMappings, TruthSlotMapping{Service: m.Service, Slots: slots})
	}
	sort.SliceStable(out.SlotMappings, func(i, j int) bool { return out.SlotMappings[i].Service < out.SlotMappings[j].Service })

	return out
}

func slotLess(a, b string) bool {
	if a == "" || b == "" || a[0] != b[0] {
		return a < b
	}
	na, errA := strconv.Atoi(a[1:])
	nb, errB := strconv.Atoi(b[1:])
	if errA != nil || errB != nil || na == nb {
		return a < b
	}

	return na < nb
}

// Validate mirrors evaluator.EvaluatorTruth.Validate including the plan,
// traffic-profile and provider rules it delegates to. It runs on the
// normalized truth, as arena's Seal does.
func (t Truth) Validate() error {
	if !ValidEpisodeID(t.EpisodeID) {
		return invalid("truth: invalid episode id")
	}
	if err := t.validatePlan(); err != nil {
		return invalid("truth: plan: %v", err)
	}
	if !sha256HexPattern.MatchString(t.World.WorldBundleSHA256) || !sha256HexPattern.MatchString(t.World.WorldTruthSHA256) {
		return invalid("truth: world sha256 must be 64 lowercase hex characters")
	}
	if t.World.GeneratorSHA == "" || !targetPattern.MatchString(t.World.GeneratorSHA) {
		return invalid("truth: invalid generator sha")
	}
	for _, f := range t.Faults {
		if !servicePattern.MatchString(f.Target.Service) {
			return invalid("truth: fault %s: invalid target service", f.FaultID)
		}
		if f.Target.Slot != "" && !slotPattern.MatchString(f.Target.Slot) {
			return invalid("truth: fault %s: invalid target slot", f.FaultID)
		}
		if !kindPattern.MatchString(f.Target.ProviderKind) {
			return invalid("truth: fault %s: invalid provider kind", f.FaultID)
		}
		ref := f.Target.ProviderRef
		if len(ref) == 0 || len(ref) > maxRefLength || !refPattern.MatchString(ref) || ContainsSecretMarker(ref) {
			return invalid("truth: fault %s: invalid provider ref", f.FaultID)
		}
		if !recoveryModes[f.RecoveryMode] {
			return invalid("truth: fault %s: invalid recovery mode", f.FaultID)
		}
		seen := map[string]bool{}
		for _, p := range f.Params {
			if seen[p.Name] {
				return invalid("truth: fault %s: duplicate param %q", f.FaultID, p.Name)
			}
			seen[p.Name] = true
			if !paramNamePattern.MatchString(p.Name) || ContainsSecretMarker(p.Name) {
				return invalid("truth: fault %s: param name %q not allowed", f.FaultID, p.Name)
			}
		}
		if len(seen) > maxParams {
			return invalid("truth: fault %s: too many params", f.FaultID)
		}
	}
	seenService := map[string]bool{}
	for _, m := range t.SlotMappings {
		if !servicePattern.MatchString(m.Service) || seenService[m.Service] {
			return invalid("truth: slot mapping: invalid or duplicate service")
		}
		seenService[m.Service] = true
		seenSlot := map[string]bool{}
		for _, s := range m.Slots {
			if !slotPattern.MatchString(s.Slot) || seenSlot[s.Slot] || len(s.Targets) == 0 {
				return invalid("truth: slot mapping %s: invalid, duplicate or empty slot", m.Service)
			}
			seenSlot[s.Slot] = true
			for _, target := range s.Targets {
				if !targetPattern.MatchString(target) {
					return invalid("truth: slot mapping %s/%s: invalid target", m.Service, s.Slot)
				}
			}
		}
	}

	return nil
}

func (t Truth) validatePlan() error {
	if t.PlanID == "" {
		return errors.New("empty plan ID")
	}
	if t.ObservationWindowNS <= 0 {
		return errors.New("observation window must be positive")
	}
	if err := t.Traffic.validate(); err != nil {
		return err
	}
	switch t.Arm {
	case "HEALTHY":
		if len(t.Faults) != 0 {
			return errors.New("healthy plan carries faults")
		}
		if t.Relationship != "" {
			return errors.New("healthy plan carries a relationship")
		}
		kinds, ok := healthyVariantTraffic[t.Variant]
		if !ok {
			return fmt.Errorf("unknown healthy variant %q", t.Variant)
		}
		for _, k := range kinds {
			if k == t.Traffic.Kind {
				return nil
			}
		}

		return fmt.Errorf("variant %s does not admit traffic %s", t.Variant, t.Traffic.Kind)
	case "FAULTED":
		if t.Variant != "" {
			return errors.New("faulted plan carries a healthy variant")
		}
		if len(t.Faults) == 0 {
			return errors.New("faulted plan has no faults")
		}
	default:
		return fmt.Errorf("unknown arm %q", t.Arm)
	}
	seen := map[string]bool{}
	for _, f := range t.Faults {
		if !faultIDPattern.MatchString(f.FaultID) {
			return fmt.Errorf("fault id %q", f.FaultID)
		}
		if seen[f.FaultID] {
			return fmt.Errorf("fault %s scheduled more than once", f.FaultID)
		}
		seen[f.FaultID] = true
		if !expected[f.Expected] {
			return fmt.Errorf("fault %s: invalid expected effect", f.FaultID)
		}
		if f.OffsetNS < 0 || f.TTLNS <= 0 {
			return fmt.Errorf("fault %s: offset must be >= 0 and TTL > 0", f.FaultID)
		}
		if f.OffsetNS+f.TTLNS > t.ObservationWindowNS {
			return fmt.Errorf("fault %s ends beyond the observation window", f.FaultID)
		}
	}
	if len(t.Faults) < 2 {
		if t.Relationship != "" {
			return errors.New("relationship on a single-fault plan")
		}

		return nil
	}
	switch t.Relationship {
	case "independent":
		return nil
	case "causal_chain":
		for i := 1; i < len(t.Faults); i++ {
			prev, cur := t.Faults[i-1], t.Faults[i]
			if cur.OffsetNS <= prev.OffsetNS || cur.OffsetNS >= prev.OffsetNS+prev.TTLNS {
				return fmt.Errorf("fault %s breaks the causal chain", cur.FaultID)
			}
		}

		return nil
	default:
		return fmt.Errorf("multi-fault plan needs causal_chain or independent, got %q", t.Relationship)
	}
}

func (p TruthTraffic) validate() error {
	rateOK := func(r float64) bool { return r > 0 && r <= maxRequestsPerSecond }
	if !trafficKinds[p.Kind] {
		return fmt.Errorf("unknown traffic kind %q", p.Kind)
	}
	if !rateOK(p.BaseRPS) {
		return errors.New("base_rps out of range")
	}
	switch p.Kind {
	case "LOW", "NORMAL", "HIGH_SAFE":
		if p.PeakRPS != 0 || p.BurstDurationNS != 0 || p.BurstPeriodNS != 0 || p.RampDurationNS != 0 {
			return errors.New("constant-rate traffic takes no shape parameters")
		}
	case "BURST":
		if !rateOK(p.PeakRPS) || p.PeakRPS <= p.BaseRPS || p.BurstDurationNS <= 0 || p.BurstPeriodNS <= p.BurstDurationNS || p.RampDurationNS != 0 {
			return errors.New("invalid BURST shape")
		}
	case "RAMP":
		if !rateOK(p.PeakRPS) || p.PeakRPS <= p.BaseRPS || p.RampDurationNS <= 0 || p.BurstDurationNS != 0 || p.BurstPeriodNS != 0 {
			return errors.New("invalid RAMP shape")
		}
	}

	return nil
}

// CanonicalTruth normalizes, validates and encodes a truth exactly as
// arena's Seal does. Used by the synthetic writer.
func CanonicalTruth(t Truth) ([]byte, error) {
	t.SchemaVersion = TruthSchema
	t = t.normalized()
	if err := t.Validate(); err != nil {
		return nil, err
	}

	return Marshal(t)
}

// VerifyTruth mirrors evaluator.VerifySealedTruth: strict decode, exact
// schema, the bytes must be the canonical form of a valid truth, and the
// canonical bytes must hash to want.
func VerifyTruth(canonical []byte, want string) (Truth, error) {
	if !ValidSeal(want) {
		return Truth{}, invalid("truth seal grammar")
	}
	dec := json.NewDecoder(bytes.NewReader(canonical))
	dec.DisallowUnknownFields()
	var t Truth
	if err := dec.Decode(&t); err != nil {
		return Truth{}, invalid("truth: not canonical: %v", err)
	}
	if dec.More() {
		return Truth{}, invalid("truth: trailing data")
	}
	if t.SchemaVersion != TruthSchema {
		return Truth{}, invalid("truth: not canonical: schema %q", t.SchemaVersion)
	}
	again, err := CanonicalTruth(t)
	if err != nil {
		return Truth{}, err
	}
	if !bytes.Equal(again, canonical) {
		return Truth{}, invalid("truth: not canonical")
	}
	if SealOf(canonical) != want {
		return Truth{}, fmt.Errorf("%w: %w", ErrInvalid, ErrSealMismatch)
	}

	return t.normalized(), nil
}

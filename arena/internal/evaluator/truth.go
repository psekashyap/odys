// Package evaluator holds the privileged, evaluator-only representations of
// an episode: EvaluatorTruth (what was really done, sealed at TRUTH_SEALED
// before OBSERVING) and EvaluatorOutcome (what the evaluator concluded).
//
// Nothing here is Brain input. The Brain-facing package
// (internal/brainview) imports the standard library only and so cannot name
// any type in this package; BrainView is built from raw telemetry, never
// from these types.
package evaluator

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// TruthSchemaVersion identifies the canonical EvaluatorTruth encoding.
const TruthSchemaVersion = "arena.evaluator.truth.v1"

// EvaluatorTruth is the privileged experiment truth of one episode: the
// admitted plan (arm, variant, traffic, window, faults, schedule, expected
// effects, relationship), each fault's real target and parameters, the
// seeds, the world identity, and the private per-service slot -> real target
// mapping. It holds no runtime timestamps, random salt or generated value:
// every field is experiment truth and every duration is plan-relative, so
// the same semantic truth always has the same canonical bytes and seal.
type EvaluatorTruth struct {
	EpisodeID         string
	PlanID            string
	Arm               episode.EpisodeArm
	Variant           episode.HealthyVariant
	Traffic           trafficprofile.Profile
	ObservationWindow time.Duration
	Relationship      episode.CompoundRelationship
	Faults            []FaultTruth
	Seeds             Seeds
	World             WorldIdentity
	SlotMappings      []ServiceSlotMapping
}

// FaultTruth is one scheduled fault as it was really bound.
type FaultTruth struct {
	FaultID      string
	Offset       time.Duration // from start of OBSERVING
	TTL          time.Duration
	Expected     episode.ExpectedEffect
	Target       FaultTarget
	RecoveryMode controlstate.RecoveryMode
	Params       []Param
}

// FaultTarget is the real target of a fault: the affected service, the
// service-local slot when the fault acts on one dependency, and the provider
// locator.
type FaultTarget struct {
	Service      string
	Slot         string
	ProviderKind provider.Kind
	ProviderRef  provider.Ref
}

type Param struct {
	Name  string
	Value int64
}

type Seeds struct {
	World   int64
	Episode int64
}

// WorldIdentity binds the truth to the generated world.
type WorldIdentity struct {
	WorldBundleSHA256 string
	WorldTruthSHA256  string
	GeneratorSHA      string
}

// ServiceSlotMapping is the private mapping of one service's opaque slots to
// real targets.
type ServiceSlotMapping struct {
	Service string
	Slots   []SlotBinding
}

// SlotBinding maps one opaque slot (c<N>, r<N>, q<N>, d<N>) to its real
// target(s). Route targets keep configuration order.
type SlotBinding struct {
	Slot    string
	Targets []string
}

// FaultBinding is the per-fault input that the plan does not carry.
type FaultBinding struct {
	Target       FaultTarget
	RecoveryMode controlstate.RecoveryMode
	Params       map[string]int64
}

// TruthInput assembles an EvaluatorTruth from the admitted plan and the
// facts bound to it before OBSERVING.
type TruthInput struct {
	EpisodeID string
	Plan      episode.EpisodePlan
	Bindings  map[string]FaultBinding // by fault ID
	Seeds     Seeds
	World     WorldIdentity
	Slots     map[string]config.SlotGroundTruth // by service
}

var ErrInvalidTruth = errors.New("evaluator: invalid truth")

var (
	sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	servicePattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	slotPattern      = regexp.MustCompile(`^[cqdr][0-9]{1,4}$`)
	targetPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)
)

// NewTruth builds a normalized, validated EvaluatorTruth. Map inputs are
// ordered deterministically and faults are ordered by (offset, fault ID),
// which preserves causal_chain schedule order (its offsets strictly
// increase) and normalizes independent plans.
func NewTruth(in TruthInput) (EvaluatorTruth, error) {
	// The plan is validated as given, before normalization, so a
	// causal_chain whose schedule order is not its causal order is rejected
	// rather than silently reordered.
	if err := in.Plan.Validate(); err != nil {
		return EvaluatorTruth{}, fmt.Errorf("%w: plan: %v", ErrInvalidTruth, err)
	}

	t := EvaluatorTruth{
		EpisodeID:         in.EpisodeID,
		PlanID:            in.Plan.ID,
		Arm:               in.Plan.Arm,
		Variant:           in.Plan.Variant,
		Traffic:           in.Plan.Traffic,
		ObservationWindow: in.Plan.ObservationWindow,
		Relationship:      in.Plan.Relationship,
		Seeds:             in.Seeds,
		World:             in.World,
	}

	if len(in.Bindings) != len(in.Plan.Faults) {
		return EvaluatorTruth{}, fmt.Errorf("%w: %d binding(s) for %d fault(s)", ErrInvalidTruth, len(in.Bindings), len(in.Plan.Faults))
	}
	for _, f := range in.Plan.Faults {
		b, ok := in.Bindings[f.FaultID]
		if !ok {
			return EvaluatorTruth{}, fmt.Errorf("%w: fault %s has no binding", ErrInvalidTruth, f.FaultID)
		}
		t.Faults = append(t.Faults, FaultTruth{
			FaultID:      f.FaultID,
			Offset:       f.Offset,
			TTL:          f.TTL,
			Expected:     f.Expected,
			Target:       b.Target,
			RecoveryMode: b.RecoveryMode,
			Params:       paramsFromMap(b.Params),
		})
	}

	services := make([]string, 0, len(in.Slots))
	for s := range in.Slots {
		services = append(services, s)
	}
	sort.Strings(services)
	for _, s := range services {
		t.SlotMappings = append(t.SlotMappings, ServiceSlotMapping{Service: s, Slots: bindingsFromGroundTruth(in.Slots[s])})
	}

	t = t.normalized()
	if err := t.Validate(); err != nil {
		return EvaluatorTruth{}, err
	}

	return t, nil
}

func paramsFromMap(m map[string]int64) []Param {
	out := make([]Param, 0, len(m))
	for k, v := range m {
		out = append(out, Param{Name: k, Value: v})
	}

	return out
}

func bindingsFromGroundTruth(g config.SlotGroundTruth) []SlotBinding {
	var out []SlotBinding
	for _, m := range []map[string]string{g.Calls, g.Queues, g.Datastores} {
		for slot, target := range m {
			out = append(out, SlotBinding{Slot: slot, Targets: []string{target}})
		}
	}
	for slot, targets := range g.Routes {
		out = append(out, SlotBinding{Slot: slot, Targets: append([]string(nil), targets...)})
	}

	return out
}

// normalized returns a deep copy in canonical order.
func (t EvaluatorTruth) normalized() EvaluatorTruth {
	out := t
	out.Faults = make([]FaultTruth, 0, len(t.Faults))
	for _, f := range t.Faults {
		f.Params = append([]Param(nil), f.Params...)
		sort.Slice(f.Params, func(i, j int) bool { return f.Params[i].Name < f.Params[j].Name })
		out.Faults = append(out.Faults, f)
	}
	sort.SliceStable(out.Faults, func(i, j int) bool {
		a, b := out.Faults[i], out.Faults[j]
		if a.Offset != b.Offset {
			return a.Offset < b.Offset
		}

		return a.FaultID < b.FaultID
	})

	out.SlotMappings = make([]ServiceSlotMapping, 0, len(t.SlotMappings))
	for _, m := range t.SlotMappings {
		slots := make([]SlotBinding, 0, len(m.Slots))
		for _, s := range m.Slots {
			slots = append(slots, SlotBinding{Slot: s.Slot, Targets: append([]string(nil), s.Targets...)})
		}
		sort.SliceStable(slots, func(i, j int) bool { return slotLess(slots[i].Slot, slots[j].Slot) })
		out.SlotMappings = append(out.SlotMappings, ServiceSlotMapping{Service: m.Service, Slots: slots})
	}
	sort.SliceStable(out.SlotMappings, func(i, j int) bool { return out.SlotMappings[i].Service < out.SlotMappings[j].Service })

	return out
}

// slotLess orders slots by kind letter then number (c2 < c10).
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

// Plan reconstructs the episode plan the truth was sealed from.
func (t EvaluatorTruth) Plan() episode.EpisodePlan {
	p := episode.EpisodePlan{
		ID:                t.PlanID,
		Arm:               t.Arm,
		Variant:           t.Variant,
		Traffic:           t.Traffic,
		ObservationWindow: t.ObservationWindow,
		Relationship:      t.Relationship,
	}
	for _, f := range t.Faults {
		p.Faults = append(p.Faults, episode.FaultSchedule{FaultID: f.FaultID, Offset: f.Offset, TTL: f.TTL, Expected: f.Expected})
	}

	return p
}

// Validate checks the truth structurally. Plan rules are CP2's unchanged
// EpisodePlan.Validate.
func (t EvaluatorTruth) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidTruth, fmt.Sprintf(format, args...))
	}

	if !controlstate.ValidEpisodeID(t.EpisodeID) {
		return bad("invalid episode id")
	}
	if err := t.Plan().Validate(); err != nil {
		return bad("plan: %v", err)
	}
	for name, v := range map[string]string{
		"world bundle sha256": t.World.WorldBundleSHA256,
		"world truth sha256":  t.World.WorldTruthSHA256,
	} {
		if !sha256HexPattern.MatchString(v) {
			return bad("%s must be 64 lowercase hex characters", name)
		}
	}
	if t.World.GeneratorSHA == "" || !targetPattern.MatchString(t.World.GeneratorSHA) {
		return bad("invalid generator sha")
	}

	for _, f := range t.Faults {
		if !servicePattern.MatchString(f.Target.Service) {
			return bad("fault %s: invalid target service", f.FaultID)
		}
		if f.Target.Slot != "" && !slotPattern.MatchString(f.Target.Slot) {
			return bad("fault %s: invalid target slot", f.FaultID)
		}
		if !f.Target.ProviderKind.Valid() {
			return bad("fault %s: invalid provider kind", f.FaultID)
		}
		if err := provider.ValidateRef(f.Target.ProviderRef); err != nil {
			return bad("fault %s: %v", f.FaultID, err)
		}
		if !f.RecoveryMode.Valid() {
			return bad("fault %s: invalid recovery mode", f.FaultID)
		}
		params := make(map[string]int64, len(f.Params))
		for _, p := range f.Params {
			if _, dup := params[p.Name]; dup {
				return bad("fault %s: duplicate param %q", f.FaultID, p.Name)
			}
			params[p.Name] = p.Value
		}
		if err := provider.ValidateParams(params); err != nil {
			return bad("fault %s: %v", f.FaultID, err)
		}
	}

	seenService := map[string]bool{}
	for _, m := range t.SlotMappings {
		if !servicePattern.MatchString(m.Service) || seenService[m.Service] {
			return bad("slot mapping: invalid or duplicate service")
		}
		seenService[m.Service] = true
		seenSlot := map[string]bool{}
		for _, s := range m.Slots {
			if !slotPattern.MatchString(s.Slot) || seenSlot[s.Slot] || len(s.Targets) == 0 {
				return bad("slot mapping %s: invalid, duplicate or empty slot", m.Service)
			}
			seenSlot[s.Slot] = true
			for _, target := range s.Targets {
				if !targetPattern.MatchString(target) {
					return bad("slot mapping %s/%s: invalid target", m.Service, s.Slot)
				}
			}
		}
	}

	return nil
}

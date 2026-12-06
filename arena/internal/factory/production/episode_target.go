package production

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// NF-GATE (Track B items 3 and 4): the episode target of a fault plan
// carries what fault/live needs to act on the episode world and nothing
// else.
//
//   - A Kafka episode target names the world topic its consumer's fetch
//     pause applies to (fault/live Target.validateEpisode). The topic is the
//     world's own truth: the queue the generated world binds to the target
//     service's consumer slot (ServiceSlots, the slot truth the live
//     executor assigns), re-derived from the slot's sealed world. Nothing is
//     typed in.
//   - An F-BAD-DEPLOY episode target carries the DEF-010 identity binding
//     (fault/live BadDeployBinding, schema arena.f6.bad-deploy.v1) without
//     namespace or deployment UIDs (an episode binding names none: they are
//     bound with the episode world). It is built only from a human-approved
//     EpisodeBadDeploy; without one the plan is refused.
//
// Every other target is byte-for-byte what it was.
//
// BAD-DEPLOY-SLOT-TARGET-1 (C10, C9 review MINOR-3): guard v4 lets the bad
// image run only on pods of bad_deploy_allow.deployment, while a pilot
// F-BAD-DEPLOY slot's target is selected per world. The approved
// allowance's deployment is therefore either BadDeploySlotTarget (allowance
// policy BadDeployAllowPolicySlotTargetV1: every stage's guard allowance
// names exactly that slot's sealed target, resolved by d9live, never a
// wildcard) or one static deployment (the C9 form), which must be the
// slot's target. A mismatch is refused here, before any Gate-A world, not
// discovered as a guard breach after the slot was consumed.

// Provider kind and actuator names the episode target rules key on.
const (
	episodeKindKafka   = "kafka"
	episodeBadDeployID = "F-BAD-DEPLOY"
	// BadDeploySchemaV1 is fault/live's only accepted F6 binding schema.
	BadDeploySchemaV1 = "arena.f6.bad-deploy.v1"
	// maxBadDeployReplicas is fault/live's bound on min_replicas.
	maxBadDeployReplicas = 10
	// BadDeploySlotTarget is the approved allowance deployment of the
	// slot-target policy: a placeholder d9live replaces, per stage, with the
	// one sealed target of that slot. It never reaches the guard.
	BadDeploySlotTarget = "SEALED_SLOT_TARGET"
	// BadDeployAllowPolicySlotTargetV1 is the versioned guard-allowance
	// policy that binds the allowance to each slot's sealed target.
	BadDeployAllowPolicySlotTargetV1 = "arena.bad-deploy-allow.slot-target.v1"
)

var (
	pinnedImageRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._:/-]*)@sha256:([0-9a-f]{64})$`)
	revision40RE  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	kafkaTopicRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)
	// deploymentNameRE is a Kubernetes DNS-1123 label (a world deployment).
	deploymentNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// EpisodeBadDeploy is the human-approved F-BAD-DEPLOY episode image binding:
// one registered bad build, its variant number and the good image it swaps
// out. d9live derives it from the run configuration's
// stage.families["F-BAD-DEPLOY"] (bad_deploy_allow and qual_extra.bad_deploy,
// the same allowance the Gate-A stage ran under) and the pinned runtime
// image; it never comes from the cluster.
type EpisodeBadDeploy struct {
	// Number is the bad_variant number ("1".."16") the bad build registers.
	Number string `json:"number"`
	// GoodImage is the pinned runtime image (<repo>@sha256:<64 hex>).
	GoodImage string `json:"good_image"`
	// BadImage is the pinned bad image (same repository, another digest).
	BadImage string `json:"bad_image"`
	// Variant is the internal/deployvariant name baked into the bad image.
	Variant string `json:"variant"`
	// RecipeSHA256 / SourceRevision identify the bad build.
	RecipeSHA256   string `json:"recipe_sha256"`
	SourceRevision string `json:"source_revision"`
	// MinReplicas is the smallest desired replica count the fault may run
	// against (1..10).
	MinReplicas int `json:"min_replicas"`
	// AllowDeployment is the guard allowance's deployment as approved:
	// BadDeploySlotTarget or one static deployment name (BAD-DEPLOY-SLOT-
	// TARGET-1).
	AllowDeployment string `json:"allow_deployment"`
}

// Validate checks the binding the way fault/live's BadDeployBinding.validate
// and the DEF-010 driver's admission do, before any plan carries it.
func (b EpisodeBadDeploy) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: F-BAD-DEPLOY episode binding: %s", ErrInvalidSelection, fmt.Sprintf(format, args...))
	}
	n, err := strconv.Atoi(b.Number)
	if err != nil || n < 1 || n > 16 || strconv.Itoa(n) != b.Number {
		return bad("variant number %q is not a bad_variant 1..16", b.Number)
	}
	g := pinnedImageRE.FindStringSubmatch(b.GoodImage)
	x := pinnedImageRE.FindStringSubmatch(b.BadImage)
	switch {
	case g == nil:
		return bad("good image %q is not a pinned <repo>@sha256:<64 hex> reference", b.GoodImage)
	case x == nil:
		return bad("bad image %q is not a pinned <repo>@sha256:<64 hex> reference", b.BadImage)
	case strings.Contains(g[1][strings.LastIndex(g[1], "/")+1:], ":") || strings.Contains(x[1][strings.LastIndex(x[1], "/")+1:], ":"):
		return bad("a tagged image reference is refused (digests only)")
	case g[1] != x[1] || g[2] == x[2]:
		return bad("the bad image must be another digest in the runtime image repository (good %s, bad %s)", b.GoodImage, b.BadImage)
	}
	if _, ok := deployvariant.Lookup(b.Variant); !ok {
		return bad("variant %q is not a registered deploy variant", b.Variant)
	}
	if !sha256Pattern.MatchString(b.RecipeSHA256) || !revision40RE.MatchString(b.SourceRevision) {
		return bad("recipe_sha256 and source_revision must be a sha256 and a 40-hex revision")
	}
	if b.MinReplicas < 1 || b.MinReplicas > maxBadDeployReplicas {
		return bad("min_replicas %d outside 1..%d", b.MinReplicas, maxBadDeployReplicas)
	}
	if b.AllowDeployment != BadDeploySlotTarget && !deploymentNameRE.MatchString(b.AllowDeployment) {
		return bad("allowance deployment %q is neither %s nor one deployment name (no wildcard)", b.AllowDeployment, BadDeploySlotTarget)
	}

	return nil
}

// BadDeployAllowedDeployment is the one deployment guard v4 may let run the
// bad image for an F-BAD-DEPLOY slot whose sealed target is service: the
// slot's target under the slot-target policy, else the static approved
// deployment, which must be that target (BAD-DEPLOY-SLOT-TARGET-1).
func (b EpisodeBadDeploy) BadDeployAllowedDeployment(service string) (string, error) {
	switch {
	case !deploymentNameRE.MatchString(service):
		return "", fmt.Errorf("%w: F-BAD-DEPLOY target %q is not a deployment name", ErrInvalidSelection, service)
	case b.AllowDeployment == BadDeploySlotTarget:
		return service, nil
	case b.AllowDeployment != service:
		return "", fmt.Errorf("%w: the approved bad-deploy allowance names deployment %q, the slot's sealed target is %q (guard v4 would refuse the bad image)",
			ErrInvalidSelection, b.AllowDeployment, service)
	}

	return service, nil
}

// episodeTargetFields returns the extra episode-target keys of a fault plan
// (nil for every target that needs none). world is the slot's sealed world.
func episodeTargetFields(a Authority, r Runtime, slot Slot, f *SlotFault, bd *EpisodeBadDeploy) (map[string]any, error) {
	if f == nil {
		return nil, nil
	}
	if bd != nil && f.ActuatorID != episodeBadDeployID {
		return nil, fmt.Errorf("%w: %s: an F-BAD-DEPLOY binding was supplied for %s", ErrInvalidSelection, slot.ProductionID, f.ActuatorID)
	}
	switch {
	case f.ProviderKind == episodeKindKafka:
		topic, err := EpisodeKafkaTopic(a, r, slot, f)
		if err != nil {
			return nil, err
		}

		return map[string]any{"topic": topic}, nil
	case f.ActuatorID == episodeBadDeployID:
		if bd == nil {
			return nil, fmt.Errorf("%w: %s: F-BAD-DEPLOY needs the human-approved bad-deploy binding (run configuration stage.families[\"F-BAD-DEPLOY\"].bad_deploy_allow); none was supplied", ErrInvalidSelection, slot.ProductionID)
		}
		if err := bd.Validate(); err != nil {
			return nil, err
		}
		if want := r.ArenaImageRepository + "@" + r.ArenaImageDigest; bd.GoodImage != want {
			return nil, fmt.Errorf("%w: %s: bad-deploy good image %s is not the pinned runtime image %s", ErrInvalidSelection, slot.ProductionID, bd.GoodImage, want)
		}
		if bd.SourceRevision != r.GeneratorSHA {
			return nil, fmt.Errorf("%w: %s: bad build source revision %s is not the generator revision %s", ErrInvalidSelection, slot.ProductionID, bd.SourceRevision, r.GeneratorSHA)
		}
		if err := badDeployWorldTarget(a, r, slot, f, bd); err != nil {
			return nil, err
		}
		// The bound bad_variant must be the registered one (fault/live
		// refuses an unregistered bad_variant). A pending (Gate-A not yet
		// run) check passes nil params and binds the number only.
		if v, ok := f.Params["bad_variant"]; f.ParametersSealed && (!ok || strconv.FormatInt(v, 10) != bd.Number) {
			return nil, fmt.Errorf("%w: %s: bad_variant %d is not the approved variant %s", ErrInvalidSelection, slot.ProductionID, v, bd.Number)
		}

		return map[string]any{
			"bad_images": map[string]any{bd.Number: bd.BadImage},
			"bad_deploy": map[string]any{"schema": BadDeploySchemaV1, "good_image": bd.GoodImage, "min_replicas": bd.MinReplicas,
				"variants": map[string]any{bd.Number: map[string]any{"image": bd.BadImage, "variant": bd.Variant,
					"recipe_sha256": bd.RecipeSHA256, "source_revision": bd.SourceRevision}}},
		}, nil
	}

	return nil, nil
}

// badDeployWorldTarget checks that the guard allowance can name the slot's
// target: the target is a service of the slot's sealed world (regenerated
// from its sealed inputs) and the approved allowance deployment resolves to
// it (BAD-DEPLOY-SLOT-TARGET-1).
func badDeployWorldTarget(a Authority, r Runtime, slot Slot, f *SlotFault, bd *EpisodeBadDeploy) error {
	if _, err := bd.BadDeployAllowedDeployment(f.TargetService); err != nil {
		return fmt.Errorf("%s: %w", slot.ProductionID, err)
	}
	b, err := worldgen.Generate(GenerationInput(a, r, slot.Regime, slot.Seed, slot.LoadProfile))
	if err != nil {
		return fmt.Errorf("%w: %s: bad-deploy target: world generation: %v", ErrInvalidSelection, slot.ProductionID, err)
	}
	if slot.WorldBundleSHA256 == "" || b.WorldBundleSHA256 != slot.WorldBundleSHA256 {
		return fmt.Errorf("%w: %s: bad-deploy target: the regenerated world %s is not the sealed world %q", ErrInvalidSelection, slot.ProductionID, b.WorldBundleSHA256, slot.WorldBundleSHA256)
	}
	slots, err := ServiceSlots(b)
	if err != nil {
		return fmt.Errorf("%w: %s: bad-deploy target: %v", ErrInvalidSelection, slot.ProductionID, err)
	}
	if _, ok := slots[f.TargetService]; !ok {
		return fmt.Errorf("%w: %s: bad-deploy target: the sealed world has no service %s", ErrInvalidSelection, slot.ProductionID, f.TargetService)
	}

	return nil
}

// WorldDeclaresQueues reports whether the slot's sealed world (regenerated
// from its sealed inputs and checked against its bundle hash) declares any
// queue: Q01 then requires its queue series (C10).
func WorldDeclaresQueues(a Authority, r Runtime, slot Slot) (bool, error) {
	b, err := worldgen.Generate(GenerationInput(a, r, slot.Regime, slot.Seed, slot.LoadProfile))
	if err != nil {
		return false, fmt.Errorf("%w: %s: world generation: %v", ErrInvalidSelection, slot.ProductionID, err)
	}
	if slot.WorldBundleSHA256 == "" || b.WorldBundleSHA256 != slot.WorldBundleSHA256 {
		return false, fmt.Errorf("%w: %s: the regenerated world %s is not the sealed world %q", ErrInvalidSelection, slot.ProductionID, b.WorldBundleSHA256, slot.WorldBundleSHA256)
	}

	return len(b.World.Queues) > 0, nil
}

// EpisodeKafkaTopic is the world topic of a Kafka consumer slot: the queue
// the slot's sealed world binds to the target service's queue slot. The
// world is regenerated from the slot's sealed inputs and must be the sealed
// bundle; a missing slot, service, queue or a malformed topic refuses.
func EpisodeKafkaTopic(a Authority, r Runtime, slot Slot, f *SlotFault) (string, error) {
	bad := func(format string, args ...any) (string, error) {
		return "", fmt.Errorf("%w: %s: kafka episode topic: %s", ErrInvalidSelection, slot.ProductionID, fmt.Sprintf(format, args...))
	}
	if f == nil || f.ProviderKind != episodeKindKafka {
		return bad("not a kafka fault")
	}
	if len(f.TargetSlot) < 2 || f.TargetSlot[0] != 'q' {
		return bad("target %s has no consumer queue slot qN (%q)", f.TargetService, f.TargetSlot)
	}
	b, err := worldgen.Generate(GenerationInput(a, r, slot.Regime, slot.Seed, slot.LoadProfile))
	if err != nil {
		return bad("world generation: %v", err)
	}
	if slot.WorldBundleSHA256 == "" || b.WorldBundleSHA256 != slot.WorldBundleSHA256 {
		return bad("the regenerated world %s is not the sealed world %q", b.WorldBundleSHA256, slot.WorldBundleSHA256)
	}
	if b.World.AsyncTransport == nil || b.World.AsyncTransport.Provider != episodeKindKafka {
		return bad("the sealed world's async transport is not kafka")
	}
	slots, err := ServiceSlots(b)
	if err != nil {
		return bad("%v", err)
	}
	s, ok := slots[f.TargetService]
	if !ok {
		return bad("the world has no service %s", f.TargetService)
	}
	topic := s.Queues[f.TargetSlot]
	if !kafkaTopicRE.MatchString(topic) {
		return bad("%s slot %s binds no plain topic name (%q)", f.TargetService, f.TargetSlot, topic)
	}
	consumed := false
	for _, q := range b.World.Queues {
		consumed = consumed || (q.Name == topic && q.Consumer == f.TargetService)
	}
	if !consumed {
		return bad("%s does not consume the world queue %s bound to slot %s", f.TargetService, topic, f.TargetSlot)
	}

	return topic, nil
}

// CheckEpisodeTarget is the pre-Gate-A check of a pending pilot fault
// slot's episode target: it refuses, before any Gate-A world exists, a slot
// whose episode target could never be built (a Kafka consumer slot without
// a world topic; F-BAD-DEPLOY without a valid human-approved binding, or a
// binding supplied for another family, or an approved variant that is not
// the authority's predeclared bad_variant rung). The bound plan re-derives
// the target from the same inputs (BindGateA).
func (p PilotSlotPlan) CheckEpisodeTarget(bd *EpisodeBadDeploy) error {
	if !p.AwaitingGateA() {
		return fmt.Errorf("%w: %s is not a pilot fault slot awaiting Gate-A", ErrInvalidSelection, p.ProductionID)
	}
	f := p.Fault
	pending := &SlotFault{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
		TargetService: f.TargetService, TargetSlot: f.TargetSlot}
	if _, err := episodeTargetFields(p.view.authority, p.sched.Runtime, p.slot, pending, bd); err != nil {
		return err
	}
	// F-BAD-DEPLOY is single-rung (validateNFBinding), so the bad_variant
	// Gate-A can admit is known now: it must be the approved variant, or
	// BindGateA would refuse it only after the slot's Gate-A had run.
	if f.ActuatorID == episodeBadDeployID {
		if len(f.AdmissibleRungs) != 1 {
			return fmt.Errorf("%w: %s: F-BAD-DEPLOY needs exactly one predeclared rung, the authority ladder has %d", ErrInvalidSelection, p.ProductionID, len(f.AdmissibleRungs))
		}
		if v, ok := f.AdmissibleRungs[0]["bad_variant"]; !ok || strconv.FormatInt(v, 10) != bd.Number {
			return fmt.Errorf("%w: %s: the authority's bad_variant rung %v is not the approved variant %s", ErrInvalidSelection, p.ProductionID, f.AdmissibleRungs[0], bd.Number)
		}
	}

	return nil
}

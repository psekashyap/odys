package live

// DEF-010 F-BAD-DEPLOY identity binding (schema arena.f6.bad-deploy.v1).
//
// A target that carries a BadDeployBinding runs the image swap on the
// strict path below; a target without one keeps the legacy behaviour
// unchanged (its existing regression tests stay as they are), but it can no
// longer be qualified by the production Gate-A wrapper (Config.Validate).
//
// The binding makes every identity the fault touches exact and checkable:
//
//   - the good image is a pinned digest, and it must be the template image and
//     the image every serving pod is actually running (kubelet imageID) before
//     anything is mutated;
//   - each bad_variant number names exactly one pinned bad image digest, the
//     registered arena-node deploy variant it carries (internal/deployvariant),
//     the sha256 of the derived-image recipe and the source revision;
//   - the namespace and the Deployment must be arena-ctl owned (and, for a
//     fixed Gate-A target, the exact UIDs the operator bound);
//   - activation is the completed rollout of the bad revision with every
//     serving pod running the pinned bad digest; recovery is the completed
//     rollout of the good revision with every serving pod back on the pinned
//     good digest. Anything else fails closed and leaves the journal active
//     so a later Revert (or the qualification cleanup) still restores.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// BadDeploySchemaV1 is the only accepted binding schema.
const BadDeploySchemaV1 = "arena.f6.bad-deploy.v1"

// Ownership labels every arena-ctl generated world carries (worldgen).
const (
	ownedLabel     = "arena.aiops/owned"
	managedByLabel = "app.kubernetes.io/managed-by"
	managedByValue = "arena-ctl"
	appNameLabel   = "app.kubernetes.io/name"
)

const maxBadDeployReplicas = 10

var (
	hex64      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hex40      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	imageIDDig = regexp.MustCompile(`sha256:([0-9a-f]{64})$`)
)

// BadDeployBinding is the operator-declared F6 identity binding.
type BadDeployBinding struct {
	Schema string `json:"schema"`
	// GoodImage is the exact pinned good image (<repo>@sha256:<64 hex>).
	GoodImage string `json:"good_image"`
	// NamespaceUID and DeploymentUID bind a fixed (Gate-A) target to the
	// exact objects deployed. An episode target leaves both empty: its
	// namespace is bound late, and ownership labels are still enforced.
	NamespaceUID  string `json:"namespace_uid,omitempty"`
	DeploymentUID string `json:"deployment_uid,omitempty"`
	// MinReplicas is the smallest desired replica count the fault may run
	// against (1..10). DEF-010 requires the regression to be observable at
	// replicas >= 2; the readiness-passing variant also makes it observable
	// at 1.
	MinReplicas int `json:"min_replicas"`
	// Variants maps each bad_variant number to its exact bad build.
	Variants map[string]BadVariantBinding `json:"variants"`
}

// BadVariantBinding is one registered bad build.
type BadVariantBinding struct {
	// Image is the pinned derived bad image.
	Image string `json:"image"`
	// Variant is the deployvariant name baked into it.
	Variant string `json:"variant"`
	// RecipeSHA256 is the sha256 of Dockerfile.bad-deploy-v1 as built.
	RecipeSHA256 string `json:"recipe_sha256"`
	// SourceRevision is the source revision of both good and bad images.
	SourceRevision string `json:"source_revision"`
}

// pinnedDigest returns the 64-hex digest of an immutable image reference.
func pinnedDigest(ref string) (string, bool) {
	parts := strings.Split(ref, "@sha256:")
	if len(parts) != 2 || parts[0] == "" || !hex64.MatchString(parts[1]) {
		return "", false
	}

	return parts[1], true
}

// runningDigest returns the digest of a kubelet-reported imageID, which is
// "sha256:<hex>" or "<repo>@sha256:<hex>" depending on the runtime.
func runningDigest(imageID string) (string, bool) {
	m := imageIDDig.FindStringSubmatch(imageID)
	if m == nil {
		return "", false
	}

	return m[1], true
}

func (b *BadDeployBinding) validate(t Target) error {
	if b == nil {
		return nil
	}
	if t.Kind != provider.KindKubernetes {
		return errors.New("bad_deploy binds only a kubernetes target")
	}
	if b.Schema != BadDeploySchemaV1 {
		return fmt.Errorf("bad_deploy schema must be %s", BadDeploySchemaV1)
	}
	good, ok := pinnedDigest(b.GoodImage)
	if !ok {
		return errors.New("bad_deploy good_image must be a pinned <repo>@sha256:<64 hex> reference")
	}
	if t.Scope == ScopeEpisode {
		if b.NamespaceUID != "" || b.DeploymentUID != "" {
			return errors.New("an episode bad_deploy binding names no UIDs: they are bound with the episode world")
		}
	} else if b.NamespaceUID == "" || b.DeploymentUID == "" {
		return errors.New("a fixed bad_deploy target binds the exact namespace_uid and deployment_uid")
	}
	if b.MinReplicas < 1 || b.MinReplicas > maxBadDeployReplicas {
		return fmt.Errorf("bad_deploy min_replicas must be 1..%d", maxBadDeployReplicas)
	}
	if len(b.Variants) == 0 || len(b.Variants) != len(t.BadImages) {
		return errors.New("bad_deploy variants must register exactly the bad_images")
	}
	for k, v := range b.Variants {
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 || n > 16 || strconv.Itoa(n) != k {
			return fmt.Errorf("bad_deploy variant %q is not a bad_variant number 1..16", k)
		}
		bad, ok := pinnedDigest(v.Image)
		if !ok {
			return fmt.Errorf("bad_deploy variant %s image must be a pinned digest", k)
		}
		if bad == good {
			return fmt.Errorf("bad_deploy variant %s has the good image digest", k)
		}
		if t.BadImages[k] != v.Image {
			return fmt.Errorf("bad_deploy variant %s differs from bad_images", k)
		}
		if _, ok := deployvariant.Lookup(v.Variant); !ok {
			return fmt.Errorf("bad_deploy variant %s names an unregistered deploy variant", k)
		}
		if !hex64.MatchString(v.RecipeSHA256) || !hex40.MatchString(v.SourceRevision) {
			return fmt.Errorf("bad_deploy variant %s needs recipe_sha256 and source_revision", k)
		}
	}

	return nil
}

// validateGateABadDeploy: the production Gate-A wrapper (the only writer of
// qualification_attempt_id) may qualify F-BAD-DEPLOY only on a bound target.
func (c Config) validateGateABadDeploy() error {
	if c.QualificationAttemptID == "" {
		return nil
	}
	ref, ok := c.Qualify[actuator.ActuatorBadDeploy]
	if !ok {
		return nil
	}
	if c.Targets[ref].BadDeploy == nil {
		return fmt.Errorf("qualify %s: Gate-A needs the %s identity binding", actuator.ActuatorBadDeploy, BadDeploySchemaV1)
	}

	return nil
}

func (h *kubeHandle) bdInvalid(format string, args ...any) error {
	return h.invalid("F6 binding: " + fmt.Sprintf(format, args...))
}

// bdCheckOwnership refuses any namespace or Deployment arena-ctl does not
// own, and any UID other than the bound ones.
func (h *kubeHandle) bdCheckOwnership(ctx context.Context, d kubectl.Deployment) error {
	b := h.t.BadDeploy
	ns, found, err := h.kube.GetNamespace(ctx, h.t.Namespace)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return h.unreachable()
	}
	if !found || ns.Deleting || ns.Labels[ownedLabel] != "true" || ns.Labels[managedByLabel] != managedByValue {
		return h.bdInvalid("namespace is not an owned arena-ctl world")
	}
	if b.NamespaceUID != "" && ns.UID != b.NamespaceUID {
		return h.bdInvalid("namespace UID differs from the bound UID")
	}
	if d.Deleting || d.Labels[ownedLabel] != "true" || d.Labels[managedByLabel] != managedByValue || d.Labels[appNameLabel] != h.t.Deployment {
		return h.bdInvalid("deployment is not an owned arena-ctl workload")
	}
	if b.DeploymentUID != "" && d.UID != b.DeploymentUID {
		return h.bdInvalid("deployment UID differs from the bound UID")
	}

	return nil
}

// bdServing is the serving set read by revision AND running digest.
type bdServing struct {
	good, bad int // Ready, non-terminating, on the pinned digest
	badAny    int // non-terminating pods whose template runs the bad image
	pending   int // non-terminating, not Ready yet
	mismatch  int // Ready, but the running digest is not the pinned one
	other     int // Ready on an image that is neither good nor bad
}

func (h *kubeHandle) bdReadServing(ctx context.Context, selector, container, goodRef, badRef string) (bdServing, error) {
	pods, err := h.kube.ListPods(ctx, h.t.Namespace, selector)
	if err != nil {
		if ctx.Err() != nil {
			return bdServing{}, ctx.Err()
		}

		return bdServing{}, h.unreachable()
	}
	goodDig, _ := pinnedDigest(goodRef)
	badDig, _ := pinnedDigest(badRef)

	var s bdServing
	for _, p := range pods {
		if p.Terminating {
			continue
		}
		img := p.Images[container]
		if img == badRef {
			s.badAny++
		}
		if !p.Ready {
			s.pending++

			continue
		}
		running, ok := runningDigest(p.ImageIDs[container])
		switch {
		case img == goodRef && ok && running == goodDig:
			s.good++
		case img == badRef && ok && running == badDig:
			s.bad++
		case img == goodRef || img == badRef:
			s.mismatch++
		default:
			s.other++
		}
	}

	return s, nil
}

func (h *kubeHandle) bdBound() time.Duration {
	if h.t.ReplacementTimeoutSec > 0 {
		return time.Duration(h.t.ReplacementTimeoutSec) * time.Second
	}

	return defaultReplacementTimeout
}

// bdAwaitServing waits, within the bound, for the controller to have
// completed the rollout of want and for every serving pod to run its pinned
// digest. A digest mismatch or a foreign image fails immediately.
func (h *kubeHandle) bdAwaitServing(ctx context.Context, j journal, wantBad bool) error {
	if err := h.awaitRolloutReconciled(ctx); err != nil {
		return err
	}
	deadline := h.deps.Now().Add(h.bdBound())
	for {
		d, err := h.kube.GetDeployment(ctx, h.t.Namespace, h.t.Deployment)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			return h.unreachable()
		}
		s, err := h.bdReadServing(ctx, d.Selector, j.Container, j.Good, j.Bad)
		if err != nil {
			return err
		}
		if s.mismatch > 0 {
			return h.bdInvalid("a serving pod runs a digest other than the pinned one")
		}
		if s.other > 0 {
			return h.bdInvalid("a serving pod runs an image that is neither the good nor the bad build")
		}
		want := h.t.BadDeploy.MinReplicas
		if d.Replicas > want {
			want = d.Replicas
		}
		if wantBad && s.bad >= want && s.good == 0 {
			return nil
		}
		if !wantBad && s.good >= want && s.badAny == 0 {
			return nil
		}
		if !h.deps.Now().Before(deadline) {
			if wantBad {
				return h.bdInvalid("the bad revision did not take over the serving set within the bound")
			}

			return h.bdInvalid("the good revision did not take back the serving set within the bound")
		}
		if err := h.deps.Sleep(ctx, replacementPoll); err != nil {
			return err
		}
	}
}

// applyImageSwapBound is the strict F6 Apply.
func (h *kubeHandle) applyImageSwapBound(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	b := h.t.BadDeploy
	if len(m.Params) != 2 || m.Params["restore_on_recover"] != 1 {
		return provider.ApplyResult{}, h.invalid("image swap needs bad_variant and restore_on_recover=1")
	}
	vb, ok := b.Variants[strconv.FormatInt(m.Params["bad_variant"], 10)]
	if !ok || h.t.BadImages[strconv.FormatInt(m.Params["bad_variant"], 10)] != vb.Image {
		return provider.ApplyResult{}, h.invalid("bad_variant is not a registered bad image")
	}
	bad := vb.Image

	j, exists, d, err := h.read(ctx, m.Key)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	if err := h.bdCheckOwnership(ctx, d); err != nil {
		return provider.ApplyResult{}, err
	}

	if !exists {
		if d.Images[h.t.Container] != b.GoodImage {
			return provider.ApplyResult{}, h.bdInvalid("template image is not the bound good image digest")
		}
		if d.Replicas < b.MinReplicas || d.Replicas > maxBadDeployReplicas {
			return provider.ApplyResult{}, h.bdInvalid("desired replicas %d outside %d..%d", d.Replicas, b.MinReplicas, maxBadDeployReplicas)
		}
		s, err := h.bdReadServing(ctx, d.Selector, h.t.Container, b.GoodImage, bad)
		if err != nil {
			return provider.ApplyResult{}, err
		}
		if s.mismatch > 0 || s.other > 0 || s.badAny > 0 {
			return provider.ApplyResult{}, h.bdInvalid("the serving set is not wholly the pinned good digest")
		}
		if s.good < d.Replicas {
			return provider.ApplyResult{}, h.bdInvalid("only %d of %d replicas serve the good digest", s.good, d.Replicas)
		}

		j = journal{Op: opImageSwap, State: stateActive, Container: h.t.Container, Good: b.GoodImage, Bad: bad, At: h.deps.Now().Unix()}
		if err := h.write(ctx, m.Key, j); err != nil {
			return provider.ApplyResult{}, err
		}
		if err := h.kube.SetImage(ctx, h.t.Namespace, h.t.Deployment, h.t.Container, bad); err != nil {
			return provider.ApplyResult{}, h.unreachable()
		}
		if err := h.bdAwaitServing(ctx, j, true); err != nil {
			// The journal stays active: the qualification cleanup (or
			// any later Revert) restores the good image.
			return provider.ApplyResult{}, err
		}

		return provider.ApplyResult{Created: true, AppliedAt: time.Unix(j.At, 0), TargetIdentityKnown: true}, nil
	}

	if j.Op != opImageSwap || j.Good != b.GoodImage || j.Bad != bad {
		return provider.ApplyResult{}, h.bdInvalid("idempotency key journal differs from this binding")
	}
	if j.State == stateActive {
		if d.Images[j.Container] != j.Bad {
			if err := h.kube.SetImage(ctx, h.t.Namespace, h.t.Deployment, j.Container, j.Bad); err != nil {
				return provider.ApplyResult{}, h.unreachable()
			}
		}
		if err := h.bdAwaitServing(ctx, j, true); err != nil {
			return provider.ApplyResult{}, err
		}
	}

	return provider.ApplyResult{Created: false, AppliedAt: time.Unix(j.At, 0), TargetIdentityKnown: true}, nil
}

// bdPresence is the strict F6 Inspect for an active journal.
func (h *kubeHandle) bdPresence(ctx context.Context, d kubectl.Deployment, j journal) (provider.Presence, error) {
	if err := h.bdCheckOwnership(ctx, d); err != nil {
		return provider.Absent, err
	}
	s, err := h.bdReadServing(ctx, d.Selector, j.Container, j.Good, j.Bad)
	if err != nil {
		return provider.Absent, err
	}
	if s.mismatch > 0 || s.other > 0 {
		return provider.Absent, h.bdInvalid("a serving pod runs an unbound image digest")
	}

	return presence(d.Images[j.Container] == j.Bad || s.badAny > 0 || s.bad > 0), nil
}

// bdBeforeRestore fences the strict F6 Revert: it never writes to a
// workload that is no longer the owned, bound one, and never restores an
// image other than the bound good digest.
func (h *kubeHandle) bdBeforeRestore(ctx context.Context, d kubectl.Deployment, j journal) error {
	if err := h.bdCheckOwnership(ctx, d); err != nil {
		return err
	}
	if j.Good != h.t.BadDeploy.GoodImage {
		return h.bdInvalid("journal good image differs from the bound good image digest")
	}

	return nil
}

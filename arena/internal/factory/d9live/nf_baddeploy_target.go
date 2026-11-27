package d9live

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// BAD-DEPLOY-SLOT-TARGET-1 (C10, C9 review MINOR-3). Guard v4 lets the bad
// image run only on the pods of bad_deploy_allow.deployment (matched by
// name and UID). A pilot F-BAD-DEPLOY slot's target is selected per world,
// so one static deployment in the run configuration matches a slot only by
// chance, and a mismatch is a guard breach after the slot was consumed.
// Under the versioned policy production.BadDeployAllowPolicySlotTargetV1
// the human approves the image (digest, variant, recipe, revision) with
// deployment production.BadDeploySlotTarget, and every stage resolves the
// allowance to exactly its slot's sealed target: the Gate-A binding's
// target for the Gate-A stage; for the episode, the plan's sealed target,
// which must be the admitted Gate-A receipt's target. The approved
// allowance is never modified, the resolved one names one deployment
// (never a wildcard), and each stage seals a record of why it was granted.

// BadDeployAllowanceSchema is the stage's allowance record schema.
const BadDeployAllowanceSchema = "arena.d9.bad-deploy-allowance.v1"

// deploymentNameRE is a Kubernetes DNS-1123 label (one world deployment).
var deploymentNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// BadDeployAllowancePath is where a stage records its resolved allowance.
func BadDeployAllowancePath(stage string) string {
	return stage + "/config/BAD-DEPLOY-ALLOWANCE.json"
}

// checkBadDeployAllowPolicy refuses an allowance whose deployment does not
// fit its policy: the placeholder only under the slot-target policy, a
// concrete deployment name only without one, and no policy without an
// allowance.
func checkBadDeployAllowPolicy(f FamilyProfile) error {
	if f.BadDeployAllow == nil {
		if f.BadDeployAllowPolicy != "" {
			return fmt.Errorf("bad_deploy_allow_policy %q without a bad_deploy_allow", f.BadDeployAllowPolicy)
		}

		return nil
	}
	d := f.BadDeployAllow["deployment"]
	switch f.BadDeployAllowPolicy {
	case production.BadDeployAllowPolicySlotTargetV1:
		if d != production.BadDeploySlotTarget {
			return fmt.Errorf("bad_deploy_allow.deployment %q: policy %s needs exactly %q", d, f.BadDeployAllowPolicy, production.BadDeploySlotTarget)
		}
	case "":
		if !deploymentNameRE.MatchString(d) {
			return fmt.Errorf("bad_deploy_allow.deployment %q is not one deployment name (the slot-target placeholder needs bad_deploy_allow_policy %s)",
				d, production.BadDeployAllowPolicySlotTargetV1)
		}
	default:
		return fmt.Errorf("bad_deploy_allow_policy %q is not %s", f.BadDeployAllowPolicy, production.BadDeployAllowPolicySlotTargetV1)
	}

	return nil
}

// episodeBadDeployAllow is the episode stage's allowance: the plan's
// sealed target (its targets file), which must be the target the admitted
// Gate-A receipt was bound to.
func episodeBadDeployAllow(cfg RunConfig, p production.SlotPlan, lc launchConfig, authSHA string) (map[string]string, []byte, error) {
	if len(p.FaultIDs) != 1 || len(lc.Roots) != 1 || len(lc.Receipts) != 1 {
		return nil, nil, nil
	}
	root, rc := lc.Roots[0], lc.Receipts[0]
	if p.FaultIDs[0] == "F-BAD-DEPLOY" && (root.Service == "" || rc.GateService != root.Service || rc.Actuator != root.Actuator) {
		return nil, nil, fmt.Errorf("F-BAD-DEPLOY episode target %q is not the admitted Gate-A receipt's target %q", root.Service, rc.GateService)
	}

	return stageBadDeployAllow(cfg, p.FaultIDs[0], root.Service, map[string]any{"step": stepName(p.ProductionID, "episode"),
		"production_id": p.ProductionID, "episode_id": p.EpisodeID, "world_bundle_sha256": lc.ExpectedWorldSHA, "authority_sha256": authSHA,
		"gate_a_receipt_sha256": rc.SHA256, "gate_a_target": rc.GateService, "target_source": "plan targets file (sealed) == admitted Gate-A receipt target"})
}

// stageBadDeployAllow resolves the guard allowance one stage of actuatorID
// against service runs under, and the record of the decision (nil, nil for
// any other actuator, or for F-BAD-DEPLOY without an approved allowance:
// the guard then admits no bad image). audit adds the stage's identity.
func stageBadDeployAllow(cfg RunConfig, actuatorID, service string, audit map[string]any) (map[string]string, []byte, error) {
	if actuatorID != "F-BAD-DEPLOY" {
		return nil, nil, nil
	}
	prof := cfg.Stage.Families[actuatorID]
	if prof.BadDeployAllow == nil {
		return nil, nil, nil
	}
	bd, err := EpisodeBadDeploy(cfg)
	if err != nil {
		return nil, nil, err
	}
	dep, err := bd.BadDeployAllowedDeployment(service)
	if err != nil {
		return nil, nil, fmt.Errorf("bad-deploy allowance refused: %v", err)
	}
	allow := make(map[string]string, len(prof.BadDeployAllow))
	for k, v := range prof.BadDeployAllow {
		allow[k] = v
	}
	allow["deployment"] = dep
	policy := prof.BadDeployAllowPolicy
	if policy == "" {
		policy = "static (C9 form): the approved deployment is the slot's target"
	}
	rec := map[string]any{"schema": BadDeployAllowanceSchema, "classification": Classification, "decision": "GRANTED", "policy": policy,
		"approved_allowance": prof.BadDeployAllow, "resolved_allowance": allow, "target_service": service,
		"bad_variant": bd.Number, "variant": bd.Variant, "bad_image": bd.BadImage, "good_image": bd.GoodImage, "recipe_sha256": bd.RecipeSHA256,
		"source_revision": bd.SourceRevision, "generator_sha": cfg.Runtime.GeneratorSHA, "cluster_uid": cfg.Environment.ClusterUID}
	keys := make([]string, 0, len(audit))
	for k := range audit {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, set := rec[k]; set {
			return nil, nil, fmt.Errorf("bad-deploy allowance record: audit field %q is reserved", k)
		}
		rec[k] = audit[k]
	}
	raw, err := encodeJSON(rec)
	if err != nil {
		return nil, nil, err
	}
	if strings.Contains(string(raw), "*") {
		return nil, nil, fmt.Errorf("bad-deploy allowance record carries a wildcard")
	}

	return allow, raw, nil
}

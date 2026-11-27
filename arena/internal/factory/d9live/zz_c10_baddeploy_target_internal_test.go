package d9live

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// BAD-DEPLOY-SLOT-TARGET-1 (C10, C9 review MINOR-3): the approved
// allowance names the image and either the slot-target placeholder (under
// the versioned policy) or one static deployment; every stage's guard
// allowance names exactly one resolved deployment, its slot's sealed
// target, and the stage records why it was granted.

func nfSlotTargetCfg() RunConfig {
	c := nfBadDeployCfg()
	p := c.Stage.Families["F-BAD-DEPLOY"]
	p.BadDeployAllow["deployment"] = production.BadDeploySlotTarget
	p.BadDeployAllowPolicy = production.BadDeployAllowPolicySlotTargetV1
	c.Stage.Families["F-BAD-DEPLOY"] = p

	return c
}

func TestC10SlotTargetAllowanceResolvesToTheStageTarget(t *testing.T) {
	cfg := nfSlotTargetCfg()
	for _, svc := range []string{"svc-002", "svc-005"} {
		allow, rec, err := stageBadDeployAllow(cfg, "F-BAD-DEPLOY", svc, map[string]any{"step": "P000002-gate-a", "world_bundle_sha256": strings.Repeat("b", 64)})
		if err != nil {
			t.Fatalf("%s: %v", svc, err)
		}
		if len(allow) != 4 || allow["deployment"] != svc || allow["image_digest"] != cfg.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["image_digest"] ||
			allow["container"] != "arena-node" {
			t.Fatalf("%s: resolved allowance %v", svc, allow)
		}
		var r map[string]any
		if err := json.Unmarshal(rec, &r); err != nil {
			t.Fatal(err)
		}
		ra := r["resolved_allowance"].(map[string]any)
		aa := r["approved_allowance"].(map[string]any)
		if r["schema"] != BadDeployAllowanceSchema || r["decision"] != "GRANTED" || r["policy"] != production.BadDeployAllowPolicySlotTargetV1 ||
			ra["deployment"] != svc || aa["deployment"] != production.BadDeploySlotTarget || r["target_service"] != svc || r["step"] != "P000002-gate-a" ||
			r["bad_variant"] != "1" || r["world_bundle_sha256"] != strings.Repeat("b", 64) {
			t.Fatalf("%s: record %s", svc, rec)
		}
	}
	// The approved allowance is never modified.
	if d := cfg.Stage.Families["F-BAD-DEPLOY"].BadDeployAllow["deployment"]; d != production.BadDeploySlotTarget {
		t.Fatalf("the approved allowance was modified: %q", d)
	}
	// Other actuators and F-BAD-DEPLOY without an allowance get none.
	for _, c := range []struct {
		cfg RunConfig
		id  string
	}{{cfg, "F-POD-CRASH"}, {RunConfig{}, "F-BAD-DEPLOY"}} {
		if a, r, err := stageBadDeployAllow(c.cfg, c.id, "svc-002", nil); a != nil || r != nil || err != nil {
			t.Fatalf("%s: %v %s %v", c.id, a, r, err)
		}
	}
}

func TestC10StaticAllowanceOnlyForItsOwnTarget(t *testing.T) {
	cfg := nfBadDeployCfg() // static "svc-003" (the C9 form)
	if allow, _, err := stageBadDeployAllow(cfg, "F-BAD-DEPLOY", "svc-003", nil); err != nil || allow["deployment"] != "svc-003" {
		t.Fatalf("static allowance for its own target: %v %v", allow, err)
	}
	if allow, rec, err := stageBadDeployAllow(cfg, "F-BAD-DEPLOY", "svc-002", nil); err == nil || allow != nil || rec != nil {
		t.Fatalf("static svc-003 allowance granted for target svc-002: %v %s", allow, rec)
	}
}

func TestC10AllowancePolicyRefusals(t *testing.T) {
	for name, mut := range map[string]func(*FamilyProfile){
		"placeholder without the policy": func(p *FamilyProfile) { p.BadDeployAllowPolicy = "" },
		"policy with a static name":      func(p *FamilyProfile) { p.BadDeployAllow["deployment"] = "svc-003" },
		"unknown policy":                 func(p *FamilyProfile) { p.BadDeployAllowPolicy = "arena.bad-deploy-allow.any.v1" },
		"wildcard deployment":            func(p *FamilyProfile) { p.BadDeployAllow["deployment"], p.BadDeployAllowPolicy = "*", "" },
		"empty deployment":               func(p *FamilyProfile) { p.BadDeployAllow["deployment"], p.BadDeployAllowPolicy = "", "" },
		"policy without an allowance":    func(p *FamilyProfile) { p.BadDeployAllow = nil },
	} {
		c := nfSlotTargetCfg()
		p := c.Stage.Families["F-BAD-DEPLOY"]
		mut(&p)
		c.Stage.Families["F-BAD-DEPLOY"] = p
		if err := checkBadDeployAllowPolicy(p); err == nil {
			t.Fatalf("%s: policy check accepted %+v", name, p)
		}
		if p.BadDeployAllow != nil {
			if b, err := EpisodeBadDeploy(c); err == nil || b != nil {
				t.Fatalf("%s: episode binding accepted: %+v", name, b)
			}
			if a, _, err := stageBadDeployAllow(c, "F-BAD-DEPLOY", "svc-002", nil); err == nil || a != nil {
				t.Fatalf("%s: stage allowance granted: %v", name, a)
			}
		}
	}
	// Targets that are not one deployment name are never granted.
	for _, svc := range []string{"", "*", "Svc-2", production.BadDeploySlotTarget, "svc 2"} {
		if a, _, err := stageBadDeployAllow(nfSlotTargetCfg(), "F-BAD-DEPLOY", svc, nil); err == nil || a != nil {
			t.Fatalf("target %q granted: %v", svc, a)
		}
	}
	// A reserved audit key cannot overwrite the decision.
	if _, _, err := stageBadDeployAllow(nfSlotTargetCfg(), "F-BAD-DEPLOY", "svc-002", map[string]any{"decision": "x"}); err == nil {
		t.Fatal("an audit field overwrote the decision")
	}
}

// The launcher refuses any stage whose allowance is not one resolved
// deployment: the placeholder never reaches the guard.
func TestC10LaunchRefusesAnUnresolvedAllowance(t *testing.T) {
	l := &Launcher{}
	for _, d := range []string{production.BadDeploySlotTarget, "*", ""} {
		_, err := l.launch(nil, stageSpec{BadDeployAllow: map[string]string{"deployment": d}})
		if err == nil || !strings.Contains(err.Error(), "not one resolved deployment") {
			t.Fatalf("deployment %q: %v", d, err)
		}
	}
}

// The episode stage's allowance is the plan's sealed target only when the
// admitted Gate-A receipt was bound to the same target.
func TestC10EpisodeAllowanceNeedsTheReceiptTarget(t *testing.T) {
	cfg := nfSlotTargetCfg()
	p := production.SlotPlan{ProductionID: "P000002", EpisodeID: "ep-x", FaultIDs: []string{"F-BAD-DEPLOY"}}
	lc := launchConfig{ExpectedWorldSHA: strings.Repeat("c", 64), Roots: []launchRoot{{Actuator: "F-BAD-DEPLOY", Service: "svc-004"}},
		Receipts: []launchReceipt{{Actuator: "F-BAD-DEPLOY", GateService: "svc-004", SHA256: strings.Repeat("d", 64)}}}
	allow, rec, err := episodeBadDeployAllow(cfg, p, lc, strings.Repeat("a", 64))
	if err != nil || allow["deployment"] != "svc-004" || !strings.Contains(string(rec), `"gate_a_target": "svc-004"`) {
		t.Fatalf("matching receipt: %v %s %v", allow, rec, err)
	}
	for name, mut := range map[string]func(*launchConfig){
		"receipt bound to another target": func(l *launchConfig) { l.Receipts[0].GateService = "svc-001" },
		"receipt with no target":          func(l *launchConfig) { l.Receipts[0].GateService = "" },
		"plan with no target":             func(l *launchConfig) { l.Roots[0].Service = "" },
		"receipt of another actuator":     func(l *launchConfig) { l.Receipts[0].Actuator = "F-POD-CRASH" },
	} {
		l := lc
		l.Roots, l.Receipts = append([]launchRoot{}, lc.Roots...), append([]launchReceipt{}, lc.Receipts...)
		mut(&l)
		if a, r, err := episodeBadDeployAllow(cfg, p, l, strings.Repeat("a", 64)); err == nil || a != nil || r != nil {
			t.Fatalf("%s: granted %v", name, a)
		}
	}
	// Another family's episode gets no allowance.
	q := p
	q.FaultIDs = []string{"F-POD-CRASH"}
	l := lc
	l.Roots = []launchRoot{{Actuator: "F-POD-CRASH", Service: "svc-004"}}
	l.Receipts = []launchReceipt{{Actuator: "F-POD-CRASH", GateService: "svc-004"}}
	if a, r, err := episodeBadDeployAllow(cfg, q, l, ""); a != nil || r != nil || err != nil {
		t.Fatalf("F-POD-CRASH episode: %v %s %v", a, r, err)
	}
}

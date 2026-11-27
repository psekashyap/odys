package production

import (
	"errors"
	"strings"
	"testing"
)

// BAD-DEPLOY-SLOT-TARGET-1 (C10, C9 review MINOR-3): the guard allowance's
// deployment is bound to the slot's sealed target before any Gate-A world;
// a static allowance naming another deployment is refused there, never
// discovered as a guard breach after the slot was consumed.

func TestC10BadDeployAllowedDeploymentIsTheSealedTarget(t *testing.T) {
	x := nfBadDeploy()
	if got, err := x.BadDeployAllowedDeployment("svc-003"); err != nil || got != "svc-003" {
		t.Fatalf("slot-target policy resolved %q, %v", got, err)
	}
	x.AllowDeployment = "svc-003"
	if got, err := x.BadDeployAllowedDeployment("svc-003"); err != nil || got != "svc-003" {
		t.Fatalf("matching static allowance resolved %q, %v", got, err)
	}
	if _, err := x.BadDeployAllowedDeployment("svc-002"); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("static allowance svc-003 accepted for target svc-002: %v", err)
	}
	for _, target := range []string{"", "*", "SVC-1", "svc_1", "-svc", strings.Repeat("a", 64), BadDeploySlotTarget} {
		if _, err := nfBadDeploy().BadDeployAllowedDeployment(target); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("target %q resolved: %v", target, err)
		}
	}
}

func TestC10BadDeployAllowanceIsNeverAWildcard(t *testing.T) {
	for _, d := range []string{"", "*", "svc-*", ".*", "sealed_slot_target", BadDeploySlotTarget + " ", "ALL", "svc-1,svc-2"} {
		x := nfBadDeploy()
		x.AllowDeployment = d
		if err := x.Validate(); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("allowance deployment %q accepted: %v", d, err)
		}
	}
	x := nfBadDeploy()
	x.AllowDeployment = "svc-004"
	if err := x.Validate(); err != nil {
		t.Fatalf("a static deployment name refused: %v", err)
	}
}

func TestC10BadDeployTargetMismatchRefusedBeforeGateA(t *testing.T) {
	p := nfPending(t)
	svc := nfSealedWorld(t, &p)
	rung := map[string]int64{"bad_variant": 1, "restore_on_recover": 1}
	ok := repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", svc, "", rung)
	// The slot-target policy and a static allowance naming the target pass.
	static := nfBadDeploy()
	static.AllowDeployment = svc
	for name, x := range map[string]*EpisodeBadDeploy{"slot-target": nfBadDeploy(), "static target": static} {
		if err := ok.CheckEpisodeTarget(x); err != nil {
			t.Fatalf("%s: pre-Gate-A check %v", name, err)
		}
		if _, err := ok.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: rung, BadDeploy: x}); err != nil {
			t.Fatalf("%s: bind %v", name, err)
		}
	}
	// Refused before Gate-A and at bind: a static allowance for another
	// deployment, a target outside the sealed world, a world that is not the
	// sealed one.
	other := nfBadDeploy()
	other.AllowDeployment = "svc-zz-not-the-target"
	cases := map[string]struct {
		q  PilotSlotPlan
		bd *EpisodeBadDeploy
	}{
		"static allowance for another deployment": {ok, other},
		"target not in the sealed world":          {repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", "svc-999", "", rung), nfBadDeploy()},
		"target not a deployment name":            {repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", "Svc 1", "", rung), nfBadDeploy()},
	}
	unsealed := ok
	unsealed.slot.WorldBundleSHA256 = strings.Repeat("f", 64)
	cases["world not the sealed one"] = struct {
		q  PilotSlotPlan
		bd *EpisodeBadDeploy
	}{unsealed, nfBadDeploy()}
	for name, c := range cases {
		if err := c.q.CheckEpisodeTarget(c.bd); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: pre-Gate-A check %v", name, err)
		}
		if _, err := c.q.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: rung, BadDeploy: c.bd}); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: bind %v", name, err)
		}
	}
}

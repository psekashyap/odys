package live

import (
	"context"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// DEF-010 cycle 2: the qualify config qual_driver_v6_def010.py EMITS for the
// synthetic G8 F-BAD-DEPLOY stage (day8eng/def010/tests/test_def010_v6.py
// scenario b writes and compares testdata/def010/g8-v6-live-qualify-targets.json;
// only the attempt id and the probe port are normalized) is accepted by the
// real LoadConfig as a Gate-A config, and its binding -- unchanged -- drives the
// REAL strict provider path to a passing qualification. Only the namespace
// name and container are mapped onto this package's fake cluster; every
// identity the binding carries (digests, UIDs, min_replicas, variant, recipe,
// revision) is used exactly as emitted.
func TestDEF010C2DriverEmittedBindingDrivesTheRealProvider(t *testing.T) {
	f, err := os.Open("testdata/def010/g8-v6-live-qualify-targets.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := LoadConfig(f)
	if err != nil {
		t.Fatalf("the emitted config is refused by the real validator: %v", err)
	}
	if cfg.QualificationAttemptID == "" {
		t.Fatal("not a Gate-A config")
	}
	ref := cfg.Qualify[actuator.ActuatorBadDeploy]
	tg := cfg.Targets[ref]
	b := tg.BadDeploy
	if b == nil || b.GoodImage != realGoodRef || b.Variants["1"].Image != realBadRef || tg.BadImages["1"] != realBadRef || b.MinReplicas != 1 || tg.Pod != "" {
		t.Fatalf("emitted binding: %+v %+v", tg, b)
	}

	c := newBDClusterRefs(1, realGoodRef, realBadRef, map[string]string{realGoodRef: realGoodRef, realBadRef: realBadRef})
	c.nsUID, c.depUID = b.NamespaceUID, b.DeploymentUID
	c.depLabels[appNameLabel] = tg.Deployment
	w := newBDWorldOn(t, c, func(x *Config) {
		tg.Namespace, tg.Container, tg.ReplacementTimeoutSec = testNS, testContainer, 30
		x.QualificationAttemptID = cfg.QualificationAttemptID
		x.Targets = map[provider.Ref]Target{ref: tg}
		x.Qualify = cfg.Qualify
		x.Params = cfg.Params
		x.PhaseSec = 5
	})
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err != nil || !rep.Passed {
		t.Fatalf("qualification on the emitted binding: passed=%v err=%v steps=%+v", rep.Passed, err, rep.Steps)
	}
	if good, bad := w.c.servingImages(); good != 1 || bad != 0 {
		t.Fatalf("after qualification good=%d bad=%d", good, bad)
	}

	// The same emitted binding against a world whose Deployment UID differs
	// (the deployment was recreated): refused before any write.
	c2 := newBDClusterRefs(1, realGoodRef, realBadRef, map[string]string{realGoodRef: realGoodRef, realBadRef: realBadRef})
	c2.nsUID, c2.depUID = b.NamespaceUID, b.DeploymentUID+"-recreated"
	c2.depLabels[appNameLabel] = tg.Deployment
	w2 := newBDWorldOn(t, c2, func(x *Config) {
		x.Targets = map[provider.Ref]Target{ref: tg}
		x.Qualify = cfg.Qualify
	})
	h, err := w2.r.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Apply(context.Background(), imageSwap("ep-qualify/F-BAD-DEPLOY")); err == nil || w2.c.count("set image") != 0 {
		t.Fatalf("UID mismatch: %v (writes %d)", err, w2.c.count("set image"))
	}
}

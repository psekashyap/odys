package remediation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// v1 stays byte-identical: its digest is pinned to the value it had before
// v2 existed (fe5f7fc3..., computed from the unchanged canonical bytes).
const v1Digest = "fe5f7fc3602a47288f9b302806550ced88cc6c000ba7a1b2eafcb85f38102aba"

func TestCatalogueV1DigestUnchanged(t *testing.T) {
	if d := remediation.CatalogueDigest(); d != v1Digest {
		t.Fatalf("v1 digest %s, want %s", d, v1Digest)
	}
	if d := remediation.CatalogueDigestFor(remediation.CatalogueVersion); d != v1Digest {
		t.Fatalf("v1 digest-for %s", d)
	}
	c, err := remediation.NewController(true, &fakeExec{})
	if err != nil {
		t.Fatal(err)
	}
	if r := c.NewReport(); r.CatalogueVersion != remediation.CatalogueVersion || r.CatalogueDigest != v1Digest {
		t.Fatalf("NewController report %+v", r)
	}
}

func TestCatalogueV2IsV1WithRestartsObserveOnly(t *testing.T) {
	v1, err := remediation.CatalogueFor(remediation.CatalogueVersion)
	if err != nil {
		t.Fatal(err)
	}
	v2, err := remediation.CatalogueFor(remediation.CatalogueVersionV2)
	if err != nil || len(v2) != len(v1) {
		t.Fatalf("v2 %v %v", v2, err)
	}
	observe := map[string]bool{actuator.ActuatorServiceLatency: true, actuator.ActuatorErrorRate: true,
		actuator.ActuatorKafkaConsumerSlowdown: true, actuator.ActuatorRabbitConsumerSlowdown: true}
	for i := range v1 {
		if v1[i].ObserveOnly || v2[i].ActuatorID != v1[i].ActuatorID || v2[i].Action != v1[i].Action || v2[i].ObserveOnly != observe[v1[i].ActuatorID] {
			t.Fatalf("entry %d: v1 %+v v2 %+v", i, v1[i], v2[i])
		}
	}
	d2 := remediation.CatalogueDigestFor(remediation.CatalogueVersionV2)
	if len(d2) != 64 || d2 == v1Digest {
		t.Fatalf("v2 digest %q", d2)
	}
	t.Logf("catalogue v2 digest %s", d2)
	if _, err := remediation.NewControllerWithCatalogue(true, &fakeExec{}, "arena.remediation-catalogue.v3"); !errors.Is(err, remediation.ErrUnknownCatalogue) {
		t.Fatalf("unknown catalogue accepted: %v", err)
	}
	if remediation.CatalogueDigestFor("x") != "" || remediation.CheckCatalogueVersion("") == nil {
		t.Fatal("an unknown or empty version is accepted")
	}
}

func TestDecideV2(t *testing.T) {
	for _, tc := range []struct {
		mode     remediation.Mode
		observed bool
		id       string
		action   remediation.Action
		execute  bool
		reason   remediation.Reason
	}{
		{true, true, actuator.ActuatorServiceLatency, remediation.ActionRestartWorkload, false, remediation.ReasonObserveOnly},
		{true, true, actuator.ActuatorErrorRate, remediation.ActionRestartWorkload, false, remediation.ReasonObserveOnly},
		{true, true, actuator.ActuatorKafkaConsumerSlowdown, remediation.ActionRestartWorkload, false, remediation.ReasonObserveOnly},
		{true, true, actuator.ActuatorRabbitConsumerSlowdown, remediation.ActionRestartWorkload, false, remediation.ReasonObserveOnly},
		{true, true, actuator.ActuatorBadDeploy, remediation.ActionRolloutUndo, true, remediation.ReasonSelected},
		{true, true, actuator.ActuatorPodCrash, remediation.ActionPlatformSelfHeal, false, remediation.ReasonPlatformSelfHeal},
		{true, true, actuator.ActuatorRedisLatency, remediation.ActionNone, false, remediation.ReasonNotSupported},
		{true, false, actuator.ActuatorServiceLatency, remediation.ActionNone, false, remediation.ReasonEffectNotObserved},
		{false, true, actuator.ActuatorServiceLatency, remediation.ActionNone, false, remediation.ReasonModeDisabled},
	} {
		exec := &fakeExec{}
		c, err := remediation.NewControllerWithCatalogue(tc.mode, exec, remediation.CatalogueVersionV2)
		if err != nil {
			t.Fatal(err)
		}
		d := c.Decide(tc.observed, tc.id, "svc-003")
		if d.Action != tc.action || d.Execute != tc.execute || d.Reason != tc.reason {
			t.Fatalf("%s mode %v: decision %+v", tc.id, tc.mode, d)
		}
		rec := c.Execute(context.Background(), now, "arena-ep-1", d)
		if tc.execute != (len(exec.calls) == 1) || (!tc.execute && rec.RC != 2) {
			t.Fatalf("%s: record %+v calls %+v", tc.id, rec, exec.calls)
		}
		if r := c.NewReport(); r.CatalogueVersion != remediation.CatalogueVersionV2 || r.CatalogueDigest != remediation.CatalogueDigestFor(remediation.CatalogueVersionV2) {
			t.Fatalf("report %+v", r)
		}
	}
	// A forged executable decision for an observe_only entry is refused.
	exec := &fakeExec{}
	c, _ := remediation.NewControllerWithCatalogue(true, exec, remediation.CatalogueVersionV2)
	forged := remediation.Decision{ActuatorID: actuator.ActuatorServiceLatency, Target: "svc-003", Action: remediation.ActionRestartWorkload, Execute: true}
	if rec := c.Execute(context.Background(), now, "arena-ep-1", forged); rec.RC != 2 || len(exec.calls) != 0 {
		t.Fatalf("forged observe-only decision ran: %+v %+v", rec, exec.calls)
	}
}

package liveworld

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDay4ALiveTrafficVerifierRejectsPreservedPostActivationDLQ(
	t *testing.T,
) {
	namespace := os.Getenv(
		"ARENA_TEST_LIVE_TRAFFIC_NAMESPACE",
	)
	if namespace == "" {
		t.Skip(
			"ARENA_TEST_LIVE_TRAFFIC_NAMESPACE is not set",
		)
	}

	deps := productionDependencies()

	verifier, ok := deps.TrafficVerifier.(kubectlTrafficQualificationVerifier)
	if !ok {
		t.Fatalf(
			"TrafficVerifier=%T want kubectlTrafficQualificationVerifier",
			deps.TrafficVerifier,
		)
	}

	prepared := day4ATrafficPreparedFixture()
	prepared.BaselineWorld.Namespace = namespace
	prepared.CompleteWorld.Namespace = namespace
	prepared.trafficManifestBytes = []byte(
		"live-preserved-traffic-phase",
	)
	prepared.trafficIngress = []string{
		"svc-000",
	}
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	err := verifier.Verify(
		ctx,
		prepared,
	)
	if err == nil {
		t.Fatal(
			"preserved failed world unexpectedly passed post-activation traffic qualification",
		)
	}

	if !strings.Contains(
		err.Error(),
		"queue queue-001 DLQ length=",
	) {
		t.Fatalf(
			"live rejection=%v; want queue-001 DLQ rejection",
			err,
		)
	}

	if !strings.Contains(
		err.Error(),
		"sample 1",
	) {
		t.Fatalf(
			"live rejection=%v; want immediate sample-1 rejection",
			err,
		)
	}

	t.Logf(
		"production traffic verifier correctly rejected preserved world: %v",
		err,
	)
}

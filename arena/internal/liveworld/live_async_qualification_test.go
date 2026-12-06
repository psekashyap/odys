package liveworld

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDay4ALiveAsyncVerifierRejectsPreservedDLQ(
	t *testing.T,
) {
	namespace := os.Getenv(
		"ARENA_TEST_LIVE_ASYNC_NAMESPACE",
	)
	if namespace == "" {
		t.Skip(
			"ARENA_TEST_LIVE_ASYNC_NAMESPACE is not set",
		)
	}

	deps := productionDependencies()

	verifier, ok := deps.AsyncVerifier.(kubectlAsyncQualificationVerifier)
	if !ok {
		t.Fatalf(
			"AsyncVerifier=%T want kubectlAsyncQualificationVerifier",
			deps.AsyncVerifier,
		)
	}

	prepared := day4ATrafficPreparedFixture()
	prepared.BaselineWorld.Namespace = namespace
	prepared.CompleteWorld.Namespace = namespace
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-003",
			Consumer:        "svc-015",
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
			"preserved failed world unexpectedly passed async qualification",
		)
	}

	if !strings.Contains(
		err.Error(),
		"queue queue-003 DLQ length=",
	) {
		t.Fatalf(
			"live rejection=%v; want queue-003 DLQ rejection",
			err,
		)
	}

	t.Logf(
		"production verifier correctly rejected preserved world: %v",
		err,
	)
}

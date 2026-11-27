package liveworld

import (
	"context"
	"strings"
	"testing"
)

func TestD4BLK8KafkaAsyncRequiresConsumerProgress(
	t *testing.T,
) {
	t.Parallel()

	expectation := k6AKafkaExpectation()

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				// Broker protocol check now runs once per provider
				// window, not per snapshot.
				stdout: "queue-001\n",
			},
			{
				stdout: "svc-017\n",
			},
			{
				stdout: "GROUP CONSUMER-ID HOST CLIENT-ID #PARTITIONS\n" +
					"svc-017 consumer-1 /127.0.0.1 arena-worker 1\n",
			},
			{
				// Active consumer exists, but it has not caught up.
				stdout: string(
					k6BGroupOutput(
						0,
						1,
						1,
						"consumer-1",
					),
				),
			},
		},
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner: runner,
	}

	settled, reason, err :=
		cp9ObserveSingleKafkaQueue(
			verifier,
			context.Background(),
			"arena-d4blk8",
			"mq-kafka-001-pod",
			expectation,
		)

	if err != nil {
		t.Fatalf(
			"lagging Kafka observation became fatal: %v",
			err,
		)
	}

	if settled {
		t.Fatal(
			"active but lagging Kafka consumer incorrectly reported settled",
		)
	}

	if strings.Contains(
		strings.ToLower(reason),
		"lag",
	) == false &&
		strings.Contains(
			strings.ToLower(reason),
			"offset",
		) == false {
		t.Fatalf(
			"retry reason=%q; want lag/offset progress reason",
			reason,
		)
	}

	if len(runner.calls) != 4 {
		t.Fatalf(
			"Kafka async snapshot calls=%d want=4 including group progress describe",
			len(runner.calls),
		)
	}
}

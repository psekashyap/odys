package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type d4blk3BudgetRunner struct {
	delayByQueue map[string]time.Duration
}

func (r *d4blk3BudgetRunner) Run(
	ctx context.Context,
	args ...string,
) (kubectlResult, error) {
	if ctx == nil {
		return kubectlResult{}, fmt.Errorf(
			"D4-BLK-3 runner received nil context",
		)
	}

	if len(args) >= 2 &&
		args[0] == "get" &&
		args[1] == "pods" {
		return kubectlResult{
			Stdout: []byte(
				`{
					"items": [{
						"metadata": {
							"name": "ds-002-ready"
						},
						"status": {
							"phase": "Running",
							"containerStatuses": [{
								"name": "redis",
								"ready": true
							}]
						}
					}]
				}`,
			),
		}, nil
	}

	command := strings.Join(args, "\x00")

	queue := ""

	switch {
	case strings.Contains(
		command,
		"\x00XINFO\x00GROUPS\x00queue-001",
	):
		queue = "queue-001"

	case strings.Contains(
		command,
		"\x00XINFO\x00GROUPS\x00queue-002",
	):
		queue = "queue-002"
	}

	if queue != "" {
		if delay := r.delayByQueue[queue]; delay > 0 {
			timer := time.NewTimer(delay)

			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}

				return kubectlResult{}, fmt.Errorf(
					"D4-BLK-3 synthetic kubectl canceled "+
						"while inspecting %s: %w",
					queue,
					ctx.Err(),
				)

			case <-timer.C:
			}
		}

		consumer := "svc-017"

		if queue == "queue-002" {
			consumer = "svc-018"
		}

		return kubectlResult{
			Stdout: []byte(
				day4ARedisGroupOutput(
					consumer,
					0,
					"1789768967586-0",
					1,
					0,
				),
			),
		}, nil
	}

	if strings.Contains(
		command,
		"\x00XLEN\x00queue-001.dlq",
	) ||
		strings.Contains(
			command,
			"\x00XLEN\x00queue-002.dlq",
		) {
		return kubectlResult{
			Stdout: []byte("0\n"),
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected D4-BLK-3 kubectl call: %v",
		args,
	)
}

func d4blk3TwoRedisExpectations() PreparedDeployment {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
		{
			Queue:           "queue-002",
			Consumer:        "svc-018",
			BackingResource: "ds-002",
		},
	}

	return prepared
}

func TestD4BLK3AsyncQualificationGivesEachExpectationFreshBudget(
	t *testing.T,
) {
	/*
		Each expectation independently needs only 60ms.

		The configured qualification budget is 100ms.

		Correct contract:
		  queue-001 gets up to 100ms
		  queue-002 gets up to 100ms

		Broken contract:
		  both queues share the same 100ms context, so queue-001
		  consumes ~60ms and queue-002 is canceled after only
		  ~40ms.
	*/
	runner := &d4blk3BudgetRunner{
		delayByQueue: map[string]time.Duration{
			"queue-001": 60 * time.Millisecond,
			"queue-002": 60 * time.Millisecond,
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      100 * time.Millisecond,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		d4blk3TwoRedisExpectations(),
	)

	if err != nil {
		t.Fatalf(
			"D4-BLK-3 cumulative qualification budget "+
				"starved a later healthy expectation: %v",
			err,
		)
	}
}

func TestD4BLK3AsyncQualificationFreshBudgetStillHonorsParentCancellation(
	t *testing.T,
) {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	runner := &d4blk3BudgetRunner{
		delayByQueue: map[string]time.Duration{
			"queue-001": 200 * time.Millisecond,
		},
	}

	parent, cancel := context.WithTimeout(
		context.Background(),
		25*time.Millisecond,
	)
	defer cancel()

	started := time.Now()

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      500 * time.Millisecond,
		pollInterval: time.Millisecond,
	}).Verify(
		parent,
		prepared,
	)

	elapsed := time.Since(started)

	if err == nil {
		t.Fatal(
			"parent cancellation unexpectedly ignored",
		)
	}

	if !errors.Is(
		err,
		context.DeadlineExceeded,
	) {
		t.Fatalf(
			"parent cancellation error=%v; "+
				"want context deadline exceeded",
			err,
		)
	}

	if elapsed >= 150*time.Millisecond {
		t.Fatalf(
			"parent cancellation took %s; "+
				"expected prompt cancellation",
			elapsed,
		)
	}
}

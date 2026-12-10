package liveworld

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

type day4AScriptedKubectlResponse struct {
	stdout string
	stderr string
	err    error
}

type day4AScriptedKubectlRunner struct {
	responses []day4AScriptedKubectlResponse
	calls     [][]string
}

func (r *day4AScriptedKubectlRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	r.calls = append(
		r.calls,
		append(
			[]string(nil),
			args...,
		),
	)

	index := len(r.calls) - 1

	if index >= len(r.responses) {
		return kubectlResult{}, fmt.Errorf(
			"unexpected kubectl call %d: %v",
			index+1,
			args,
		)
	}

	response := r.responses[index]

	return kubectlResult{
		Stdout: []byte(response.stdout),
		Stderr: []byte(response.stderr),
	}, response.err
}

func day4ARedisGroupOutput(
	name string,
	pending int64,
	lastDeliveredID string,
	entriesRead int64,
	lag int64,
) string {
	return fmt.Sprintf(
		"name\n%s\n"+
			"consumers\n1\n"+
			"pending\n%d\n"+
			"last-delivered-id\n%s\n"+
			"entries-read\n%d\n"+
			"lag\n%d\n",
		name,
		pending,
		lastDeliveredID,
		entriesRead,
		lag,
	)
}

func TestDay4AAsyncQualificationAcceptsHealthyRedisStream(
	t *testing.T,
) {
	t.Parallel()

	prepared := day4ATrafficPreparedFixture()
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{
					"items": [
						{
							"metadata": {
								"name": "ds-002-healthy"
							},
							"status": {
								"phase": "Running",
								"containerStatuses": [
									{
										"name": "redis",
										"ready": true
									}
								]
							}
						}
					]
				}`,
			},
			{
				stdout: "name\n" +
					"svc-017\n" +
					"consumers\n" +
					"1\n" +
					"pending\n" +
					"0\n" +
					"last-delivered-id\n" +
					"1788631604704-0\n" +
					"entries-read\n" +
					"1\n" +
					"lag\n" +
					"0\n",
			},
			{
				stdout: "0\n",
			},
		},
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner: runner,
	}

	err := verifier.Verify(
		context.Background(),
		prepared,
	)
	if err != nil {
		t.Fatalf(
			"healthy async qualification rejected: %v",
			err,
		)
	}

	wantCalls := [][]string{
		{
			"get",
			"pods",
			"-n",
			prepared.BaselineWorld.Namespace,
			"-l",
			"app.kubernetes.io/name=ds-002",
			"--output",
			"json",
		},
		{
			"exec",
			"-n",
			prepared.BaselineWorld.Namespace,
			"ds-002-healthy",
			"--",
			"redis-cli",
			"--raw",
			"XINFO",
			"GROUPS",
			"queue-001",
		},
		{
			"exec",
			"-n",
			prepared.BaselineWorld.Namespace,
			"ds-002-healthy",
			"--",
			"redis-cli",
			"--raw",
			"XLEN",
			"queue-001.dlq",
		},
	}

	if !reflect.DeepEqual(
		runner.calls,
		wantCalls,
	) {
		t.Fatalf(
			"kubectl calls=%v want %v",
			runner.calls,
			wantCalls,
		)
	}
}

func TestDay4AAsyncQualificationWaitsForRedisStreamToSettle(
	t *testing.T,
) {
	t.Parallel()

	prepared := day4ATrafficPreparedFixture()
	prepared.asyncExpectations = []asyncExpectation{
		{
			Queue:           "queue-001",
			Consumer:        "svc-017",
			BackingResource: "ds-002",
		},
	}

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{
					"items": [
						{
							"metadata": {
								"name": "ds-002-healthy"
							},
							"status": {
								"phase": "Running",
								"containerStatuses": [
									{
										"name": "redis",
										"ready": true
									}
								]
							}
						}
					]
				}`,
			},
			{
				stdout: "name\n" +
					"svc-017\n" +
					"consumers\n" +
					"1\n" +
					"pending\n" +
					"1\n" +
					"last-delivered-id\n" +
					"1788631604704-0\n" +
					"entries-read\n" +
					"1\n" +
					"lag\n" +
					"0\n",
			},
			{
				stdout: "0\n",
			},
			{
				stdout: "name\n" +
					"svc-017\n" +
					"consumers\n" +
					"1\n" +
					"pending\n" +
					"0\n" +
					"last-delivered-id\n" +
					"1788631604704-0\n" +
					"entries-read\n" +
					"1\n" +
					"lag\n" +
					"0\n",
			},
			{
				stdout: "0\n",
			},
		},
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      5 * time.Second, // D9-021: not a deadline test; 50 ms expired under load
		pollInterval: time.Millisecond,
	}

	if err := verifier.Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf(
			"transient pending state was not allowed to settle: %v",
			err,
		)
	}

	if got, want := len(runner.calls), 5; got != want {
		t.Fatalf(
			"kubectl calls=%d want %d; calls=%v",
			got,
			want,
			runner.calls,
		)
	}
}

func TestDay4AAsyncQualificationRejectsDLQImmediately(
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

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
			},
			{
				stdout: day4ARedisGroupOutput(
					"svc-017",
					0,
					"1788631604704-0",
					1,
					0,
				),
			},
			{
				stdout: "1\n",
			},
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      5 * time.Second, // D9-021: not a deadline test; 50 ms expired under load
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(err.Error(), "DLQ length=1") {
		t.Fatalf(
			"DLQ rejection error=%v",
			err,
		)
	}

	if got, want := len(runner.calls), 3; got != want {
		t.Fatalf(
			"DLQ rejection kubectl calls=%d want %d",
			got,
			want,
		)
	}
}

func TestDay4AAsyncQualificationRejectsUnknownRedisLag(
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

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
			},
			{
				stdout: day4ARedisGroupOutput(
					"svc-017",
					0,
					"1788631604704-0",
					1,
					-1,
				),
			},
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner: runner,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"lag=-1 is unknown or invalid",
		) {
		t.Fatalf(
			"unknown-lag rejection error=%v",
			err,
		)
	}
}

func TestDay4AAsyncQualificationTimesOutOnPersistentPending(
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

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
			},
			{
				stdout: day4ARedisGroupOutput(
					"svc-017",
					1,
					"1788631604704-0",
					1,
					0,
				),
			},
			{
				stdout: "0\n",
			},
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      10 * time.Millisecond,
		pollInterval: 100 * time.Millisecond,
		// the settle window (consumerSettleWindow) at its test scale
		backingWindow: 10 * time.Millisecond,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil {
		t.Fatal(
			"persistent pending state unexpectedly qualified",
		)
	}

	if !strings.Contains(
		err.Error(),
		"did not settle",
	) ||
		!strings.Contains(
			err.Error(),
			"pending=1",
		) {
		t.Fatalf(
			"persistent-pending error=%v",
			err,
		)
	}

	if got, want := len(runner.calls), 3; got != want {
		t.Fatalf(
			"persistent-pending kubectl calls=%d want %d; calls=%v",
			got,
			want,
			runner.calls,
		)
	}
}

func TestDay4AAsyncQualificationRejectsInvalidRedisPodResolution(
	t *testing.T,
) {
	tests := []struct {
		name       string
		podJSON    string
		wantReason string
	}{
		{
			name: "ambiguous ready pods",
			podJSON: `{
				"items": [
					{
						"metadata": {"name": "ds-002-a"},
						"status": {
							"phase": "Running",
							"containerStatuses": [
								{"name": "redis", "ready": true}
							]
						}
					},
					{
						"metadata": {"name": "ds-002-b"},
						"status": {
							"phase": "Running",
							"containerStatuses": [
								{"name": "redis", "ready": true}
							]
						}
					}
				]
			}`,
			wantReason: "has 2 usable Redis pods; want exactly 1",
		},
		{
			name: "no ready pod",
			podJSON: `{
				"items": [
					{
						"metadata": {"name": "ds-002-a"},
						"status": {
							"phase": "Running",
							"containerStatuses": [
								{"name": "redis", "ready": false}
							]
						}
					}
				]
			}`,
			wantReason: "has 0 usable Redis pods; want exactly 1",
		},
	}

	for _, test := range tests {
		t.Run(
			test.name,
			func(t *testing.T) {
				prepared := day4ATrafficPreparedFixture()
				prepared.asyncExpectations = []asyncExpectation{
					{
						Queue:           "queue-001",
						Consumer:        "svc-017",
						BackingResource: "ds-002",
					},
				}

				runner := &day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: test.podJSON,
						},
					},
				}

				err := (kubectlAsyncQualificationVerifier{
					runner: runner,
					// one lookup: the wait itself is backing_readiness_test.go
					backingWindow: time.Millisecond,
				}).Verify(
					context.Background(),
					prepared,
				)

				if err == nil ||
					!strings.Contains(
						err.Error(),
						test.wantReason,
					) {
					t.Fatalf(
						"pod-resolution error=%v want substring %q",
						err,
						test.wantReason,
					)
				}

				if got, want := len(runner.calls), 1; got != want {
					t.Fatalf(
						"kubectl calls=%d want %d; calls=%v",
						got,
						want,
						runner.calls,
					)
				}
			},
		)
	}
}

func TestDay4AAsyncQualificationTimesOutWhenConsumerGroupMissing(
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

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
			},
			{
				stdout: "",
			},
			{
				stdout: "0\n",
			},
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      10 * time.Millisecond,
		pollInterval: 100 * time.Millisecond,
		// the settle window (consumerSettleWindow) at its test scale
		backingWindow: 10 * time.Millisecond,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"did not settle",
		) ||
		!strings.Contains(
			err.Error(),
			"consumer group svc-017 is not present",
		) {
		t.Fatalf(
			"missing-group error=%v",
			err,
		)
	}

	if got, want := len(runner.calls), 3; got != want {
		t.Fatalf(
			"kubectl calls=%d want %d; calls=%v",
			got,
			want,
			runner.calls,
		)
	}
}

func TestDay4AAsyncQualificationRejectsMalformedRedisGroups(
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

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
			},
			{
				stdout: "name\nsvc-017\npending\n",
			},
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner: runner,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"XINFO GROUPS output has odd line count",
		) {
		t.Fatalf(
			"malformed-XINFO error=%v",
			err,
		)
	}

	if got, want := len(runner.calls), 2; got != want {
		t.Fatalf(
			"kubectl calls=%d want %d; calls=%v",
			got,
			want,
			runner.calls,
		)
	}
}

func TestDay4AAsyncQualificationFailsClosedOnKubectlError(
	t *testing.T,
) {
	t.Run(
		"pod discovery",
		func(t *testing.T) {
			prepared := day4ATrafficPreparedFixture()
			prepared.asyncExpectations = []asyncExpectation{
				{
					Queue:           "queue-001",
					Consumer:        "svc-017",
					BackingResource: "ds-002",
				},
			}

			runner := &day4AScriptedKubectlRunner{
				responses: []day4AScriptedKubectlResponse{
					{
						err: errors.New(
							"synthetic pod discovery failure",
						),
					},
				},
			}

			err := (kubectlAsyncQualificationVerifier{
				runner: runner,
			}).Verify(
				context.Background(),
				prepared,
			)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"query Kubernetes pods",
				) {
				t.Fatalf(
					"pod-discovery error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"Redis XINFO",
		func(t *testing.T) {
			prepared := day4ATrafficPreparedFixture()
			prepared.asyncExpectations = []asyncExpectation{
				{
					Queue:           "queue-001",
					Consumer:        "svc-017",
					BackingResource: "ds-002",
				},
			}

			runner := &day4AScriptedKubectlRunner{
				responses: []day4AScriptedKubectlResponse{
					{
						stdout: `{"items":[{"metadata":{"name":"ds-002-ready"},"status":{"phase":"Running","containerStatuses":[{"name":"redis","ready":true}]}}]}`,
					},
					{
						err: errors.New(
							"synthetic Redis XINFO failure",
						),
					},
				},
			}

			err := (kubectlAsyncQualificationVerifier{
				runner: runner,
			}).Verify(
				context.Background(),
				prepared,
			)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"inspect Redis groups for queue queue-001",
				) {
				t.Fatalf(
					"Redis-XINFO error=%v",
					err,
				)
			}
		},
	)
}

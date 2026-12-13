package liveworld

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type d6blk3ProducerStimulator struct {
	calls []string
	errs  map[string]error
}

func (
	s *d6blk3ProducerStimulator,
) Probe(
	_ context.Context,
	_ string,
	producer string,
) error {
	s.calls = append(
		s.calls,
		producer,
	)

	if s.errs == nil {
		return nil
	}

	return s.errs[producer]
}

func d6blk3RedisPodJSON() string {
	return `{
		"items": [
			{
				"metadata": {
					"name": "ds-002-redis"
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
	}`
}

func d6blk3RedisGroup(
	name string,
) string {
	return "name\n" +
		name + "\n" +
		"consumers\n1\n" +
		"pending\n0\n" +
		"last-delivered-id\n1-0\n" +
		"entries-read\n1\n" +
		"lag\n0\n"
}

func TestD6BLK3BlankRedisEntriesReadIsUnknownNotMalformed(
	t *testing.T,
) {
	t.Parallel()

	groups, err := parseRedisGroupObservations(
		[]byte(
			"name\nsvc-014\n" +
				"consumers\n1\n" +
				"pending\n0\n" +
				"last-delivered-id\n0-0\n" +
				"entries-read\n\n" +
				"lag\n0\n",
		),
	)
	if err != nil {
		t.Fatalf(
			"blank entries-read was rejected: %v",
			err,
		)
	}

	if len(groups) != 1 {
		t.Fatalf(
			"groups=%d want=1",
			len(groups),
		)
	}

	if groups[0].EntriesReadKnown {
		t.Fatalf(
			"blank entries-read unexpectedly marked known",
		)
	}

	if groups[0].EntriesRead != 0 {
		t.Fatalf(
			"blank entries-read value=%d want=0",
			groups[0].EntriesRead,
		)
	}
}

func TestD6BLK3MissingRedisEntriesReadStillFailsClosed(
	t *testing.T,
) {
	t.Parallel()

	_, err := parseRedisGroupObservations(
		[]byte(
			"name\nsvc-014\n" +
				"consumers\n1\n" +
				"pending\n0\n" +
				"last-delivered-id\n0-0\n" +
				"lag\n0\n",
		),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			`missing field "entries-read"`,
		) {
		t.Fatalf(
			"missing entries-read error=%v",
			err,
		)
	}
}

func TestD6BLK3InvalidKnownRedisEntriesReadStillFailsClosed(
	t *testing.T,
) {
	t.Parallel()

	for _, value := range []string{
		"not-an-integer",
		"-1",
	} {
		value := value

		t.Run(value, func(t *testing.T) {
			t.Parallel()

			_, err := parseRedisGroupObservations(
				[]byte(
					"name\nsvc-014\n" +
						"consumers\n1\n" +
						"pending\n0\n" +
						"last-delivered-id\n0-0\n" +
						"entries-read\n" +
						value + "\n" +
						"lag\n0\n",
				),
			)

			if err == nil {
				t.Fatalf(
					"entries-read=%q unexpectedly accepted",
					value,
				)
			}
		})
	}
}

func TestD6BLK3UnknownRedisEntriesReadIsRetryable(
	t *testing.T,
) {
	t.Parallel()

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: "name\nsvc-014\n" +
					"consumers\n1\n" +
					"pending\n0\n" +
					"last-delivered-id\n0-0\n" +
					"entries-read\n\n" +
					"lag\n0\n",
			},
			{
				stdout: "0\n",
			},
		},
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner: runner,
	}

	healthy, reason, err :=
		verifier.observeRedisExpectation(
			context.Background(),
			"arena-test",
			"ds-002-redis",
			asyncExpectation{
				Provider:        "redis_streams",
				Queue:           "queue-001",
				Consumer:        "svc-014",
				Producer:        "svc-018",
				BackingResource: "ds-002",
			},
		)

	if err != nil {
		t.Fatalf(
			"unknown entries-read returned terminal error: %v",
			err,
		)
	}

	if healthy {
		t.Fatalf(
			"unknown entries-read unexpectedly healthy",
		)
	}

	if !strings.Contains(
		reason,
		"entries-read is unknown",
	) {
		t.Fatalf(
			"reason=%q",
			reason,
		)
	}
}

func TestD6BLK3RedisProducerPlanDedupesAndSorts(
	t *testing.T,
) {
	t.Parallel()

	got, err := redisQualificationProducers(
		[]asyncExpectation{
			{
				Queue:    "queue-001",
				Producer: "svc-018",
			},
			{
				Queue:    "queue-002",
				Producer: "svc-003",
			},
			{
				Queue:    "queue-003",
				Producer: "svc-018",
			},
		},
	)
	if err != nil {
		t.Fatalf(
			"producer plan failed: %v",
			err,
		)
	}

	want := []string{
		"svc-003",
		"svc-018",
	}

	if len(got) != len(want) {
		t.Fatalf(
			"producers=%v want=%v",
			got,
			want,
		)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf(
				"producers=%v want=%v",
				got,
				want,
			)
		}
	}
}

func TestD6BLK3RedisMissingProducerFailsBeforeObservation(
	t *testing.T,
) {
	t.Parallel()

	runner := &day4AScriptedKubectlRunner{}
	stimulator := &d6blk3ProducerStimulator{}

	verifier := kubectlAsyncQualificationVerifier{
		runner:             runner,
		producerStimulator: stimulator,
	}

	err := verifier.verifyRedisExpectationsWithStimulus(
		context.Background(),
		"arena-test",
		[]asyncExpectation{
			{
				Provider:        "redis_streams",
				Queue:           "queue-001",
				Consumer:        "svc-014",
				BackingResource: "ds-002",
			},
		},
		time.Second,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"ASYNC_QUALIFICATION_PLAN_INVALID",
		) {
		t.Fatalf(
			"missing producer error=%v",
			err,
		)
	}

	if len(stimulator.calls) != 0 {
		t.Fatalf(
			"stimulator calls=%v want none",
			stimulator.calls,
		)
	}

	if len(runner.calls) != 0 {
		t.Fatalf(
			"runner calls=%v want none",
			runner.calls,
		)
	}
}

func TestD6BLK3RedisStimulusFailureIsClassified(
	t *testing.T,
) {
	t.Parallel()

	runner := &day4AScriptedKubectlRunner{
		responses: []day4AScriptedKubectlResponse{
			{
				stdout: d6blk3RedisPodJSON(),
			},
			{
				stdout: "0\n",
			},
		},
	}

	stimulator := &d6blk3ProducerStimulator{
		errs: map[string]error{
			"svc-018": errors.New("probe failed"),
		},
	}

	verifier := kubectlAsyncQualificationVerifier{
		runner:             runner,
		producerStimulator: stimulator,
	}

	err := verifier.verifyRedisExpectationsWithStimulus(
		context.Background(),
		"arena-test",
		[]asyncExpectation{
			{
				Provider:        "redis_streams",
				Queue:           "queue-001",
				Consumer:        "svc-014",
				Producer:        "svc-018",
				BackingResource: "ds-002",
			},
		},
		time.Second,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"ASYNC_PRODUCER_STIMULUS_FAILED",
		) {
		t.Fatalf(
			"stimulus failure error=%v",
			err,
		)
	}
}

func TestD6BLK3RedisSharedProducerStimulatedOnceAndEveryQueueMustAdvance(
	t *testing.T,
) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		queue2Post string
		wantError  string
	}{
		{
			name:       "all-owned-queues-advance",
			queue2Post: "1\n",
		},
		{
			name:       "one-owned-queue-does-not-advance",
			queue2Post: "0\n",
			wantError:  "queue-002",
		},
	} {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runner := &day4AScriptedKubectlRunner{
				responses: []day4AScriptedKubectlResponse{
					// pre-stimulus snapshot, one backing / two queues
					{
						stdout: d6blk3RedisPodJSON(),
					},
					{
						stdout: "0\n",
					},
					{
						stdout: "0\n",
					},

					// queue-001 consumer qualification
					{
						stdout: d6blk3RedisPodJSON(),
					},
					{
						stdout: d6blk3RedisGroup(
							"svc-014",
						),
					},
					{
						stdout: "0\n",
					},

					// queue-002 consumer qualification
					{
						stdout: d6blk3RedisPodJSON(),
					},
					{
						stdout: d6blk3RedisGroup(
							"svc-022",
						),
					},
					{
						stdout: "0\n",
					},

					// post-stimulus snapshot
					{
						stdout: d6blk3RedisPodJSON(),
					},
					{
						stdout: "1\n",
					},
					{
						stdout: tc.queue2Post,
					},
				},
			}

			stimulator := &d6blk3ProducerStimulator{}

			verifier := kubectlAsyncQualificationVerifier{
				runner:             runner,
				producerStimulator: stimulator,
			}

			err := verifier.verifyRedisExpectationsWithStimulus(
				context.Background(),
				"arena-test",
				[]asyncExpectation{
					{
						Provider:        "redis_streams",
						Queue:           "queue-001",
						Consumer:        "svc-014",
						Producer:        "svc-018",
						BackingResource: "ds-002",
					},
					{
						Provider:        "redis_streams",
						Queue:           "queue-002",
						Consumer:        "svc-022",
						Producer:        "svc-018",
						BackingResource: "ds-002",
					},
				},
				50*time.Millisecond,
			)

			if tc.wantError == "" {
				if err != nil {
					t.Fatalf(
						"healthy Redis stimulus rejected: %v",
						err,
					)
				}
			} else {
				if err == nil ||
					!strings.Contains(
						err.Error(),
						tc.wantError,
					) {
					t.Fatalf(
						"error=%v want queue evidence %q",
						err,
						tc.wantError,
					)
				}
			}

			if len(stimulator.calls) != 1 ||
				stimulator.calls[0] != "svc-018" {
				t.Fatalf(
					"stimulator calls=%v want [svc-018]",
					stimulator.calls,
				)
			}
		})
	}
}

package liveworld

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func d6BKL4Observations(
	produced []int64,
	consumed []int64,
	lag []int64,
) []redisTrafficObservation {
	if len(produced) != len(consumed) ||
		len(produced) != len(lag) {

		panic("test observation lengths differ")
	}

	out := make(
		[]redisTrafficObservation,
		len(produced),
	)

	for index := range produced {
		out[index] = redisTrafficObservation{
			Produced:  produced[index],
			Consumed:  consumed[index],
			Lag:       lag[index],
			Pending:   0,
			DLQ:       0,
			Consumers: 1,
		}
	}

	return out
}

func TestD6BKL4RedisBoundedWindowMatrix(
	t *testing.T,
) {
	t.Parallel()

	cases := []struct {
		name     string
		produced []int64
		consumed []int64
		lag      []int64
		wantErr  string
	}{
		{
			name: "seed91 style transient",
			produced: []int64{
				100, 110, 120, 130, 140, 150, 160,
			},
			consumed: []int64{
				100, 109, 115, 127, 140, 150, 160,
			},
			lag: []int64{
				0, 1, 5, 3, 0, 0, 0,
			},
		},
		{
			name: "linear sustained divergence",
			produced: []int64{
				100, 110, 120, 130, 140, 150, 160,
			},
			consumed: []int64{
				100, 105, 110, 115, 120, 125, 130,
			},
			lag: []int64{
				0, 5, 10, 15, 20, 25, 30,
			},
			wantErr: "sustained divergence",
		},
		{
			name: "large linear sustained divergence",
			produced: []int64{
				100, 210, 320, 430, 540, 650, 760,
			},
			consumed: []int64{
				100, 110, 120, 130, 140, 150, 160,
			},
			lag: []int64{
				0, 100, 200, 300, 400, 500, 600,
			},
			wantErr: "sustained divergence",
		},
		{
			name: "accelerating sustained divergence",
			produced: []int64{
				100, 140, 210, 300, 410, 540, 690,
			},
			consumed: []int64{
				95, 120, 150, 180, 220, 270, 330,
			},
			lag: []int64{
				5, 20, 60, 120, 190, 270, 360,
			},
			wantErr: "sustained divergence",
		},
		{
			name: "burst then recovery",
			produced: []int64{
				100, 130, 180, 200, 220, 250, 280,
			},
			consumed: []int64{
				100, 110, 120, 175, 215, 250, 280,
			},
			lag: []int64{
				0, 20, 60, 25, 5, 0, 0,
			},
		},
		{
			name: "producer progress consumer zero",
			produced: []int64{
				100, 110, 120, 130, 140, 150, 160,
			},
			consumed: []int64{
				100, 100, 100, 100, 100, 100, 100,
			},
			lag: []int64{
				0, 10, 20, 30, 40, 50, 60,
			},
			wantErr: "consumed no progress",
		},
		{
			name: "no producer progress",
			produced: []int64{
				100, 100, 100, 100, 100, 100, 100,
			},
			consumed: []int64{
				100, 100, 100, 100, 100, 100, 100,
			},
			lag: []int64{
				0, 0, 0, 0, 0, 0, 0,
			},
			wantErr: "produced no progress",
		},
	}

	for _, test := range cases {
		test := test

		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := evaluateRedisTrafficWindow(
				"queue-001",
				queueNoiseModel{},
				d6BKL4Observations(
					test.produced,
					test.consumed,
					test.lag,
				),
			)

			if test.wantErr == "" {
				if err != nil {
					t.Fatalf(
						"healthy bounded window rejected: %v",
						err,
					)
				}

				return
			}

			if err == nil {
				t.Fatalf(
					"unhealthy bounded window accepted; want %q",
					test.wantErr,
				)
			}

			if !strings.Contains(
				err.Error(),
				test.wantErr,
			) {
				t.Fatalf(
					"error=%q want substring %q",
					err.Error(),
					test.wantErr,
				)
			}
		})
	}
}

type d6BKL4RedisObservationRunner struct {
	streamLength int64
	dlq          int64
	groupOutput  string
}

func (
	r *d6BKL4RedisObservationRunner,
) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	if len(args) >= 2 &&
		args[0] == "get" &&
		args[1] == "pods" {

		return kubectlResult{
			Stdout: []byte(`{
				"items": [{
					"metadata": {
						"name": "ds-002-pod"
					},
					"status": {
						"phase": "Running",
						"containerStatuses": [{
							"name": "redis",
							"ready": true
						}]
					}
				}]
			}`),
		}, nil
	}

	if len(args) >= 2 &&
		args[len(args)-2] == "XLEN" {

		queue := args[len(args)-1]

		switch queue {
		case "queue-001.dlq":
			return kubectlResult{
				Stdout: []byte(
					fmt.Sprintf(
						"%d\n",
						r.dlq,
					),
				),
			}, nil

		case "queue-001":
			return kubectlResult{
				Stdout: []byte(
					fmt.Sprintf(
						"%d\n",
						r.streamLength,
					),
				),
			}, nil
		}
	}

	if len(args) >= 3 &&
		args[len(args)-3] == "XINFO" &&
		args[len(args)-2] == "GROUPS" &&
		args[len(args)-1] == "queue-001" {

		return kubectlResult{
			Stdout: []byte(
				r.groupOutput,
			),
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected kubectl call: %v",
		args,
	)
}

func d6BKL4ValidGroupOutput() string {
	return "" +
		"name\nsvc-017\n" +
		"consumers\n1\n" +
		"pending\n0\n" +
		"last-delivered-id\n100-0\n" +
		"entries-read\n100\n" +
		"lag\n0\n"
}

func TestD6BKL4RedisHardFailuresRemainFailClosed(
	t *testing.T,
) {
	t.Parallel()

	cases := []struct {
		name    string
		runner  *d6BKL4RedisObservationRunner
		wantErr string
	}{
		{
			name: "nonzero DLQ",
			runner: &d6BKL4RedisObservationRunner{
				streamLength: 100,
				dlq:          1,
				groupOutput:  d6BKL4ValidGroupOutput(),
			},
			wantErr: "DLQ length=1",
		},
		{
			name: "missing consumer group",
			runner: &d6BKL4RedisObservationRunner{
				streamLength: 100,
				groupOutput: "" +
					"name\nsvc-other\n" +
					"consumers\n1\n" +
					"pending\n0\n" +
					"last-delivered-id\n100-0\n" +
					"entries-read\n100\n" +
					"lag\n0\n",
			},
			wantErr: "consumer group svc-017 missing",
		},
		{
			name: "unknown entries-read",
			runner: &d6BKL4RedisObservationRunner{
				streamLength: 100,
				groupOutput: "" +
					"name\nsvc-017\n" +
					"consumers\n1\n" +
					"pending\n0\n" +
					"last-delivered-id\n0-0\n" +
					"entries-read\n\n" +
					"lag\n0\n",
			},
			wantErr: "entries-read is unknown",
		},
		{
			name: "consumer disappears",
			runner: &d6BKL4RedisObservationRunner{
				streamLength: 100,
				groupOutput: "" +
					"name\nsvc-017\n" +
					"consumers\n0\n" +
					"pending\n0\n" +
					"last-delivered-id\n100-0\n" +
					"entries-read\n100\n" +
					"lag\n0\n",
			},
			wantErr: "consumers=0",
		},
	}

	for _, test := range cases {
		test := test

		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			verifier :=
				kubectlTrafficQualificationVerifier{
					runner: test.runner,
				}

			_, err :=
				verifier.observeRedisTrafficExpectation(
					context.Background(),
					"arena-test",
					"ds-002-pod",
					asyncExpectation{
						Queue:    "queue-001",
						Consumer: "svc-017",
					},
					0,
				)

			if err == nil {
				t.Fatalf(
					"hard failure accepted; want %q",
					test.wantErr,
				)
			}

			if !strings.Contains(
				err.Error(),
				test.wantErr,
			) {
				t.Fatalf(
					"error=%q want substring %q",
					err.Error(),
					test.wantErr,
				)
			}
		})
	}
}

// The two-equal-segments precondition belonged to the replaced
// half-window rule. The shared evaluator (D6-RC-04) reads every interval of
// any window of at least three observations, and still refuses fewer.
func TestD6BKL4RedisWindowNeedsThreeObservationsNotEqualSegments(
	t *testing.T,
) {
	t.Parallel()

	if err := evaluateRedisTrafficWindow(
		"queue-001",
		queueNoiseModel{},
		d6BKL4Observations(
			[]int64{100, 110, 120, 130},
			[]int64{100, 110, 120, 130},
			[]int64{0, 0, 0, 0},
		),
	); err != nil {
		t.Fatalf("a healthy odd-interval window was refused: %v", err)
	}

	err := evaluateRedisTrafficWindow(
		"queue-001",
		queueNoiseModel{},
		d6BKL4Observations(
			[]int64{100, 110},
			[]int64{100, 110},
			[]int64{0, 0},
		),
	)
	if err == nil || !strings.Contains(err.Error(), "want at least 3") {
		t.Fatalf("two-observation window error=%v", err)
	}
}

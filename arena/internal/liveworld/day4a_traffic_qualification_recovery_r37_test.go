package liveworld

import (
	"context"
	"fmt"
	"testing"
	"time"
)

type day4ARecoveringLagRunner struct {
	groupCalls  int
	streamCalls int
}

func (r *day4ARecoveringLagRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	if len(args) == 8 &&
		args[0] == "get" &&
		args[1] == "pods" {

		return kubectlResult{
			Stdout: []byte(`{
				"items": [{
					"metadata": {"name": "ds-002-pod"},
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

	if len(args) >= 9 &&
		args[len(args)-2] == "XLEN" &&
		args[len(args)-1] == "queue-001.dlq" {

		return kubectlResult{
			Stdout: []byte("0\n"),
		}, nil
	}

	if len(args) >= 9 &&
		args[len(args)-2] == "XLEN" &&
		args[len(args)-1] == "queue-001" {

		streamLengths := []int{
			100,
			130,
			180,
			200,
			220,
			250,
			280,
		}

		if r.streamCalls >= len(streamLengths) {
			return kubectlResult{}, fmt.Errorf(
				"unexpected extra stream-length sample",
			)
		}

		value := streamLengths[r.streamCalls]
		r.streamCalls++

		return kubectlResult{
			Stdout: []byte(
				fmt.Sprintf("%d\n", value),
			),
		}, nil
	}

	if len(args) >= 10 &&
		args[len(args)-3] == "XINFO" &&
		args[len(args)-2] == "GROUPS" &&
		args[len(args)-1] == "queue-001" {

		type sample struct {
			entriesRead int
			lag         int
		}

		samples := []sample{
			{entriesRead: 100, lag: 0},
			{entriesRead: 110, lag: 20},
			{entriesRead: 120, lag: 60},
			{entriesRead: 175, lag: 25},
			{entriesRead: 215, lag: 5},
			{entriesRead: 250, lag: 0},
			{entriesRead: 280, lag: 0},
		}

		if r.groupCalls >= len(samples) {
			return kubectlResult{}, fmt.Errorf(
				"unexpected extra XINFO sample",
			)
		}

		current := samples[r.groupCalls]
		r.groupCalls++

		return kubectlResult{
			Stdout: []byte(fmt.Sprintf(
				"name\nsvc-017\n"+
					"consumers\n1\n"+
					"pending\n1\n"+
					"last-delivered-id\n%d-0\n"+
					"entries-read\n%d\n"+
					"lag\n%d\n",
				current.entriesRead,
				current.entriesRead,
				current.lag,
			)),
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected kubectl call: %v",
		args,
	)
}

func TestDay4ATrafficQualificationAcceptsRecoveringLag(
	t *testing.T,
) {
	t.Parallel()

	prepared := day4ATrafficPreparedFixture()
	prepared.trafficManifestBytes = []byte(
		"test-only-traffic-manifest",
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

	runner := &day4ARecoveringLagRunner{}
	prober := &day4AHealthyTrafficProber{}

	err := (kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       prober,
		sampleCount:  6,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		prepared,
	)

	if err != nil {
		t.Fatalf(
			"traffic qualification rejected recovering bounded-window lag: %v",
			err,
		)
	}

	if runner.groupCalls != 7 {
		t.Fatalf(
			"XINFO observations=%d want 7 (baseline + 6 samples)",
			runner.groupCalls,
		)
	}

	if runner.streamCalls != 7 {
		t.Fatalf(
			"XLEN stream observations=%d want 7 (baseline + 6 samples)",
			runner.streamCalls,
		)
	}

	if prober.calls != 6 {
		t.Fatalf(
			"ingress samples=%d want 6",
			prober.calls,
		)
	}
}

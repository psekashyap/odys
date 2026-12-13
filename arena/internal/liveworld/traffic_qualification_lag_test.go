package liveworld

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type day4ADivergingLagRunner struct {
	groupCalls  int
	streamCalls int
}

func (r *day4ADivergingLagRunner) Run(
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
			110,
			120,
			130,
			140,
			150,
			160,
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
			{entriesRead: 105, lag: 5},
			{entriesRead: 110, lag: 10},
			{entriesRead: 115, lag: 15},
			{entriesRead: 120, lag: 20},
			{entriesRead: 125, lag: 25},
			{entriesRead: 130, lag: 30},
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

type day4AHealthyTrafficProber struct {
	calls int
}

func (p *day4AHealthyTrafficProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++
	return nil
}

func TestDay4ATrafficQualificationRejectsDivergingLag(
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

	runner := &day4ADivergingLagRunner{}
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

	if err == nil {
		t.Fatal(
			"traffic qualification accepted sustained async lag divergence",
		)
	}

	if !strings.Contains(
		err.Error(),
		"queue queue-001 Redis backlog sustained divergence",
	) {
		t.Fatalf(
			"traffic qualification error=%q want sustained-divergence evidence",
			err.Error(),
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

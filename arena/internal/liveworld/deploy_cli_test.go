package liveworld

import (
	"reflect"
	"testing"
)

func gate07DeployCLIArgs() []string {
	return []string{
		"--seed", "47001",
		"--regime", "small_sparse",
		"--generator-sha", "day4-test-generator",
		"--world-schema-version", "v1",
		"--generation-config-version", "v4",
		"--load-profile", "HEALTHY_NORMAL",
		"--arena-image-digest",
		gate07ArenaDigest,
		"--episode-id", "gate07-local",
		"--profile-name", "kind-local",
		"--cluster-cpu-milli", "10000",
		"--cluster-memory-mib", "20000",
		"--cluster-pods", "100",
		"--arena-image-repository",
		"docker.io/library/arena-runtime",
	}
}

func TestGate07ParseDeployRequestMapsExactInputs(t *testing.T) {
	got, err := parseDeployRequest(
		gate07DeployCLIArgs(),
	)
	if err != nil {
		t.Fatalf("parseDeployRequest: %v", err)
	}

	want := gate07DeployRequest()

	if !reflect.DeepEqual(got, want) {
		t.Fatalf(
			"request mismatch\nGOT:  %+v\nWANT: %+v",
			got,
			want,
		)
	}
}

func TestGate07ParseDeployRequestRejectsMissingRequiredInput(
	t *testing.T,
) {
	args := gate07DeployCLIArgs()

	args = args[:len(args)-2]

	if _, err := parseDeployRequest(args); err == nil {
		t.Fatal(
			"missing image repository unexpectedly accepted",
		)
	}
}

func TestGate07ParseDeployRequestRejectsUnknownFlag(
	t *testing.T,
) {
	args := append(
		gate07DeployCLIArgs(),
		"--mystery",
		"value",
	)

	if _, err := parseDeployRequest(args); err == nil {
		t.Fatal(
			"unknown deploy flag unexpectedly accepted",
		)
	}
}

func TestGate07ParseDeployRequestRejectsPositionalArguments(
	t *testing.T,
) {
	args := append(
		gate07DeployCLIArgs(),
		"unexpected-positional",
	)

	if _, err := parseDeployRequest(args); err == nil {
		t.Fatal(
			"positional deploy argument unexpectedly accepted",
		)
	}
}

package liveworld

import (
	"reflect"
	"testing"
	"time"
)

func TestDay4ATrafficQualificationCarriesSamplingPolicy(
	t *testing.T,
) {
	t.Parallel()

	verifierType := reflect.TypeOf(
		kubectlTrafficQualificationVerifier{},
	)

	sampleCount, ok := verifierType.FieldByName(
		"sampleCount",
	)
	if !ok {
		t.Fatal(
			"kubectlTrafficQualificationVerifier missing private sampleCount",
		)
	}
	if sampleCount.PkgPath == "" {
		t.Fatal(
			"traffic qualification sampleCount must remain private",
		)
	}
	if sampleCount.Type.Kind() != reflect.Int {
		t.Fatalf(
			"sampleCount kind=%v want int",
			sampleCount.Type.Kind(),
		)
	}

	pollInterval, ok := verifierType.FieldByName(
		"pollInterval",
	)
	if !ok {
		t.Fatal(
			"kubectlTrafficQualificationVerifier missing private pollInterval",
		)
	}
	if pollInterval.PkgPath == "" {
		t.Fatal(
			"traffic qualification pollInterval must remain private",
		)
	}

	wantDuration := reflect.TypeOf(
		time.Duration(0),
	)
	if pollInterval.Type != wantDuration {
		t.Fatalf(
			"pollInterval type=%v want %v",
			pollInterval.Type,
			wantDuration,
		)
	}
}

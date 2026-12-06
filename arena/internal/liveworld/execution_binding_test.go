package liveworld

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
)

type d4Found001RecordingArtifactRecorder struct {
	calls    int
	artifact controlPlaneWorldArtifact
}

func (r *d4Found001RecordingArtifactRecorder) Record(
	_ context.Context,
	artifact controlPlaneWorldArtifact,
) error {
	r.calls++
	r.artifact = artifact
	return nil
}

type d4Found001RecordingApplier struct {
	calls [][]byte
}

func (a *d4Found001RecordingApplier) Apply(
	_ context.Context,
	raw []byte,
) error {
	a.calls = append(
		a.calls,
		append([]byte(nil), raw...),
	)

	return nil
}

func TestD4Found001PrepareBindsArtifactToExactExecutionBytes(
	t *testing.T,
) {
	t.Parallel()

	applier := &d4Found001RecordingApplier{}

	recorder :=
		&d4Found001RecordingArtifactRecorder{}

	executor := deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},
		applier:               applier,
		capacityVerifier:      &fakeClusterCapacityVerifier{},
		artifactRecorder:      recorder,
	}

	prepared, err := executor.Prepare(
		context.Background(),
		gate07DeployRequest(),
	)
	if err != nil {
		t.Fatalf(
			"Prepare: %v",
			err,
		)
	}

	if recorder.calls != 1 {
		t.Fatalf(
			"artifact recorder calls=%d want=1",
			recorder.calls,
		)
	}

	if len(applier.calls) != 1 {
		t.Fatalf(
			"baseline apply calls=%d want=1",
			len(applier.calls),
		)
	}

	if !bytes.Equal(
		applier.calls[0],
		prepared.baselineManifestBytes,
	) {
		t.Fatal(
			"baseline bytes applied differ from prepared bound bytes",
		)
	}

	wantExecutionSHA := executionBundleSHA256(
		applier.calls[0],
		prepared.trafficManifestBytes,
	)

	if prepared.executionBundleSHA256 !=
		wantExecutionSHA {
		t.Fatalf(
			"prepared execution SHA=%s want=%s",
			prepared.executionBundleSHA256,
			wantExecutionSHA,
		)
	}

	if recorder.artifact.ExecutionBundleSHA256 !=
		wantExecutionSHA {
		t.Fatalf(
			"artifact execution SHA=%s want=%s",
			recorder.artifact.ExecutionBundleSHA256,
			wantExecutionSHA,
		)
	}

	if recorder.artifact.
		QualificationTrafficDecision == nil {
		t.Fatal(
			"artifact omitted qualification traffic decision",
		)
	}

	if !reflect.DeepEqual(
		*recorder.artifact.
			QualificationTrafficDecision,
		prepared.trafficDecision,
	) {
		t.Fatalf(
			"artifact traffic decision=%+v prepared=%+v",
			*recorder.artifact.
				QualificationTrafficDecision,
			prepared.trafficDecision,
		)
	}
}

func TestD4Found001ActivateTrafficRejectsMutatedExecutionBytes(
	t *testing.T,
) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*PreparedDeployment)
	}{
		{
			name: "baseline",
			mutate: func(
				prepared *PreparedDeployment,
			) {
				prepared.baselineManifestBytes =
					append(
						prepared.
							baselineManifestBytes,
						'\n',
					)
			},
		},
		{
			name: "traffic",
			mutate: func(
				prepared *PreparedDeployment,
			) {
				prepared.trafficManifestBytes =
					append(
						prepared.
							trafficManifestBytes,
						'\n',
					)
			},
		},
	}

	for _, test := range tests {
		test := test

		t.Run(
			test.name,
			func(t *testing.T) {
				t.Parallel()

				applier :=
					&d4Found001RecordingApplier{}

				executor := deployExecutor{
					credentialProvisioner: d4Found001NoopCredentialProvisioner{},
					applier:               applier,
					capacityVerifier:      &fakeClusterCapacityVerifier{},
					artifactRecorder:      &d4Found001RecordingArtifactRecorder{},
				}

				prepared, err := executor.Prepare(
					context.Background(),
					gate07DeployRequest(),
				)
				if err != nil {
					t.Fatalf(
						"Prepare: %v",
						err,
					)
				}

				if len(applier.calls) != 1 {
					t.Fatalf(
						"baseline calls=%d want=1",
						len(applier.calls),
					)
				}

				test.mutate(&prepared)

				err = executor.ActivateTraffic(
					context.Background(),
					prepared,
				)

				if err == nil {
					t.Fatal(
						"mutated prepared execution unexpectedly accepted",
					)
				}

				if !strings.Contains(
					err.Error(),
					"execution bundle SHA-256 mismatch",
				) {
					t.Fatalf(
						"unexpected validation error: %v",
						err,
					)
				}

				if len(applier.calls) != 1 {
					t.Fatalf(
						"mutated execution reached traffic apply; calls=%d want=1",
						len(applier.calls),
					)
				}
			},
		)
	}
}

func TestD4Found001ClonePreparedDeploymentOwnsExecutionBytes(
	t *testing.T,
) {
	t.Parallel()

	original := PreparedDeployment{
		BaselineWorld: DeployedWorld{
			Namespace: "arena-binding",
			EntryServices: []string{
				"svc-000",
			},
			ExpectedWorkloads: []string{
				"svc-000",
			},
		},
		CompleteWorld: DeployedWorld{
			Namespace: "arena-binding",
			EntryServices: []string{
				"svc-000",
			},
			ExpectedWorkloads: []string{
				"svc-000",
				"arena-traffic",
			},
		},
		baselineManifestBytes: []byte("baseline"),
		trafficManifestBytes:  []byte("traffic"),
	}

	original.executionBundleSHA256 =
		executionBundleSHA256(
			original.baselineManifestBytes,
			original.trafficManifestBytes,
		)

	cloned := clonePreparedDeployment(
		original,
	)

	cloned.baselineManifestBytes[0] = 'X'
	cloned.trafficManifestBytes[0] = 'Y'

	if string(original.baselineManifestBytes) !=
		"baseline" {
		t.Fatal(
			"clone mutated original baseline bytes",
		)
	}

	if string(original.trafficManifestBytes) !=
		"traffic" {
		t.Fatal(
			"clone mutated original traffic bytes",
		)
	}
}

type d4Found001NoopCredentialProvisioner struct{}

func (d4Found001NoopCredentialProvisioner) Provision(
	_ context.Context,
	_ []byte,
	_ []minIOCredentialRequirement,
) error {
	return nil
}

package liveworld

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type r39RecordingWorldArtifactRecorder struct {
	calls    int
	artifact controlPlaneWorldArtifact
	err      error
	events   *[]string
}

func (r *r39RecordingWorldArtifactRecorder) Record(
	_ context.Context,
	artifact controlPlaneWorldArtifact,
) error {
	r.calls++

	if r.events != nil {
		*r.events = append(
			*r.events,
			"record",
		)
	}

	r.artifact = artifact

	return r.err
}

type r39RecordingManifestApplier struct {
	calls  int
	events *[]string
}

func (a *r39RecordingManifestApplier) Apply(
	_ context.Context,
	_ []byte,
) error {
	a.calls++

	if a.events != nil {
		*a.events = append(
			*a.events,
			"apply",
		)
	}

	return nil
}

type r39CapacityVerifier struct{}

func (r39CapacityVerifier) Verify(
	_ context.Context,
	_ materialize.ClusterCapacitySpec,
) error {
	return nil
}

func TestR39PrepareRecordsExactPrivateWorldBeforeApply(
	t *testing.T,
) {
	request := gate07DeployRequest()

	expectedBundle, err := worldgen.Generate(
		request.GenerationInput,
	)
	if err != nil {
		t.Fatalf(
			"generate expected world: %v",
			err,
		)
	}

	expectedProfile, err :=
		effectiveDeploymentProfileForWorld(
			expectedBundle.World,
			request.Profile,
		)
	if err != nil {
		t.Fatalf(
			"derive expected effective deployment profile: %v",
			err,
		)
	}

	expectedMaterialized, err := materialize.Materialize(
		expectedBundle,
		request.EpisodeID,
		expectedProfile,
	)
	if err != nil {
		t.Fatalf(
			"materialize expected world: %v",
			err,
		)
	}

	events := []string{}

	recorder := &r39RecordingWorldArtifactRecorder{
		events: &events,
	}

	applier := &r39RecordingManifestApplier{
		events: &events,
	}

	prepared, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: r39CapacityVerifier{},
		artifactRecorder: recorder,
	}).Prepare(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"Prepare: %v",
			err,
		)
	}

	if recorder.calls != 1 {
		t.Fatalf(
			"artifact recorder calls=%d want 1",
			recorder.calls,
		)
	}

	if applier.calls != 1 {
		t.Fatalf(
			"baseline apply calls=%d want 1",
			applier.calls,
		)
	}

	wantEvents := []string{
		"record",
		"apply",
	}

	if !reflect.DeepEqual(
		events,
		wantEvents,
	) {
		t.Fatalf(
			"operation order=%v want %v",
			events,
			wantEvents,
		)
	}

	got := recorder.artifact

	if !reflect.DeepEqual(
		got.GenerationInput,
		request.GenerationInput,
	) {
		t.Fatalf(
			"recorded generation input=%+v want %+v",
			got.GenerationInput,
			request.GenerationInput,
		)
	}

	if got.WorldBundleSHA256 !=
		expectedBundle.WorldBundleSHA256 {
		t.Fatalf(
			"recorded world bundle sha256=%q want %q",
			got.WorldBundleSHA256,
			expectedBundle.WorldBundleSHA256,
		)
	}

	if !reflect.DeepEqual(
		got.WorldSeal,
		expectedBundle.WorldSeal,
	) {
		t.Fatalf(
			"recorded WorldSeal=%+v want %+v",
			got.WorldSeal,
			expectedBundle.WorldSeal,
		)
	}

	if !reflect.DeepEqual(
		got.WorldFiles,
		expectedBundle.Files,
	) {
		t.Fatal(
			"recorded source world files differ from generated bundle",
		)
	}

	for _, required := range []string{
		"world_truth.json",
		"private/topology.json",
		"private/slot_map.json",
	} {
		if _, ok := got.WorldFiles[required]; !ok {
			t.Fatalf(
				"recorded source world files missing %q",
				required,
			)
		}
	}

	if got.EpisodeID != request.EpisodeID {
		t.Fatalf(
			"recorded episode_id=%q want %q",
			got.EpisodeID,
			request.EpisodeID,
		)
	}

	if got.Namespace !=
		expectedMaterialized.Namespace {
		t.Fatalf(
			"recorded namespace=%q want %q",
			got.Namespace,
			expectedMaterialized.Namespace,
		)
	}

	if !reflect.DeepEqual(
		got.DeploymentProfile,
		expectedProfile,
	) {
		t.Fatalf(
			"recorded deployment profile=%+v want %+v",
			got.DeploymentProfile,
			expectedProfile,
		)
	}

	if got.DeploymentProfileSHA256 !=
		expectedMaterialized.DeploymentProfileSHA256 {
		t.Fatalf(
			"recorded deployment profile sha256=%q want %q",
			got.DeploymentProfileSHA256,
			expectedMaterialized.DeploymentProfileSHA256,
		)
	}

	if got.MaterializedBundleSHA256 !=
		expectedMaterialized.MaterializedBundleSHA256 {
		t.Fatalf(
			"recorded materialized bundle sha256=%q want %q",
			got.MaterializedBundleSHA256,
			expectedMaterialized.MaterializedBundleSHA256,
		)
	}

	if prepared.CompleteWorld.Namespace !=
		expectedMaterialized.Namespace {
		t.Fatalf(
			"prepared namespace=%q want %q",
			prepared.CompleteWorld.Namespace,
			expectedMaterialized.Namespace,
		)
	}
}

func TestR39PrepareFailsClosedBeforeApplyWhenRecordingFails(
	t *testing.T,
) {
	const secret = "R39-PRIVATE-RECORDER-ERROR-MUST-NOT-LEAK"

	events := []string{}

	recorder := &r39RecordingWorldArtifactRecorder{
		err: errors.New(
			secret,
		),
		events: &events,
	}

	applier := &r39RecordingManifestApplier{
		events: &events,
	}

	_, err := (deployExecutor{
		credentialProvisioner: d4Found001NoopCredentialProvisioner{},

		applier:          applier,
		capacityVerifier: r39CapacityVerifier{},
		artifactRecorder: recorder,
	}).Prepare(
		context.Background(),
		gate07DeployRequest(),
	)

	if err == nil {
		t.Fatal(
			"private artifact recording failure unexpectedly accepted",
		)
	}

	if recorder.calls != 1 {
		t.Fatalf(
			"artifact recorder calls=%d want 1",
			recorder.calls,
		)
	}

	if applier.calls != 0 {
		t.Fatalf(
			"recording failure reached baseline apply calls=%d",
			applier.calls,
		)
	}

	wantEvents := []string{
		"record",
	}

	if !reflect.DeepEqual(
		events,
		wantEvents,
	) {
		t.Fatalf(
			"operation order=%v want %v",
			events,
			wantEvents,
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"private recorder error detail leaked through deploy executor",
		)
	}
}

func TestR39CloneWorldFilesDefensivelyCopiesMapAndBytes(
	t *testing.T,
) {
	source := map[string][]byte{
		"world_truth.json": []byte(
			`{"seed":47001}`,
		),
		"private/topology.json": []byte(
			`{"services":["svc-001"]}`,
		),
	}

	cloned := cloneWorldFiles(
		source,
	)

	if !reflect.DeepEqual(
		cloned,
		source,
	) {
		t.Fatal(
			"cloned world files differ from source",
		)
	}

	delete(
		source,
		"private/topology.json",
	)

	if _, ok := cloned["private/topology.json"]; !ok {
		t.Fatal(
			"cloned map aliases source map",
		)
	}

	sourceTruth := source["world_truth.json"]
	clonedTruth := cloned["world_truth.json"]

	if len(sourceTruth) == 0 ||
		len(clonedTruth) == 0 {
		t.Fatal(
			"world truth test payload unexpectedly empty",
		)
	}

	clonedBefore := append(
		[]byte(nil),
		clonedTruth...,
	)

	sourceTruth[0] ^= 0xff

	if !reflect.DeepEqual(
		cloned["world_truth.json"],
		clonedBefore,
	) {
		t.Fatal(
			"cloned world bytes alias source bytes",
		)
	}

	sourceBefore := append(
		[]byte(nil),
		source["world_truth.json"]...,
	)

	cloned["world_truth.json"][0] ^= 0xff

	if !reflect.DeepEqual(
		source["world_truth.json"],
		sourceBefore,
	) {
		t.Fatal(
			"source world bytes alias cloned bytes",
		)
	}
}

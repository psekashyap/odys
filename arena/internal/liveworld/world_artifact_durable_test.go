package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func r39BArtifact(
	t *testing.T,
) controlPlaneWorldArtifact {
	t.Helper()

	request := gate07DeployRequest()

	bundle, err := worldgen.Generate(
		request.GenerationInput,
	)
	if err != nil {
		t.Fatalf(
			"generate world: %v",
			err,
		)
	}

	effectiveProfile, err :=
		effectiveDeploymentProfileForWorld(
			bundle.World,
			request.Profile,
		)
	if err != nil {
		t.Fatalf(
			"derive effective deployment profile: %v",
			err,
		)
	}

	result, err := materialize.Materialize(
		bundle,
		request.EpisodeID,
		effectiveProfile,
	)
	if err != nil {
		t.Fatalf(
			"materialize world: %v",
			err,
		)
	}

	return controlPlaneWorldArtifact{
		GenerationInput: request.GenerationInput,

		WorldBundleSHA256: bundle.WorldBundleSHA256,
		WorldSeal:         bundle.WorldSeal,
		WorldFiles: cloneWorldFiles(
			bundle.Files,
		),

		EpisodeID:         request.EpisodeID,
		Namespace:         result.Namespace,
		DeploymentProfile: effectiveProfile,

		DeploymentProfileSHA256:  result.DeploymentProfileSHA256,
		MaterializedBundleSHA256: result.MaterializedBundleSHA256,
	}
}

func TestR39BDurableRecorderPersistsExactPrivateEnvelope(
	t *testing.T,
) {
	root := t.TempDir()
	artifact := r39BArtifact(t)

	recorder := fileWorldArtifactRecorder{
		root: root,
	}

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"Record: %v",
			err,
		)
	}

	path := filepath.Join(
		root,
		"worlds",
		"materialized-"+
			artifact.MaterializedBundleSHA256+
			".json",
	)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf(
			"read durable artifact: %v",
			err,
		)
	}

	var got controlPlaneWorldArtifact

	if err := json.Unmarshal(
		raw,
		&got,
	); err != nil {
		t.Fatalf(
			"decode durable artifact: %v",
			err,
		)
	}

	if !reflect.DeepEqual(
		got,
		artifact,
	) {
		t.Fatal(
			"durable artifact differs from recorded private envelope",
		)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf(
			"stat durable artifact: %v",
			err,
		)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf(
			"artifact mode=%#o want %#o",
			info.Mode().Perm(),
			os.FileMode(0o600),
		)
	}

	dirInfo, err := os.Stat(
		filepath.Join(root, "worlds"),
	)
	if err != nil {
		t.Fatalf(
			"stat worlds directory: %v",
			err,
		)
	}

	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf(
			"worlds mode=%#o want %#o",
			dirInfo.Mode().Perm(),
			os.FileMode(0o700),
		)
	}
}

func TestR39BDurableRecorderIsIdempotentForExactArtifact(
	t *testing.T,
) {
	recorder := fileWorldArtifactRecorder{
		root: t.TempDir(),
	}

	artifact := r39BArtifact(t)

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"first Record: %v",
			err,
		)
	}

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"idempotent Record: %v",
			err,
		)
	}
}

func TestR39BDurableRecorderRejectsIdentityCollision(
	t *testing.T,
) {
	recorder := fileWorldArtifactRecorder{
		root: t.TempDir(),
	}

	artifact := r39BArtifact(t)

	if err := recorder.Record(
		context.Background(),
		artifact,
	); err != nil {
		t.Fatalf(
			"first Record: %v",
			err,
		)
	}

	conflict := artifact
	conflict.Namespace = "arena-conflicting-world"

	err := recorder.Record(
		context.Background(),
		conflict,
	)

	if err == nil {
		t.Fatal(
			"same materialized identity with different envelope accepted",
		)
	}
}

func TestR39BDurableRecorderRejectsPreexistingSymlink(
	t *testing.T,
) {
	root := t.TempDir()
	worlds := filepath.Join(
		root,
		"worlds",
	)

	if err := os.Mkdir(
		worlds,
		0o700,
	); err != nil {
		t.Fatalf(
			"mkdir worlds: %v",
			err,
		)
	}

	artifact := r39BArtifact(t)

	external := filepath.Join(
		t.TempDir(),
		"external.json",
	)

	const sentinel = "external-sentinel\n"

	if err := os.WriteFile(
		external,
		[]byte(sentinel),
		0o600,
	); err != nil {
		t.Fatalf(
			"create external target: %v",
			err,
		)
	}

	path := filepath.Join(
		worlds,
		"materialized-"+
			artifact.MaterializedBundleSHA256+
			".json",
	)

	if err := os.Symlink(
		external,
		path,
	); err != nil {
		t.Fatalf(
			"create hostile symlink: %v",
			err,
		)
	}

	err := (fileWorldArtifactRecorder{
		root: root,
	}).Record(
		context.Background(),
		artifact,
	)

	if err == nil {
		t.Fatal(
			"preexisting artifact symlink unexpectedly accepted",
		)
	}

	got, err := os.ReadFile(external)
	if err != nil {
		t.Fatalf(
			"read external target: %v",
			err,
		)
	}

	if !bytes.Equal(
		got,
		[]byte(sentinel),
	) {
		t.Fatal(
			"external symlink target was modified",
		)
	}
}

func TestR39BProductionDependenciesWireConfiguredRecorder(
	t *testing.T,
) {
	root := t.TempDir()

	t.Setenv(
		"ARENA_WORLD_ARTIFACT_ROOT",
		root,
	)

	dependencies := productionDependencies()

	backend, ok := dependencies.DeployBackend.(productionDeployBackend)
	if !ok {
		t.Fatalf(
			"DeployBackend type=%T want productionDeployBackend",
			dependencies.DeployBackend,
		)
	}

	executor, ok := backend.executor.(deployExecutor)
	if !ok {
		t.Fatalf(
			"executor type=%T want deployExecutor",
			backend.executor,
		)
	}

	if executor.artifactRecorder == nil {
		t.Fatal(
			"production deploy executor has nil world artifact recorder",
		)
	}

	fileRecorder, ok := executor.artifactRecorder.(fileWorldArtifactRecorder)
	if !ok {
		t.Fatalf(
			"artifact recorder type=%T want fileWorldArtifactRecorder",
			executor.artifactRecorder,
		)
	}

	if strings.TrimSpace(
		fileRecorder.root,
	) != root {
		t.Fatalf(
			"artifact root=%q want %q",
			fileRecorder.root,
			root,
		)
	}
}

func TestR39BDurableRecorderRejectsWorldsDirectorySymlink(
	t *testing.T,
) {
	root := t.TempDir()

	external := t.TempDir()

	worlds := filepath.Join(
		root,
		"worlds",
	)

	if err := os.Symlink(
		external,
		worlds,
	); err != nil {
		t.Fatalf(
			"create hostile worlds symlink: %v",
			err,
		)
	}

	artifact := r39BArtifact(t)

	err := (fileWorldArtifactRecorder{
		root: root,
	}).Record(
		context.Background(),
		artifact,
	)

	if err == nil {
		t.Fatal(
			"worlds directory symlink unexpectedly accepted",
		)
	}

	entries, err := os.ReadDir(external)
	if err != nil {
		t.Fatalf(
			"read external directory: %v",
			err,
		)
	}

	if len(entries) != 0 {
		t.Fatalf(
			"external symlink target received %d artifact(s)",
			len(entries),
		)
	}
}

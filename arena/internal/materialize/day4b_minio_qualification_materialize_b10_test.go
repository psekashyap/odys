package materialize

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	b10I3CExpectedWorldSHA = "345a3a996d52819e79b868d24e286047ed1ec298efd3b9f0ead6882b20e431b2"

	b10I3CExpectedPolicySHA = "d65c2d854f5b18d1fd4f83341989604ba95d74d2167a00b711a9f2c2c6419770"

	b10I3CMinIOImage = "minio/minio@sha256:14cea493d9a34af32f524e538b8346cf79f3321eff8e708c1e2960462bd8936e"
)

type b10I3CQualificationArtifact struct {
	QualificationOnly bool            `json:"qualification_only"`
	ExcludeFromML     bool            `json:"exclude_from_ml"`
	Provider          string          `json:"provider"`
	Resource          string          `json:"resource"`
	Actor             string          `json:"actor"`
	Bundle            worldgen.Bundle `json:"bundle"`
}

func b10I3CLoadArtifact(
	t *testing.T,
) b10I3CQualificationArtifact {
	t.Helper()

	path := os.Getenv(
		"ARENA_MINIO_B10_QUALIFICATION_ARTIFACT",
	)

	if path == "" {
		t.Skip(
			"ARENA_MINIO_B10_QUALIFICATION_ARTIFACT not set",
		)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var artifact b10I3CQualificationArtifact

	if err := json.Unmarshal(
		raw,
		&artifact,
	); err != nil {
		t.Fatal(err)
	}

	if !artifact.QualificationOnly {
		t.Fatal(
			"artifact is not qualification-only",
		)
	}

	if !artifact.ExcludeFromML {
		t.Fatal(
			"qualification artifact is not excluded from ML",
		)
	}

	if artifact.Provider != "minio" {
		t.Fatalf(
			"provider=%q want minio",
			artifact.Provider,
		)
	}

	if artifact.Resource == "" ||
		artifact.Actor == "" {
		t.Fatal(
			"qualification resource/actor missing",
		)
	}

	if artifact.Bundle.WorldBundleSHA256 !=
		b10I3CExpectedWorldSHA {
		t.Fatalf(
			"source world SHA=%q want=%q",
			artifact.Bundle.WorldBundleSHA256,
			b10I3CExpectedWorldSHA,
		)
	}

	if artifact.Bundle.World.ProviderPolicySHA256 !=
		b10I3CExpectedPolicySHA {
		t.Fatalf(
			"policy SHA=%q want=%q",
			artifact.Bundle.World.ProviderPolicySHA256,
			b10I3CExpectedPolicySHA,
		)
	}

	if artifact.Bundle.WorldSeal.WorldBundleSHA256 !=
		artifact.Bundle.WorldBundleSHA256 {
		t.Fatal(
			"source WorldSeal bundle identity mismatch",
		)
	}

	return artifact
}

func b10I3CProfile(
	t *testing.T,
	source worldgen.Bundle,
) DeploymentProfile {
	t.Helper()

	profile := gate02Profile()

	profile.MinIOImage =
		b10I3CMinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 256,
		}

	// Qualification proof is not a scarcity test.
	profile.ClusterCapacity =
		ClusterCapacitySpec{
			CPUMilli:  100000,
			MemoryMiB: 100000,
			Pods:      1000,
		}

	if source.World.AsyncTransport != nil {
		switch source.World.AsyncTransport.Provider {
		case "redis_streams":
			// Uses existing Redis deployment.

		case "rabbitmq":
			profile.RabbitMQImage =
				"rabbitmq:4.3.5-alpine@sha256:3486d98205df3d6395ed70e7924baa13b561cbac54116c0ddae5b0b7382bbabd"

			profile.Resources.RabbitMQ =
				&PodResourceRequest{
					CPUMilli:  250,
					MemoryMiB: 256,
				}

		case "kafka":
			profile.KafkaImage =
				"apache/kafka@sha256:77e3df9054047a88b520d0cc46e16696d3b22022e1d580aeccd2632df6532837"

			profile.Resources.Kafka =
				&PodResourceRequest{
					CPUMilli:  500,
					MemoryMiB: 512,
				}

		default:
			t.Fatalf(
				"unexpected qualification async provider %q",
				source.World.AsyncTransport.Provider,
			)
		}
	}

	return profile
}

func TestB10I3CExactQualificationArtifactMaterializes(
	t *testing.T,
) {
	artifact :=
		b10I3CLoadArtifact(t)

	sourceBefore, err :=
		json.Marshal(
			artifact.Bundle,
		)
	if err != nil {
		t.Fatal(err)
	}

	profile := b10I3CProfile(
		t,
		artifact.Bundle,
	)

	result, err := Materialize(
		artifact.Bundle,
		"b10-minio-qualification",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	if result.Namespace !=
		"arena-b10-minio-qualification" {
		t.Fatalf(
			"namespace=%q",
			result.Namespace,
		)
	}

	if result.DeploymentProfileSHA256 == "" {
		t.Fatal(
			"deployment profile SHA missing",
		)
	}

	if result.MaterializedBundleSHA256 == "" {
		t.Fatal(
			"materialized bundle SHA missing",
		)
	}

	sourceAfter, err :=
		json.Marshal(
			artifact.Bundle,
		)
	if err != nil {
		t.Fatal(err)
	}

	if string(sourceBefore) !=
		string(sourceAfter) {
		t.Fatal(
			"Materialize mutated qualification source bundle",
		)
	}

	minioPath :=
		"manifests/infra/" +
			artifact.Resource +
			"-deployment.yaml"

	minioRaw, ok :=
		result.Files[minioPath]

	if !ok {
		t.Fatalf(
			"materialized MinIO deployment missing %q",
			minioPath,
		)
	}

	minioText :=
		string(minioRaw)

	for _, required := range []string{
		b10I3CMinIOImage,
		`cpu: "250m"`,
		`memory: "256Mi"`,
		"namespace: arena-b10-minio-qualification",
		artifact.Resource + "-credentials",
		"secretKeyRef:",
		"key: access-key",
		"key: secret-key",
		"path: /minio/health/live",
		"path: /minio/health/ready",
	} {
		if !strings.Contains(
			minioText,
			required,
		) {
			t.Fatalf(
				"MinIO deployment missing %q",
				required,
			)
		}
	}

	actorPath :=
		"manifests/services/" +
			artifact.Actor +
			"/deployment.yaml"

	actorRaw, ok :=
		result.Files[actorPath]

	if !ok {
		t.Fatalf(
			"materialized actor deployment missing %q",
			actorPath,
		)
	}

	actorText :=
		string(actorRaw)

	for _, required := range []string{
		artifact.Resource + ":9000",
		artifact.Resource + "-credentials",
		"secretKeyRef:",
		"key: access-key",
		"key: secret-key",
	} {
		if !strings.Contains(
			actorText,
			required,
		) {
			t.Fatalf(
				"actor deployment missing %q",
				required,
			)
		}
	}

	for path, raw := range result.Files {

		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		text := string(raw)

		if strings.Contains(
			text,
			"__ARENA_",
		) {
			t.Fatalf(
				"manifest %s retained Arena placeholder",
				path,
			)
		}

		if strings.Contains(
			text,
			"kind: Secret",
		) {
			t.Fatalf(
				"materialized bundle embedded runtime Secret in %s",
				path,
			)
		}

		for _, forbidden := range []string{
			"arenaadmin",
			"arena-minio-i1b2-secret",
		} {
			if strings.Contains(
				text,
				forbidden,
			) {
				t.Fatalf(
					"manifest %s leaked credential literal %q",
					path,
					forbidden,
				)
			}
		}
	}
}

func TestB10I3CMaterializationIsDeterministic(
	t *testing.T,
) {
	artifact :=
		b10I3CLoadArtifact(t)

	profile := b10I3CProfile(
		t,
		artifact.Bundle,
	)

	first, err := Materialize(
		artifact.Bundle,
		"b10-minio-qualification",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Materialize(
		artifact.Bundle,
		"b10-minio-qualification",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatal(
			"identical MinIO qualification materialization is not deterministic",
		)
	}
}

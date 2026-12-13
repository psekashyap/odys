package materialize

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const b10I2B2MinIOImage = "minio/minio@sha256:14cea493d9a34af32f524e538b8346cf79f3321eff8e708c1e2960462bd8936e"

func b10I2B2MinIOSource(
	t *testing.T,
) worldgen.Bundle {
	t.Helper()

	source := gate02Bundle(t)

	if len(source.World.Datastores) == 0 {
		t.Fatal(
			"qualification source has no datastore",
		)
	}

	resource :=
		&source.World.Datastores[0]

	resource.Kind = "minio"

	deploymentPath :=
		"manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

	source.Files[deploymentPath] = []byte(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + resource.Name + `
  namespace: __ARENA_NAMESPACE__
spec:
  template:
    spec:
      containers:
      - name: minio
        image: __ARENA_MINIO_IMAGE__
        resources:
          requests:
            cpu: "__ARENA_MINIO_CPU__"
            memory: "__ARENA_MINIO_MEMORY__"
`,
	)

	return source
}

func b10I2B2Profile() DeploymentProfile {
	profile := gate02Profile()

	profile.MinIOImage =
		b10I2B2MinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 256,
		}

	// Qualification fixture capacity is deliberately generous.
	// This test measures accounting rather than scarcity.
	profile.ClusterCapacity =
		ClusterCapacitySpec{
			CPUMilli:  100000,
			MemoryMiB: 100000,
			Pods:      1000,
		}

	return profile
}

func TestB10I2B2MinIOWorldRequiresProfilePair(
	t *testing.T,
) {
	source := b10I2B2MinIOSource(t)
	profile := gate02Profile()

	_, err := Materialize(
		source,
		"b10-minio-missing-profile",
		profile,
	)

	if err == nil {
		t.Fatal(
			"MinIO source accepted without MinIO profile pair",
		)
	}

	if !strings.Contains(
		err.Error(),
		"MinIO world requires minio_image and minio execution resources",
	) {
		t.Fatalf(
			"unexpected error: %v",
			err,
		)
	}
}

func TestB10I2B2MinIOImageAndResourcesMaterialize(
	t *testing.T,
) {
	source := b10I2B2MinIOSource(t)
	profile := b10I2B2Profile()

	result, err := Materialize(
		source,
		"b10-minio-materialize",
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	resource :=
		source.World.Datastores[0]

	path :=
		"manifests/infra/" +
			resource.Name +
			"-deployment.yaml"

	raw, ok := result.Files[path]
	if !ok {
		t.Fatalf(
			"materialized MinIO deployment %q missing",
			path,
		)
	}

	text := string(raw)

	for _, required := range []string{
		b10I2B2MinIOImage,
		`cpu: "250m"`,
		`memory: "256Mi"`,
	} {
		if !strings.Contains(
			text,
			required,
		) {
			t.Fatalf(
				"materialized MinIO deployment missing %q",
				required,
			)
		}
	}

	for _, forbidden := range []string{
		logicalMinIOImage,
		logicalMinIOCPU,
		logicalMinIOMemory,
		namespacePlaceholder,
	} {
		if strings.Contains(
			text,
			forbidden,
		) {
			t.Fatalf(
				"materialized MinIO deployment retained %q",
				forbidden,
			)
		}
	}
}

func TestB10I2B2MinIOClusterCapacityAccountsExactlyOnePod(
	t *testing.T,
) {
	source := b10I2B2MinIOSource(t)
	profile := b10I2B2Profile()

	first, err := evaluateClusterCapacity(
		source,
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	if first.WorkloadCounts.MinIO != 1 {
		t.Fatalf(
			"MinIO workload count=%d want=1",
			first.WorkloadCounts.MinIO,
		)
	}

	changed := profile

	changedMinIO :=
		*profile.Resources.MinIO

	changedMinIO.CPUMilli += 17
	changedMinIO.MemoryMiB += 23

	changed.Resources.MinIO =
		&changedMinIO

	second, err := evaluateClusterCapacity(
		source,
		changed,
	)
	if err != nil {
		t.Fatal(err)
	}

	if second.Requested.CPUMilli-
		first.Requested.CPUMilli != 17 {
		t.Fatalf(
			"MinIO CPU demand delta=%d want=17",
			second.Requested.CPUMilli-
				first.Requested.CPUMilli,
		)
	}

	if second.Requested.MemoryMiB-
		first.Requested.MemoryMiB != 23 {
		t.Fatalf(
			"MinIO memory demand delta=%d want=23",
			second.Requested.MemoryMiB-
				first.Requested.MemoryMiB,
		)
	}

	if second.Requested.Pods !=
		first.Requested.Pods {
		t.Fatalf(
			"resource-size change altered pod count %d -> %d",
			first.Requested.Pods,
			second.Requested.Pods,
		)
	}
}

func TestB10I2B2HistoricalClusterReportOmitsMinIO(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	report, err := evaluateClusterCapacity(
		source,
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(
		string(raw),
		`"minio"`,
	) {
		t.Fatalf(
			"historical cluster report gained MinIO field: %s",
			raw,
		)
	}
}

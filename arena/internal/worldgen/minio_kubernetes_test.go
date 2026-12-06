package worldgen

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestB10I2B1MinIORenderUsesExternalSecretAndSemanticProbes(
	t *testing.T,
) {
	const resource = "ds-minio-001"

	deployment :=
		renderMinIODeployment(resource)

	for _, required := range []string{
		"image: __ARENA_MINIO_IMAGE__",
		`cpu: "__ARENA_MINIO_CPU__"`,
		`memory: "__ARENA_MINIO_MEMORY__"`,
		"name: ds-minio-001-credentials",
		"key: access-key",
		"key: secret-key",
		"path: /minio/health/live",
		"path: /minio/health/ready",
		"containerPort: 9000",
		"automountServiceAccountToken: false",
		"allowPrivilegeEscalation: false",
		"runAsNonRoot: true",
		"runAsUser: 1000",
		"runAsGroup: 1000",
		"- ALL",
		"emptyDir: {}",
	} {
		if !strings.Contains(
			deployment,
			required,
		) {
			t.Fatalf(
				"MinIO deployment missing %q",
				required,
			)
		}
	}

	for _, forbidden := range []string{
		"arenaadmin",
		"arena-minio-i1b2-secret",
		"value: \"arena",
	} {
		if strings.Contains(
			deployment,
			forbidden,
		) {
			t.Fatalf(
				"MinIO deployment leaked credential literal %q",
				forbidden,
			)
		}
	}

	service := renderMinIOService(
		resource,
	)

	for _, required := range []string{
		"name: api",
		"port: 9000",
		"targetPort: api",
	} {
		if !strings.Contains(
			service,
			required,
		) {
			t.Fatalf(
				"MinIO service missing %q",
				required,
			)
		}
	}
}

func TestB10I2B1ServiceEnvironmentUsesMinIOSecretRefs(
	t *testing.T,
) {
	const resource = "ds-minio-001"

	cfg := config.Config{
		Datastores: map[string]config.DatastoreConfig{
			resource: {
				Kind:         "minio",
				AddrEnv:      "ARENA_MINIO_ADDR",
				AccessKeyEnv: "ARENA_MINIO_ACCESS_KEY",
				SecretKeyEnv: "ARENA_MINIO_SECRET_KEY",
				Bucket:       resource,
				Pool:         4,
			},
		},
	}

	env := serviceEnvironmentForAsyncRuntime(
		cfg,
		asyncTransportRuntime{},
	)

	byName := make(
		map[string]kubernetesEnv,
		len(env),
	)

	for _, item := range env {
		byName[item.Name] = item
	}

	addr, ok :=
		byName["ARENA_MINIO_ADDR"]
	if !ok {
		t.Fatal(
			"MinIO address environment missing",
		)
	}

	if addr.Value !=
		resource+":9000" {
		t.Fatalf(
			"MinIO address=%q",
			addr.Value,
		)
	}

	access :=
		byName["ARENA_MINIO_ACCESS_KEY"]

	if access.Value != "" ||
		access.SecretName !=
			resource+"-credentials" ||
		access.SecretKey != "access-key" {
		t.Fatalf(
			"MinIO access-key env=%#v",
			access,
		)
	}

	secret :=
		byName["ARENA_MINIO_SECRET_KEY"]

	if secret.Value != "" ||
		secret.SecretName !=
			resource+"-credentials" ||
		secret.SecretKey != "secret-key" {
		t.Fatalf(
			"MinIO secret-key env=%#v",
			secret,
		)
	}
}

func TestB10I2B1ServiceDeploymentRendersMinIOSecretKeyRefs(
	t *testing.T,
) {
	const resource = "ds-minio-001"

	cfg := config.Config{
		Service: config.ServiceConfig{
			Name: "svc-001",
		},
		Server: config.ServerConfig{
			Port: 8080,
		},
		Datastores: map[string]config.DatastoreConfig{
			resource: {
				Kind:         "minio",
				AddrEnv:      "ARENA_MINIO_ADDR",
				AccessKeyEnv: "ARENA_MINIO_ACCESS_KEY",
				SecretKeyEnv: "ARENA_MINIO_SECRET_KEY",
				Bucket:       resource,
				Pool:         4,
			},
		},
	}

	rendered :=
		renderServiceDeploymentForAsyncRuntime(
			"svc-001",
			cfg,
			asyncTransportRuntime{},
		)

	for _, required := range []string{
		"- name: ARENA_MINIO_ADDR",
		`value: "ds-minio-001:9000"`,
		"- name: ARENA_MINIO_ACCESS_KEY",
		"valueFrom:",
		"secretKeyRef:",
		"name: ds-minio-001-credentials",
		"key: access-key",
		"- name: ARENA_MINIO_SECRET_KEY",
		"key: secret-key",
	} {
		if !strings.Contains(
			rendered,
			required,
		) {
			t.Fatalf(
				"service deployment missing %q",
				required,
			)
		}
	}

	for _, forbidden := range []string{
		"arenaadmin",
		"arena-minio-i1b2-secret",
	} {
		if strings.Contains(
			rendered,
			forbidden,
		) {
			t.Fatalf(
				"service deployment leaked credential %q",
				forbidden,
			)
		}
	}
}

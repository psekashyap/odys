package liveworld

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestGate07DeployPlanUsesOnlyMaterializedManifestsAndNamespaceFirst(
	t *testing.T,
) {
	namespace := []byte(`apiVersion: v1
kind: Namespace
metadata:
  name: arena-plan
`)

	svc001 := []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-001
  namespace: arena-plan
`)

	svc002 := []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-002
  namespace: arena-plan
`)

	configMap := []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: safe-config
  namespace: arena-plan
`)

	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-002",
				"svc-001",
			},
		},
	}

	materialized := materialize.Result{
		Namespace: "arena-plan",

		Files: map[string][]byte{
			"manifests/namespace.yaml": namespace,

			"manifests/services/svc-002/deployment.yaml": svc002,

			"manifests/services/svc-001/deployment.yaml": svc001,

			"manifests/config/configmap.yaml": configMap,

			"world.json": []byte(
				"POISON-MUST-NOT-BE-APPLIED",
			),
		},
	}

	plan, err := buildDeployPlan(
		source,
		materialized,
	)
	if err != nil {
		t.Fatalf(
			"buildDeployPlan: %v",
			err,
		)
	}

	if plan.World.Namespace != "arena-plan" {
		t.Fatalf(
			"namespace=%q want arena-plan",
			plan.World.Namespace,
		)
	}

	wantEntries := []string{
		"svc-002",
		"svc-001",
	}

	if !reflect.DeepEqual(
		plan.World.EntryServices,
		wantEntries,
	) {
		t.Fatalf(
			"entries=%v want %v",
			plan.World.EntryServices,
			wantEntries,
		)
	}

	wantWorkloads := []string{
		"svc-001",
		"svc-002",
	}

	if !reflect.DeepEqual(
		plan.World.ExpectedWorkloads,
		wantWorkloads,
	) {
		t.Fatalf(
			"workloads=%v want sorted %v",
			plan.World.ExpectedWorkloads,
			wantWorkloads,
		)
	}

	wantManifestStream := bytes.Join(
		[][]byte{
			namespace,
			configMap,
			svc001,
			svc002,
		},
		[]byte("---\n"),
	)

	if !bytes.Equal(
		plan.ManifestBytes,
		wantManifestStream,
	) {
		t.Fatalf(
			"manifest stream differs\nGOT:\n%s\nWANT:\n%s",
			plan.ManifestBytes,
			wantManifestStream,
		)
	}

	if bytes.Contains(
		plan.ManifestBytes,
		[]byte("POISON-MUST-NOT-BE-APPLIED"),
	) {
		t.Fatal(
			"non-manifest artifact entered kubectl apply stream",
		)
	}
}

func TestGate07DeployPlanRejectsDuplicateDeploymentIdentity(
	t *testing.T,
) {
	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-001",
			},
		},
	}

	result := materialize.Result{
		Namespace: "arena-duplicate-plan",

		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(`apiVersion: v1
kind: Namespace
metadata:
  name: arena-duplicate-plan
`),

			"manifests/a.yaml": []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-001
  namespace: arena-duplicate-plan
`),

			"manifests/b.yaml": []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-001
  namespace: arena-duplicate-plan
`),
		},
	}

	if _, err := buildDeployPlan(
		source,
		result,
	); err == nil {
		t.Fatal(
			"duplicate deployment identity unexpectedly accepted",
		)
	}
}

func TestGate07DeployPlanRejectsEntryWithoutDeployment(
	t *testing.T,
) {
	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-099",
			},
		},
	}

	result := materialize.Result{
		Namespace: "arena-missing-entry",

		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(`apiVersion: v1
kind: Namespace
metadata:
  name: arena-missing-entry
`),

			"manifests/service.yaml": []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-001
  namespace: arena-missing-entry
`),
		},
	}

	if _, err := buildDeployPlan(
		source,
		result,
	); err == nil {
		t.Fatal(
			"entry absent from Deployment set unexpectedly accepted",
		)
	}
}

func TestGate07DeployPlanRejectsWrongMaterializedNamespace(
	t *testing.T,
) {
	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{
				"svc-001",
			},
		},
	}

	result := materialize.Result{
		Namespace: "arena-correct",

		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(`apiVersion: v1
kind: Namespace
metadata:
  name: arena-wrong
`),

			"manifests/service.yaml": []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: svc-001
  namespace: arena-correct
`),
		},
	}

	if _, err := buildDeployPlan(
		source,
		result,
	); err == nil {
		t.Fatal(
			"wrong namespace manifest unexpectedly accepted",
		)
	}
}

package liveworld

import (
	"bytes"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func hostilePlanBase(
	namespace string,
	serviceManifest []byte,
) (worldgen.Bundle, materialize.Result) {
	return worldgen.Bundle{
			World: worldgen.WorldSpec{
				EntryServices: []string{"svc-001"},
			},
		},
		materialize.Result{
			Namespace: namespace,
			Files: map[string][]byte{
				"manifests/namespace.yaml": []byte(
					"apiVersion: v1\n" +
						"kind: Namespace\n" +
						"metadata:\n" +
						"  name: " + namespace + "\n",
				),
				"manifests/services/svc-001/deployment.yaml": serviceManifest,
			},
		}
}

func TestGate07DeployPlanRejectsNamespacedManifestEscape(
	t *testing.T,
) {
	source, result := hostilePlanBase(
		"arena-escape",
		[]byte(
			"apiVersion: apps/v1\n"+
				"kind: Deployment\n"+
				"metadata:\n"+
				"  name: svc-001\n"+
				"  namespace: arena-escape\n",
		),
	)

	result.Files["manifests/escape.yaml"] = []byte(
		"apiVersion: v1\n" +
			"kind: ConfigMap\n" +
			"metadata:\n" +
			"  name: escape\n" +
			"  namespace: default\n",
	)

	if _, err := buildDeployPlan(
		source,
		result,
	); err == nil {
		t.Fatal(
			"manifest targeting another namespace was accepted",
		)
	}
}

func TestGate07DeployPlanRejectsEmbeddedMultipleDocuments(
	t *testing.T,
) {
	source, result := hostilePlanBase(
		"arena-multidoc",
		[]byte(
			"apiVersion: apps/v1\n"+
				"kind: Deployment\n"+
				"metadata:\n"+
				"  name: svc-001\n"+
				"  namespace: arena-multidoc\n"+
				"---\n"+
				"apiVersion: v1\n"+
				"kind: ConfigMap\n"+
				"metadata:\n"+
				"  name: hidden-second-object\n"+
				"  namespace: arena-multidoc\n",
		),
	)

	if _, err := buildDeployPlan(
		source,
		result,
	); err == nil {
		t.Fatal(
			"multi-document manifest was accepted",
		)
	}
}

func TestGate07DeployPlanUsesValidDocumentSeparatorWithoutTrailingNewline(
	t *testing.T,
) {
	namespace := "arena-separator"

	namespaceRaw := []byte(
		"apiVersion: v1\n" +
			"kind: Namespace\n" +
			"metadata:\n" +
			"  name: " + namespace,
	)

	serviceRaw := []byte(
		"apiVersion: apps/v1\n" +
			"kind: Deployment\n" +
			"metadata:\n" +
			"  name: svc-001\n" +
			"  namespace: " + namespace,
	)

	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{"svc-001"},
		},
	}

	result := materialize.Result{
		Namespace: namespace,
		Files: map[string][]byte{
			"manifests/namespace.yaml": namespaceRaw,
			"manifests/service.yaml":   serviceRaw,
		},
	}

	plan, err := buildDeployPlan(
		source,
		result,
	)
	if err != nil {
		t.Fatalf(
			"buildDeployPlan: %v",
			err,
		)
	}

	if !bytes.Contains(
		plan.ManifestBytes,
		[]byte("\n---\n"),
	) {
		t.Fatalf(
			"manifest boundary is not valid YAML document separator:\n%s",
			plan.ManifestBytes,
		)
	}
}

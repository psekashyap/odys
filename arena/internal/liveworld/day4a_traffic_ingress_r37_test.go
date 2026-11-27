package liveworld

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestDay4ADeployPlanPreservesTrafficIngressSeparatelyFromBackendRoots(
	t *testing.T,
) {
	t.Parallel()

	namespace := "arena-day4a-r37"

	source := worldgen.Bundle{
		World: worldgen.WorldSpec{
			EntryServices: []string{"svc-010"},
			Traffic: worldgen.TrafficConfiguration{
				EntryServices: []string{"svc-000"},
			},
		},
	}

	result := materialize.Result{
		Namespace: namespace,
		Files: map[string][]byte{
			"manifests/namespace.yaml": []byte(
				"apiVersion: v1\n" +
					"kind: Namespace\n" +
					"metadata:\n" +
					"  name: " + namespace + "\n",
			),
			"manifests/services/svc-000/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: svc-000\n" +
					"  namespace: " + namespace + "\n",
			),
			"manifests/services/svc-010/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: svc-010\n" +
					"  namespace: " + namespace + "\n",
			),
			"manifests/traffic/configmap.yaml": []byte(
				"apiVersion: v1\n" +
					"kind: ConfigMap\n" +
					"metadata:\n" +
					"  name: arena-traffic-config\n" +
					"  namespace: " + namespace + "\n",
			),
			"manifests/traffic/deployment.yaml": []byte(
				"apiVersion: apps/v1\n" +
					"kind: Deployment\n" +
					"metadata:\n" +
					"  name: arena-traffic\n" +
					"  namespace: " + namespace + "\n",
			),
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

	wantBackendRoots := []string{"svc-010"}

	if !reflect.DeepEqual(
		plan.BaselineWorld.EntryServices,
		wantBackendRoots,
	) {
		t.Fatalf(
			"baseline backend roots=%v want %v",
			plan.BaselineWorld.EntryServices,
			wantBackendRoots,
		)
	}

	if !reflect.DeepEqual(
		plan.CompleteWorld.EntryServices,
		wantBackendRoots,
	) {
		t.Fatalf(
			"complete backend roots=%v want %v",
			plan.CompleteWorld.EntryServices,
			wantBackendRoots,
		)
	}

	value := reflect.ValueOf(plan)
	field := value.FieldByName("trafficIngress")
	if !field.IsValid() {
		t.Fatal(
			"deployPlan missing private trafficIngress derived from World.Traffic.EntryServices",
		)
	}

	gotIngress := make(
		[]string,
		field.Len(),
	)
	for index := 0; index < field.Len(); index++ {
		gotIngress[index] = field.Index(index).String()
	}

	wantIngress := []string{"svc-000"}
	if !reflect.DeepEqual(
		gotIngress,
		wantIngress,
	) {
		t.Fatalf(
			"traffic ingress=%v want %v",
			gotIngress,
			wantIngress,
		)
	}
}

func TestDay4APreparedDeploymentClonePreservesTrafficIngressDefensively(
	t *testing.T,
) {
	t.Parallel()

	original := PreparedDeployment{
		BaselineWorld: DeployedWorld{
			Namespace:         "arena-day4a-r37-clone",
			EntryServices:     []string{"svc-010"},
			ExpectedWorkloads: []string{"svc-010"},
		},
		CompleteWorld: DeployedWorld{
			Namespace:     "arena-day4a-r37-clone",
			EntryServices: []string{"svc-010"},
			ExpectedWorkloads: []string{
				"arena-traffic",
				"svc-010",
			},
		},
		trafficIngress: []string{"svc-000"},
	}

	cloned := clonePreparedDeployment(original)

	if !reflect.DeepEqual(
		cloned.trafficIngress,
		[]string{"svc-000"},
	) {
		t.Fatalf(
			"cloned traffic ingress=%v want [svc-000]",
			cloned.trafficIngress,
		)
	}

	cloned.trafficIngress[0] = "svc-poisoned"

	if original.trafficIngress[0] != "svc-000" {
		t.Fatalf(
			"clone aliases original traffic ingress: original=%v cloned=%v",
			original.trafficIngress,
			cloned.trafficIngress,
		)
	}
}

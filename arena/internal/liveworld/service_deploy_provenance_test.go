package liveworld

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestD4Found010DurableArtifactCarriesServiceDeployIdentity(
	t *testing.T,
) {
	want :=
		map[string]string{
			"svc-001": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",

			"svc-002": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}

	artifact :=
		controlPlaneWorldArtifact{
			ServiceDeploySHA: cloneServiceDeploySHA(
				want,
			),
		}

	raw, err :=
		json.Marshal(
			artifact,
		)
	if err != nil {
		t.Fatal(err)
	}

	var decoded controlPlaneWorldArtifact

	if err :=
		json.Unmarshal(
			raw,
			&decoded,
		); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(
		decoded.ServiceDeploySHA,
		want,
	) {
		t.Fatalf(
			"service deploy provenance=%v want=%v",
			decoded.ServiceDeploySHA,
			want,
		)
	}

	decoded.ServiceDeploySHA["svc-001"] = "changed"

	if want["svc-001"] ==
		"changed" {
		t.Fatal(
			"service deployment identity map was not defensively cloned",
		)
	}
}

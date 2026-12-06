package materialize

import (
	"strings"
	"testing"
)

func TestA04ImageIdentityLivesOnlyInDeploymentProfile(t *testing.T) {
	source := gate02Bundle(t)

	profileA := gate02Profile()
	profileB := profileA
	profileB.ArenaNodeImage =
		"ghcr.io/example-owner/arena-runtime@sha256:" +
			strings.Repeat("c", 64)

	hashA, err := ProfileSHA256(profileA)
	if err != nil {
		t.Fatalf("hash profile A: %v", err)
	}

	hashB, err := ProfileSHA256(profileB)
	if err != nil {
		t.Fatalf("hash profile B: %v", err)
	}

	if hashA == hashB {
		t.Fatal("different ArenaNodeImage produced identical profile hash")
	}

	resultA, err := Materialize(source, "ep-a04-image", profileA)
	if err != nil {
		t.Fatalf("materialize profile A: %v", err)
	}

	resultB, err := Materialize(source, "ep-a04-image", profileB)
	if err != nil {
		t.Fatalf("materialize profile B: %v", err)
	}

	if source.WorldBundleSHA256 == "" {
		t.Fatal("source world hash is empty")
	}

	if resultA.DeploymentProfileSHA256 ==
		resultB.DeploymentProfileSHA256 {
		t.Fatal("different images produced identical deployment profile hash")
	}

	if resultA.MaterializedBundleSHA256 ==
		resultB.MaterializedBundleSHA256 {
		t.Fatal("different images produced identical materialized bundle hash")
	}

	foundB := false

	for path, raw := range resultB.Files {
		if strings.HasPrefix(path, "manifests/services/") &&
			strings.Contains(string(raw), profileB.ArenaNodeImage) {
			foundB = true
			break
		}
	}

	if !foundB {
		t.Fatal("profile B ArenaNodeImage was not materialized")
	}
}

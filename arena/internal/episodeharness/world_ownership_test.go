package episodeharness_test

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
)

func TestV7OperationalWorldOwnershipBindsNamespaceAndWorld(t *testing.T) {
	base := harnesstest.FakeWorld()
	want, err := base.OperationalOwnerID()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := base.OperationalOwnerID(); err != nil || again != want {
		t.Fatalf("same world owner changed: %q %v", again, err)
	}

	differentNamespace := base
	differentNamespace.Namespace = "arena-other-namespace"
	if got, err := differentNamespace.OperationalOwnerID(); err != nil || got == want {
		t.Fatalf("different namespace owner=%q err=%v", got, err)
	}

	differentWorld := base
	differentWorld.Identity.WorldTruthSHA256 = harnesstest.FakeWorld().Identity.WorldBundleSHA256
	if got, err := differentWorld.OperationalOwnerID(); err != nil || got == want {
		t.Fatalf("different world owner=%q err=%v", got, err)
	}

	differentMaterialization := base
	differentMaterialization.MaterializedBundleSHA256 = base.Identity.WorldTruthSHA256
	if got, err := differentMaterialization.OperationalOwnerID(); err != nil || got == want {
		t.Fatalf("different materialization owner=%q err=%v", got, err)
	}
}

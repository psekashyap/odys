package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestFactoryEpisodeBindingCLI: `odys-release binding` binds a
// FACTORY_V2_EPISODE SEALED_EXPORT (a TEST FIXTURE under a disposable TEST
// key) for a TEST environment, with the facts the bundle's records
// establish, and refuses it for PRODUCTION (OPERATOR required).
func TestFactoryEpisodeBindingCLI(t *testing.T) {
	fx := testkit.SealedFactoryFixture(t, filepath.Join(t.TempDir(), "sealed"))
	d := privateDir(t)
	anchor := filepath.Join(d, "anchor.json")
	if err := os.WriteFile(anchor, fx.AnchorBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(d, "binding.json")
	args := func(env, out string) []string {
		return []string{"binding", "--bundle", fx.Dir, "--release-id", "rel-test-0001", "--deployment-id", "odys-test-deploy-f",
			"--environment", env, "--anchor", anchor, "--out", out}
	}
	runErr(t, "the PRODUCTION environment requires OPERATOR", args("PRODUCTION", filepath.Join(d, "prod.json"))...)
	if _, err := os.Lstat(filepath.Join(d, "prod.json")); err == nil {
		t.Fatal("a refused binding left --out")
	}
	runOK(t, args("TEST", out)...)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var b evalbind.Binding
	if err := release.DecodeCanonical(raw, &b); err != nil {
		t.Fatal(err)
	}
	f := fx.Facts
	if b.CaseID != f.CaseID || !reflect.DeepEqual(b.EpisodeIDs, f.EpisodeIDs) || b.ApprovalSHA256 != f.ApprovalSHA256 || b.Oracle != f.Oracle {
		t.Fatalf("binding %+v\nfacts %+v", b, f)
	}
	if err := evalbind.Check(b, f); err != nil {
		t.Fatal(err)
	}
}

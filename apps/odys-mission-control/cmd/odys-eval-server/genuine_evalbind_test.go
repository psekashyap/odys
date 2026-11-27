package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasetool"
)

// TestGenuineFactoryReleaseFacts (docs/PHASE-H-SECURITY-VALIDATION.md, task
// 4; docs/PHASE-H-FIX.md, item 2) on the genuine TEST-authority bundle,
// rootless: the evaluator plane's release facts name the arena episode id as
// case_id and the Brain manifest's one opaque id as episode_ids, and the
// release tool, which produces a binding for a release, now derives exactly
// the same facts for a TEST environment and refuses a PRODUCTION one (the
// approval is TEST authority).
func TestGenuineFactoryReleaseFacts(t *testing.T) {
	dir, keysDir := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_PHASE_H_KEYS")
	if dir == "" || keysDir == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE and ODYS_PHASE_H_KEYS name the genuine bundle and its TEST anchor")
	}
	anchorRaw, err := os.ReadFile(filepath.Join(keysDir, "test-anchor.json"))
	if err != nil {
		t.Fatal(err)
	}
	anchor, anchorSHA, err := approval.ParseAnchor(anchorRaw, bundle.SHA256Hex(anchorRaw))
	if err != nil {
		t.Fatal(err)
	}
	store, err := brainplane.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(store, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "k")
	if err := authz.NewKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	keys, err := authz.LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := evalplane.Open(evalplane.Options{BundleDir: dir, Keys: keys, Now: time.Now, TrustAnchor: anchor, TrustAnchorSHA256: anchorSHA,
		RequiredApprovalPurpose: approval.PurposeTest, ODYS: set})
	if err != nil {
		t.Fatal(err)
	}
	f, err := eval.Facts()
	if err != nil {
		t.Fatal(err)
	}
	bm := store.Manifest()
	// the release binds every Brain episode the manifest places: one, or
	// two for a dual-cadence bundle (its 15 s and BRAIN_5S projections)
	if !strings.HasPrefix(f.CaseID, "ep-") || slices.Contains(bm.Episodes, f.CaseID) || !slices.Equal(f.EpisodeIDs, bm.Episodes) ||
		len(bm.Episodes) != map[bool]int{false: 1, true: 2}[bm.Episode5s != ""] {
		t.Errorf("facts: case_id %q, episode_ids %v; Brain manifest episodes %v", f.CaseID, f.EpisodeIDs, bm.Episodes)
	}
	t.Logf("evaluator-plane facts: case_id = arena episode id %s, episode_ids = %v (the Brain manifest's opaque id), approval %s key %s",
		f.CaseID, f.EpisodeIDs, f.ApprovalID, f.ApprovalKeyID)
	rf, _, _, err := releasetool.BundleFacts(dir, anchorRaw, time.Now(), "TEST")
	if err != nil {
		t.Fatalf("release tool, TEST environment: %v", err)
	}
	if !reflect.DeepEqual(rf, f) {
		t.Fatalf("release tool and evaluator plane disagree on the facts")
	}
	t.Log("release tool, TEST environment: the same facts as the evaluator plane")
	if _, _, _, err := releasetool.BundleFacts(dir, anchorRaw, time.Now(), "PRODUCTION"); err == nil || !strings.Contains(err.Error(), "requires OPERATOR") {
		t.Fatalf("release tool, PRODUCTION environment: %v, want the OPERATOR refusal", err)
	} else {
		t.Logf("release tool, PRODUCTION environment: refused: %v", err)
	}
}

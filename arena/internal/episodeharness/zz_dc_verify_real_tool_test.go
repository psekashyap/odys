package episodeharness

// TestDCVerifyArchivedRealBrainPlane is a gated E3/E5 tool (DC_STORE_ROOT=<a
// SCRATCH episode store root, i.e. a run's archive/ directory holding
// episodes/<id>>, DC_EPISODE_ID=<id>, DC_VERIFY_OUT=<json file>). It applies
// to an archived Brain plane exactly the checks the candidate arena-gate
// admission applies before it names brainview_5s_sha256
// (cmd/arena-gate brainView5sDigest): VerifyBrainView5s (the view is
// canonical and its metric plane is the BRAIN_5S projection of its raw
// record), the truth-token scan of ArchivedBrainView5s and
// dataset.ForbiddenKeys. The scenario-side provider refs are not available
// offline; the episode's own sealed truth supplies every fault's FaultID and
// ProviderRef, which the scenario's refs duplicate. It also runs the same
// token scan over the Factory view for comparison.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

func TestDCVerifyArchivedRealBrainPlane(t *testing.T) {
	root, id, out := os.Getenv("DC_STORE_ROOT"), os.Getenv("DC_EPISODE_ID"), os.Getenv("DC_VERIFY_OUT")
	if root == "" || id == "" || out == "" {
		t.Skip("DC_STORE_ROOT / DC_EPISODE_ID / DC_VERIFY_OUT not set")
	}
	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := Result{EpisodeID: id}
	brain5s, present, leaked, err := ArchivedBrainView5s(store, Scenario{}, res)
	if err != nil {
		t.Fatalf("ArchivedBrainView5s: %v", err)
	}
	if !present {
		t.Fatal("no Brain plane in the archive")
	}
	keys, err := dataset.ForbiddenKeys(brain5s)
	if err != nil {
		t.Fatal(err)
	}
	factory, factoryLeaked, err := ArchivedViews(store, Scenario{}, res)
	if err != nil {
		t.Fatalf("ArchivedViews: %v", err)
	}
	factoryKeys, err := dataset.ForbiddenKeys(factory)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := store.OpenEvaluator(id)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(brain5s)
	named := len(leaked) == 0 && len(keys) == 0
	rec := map[string]any{
		"episode_id": id, "verify_brain_view_5s": "PASS", "brainview_5s_sha256": hex.EncodeToString(sum[:]),
		"brainview_5s_bytes": len(brain5s), "truth_tokens": len(truthTokens(Scenario{}, res, ev)),
		"brain5s_privileged_values": len(leaked), "brain5s_forbidden_keys": keys,
		"factory_privileged_values": len(factoryLeaked), "factory_forbidden_keys": factoryKeys,
		"admission_would_name_digest": named,
	}
	b, _ := json.MarshalIndent(rec, "", " ")
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", b)
}

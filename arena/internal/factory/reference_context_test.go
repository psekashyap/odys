package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func writeReadOnly(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "reference.json")
	if err := os.WriteFile(path, raw, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	sum := sha256.Sum256(raw)

	return path, hex.EncodeToString(sum[:])
}

// 9: a reference set is loaded read-only from a pinned file in a read-only
// directory, deterministically, and never written; the empty set is
// explicit.
func TestTopologyReferenceSetIsReadOnlyAndPinned(t *testing.T) {
	a := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	b := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil).World
	hist := historicalV3World(t)
	raw, err := EncodeReferenceSet(map[string]worldgen.WorldSpec{"w-b": b, "w-a": a, "D6CC1-G000000-hist": hist})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := EncodeReferenceSet(map[string]worldgen.WorldSpec{"D6CC1-G000000-hist": hist, "w-a": a, "w-b": b})
	if string(raw) != string(again) {
		t.Fatal("reference-set encoding depends on input order")
	}

	path, sum := writeReadOnly(t, raw)
	info, _ := os.Stat(path)
	set, err := LoadReferenceSet(path, sum)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	content, _ := os.ReadFile(path)
	if string(content) != string(raw) || !after.ModTime().Equal(info.ModTime()) || after.Mode() != info.Mode() {
		t.Fatal("loading the reference set touched it")
	}
	if set.Mode != ReferenceSetFile || set.SHA256 != sum || len(set.Worlds) != 3 || set.Worlds[0].WorldID != "D6CC1-G000000-hist" {
		t.Fatalf("reference set %+v", set.Record())
	}

	// Comparing against it: the world itself is an exact normalized
	// duplicate of its own entry.
	d, err := AssessTopologyDiversity(a, "ep-new", set.Worlds)
	if err != nil {
		t.Fatal(err)
	}
	if d.NearestExistingWorld == nil || *d.NearestExistingWorld != "w-a" || d.NearDuplicateScore != 1 {
		t.Fatalf("diversity against the reference set: %+v", d)
	}

	if _, err := LoadReferenceSet(path, sha256Hex("other")); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("an unpinned digest was accepted: %v", err)
	}
	if _, err := LoadReferenceSet("relative.json", sum); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("a relative path was accepted: %v", err)
	}
	var file map[string]any
	_ = json.Unmarshal(raw, &file)
	file["extra"] = true
	tampered, _ := json.Marshal(file)
	tp, tsum := writeReadOnly(t, tampered)
	if _, err := LoadReferenceSet(tp, tsum); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("an unknown field was accepted: %v", err)
	}

	empty := EmptyReferenceSet()
	if r := empty.Record(); r.Mode != ReferenceSetEmpty || r.Size != 0 || r.SHA256 != "" {
		t.Fatalf("empty set record %+v", r)
	}
	d, _ = AssessTopologyDiversity(a, "ep-new", empty.Worlds)
	if d.NearestExistingWorld != nil || d.NoveltyScore != 1 || d.CorpusSize != 0 {
		t.Fatalf("empty reference set: %+v", d)
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:])
}

func writeContext(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	gen := int64(3)
	c := map[string]any{
		"schema": CampaignContextSchema, "program": "autonomous-aiops", "campaign_origin": "D7F4-canary-v1",
		"campaign_generation": gen, "selection_mode": "QUALIFICATION_TARGET", "qualification_mode": "CANARY",
		"campaign_authority_sha256": sha256Hex("authority"), "runtime_cohort_id": "cohort-16vcpu-01",
		"dq_sidecar_root":        t.TempDir(),
		"topology_reference_set": map[string]any{"mode": "EMPTY"},
	}
	if mutate != nil {
		mutate(c)
	}
	raw, _ := json.Marshal(c)
	path := filepath.Join(t.TempDir(), "context.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestCampaignContextIsStrictAndFailsClosed(t *testing.T) {
	c, err := LoadCampaignContext(writeContext(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Campaign().QualificationMode != QualificationCanary || *c.Campaign().CampaignGeneration != 3 {
		t.Fatalf("context %+v", c)
	}
	if set, err := c.LoadReference(); err != nil || set.Mode != ReferenceSetEmpty {
		t.Fatalf("explicit empty reference set: %+v %v", set, err)
	}

	archive := t.TempDir()
	for name, mutate := range map[string]func(map[string]any){
		"unknown field":          func(c map[string]any) { c["seed"] = 1 },
		"missing generation":     func(c map[string]any) { delete(c, "campaign_generation") },
		"missing cohort":         func(c map[string]any) { delete(c, "runtime_cohort_id") },
		"canary as sampling":     func(c map[string]any) { c["selection_mode"] = "CAMPAIGN_SAMPLING" },
		"relative sidecar root":  func(c map[string]any) { c["dq_sidecar_root"] = "dq" },
		"sidecar inside archive": func(c map[string]any) { c["dq_sidecar_root"] = filepath.Join(archive, "dq") },
		"archive inside sidecar": func(c map[string]any) { c["dq_sidecar_root"] = filepath.Dir(archive) },
		"implicit reference set": func(c map[string]any) { delete(c, "topology_reference_set") },
		"file set without digest": func(c map[string]any) {
			c["topology_reference_set"] = map[string]any{"mode": "FILE", "path": "/x.json"}
		},
		"empty set naming a file": func(c map[string]any) {
			c["topology_reference_set"] = map[string]any{"mode": "EMPTY", "path": "/x.json"}
		},
		"wrong schema": func(c map[string]any) { c["schema"] = "v0" },
		// Campaign provenance is never operator-typed: a CAMPAIGN_SAMPLING
		// context without its selection freeze is refused, and a canary may
		// not carry one.
		"operator-typed campaign sampling": func(c map[string]any) {
			c["selection_mode"], c["qualification_mode"] = "CAMPAIGN_SAMPLING", "NONE"
		},
		"canary carrying a campaign selection": func(c map[string]any) {
			c["campaign_selection"] = map[string]any{"freeze_path": "/f.json", "freeze_sha256": strings.Repeat("a", 64)}
		},
		"campaign selection with a relative freeze": func(c map[string]any) {
			c["selection_mode"], c["qualification_mode"] = "CAMPAIGN_SAMPLING", "NONE"
			c["campaign_selection"] = map[string]any{"freeze_path": "f.json", "freeze_sha256": strings.Repeat("a", 64)}
		},
		"campaign selection without a digest": func(c map[string]any) {
			c["selection_mode"], c["qualification_mode"] = "CAMPAIGN_SAMPLING", "NONE"
			c["campaign_selection"] = map[string]any{"freeze_path": "/f.json"}
		},
	} {
		if _, err := LoadCampaignContext(writeContext(t, mutate), archive); !errors.Is(err, ErrInvalidCampaignContext) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
}

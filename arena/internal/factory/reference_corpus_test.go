package factory

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// attemptBundle is an evidence bundle in the campaign supervisor's layout:
// a zstd tar of the run directory holding the private world artifact.
func attemptBundle(t *testing.T, w worldgen.WorldSpec, artifacts int) []byte {
	t.Helper()
	worldJSON, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	add := func(name string, body []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("run-x/arena-gate-run.log", []byte("log\n"))
	for i := 0; i < artifacts; i++ {
		artifact, _ := json.Marshal(map[string]any{
			"GenerationInput": map[string]any{"seed": w.Seed, "regime": w.Regime},
			"WorldFiles":      map[string][]byte{"world.json": worldJSON},
		})
		add(fmt.Sprintf("run-x/world-artifacts/worlds/materialized-%064d.json", i), artifact)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()

	return enc.EncodeAll(tarBuf.Bytes(), nil)
}

func sha(raw []byte) string {
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

type frozenFixture struct {
	dir     string
	sha     string
	bundles map[string][]byte
	worlds  map[string]worldgen.WorldSpec
}

// frozenDataset writes a read-only frozen dataset fixture: three selected
// worlds, their corpus rows and snapshot, and their attempt bundles kept
// outside it.
func frozenDataset(t *testing.T, mutateRow func(i int, row map[string]any), mutateSnapshot func(map[string]any)) frozenFixture {
	t.Helper()
	fx := frozenFixture{dir: filepath.Join(t.TempDir(), "dataset-fixture"), bundles: map[string][]byte{}, worlds: map[string]worldgen.WorldSpec{}}
	if err := os.Mkdir(fx.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var corpus bytes.Buffer
	for i, seed := range []int64{41001, 52001, 41101} {
		regime := "small_sparse"
		if seed == 52001 {
			regime = "medium_mixed"
		}
		w := generateWorld(t, seed, regime, worldgen.LoadProfileHealthyNormal, nil).World
		id := fmt.Sprintf("D6CC1-G%06d-s%d", i, w.Seed)
		bundle := attemptBundle(t, w, 1)
		fx.bundles[id], fx.worlds[id] = bundle, w
		row := map[string]any{"attempt_id": id, "episode_id": fmt.Sprintf("ep-%d", i), "seed": w.Seed, "regime": w.Regime,
			"bundle_sha256": sha(bundle), "bundle_uri": "gs://bucket/attempts/" + id + "/bundle.tar.zst", "source_sha": w.GeneratorSHA}
		if mutateRow != nil {
			mutateRow(i, row)
		}
		line, _ := json.Marshal(row)
		corpus.Write(append(line, '\n'))
	}
	fx.sha = sha(corpus.Bytes())
	snapshot := map[string]any{"dataset_version": "dataset-fixture", "generation_config_version": "v4", "pre_v4_corpus_selection_sha256": fx.sha}
	if mutateSnapshot != nil {
		mutateSnapshot(snapshot)
	}
	snapRaw, _ := json.Marshal(snapshot)
	for name, raw := range map[string][]byte{frozenCorpusFile: corpus.Bytes(), frozenSnapshotFile: snapRaw} {
		if err := os.WriteFile(filepath.Join(fx.dir, name), raw, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(fx.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fx.dir, 0o755) })

	return fx
}

func (fx frozenFixture) resolver(row CorpusWorldRow) (worldgen.WorldSpec, error) {
	return WorldFromAttemptBundle(fx.bundles[row.AttemptID], row.BundleSHA256)
}

// dirState is every file's bytes, mode and mtime in dir.
func dirState(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	info, _ := os.Stat(dir)
	fmt.Fprintf(&b, "dir %v %v\n", info.Mode(), info.ModTime().UnixNano())
	for _, e := range entries {
		fi, _ := e.Info()
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		fmt.Fprintf(&b, "%s %v %v %s\n", e.Name(), fi.Mode(), fi.ModTime().UnixNano(), sha(raw))
	}

	return b.String()
}

// C: a reference set is derived from a frozen corpus read-only, bound to
// the source dataset version, corpus SHA-256, selected world count and
// derivation schema, written to a separate artifact, and loaded back only
// when it is that corpus's set.
func TestReferenceSetDerivesReadOnlyFromAFrozenCorpus(t *testing.T) {
	fx := frozenDataset(t, nil, nil)
	before := dirState(t, fx.dir)

	corpus, err := ReadFrozenCorpus(fx.dir, "dataset-fixture", fx.sha)
	if err != nil {
		t.Fatal(err)
	}
	if len(corpus.Rows) != 3 || corpus.GenerationConfigVersion != "v4" {
		t.Fatalf("corpus %+v", corpus)
	}
	raw, err := DeriveReferenceSet(corpus, fx.resolver)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := DeriveReferenceSet(corpus, fx.resolver)
	if !bytes.Equal(raw, again) {
		t.Fatal("derivation is not deterministic")
	}

	outDir := t.TempDir()
	out := filepath.Join(outDir, "topology-reference-dataset-fixture.json")
	if _, err := WriteReferenceSetFile(filepath.Join(fx.dir, "reference.json"), raw, fx.dir); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("a reference set was written into the frozen dataset: %v", err)
	}
	sum, err := WriteReferenceSetFile(out, raw, fx.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteReferenceSetFile(out, append([]byte(nil), again...), fx.dir); err == nil {
		t.Fatal("an existing reference set was overwritten")
	}
	if info, _ := os.Stat(out); info.Mode().Perm() != 0o444 {
		t.Fatalf("reference set mode %v", info.Mode().Perm())
	}
	if after := dirState(t, fx.dir); after != before {
		t.Fatalf("the frozen dataset changed:\n%s\n%s", before, after)
	}

	set, err := LoadReferenceSet(out, sum)
	if err != nil {
		t.Fatal(err)
	}
	src := set.Source
	if src == nil || src.Derivation != ReferenceDerivationSchema || src.DatasetVersion != "dataset-fixture" ||
		src.CorpusSHA256 != fx.sha || src.SelectedWorldCount != 3 || len(set.Worlds) != 3 {
		t.Fatalf("reference set binding %+v", src)
	}
	for _, cw := range set.Worlds {
		fp, _ := FingerprintTopology(fx.worlds[cw.WorldID])
		if !reflect.DeepEqual(cw.Fingerprint, fp) {
			t.Fatalf("%s: fingerprint is not the sealed world's", cw.WorldID)
		}
	}
	if rec := set.Record(); rec.Source == nil || rec.Source.CorpusSHA256 != fx.sha || rec.Size != 3 {
		t.Fatalf("sidecar record %+v", rec)
	}

	// The campaign context pins both the file and its source corpus.
	ctx := CampaignContext{TopologyReferenceSet: ReferenceSetSelection{Mode: ReferenceSetFile, Path: out, SHA256: sum, SourceCorpusSHA256: fx.sha}}
	if got, err := ctx.LoadReference(); err != nil || got.Source.CorpusSHA256 != fx.sha {
		t.Fatalf("pinned load: %v", err)
	}
	ctx.TopologyReferenceSet.SourceCorpusSHA256 = sha([]byte("another corpus"))
	if _, err := ctx.LoadReference(); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("a set of another corpus was accepted: %v", err)
	}

	// A binding that lies about its world count is refused.
	var file map[string]any
	_ = json.Unmarshal(raw, &file)
	file["source"].(map[string]any)["selected_world_count"] = 4
	lie, _ := json.Marshal(file)
	lp := filepath.Join(t.TempDir(), "lie.json")
	_ = os.WriteFile(lp, lie, 0o444)
	if _, err := LoadReferenceSet(lp, sha(lie)); !errors.Is(err, ErrInvalidReferenceSet) {
		t.Fatalf("a mis-bound reference set was accepted: %v", err)
	}
}

func TestFrozenCorpusIdentityIsEnforced(t *testing.T) {
	fx := frozenDataset(t, nil, nil)
	if _, err := ReadFrozenCorpus(fx.dir, "dataset-fixture", sha([]byte("other"))); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("an unpinned corpus was read: %v", err)
	}
	if _, err := ReadFrozenCorpus(fx.dir, "dataset-v9", fx.sha); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("a corpus of another dataset version was read: %v", err)
	}
	if _, err := ReadFrozenCorpus("relative/dir", "dataset-fixture", fx.sha); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("a relative dataset dir was read: %v", err)
	}

	bound := frozenDataset(t, nil, func(s map[string]any) { s["pre_v4_corpus_selection_sha256"] = sha([]byte("x")) })
	if _, err := ReadFrozenCorpus(bound.dir, "dataset-fixture", bound.sha); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("a snapshot binding another corpus was accepted: %v", err)
	}

	// A row whose sealed world is not the selected one is refused.
	wrong := frozenDataset(t, func(i int, row map[string]any) {
		if i == 1 {
			row["seed"] = int64(1)
		}
	}, nil)
	corpus, err := ReadFrozenCorpus(wrong.dir, "dataset-fixture", wrong.sha)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DeriveReferenceSet(corpus, wrong.resolver); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("a world that is not the selected one was fingerprinted: %v", err)
	}

	// A tampered or ambiguous bundle is refused.
	corpus, _ = ReadFrozenCorpus(fx.dir, "dataset-fixture", fx.sha)
	tampered := func(row CorpusWorldRow) (worldgen.WorldSpec, error) {
		b := append([]byte(nil), fx.bundles[row.AttemptID]...)
		b[len(b)-1] ^= 0xff

		return WorldFromAttemptBundle(b, row.BundleSHA256)
	}
	if _, err := DeriveReferenceSet(corpus, tampered); !errors.Is(err, ErrFrozenCorpus) {
		t.Fatalf("a tampered bundle was accepted: %v", err)
	}
	w := fx.worlds[corpus.Rows[0].AttemptID]
	two := attemptBundle(t, w, 2)
	if _, err := WorldFromAttemptBundle(two, sha(two)); err == nil {
		t.Fatal("a bundle with two world artifacts was accepted")
	}
	one := attemptBundle(t, w, 1)
	got, err := WorldFromAttemptBundle(one, sha(one))
	if err != nil || got.Seed != w.Seed || got.GeneratorSHA != w.GeneratorSHA {
		t.Fatalf("sealed world %v %v", got.Seed, err)
	}
}

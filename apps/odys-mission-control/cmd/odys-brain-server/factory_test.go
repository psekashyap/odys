package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainserve"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var (
	factoryOnce   sync.Once
	factoryBundle string
	factoryErr    error
)

// factoryFixtureBundle is one exported labelled synthetic FACTORY_V2_EPISODE
// bundle per test binary; tests that mutate it work on copies.
func factoryFixtureBundle(t *testing.T) string {
	t.Helper()
	factoryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "odys-factory-fixture-")
		if err != nil {
			factoryErr = err
			return
		}
		src := testkit.WriteFactoryFixture(t, filepath.Join(dir, "src"), testkit.FactoryPlant{})
		factoryBundle = filepath.Join(dir, "bundle")
		_, factoryErr = export.RunFactoryEpisode(export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack,
			EpisodeID: src.EpisodeID, Out: factoryBundle, AllowSynthetic: true, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")})
	})
	if factoryErr != nil {
		t.Fatal(factoryErr)
	}

	return factoryBundle
}

// TestFactoryEpisodeCanaryLeakCrawl (Phase H test 2): every Brain route of a
// FACTORY_V2_EPISODE bundle, the bundle-bound brain/odys/** record routes
// and their detail routes included, carries zero evaluator canaries in any
// spelling (raw, lowercase, base64, base64url, hex, URL-encoded) and the
// family code nowhere as a whole token. The positive control is that the
// evaluator partition holds every canary.
func TestFactoryEpisodeCanaryLeakCrawl(t *testing.T) {
	dir := factoryFixtureBundle(t)
	p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: dir, AllowSynthetic: true})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer p.Store.Close()
	if p.ODYS == nil || p.ODYS.Refused() != 0 {
		t.Fatalf("bundle-bound ODYS records not attached: %v", p.ODYS)
	}
	corpus, n := testkit.CrawlBrain(t, p.Handler(httpx.DefaultLimits, testkit.Hosts), "")
	for _, want := range []string{"dec-test-rev2", "seq-test-rev2", `"state":"SYNTHETIC"`, odysrec.LabelSynthetic} {
		if !bytes.Contains(corpus, []byte(want)) {
			t.Errorf("crawl lacks %q: the ODYS routes were not served from the bundle", want)
		}
	}
	if bytes.Contains(corpus, []byte(odysrec.LabelFreshLive)) || bytes.Contains(corpus, []byte(`"data_state":"REPLAY"`)) {
		t.Error("a synthetic bundle's records or view were labelled REPLAY")
	}
	if hits := testkit.ScanLeaks(corpus, testkit.FactoryCanaries()); len(hits) > 0 {
		t.Fatalf("evaluator canaries reached the Brain plane (%d requests): %v", n, hits)
	}
	if hits := factoryeval.ScanShort(corpus, []string{testkit.FactoryCanaryFamily}, true); len(hits) > 0 {
		t.Fatalf("the family code reached the Brain plane: %v", hits)
	}
	t.Logf("%d Brain requests, %d bytes, 0 canaries", n, len(corpus))
	// positive control
	var ev bytes.Buffer
	_ = filepath.WalkDir(filepath.Join(dir, "evaluator"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			ev.Write(b)
		}
		return nil
	})
	for _, c := range testkit.FactoryCanaries() {
		if len(testkit.ScanLeaks(ev.Bytes(), []string{c})) != 1 {
			t.Errorf("sentinel: %s is not in the evaluator partition", c)
		}
	}
}

// TestFactoryEpisodeRecordFlagsRefused: a bundle that binds its own records
// refuses the --odys-records flags (the records of a release are the
// bundle's; the flags stay refused in release mode).
func TestFactoryEpisodeRecordFlagsRefused(t *testing.T) {
	dir := factoryFixtureBundle(t)
	err := run([]string{"--bundle", dir, "--allow-synthetic", "--addr", "127.0.0.1:0", "--odys-records", t.TempDir()}, os.Stderr)
	if err == nil || !strings.Contains(err.Error(), "binds its own ODYS records") {
		t.Fatalf("got %v", err)
	}
	if _, err := (&odysrec.Flags{Records: t.TempDir()}).Load(true, false); err != odysrec.ErrReleaseMode {
		t.Fatalf("release mode: %v", err)
	}
}

func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "b")
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}

	return dst
}

func resealPartition(t *testing.T, dir, part string) {
	t.Helper()
	root := filepath.Join(dir, part)
	sums, err := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		_, name, _ := strings.Cut(line, "  ")
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		out.WriteString(bundle.SHA256Hex(b) + "  " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(root, "SHA256SUMS"), []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestFactoryEpisodeTamperRefused (Phase H test 6, offline part): changing
// any byte of a brain/odys/**, evaluator/odys/** or evaluator/factory/**
// member stops the server before anything is served: the partition seal
// refuses it; re-sealing the partition changes its digest, which BUNDLE.json
// binds; rewriting BUNDLE.json changes the bundle id, which the release
// binds (release.VerifiedRelease.BindBundle compares exactly that id).
func TestFactoryEpisodeTamperRefused(t *testing.T) {
	dir := factoryFixtureBundle(t)
	_, origID, err := bundle.ReadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	var members []string
	for _, part := range []string{"brain/odys", "evaluator/odys", "evaluator/factory"} {
		_ = filepath.WalkDir(filepath.Join(dir, part), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(dir, p)
				members = append(members, filepath.ToSlash(rel))
			}
			return nil
		})
	}
	if len(members) < 10 {
		t.Fatalf("only %d members", len(members))
	}
	open := func(d string) error {
		if p, err := brainserve.Prepare(context.Background(), brainserve.Config{BundleDir: d, AllowSynthetic: true}); err != nil {
			return err
		} else {
			p.Store.Close()
		}
		store, err := brainplane.Open(d, true)
		if err != nil {
			return err
		}
		set, err := odysrec.Attach(store, d, true)
		store.Close()
		if err != nil {
			return err
		}
		_, err = evalplane.Open(evalplane.Options{BundleDir: d, AllowSynthetic: true, ODYS: set})

		return err
	}
	if err := open(dir); err != nil {
		t.Fatalf("untampered bundle refused: %v", err)
	}
	for _, m := range members {
		d := copyTree(t, dir)
		p := filepath.Join(d, filepath.FromSlash(m))
		b, _ := os.ReadFile(p)
		b = append(b, ' ')
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := open(d); err == nil {
			t.Errorf("%s: a tampered member was served", m)
		}
		part := strings.SplitN(m, "/", 2)[0]
		resealPartition(t, d, part)
		if err := open(d); err == nil {
			t.Errorf("%s: a re-sealed partition was served under the old BUNDLE.json", m)
		}
		raw, _ := os.ReadFile(filepath.Join(d, "BUNDLE.json"))
		var desc map[string]any
		_ = json.Unmarshal(raw, &desc)
		sums, _ := os.ReadFile(filepath.Join(d, part, "SHA256SUMS"))
		desc["partitions"].(map[string]any)[part] = bundle.SHA256Hex(sums)
		nb, _ := json.MarshalIndent(desc, "", " ")
		_ = os.WriteFile(filepath.Join(d, "BUNDLE.json"), append(nb, '\n'), 0o644)
		if _, id, err := bundle.ReadDescriptor(d); err == nil && id == origID {
			t.Errorf("%s: a rewritten descriptor kept the released bundle id", m)
		}
	}
	t.Logf("%d members tampered, each refused at start; every re-sealed variant has a new bundle id", len(members))
}

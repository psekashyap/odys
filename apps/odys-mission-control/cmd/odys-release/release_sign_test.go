package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestReleaseSignRefusesBindingWithForeignFacts: `release sign` re-reads
// the sealed bundle's records and refuses a binding that is correctly
// formed and names this release and deployment but states facts that are
// not the bundle's: a release never commits to a binding the tool has not
// matched against the records itself. A disposable TEST fixture and TEST
// key only; everything is written to private temporary directories.
func TestReleaseSignRefusesBindingWithForeignFacts(t *testing.T) {
	fx := testkit.SealedFixture(t, filepath.Join(t.TempDir(), "sealed"))
	d := privateDir(t)
	anchor := filepath.Join(d, "anchor.json")
	if err := os.WriteFile(anchor, fx.AnchorBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(t.TempDir(), "web")
	for rel, body := range map[string]string{"index.html": "<!doctype html><title>odys</title>", "assets/app-1.js": "console.log('release')"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(web, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(web, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	kp := filepath.Join(d, "ra.json")
	runOK(t, "release-keygen", "--operator", "odys-test-ra", "--not-before", ts(now.Add(-24*time.Hour)), "--not-after", ts(now.Add(90*24*time.Hour)),
		"--key-out", kp, "--entry-out", filepath.Join(d, "ra.entry.json"))
	const deploy, relID = "odys-test-deploy-cp7", "rel-test-0001"
	f := fx.Facts
	valid := evalbind.Binding{Schema: evalbind.Schema, ReleaseID: relID, DeploymentID: deploy, Nonce: strings.Repeat("0a", 32),
		CaseID: f.CaseID, EpisodeIDs: append([]string(nil), f.EpisodeIDs...), ProvenanceSHA256: f.ProvenanceSHA256,
		ApprovalSHA256: f.ApprovalSHA256, ApprovalID: f.ApprovalID, ApprovalKeyID: f.ApprovalKeyID,
		ApprovalAnchorSHA256: f.ApprovalAnchorSHA256, ClassificationSHA256: f.ClassificationSHA256, Oracle: f.Oracle}
	write := func(name string, b evalbind.Binding) string {
		t.Helper()
		raw, err := release.Canonical(b)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}

		return p
	}
	sign := func(binding, out string) error {
		var o, e bytes.Buffer

		return run([]string{"release", "sign", "--key", kp, "--deployment-id", deploy, "--release-id", relID, "--sequence", "7",
			"--bundle", fx.Dir, "--web-dir", web, "--brain-origin", "https://brain.odys.test:8443", "--evaluator-origin", "https://eval.odys.test:8443",
			"--binding", binding, "--anchor", anchor, "--environment", "TEST", "--issued-at", ts(now.Add(-time.Hour)), "--not-before", ts(now.Add(-time.Hour)),
			"--expires-at", ts(now.Add(7 * 24 * time.Hour)), "--out", out}, &o, &e)
	}
	// control: the binding stating the bundle's own facts signs (origins with an explicit port are canonical)
	if err := sign(write("valid.eval.json", valid), filepath.Join(d, "rel.json")); err != nil {
		t.Fatalf("the binding of the bundle's own facts was refused: %v", err)
	}
	otherEpisode := func(ids []string) []string {
		out := append([]string(nil), ids...)
		out[0] = "ep-" + strings.Repeat("f", 20)
		sort.Strings(out)

		return out
	}
	for name, mutate := range map[string]func(b *evalbind.Binding){
		"case_id":               func(b *evalbind.Binding) { b.CaseID = "other-case-01" },
		"episode_ids":           func(b *evalbind.Binding) { b.EpisodeIDs = otherEpisode(b.EpisodeIDs) },
		"provenance_sha256":     func(b *evalbind.Binding) { b.ProvenanceSHA256 = strings.Repeat("ab", 32) },
		"approval_sha256":       func(b *evalbind.Binding) { b.ApprovalSHA256 = strings.Repeat("bc", 32) },
		"classification_sha256": func(b *evalbind.Binding) { b.ClassificationSHA256 = strings.Repeat("cd", 32) },
		"oracle.arena_revision": func(b *evalbind.Binding) { b.Oracle.ArenaRevision = strings.Repeat("ef", 20) },
	} {
		b := valid
		b.EpisodeIDs = append([]string(nil), valid.EpisodeIDs...)
		mutate(&b)
		out := filepath.Join(d, "refused-"+name+".json")
		err := sign(write("foreign-"+name+".eval.json", b), out)
		if err == nil || !strings.Contains(err.Error(), "the binding does not match the bundle's records") {
			t.Fatalf("%s: %v, want the facts refusal", name, err)
		}
		if release.CodeOf(err) != release.CodeBinding {
			t.Errorf("%s: code %q, want %q", name, release.CodeOf(err), release.CodeBinding)
		}
		if _, serr := os.Lstat(out); serr == nil {
			t.Fatalf("%s: a refused release left --out", name)
		}
	}
}

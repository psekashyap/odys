package campaignrun

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/dataset"
)

func hexsum(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// writeArchive builds a real arena.episode.archive.v1-shaped episode
// directory (archive.tar.zst, archive.sha256, COMPLETE, envelope).
func writeArchive(t *testing.T, mutate func(entries map[string][]byte, manifest *[]byte)) (string, dataset.Manifest) {
	t.Helper()
	const ep = "ep-0123456789abcdef0123"
	runDir := t.TempDir()
	entries := map[string][]byte{"brain/brainview.json": []byte(`{"view":1}`), "evaluator/outcome.json": []byte(`{"validity":"VALID"}`)}
	type entry struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	var list []entry
	for _, p := range []string{"brain/brainview.json", "evaluator/outcome.json"} {
		list = append(list, entry{p, int64(len(entries[p])), hexsum(entries[p])})
	}
	man, _ := json.Marshal(map[string]any{"episode_id": ep, "truth_seal": "sha256:" + strings.Repeat("7", 64), "entries": list})
	if mutate != nil {
		mutate(entries, &man)
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for _, name := range []string{"brain/brainview.json", "evaluator/outcome.json", "manifest.json"} {
		body := entries[name]
		if name == "manifest.json" {
			body = man
		}
		if body == nil {
			continue
		}
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o444, Size: int64(len(body))})
		_, _ = tw.Write(body)
	}
	_ = tw.Close()
	var zbuf bytes.Buffer
	zw, _ := zstd.NewWriter(&zbuf)
	_, _ = zw.Write(tarBuf.Bytes())
	_ = zw.Close()
	archive := zbuf.Bytes()
	sum := hexsum(archive)
	dir := filepath.Join(runDir, "archive", "episodes", ep)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.MkdirAll(filepath.Join(runDir, "archive", "envelopes"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "archive.tar.zst"), archive, 0o444)
	_ = os.WriteFile(filepath.Join(dir, "archive.sha256"), []byte(sum+"  archive.tar.zst\n"), 0o444)
	complete, _ := json.Marshal(map[string]any{"episode_id": ep, "archive_sha256": sum, "archive_size": len(archive)})
	_ = os.WriteFile(filepath.Join(dir, "COMPLETE"), complete, 0o444)
	env, _ := json.Marshal(map[string]any{"episode_id": ep, "state": "COMPLETE", "cleanup": "CLEAN", "archive_sha256": sum,
		"history": []string{"ARCHIVED", "DESTROYING", "DESTROYED", "COMPLETE"}})
	_ = os.WriteFile(filepath.Join(runDir, "archive", "envelopes", ep+".json"), env, 0o444)
	m := dataset.Manifest{EpisodeID: ep, ArchiveSHA256: sum, ArchiveComplete: true, TruthSeal: "sha256:" + strings.Repeat("7", 64),
		BrainViewSHA256: hexsum(entries["brain/brainview.json"]), CleanupState: "COMPLETE"}

	return runDir, m
}

func TestRealArchiveVerifier(t *testing.T) {
	run, m := writeArchive(t, nil)
	ev := FileEvidence{}.Archive(run, m.EpisodeID, &m)
	if s := EvaluateArchive(1, ev); len(s) != 0 || !ev.Readable || ev.Members != 3 || ev.InternalEntries != 2 {
		t.Fatalf("valid archive: %v %+v", s, ev)
	}
	if s := EvaluateCleanup(1, ev, m.CleanupState); len(s) != 0 {
		t.Fatalf("clean cleanup: %v", s)
	}
	// An entry whose bytes disagree with the internal manifest: H12.
	bad, bm := writeArchive(t, func(e map[string][]byte, _ *[]byte) { e["evaluator/outcome.json"] = []byte(`{"validity":"INVALID"}`) })
	if s := EvaluateArchive(1, FileEvidence{}.Archive(bad, bm.EpisodeID, &bm)); len(s) == 0 || s[0].Rule != H12 {
		t.Fatalf("entry mismatch: %v", s)
	}
	// Truncated archive: unreadable (H11).
	tr, tm := writeArchive(t, nil)
	p := filepath.Join(tr, "archive", "episodes", tm.EpisodeID, "archive.tar.zst")
	raw, _ := os.ReadFile(p)
	_ = os.Chmod(p, 0o600)
	_ = os.WriteFile(p, raw[:len(raw)/2], 0o600)
	if s := EvaluateArchive(1, FileEvidence{}.Archive(tr, tm.EpisodeID, &tm)); len(s) == 0 || s[0].Rule != H11 {
		t.Fatalf("truncated archive: %v", s)
	}
	// One flipped byte, archive still a valid stream? It fails either the
	// stream or the checksum chain -- never passes.
	fl, fm := writeArchive(t, nil)
	p = filepath.Join(fl, "archive", "episodes", fm.EpisodeID, "archive.tar.zst")
	raw, _ = os.ReadFile(p)
	raw[len(raw)-5] ^= 0xff
	_ = os.Chmod(p, 0o600)
	_ = os.WriteFile(p, raw, 0o600)
	if s := EvaluateArchive(1, FileEvidence{}.Archive(fl, fm.EpisodeID, &fm)); len(s) == 0 || (s[0].Rule != H11 && s[0].Rule != H12) {
		t.Fatalf("flipped byte: %v", s)
	}
	// Missing COMPLETE marker: incomplete (H10).
	mc, mm := writeArchive(t, nil)
	_ = os.Remove(filepath.Join(mc, "archive", "episodes", mm.EpisodeID, "COMPLETE"))
	if s := EvaluateArchive(1, FileEvidence{}.Archive(mc, mm.EpisodeID, &mm)); len(s) == 0 || s[0].Rule != H10 {
		t.Fatalf("missing COMPLETE: %v", s)
	}
	// A manifest pointing at another archive: H12.
	other := m
	other.ArchiveSHA256 = strings.Repeat("0", 64)
	if s := EvaluateArchive(1, FileEvidence{}.Archive(run, m.EpisodeID, &other)); len(s) == 0 || s[0].Rule != H12 {
		t.Fatalf("manifest linkage: %v", s)
	}
}

// TestControllerHasNoRemediationPath proves by source inspection that the
// campaign controller never writes a sysctl, never runs sysctl and never
// mutates a cluster object: /proc/sys is only ever read, and the only
// kubectl verbs are get.
func TestControllerHasNoRemediationPath(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	writeProcSys := regexp.MustCompile(`(WriteFile|OpenFile|Create)\([^)]*/proc/sys`)
	kubectlVerb := regexp.MustCompile(`kc\.Run\(ctx, "([a-z-]+)"`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, _ := os.ReadFile(f)
		src := string(raw)
		if strings.Contains(src, `"sysctl"`) || strings.Contains(src, "sysctl -w") || writeProcSys.MatchString(src) {
			t.Fatalf("%s contains a sysctl write path", f)
		}
		for _, m := range kubectlVerb.FindAllStringSubmatch(src, -1) {
			if m[1] != "get" {
				t.Fatalf("%s runs kubectl %s", f, m[1])
			}
		}
		for _, verb := range []string{`"apply"`, `"delete"`, `"create"`, `"patch"`, `"scale"`, `"label"`, `"annotate"`} {
			if strings.Contains(src, verb) && strings.Contains(src, "kubectl") {
				t.Fatalf("%s mentions kubectl with %s", f, verb)
			}
		}
	}
}

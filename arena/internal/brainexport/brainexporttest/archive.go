// Package brainexporttest writes finalized episode-archive fixtures in the
// episodestore on-disk format (COMPLETE marker, archive.sha256, a zstd tar
// whose manifest classes brain/brainview.json BRAIN and everything else
// EVALUATOR). It is test support only; nothing in production imports it.
package brainexporttest

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// View builds a valid canonical BrainView over [start, start+window) with
// a few metric series sampled every 15 s, plus extra raw series.
func View(start time.Time, window time.Duration, extra ...brainview.RawSeries) ([]byte, error) {
	end := start.Add(window)
	series := []brainview.RawSeries{}
	for _, svc := range []string{"svc-000", "svc-001", "svc-002"} {
		s := brainview.RawSeries{Labels: map[string]string{"__name__": "http_requests_total", "service": svc, "endpoint": "/work", "status": "200"}}
		for i := 0; !start.Add(time.Duration(i) * 15 * time.Second).After(end); i++ {
			s.Samples = append(s.Samples, brainview.RawSample{At: start.Add(time.Duration(i) * 15 * time.Second), Value: fmt.Sprint(10 * i)})
		}
		series = append(series, s)
	}
	series = append(series, extra...)
	in := brainview.Input{
		Window:     brainview.Window{Start: start, End: end},
		Metrics:    brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: series},
		Logs:       brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Traces:     brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Kubernetes: brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
	}
	v, err := brainview.Build(in)
	if err != nil {
		return nil, err
	}

	return brainview.Marshal(v)
}

func sha(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// Write writes a finalized archive of episodeID under archiveRoot holding
// the brain view and the given evaluator members (path -> bytes).
// brainClass overrides the brain entry's class (default BRAIN).
func Write(archiveRoot, episodeID string, brain []byte, evaluator map[string][]byte, brainClass string) error {
	if brainClass == "" {
		brainClass = "BRAIN"
	}
	members := map[string][]byte{"brain/brainview.json": brain}
	for k, v := range evaluator {
		members[k] = v
	}
	type entry struct {
		Path   string `json:"path"`
		Class  string `json:"class"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	var entries []entry
	for p, b := range members {
		c := "EVALUATOR"
		if p == "brain/brainview.json" {
			c = brainClass
		}
		entries = append(entries, entry{p, c, int64(len(b)), sha(b)})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	man, _ := json.Marshal(map[string]any{"schema_version": "arena.episode.archive.v1", "episode_id": episodeID, "truth_seal": "sha256:" + sha([]byte(episodeID)), "entries": entries})
	members["manifest.json"] = man
	names := make([]string, 0, len(members))
	for k := range members {
		names = append(names, k)
	}
	sort.Strings(names)
	var tbuf bytes.Buffer
	tw := tar.NewWriter(&tbuf)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o444, Size: int64(len(members[n])), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write(members[n]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	arch := enc.EncodeAll(tbuf.Bytes(), nil)
	_ = enc.Close()
	dir := filepath.Join(archiveRoot, "episodes", episodeID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	marker, _ := json.Marshal(map[string]any{"schema_version": "arena.episode.complete.v1", "episode_id": episodeID, "archive_schema": "arena.episode.archive.v1",
		"archive_sha256": sha(arch), "archive_size": len(arch)})
	for name, b := range map[string][]byte{"archive.tar.zst": arch, "archive.sha256": []byte(sha(arch) + "  archive.tar.zst\n"), "COMPLETE": marker} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o400); err != nil {
			return err
		}
	}

	return nil
}

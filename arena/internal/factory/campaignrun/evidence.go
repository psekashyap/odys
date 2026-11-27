package campaignrun

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
)

// ArchiveEvidence is everything the archive gate reads about one episode.
type ArchiveEvidence struct {
	EpisodeID               string   `json:"episode_id"`
	Present                 bool     `json:"present"`
	SHA256                  string   `json:"sha256"`
	Size                    int64    `json:"size"`
	SHAFile                 string   `json:"archive_sha256_file"`
	CompleteMarker          bool     `json:"complete_marker"`
	CompleteSHA256          string   `json:"complete_sha256"`
	CompleteSize            int64    `json:"complete_size"`
	CompleteEpisode         string   `json:"complete_episode"`
	EnvelopeState           string   `json:"envelope_state"`
	EnvelopeCleanup         string   `json:"envelope_cleanup"`
	EnvelopeHistory         []string `json:"envelope_history"`
	EnvelopeSHA256          string   `json:"envelope_sha256"`
	ManifestArchiveSHA256   string   `json:"manifest_archive_sha256"`
	ManifestArchiveComplete bool     `json:"manifest_archive_complete"`
	ManifestTruthSeal       string   `json:"manifest_truth_seal"`
	ManifestBrainViewSHA256 string   `json:"manifest_brainview_sha256"`
	Readable                bool     `json:"readable"`
	ReadError               string   `json:"read_error,omitempty"`
	Members                 int      `json:"members"`
	InternalEntries         int      `json:"internal_entries"`
	EntryMismatches         []string `json:"entry_mismatches"`
	InternalTruthSeal       string   `json:"internal_truth_seal"`
	InternalBrainViewSHA256 string   `json:"internal_brainview_sha256"`
}

// EvaluateArchive applies H10 (incomplete), H11 (unreadable) and H12
// (checksum or linkage mismatch).
func EvaluateArchive(g int64, ev ArchiveEvidence) []Stop {
	var stops []Stop
	add := func(id RuleID, format string, args ...any) {
		stops = append(stops, NewStop(id, g, "ARCHIVE", format, args...))
	}
	if !ev.Present || !ev.CompleteMarker || ev.EnvelopeState != "COMPLETE" || !ev.ManifestArchiveComplete {
		add(H10, "present=%t COMPLETE=%t envelope=%q manifest archive_complete=%t", ev.Present, ev.CompleteMarker, ev.EnvelopeState, ev.ManifestArchiveComplete)

		return stops
	}
	if !ev.Readable {
		add(H11, "archive unreadable: %s", ev.ReadError)

		return stops
	}
	shas := map[string]string{"recomputed": ev.SHA256, "archive.sha256": ev.SHAFile, "COMPLETE": ev.CompleteSHA256,
		"envelope": ev.EnvelopeSHA256, "manifest": ev.ManifestArchiveSHA256}
	for src, v := range shas {
		if v != ev.SHA256 || v == "" {
			add(H12, "archive sha256 from %s is %q, recomputed %q", src, v, ev.SHA256)
		}
	}
	if ev.CompleteSize != ev.Size || ev.CompleteEpisode != ev.EpisodeID {
		add(H12, "COMPLETE marker size %d episode %q; archive size %d episode %q", ev.CompleteSize, ev.CompleteEpisode, ev.Size, ev.EpisodeID)
	}
	if len(ev.EntryMismatches) > 0 || ev.Members != ev.InternalEntries+1 || ev.InternalEntries == 0 {
		add(H12, "internal entries %d, members %d, mismatches %v", ev.InternalEntries, ev.Members, ev.EntryMismatches)
	}
	if ev.InternalTruthSeal != ev.ManifestTruthSeal || ev.InternalBrainViewSHA256 != ev.ManifestBrainViewSHA256 {
		add(H12, "truth seal %s/%s or brainview %s/%s disagree between archive and manifest",
			ev.InternalTruthSeal, ev.ManifestTruthSeal, ev.InternalBrainViewSHA256, ev.ManifestBrainViewSHA256)
	}
	sortStops(stops)

	return stops
}

// EvaluateCleanup applies H08 (cleanup not clean) to the episode's own
// records; the namespace leak (H09) is the observation loop's.
func EvaluateCleanup(g int64, ev ArchiveEvidence, manifestCleanup string) []Stop {
	h := ev.EnvelopeHistory
	clean := ev.EnvelopeCleanup == "CLEAN" && manifestCleanup == "COMPLETE" && len(h) >= 2 &&
		h[len(h)-2] == "DESTROYED" && h[len(h)-1] == "COMPLETE"
	if !clean {
		return []Stop{NewStop(H08, g, "CLEANUP", "envelope cleanup %q history %v, manifest cleanup_state %q", ev.EnvelopeCleanup, h, manifestCleanup)}
	}

	return nil
}

func sortStops(s []Stop) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].Detail < s[j-1].Detail; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// FileEvidence reads a finished episode's evidence from its run directory,
// read-only. It is the production Evidence implementation.
type FileEvidence struct{}

func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}

	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Archive reads and fully verifies the episode archive under runDir.
func (FileEvidence) Archive(runDir, episodeID string, m *dataset.Manifest) ArchiveEvidence {
	ev := ArchiveEvidence{EpisodeID: episodeID, EntryMismatches: []string{}}
	if m != nil {
		ev.ManifestArchiveSHA256, ev.ManifestArchiveComplete = m.ArchiveSHA256, m.ArchiveComplete
		ev.ManifestTruthSeal, ev.ManifestBrainViewSHA256 = m.TruthSeal, m.BrainViewSHA256
	}
	dir := filepath.Join(runDir, "archive", "episodes", episodeID)
	archive := filepath.Join(dir, "archive.tar.zst")
	sum, size, err := sha256File(archive)
	if err != nil {
		ev.ReadError = err.Error()

		return ev
	}
	ev.Present, ev.SHA256, ev.Size = true, sum, size
	if raw, err := os.ReadFile(filepath.Join(dir, "archive.sha256")); err == nil {
		if f := strings.Fields(string(raw)); len(f) >= 1 {
			ev.SHAFile = f[0]
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "COMPLETE")); err == nil {
		var c struct {
			EpisodeID     string `json:"episode_id"`
			ArchiveSHA256 string `json:"archive_sha256"`
			ArchiveSize   int64  `json:"archive_size"`
		}
		if json.Unmarshal(raw, &c) == nil {
			ev.CompleteMarker, ev.CompleteSHA256, ev.CompleteSize, ev.CompleteEpisode = true, c.ArchiveSHA256, c.ArchiveSize, c.EpisodeID
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, "archive", "envelopes", episodeID+".json")); err == nil {
		var e struct {
			State         string   `json:"state"`
			Cleanup       string   `json:"cleanup"`
			History       []string `json:"history"`
			ArchiveSHA256 string   `json:"archive_sha256"`
		}
		if json.Unmarshal(raw, &e) == nil {
			ev.EnvelopeState, ev.EnvelopeCleanup, ev.EnvelopeHistory, ev.EnvelopeSHA256 = e.State, e.Cleanup, e.History, e.ArchiveSHA256
		}
	}
	if err := readArchiveMembers(archive, &ev); err != nil {
		ev.Readable, ev.ReadError = false, err.Error()

		return ev
	}
	ev.Readable = true

	return ev
}

type archiveEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func readArchiveMembers(path string, ev *ArchiveEvidence) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	got := map[string]archiveEntry{}
	var manifestRaw []byte
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("tar: %w", err)
		}
		ev.Members++
		if hdr.Name == "manifest.json" {
			if manifestRaw, err = io.ReadAll(io.LimitReader(tr, 16<<20)); err != nil {
				return err
			}

			continue
		}
		h := sha256.New()
		n, err := io.Copy(h, tr)
		if err != nil {
			return fmt.Errorf("member %s: %w", hdr.Name, err)
		}
		got[hdr.Name] = archiveEntry{Path: hdr.Name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	}
	if manifestRaw == nil {
		return errors.New("archive has no manifest.json")
	}
	var man struct {
		EpisodeID string         `json:"episode_id"`
		TruthSeal string         `json:"truth_seal"`
		Entries   []archiveEntry `json:"entries"`
	}
	if err := json.Unmarshal(manifestRaw, &man); err != nil {
		return fmt.Errorf("archive manifest: %w", err)
	}
	ev.InternalEntries, ev.InternalTruthSeal = len(man.Entries), man.TruthSeal
	if man.EpisodeID != ev.EpisodeID {
		ev.EntryMismatches = append(ev.EntryMismatches, "manifest.json episode "+man.EpisodeID)
	}
	for _, e := range man.Entries {
		g, ok := got[e.Path]
		if !ok || g.Size != e.Size || g.SHA256 != e.SHA256 {
			ev.EntryMismatches = append(ev.EntryMismatches, e.Path+" size/sha "+strconv.FormatInt(g.Size, 10)+"/"+g.SHA256)
		}
		if e.Path == "brain/brainview.json" {
			ev.InternalBrainViewSHA256 = e.SHA256
		}
	}

	return nil
}

// Manifest reads and validates the dataset manifest and returns its
// SHA-256 (the authority every later check compares against).
func (FileEvidence) Manifest(runDir, episodeID string) (dataset.Manifest, string, error) {
	path := filepath.Join(runDir, "dataset", episodeID+".json")
	m, err := dataset.Read(path)
	if err != nil {
		return dataset.Manifest{}, "", err
	}
	sum, _, err := sha256File(path)

	return m, sum, err
}

// Sidecar reads the episode's DQ sidecar strictly and returns its SHA-256.
func (FileEvidence) Sidecar(sidecarRoot, episodeID string) (factory.DQSidecar, string, error) {
	s, err := factory.ReadDQSidecar(sidecarRoot, episodeID)
	if err != nil {
		return factory.DQSidecar{}, "", err
	}
	sum, _, err := sha256File(filepath.Join(sidecarRoot, "factory-v4-dq", episodeID+".json"))

	return s, sum, err
}

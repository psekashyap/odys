package factory

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/psekashyap/odys/arena/internal/safefs"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ReferenceDerivationSchema names the derivation of a topology reference
// set from a frozen dataset's selected corpus.
const ReferenceDerivationSchema = "arena.factory.reference-from-corpus.v1"

// Frozen dataset files the derivation reads (read-only).
const (
	frozenCorpusFile   = "corpus-selection.jsonl"
	frozenSnapshotFile = "snapshot.json"
)

// ErrFrozenCorpus reports a frozen corpus that does not match its pinned
// identity or cannot be read.
var ErrFrozenCorpus = errors.New("factory: frozen corpus")

// ReferenceSetSource binds a derived reference set to the frozen corpus it
// was derived from.
type ReferenceSetSource struct {
	Derivation         string `json:"derivation"`
	DatasetVersion     string `json:"source_dataset_version"`
	CorpusSHA256       string `json:"source_corpus_sha256"`
	SelectedWorldCount int    `json:"selected_world_count"`
}

func (s ReferenceSetSource) validate(worlds int) error {
	if s.Derivation != ReferenceDerivationSchema || s.DatasetVersion == "" ||
		!sha256Pattern.MatchString(s.CorpusSHA256) || s.SelectedWorldCount != worlds {
		return fmt.Errorf("%w: source binding %+v does not describe %d worlds", ErrInvalidReferenceSet, s, worlds)
	}

	return nil
}

// CorpusWorldRow is one selected episode of a frozen corpus.
type CorpusWorldRow struct {
	AttemptID    string `json:"attempt_id"`
	EpisodeID    string `json:"episode_id"`
	Seed         int64  `json:"seed"`
	Regime       string `json:"regime"`
	BundleSHA256 string `json:"bundle_sha256"`
	BundleURI    string `json:"bundle_uri"`
	SourceSHA    string `json:"source_sha"`
}

// FrozenCorpus is a frozen dataset's selected corpus, read and verified
// against its pinned identity.
type FrozenCorpus struct {
	DatasetVersion          string
	CorpusSHA256            string
	GenerationConfigVersion string
	Rows                    []CorpusWorldRow
}

// ReadFrozenCorpus reads a frozen dataset's corpus selection read-only and
// refuses it unless its bytes have the pinned SHA-256 and its snapshot names
// the expected dataset version and the same corpus digest. Nothing in the
// dataset directory is written, renamed or re-encoded.
func ReadFrozenCorpus(datasetDir, wantVersion, wantSHA256 string) (FrozenCorpus, error) {
	bad := func(format string, args ...any) (FrozenCorpus, error) {
		return FrozenCorpus{}, fmt.Errorf("%w: %s", ErrFrozenCorpus, fmt.Sprintf(format, args...))
	}
	if !filepath.IsAbs(datasetDir) || filepath.Clean(datasetDir) != datasetDir {
		return bad("dataset directory %q must be absolute and clean", datasetDir)
	}
	if wantVersion == "" || !sha256Pattern.MatchString(wantSHA256) {
		return bad("a frozen corpus needs its dataset version and pinned corpus SHA-256")
	}
	raw, err := readOnly(filepath.Join(datasetDir, frozenCorpusFile))
	if err != nil {
		return bad("%v", err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		return bad("corpus sha256 %s, pinned %s", got, wantSHA256)
	}

	snapshotRaw, err := readOnly(filepath.Join(datasetDir, frozenSnapshotFile))
	if err != nil {
		return bad("%v", err)
	}
	var snapshot struct {
		DatasetVersion          string `json:"dataset_version"`
		GenerationConfigVersion string `json:"generation_config_version"`
		PreV4CorpusSHA256       string `json:"pre_v4_corpus_selection_sha256"`
	}
	if err := json.Unmarshal(snapshotRaw, &snapshot); err != nil {
		return bad("snapshot: %v", err)
	}
	if snapshot.DatasetVersion != wantVersion {
		return bad("snapshot dataset_version %q, want %q", snapshot.DatasetVersion, wantVersion)
	}
	if snapshot.PreV4CorpusSHA256 != "" && snapshot.PreV4CorpusSHA256 != wantSHA256 {
		return bad("snapshot binds corpus %s, pinned %s", snapshot.PreV4CorpusSHA256, wantSHA256)
	}

	out := FrozenCorpus{DatasetVersion: wantVersion, CorpusSHA256: wantSHA256, GenerationConfigVersion: snapshot.GenerationConfigVersion}
	seen := map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var row CorpusWorldRow
		if err := json.Unmarshal(line, &row); err != nil {
			return bad("corpus row %d: %v", len(out.Rows)+1, err)
		}
		if !dqEpisodeIDPattern.MatchString(row.AttemptID) || row.Regime == "" || !sha256Pattern.MatchString(row.BundleSHA256) || seen[row.AttemptID] {
			return bad("corpus row %d is incomplete or duplicated (%q)", len(out.Rows)+1, row.AttemptID)
		}
		seen[row.AttemptID] = true
		out.Rows = append(out.Rows, row)
	}
	if err := scanner.Err(); err != nil {
		return bad("%v", err)
	}
	if len(out.Rows) == 0 {
		return bad("corpus selects no world")
	}

	return out, nil
}

// DeriveReferenceSet fingerprints every selected world of the corpus and
// encodes the reference set bound to the corpus. world resolves one row to
// its sealed world spec (WorldFromAttemptBundle over the row's verified
// bundle); a world whose identity is not the row's is refused.
func DeriveReferenceSet(c FrozenCorpus, world func(CorpusWorldRow) (worldgen.WorldSpec, error)) ([]byte, error) {
	worlds := make(map[string]worldgen.WorldSpec, len(c.Rows))
	for _, row := range c.Rows {
		w, err := world(row)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrFrozenCorpus, row.AttemptID, err)
		}
		if w.Seed != row.Seed || w.Regime != row.Regime ||
			(c.GenerationConfigVersion != "" && w.GenerationConfigVersion != c.GenerationConfigVersion) {
			return nil, fmt.Errorf("%w: %s: sealed world %d/%s/%s is not the selected %d/%s/%s",
				ErrFrozenCorpus, row.AttemptID, w.Seed, w.Regime, w.GenerationConfigVersion, row.Seed, row.Regime, c.GenerationConfigVersion)
		}
		worlds[row.AttemptID] = w
	}

	return encodeReferenceSet(worlds, &ReferenceSetSource{
		Derivation:         ReferenceDerivationSchema,
		DatasetVersion:     c.DatasetVersion,
		CorpusSHA256:       c.CorpusSHA256,
		SelectedWorldCount: len(c.Rows),
	})
}

// WorldFromAttemptBundle extracts the sealed world spec from one attempt's
// evidence bundle (bundle.tar.zst: a tar of the run directory) after
// verifying the bundle's SHA-256. The world is the private world artifact's
// world.json bytes, exactly as the episode sealed them.
func WorldFromAttemptBundle(bundle []byte, wantSHA256 string) (worldgen.WorldSpec, error) {
	sum := sha256.Sum256(bundle)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		return worldgen.WorldSpec{}, fmt.Errorf("bundle sha256 %s, selected %s", got, wantSHA256)
	}
	dec, err := zstd.NewReader(bytes.NewReader(bundle))
	if err != nil {
		return worldgen.WorldSpec{}, err
	}
	defer dec.Close()

	var artifacts [][]byte
	tr := tar.NewReader(dec)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return worldgen.WorldSpec{}, fmt.Errorf("read bundle: %w", err)
		}
		dir, name := path.Split(path.Clean(h.Name))
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(dir, "world-artifacts/worlds/") ||
			!strings.HasPrefix(name, "materialized-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			return worldgen.WorldSpec{}, err
		}
		artifacts = append(artifacts, raw)
	}
	if len(artifacts) != 1 {
		return worldgen.WorldSpec{}, fmt.Errorf("bundle holds %d private world artifacts, want 1", len(artifacts))
	}
	var artifact struct {
		WorldFiles map[string][]byte `json:"WorldFiles"`
	}
	if err := json.Unmarshal(artifacts[0], &artifact); err != nil {
		return worldgen.WorldSpec{}, fmt.Errorf("decode private world artifact: %w", err)
	}
	raw, ok := artifact.WorldFiles["world.json"]
	if !ok {
		return worldgen.WorldSpec{}, fmt.Errorf("private world artifact has no world.json")
	}
	var w worldgen.WorldSpec
	if err := json.Unmarshal(raw, &w); err != nil {
		return worldgen.WorldSpec{}, fmt.Errorf("decode sealed world: %w", err)
	}

	return w, nil
}

// WriteReferenceSetFile publishes a reference set write-once and read-only
// (mode 0444) at path, refusing any path inside a protected directory (the
// frozen dataset it was derived from). It returns the file's SHA-256, the
// value a campaign context pins.
func WriteReferenceSetFile(file string, raw []byte, protected ...string) (string, error) {
	if !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return "", fmt.Errorf("%w: output %q must be absolute and clean", ErrInvalidReferenceSet, file)
	}
	for _, dir := range protected {
		if dir != "" && within(file, filepath.Clean(dir)) {
			return "", fmt.Errorf("%w: output %q is inside protected %q", ErrInvalidReferenceSet, file, dir)
		}
	}
	dir, err := safefs.OpenDirectory(filepath.Dir(file))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidReferenceSet, err)
	}
	defer func() { _ = dir.Close() }()
	if err := safefs.AtomicCreate(dir, filepath.Base(file), raw, 0o444, -1, -1); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidReferenceSet, err)
	}
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

// readOnly reads a regular file opened O_RDONLY.
func readOnly(name string) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	return io.ReadAll(f)
}

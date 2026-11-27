package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/safefs"
)

// resourceEvidenceDirectory is where the raw kubelet CPU/memory evidence of
// an episode lives under the evaluator-private sidecar root, beside the DQ
// sidecar that summarizes it. It is never a Brain-visible location.
const resourceEvidenceDirectory = "factory-v4-resource"

// WriteResourceEvidence publishes an episode's raw resource evidence
// atomically, mode 0600, under <root>/factory-v4-resource/<episode>.json,
// for audit. An identical existing file is accepted; a different one is a
// collision and is never overwritten.
func WriteResourceEvidence(root, episodeID string, ev resourceusage.Evidence) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !dqEpisodeIDPattern.MatchString(episodeID) {
		return "", fmt.Errorf("%w: resource evidence root %q / episode %q", ErrInvalidDQSidecar, root, episodeID)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return "", err
	}
	raw := buf.Bytes()

	dir, err := safefs.EnsureDirectory(filepath.Join(root, resourceEvidenceDirectory), 0o700, -1, -1, false)
	if err != nil {
		return "", fmt.Errorf("prepare resource evidence directory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	name := episodeID + ".json"
	path := filepath.Join(root, resourceEvidenceDirectory, name)
	err = safefs.AtomicCreate(dir, name, raw, 0o600, -1, -1)
	if err == nil {
		return path, nil
	}
	if !errors.Is(err, safefs.ErrDestinationExists) {
		return "", fmt.Errorf("publish resource evidence: %w", err)
	}
	existing, mode, err := safefs.ReadRegularFile(dir, name)
	if err != nil {
		return "", fmt.Errorf("read existing resource evidence: %w", err)
	}
	if mode.Perm() != os.FileMode(0o600) || !bytes.Equal(existing, raw) {
		return "", fmt.Errorf("%w: %s", ErrDQSidecarCollision, path)
	}

	return path, nil
}

package dataset

// R2 (review R2-2): the record-file reader of the BRAIN_5S view. The view is
// served only when the file is a well-formed dataset record (Read: the
// strict decoder, the <episode_id>.json file name and Validate) and when
// that decoder and brainexport's own token-level reading of the four
// authorization fields agree exactly; brainexport.ReadBrainView5s then
// checks them against the archive. A record either reader would read
// differently (a folded or repeated key, a non-ASCII key) is refused.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/brainexport"
)

// ErrBrainView5sRecord reports a dataset record that cannot authorize a
// BRAIN_5S view.
var ErrBrainView5sRecord = errors.New("dataset: record does not authorize a 5 s view")

// ReadBrainView5sForRecord returns episode's BRAIN_5S view from the archive
// store rooted at archiveRoot, authorized by the sealed dataset record at
// recordPath, or an error and nothing.
func ReadBrainView5sForRecord(archiveRoot, recordPath string) (brainexport.Export, error) {
	// One read of the file: both decoders see the same bytes.
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return brainexport.Export{}, fmt.Errorf("%w: %w", ErrBrainView5sRecord, err)
	}
	m, err := decodeRecord(raw, recordPath)
	if err != nil {
		return brainexport.Export{}, fmt.Errorf("%w: %w", ErrBrainView5sRecord, err)
	}
	tokens, err := brainexport.Plane5sAuthorizationOf(raw)
	if err != nil {
		return brainexport.Export{}, fmt.Errorf("%w: %w", ErrBrainView5sRecord, err)
	}
	strict := brainexport.Plane5sAuthorization{EpisodeID: m.EpisodeID, ArchiveSHA256: m.ArchiveSHA256,
		Status: m.BrainView5sStatus, BrainView5sSHA256: m.BrainView5sSHA256}
	if tokens != strict {
		return brainexport.Export{}, fmt.Errorf("%w: the strict decoder and the token reading disagree on the authorization", ErrBrainView5sRecord)
	}

	e, err := brainexport.ReadBrainView5s(archiveRoot, strict)
	if err != nil {
		return brainexport.Export{}, fmt.Errorf("%w: %w", ErrBrainView5sRecord, err)
	}

	return e, nil
}

// decodeRecord is Read over bytes already read: the strict decoder, the
// file-name binding and Validate, exactly as Read applies them.
func decodeRecord(data []byte, path string) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if want := m.EpisodeID + ".json"; filepath.Base(path) != want {
		return Manifest{}, fmt.Errorf("%w: file %s holds episode %s", ErrInvalidManifest, filepath.Base(path), m.EpisodeID)
	}

	return m, m.Validate()
}

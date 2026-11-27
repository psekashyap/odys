package episodestore

// DUAL-CADENCE CANDIDATE (not activated): the optional Brain plane of an
// archive, brain/brainview-5s.json (BRAIN) with its raw record
// observation/brain-metrics-5s.json (EVALUATOR). Both or neither: a view
// without its record could not be rebuilt and verified, and a record without
// its view is not a Brain plane. A 72427b7 archive has neither and reads
// exactly as before.

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

func addBrainPlane5s(entries map[string][]byte, in Input) error {
	hasView, hasRecord := in.BrainView5s != nil, in.Observations.BrainMetrics5s != nil
	if !hasView && !hasRecord {
		return nil
	}
	if hasView != hasRecord {
		return corrupt("brain plane: the 5 s view and its raw record must be archived together")
	}
	b, err := brainview.MarshalBrain5s(*in.BrainView5s)
	if err != nil {
		return err
	}
	entries[EntryBrainView5s] = b
	entries[EntryObsBrainMetrics5s] = in.Observations.BrainMetrics5s

	return nil
}

// brainPlane5sOffered is ARCHIVED when the entries hold the Brain plane
// (so far), "" when they hold none.
func brainPlane5sOffered(entries map[string][]byte) brainview.Plane5sStatus {
	if _, ok := entries[EntryBrainView5s]; ok {
		return brainview.Plane5sArchived
	}

	return ""
}

// dropBrainPlane5s removes the optional Brain plane; it reports whether
// there was one.
func dropBrainPlane5s(entries map[string][]byte) bool {
	_, view := entries[EntryBrainView5s]
	_, record := entries[EntryObsBrainMetrics5s]
	delete(entries, EntryBrainView5s)
	delete(entries, EntryObsBrainMetrics5s)

	return view || record
}

// checkBrainPlane5s: both entries or neither, and a canonical, valid
// BRAIN_5S view.
func (v *verified) checkBrainPlane5s() error {
	_, view := v.digests[EntryBrainView5s]
	_, record := v.digests[EntryObsBrainMetrics5s]
	if !view && !record {
		return nil
	}
	if view != record {
		return corrupt("brain plane: brainview-5s and its raw record must be archived together")
	}
	// Content is validated only where the view is held: by the writer
	// before COMPLETE (retainNothing) and by BrainView5sJSON. The Factory
	// readers check its digest and pairing only.
	if b, held := v.entries[EntryBrainView5s]; held {
		if _, err := brainview.DecodeBrain5s(b); err != nil {
			return corrupt("brainview-5s: %v", err)
		}
	}

	return nil
}

// ErrBrainView5sNotAuthorized reports a BRAIN_5S view a dataset record does
// not authorize (R2 M2).
var ErrBrainView5sNotAuthorized = errors.New("episodestore: 5 s view not authorized by the dataset record")

// AuthorizedBrainView5sJSON is the archived BRAIN_5S view for a reader that
// already holds the sealed dataset record (R2 M2): it is returned only when
// the record's brainview_5s_status is ARCHIVED, its archive_sha256 is this
// archive's and its brainview_5s_sha256 is this archive's 5 s view;
// anything else is refused and nothing is returned.
func (e *EvaluatorArchive) AuthorizedBrainView5sJSON(status, archiveSHA256, brainView5sSHA256 string) ([]byte, error) {
	if status != string(brainview.Plane5sArchived) {
		return nil, fmt.Errorf("%w: brainview_5s_status %q is not ARCHIVED", ErrBrainView5sNotAuthorized, status)
	}
	if archiveSHA256 != e.v.archiveSHA {
		return nil, fmt.Errorf("%w: archive sha256 %s, the record names %s", ErrBrainView5sNotAuthorized, e.v.archiveSHA, archiveSHA256)
	}
	b, ok := e.BrainView5sJSON()
	if !ok {
		return nil, fmt.Errorf("%w: the archive holds no valid 5 s view", ErrBrainView5sNotAuthorized)
	}
	if got := sumHex(b); got != brainView5sSHA256 {
		return nil, fmt.Errorf("%w: brainview-5s sha256 %s, the record names %s", ErrBrainView5sNotAuthorized, got, brainView5sSHA256)
	}

	return b, nil
}

// BrainView5sJSON returns the archived BRAIN_5S view bytes, if the archive
// has a Brain plane: re-extracted from the verified archive file, matched
// against the verified manifest digest, and a canonical valid BRAIN_5S view.
// Anything else returns no view.
//
// R2 M2: this is the PRE-AUTHORIZATION reader. It is called only by the
// authorization itself (episodeharness.VerifyBrainView5s and
// ArchivedBrainView5s, which run before the dataset record exists and
// decide whether it may name the view) and by AuthorizedBrainView5sJSON.
// Every reader that holds a record uses AuthorizedBrainView5sJSON; the
// Brain path is brainexport.ReadBrainView5s, which needs the record too.
// TestR2BrainView5sReadPathsAreEnumerated pins the callers.
func (e *EvaluatorArchive) BrainView5sJSON() ([]byte, bool) {
	digest, ok := e.v.digests[EntryBrainView5s]
	if !ok || e.store == nil {
		return nil, false
	}
	archive, err := e.store.readArchiveFile(e.store.episodeDir(e.id))
	if err != nil || sumHex(archive) != e.v.archiveSHA {
		return nil, false
	}
	kept, _, err := scanArchive(archive, e.store.contract, func(n string) bool { return n == EntryBrainView5s })
	if err != nil {
		return nil, false
	}
	b := kept[EntryBrainView5s]
	if int64(len(b)) != digest.size || sumHex(b) != digest.sha256 {
		return nil, false
	}
	if _, err := brainview.DecodeBrain5s(b); err != nil {
		return nil, false
	}

	return bytes.Clone(b), true
}

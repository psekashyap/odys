package episodestore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

const envelopeSchema = "arena.runenvelope.record.v1"

var (
	ErrEnvelopeExists   = errors.New("episodestore: run envelope already recorded")
	ErrEnvelopeNotFound = errors.New("episodestore: no run envelope recorded")
	ErrEnvelopeVersion  = errors.New("episodestore: run envelope version conflict")
	ErrEnvelopeCorrupt  = errors.New("episodestore: run envelope record invalid")
)

// EnvelopeRecord is the operational projection of a RunEnvelope. It lives
// outside the sealed archive, references the archive only by its whole-file
// SHA-256, and never touches the truth seal: cleanup progress cannot change
// what the episode proved.
type EnvelopeRecord struct {
	SchemaVersion string                  `json:"schema_version"`
	EpisodeID     string                  `json:"episode_id"`
	State         episode.EnvelopeState   `json:"state"`
	History       []episode.EnvelopeState `json:"history"`
	// Cleanup is set only once the envelope is terminal.
	Cleanup       episode.CleanupOutcome `json:"cleanup,omitempty"`
	ArchiveSHA256 string                 `json:"archive_sha256"`
	Version       uint64                 `json:"version"`
}

func cleanupFor(s episode.EnvelopeState) episode.CleanupOutcome {
	switch s {
	case episode.EnvelopeComplete:
		return episode.CleanupClean
	case episode.EnvelopeFailedCleanup:
		return episode.CleanupFailed
	}

	return ""
}

func (s *LocalStore) envelopePath(id string) string {
	return filepath.Join(s.root, "envelopes", id+".json")
}

// BeginEnvelope records a RunEnvelope in ARCHIVED. It requires a finalized,
// verified archive for the same episode. The envelope is constructible only
// from a sealed ARCHIVED episode (episode.NewRunEnvelope), so envelopes for
// INVALID / FAILED / ABORTED episodes are not modelled here.
func (s *LocalStore) BeginEnvelope(ctx context.Context, env *episode.RunEnvelope) (EnvelopeRecord, error) {
	if err := ctx.Err(); err != nil {
		return EnvelopeRecord{}, err
	}
	id := env.Episode().ID()
	if err := checkID(id); err != nil {
		return EnvelopeRecord{}, err
	}
	if env.State() != episode.EnvelopeArchived {
		return EnvelopeRecord{}, fmt.Errorf("%w: begin requires ARCHIVED, envelope is %s", ErrInvalidEpisode, env.State())
	}
	v, err := s.verify(id)
	if err != nil {
		return EnvelopeRecord{}, err
	}

	path := s.envelopePath(id)
	mu := lockFor(path)
	mu.Lock()
	defer mu.Unlock()

	if _, err := s.fs.Lstat(path); err == nil {
		return EnvelopeRecord{}, ErrEnvelopeExists
	} else if !fsseam.IsNotExist(err) {
		return EnvelopeRecord{}, err
	}

	rec := EnvelopeRecord{
		SchemaVersion: envelopeSchema, EpisodeID: id,
		State: episode.EnvelopeArchived, History: []episode.EnvelopeState{episode.EnvelopeArchived},
		ArchiveSHA256: v.archiveSHA, Version: 1,
	}

	return rec, s.writeEnvelope(path, rec)
}

// AdvanceEnvelope moves the record along a frozen envelope edge. The caller
// names the version it read; a stale version is ErrEnvelopeVersion.
func (s *LocalStore) AdvanceEnvelope(ctx context.Context, id string, version uint64, to episode.EnvelopeState) (EnvelopeRecord, error) {
	if err := ctx.Err(); err != nil {
		return EnvelopeRecord{}, err
	}
	if err := checkID(id); err != nil {
		return EnvelopeRecord{}, err
	}
	path := s.envelopePath(id)
	mu := lockFor(path)
	mu.Lock()
	defer mu.Unlock()

	cur, err := s.readEnvelope(id)
	if err != nil {
		return EnvelopeRecord{}, err
	}
	if cur.Version != version {
		return EnvelopeRecord{}, ErrEnvelopeVersion
	}
	if !episode.EnvelopeTransitionAllowed(cur.State, to) {
		return EnvelopeRecord{}, fmt.Errorf("%w: %s -> %s", ErrInvalidEpisode, cur.State, to)
	}
	next := cur
	next.History = append(append([]episode.EnvelopeState(nil), cur.History...), to)
	next.State, next.Cleanup, next.Version = to, cleanupFor(to), cur.Version+1

	return next, s.writeEnvelope(path, next)
}

// Envelope reads the operational record.
func (s *LocalStore) Envelope(id string) (EnvelopeRecord, error) {
	if err := checkID(id); err != nil {
		return EnvelopeRecord{}, err
	}

	return s.readEnvelope(id)
}

func (s *LocalStore) writeEnvelope(path string, rec EnvelopeRecord) error {
	data, err := marshalJSON(rec)
	if err != nil {
		return err
	}

	return fsseam.Publish(s.fs, filepath.Dir(path), path, "."+rec.EpisodeID+".", data)
}

func (s *LocalStore) readEnvelope(id string) (EnvelopeRecord, error) {
	data, err := s.fs.ReadFile(s.envelopePath(id))
	if err != nil {
		if fsseam.IsNotExist(err) {
			return EnvelopeRecord{}, ErrEnvelopeNotFound
		}

		return EnvelopeRecord{}, err
	}
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrEnvelopeCorrupt, fmt.Sprintf(format, args...))
	}
	var rec EnvelopeRecord
	if err := strictDecode(data, &rec); err != nil {
		return EnvelopeRecord{}, bad("%v", err)
	}
	if rec.SchemaVersion != envelopeSchema || rec.EpisodeID != id || rec.Version < 1 {
		return EnvelopeRecord{}, bad("identity, schema or version")
	}
	if len(rec.History) == 0 || rec.History[0] != episode.EnvelopeArchived || rec.History[len(rec.History)-1] != rec.State {
		return EnvelopeRecord{}, bad("history does not start at ARCHIVED and end at the state")
	}
	for i := 1; i < len(rec.History); i++ {
		if !episode.EnvelopeTransitionAllowed(rec.History[i-1], rec.History[i]) {
			return EnvelopeRecord{}, bad("illegal edge %s -> %s", rec.History[i-1], rec.History[i])
		}
	}
	if rec.Cleanup != cleanupFor(rec.State) {
		return EnvelopeRecord{}, bad("cleanup outcome does not match state")
	}

	return rec, nil
}

package controlstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// DurabilityError reports that a record's rename succeeded but the parent
// directory fsync did not: the new version is visible but not proven
// durable. The caller must not assume the write is durable. Retrying the
// identical write through the same FSStore re-attempts the directory fsync
// and succeeds only once durability is established.
type DurabilityError struct {
	Key     Key
	Version uint64
	Err     error
}

func (e *DurabilityError) Error() string {
	return fmt.Sprintf("control state %s version %d visible but not durable: %v", e.Key, e.Version, e.Err)
}

func (e *DurabilityError) Unwrap() error { return e.Err }

// FSStore is the durable filesystem Store. Layout:
//
//	<root>/<episode_id>/<fault_id>.json
//
// Every write is temp -> fsync -> rename -> fsync(dir); the stable record is
// never overwritten in place, so a crash leaves the previous or the next
// valid record and never a torn one. Temp files are dot-prefixed and are
// never read as records.
//
// One live controller owns one journal, and this store enforces it: every
// operation (reads included) requires the Ownership taken by
// AcquireOwnership, an exclusive kernel lock on the journal root that ends
// when it is released or the owning process exits. A second store over the
// same journal cannot acquire it while the first lives; a store whose owner
// released cannot operate at all. ReadFSJournal is the ownerless read-only
// view for observers. A record's writers inside the owning process are
// serialised by a per-path lock; the version CAS remains authoritative.
type FSStore struct {
	root string
	fs   fsseam.FS

	mu      sync.Mutex
	pending map[Key]pendingSync
	lock    *fsseam.DirLock // held ownership, nil when unowned
}

var _ Owner = (*FSStore)(nil)

// AcquireOwnership takes exclusive live-controller authority over the
// journal. It fails with ErrJournalOwned while any other holder, in this
// store or any other, has it.
func (s *FSStore) AcquireOwnership() (Ownership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.lock != nil {
		return nil, &Error{Kind: ErrorJournalOwned, Detail: "this store already has a live owner"}
	}
	l, err := fsseam.TryLockDir(s.root)
	if errors.Is(err, fsseam.ErrLocked) {
		return nil, &Error{Kind: ErrorJournalOwned, Detail: "another live controller owns the journal"}
	}
	if err != nil {
		return nil, err
	}
	s.lock = l

	return &fsOwnership{s: s, l: l}, nil
}

type fsOwnership struct {
	s *FSStore
	l *fsseam.DirLock
}

func (o *fsOwnership) Release() error {
	o.s.mu.Lock()
	if o.s.lock == o.l {
		o.s.lock = nil
	}
	o.s.mu.Unlock()

	return o.l.Unlock()
}

func (s *FSStore) owned() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.lock == nil {
		return &Error{Kind: ErrorNotOwner, Detail: "journal operation without ownership"}
	}

	return nil
}

// ReadFSJournal lists every stable record of the journal at root without
// taking ownership: a read-only view for observers, never for a controller.
// A missing journal has no records.
func ReadFSJournal(ctx context.Context, root string, fsys fsseam.FS) ([]Record, error) {
	if fsys == nil {
		fsys = fsseam.OS{}
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if _, err := fsys.Lstat(root); fsseam.IsNotExist(err) {
		return nil, nil
	}
	s := &FSStore{root: root, fs: fsys}

	return s.list(ctx)
}

// pendingSync remembers a write whose directory fsync failed.
type pendingSync struct {
	version uint64
	data    []byte
}

var _ Store = (*FSStore)(nil)

// pathLocks is shared by every FSStore in the process so two store instances
// over the same directory cannot race one record.
var pathLocks sync.Map

func lockFor(path string) *sync.Mutex {
	m, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})

	return m.(*sync.Mutex)
}

// NewFSStore opens (creating if needed) a journal rooted at root.
func NewFSStore(root string, fsys fsseam.FS) (*FSStore, error) {
	if fsys == nil {
		fsys = fsseam.OS{}
	}
	if root == "" {
		return nil, errors.New("controlstate: empty root")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := fsseam.MkdirAllDurable(fsys, root, 0o700); err != nil {
		return nil, err
	}

	return &FSStore{root: root, fs: fsys, pending: map[Key]pendingSync{}}, nil
}

func (s *FSStore) dir(episodeID string) string { return filepath.Join(s.root, episodeID) }

func (s *FSStore) path(key Key) string {
	return filepath.Join(s.dir(key.EpisodeID), key.FaultID+".json")
}

func (s *FSStore) checkKey(key Key) error {
	if !ValidEpisodeID(key.EpisodeID) || !episode.ValidFaultID(key.FaultID) {
		return &Error{Kind: ErrorInvalidRecord, Key: key, Detail: "invalid key"}
	}

	return nil
}

// Create journals a new record at version 1.
func (s *FSStore) Create(ctx context.Context, rec Record) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if err := s.owned(); err != nil {
		return Record{}, err
	}
	if err := CheckCreate(rec); err != nil {
		return Record{}, err
	}
	key := rec.Key()
	if err := s.checkKey(key); err != nil {
		return Record{}, err
	}

	rec = cloneRecord(rec)
	rec.Version = 1
	data, err := encode(rec)
	if err != nil {
		return Record{}, err
	}

	path := s.path(key)
	mu := lockFor(path)
	mu.Lock()
	defer mu.Unlock()

	if _, err := s.fs.Lstat(path); err == nil {
		return Record{}, &Error{Kind: ErrorAlreadyExists, Key: key, Detail: "record already journaled"}
	} else if !fsseam.IsNotExist(err) {
		return Record{}, err
	}
	// The episode directory's own entry must be durable before the record
	// inside it is reported durable.
	if err := fsseam.MkdirAllDurable(s.fs, s.dir(key.EpisodeID), 0o700); err != nil {
		return Record{}, err
	}
	if err := s.publish(key, path, data, 1); err != nil {
		return Record{}, err
	}

	return decodeStrict(data, key)
}

// Get reads the stable record for key.
func (s *FSStore) Get(ctx context.Context, key Key) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if err := s.owned(); err != nil {
		return Record{}, err
	}
	if err := s.checkKey(key); err != nil {
		return Record{}, err
	}

	return s.read(key)
}

func (s *FSStore) read(key Key) (Record, error) {
	data, err := s.fs.ReadFile(s.path(key))
	if err != nil {
		if fsseam.IsNotExist(err) {
			return Record{}, &Error{Kind: ErrorNotFound, Key: key, Detail: "no record"}
		}

		return Record{}, err
	}

	return decodeStrict(data, key)
}

// CompareAndSwap replaces the record if next.Version is still current.
func (s *FSStore) CompareAndSwap(ctx context.Context, next Record) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if err := s.owned(); err != nil {
		return Record{}, err
	}
	key := next.Key()
	if err := s.checkKey(key); err != nil {
		return Record{}, err
	}

	path := s.path(key)
	mu := lockFor(path)
	mu.Lock()
	defer mu.Unlock()

	cur, err := s.read(key)
	if err != nil {
		return Record{}, err
	}

	if rec, ok, err := s.retryPending(key, cur, next); ok {
		return rec, err
	}

	if err := CheckSwap(cur, next); err != nil {
		return Record{}, err
	}

	next = cloneRecord(next)
	next.Version = cur.Version + 1
	data, err := encode(next)
	if err != nil {
		return Record{}, err
	}
	if err := s.publish(key, path, data, next.Version); err != nil {
		return Record{}, err
	}

	return decodeStrict(data, key)
}

// retryPending handles the retry of a write whose directory fsync failed:
// the stored record is exactly that write, so re-attempt the fsync instead
// of failing a version conflict against our own visible write.
func (s *FSStore) retryPending(key Key, cur, next Record) (Record, bool, error) {
	s.mu.Lock()
	p, ok := s.pending[key]
	s.mu.Unlock()
	if !ok || p.version != cur.Version || next.Version+1 != cur.Version {
		return Record{}, false, nil
	}
	intended := cloneRecord(next)
	intended.Version = cur.Version
	want, err := encode(intended)
	if err != nil || !bytes.Equal(want, p.data) {
		return Record{}, false, nil
	}
	if err := s.fs.SyncDir(s.dir(key.EpisodeID)); err != nil {
		return Record{}, true, &DurabilityError{Key: key, Version: cur.Version, Err: err}
	}
	s.mu.Lock()
	delete(s.pending, key)
	s.mu.Unlock()

	return cur, true, nil
}

func (s *FSStore) publish(key Key, path string, data []byte, version uint64) error {
	dir := s.dir(key.EpisodeID)
	err := fsseam.Publish(s.fs, dir, path, "."+key.FaultID+".", data)
	if err == nil {
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()

		return nil
	}
	var pe *fsseam.PublishError
	if errors.As(err, &pe) && pe.Renamed {
		s.mu.Lock()
		s.pending[key] = pendingSync{version: version, data: data}
		s.mu.Unlock()

		return &DurabilityError{Key: key, Version: version, Err: pe.Err}
	}

	return err
}

// List returns every stable record, sorted by key. A malformed record, or a
// record whose content does not match its path, fails the listing: restart
// discovery never guesses.
func (s *FSStore) List(ctx context.Context) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.owned(); err != nil {
		return nil, err
	}

	return s.list(ctx)
}

func (s *FSStore) list(ctx context.Context) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	episodes, err := s.fs.ReadDir(s.root)
	if err != nil {
		return nil, err
	}

	var out []Record
	for _, ed := range episodes {
		if strings.HasPrefix(ed.Name(), ".") {
			continue
		}
		if !ed.IsDir() || !ValidEpisodeID(ed.Name()) {
			return nil, fmt.Errorf("controlstate: unexpected entry %q in journal root", ed.Name())
		}
		files, err := s.fs.ReadDir(s.dir(ed.Name()))
		if err != nil {
			return nil, err
		}
		for _, fe := range files {
			name := fe.Name()
			if strings.HasPrefix(name, ".") {
				continue // temp file, never stable state
			}
			faultID, ok := strings.CutSuffix(name, ".json")
			if !ok || !fe.Type().IsRegular() || !episode.ValidFaultID(faultID) {
				return nil, fmt.Errorf("controlstate: unexpected entry %q in %s", name, ed.Name())
			}
			rec, err := s.read(Key{EpisodeID: ed.Name(), FaultID: faultID})
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key().String() < out[j].Key().String() })

	return out, nil
}

// decodeStrict decodes one persisted record: no unknown fields, no trailing
// data, a version of at least 1, a fully valid record, and an identity equal
// to the path it was read from.
func decodeStrict(data []byte, want Key) (Record, error) {
	bad := func(format string, args ...any) error {
		return &Error{Kind: ErrorInvalidRecord, Key: want, Detail: fmt.Sprintf(format, args...)}
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return Record{}, bad("decode: %v", err)
	}
	if dec.More() {
		return Record{}, bad("trailing data")
	}
	if rec.Version < 1 {
		return Record{}, bad("version %d", rec.Version)
	}
	if err := rec.Validate(); err != nil {
		return Record{}, err
	}
	if rec.Key() != want {
		return Record{}, bad("content identity %s does not match path %s", rec.Key(), want)
	}

	return rec, nil
}

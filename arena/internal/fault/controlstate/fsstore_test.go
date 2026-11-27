package controlstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// owners remembers each test store's Ownership so a test can end one
// "process" before starting the next.
var owners sync.Map // *FSStore -> Ownership

func newFS(t *testing.T, hook func(fsseam.Op) error) (*FSStore, string) {
	t.Helper()
	dir := t.TempDir()
	var fsys fsseam.FS = fsseam.OS{}
	if hook != nil {
		fsys = fsseam.Faulty{Inner: fsseam.OS{}, Hook: hook}
	}
	s, err := NewFSStore(dir, fsys)
	if err != nil {
		t.Fatalf("NewFSStore: %v", err)
	}
	own(t, s)

	return s, dir
}

func own(t *testing.T, s *FSStore) {
	t.Helper()
	o, err := s.AcquireOwnership()
	if err != nil {
		t.Fatalf("AcquireOwnership: %v", err)
	}
	owners.Store(s, o)
	t.Cleanup(func() { _ = o.Release() })
}

// disown ends the owning "process" of s.
func disown(t *testing.T, s *FSStore) {
	t.Helper()
	if o, ok := owners.LoadAndDelete(s); ok {
		if err := o.(Ownership).Release(); err != nil {
			t.Fatal(err)
		}
	}
}

// reopen is a fresh owning process over dir; the previous owner must be gone.
func reopen(t *testing.T, dir string) *FSStore {
	t.Helper()
	s, err := NewFSStore(dir, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	own(t, s)

	return s
}

// observe reads one record through the ownerless read-only view.
func observe(t *testing.T, dir string, key Key) (Record, error) {
	t.Helper()
	recs, err := ReadFSJournal(ctx(t), dir, nil)
	if err != nil {
		return Record{}, err
	}
	for _, r := range recs {
		if r.Key() == key {
			return r, nil
		}
	}

	return Record{}, &Error{Kind: ErrorNotFound, Key: key}
}

func advance(rec Record, to episode.FaultState) Record {
	rec.State = to
	rec.LastProgressAt = rec.LastProgressAt.Add(time.Second)
	if to == episode.FaultRemoved || to == episode.FaultRecoveryVerified {
		rec.RemovedAt = rec.LastProgressAt
	}
	if to == episode.FaultRecoveryVerified {
		rec.Recovery = episode.RecoveryRecovered
	}

	return rec
}

func TestFSStoreStartsEmpty(t *testing.T) {
	s, _ := newFS(t, nil)
	recs, err := s.List(ctx(t))
	if err != nil || len(recs) != 0 {
		t.Fatalf("List = %v, %v", recs, err)
	}
	_, err = s.Get(ctx(t), Key{"ep-1", "F-REDIS-LATENCY"})
	expectKind(t, err, ErrorNotFound, ErrNotFound)
}

func TestFSStoreCreateGetVersionAndCAS(t *testing.T) {
	s, _ := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	if rec.Version != 1 {
		t.Fatalf("version %d, want 1", rec.Version)
	}
	got, err := s.Get(ctx(t), rec.Key())
	if err != nil || got.Version != 1 || got.State != episode.FaultPrepared || got.Params["latency_ms"] != 200 {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	_, err = s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY"))
	expectKind(t, err, ErrorAlreadyExists, ErrAlreadyExists)

	next, err := s.CompareAndSwap(ctx(t), advance(got, episode.FaultActive))
	if err != nil || next.Version != 2 || next.State != episode.FaultActive {
		t.Fatalf("CAS = %+v, %v", next, err)
	}
	// A writer still holding version 1 is stale.
	_, err = s.CompareAndSwap(ctx(t), advance(got, episode.FaultActive))
	e := expectKind(t, err, ErrorVersionConflict, ErrVersionConflict)
	if e.Expected != 1 || e.Actual != 2 {
		t.Fatalf("conflict %+v", e)
	}
	if again, _ := s.Get(ctx(t), rec.Key()); again.Version != 2 {
		t.Fatalf("stale write changed the record: %+v", again)
	}
}

func TestFSStorePerFaultIsolation(t *testing.T) {
	s, dir := newFS(t, nil)
	a := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	b := mustCreate(t, s, prepared("ep-1", "F-PG-LOCK-CONTENTION"))
	if _, err := s.CompareAndSwap(ctx(t), advance(a, episode.FaultActive)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx(t), b.Key()); got.Version != 1 || got.State != episode.FaultPrepared {
		t.Fatalf("sibling changed: %+v", got)
	}
	for _, k := range []Key{a.Key(), b.Key()} {
		if _, err := os.Stat(filepath.Join(dir, k.EpisodeID, k.FaultID+".json")); err != nil {
			t.Fatalf("no separate file for %s: %v", k, err)
		}
	}
}

func TestFSStoreTerminalRecordCannotBeEdited(t *testing.T) {
	s, _ := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	for _, to := range []episode.FaultState{episode.FaultActive, episode.FaultRecoveryRequested, episode.FaultRemoved, episode.FaultRecoveryVerified} {
		var err error
		if rec, err = s.CompareAndSwap(ctx(t), advance(rec, to)); err != nil {
			t.Fatalf("-> %s: %v", to, err)
		}
	}
	back := advance(rec, episode.FaultActive)
	back.Recovery, back.RemovedAt = "", time.Time{}
	_, err := s.CompareAndSwap(ctx(t), back)
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)
	// Even a no-op rewrite of a terminal record is refused.
	_, err = s.CompareAndSwap(ctx(t), rec)
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)
}

func TestFSStoreRejectsIllegalEdgeAndSecrets(t *testing.T) {
	s, _ := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	_, err := s.CompareAndSwap(ctx(t), advance(rec, episode.FaultRemoved))
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)

	bad := prepared("ep-1", "F-PG-LOCK-CONTENTION")
	bad.ProviderRef = "redis://:hunter2@host:6379/0"
	_, err = s.Create(ctx(t), bad)
	expectKind(t, err, ErrorInvalidRecord, ErrInvalidRecord)
	if _, err := os.Stat(filepath.Join(s.root, "ep-1", "F-PG-LOCK-CONTENTION.json")); err == nil {
		t.Fatal("secret-like record reached disk")
	}
}

func TestFSStoreUnsafeKeysNeverTouchPaths(t *testing.T) {
	s, dir := newFS(t, nil)
	for _, ep := range []string{"../escape", "a/b", "", ".hidden", "ep 1"} {
		rec := prepared("ep-1", "F-REDIS-LATENCY")
		rec.EpisodeID = ep
		if _, err := s.Create(ctx(t), rec); err == nil {
			t.Fatalf("episode id %q accepted", ep)
		}
		if _, err := s.Get(ctx(t), Key{ep, "F-REDIS-LATENCY"}); err == nil {
			t.Fatalf("Get accepted %q", ep)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape")); err == nil {
		t.Fatal("path escaped the root")
	}
}

func TestFSStoreRestartDiscoversActiveRecordWithExactIntentAndDeadline(t *testing.T) {
	s, dir := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	rec, err := s.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive))
	if err != nil {
		t.Fatal(err)
	}
	done := mustCreate(t, s, prepared("ep-1", "F-PG-LOCK-CONTENTION"))
	_ = done

	disown(t, s)
	fresh := reopen(t, dir)
	recs, err := fresh.List(ctx(t))
	if err != nil || len(recs) != 2 {
		t.Fatalf("List = %v, %v", recs, err)
	}
	var found *Record
	for i := range recs {
		if recs[i].State == episode.FaultActive {
			found = &recs[i]
		}
	}
	if found == nil {
		t.Fatal("ACTIVE record not discovered")
	}
	if found.RecoveryIntent != IntentControllerRecover || found.RecoveryMode != ControllerReconcile {
		t.Fatalf("intent %q mode %q", found.RecoveryIntent, found.RecoveryMode)
	}
	if !found.Deadline.Equal(rec.Deadline) || !found.RecoveryDeadline.Equal(rec.RecoveryDeadline) || found.Version != rec.Version {
		t.Fatalf("deadline/version changed across restart: %+v vs %+v", found, rec)
	}
	if found.IdempotencyKey != rec.IdempotencyKey || found.ProviderRef != rec.ProviderRef {
		t.Fatalf("identity changed: %+v", found)
	}
}

func TestFSStoreRejectsCorruptAndMismatchedRecords(t *testing.T) {
	s, dir := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	path := filepath.Join(dir, "ep-1", "F-REDIS-LATENCY.json")
	good, _ := os.ReadFile(path)

	cases := map[string]string{
		"truncated":       string(good[:len(good)/2]),
		"unknown field":   strings.Replace(string(good), `"version":1`, `"version":1,"extra":true`, 1),
		"zero version":    strings.Replace(string(good), `"version":1`, `"version":0`, 1),
		"bad state":       strings.Replace(string(good), `"PREPARED"`, `"EXECUTING"`, 1),
		"bad mode":        strings.Replace(string(good), `"CONTROLLER_RECONCILE"`, `"MAGIC"`, 1),
		"bad deadline":    strings.Replace(string(good), `"deadline":"`, `"deadline":"not-a-time`, 1),
		"trailing data":   string(good) + `{}`,
		"other identity":  strings.Replace(string(good), `"F-REDIS-LATENCY"`, `"F-PG-LOCK-CONTENTION"`, 1),
		"other episode":   strings.Replace(string(good), `"ep-1"`, `"ep-2"`, 1),
		"secret provider": strings.Replace(string(good), `"redis/cache-a"`, `"redis://:pw@h:1"`, 1),
		"empty":           "",
	}
	for name, body := range cases {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx(t), rec.Key()); err == nil {
			t.Errorf("%s: Get accepted a corrupt record", name)
		}
		if _, err := s.List(ctx(t)); err == nil {
			t.Errorf("%s: List accepted a corrupt record", name)
		}
	}
}

func TestFSStoreTempFilesAreNeverStableState(t *testing.T) {
	s, dir := newFS(t, nil)
	mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	if err := os.WriteFile(filepath.Join(dir, "ep-1", ".F-PG-LOCK-CONTENTION.123.tmp"), []byte(`{"half`), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := s.List(ctx(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("List = %v, %v", recs, err)
	}
	if _, err := s.Get(ctx(t), Key{"ep-1", "F-PG-LOCK-CONTENTION"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("temp file read as a record: %v", err)
	}
}

func TestFSStoreEncodingIsDeterministic(t *testing.T) {
	a, da := newFS(t, nil)
	b, db := newFS(t, nil)
	mustCreate(t, a, prepared("ep-1", "F-REDIS-LATENCY"))
	mustCreate(t, b, prepared("ep-1", "F-REDIS-LATENCY"))
	x, _ := os.ReadFile(filepath.Join(da, "ep-1", "F-REDIS-LATENCY.json"))
	y, _ := os.ReadFile(filepath.Join(db, "ep-1", "F-REDIS-LATENCY.json"))
	if string(x) != string(y) {
		t.Fatalf("encodings differ:\n%s\n%s", x, y)
	}
}

// failure matrix: every failure before the rename leaves the previous record.
func TestFSStoreFailureBeforeRenamePreservesPreviousRecord(t *testing.T) {
	steps := []struct {
		name string
		kind fsseam.Kind
	}{
		{"temp create", fsseam.OpCreateTemp},
		{"temp write", fsseam.OpWrite},
		{"temp fsync", fsseam.OpSync},
		{"rename", fsseam.OpRename},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			armed := false
			s, dir := newFS(t, func(op fsseam.Op) error {
				if armed && op.Kind == st.kind {
					return fsseam.ErrInjected
				}

				return nil
			})
			rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
			before, _ := os.ReadFile(filepath.Join(dir, "ep-1", "F-REDIS-LATENCY.json"))

			armed = true
			_, err := s.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive))
			if !errors.Is(err, fsseam.ErrInjected) {
				t.Fatalf("err = %v, want injected", err)
			}
			armed = false

			after, _ := os.ReadFile(filepath.Join(dir, "ep-1", "F-REDIS-LATENCY.json"))
			if string(before) != string(after) {
				t.Fatal("stable record changed by a failed write")
			}
			got, err := s.Get(ctx(t), rec.Key())
			if err != nil || got.Version != 1 || got.State != episode.FaultPrepared {
				t.Fatalf("Get = %+v, %v", got, err)
			}
			if list, err := s.List(ctx(t)); err != nil || len(list) != 1 {
				t.Fatalf("List = %v, %v", list, err)
			}
			// Retry with the same version now succeeds and advances by exactly one.
			next, err := s.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive))
			if err != nil || next.Version != 2 {
				t.Fatalf("retry = %+v, %v", next, err)
			}
		})
	}
}

func TestFSStoreCreateFailuresLeaveNoRecord(t *testing.T) {
	for _, kind := range []fsseam.Kind{fsseam.OpCreateTemp, fsseam.OpWrite, fsseam.OpSync, fsseam.OpRename} {
		t.Run(string(kind), func(t *testing.T) {
			armed := true
			s, _ := newFS(t, func(op fsseam.Op) error {
				if armed && op.Kind == kind {
					return fsseam.ErrInjected
				}

				return nil
			})
			if _, err := s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY")); !errors.Is(err, fsseam.ErrInjected) {
				t.Fatalf("err = %v", err)
			}
			if _, err := s.Get(ctx(t), Key{"ep-1", "F-REDIS-LATENCY"}); !errors.Is(err, ErrNotFound) {
				t.Fatalf("Get after failed create: %v", err)
			}
			armed = false
			if _, err := s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY")); err != nil {
				t.Fatalf("retry create: %v", err)
			}
		})
	}
}

func TestFSStoreDirFsyncFailureNeverClaimsDurability(t *testing.T) {
	armed := false
	s, dir := newFS(t, func(op fsseam.Op) error {
		if armed && op.Kind == fsseam.OpSyncDir {
			return fsseam.ErrInjected
		}

		return nil
	})
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))

	armed = true
	next := advance(rec, episode.FaultActive)
	out, err := s.CompareAndSwap(ctx(t), next)
	var de *DurabilityError
	if !errors.As(err, &de) || de.Version != 2 || out.Version != 0 {
		t.Fatalf("out=%+v err=%v, want DurabilityError and no returned record", out, err)
	}
	// The visible file is a whole, valid record, never half of one.
	if got, err := observe(t, dir, rec.Key()); err != nil || got.Version != 2 {
		t.Fatalf("visible record = %+v, %v", got, err)
	}
	// A different writer still holding version 1 must not slip through.
	other := advance(rec, episode.FaultActive)
	other.LastProgressAt = other.LastProgressAt.Add(time.Hour)
	if _, err := s.CompareAndSwap(ctx(t), other); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("different stale writer: %v", err)
	}
	// Retrying the identical write while fsync still fails stays not-durable.
	if _, err := s.CompareAndSwap(ctx(t), next); !errors.As(err, &de) {
		t.Fatalf("retry under failure: %v", err)
	}
	// Once the directory syncs, the identical retry establishes durability
	// without advancing the version a second time.
	armed = false
	got, err := s.CompareAndSwap(ctx(t), next)
	if err != nil || got.Version != 2 {
		t.Fatalf("retry = %+v, %v", got, err)
	}
	if _, err := s.CompareAndSwap(ctx(t), next); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("second retry after durability: %v", err)
	}
}

func TestFSStoreCreateDirFsyncFailureReportsNotDurable(t *testing.T) {
	s, _ := newFS(t, func(op fsseam.Op) error {
		if op.Kind == fsseam.OpSyncDir && filepath.Base(op.Path) == "ep-1" {
			return fsseam.ErrInjected
		}

		return nil
	})
	_, err := s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY"))
	var de *DurabilityError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want DurabilityError", err)
	}
}

// CP7: the episode directory's own entry in the journal root must be durable
// before any record inside it is. If syncing the root fails, Create fails
// before writing the record, nothing is visible, and a retry succeeds.
func TestFSStoreCreateSyncsEpisodeDirectoryEntryFirst(t *testing.T) {
	var root string
	armed := true
	var order []string
	s, dir := newFS(t, func(op fsseam.Op) error {
		if op.Kind == fsseam.OpSyncDir || op.Kind == fsseam.OpRename {
			order = append(order, string(op.Kind)+" "+filepath.Base(op.Path))
		}
		if armed && op.Kind == fsseam.OpSyncDir && op.Path == root {
			return fsseam.ErrInjected
		}

		return nil
	})
	root = s.root
	order = nil
	key := Key{EpisodeID: "ep-1", FaultID: "F-REDIS-LATENCY"}
	if _, err := s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY")); !errors.Is(err, fsseam.ErrInjected) {
		t.Fatalf("create with failing root fsync: %v", err)
	}
	if _, err := observe(t, dir, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("record visible after failed create: %v", err)
	}
	armed = false
	order = nil
	if _, err := s.Create(ctx(t), prepared("ep-1", "F-REDIS-LATENCY")); err != nil {
		t.Fatalf("retry: %v", err)
	}
	want := []string{
		"SYNC_DIR " + filepath.Base(root),
		"RENAME F-REDIS-LATENCY.json",
		"SYNC_DIR ep-1",
	}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Fatalf("durable order %v, want %v", order, want)
	}
}

func TestFSStoreConcurrentCASHasOneWinner(t *testing.T) {
	s, dir := newFS(t, nil)
	rec := mustCreate(t, s, prepared("ep-1", "F-REDIS-LATENCY"))
	// CP7: a second store instance over the same journal is a second
	// process; it cannot own the journal, so it cannot write at all.
	other, err := NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.AcquireOwnership(); !errors.Is(err, ErrJournalOwned) {
		t.Fatalf("second owner: %v", err)
	}
	if _, err := other.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive)); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("unowned write: %v", err)
	}

	const writers = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, conflicts := 0, 0
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrVersionConflict):
				conflicts++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || conflicts != writers-1 {
		t.Fatalf("wins=%d conflicts=%d", wins, conflicts)
	}
	if got, _ := s.Get(ctx(t), rec.Key()); got.Version != 2 {
		t.Fatalf("version %d", got.Version)
	}
}

func TestFSStorePerFaultWritersDoNotSerialize(t *testing.T) {
	s, _ := newFS(t, nil)
	var recs []Record
	for _, f := range []string{"F-REDIS-LATENCY", "F-PG-LOCK-CONTENTION", "F-PG-LATENCY"} {
		recs = append(recs, mustCreate(t, s, prepared("ep-1", f)))
	}
	var wg sync.WaitGroup
	for _, r := range recs {
		wg.Add(1)
		go func(r Record) {
			defer wg.Done()
			if _, err := s.CompareAndSwap(ctx(t), advance(r, episode.FaultActive)); err != nil {
				t.Errorf("%s: %v", r.FaultID, err)
			}
		}(r)
	}
	wg.Wait()
	list, err := s.List(ctx(t))
	if err != nil || len(list) != 3 {
		t.Fatalf("List = %v, %v", list, err)
	}
	for _, r := range list {
		if r.Version != 2 || r.State != episode.FaultActive {
			t.Fatalf("%+v", r)
		}
	}
}

func TestFSStoreCancelledContext(t *testing.T) {
	s, _ := newFS(t, nil)
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Create(c, prepared("ep-1", "F-REDIS-LATENCY")); err == nil {
		t.Fatal("cancelled create succeeded")
	}
}

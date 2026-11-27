package controlstate

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
)

// CP7 D7-3: one live controller authority per journal, enforced by the
// durable store; per journal, not global; released on close.
func TestFSStoreOwnershipIsExclusivePerJournal(t *testing.T) {
	a, dir := newFS(t, nil)
	rec := mustCreate(t, a, prepared("ep-1", "F-REDIS-LATENCY"))

	if _, err := a.AcquireOwnership(); !errors.Is(err, ErrJournalOwned) {
		t.Fatalf("duplicate owner in one store: %v", err)
	}
	b, err := NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.AcquireOwnership(); !errors.Is(err, ErrJournalOwned) {
		t.Fatalf("second live owner: %v", err)
	}
	// An unowned store over an owned journal can do nothing at all.
	if _, err := b.Get(ctx(t), rec.Key()); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("unowned Get: %v", err)
	}
	if _, err := b.List(ctx(t)); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("unowned List: %v", err)
	}
	if _, err := b.CompareAndSwap(ctx(t), advance(rec, episode.FaultActive)); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("unowned CAS: %v", err)
	}
	if _, err := b.Create(ctx(t), prepared("ep-1", "F-PG-LOCK-CONTENTION")); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("unowned Create: %v", err)
	}

	// A different journal is independent and concurrently ownable.
	c, _ := newFS(t, nil)
	mustCreate(t, c, prepared("ep-1", "F-REDIS-LATENCY"))

	// Releasing ends a's authority and frees the journal for a fresh owner.
	disown(t, a)
	if _, err := a.Get(ctx(t), rec.Key()); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("released store still operates: %v", err)
	}
	own(t, b)
	if got, err := b.Get(ctx(t), rec.Key()); err != nil || got.Version != rec.Version {
		t.Fatalf("fresh owner: %+v %v", got, err)
	}
	// The read-only observer view needs no ownership and never takes it.
	if recs, err := ReadFSJournal(ctx(t), dir, nil); err != nil || len(recs) != 1 {
		t.Fatalf("observer: %v %v", recs, err)
	}
}

// Many would-be owners released together: exactly one gets the journal.
func TestFSStoreConcurrentOwnershipHasOneWinner(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	start := make(chan struct{})
	results := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		s, err := NewFSStore(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			o, err := s.AcquireOwnership()
			if err == nil {
				t.Cleanup(func() { _ = o.Release() })
			}
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, ErrJournalOwned):
			t.Fatalf("acquire: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d owners", wins)
	}
}

type wrapper struct{ Store }

func (w wrapper) Unwrap() Store { return w.Store }

func TestOwnerOfDiscoversThroughDecorators(t *testing.T) {
	s, err := NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := OwnerOf(wrapper{wrapper{s}}); !ok || o != Owner(s) {
		t.Fatal("ownership not discovered through decorators")
	}
	if _, ok := OwnerOf(NewFake()); ok {
		t.Fatal("the in-memory Fake models one process and offers no ownership")
	}
}

const ownerHelperEnv = "CP7_JOURNAL_OWNER_HELPER"

// TestJournalOwnerHelperProcess is not a test on its own: re-executed with
// the helper environment it owns the journal and waits to be killed.
func TestJournalOwnerHelperProcess(t *testing.T) {
	dir := os.Getenv(ownerHelperEnv)
	if dir == "" {
		t.Skip("helper process only")
	}
	s, err := NewFSStore(dir, nil)
	if err != nil {
		os.Exit(2)
	}
	if _, err := s.AcquireOwnership(); err != nil {
		os.Exit(3)
	}
	_, _ = os.Stdout.WriteString("OWNED\n")

	// Keep the helper process alive until the parent explicitly kills it.
	// A bare select{} is treated by the Go runtime as a process-wide
	// deadlock once all other goroutines are waiting, which can release
	// the journal lock before the parent verifies exclusivity.
	for {
		time.Sleep(time.Hour)
	}
}

// A real owning process is SIGKILLed: the kernel ends its authority, and a
// fresh controller process can own the journal with no manual recovery and
// no stale lock left on disk.
func TestFSStoreOwnershipEndsWithTheOwningProcess(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestJournalOwnerHelperProcess$")
	cmd.Env = append(os.Environ(), ownerHelperEnv+"="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "OWNED\n" {
		t.Fatalf("helper: %q %v", line, err)
	}

	s, err := NewFSStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireOwnership(); !errors.Is(err, ErrJournalOwned) {
		t.Fatalf("while the owner process lives: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	o, err := s.AcquireOwnership()
	if err != nil {
		t.Fatalf("after the owner process died: %v", err)
	}
	_ = o.Release()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("ownership left files behind: %v", entries)
	}
}

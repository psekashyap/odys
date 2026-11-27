//go:build linux

package bundle

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// sealedPartition writes a small SYNTHETIC_TEST bundle whose brain
// partition holds one sealed file under a directory, and opens that
// partition. It returns the partition, the sealed name and the file's path.
func sealedPartition(t *testing.T) (*Partition, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bundle")
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	const rel = "episodes/ep-synthetic/logs-00000.json"
	body := bytes.Repeat([]byte(`{"synthetic":true}`), 64)
	for part, files := range map[string]map[string][]byte{
		PartitionBrain:     {rel: body, "BRAIN-MANIFEST.json": []byte(`{"schema":"odys.brain.manifest.v1","synthetic":true,"episodes":[]}`)},
		PartitionEvaluator: {"EVAL-MANIFEST.json": []byte(`{"synthetic":true}`)},
	} {
		for name, b := range files {
			if err := w.Add(part, name, b); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := w.Seal(KindSyntheticTest, "TEST FIXTURE: sealed-read probe"); err != nil {
		t.Fatal(err)
	}
	d, _, err := ReadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := OpenPartition(dir, PartitionBrain, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })

	return p, rel, filepath.Join(dir, PartitionBrain, rel)
}

// accountant records every reservation and release ReadBounded makes.
type accountant struct {
	reserved, released int64
	refuse             error
}

func (a *accountant) reserve(size int64) error {
	if a.refuse != nil {
		return a.refuse
	}
	a.reserved += size

	return nil
}

func (a *accountant) release(size int64) { a.released += size }

// readWithin runs ReadBounded and fails the test if it does not return
// within d (a FIFO put in a sealed file's place must never be waited on).
func readWithin(t *testing.T, p *Partition, rel string, a *accountant, d time.Duration) ([]byte, error) {
	t.Helper()
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := p.ReadBounded(rel, 1<<20, a.reserve, a.release)
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-time.After(d):
		t.Fatalf("ReadBounded of %s did not return within %s", rel, d)
	}

	return nil, nil
}

// TestSealedReadRefusesEveryChange (M-2): once a partition is open, a
// sealed file that is missing, replaced by a symlink, a FIFO or a
// hard-linked file, truncated, grown, oversize or of other content is an
// integrity failure (ErrInvalid), never a plain missing-file or resource
// error, and the reservation taken for it is given back. A refused
// reservation on an unchanged file is the caller's resource limit and is
// not an integrity failure.
func TestSealedReadRefusesEveryChange(t *testing.T) {
	// each case names the reason the refusal must give: the change is
	// detected for what it is, not only through the size or digest check
	reasons := map[string]string{
		"deleted": "is missing", "symlink in its place": "symlink", "FIFO in its place": "no longer a regular file",
		"hard-linked file in its place": "hard links", "a second hard link to the sealed file": "hard links",
		"truncated": "sealed at", "grown": "sealed at", "grown beyond the bound": "sealed at",
		"same size, other content": "does not match its seal", "directory component replaced by a symlink": "symlink",
	}
	cases := map[string]func(t *testing.T, path string){
		"deleted": func(t *testing.T, path string) { must(t, os.Remove(path)) },
		"symlink in its place": func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other.json")
			must(t, os.WriteFile(other, []byte(`{"synthetic":"other"}`), 0o644))
			must(t, os.Remove(path))
			must(t, os.Symlink(other, path))
		},
		"FIFO in its place": func(t *testing.T, path string) {
			must(t, os.Remove(path))
			must(t, syscall.Mkfifo(path, 0o644))
		},
		"hard-linked file in its place": func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other.json")
			must(t, os.WriteFile(other, []byte(`{"synthetic":"other"}`), 0o644))
			must(t, os.Remove(path))
			must(t, os.Link(other, path))
		},
		"a second hard link to the sealed file": func(t *testing.T, path string) {
			must(t, os.Link(path, filepath.Join(filepath.Dir(path), "alias.json")))
		},
		"truncated": func(t *testing.T, path string) { must(t, os.Truncate(path, 7)) },
		"grown": func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			must(t, err)
			_, err = f.Write([]byte(" "))
			must(t, errors.Join(err, f.Close()))
		},
		"grown beyond the bound": func(t *testing.T, path string) {
			must(t, os.WriteFile(path, bytes.Repeat([]byte("x"), 1<<20+1), 0o644))
		},
		"same size, other content": func(t *testing.T, path string) {
			b, err := os.ReadFile(path)
			must(t, err)
			b[len(b)/2] ^= 0x20
			must(t, os.WriteFile(path, b, 0o644))
		},
		"directory component replaced by a symlink": func(t *testing.T, path string) {
			dir := filepath.Dir(path)
			moved := dir + ".moved"
			must(t, os.Rename(dir, moved))
			must(t, os.Symlink(moved, dir))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p, rel, path := sealedPartition(t)
			a := &accountant{}
			if _, err := readWithin(t, p, rel, a, 5*time.Second); err != nil {
				t.Fatalf("before the change: %v", err)
			}
			mutate(t, path)
			_, err := readWithin(t, p, rel, a, 5*time.Second)
			switch {
			case err == nil:
				t.Fatal("a changed sealed file was read")
			case !errors.Is(err, ErrInvalid):
				t.Fatalf("not an integrity failure: %v", err)
			case errors.Is(err, os.ErrNotExist):
				t.Fatalf("a missing sealed file reported as plain not-exist: %v", err)
			}
			var re *resource.Error
			if errors.As(err, &re) {
				t.Fatalf("a changed sealed file reported as a resource limit: %v", err)
			}
			if want := reasons[name]; !strings.Contains(err.Error(), want) {
				t.Fatalf("refused for another reason (want %q): %v", want, err)
			}
			if a.reserved != a.released+1152 { // the one successful read keeps its reservation (18 x 64 bytes)
				t.Fatalf("reservation leaked: reserved %d, released %d", a.reserved, a.released)
			}
			t.Log(err)
		})
	}
}

// TestSealedReadReservationRefusal: a refused reservation on an unchanged
// sealed file is returned as the caller's own error, not as ErrInvalid,
// and the file reads normally once memory is available.
func TestSealedReadReservationRefusal(t *testing.T) {
	p, rel, _ := sealedPartition(t)
	limit := &resource.Error{Limit: "max_decode_memory", LimitBytes: 1, Observed: 2, Detail: rel}
	a := &accountant{refuse: limit}
	_, err := p.ReadBounded(rel, 1<<20, a.reserve, a.release)
	var re *resource.Error
	if !errors.As(err, &re) || errors.Is(err, ErrInvalid) {
		t.Fatalf("refused reservation: %v, want the caller's resource error and no integrity failure", err)
	}
	if a.released != 0 {
		t.Fatalf("released %d bytes that were never reserved", a.released)
	}
	a.refuse = nil
	if _, err := p.ReadBounded(rel, 1<<20, a.reserve, a.release); err != nil {
		t.Fatalf("after memory became available: %v", err)
	}
}

// TestSealedReadChargesNothingOnFailure: Read charges the partition's own
// account only for bytes it returns; a changed file leaves nothing charged.
func TestSealedReadChargesNothingOnFailure(t *testing.T) {
	p, rel, path := sealedPartition(t)
	before := p.decoded.Used()
	must(t, os.Truncate(path, 3))
	if _, _, err := p.Read(rel); !errors.Is(err, ErrInvalid) {
		t.Fatalf("truncated sealed file: %v", err)
	}
	if after := p.decoded.Used(); after != before {
		t.Fatalf("a failed read left %d bytes charged", after-before)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestSealedReadBeyondBoundIsIntegrity: a sealed file larger than the bound
// of its kind breaks the sealed contract; it is an integrity failure, not a
// resource refusal, whatever its size at sealing.
func TestSealedReadBeyondBoundIsIntegrity(t *testing.T) {
	p, rel, _ := sealedPartition(t)
	a := &accountant{}
	_, err := p.ReadBounded(rel, 100, a.reserve, a.release)
	var re *resource.Error
	if err == nil || !errors.Is(err, ErrInvalid) || errors.As(err, &re) || !strings.Contains(err.Error(), "beyond") {
		t.Fatalf("sealed file beyond its bound: %v, want an integrity failure naming the bound", err)
	}
	if a.reserved != 0 {
		t.Fatalf("reserved %d bytes for a refused file", a.reserved)
	}
}

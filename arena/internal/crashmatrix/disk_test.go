package crashmatrix

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// dnode is one inode of the crash-consistent disk model. A directory has a
// live entry table and a durable one (the table as of its last SyncDir); a
// file has live content and durable content (as of its last Sync).
type dnode struct {
	dir     bool
	data    []byte
	durData []byte
	kids    map[string]*dnode
	durKids map[string]*dnode
}

func newDirNode() *dnode {
	return &dnode{dir: true, kids: map[string]*dnode{}, durKids: map[string]*dnode{}}
}

// disk mirrors a real temporary directory. The real directory always holds
// the live state, so fsseam reads go straight to the OS. The model only
// decides what survives PowerLoss.
//
// Durability rules (POSIX, no filesystem-specific ordering assumed):
//   - a file's content is durable only as of its last Sync;
//   - a directory entry (create, rename in, remove, mkdir) is durable only
//     once that directory is SyncDir'ed;
//   - an inode is reachable after PowerLoss only through durable entries.
//
// Real fsyncs are skipped: durability is decided by the model.
type disk struct {
	mu   sync.Mutex
	base string
	root *dnode
}

func newDisk(t *testing.T) *disk {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return &disk{base: base, root: newDirNode()}
}

func (d *disk) path(elem ...string) string {
	return filepath.Join(append([]string{d.base}, elem...)...)
}

func (d *disk) parts(p string) ([]string, error) {
	rel, err := filepath.Rel(d.base, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("crashmatrix: %s is outside the modelled disk", p)
	}
	if rel == "." {
		return nil, nil
	}

	return strings.Split(rel, string(filepath.Separator)), nil
}

// lookupLocked returns the live node at p.
func (d *disk) lookupLocked(p string) (*dnode, error) {
	parts, err := d.parts(p)
	if err != nil {
		return nil, err
	}
	n := d.root
	for _, part := range parts {
		next, ok := n.kids[part]
		if !ok || !n.dir {
			return nil, fmt.Errorf("crashmatrix: model has no %s", p)
		}
		n = next
	}

	return n, nil
}

func (d *disk) parentLocked(p string) (*dnode, string, error) {
	parent, err := d.lookupLocked(filepath.Dir(p))
	if err != nil {
		return nil, "", err
	}
	if !parent.dir {
		return nil, "", fmt.Errorf("crashmatrix: %s is not a directory", filepath.Dir(p))
	}

	return parent, filepath.Base(p), nil
}

// PowerLoss discards everything that was not durable and rewrites the real
// directory from the durable image.
func (d *disk) PowerLoss(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()

	seen := map[*dnode]bool{}
	var restore func(n *dnode)
	restore = func(n *dnode) {
		if seen[n] {
			return
		}
		seen[n] = true
		if !n.dir {
			n.data = append([]byte(nil), n.durData...)

			return
		}
		n.kids = make(map[string]*dnode, len(n.durKids))
		for name, k := range n.durKids {
			n.kids[name] = k
		}
		for _, k := range n.kids {
			restore(k)
		}
	}
	restore(d.root)

	entries, err := os.ReadDir(d.base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(d.base, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	d.writeLive(t, d.base, d.root)
}

// clone returns an independent disk with the same live and durable state.
func (d *disk) clone(t *testing.T) *disk {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()

	copies := map[*dnode]*dnode{}
	var cp func(n *dnode) *dnode
	cp = func(n *dnode) *dnode {
		if c, ok := copies[n]; ok {
			return c
		}
		c := &dnode{dir: n.dir, data: append([]byte(nil), n.data...), durData: append([]byte(nil), n.durData...)}
		copies[n] = c
		if n.dir {
			c.kids, c.durKids = map[string]*dnode{}, map[string]*dnode{}
			for name, k := range n.kids {
				c.kids[name] = cp(k)
			}
			for name, k := range n.durKids {
				c.durKids[name] = cp(k)
			}
		}

		return c
	}
	nd := newDisk(t)
	nd.root = cp(d.root)
	nd.writeLive(t, nd.base, nd.root)

	return nd
}

func (d *disk) writeLive(t *testing.T, dir string, n *dnode) {
	t.Helper()
	for name, k := range n.kids {
		p := filepath.Join(dir, name)
		if k.dir {
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			d.writeLive(t, p, k)

			continue
		}
		if err := os.WriteFile(p, k.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// checkMirror fails if the real directory and the live model diverge.
func (d *disk) checkMirror(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()

	var walk func(dir string, n *dnode)
	walk = func(dir string, n *dnode) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("mirror: %v", err)
		}
		var real []string
		for _, e := range entries {
			real = append(real, e.Name())
		}
		var model []string
		for name := range n.kids {
			model = append(model, name)
		}
		sort.Strings(real)
		sort.Strings(model)
		if strings.Join(real, "\x00") != strings.Join(model, "\x00") {
			t.Fatalf("mirror %s: disk %v, model %v", dir, real, model)
		}
		for name, k := range n.kids {
			p := filepath.Join(dir, name)
			if k.dir {
				walk(p, k)

				continue
			}
			b, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(b, k.data) {
				t.Fatalf("mirror %s: content differs (%v)", p, err)
			}
		}
	}
	walk(d.base, d.root)
}

// snapshot returns the live bytes of every regular file below dir, keyed by
// path relative to dir.
func snapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			out[rel] = b
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func sameSnapshot(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || !bytes.Equal(v, w) {
			return false
		}
	}

	return true
}

// view is one process's fsseam.FS over the disk. Every mutating operation is
// an effect of the process's crash plan; once the process is dead nothing,
// not even a read, succeeds.
type view struct {
	d    *disk
	plan *crashPlan
}

var _ fsseam.FS = view{}

func (d *disk) view(plan *crashPlan) fsseam.FS { return view{d: d, plan: plan} }

func (v view) effect(kind fsseam.Kind, p string) error {
	rel, _ := filepath.Rel(v.d.base, p)

	return v.plan.effect(string(kind) + " " + rel)
}

func (v view) MkdirAll(p string, perm os.FileMode) error {
	if err := v.effect(fsseam.OpMkdirAll, p); err != nil {
		return err
	}
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	if err := os.MkdirAll(p, perm); err != nil {
		return err
	}
	parts, err := v.d.parts(p)
	if err != nil {
		return err
	}
	n := v.d.root
	for _, part := range parts {
		next, ok := n.kids[part]
		if !ok {
			next = newDirNode()
			n.kids[part] = next
		}
		n = next
	}

	return nil
}

func (v view) CreateTemp(dir, pattern string) (fsseam.File, error) {
	if err := v.effect(fsseam.OpCreateTemp, filepath.Join(dir, pattern)); err != nil {
		return nil, err
	}
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	parent, err := v.d.lookupLocked(dir)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	n := &dnode{}
	parent.kids[filepath.Base(f.Name())] = n

	return &vfile{f: f, n: n, v: v}, nil
}

func (v view) Rename(oldpath, newpath string) error {
	if err := v.effect(fsseam.OpRename, newpath); err != nil {
		return err
	}
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	from, oldName, err := v.d.parentLocked(oldpath)
	if err != nil {
		return err
	}
	to, newName, err := v.d.parentLocked(newpath)
	if err != nil {
		return err
	}
	if err := os.Rename(oldpath, newpath); err != nil {
		return err
	}
	n := from.kids[oldName]
	delete(from.kids, oldName)
	to.kids[newName] = n

	return nil
}

func (v view) SyncDir(dir string) error {
	if err := v.effect(fsseam.OpSyncDir, dir); err != nil {
		return err
	}
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	n, err := v.d.lookupLocked(dir)
	if err != nil {
		return err
	}
	n.durKids = make(map[string]*dnode, len(n.kids))
	for name, k := range n.kids {
		n.durKids[name] = k
	}

	return nil
}

func (v view) Remove(p string) error {
	if err := v.effect(fsseam.OpRemove, p); err != nil {
		return err
	}
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	parent, name, err := v.d.parentLocked(p)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil {
		return err
	}
	delete(parent.kids, name)

	return nil
}

func (v view) ReadFile(p string) ([]byte, error) {
	if err := v.plan.alive(); err != nil {
		return nil, err
	}

	return fsseam.OS{}.ReadFile(p)
}

func (v view) ReadDir(dir string) ([]os.DirEntry, error) {
	if err := v.plan.alive(); err != nil {
		return nil, err
	}

	return fsseam.OS{}.ReadDir(dir)
}

func (v view) Lstat(p string) (os.FileInfo, error) {
	if err := v.plan.alive(); err != nil {
		return nil, err
	}

	return fsseam.OS{}.Lstat(p)
}

type vfile struct {
	f *os.File
	n *dnode
	v view
}

func (f *vfile) Name() string { return f.f.Name() }

func (f *vfile) Write(p []byte) (int, error) {
	if err := f.v.effect(fsseam.OpWrite, f.f.Name()); err != nil {
		return 0, err
	}
	f.v.d.mu.Lock()
	defer f.v.d.mu.Unlock()
	n, err := f.f.Write(p)
	f.n.data = append(f.n.data, p[:n]...)

	return n, err
}

func (f *vfile) Sync() error {
	if err := f.v.effect(fsseam.OpSync, f.f.Name()); err != nil {
		return err
	}
	f.v.d.mu.Lock()
	defer f.v.d.mu.Unlock()
	f.n.durData = append([]byte(nil), f.n.data...)

	return nil
}

func (f *vfile) Close() error {
	err := f.v.effect(fsseam.OpClose, f.f.Name())
	// A dead process's descriptors close with it.
	if cerr := f.f.Close(); err == nil {
		err = cerr
	}

	return err
}

// The disk model must have teeth: exactly the POSIX-durable operations
// survive PowerLoss.
func TestDiskModelDurability(t *testing.T) {
	d := newDisk(t)
	fs := d.view(newPlan(0))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Fully published into a synced directory whose own entry is synced.
	must(fs.MkdirAll(d.path("a"), 0o700))
	must(fs.SyncDir(d.base))
	must(fsseam.Publish(fs, d.path("a"), d.path("a", "durable"), ".t.", []byte("one")))
	// Removal (below) never synced.
	must(fsseam.Publish(fs, d.path("a"), d.path("a", "removed"), ".x.", []byte("five")))
	// Content never synced, entry synced.
	g, err := fs.CreateTemp(d.path("a"), ".v.*")
	must(err)
	_, err = g.Write([]byte("three"))
	must(err)
	must(g.Close())
	must(fs.Rename(g.Name(), d.path("a", "unsynced-content")))
	must(fs.SyncDir(d.path("a")))
	must(fs.Remove(d.path("a", "removed")))
	// Renamed in, directory never synced afterwards.
	f, err := fs.CreateTemp(d.path("a"), ".u.*")
	must(err)
	_, err = f.Write([]byte("two"))
	must(err)
	must(f.Sync())
	must(f.Close())
	must(fs.Rename(f.Name(), d.path("a", "unsynced-entry")))
	// A directory whose parent entry was never synced, with a synced file.
	must(fs.MkdirAll(d.path("b"), 0o700))
	must(fsseam.Publish(fs, d.path("b"), d.path("b", "orphan"), ".w.", []byte("four")))
	d.checkMirror(t)

	d.PowerLoss(t)
	d.checkMirror(t)

	got := snapshot(t, d.base)
	want := map[string][]byte{
		filepath.Join("a", "durable"):          []byte("one"),
		filepath.Join("a", "unsynced-content"): {},
		filepath.Join("a", "removed"):          []byte("five"),
	}
	if !sameSnapshot(got, want) {
		t.Fatalf("after power loss %q, want %q", got, want)
	}
}

// A dead process can neither mutate nor read the disk.
func TestDeadProcessTouchesNothing(t *testing.T) {
	d := newDisk(t)
	plan := newPlan(2)
	fs := d.view(plan)
	if err := fs.MkdirAll(d.path("a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fs.SyncDir(d.base); !errors.Is(err, errCrashed) {
		t.Fatalf("effect 2 = %v, want crash", err)
	}
	if _, err := fs.ReadDir(d.base); !errors.Is(err, errCrashed) {
		t.Fatalf("read after crash = %v", err)
	}
	if err := fs.MkdirAll(d.path("b"), 0o700); !errors.Is(err, errCrashed) {
		t.Fatalf("mutation after crash = %v", err)
	}
	if plan.effects() != 1 || !plan.isDead() {
		t.Fatalf("plan %d effects, dead %v", plan.effects(), plan.isDead())
	}
	d.checkMirror(t)
}

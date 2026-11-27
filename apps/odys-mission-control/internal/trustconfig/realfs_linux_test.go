//go:build linux && (amd64 || arm64)

package trustconfig

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

var nobody = ServerIdentity{UID: 65534, GIDs: []uint32{65534}}

// TestRealDescriptors exercises the real openat/fstatat/fstat path in a
// scratch directory: symlinks are never followed (files or directories),
// FIFOs never block, and hard links and modes are read from the
// descriptor. The temporary directory's world-writable, sticky ancestor
// stops the walk, which is why /tmp can never be a trust root.
func TestRealDescriptors(t *testing.T) {
	base := t.TempDir()
	write := func(name string, mode os.FileMode) {
		p := filepath.Join(base, name)
		if err := os.WriteFile(p, []byte("{}"), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, mode)
	}
	write("plain.json", 0o644)
	write("groupw.json", 0o664)
	write("linked.json", 0o644)
	mustOK(t, os.Symlink("plain.json", filepath.Join(base, "link.json")))
	mustOK(t, os.Symlink(".", filepath.Join(base, "linkdir")))
	mustOK(t, syscall.Mkfifo(filepath.Join(base, "pipe.json"), 0o644))
	mustOK(t, os.Link(filepath.Join(base, "linked.json"), filepath.Join(base, "hard.json")))
	d := openReal(t, base)
	defer d.close()

	if _, err := d.openFile("link.json"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("symlinked file opened: %v", err)
	}
	// O_DIRECTORY|O_NOFOLLOW reports a symlink as ENOTDIR: refused either way
	if _, err := d.openDir("linkdir"); err == nil || !(strings.Contains(err.Error(), "symlink") || strings.Contains(err.Error(), "not a directory")) {
		t.Errorf("symlinked directory opened: %v", err)
	}
	if m, err := d.lstat("link.json"); err != nil || m.mode&os.ModeSymlink == 0 {
		t.Errorf("fstatat followed a symlink: %v %v", m.mode, err)
	}
	_, err := readChecked(d, "pipe.json", nobody)
	wantCode(t, "FIFO (opened without blocking)", err, CodeCustody)
	_, err = readChecked(d, "hard.json", nobody)
	wantCode(t, "hard link", err, CodeCustody)
	_, err = readChecked(d, "groupw.json", nobody)
	wantCode(t, "group-writable", err, CodeCustody)
	_, err = readChecked(d, "link.json", nobody)
	wantCode(t, "symlinked file", err, CodeCustody)

	_, err = walk(osFS{}, base, nobody)
	wantCode(t, "walk below the temporary directory", err, CodeCustody)
	if strings.HasPrefix(base, "/tmp/") && (err == nil || !strings.Contains(err.Error(), "/tmp: writable by group or others")) {
		t.Errorf("walk did not stop at /tmp: %v", err)
	}
	_, err = Load(base, RoleBrain, nobody, release.Production(), now)
	wantCode(t, "Load below the temporary directory", err, CodeCustody)
}

// TestRealRootOwnedCustody builds a disposable root-owned trust directory
// beneath trusted ancestors (/var/lib: root-owned, not writable by others)
// and checks positive and negative custody on the real filesystem. It
// needs root to create root-owned files: the gate runs it as root.
func TestRealRootOwnedCustody(t *testing.T) {
	td := rootOwnedTrustDir(t)
	files := map[string][]byte{FileDeployment: []byte("{}"), FileKeyset: []byte("{}"), FileApprovalAnchor: []byte("{}")}
	installReal(t, td, files, map[string][]byte{"rel-test-0001.json": []byte("{}")}, map[string][]byte{"rel-test-0001.eval.json": []byte("{}")})

	d, err := walk(osFS{}, td, nobody)
	if err != nil {
		t.Fatalf("root-owned trust directory refused: %v", err)
	}
	if err := checkInventory(d, nobody); err != nil {
		t.Fatalf("root-owned inventory refused: %v", err)
	}
	if b, err := readChecked(d, FileKeyset, nobody); err != nil || string(b) != "{}" {
		t.Fatalf("root-owned 0644 file refused: %v", err)
	}
	// the Brain account cannot read the 0640 root:odys-eval binding, and
	// does not need to: inventory custody passed without opening it
	rd, err := openCheckedDir(d, DirReleases, nobody)
	if err != nil {
		t.Fatal(err)
	}
	_, err = readChecked(rd, "rel-test-0001.eval.json", nobody)
	wantCode(t, "Brain account reads the evaluator binding", err, CodeCustody)
	rd.close()
	d.close()

	refusals := []struct {
		name string
		do   func() (undo func())
		code release.Code
	}{
		{"group-writable file", func() func() {
			p := filepath.Join(td, FileKeyset)
			mustOK(t, os.Chmod(p, 0o664))
			return func() { _ = os.Chmod(p, 0o644) }
		}, CodeCustody},
		{"file owned by the server account", func() func() {
			p := filepath.Join(td, FileKeyset)
			mustOK(t, os.Chown(p, int(nobody.UID), 0))
			return func() { _ = os.Chown(p, 0, 0) }
		}, CodeCustody},
		{"hard-linked file", func() func() {
			p := filepath.Join(td, "releases", "rel-test-0002.json")
			mustOK(t, os.Link(filepath.Join(td, FileKeyset), p))
			return func() { _ = os.Remove(p) }
		}, CodeCustody},
		{"symlinked inventory file", func() func() {
			p := filepath.Join(td, FileApprovalAnchor)
			orig, err := os.ReadFile(p)
			mustOK(t, err)
			mustOK(t, os.Remove(p))
			mustOK(t, os.Symlink(FileKeyset, p))
			return func() { _ = os.Remove(p); installReal(t, td, map[string][]byte{FileApprovalAnchor: orig}, nil, nil) }
		}, CodeCustody},
		{"unexpected entry", func() func() {
			p := filepath.Join(td, "deployment.json.bak")
			mustOK(t, os.WriteFile(p, []byte("{}"), 0o644))
			return func() { _ = os.Remove(p) }
		}, CodeInventory},
		{"group-writable trust directory", func() func() {
			mustOK(t, os.Chmod(td, 0o775))
			return func() { _ = os.Chmod(td, 0o755) }
		}, CodeCustody},
		{"setuid file", func() func() {
			p := filepath.Join(td, FileKeyset)
			mustOK(t, os.Chmod(p, 0o644|os.ModeSetuid))
			return func() { _ = os.Chmod(p, 0o644) }
		}, CodeCustody},
	}
	for _, r := range refusals {
		undo := r.do()
		_, err := realCustody(td)
		undo()
		wantCode(t, r.name, err, r.code)
		if _, err := realCustody(td); err != nil {
			t.Fatalf("%s: not restored: %v", r.name, err)
		}
	}
	// a symlinked trust directory is refused at the walk
	link := td + "-link"
	mustOK(t, os.Symlink(filepath.Base(td), link))
	t.Cleanup(func() { _ = os.Remove(link) })
	_, err = walk(osFS{}, link, nobody)
	wantCode(t, "symlinked trust directory", err, CodeCustody)
}

func realCustody(td string) (bool, error) {
	d, err := walk(osFS{}, td, nobody)
	if err != nil {
		return false, err
	}
	defer d.close()

	return true, checkInventory(d, nobody)
}

// rootOwnedTrustDir creates a disposable, root-owned 0755 directory below
// /var/lib and removes it after the test. Only a directory this test
// created is ever removed.
func rootOwnedTrustDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root to create a root-owned trust directory (the gate runs this as root)")
	}
	td, err := os.MkdirTemp("/var/lib", "odys-trustconfig-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if strings.HasPrefix(td, "/var/lib/odys-trustconfig-test-") {
			_ = os.RemoveAll(td)
		}
	})
	mustOK(t, os.Chmod(td, 0o755))

	return td
}

// installReal writes the trust directory with production modes: shared
// files root:root 0644, the evaluator-only approval anchor and bindings
// root:<evalGID> 0640.
func installReal(t *testing.T, td string, top, releases, bindings map[string][]byte) {
	t.Helper()
	rel := filepath.Join(td, DirReleases)
	if err := os.Mkdir(rel, 0o755); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	mustOK(t, os.Chmod(rel, 0o755))
	put := func(p string, b []byte, mode os.FileMode, gid int) {
		_ = os.Remove(p)
		mustOK(t, os.WriteFile(p, b, mode))
		mustOK(t, os.Chown(p, 0, gid))
		mustOK(t, os.Chmod(p, mode))
	}
	for n, b := range top {
		if n == FileApprovalAnchor { // evaluator-only
			put(filepath.Join(td, n), b, 0o640, evalGID)
			continue
		}
		put(filepath.Join(td, n), b, 0o644, 0)
	}
	for n, b := range releases {
		put(filepath.Join(rel, n), b, 0o644, 0)
	}
	for n, b := range bindings {
		put(filepath.Join(rel, n), b, 0o640, evalGID)
	}
}

func openReal(t *testing.T, p string) osDir {
	t.Helper()
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	return osDir{fd: fd}
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

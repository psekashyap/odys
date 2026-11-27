package internal_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestPrivDirLibrary (review T-1/T-2/T-4): scripts/lib/privdir.sh gives the
// root-run scripts a private working directory and a cleanup that removes
// only what the run created. Each case runs the library in bash.
func TestPrivDirLibrary(t *testing.T) {
	lib := filepath.Join(testkit.ModuleRoot(), "scripts", "lib", "privdir.sh")
	if _, err := os.Stat(lib); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, script string, env ...string) (string, error) {
		t.Helper()
		cmd := exec.Command("bash", "-c", `set -u; PRIVDIR_REPO="$REPO" . "$LIB"; `+script)
		cmd.Env = append(os.Environ(), "LIB="+lib, "REPO="+filepath.Dir(filepath.Dir(testkit.ModuleRoot())))
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()

		return string(out), err
	}
	t.Run("default is a fresh private directory", func(t *testing.T) {
		tmp := t.TempDir()
		out, err := run(t, `d=""; private_dir d odys-ptest || exit 1; stat -c '%a' "$d"; [[ "$d" == "$TMPDIR"/odys-ptest.* ]] && echo under-tmpdir; safe_rm "$d" && [[ ! -e "$d" ]] && echo removed`, "TMPDIR="+tmp)
		if err != nil || !strings.Contains(out, "700\nunder-tmpdir\nremoved") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("an absent override is created 0700; an empty 0700 one is accepted", func(t *testing.T) {
		tmp := t.TempDir()
		out, err := run(t, `d="$TMPDIR/new"; private_dir d x || exit 1; stat -c '%a' "$d"; mkdir -m 0700 "$TMPDIR/empty"; e="$TMPDIR/empty"; private_dir e x || exit 1; echo accepted`, "TMPDIR="+tmp)
		if err != nil || !strings.Contains(out, "700\naccepted") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	for name, tc := range map[string]struct {
		setup, dir, want string
	}{
		"not empty":         {`mkdir -m 0700 "$TMPDIR/d"; : >"$TMPDIR/d/f"`, `$TMPDIR/d`, "is not empty"},
		"wrong mode":        {`mkdir -m 0755 "$TMPDIR/d"`, `$TMPDIR/d`, "has mode 755"},
		"symlink":           {`mkdir -m 0700 "$TMPDIR/real"; ln -s "$TMPDIR/real" "$TMPDIR/d"`, `$TMPDIR/d`, "is a symlink"},
		"a file":            {`: >"$TMPDIR/d"`, `$TMPDIR/d`, "is not a directory"},
		"relative":          {``, `relative/path`, "must be an absolute path"},
		"dot-dot":           {``, `$TMPDIR/../x`, "must not contain .."},
		"missing parent":    {``, `$TMPDIR/no/such/parent`, "its parent does not exist"},
		"inside repo":       {``, `$REPO/apps/odys-mission-control/privdir-test-never-created`, "lies inside the repository"},
		"writable ancestor": {`mkdir -m 0777 "$TMPDIR/open"`, `$TMPDIR/open/d`, "writable by group or others"},
		"foreign owner":     {`mkdir -m 0700 "$TMPDIR/d"; chown 65534 "$TMPDIR/d"`, `$TMPDIR/d`, "is owned by uid 65534"},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			if name == "foreign owner" && os.Getuid() != 0 {
				t.Skip("needs root to chown")
			}
			tmp := t.TempDir()
			out, err := run(t, tc.setup+"\n"+`d="`+tc.dir+`"; if private_dir d x; then echo ACCEPTED; exit 0; fi; echo refused-ok`, "TMPDIR="+tmp)
			if err != nil || strings.Contains(out, "ACCEPTED") || !strings.Contains(out, tc.want) {
				t.Fatalf("%v\n%s", err, out)
			}
			if name == "inside repo" {
				if _, err := os.Stat(filepath.Join(testkit.ModuleRoot(), "privdir-test-never-created")); err == nil {
					t.Fatal("a refused directory was created inside the repository")
				}
			}
		})
	}
	t.Run("safe_rm removes only what the run created", func(t *testing.T) {
		tmp := t.TempDir()
		out, err := run(t, `mkdir -m 0700 "$TMPDIR/foreign"; : >"$TMPDIR/foreign/keep"
if safe_rm "$TMPDIR/foreign"; then echo REMOVED-FOREIGN; fi
d=""; private_dir d odys-ptest || exit 1
rm -r "$d"; ln -s "$TMPDIR/foreign" "$d"
if safe_rm "$d"; then echo REMOVED-THROUGH-SYMLINK; fi
[[ -e "$TMPDIR/foreign/keep" ]] && echo foreign-intact
rm "$d"; mkdir -m 0700 "$d"; safe_rm "$d" && [[ ! -e "$d" ]] && echo own-removed`, "TMPDIR="+tmp)
		if err != nil || strings.Contains(out, "REMOVED") || !strings.Contains(out, "foreign-intact\nown-removed") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}

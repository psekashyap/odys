package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// The four Day-5 operator scripts, tested against the real Go binaries built
// with the running toolchain and against a stub that records its argv.

var scriptsDir = filepath.Join("..", "..", "..", "scripts", "day5")

var scripts = []string{"arena-list.sh", "inspect-episode.sh", "inspect-truth.sh", "verify-archive.sh"}

var (
	buildOnce sync.Once
	binDir    string
	buildErr  error
)

// binaries builds episode-inspect and episode-archive once per test binary.
func binaries(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		binDir, buildErr = os.MkdirTemp("", "day5-bin-")
		if buildErr != nil {
			return
		}
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", binDir+string(os.PathSeparator),
			"./cmd/episode-inspect", "./cmd/episode-archive")
		cmd.Dir = filepath.Join("..", "..")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			buildErr = err
			binDir = out.String()
		}
	})
	if buildErr != nil {
		t.Fatalf("build binaries: %v\n%s", buildErr, binDir)
	}

	return binDir
}

func TestMain(m *testing.M) {
	code := m.Run()
	if binDir != "" && buildErr == nil {
		_ = os.RemoveAll(binDir)
	}
	os.Exit(code)
}

type result struct {
	code           int
	stdout, stderr string
}

func script(t *testing.T, env []string, name string, args ...string) result {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(scriptsDir, name)}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}

	return result{code, o.String(), e.String()}
}

func realBins(t *testing.T) []string {
	dir := binaries(t)

	return []string{"EPISODE_INSPECT_BIN=" + filepath.Join(dir, "episode-inspect"), "EPISODE_ARCHIVE_BIN=" + filepath.Join(dir, "episode-archive")}
}

func TestScriptsAreStrictAndCompact(t *testing.T) {
	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !reflect.DeepEqual(names, []string{"arena-list.sh", "inspect-episode.sh", "inspect-truth.sh", "verify-archive.sh"}) {
		t.Fatalf("scripts/day5 holds %v, want exactly the four operator scripts", names)
	}
	for _, name := range scripts {
		p := filepath.Join(scriptsDir, name)
		if out, err := exec.Command("bash", "-n", p).CombinedOutput(); err != nil {
			t.Errorf("%s: syntax: %v %s", name, err, out)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if !strings.HasPrefix(src, "#!/usr/bin/env bash\n") || !strings.Contains(src, "\nset -euo pipefail\n") {
			t.Errorf("%s: missing shebang or strict options", name)
		}
		var code []string
		for _, line := range strings.Split(src, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") {
				code = append(code, line)
			}
		}
		for _, banned := range []*regexp.Regexp{
			regexp.MustCompile(`\beval\b`), regexp.MustCompile(`\bsha256sum\b|\bshasum\b|\bopenssl\b`),
			regexp.MustCompile(`\btar\b|\bzstd\b|\bjq\b`), regexp.MustCompile(`\$\*|\$@[^"]|set -x`),
		} {
			if banned.MatchString(strings.Join(code, "\n")) {
				t.Errorf("%s matches %s", name, banned)
			}
		}
		if info, err := os.Stat(p); err != nil || info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable", name)
		}
	}
}

func TestScriptsRejectMissingArgumentsAndBinaries(t *testing.T) {
	for _, name := range scripts {
		n := 2
		if name == "arena-list.sh" {
			n = 1
		}
		for _, args := range [][]string{nil, make([]string, n), append(make([]string, n), "extra")} {
			if args != nil {
				for i := range args {
					if i < n-1 || len(args) > n {
						args[i] = "x"
					}
				}
			}
			r := script(t, nil, name, args...)
			if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "usage:") {
				t.Errorf("%s %q: exit %d stdout %q stderr %q", name, args, r.code, r.stdout, r.stderr)
			}
		}
		args := []string{"root", "id"}[:n]
		r := script(t, []string{"EPISODE_INSPECT_BIN=/nonexistent/episode-inspect", "EPISODE_ARCHIVE_BIN=/nonexistent/episode-archive"}, name, args...)
		if r.code != 127 || r.stdout != "" {
			t.Errorf("%s with no binary: exit %d stdout %q", name, r.code, r.stdout)
		}
	}
}

// stub is an executable that records its argv, one argument per line.
func stub(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, "stub")
	src := "#!/usr/bin/env bash\nset -euo pipefail\nprintf '%s\\n' \"$@\" > " + "'" + log + "'\n"
	if err := os.WriteFile(bin, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, log
}

func TestScriptsPassExactlyTheirModeAndArgumentsVerbatim(t *testing.T) {
	root, id := "/tmp/store with spaces/and 'quotes'", "ep;touch PWNED $(id) *"
	cwd := t.TempDir()
	for name, want := range map[string][]string{
		"inspect-episode.sh": {"--brain-safe", root, id},
		"inspect-truth.sh":   {"--evaluator", root, id},
		"verify-archive.sh":  {"verify", root, id},
		"arena-list.sh":      {"list", root},
	} {
		bin, log := stub(t)
		args := want[1:]
		cmd := exec.Command("bash", append([]string{filepath.Join(mustAbs(t, scriptsDir), name)}, args...)...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "EPISODE_INSPECT_BIN="+bin, "EPISODE_ARCHIVE_BIN="+bin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", name, err, out)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s passed %q, want %q", name, got, want)
		}
	}
	if entries, _ := os.ReadDir(cwd); len(entries) != 0 {
		t.Fatalf("an argument was evaluated: %v", entries)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func TestScriptsAgainstRealArchives(t *testing.T) {
	fx := newFixture(t) // the store root contains spaces
	env := realBins(t)

	// arena-list: compact status, no truth.
	r := script(t, env, "arena-list.sh", fx.root)
	if r.code != 0 || !strings.Contains(r.stdout, idHealthy+"\tFINALIZED\t"+fx.results[idHealthy].Archive.ArchiveSHA256+"\tCOMPLETE") ||
		!strings.Contains(r.stdout, idCorrupt+"\tCORRUPT") || !strings.Contains(r.stdout, idGuarded+"\tINCOMPLETE") {
		t.Fatalf("arena-list: %+v", r)
	}
	for _, v := range privileged(fx) {
		if strings.Contains(r.stdout, v) || strings.Contains(r.stderr, v) {
			t.Fatalf("arena-list exposes %q", v)
		}
	}

	// inspect-episode: brain-safe only.
	r = script(t, env, "inspect-episode.sh", fx.root, idFaulted)
	var brain map[string]json.RawMessage
	if r.code != 0 || r.stderr != "" || json.Unmarshal([]byte(r.stdout), &brain) != nil || len(brain) != 3 ||
		string(brain["mode"]) != `"brain-safe"` {
		t.Fatalf("inspect-episode: %+v", r)
	}
	for _, v := range []string{faultID, fx.results[idFaulted].TruthSeal.String(), `"truth":`, `"manifest":`, string("FAULTED")} {
		if strings.Contains(r.stdout, v) {
			t.Fatalf("inspect-episode exposes %q", v)
		}
	}

	// inspect-truth: evaluator only, with the privileged banner on stderr.
	r = script(t, env, "inspect-truth.sh", fx.root, idFaulted)
	var ev struct {
		Mode      string `json:"mode"`
		TruthSeal string `json:"truth_seal"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &ev) != nil || ev.Mode != "evaluator" ||
		ev.TruthSeal != fx.results[idFaulted].TruthSeal.String() || !strings.Contains(r.stderr, "PRIVILEGED") {
		t.Fatalf("inspect-truth: code %d mode %q stderr %q", r.code, ev.Mode, r.stderr)
	}

	// verify-archive: verified SHA, non-zero on every failure.
	r = script(t, env, "verify-archive.sh", fx.root, idFaulted)
	if r.code != 0 || !strings.Contains(r.stdout, "archive_sha256: "+fx.results[idFaulted].Archive.ArchiveSHA256+"\n") ||
		!strings.HasSuffix(r.stdout, "result: VERIFIED\n") {
		t.Fatalf("verify-archive: %+v", r)
	}
	for id, code := range map[string]string{idCorrupt: "corrupt_archive", idGuarded: "not_finalized", "ep-missing": "not_finalized"} {
		r = script(t, env, "verify-archive.sh", fx.root, id)
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, code) {
			t.Errorf("verify-archive %s: %+v", id, r)
		}
		r = script(t, env, "inspect-episode.sh", fx.root, id)
		if r.code != 1 || r.stdout != "" {
			t.Errorf("inspect-episode %s: %+v", id, r)
		}
	}
}

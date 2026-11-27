package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

const (
	idHealthy  = "ep-arch-0001"
	idFaulted  = "ep-arch-0002"
	idCorrupt  = "ep-arch-0003"
	idGuarded  = "ep-arch-0004"
	faultID    = actuator.ActuatorRedisLatency
	storeSpace = "episode store with spaces"
)

type fixture struct {
	root    string
	results map[string]episodeharness.Result
}

// newFixture fills a store (under a path with spaces) with harness episodes:
// E1 cleaned up to COMPLETE, E2 with no envelope, a corrupted E2 and an E2
// whose commit guard is back in place (not finalized).
func newFixture(t *testing.T) fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), storeSpace)
	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	fx := fixture{root: root, results: map[string]episodeharness.Result{}}
	e2 := func() (episodeharness.Scenario, error) { return episodeharness.NewE2(harnesstest.Choice(faultID)) }
	for id, build := range map[string]func() (episodeharness.Scenario, error){
		idHealthy: episodeharness.NewE1, idFaulted: e2, idCorrupt: e2, idGuarded: e2,
	} {
		fx.results[id] = runHarness(t, store, build, id)
	}

	env := harnesstest.NewEnvironment(harnesstest.NewScaledClock(250))
	if _, err := episodeharness.Cleanup(context.Background(), store, fx.results[idHealthy].Sealed, env.Destroy); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "episodes", idCorrupt, "archive.tar.zst")
	b, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(archive, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "episodes", idGuarded, "FINALIZING"), []byte("finalizing\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return fx
}

func runHarness(t *testing.T, store *episodestore.LocalStore, build func() (episodeharness.Scenario, error), id string) episodeharness.Result {
	t.Helper()
	clock := harnesstest.NewScaledClock(250)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		if d.ID == faultID {
			d.Qualification = fault.Qualified // test-only qualification
		}
		if err := reg.Register(d, r.New(aenv)); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := build()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := episodeharness.Runner{Registry: reg, Journal: journal, Store: store, Env: env, Clock: clock}.
		Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: 830000003})
	if err != nil || !res.Finalized() {
		t.Fatalf("harness run %s: %v", id, err)
	}

	return res
}

func invoke(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := run(args, &o, &e)

	return code, o.String(), e.String()
}

// Values that exist only on the evaluator side.
func privileged(fx fixture) []string {
	out := []string{faultID, "HEALTHY", "FAULTED", `"truth"`, "outcome", `"validity"`, "RECOVERED", "arena.evaluator",
		string(harnesstest.RefCartCache), harnesstest.HostileEnvValue, harnesstest.WorldGen, "brain"}
	for _, r := range fx.results {
		out = append(out, r.TruthSeal.String())
	}

	return out
}

func TestListShowsCompactStatusOnly(t *testing.T) {
	fx := newFixture(t)
	code, out, errOut := invoke("list", fx.root)
	if code != exitOK || errOut != "" {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	want := []string{
		"EPISODE\tARCHIVE\tARCHIVE_SHA256\tRUN_ENVELOPE",
		idHealthy + "\tFINALIZED\t" + fx.results[idHealthy].Archive.ArchiveSHA256 + "\t" + string(episode.EnvelopeComplete),
		idFaulted + "\tFINALIZED\t" + fx.results[idFaulted].Archive.ArchiveSHA256 + "\t-",
		idCorrupt + "\tCORRUPT\t-\t-",
		idGuarded + "\tINCOMPLETE\t-\t-",
	}
	if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("list output\n%s\nwant\n%s", out, strings.Join(want, "\n"))
	}
	for _, v := range append(privileged(fx), "truth", "seal") {
		if strings.Contains(out, v) {
			t.Fatalf("list output holds %q", v)
		}
	}
}

func TestVerifyChecksEverythingAndFailsClosed(t *testing.T) {
	fx := newFixture(t)
	code, out, errOut := invoke("verify", fx.root, idFaulted)
	if code != exitOK || errOut != "" {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	want := "episode_id: " + idFaulted + "\ncompletion: AUTHORITATIVE\narchive_sha256: " +
		fx.results[idFaulted].Archive.ArchiveSHA256 + "\narchive_structure: VALID\ntruth_seal: VERIFIED\nresult: VERIFIED\n"
	if out != want {
		t.Fatalf("verify output %q", out)
	}
	for _, v := range privileged(fx) {
		if strings.Contains(out, v) {
			t.Fatalf("verify output holds %q", v)
		}
	}

	for id, wantCode := range map[string]string{idCorrupt: "corrupt_archive", idGuarded: "not_finalized", "ep-none": "not_finalized", "../x": "invalid_episode"} {
		code, out, errOut := invoke("verify", fx.root, id)
		if code != exitFailed || out != "" || errOut != "episode-archive: verify: "+wantCode+"\n" {
			t.Errorf("%s: exit %d stdout %q stderr %q", id, code, out, errOut)
		}
	}
}

func TestBadCommandLinesAndMissingStores(t *testing.T) {
	for _, args := range [][]string{nil, {"list"}, {"verify", "x"}, {"list", "a", "b"}, {"inspect", "a", "b"}, {"--evaluator", "a", "b"}} {
		if code, out, _ := invoke(args...); code != exitUsage || out != "" {
			t.Errorf("%v: exit %d stdout %q", args, code, out)
		}
	}
	missing := filepath.Join(t.TempDir(), "no-store")
	if code, _, _ := invoke("list", missing); code != exitFailed {
		t.Errorf("missing store: exit %d", code)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Error("list created a store at a mistyped root")
	}
}

// The list and verify surfaces reach nothing but the archive SHA of the
// evaluator reader, and there is no tar/hash code in the command.
func TestStructuralSurface(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		for _, banned := range []string{`"archive/tar"`, `"crypto/sha256"`, `"github.com/klauspost/compress/zstd"`, "/evaluator\"", "/brainview\""} {
			if strings.Contains(imp.Path.Value, strings.Trim(banned, `"`)) {
				t.Errorf("imports %s", imp.Path.Value)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			switch s.Sel.Name {
			case "Truth", "TruthSeal", "OutcomeJSON", "BrainViewJSON", "Observation", "Manifest", "Meta", "OpenBrain":
				t.Errorf("uses %s", s.Sel.Name)
			}
		}

		return true
	})
	rt := reflect.TypeOf(listRow{})
	var fields []string
	for i := 0; i < rt.NumField(); i++ {
		if rt.Field(i).Type.Kind() != reflect.String {
			t.Errorf("listRow.%s is not a string", rt.Field(i).Name)
		}
		fields = append(fields, rt.Field(i).Name)
	}
	if !reflect.DeepEqual(fields, []string{"EpisodeID", "Archive", "ArchiveSHA256", "RunEnvelope"}) {
		t.Errorf("listRow fields %v", fields)
	}
}

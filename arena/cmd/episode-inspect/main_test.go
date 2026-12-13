package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

const (
	epID = "ep-inspect-0001"

	sentinelProviderRef = "postgresql/orders-db"
	sentinelFault       = "F-REDIS-LATENCY"
	sentinelCache       = "cache-a"
	sentinelRawTrace    = "HOSTILE-RAW-TRACE-PEER"
	sentinelSeedWorld   = "424242"
	sentinelSeedEpisode = "737373"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func ctxT(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	return c
}

func sealedTruth(t *testing.T, id string) evaluator.SealedTruth {
	t.Helper()
	tr, err := evaluator.NewTruth(evaluator.TruthInput{
		EpisodeID: id,
		Plan: episode.EpisodePlan{
			ID:                "plan-" + id,
			Arm:               episode.ArmFaulted,
			Traffic:           trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 20, BurstDuration: 10 * time.Second, BurstPeriod: time.Minute},
			ObservationWindow: 10 * time.Minute,
			Relationship:      episode.RelationshipIndependent,
			Faults: []episode.FaultSchedule{
				{FaultID: sentinelFault, Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired},
				{FaultID: "F-PG-LOCK-CONTENTION", Offset: time.Minute, TTL: 3 * time.Minute, Expected: episode.ExpectedPermitted},
			},
		},
		Bindings: map[string]evaluator.FaultBinding{
			sentinelFault: {
				Target:       evaluator.FaultTarget{Service: "svc-cart", Slot: "d1", ProviderKind: provider.KindRedis, ProviderRef: "redis/cache-a"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"latency_ms": 200, "jitter_ms": 5, "ttl_s": 120},
			},
			"F-PG-LOCK-CONTENTION": {
				Target:       evaluator.FaultTarget{Service: "svc-orders", Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: sentinelProviderRef},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"hold_ms": 5000, "rows": 3},
			},
		},
		Seeds: evaluator.Seeds{World: 424242, Episode: 737373},
		World: evaluator.WorldIdentity{
			WorldBundleSHA256: strings.Repeat("a", 64),
			WorldTruthSHA256:  strings.Repeat("b", 64),
			GeneratorSHA:      "gen-0f3c",
		},
		Slots: map[string]config.SlotGroundTruth{
			"svc-orders": {Calls: map[string]string{"c0": "svc-cart"}, Datastores: map[string]string{"d0": "orders-db"}},
			"svc-cart":   {Datastores: map[string]string{"d0": "cart-db", "d1": sentinelCache}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := evaluator.Seal(tr)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func archivedEpisode(t *testing.T, id string) episode.SealedEpisode {
	t.Helper()
	sched, err := episode.NewInterventionScheduler()
	if err != nil {
		t.Fatal(err)
	}
	ep, err := episode.NewEpisode(id, sched)
	if err != nil {
		t.Fatal(err)
	}
	adv := func(states ...episode.EpisodeState) {
		for _, s := range states {
			if err := ep.Advance(s); err != nil {
				t.Fatalf("advance %s: %v", s, err)
			}
		}
	}
	adv(episode.EpisodeMaterialized, episode.EpisodeDeploying, episode.EpisodeReady, episode.EpisodeWarming,
		episode.EpisodeBaselineCaptured, episode.EpisodeTruthSealed, episode.EpisodeObserving)
	if err := ep.StartInterventions(ctxT(t), func(context.Context, *episode.FaultLifecycle) error { return nil }); err != nil {
		t.Fatal(err)
	}
	<-ep.Scheduler().RecoveryPhaseReached()
	adv(episode.EpisodeRecoveryObserving)
	<-ep.Scheduler().Done()
	adv(episode.EpisodeValidating)
	if _, err := ep.Validate(); err != nil {
		t.Fatal(err)
	}
	adv(episode.EpisodeArchiving, episode.EpisodeArchived)
	sealed, err := ep.Seal()
	if err != nil {
		t.Fatal(err)
	}

	return sealed
}

func fixture(t *testing.T, id string) episodestore.Input {
	t.Helper()
	truth := sealedTruth(t, id)
	res := func(id string) evaluator.FaultResult {
		return evaluator.FaultResult{
			FaultID: id, Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryRecovered,
			AppliedAt: t0.Add(time.Minute), RemovedAt: t0.Add(3 * time.Minute),
		}
	}
	outcome, err := evaluator.DeriveOutcome(truth, []evaluator.FaultResult{res(sentinelFault), res("F-PG-LOCK-CONTENTION")})
	if err != nil {
		t.Fatal(err)
	}
	view, err := brainview.Build(brainview.Input{Window: brainview.Window{Start: t0, End: t0.Add(10 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}

	return episodestore.Input{
		Sealed:    archivedEpisode(t, id),
		BrainView: view,
		Truth:     truth,
		Outcome:   outcome,
		Observations: episodestore.Observations{
			Logs:    []byte(`{"raw":"logs"}`),
			Traces:  []byte(`{"raw":"traces","peer":"` + sentinelRawTrace + `"}`),
			Metrics: []byte(`{"raw":"metrics"}`),
		},
	}
}

// finalized builds a finalized archive in a fresh store root.
func finalized(t *testing.T) (root string, in episodestore.Input) {
	t.Helper()
	root = t.TempDir()
	s, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	in = fixture(t, epID)
	if _, err := s.Finalize(ctxT(t), in); err != nil {
		t.Fatal(err)
	}

	return root, in
}

func invoke(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)

	return code, o.String(), e.String()
}

func epDir(root string) string { return filepath.Join(root, "episodes", epID) }

func TestEpisodeInspectRoundTrip(t *testing.T) {
	root, in := finalized(t)
	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("brain-safe", func(t *testing.T) {
		code, out, errOut := invoke("--brain-safe", root, epID)
		if code != exitOK || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &top); err != nil {
			t.Fatalf("stdout is not JSON: %v", err)
		}
		if len(top) != 3 || top["mode"] == nil || top["episode_id"] == nil || top["brain_view"] == nil {
			t.Fatalf("brain-safe keys = %v, want exactly mode, episode_id, brain_view", keys(top))
		}
		var got brainSafeOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got.Mode != "brain-safe" || got.EpisodeID != epID {
			t.Fatalf("header = %q %q", got.Mode, got.EpisodeID)
		}
		want, err := json.Marshal(in.BrainView)
		if err != nil {
			t.Fatal(err)
		}
		gotView, _ := json.Marshal(got.BrainView)
		if !bytes.Equal(gotView, want) {
			t.Fatalf("brain_view differs from archived BrainView:\n got %s\nwant %s", gotView, want)
		}
		ba, err := store.OpenBrain(epID)
		if err != nil {
			t.Fatal(err)
		}
		if viaReader, _ := json.Marshal(ba.BrainView()); !bytes.Equal(gotView, viaReader) {
			t.Fatal("brain_view differs from OpenBrain result")
		}
	})

	t.Run("hostile leakage", func(t *testing.T) {
		_, out, errOut := invoke("--brain-safe", root, epID)
		ea, err := store.OpenEvaluator(epID)
		if err != nil {
			t.Fatal(err)
		}
		hostile := []string{
			sentinelProviderRef, "redis/cache-a", sentinelFault, "F-PG-LOCK-CONTENTION", sentinelCache, "cart-db", "orders-db",
			sentinelRawTrace, sentinelSeedWorld, sentinelSeedEpisode, "gen-0f3c", strings.Repeat("a", 64),
			ea.TruthSeal().String(), strings.TrimPrefix(ea.TruthSeal().String(), "sha256:"), ea.ArchiveSHA256(),
			string(ea.Truth().Canonical()), string(ea.OutcomeJSON()),
			"FAULTED", "plan-" + epID, "evaluator", "truth", "outcome", "verdict", "manifest",
			"idempotency", "recovery_intent", "provider", "slot", "arm", "seed", "expected",
			"evaluator/truth.json", "observation/", "meta/episode.json", "archive.tar.zst", "COMPLETE",
		}
		for _, h := range hostile {
			if strings.Contains(out, h) || strings.Contains(errOut, h) {
				t.Errorf("brain-safe output leaks %q", h)
			}
		}
	})

	t.Run("evaluator", func(t *testing.T) {
		code, out, errOut := invoke("--evaluator", root, epID)
		if code != exitOK || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		var got evaluatorOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout is not JSON: %v", err)
		}
		ea, err := store.OpenEvaluator(epID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Mode != "evaluator" || got.EpisodeID != epID {
			t.Fatalf("header = %q %q", got.Mode, got.EpisodeID)
		}
		if got.TruthSeal == "" || got.TruthSeal != ea.TruthSeal().String() {
			t.Fatalf("truth seal = %q, want %q", got.TruthSeal, ea.TruthSeal())
		}
		compact := func(b []byte) []byte {
			var c bytes.Buffer
			if err := json.Compact(&c, b); err != nil {
				t.Fatal(err)
			}

			return c.Bytes()
		}
		if !bytes.Equal(compact(got.Truth), ea.Truth().Canonical()) {
			t.Fatal("truth differs from evaluator reader")
		}
		if !bytes.Equal(compact(got.Outcome), ea.OutcomeJSON()) || len(got.Outcome) == 0 {
			t.Fatal("outcome differs from evaluator reader")
		}
		if !bytes.Equal(compact(got.BrainView), ea.BrainViewJSON()) {
			t.Fatal("brain view differs from evaluator reader")
		}
		if got.ArchiveSHA256 != ea.ArchiveSHA256() || !reflect.DeepEqual(got.Manifest, ea.Manifest()) || !reflect.DeepEqual(got.Meta, ea.Meta()) {
			t.Fatal("integrity details differ from evaluator reader")
		}
		tr, _ := ea.Observation(episodestore.PlaneTraces)
		if !bytes.Equal(got.Observations.Traces, tr) || !strings.Contains(string(tr), sentinelRawTrace) {
			t.Fatal("trace observation differs from evaluator reader")
		}
		if !strings.Contains(out, sentinelProviderRef) || !strings.Contains(out, ea.TruthSeal().String()) {
			t.Fatal("evaluator output lacks truth material")
		}
	})

	t.Run("deterministic bytes", func(t *testing.T) {
		for _, mode := range []string{"--brain-safe", "--evaluator"} {
			_, a, _ := invoke(mode, root, epID)
			for i := 0; i < 3; i++ {
				if _, b, _ := invoke(mode, root, epID); a != b || a == "" {
					t.Fatalf("%s output is not stable", mode)
				}
			}
		}
	})
}

func keys(m map[string]json.RawMessage) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}

	return k
}

func TestCLIRejectsBadCommandLines(t *testing.T) {
	root, _ := finalized(t)
	for name, args := range map[string][]string{
		"no mode":         {root, epID},
		"both modes":      {"--brain-safe", "--evaluator", root, epID},
		"unknown flag":    {"--brain-safe", "--raw", root, epID},
		"verbose flag":    {"--brain-safe", "--verbose", root, epID},
		"member flag":     {"--evaluator", "--member=evaluator/truth.json", root, epID},
		"explicit false":  {"--brain-safe=false", "--evaluator=false", root, epID},
		"missing id":      {"--brain-safe", root},
		"extra argument":  {"--brain-safe", root, epID, "extra"},
		"no arguments":    {},
		"mode name value": {"--brain-safe=evaluator", root, epID},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := invoke(args...)
			if code != exitUsage || out != "" || errOut == "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, errOut)
			}
		})
	}
}

func TestCLIFailsClosedOnUnfinalizedOrDamagedArchives(t *testing.T) {
	both := func(t *testing.T, root, id string, wantErr string) {
		t.Helper()
		for _, mode := range []string{"--brain-safe", "--evaluator"} {
			code, out, errOut := invoke(mode, root, id)
			if code != exitArchive || out != "" {
				t.Fatalf("%s: code=%d stdout=%q", mode, code, out)
			}
			if strings.TrimSpace(errOut) != "episode-inspect: "+wantErr {
				t.Fatalf("%s: stderr = %q, want code %s", mode, errOut, wantErr)
			}
		}
	}

	t.Run("nonexistent episode", func(t *testing.T) {
		root, _ := finalized(t)
		both(t, root, "ep-nope", "not_finalized")
	})
	t.Run("invalid episode id", func(t *testing.T) {
		root, _ := finalized(t)
		both(t, root, "../"+epID, "invalid_episode")
	})
	t.Run("FINALIZING present", func(t *testing.T) {
		root, _ := finalized(t)
		if err := os.WriteFile(filepath.Join(epDir(root), "FINALIZING"), []byte("finalizing\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		both(t, root, epID, "not_finalized")
	})
	t.Run("COMPLETE missing", func(t *testing.T) {
		root, _ := finalized(t)
		if err := os.Remove(filepath.Join(epDir(root), "COMPLETE")); err != nil {
			t.Fatal(err)
		}
		both(t, root, epID, "not_finalized")
	})
	t.Run("corrupted archive", func(t *testing.T) {
		root, _ := finalized(t)
		p := filepath.Join(epDir(root), "archive.tar.zst")
		b := readFile(t, p)
		b[len(b)/2] ^= 0xff
		writeFile(t, p, b)
		both(t, root, epID, "corrupt_archive")
	})
	t.Run("archive sha mismatch", func(t *testing.T) {
		root, _ := finalized(t)
		writeFile(t, filepath.Join(epDir(root), "archive.sha256"), []byte(strings.Repeat("0", 64)+"  archive.tar.zst\n"))
		both(t, root, epID, "corrupt_archive")
	})
	t.Run("malformed sidecar", func(t *testing.T) {
		root, _ := finalized(t)
		writeFile(t, filepath.Join(epDir(root), "archive.sha256"), []byte("garbage"))
		both(t, root, epID, "corrupt_archive")
	})
	t.Run("bad completion marker", func(t *testing.T) {
		root, _ := finalized(t)
		writeFile(t, filepath.Join(epDir(root), "COMPLETE"), []byte("{not json"))
		both(t, root, epID, "corrupt_archive")
	})
	t.Run("truncated archive", func(t *testing.T) {
		root, _ := finalized(t)
		p := filepath.Join(epDir(root), "archive.tar.zst")
		writeFile(t, p, readFile(t, p)[:20])
		both(t, root, epID, "corrupt_archive")
	})
}

// A truth seal that is bad inside an otherwise self-consistent archive
// (manifest, archive SHA, sidecar and marker all recomputed) must fail the
// evaluator mode. Brain-safe fails too: the episode-store reader verifies the whole
// archive before releasing the BrainView.
func TestBadTruthSealFailsEvaluatorMode(t *testing.T) {
	// Control: re-forging with the genuine seal must still be accepted, so
	// the rejection below is attributable to the seal alone.
	ctlRoot, ctlIn := finalized(t)
	forgeSeal(t, ctlRoot, ctlIn.Truth.Seal().String())
	if code, _, errOut := invoke("--evaluator", ctlRoot, epID); code != exitOK {
		t.Fatalf("forger is not self-consistent: code=%d stderr=%q", code, errOut)
	}

	root, _ := finalized(t)
	forgeSeal(t, root, "sha256:"+strings.Repeat("0", 64))

	code, out, errOut := invoke("--evaluator", root, epID)
	if code != exitArchive || out != "" || strings.TrimSpace(errOut) != "episode-inspect: corrupt_archive" {
		t.Fatalf("evaluator: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, _ := invoke("--brain-safe", root, epID); code != exitArchive || out != "" {
		t.Fatalf("brain-safe accepted a bad seal: code=%d", code)
	}
}

func TestBrainSafeCannotBeCoercedIntoEvaluatorOutput(t *testing.T) {
	root, _ := finalized(t)
	_, want, _ := invoke("--brain-safe", root, epID)
	for _, args := range [][]string{
		{"--brain-safe", "--evaluator=false", root, epID},
		{"--brain-safe=true", root, epID},
		{"--brain-safe", "--", root, epID},
		{"--brain-safe", root, epID + "/../" + epID},
	} {
		code, out, _ := invoke(args...)
		if code == exitOK && out != want {
			t.Errorf("args %v produced different output", args)
		}
		if strings.Contains(out, `"truth"`) || strings.Contains(out, `"outcome"`) {
			t.Errorf("args %v produced evaluator material", args)
		}
	}
	t.Setenv("EPISODE_INSPECT_MODE", "evaluator")
	if _, out, _ := invoke("--brain-safe", root, epID); out != want {
		t.Fatal("environment changed brain-safe output")
	}
}

// ---- structural separation ----

func parseFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[n] = f
	}

	return files
}

func selectorUses(f *ast.File) map[string]bool {
	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			uses[s.Sel.Name] = true
		}

		return true
	})

	return uses
}

func importsOf(f *ast.File) []string {
	var out []string
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		out = append(out, p)
	}

	return out
}

func TestStructuralSeparation(t *testing.T) {
	files := parseFiles(t)
	if len(files) != 3 {
		t.Fatalf("command has %d source files, want exactly main.go, brain.go, evaluator.go", len(files))
	}

	brain, eval, mainF := files["brain.go"], files["evaluator.go"], files["main.go"]
	for _, p := range importsOf(brain) {
		if strings.HasSuffix(p, "/evaluator") || strings.HasSuffix(p, "/fault/controlstate") || strings.HasSuffix(p, "/fault/provider") {
			t.Errorf("brain.go imports privileged package %s", p)
		}
	}
	bu, eu, mu := selectorUses(brain), selectorUses(eval), selectorUses(mainF)
	if !bu["OpenBrain"] || bu["OpenEvaluator"] {
		t.Error("brain-safe path must call OpenBrain and never OpenEvaluator")
	}
	if !eu["OpenEvaluator"] || eu["OpenBrain"] {
		t.Error("evaluator path must call OpenEvaluator")
	}
	if mu["OpenBrain"] || mu["OpenEvaluator"] {
		t.Error("main.go must not open archives itself")
	}
	// No generic reader anywhere; the Brain-safe file touches no evaluator
	// accessor.
	for name, uses := range map[string]map[string]bool{"brain.go": bu, "evaluator.go": eu, "main.go": mu} {
		for _, banned := range []string{"ReadAll", "ReadMember", "ReadFile", "Open", "ReadDir"} {
			if uses[banned] {
				t.Errorf("%s uses %s", name, banned)
			}
		}
	}
	for _, banned := range []string{"Observation", "Manifest", "OutcomeJSON", "Truth", "TruthSeal", "Meta", "ArchiveSHA256", "BrainViewJSON"} {
		if bu[banned] {
			t.Errorf("brain.go uses evaluator accessor %s", banned)
		}
	}

	// No generic archive reader and no exported surface.
	for name, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() {
					t.Errorf("%s exports func %s", name, d.Name.Name)
				}
				n := strings.ToLower(d.Name.Name)
				if strings.Contains(n, "readall") || strings.Contains(n, "readmember") || strings.Contains(n, "rawarchive") {
					t.Errorf("%s defines generic reader %s", name, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.IsExported() {
						t.Errorf("%s exports type %s", name, ts.Name.Name)
					}
				}
			}
		}
	}

	// The Brain-safe output type reaches no evaluator/store-metadata type.
	seen := map[reflect.Type]bool{}
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		if seen[rt] {
			return
		}
		seen[rt] = true
		if p := rt.PkgPath(); strings.HasSuffix(p, "/evaluator") || strings.HasSuffix(p, "/episodestore") ||
			strings.HasSuffix(p, "/episode") || strings.HasSuffix(p, "/fault/controlstate") || strings.HasSuffix(p, "/fault/provider") {
			t.Errorf("brain-safe output type reaches %s.%s", p, rt.Name())
		}
		switch rt.Kind() {
		case reflect.Struct:
			for i := 0; i < rt.NumField(); i++ {
				walk(rt.Field(i).Type)
			}
		case reflect.Slice, reflect.Array, reflect.Ptr:
			walk(rt.Elem())
		case reflect.Map:
			walk(rt.Key())
			walk(rt.Elem())
		case reflect.Interface:
			t.Errorf("brain-safe output type contains interface %s", rt)
		}
	}
	walk(reflect.TypeOf(brainSafeOutput{}))
	if rt := reflect.TypeOf(brainSafeOutput{}); rt.NumField() != 3 {
		t.Errorf("brainSafeOutput has %d fields, want 3", rt.NumField())
	}
}

// ---- archive forging (test-only) ----

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func writeFile(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// forgeSeal rewrites evaluator/truth.seal and the manifest, then recomputes
// archive SHA, sidecar and completion marker, so only the seal is wrong.
func forgeSeal(t *testing.T, root, seal string) {
	t.Helper()
	dir := epDir(root)
	zr, err := zstd.NewReader(bytes.NewReader(readFile(t, filepath.Join(dir, "archive.tar.zst"))))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	zr.Close()

	type member struct {
		name string
		body []byte
	}
	var ms []member
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		ms = append(ms, member{h.Name, b})
	}
	for i, m := range ms {
		if m.name == episodestore.EntryTruthSeal {
			ms[i].body = []byte(seal)
		}
	}
	for i, m := range ms {
		if m.name != episodestore.EntryManifest {
			continue
		}
		var man episodestore.Manifest
		if err := json.Unmarshal(m.body, &man); err != nil {
			t.Fatal(err)
		}
		man.TruthSeal = seal
		for j, e := range man.Entries {
			for _, x := range ms {
				if x.name == e.Path {
					man.Entries[j].Size = int64(len(x.body))
					man.Entries[j].SHA256 = sha(x.body)
				}
			}
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(man); err != nil {
			t.Fatal(err)
		}
		ms[i].body = bytes.TrimRight(buf.Bytes(), "\n")
	}

	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, m := range ms {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: m.name, Mode: 0o444, Size: int64(len(m.body)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(m.body)
	}
	_ = tw.Close()
	var zb bytes.Buffer
	zw, _ := zstd.NewWriter(&zb)
	_, _ = zw.Write(tb.Bytes())
	_ = zw.Close()

	archive := zb.Bytes()
	writeFile(t, filepath.Join(dir, "archive.tar.zst"), archive)
	writeFile(t, filepath.Join(dir, "archive.sha256"), []byte(sha(archive)+"  archive.tar.zst\n"))
	marker := readFile(t, filepath.Join(dir, "COMPLETE"))
	var mk map[string]any
	if err := json.Unmarshal(marker, &mk); err != nil {
		t.Fatal(err)
	}
	mk["archive_sha256"] = sha(archive)
	mk["archive_size"] = len(archive)
	mb, _ := json.Marshal(mk)
	writeFile(t, filepath.Join(dir, "COMPLETE"), mb)
}

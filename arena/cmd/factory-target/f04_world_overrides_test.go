package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The public release replaces campaign seeds derived from the private cluster identity, so fixtures recorded from
// the original seeds cannot match here. tools/check/manifest.json lists the same tests as unavailable in the export profile.
const publicSeedSkip = "the recorded world was generated from a campaign seed derived from the private cluster identity; the public release replaces that seed, so this fixture cannot match (tools/check/manifest.json, arena-go)"

// F04 bounded-lock worlds: the
// release factory-target refused every one with `unknown field "world_overrides"`.
// testdata/f04.19.targets.json is the af2ad14 planner's own prepared
// targets.json for world f04.19 (seed 8648443007283873584), copied from the
// refused plan factory/20261113T110220Z/f04/inputs (sha256 recorded in the
// release notes); its expected world bundle is the planner's and the
// executor's pin.
const (
	f04Targets = "testdata/f04.19.targets.json"
	f04Episode = "ep-5e0001825e5e5e5e5e5e"
	f04Bundle  = "b43c997634abdc4fe4a5fd1f42134bc7aa589c0ab5908ad078e5332ff5e58dbf"
)

func f04Variant(t *testing.T, edit func(world map[string]any)) string {
	t.Helper()
	raw, err := os.ReadFile(f04Targets)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc["episode"].(map[string]any)["world"].(map[string]any))
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

// The genuine bounded-lock world is judged WITH its overrides: the judged
// (and statically admitted) world is the executor's world, bundle for bundle.
func TestF04BoundedLockWorldJudgedWithItsOverrides(t *testing.T) {
	t.Skip(publicSeedSkip)
	o, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", f04Targets, "-episode-id", f04Episode)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if o.WorldBundle != f04Bundle {
		t.Fatalf("judged world %s, the planner and executor expect %s", o.WorldBundle, f04Bundle)
	}
	if o.Materialized == "" || o.Verdict == "DEPLOY_STATIC_ADMISSION_REFUSED" {
		t.Fatalf("static admission did not pass: verdict %s detail %s", o.Verdict, o.Detail)
	}
	if o.World.WorldOverrides == nil || len(o.World.WorldOverrides.LockTimeouts) == 0 || o.World.WorldOverrides.LockTimeouts[0].LockTimeoutMs != 400 {
		t.Fatalf("the output does not carry the judged overrides: %+v", o.World.WorldOverrides)
	}
	joined := strings.Join(o.EpisodeArgs, " ")
	if !strings.Contains(joined, "-world-overrides") || !strings.Contains(joined, `"lock_timeout_ms":400`) {
		t.Fatalf("episode deploy args lack the overrides: %s", joined)
	}
	// the same seed WITHOUT the overrides is a different world: they are applied, never ignored
	bare, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", f04Variant(t, func(w map[string]any) { delete(w, "world_overrides") }),
		"-episode-id", f04Episode)
	if code != 0 {
		t.Fatalf("bare world: exit %d: %s", code, stderr)
	}
	if bare.WorldBundle == "" || bare.WorldBundle == f04Bundle {
		t.Fatalf("the overrides did not change the judged world (%s)", bare.WorldBundle)
	}
}

// Strict decoding is kept at every depth, plus the deploy parser's rules.
func TestF04WorldOverridesStrict(t *testing.T) {
	ov := func(w map[string]any) map[string]any { return w["world_overrides"].(map[string]any) }
	cases := map[string]func(w map[string]any){
		"unknown top-level field":     func(w map[string]any) { w["surprise"] = 1 },
		"unknown overrides field":     func(w map[string]any) { ov(w)["surprise"] = 1 },
		"unknown lock_timeouts field": func(w map[string]any) { ov(w)["lock_timeouts"].([]any)[0].(map[string]any)["surprise"] = 1 },
		"unknown edge field": func(w map[string]any) {
			ov(w)["edge_policies"].(map[string]any)["edges"].([]any)[0].(map[string]any)["surprise"] = 1
		},
		"wrong schema": func(w map[string]any) { ov(w)["schema"] = "arena.worldgen.world-overrides.v2" },
		"empty block": func(w map[string]any) {
			w["world_overrides"] = map[string]any{"schema": "arena.worldgen.world-overrides.v1"}
		},
		"malformed type": func(w map[string]any) { ov(w)["lock_timeouts"] = "400" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			if _, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", f04Variant(t, edit), "-episode-id", f04Episode); code == 0 {
				t.Fatalf("accepted (%s)", stderr)
			}
		})
	}
	// out-of-bounds content is refused by worldgen's own validation, never judged as another world
	for name, edit := range map[string]func(w map[string]any){
		"lock timeout 2000 ms": func(w map[string]any) { ov(w)["lock_timeouts"].([]any)[0].(map[string]any)["lock_timeout_ms"] = 2000 },
		"unknown datastore":    func(w map[string]any) { ov(w)["lock_timeouts"].([]any)[0].(map[string]any)["datastore"] = "ds-999" },
		"edge retries": func(w map[string]any) {
			ov(w)["edge_policies"].(map[string]any)["edges"].([]any)[0].(map[string]any)["retry_count"] = 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, _, code := runTool(t, "-authority", goldenAuthority, "-world", f04Variant(t, edit), "-episode-id", f04Episode)
			if code == 0 && o.WorldBundle == f04Bundle {
				t.Fatalf("an invalid override was judged as the genuine world")
			}
			if code == 0 && o.Materialized != "" {
				t.Fatalf("an invalid override passed static admission (bundle %s)", o.WorldBundle)
			}
		})
	}
}

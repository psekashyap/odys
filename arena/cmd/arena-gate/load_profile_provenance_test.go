package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D7-FV4-011: the DQ sidecar's requested load is the deployed world's own
// request, bound to the request the preflight admitted. A world without
// one (the live empty world) or with a different one produces no sidecar.
func TestD7FV4011SidecarRequiresTheAdmittedLoadProfile(t *testing.T) {
	d, ctx := factoryDeps(t, nil)
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, eligibleAt(4))
	sc, lbl := e1(t, cfg)
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
	if code != exitOK {
		t.Fatal(errOut.String())
	}
	datasetDir := d.getenv(EnvDatasetDir)

	empty := evidenceFor(t, bundle)
	empty.world = worldgen.WorldSpec{}
	other := evidenceFor(t, bundle)
	changed := *bundle.World.LoadProfile
	changed.TargetMilliRPS++
	other.world.LoadProfile = &changed

	for name, env := range map[string]fakeEvidence{"ep-f4-empty": empty, "ep-f4-other": other} {
		path, before := writtenManifest(t, datasetDir, name)
		out.Reset()
		if code := finalizeFactoryV4(run, factoryEpisode{episodeID: name, manifestPath: path, env: env}, &out, &errOut); code == exitOK ||
			!strings.Contains(out.String(), "NO_SIDECAR\tLOAD_PROFILE_PROVENANCE_MISMATCH") {
			t.Fatalf("%s: code %d %q", name, code, out.String())
		}
		if _, err := os.Stat(filepath.Join(ctx.DQSidecarRoot, "factory-v4-dq", name+".json")); err == nil {
			t.Fatalf("%s: a sidecar was written for a world that is not the admitted one", name)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Fatalf("%s: the scientific manifest changed", name)
		}
	}
}

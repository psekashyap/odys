package export

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/oracle"
)

// TestOracleSourcePins (O-2): a SEALED export accepts only an oracle built
// from the pinned arena revision and tree; a synthetic export honours
// another build (the ODYS_ORACLE_REV override) but still requires the
// binaries to match their build record, as digests of the private copy.
func TestOracleSourcePins(t *testing.T) {
	mk := func(rev, tree string) string {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		sums := map[string]string{}
		for _, b := range oracle.Binaries {
			body := []byte("#!/bin/sh\nexit 1\n")
			if err := os.WriteFile(filepath.Join(bin, b), body, 0o755); err != nil {
				t.Fatal(err)
			}
			s := sha256.Sum256(body)
			sums[b] = hex.EncodeToString(s[:])
		}
		rec := `{"schema":"odys.oracle.v1","arena_revision":"` + rev + `","arena_tree":"` + tree + `","go_version":"go1.24.7","build_flags":"-trimpath","binaries":{"episode-archive":"` + sums["episode-archive"] + `","episode-inspect":"` + sums["episode-inspect"] + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "ORACLE.json"), []byte(rec), 0o644); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	other := strings.Repeat("c", 40)
	// no slots: the identity checks run, the archive loop does not
	for name, tc := range map[string]struct {
		rev, tree string
		kind      string
		wantCode  string
		wantMsg   string
	}{
		"pinned, sealed":            {oracle.PinnedRevision, oracle.PinnedArenaTree, bundle.KindSealedExport, "", ""},
		"other revision, sealed":    {other, oracle.PinnedArenaTree, bundle.KindSealedExport, EOracleMismatch, "not the pinned"},
		"other tree, sealed":        {oracle.PinnedRevision, other, bundle.KindSealedExport, EOracleMismatch, "not the pinned"},
		"other revision, synthetic": {other, other, bundle.KindSyntheticTest, "", ""},
	} {
		prov, err := runOracle(mk(tc.rev, tc.tree), t.TempDir(), tc.kind, nil)
		if tc.wantCode == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			} else if prov.ArenaRevision != tc.rev || len(prov.Binaries) != 2 {
				t.Errorf("%s: provenance %+v", name, prov)
			}
			continue
		}
		if CodeOf(err) != tc.wantCode || !strings.Contains(err.Error(), tc.wantMsg) {
			t.Errorf("%s: %v (want %s %q)", name, err, tc.wantCode, tc.wantMsg)
		}
	}
	// a binary whose bytes differ from the build record is refused even when the source is pinned
	bin := mk(oracle.PinnedRevision, oracle.PinnedArenaTree)
	if err := os.WriteFile(filepath.Join(bin, "episode-inspect"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runOracle(bin, t.TempDir(), bundle.KindSealedExport, nil); CodeOf(err) != EOracleMismatch || !strings.Contains(err.Error(), "build record") {
		t.Fatalf("altered binary: %v", err)
	}
}

// TestOraclePinFollowsTheDecidedKind (review F1): the call site passes the
// decided kind, never the --allow-synthetic flag, to the oracle run.
func TestOraclePinFollowsTheDecidedKind(t *testing.T) {
	src, err := os.ReadFile("export.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "runOracle(o.OracleBin, p.caseRoot, kind, slots)") {
		t.Fatal("runOracle is not called with the decided kind")
	}
	if strings.Contains(string(src), "runOracle(o.OracleBin, p.caseRoot, o.AllowSynthetic") {
		t.Fatal("runOracle is called with the --allow-synthetic flag")
	}
}

// TestOracleDualCadencePin: a SEALED export of a dual-cadence archive needs
// the dual-cadence pin (r2 f38adc38): the 614ed667 binaries refuse its members
// as unknown, and are refused before they run; a 72427b7 archive accepts
// either pin. A synthetic export is not pinned.
func TestOracleDualCadencePin(t *testing.T) {
	mk := func(rev, tree string) string {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		sums := map[string]string{}
		for _, b := range oracle.Binaries {
			body := []byte("#!/bin/sh\nexit 1\n")
			if err := os.WriteFile(filepath.Join(bin, b), body, 0o755); err != nil {
				t.Fatal(err)
			}
			s := sha256.Sum256(body)
			sums[b] = hex.EncodeToString(s[:])
		}
		rec := `{"schema":"odys.oracle.v1","arena_revision":"` + rev + `","arena_tree":"` + tree + `","go_version":"go1.24.7","build_flags":"-trimpath","binaries":{"episode-archive":"` + sums["episode-archive"] + `","episode-inspect":"` + sums["episode-inspect"] + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "ORACLE.json"), []byte(rec), 0o644); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	dual := []oracleItem{{label: "episode", arenaID: "ep-00000000000000000000", dir: t.TempDir(), verified: &archive.Verified{HasBrainView5s: true}}}
	if _, err := runOracleOn(mk(oracle.PinnedRevision, oracle.PinnedArenaTree), bundle.KindSealedExport, dual); CodeOf(err) != EOracleMismatch ||
		!strings.Contains(err.Error(), "dual-cadence archive needs") {
		t.Fatalf("old pin on a dual archive: %v", err)
	}
	// the dual pin passes the identity checks (the stub binaries then fail the parity run)
	if _, err := runOracleOn(mk(oracle.DualCadencePinnedRevision, oracle.DualCadencePinnedArenaTree), bundle.KindSealedExport, dual); CodeOf(err) != EOracleMismatch ||
		strings.Contains(err.Error(), "pin") {
		t.Fatalf("dual pin on a dual archive: %v", err)
	}
	for _, rev := range [][2]string{{oracle.PinnedRevision, oracle.PinnedArenaTree}, {oracle.DualCadencePinnedRevision, oracle.DualCadencePinnedArenaTree}} {
		if _, err := runOracleOn(mk(rev[0], rev[1]), bundle.KindSealedExport, nil); err != nil {
			t.Errorf("pin %s: %v", rev[0][:8], err)
		}
	}
	if _, err := runOracleOn(mk(oracle.DualCadencePinnedRevision, oracle.PinnedArenaTree), bundle.KindSealedExport, nil); CodeOf(err) != EOracleMismatch {
		t.Errorf("a mixed revision/tree pin: %v", err)
	}
}

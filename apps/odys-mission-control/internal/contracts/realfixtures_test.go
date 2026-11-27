package contracts

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

type pointer struct {
	ID, Path, SHA256, Schema, Class, Provenance string
	SealedBy                                    string `json:"sealed_by"`
	SealFormat                                  string `json:"seal_format"`
}

func pointers(t *testing.T) []pointer {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "testsrc", "realfixtures", "POINTERS.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Schema   string    `json:"schema"`
		Note     string    `json:"note"`
		Fixtures []pointer `json:"fixtures"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || p.Schema != "odys.realfixtures.v1" {
		t.Fatalf("POINTERS.json: %v", err)
	}

	return p.Fixtures
}

// TestRealFixturesArePinnedAndSealed: each fixture still has its pinned
// bytes, and its sealing record names the same digest. seal_format says how
// the sealing record lists it: sha256sums ("<sha>  <path>" relative to the
// seal's directory), json-outputs (outputs_sha256 keyed by repository
// path), sha-listed (the digest appears in the provenance record, which
// names the original host path) or self-pinned (no sealing record exists;
// disclosed in the pointer).
func TestRealFixturesArePinnedAndSealed(t *testing.T) {
	for _, p := range pointers(t) {
		raw, err := os.ReadFile(filepath.Join(testkit.RepoRoot(), p.Path))
		if err != nil {
			t.Fatalf("%s: %v", p.ID, err)
		}
		if got := bundle.SHA256Hex(raw); got != p.SHA256 {
			t.Errorf("%s: sha256 %s, pinned %s", p.ID, got, p.SHA256)
		}
		if p.SealFormat == "self-pinned" {
			if p.SealedBy != "" || !strings.Contains(p.Provenance, "NOT pinned by any sealing record") {
				t.Errorf("%s: a self-pinned fixture must disclose that it has no seal", p.ID)
			}

			continue
		}
		seal, err := os.ReadFile(filepath.Join(testkit.RepoRoot(), p.SealedBy))
		if err != nil {
			t.Fatalf("%s: seal: %v", p.ID, err)
		}
		found := false
		switch p.SealFormat {
		case "sha256sums":
			rel, _ := filepath.Rel(filepath.Dir(filepath.Join(testkit.RepoRoot(), p.SealedBy)), filepath.Join(testkit.RepoRoot(), p.Path))
			sc := bufio.NewScanner(bytes.NewReader(seal))
			for sc.Scan() {
				f := strings.Fields(sc.Text())
				if len(f) >= 2 && f[0] == p.SHA256 && strings.TrimPrefix(f[1], "./") == filepath.ToSlash(rel) {
					found = true
				}
			}
		case "json-outputs":
			var prov struct {
				Outputs map[string]string `json:"outputs_sha256"`
			}
			found = json.Unmarshal(seal, &prov) == nil && prov.Outputs[p.Path] == p.SHA256
		case "sha-listed":
			found = bytes.Contains(seal, []byte(p.SHA256+"  "))
		default:
			t.Fatalf("%s: unknown seal_format %q", p.ID, p.SealFormat)
		}
		if !found {
			t.Errorf("%s: %s does not seal %s with %s", p.ID, p.SealedBy, p.Path, p.SHA256)
		}
	}
}

// TestRealRecordsParse: the projections ODYS serves accept the genuine
// records (the DQ v4 shape is pinned here ahead of its G2 DTO).
func TestRealRecordsParse(t *testing.T) {
	for _, p := range pointers(t) {
		raw, _ := os.ReadFile(filepath.Join(testkit.RepoRoot(), p.Path))
		switch p.Schema {
		case evalplane.CatalogueSourceSchema:
			c, err := evalplane.ProjectCatalogue(raw, evalplane.CatalogueSource{Schema: p.Schema, RepoPath: p.Path, SHA256: p.SHA256})
			if err != nil || len(c.Families) != 9 || len(c.Cases) == 0 {
				t.Errorf("%s: %v", p.ID, err)
			}
		case science.DQV4Schema:
			elig, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Join(testkit.RepoRoot(), p.Path)), "eligibility.json"))
			if err != nil {
				t.Fatal(err)
			}
			dq, err := science.VerifyDQ(raw, elig)
			if err != nil || len(dq.Requirements) < 60 || dq.StatusCounts["PASS"] != len(dq.Requirements) ||
				dq.TrainingEligibility != "ELIGIBLE" || dq.TelemetryIntegrity != "OK" {
				t.Errorf("%s: %v", p.ID, err)
			}
		case science.EligibilityV4Schema:
			// verified together with its DQ report above
		case science.DatasetManifestSchema:
			// the parser requires the producer's canonical encoding, so a
			// genuine record is accepted only if ODYS re-encodes it byte for byte
			m, err := science.DecodeDatasetManifest(raw)
			if err != nil || m.EpisodeID == "" {
				t.Errorf("%s: %v", p.ID, err)
			}
		case science.GuardLedgerSchema:
			result, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Join(testkit.RepoRoot(), p.Path)), "GUARD-RESULT.json"))
			if err != nil {
				t.Fatal(err)
			}
			g, err := science.VerifyGuard(raw, result)
			if err != nil || g.Records < 10 || len(g.Ticks) == 0 {
				t.Errorf("%s: %v", p.ID, err)
			}
		case science.GuardResultSchema, "day8-live02.abort.v1":
			// verified with the ledger it closes
		case "arena.worldgen.world-spec":
			w, err := science.DecodeWorldSpec(raw)
			if err != nil || len(w.Bindings) == 0 || len(w.EntryServices) == 0 {
				t.Errorf("%s: %v", p.ID, err)
			}
		case "day9.factory.selection-disclosure.v1":
			var s map[string]json.RawMessage
			if err := json.Unmarshal(raw, &s); err != nil || s["campaign"] == nil || s["statement"] == nil {
				t.Errorf("%s: %v", p.ID, err)
			}
		default:
			t.Errorf("%s: no parser for %s", p.ID, p.Schema)
		}
	}
}

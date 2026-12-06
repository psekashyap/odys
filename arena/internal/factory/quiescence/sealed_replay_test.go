package quiescence

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"
)

// The r3 release gate for V1 non-retroactivity (review REVIEW-GEN-D-5243357
// MAJOR-1). Every one of the 69 sealed V1 Q01 verdicts (contracts v1, v2 and
// v3, LOCAL-RESEARCH-V1) is re-evaluated by THIS tree under its own approved
// record through the production ParseTolerances path and must be
// byte-identical to the sealed Q01-VERDICT.json. The case list, each case's
// sealed verdict path and sha256, the three approved records' sha256 and the
// per-contract counts are pinned in-tree (testdata/v1-sealed-q01-replay.golden.json),
// so a mounted root that lacks a case, or whose sealed bytes differ, fails,
// and a partial root cannot pass as the gate.
//
// Hook (shared with the recipe-r3 rev 4 step run-v1-replay.sh and with D's
// q01c replay tests):
//
//	Q01_V1_REPLAY_ROOTS     the LOCAL-RESEARCH-V1 case roots (mounted read-only)
//	Q01_V1_REPLAY_APPROVED  LOCAL-RESEARCH-V1/approved (mounted read-only)
//	Q01_V1_REPLAY_REQUIRED  "1" under the release flag: absent or unreadable
//	                        roots FAIL instead of SKIP
//	ODYS_RELEASE_GATE       "1" (the shared r3 release flag, also D's q01c
//	                        replay): implies REQUIRED, roots default /roots,
//	                        approved default /approved
//	Q01_V1_REPLAY_OUT       optional: a directory for REPLAY-TABLE.json
//
// Without the roots and without the release flag the gate is skipped; the
// golden's own well-formedness is checked either way.

const v1ReplayGoldenPath = "testdata/v1-sealed-q01-replay.golden.json"

type v1ReplayGolden struct {
	Schema  string `json:"schema"`
	Source  string `json:"source"`
	Records []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"records"`
	Cases []struct {
		Case         string `json:"case"`
		Contract     string `json:"contract"`
		Outcome      string `json:"outcome"`
		Verdict      string `json:"verdict"`
		SealedSHA256 string `json:"sealed_verdict_sha256"`
		RecordSHA256 string `json:"tolerances_sha256"`
	} `json:"cases"`
	Counts map[string]int `json:"counts"`
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func loadV1ReplayGolden(t *testing.T) v1ReplayGolden {
	t.Helper()
	raw, err := os.ReadFile(v1ReplayGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var g v1ReplayGolden
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("%s: %v", v1ReplayGoldenPath, err)
	}

	return g
}

func TestV1SealedQ01ReplayGoldenIsComplete(t *testing.T) {
	g := loadV1ReplayGolden(t)
	if g.Schema != "day9.v2.q01-v1-sealed-replay-golden.v1" {
		t.Fatalf("schema %q", g.Schema)
	}
	if len(g.Records) != 3 {
		t.Fatalf("%d approved records, want 3 (v1, C12 v2, C13 v3)", len(g.Records))
	}
	recs := map[string]bool{}
	for _, r := range g.Records {
		if !hex64.MatchString(r.SHA256) || r.Path == "" || filepath.IsAbs(r.Path) {
			t.Fatalf("record %+v", r)
		}
		recs[r.SHA256] = true
	}
	if len(g.Cases) != 69 {
		t.Fatalf("%d cases, want the 69 sealed V1 Q01 verdicts", len(g.Cases))
	}
	seen, counts := map[string]bool{}, map[string]int{}
	for i, c := range g.Cases {
		switch {
		case seen[c.Case]:
			t.Fatalf("case %s twice", c.Case)
		case i > 0 && g.Cases[i-1].Case >= c.Case:
			t.Fatalf("cases not sorted at %s", c.Case)
		case !hex64.MatchString(c.SealedSHA256) || !recs[c.RecordSHA256]:
			t.Fatalf("case %+v", c)
		case c.Verdict == "" || filepath.IsAbs(c.Verdict) || filepath.Clean(c.Verdict) != c.Verdict || c.Verdict[0] == '.':
			t.Fatalf("case %s verdict path %q", c.Case, c.Verdict)
		}
		seen[c.Case] = true
		counts[c.Contract]++
	}
	want := map[string]int{ContractV1: 1, ContractV2: 42, ContractV3: 26}
	if len(counts) != len(want) || len(g.Counts) != len(want) {
		t.Fatalf("counts %v / pinned %v, want %v", counts, g.Counts, want)
	}
	for k, n := range want {
		if counts[k] != n || g.Counts[k] != n {
			t.Fatalf("contract %s: %d cases, pinned %d, want %d", k, counts[k], g.Counts[k], n)
		}
	}
}

func TestV1SealedQ01ReplayGate(t *testing.T) {
	g := loadV1ReplayGolden(t)
	if len(g.Cases) != 69 {
		t.Fatalf("the golden pins %d cases, the gate replays exactly the 69 sealed V1 Q01 verdicts", len(g.Cases))
	}
	roots, approved := os.Getenv("Q01_V1_REPLAY_ROOTS"), os.Getenv("Q01_V1_REPLAY_APPROVED")
	// ODYS_RELEASE_GATE=1 is the shared r3 release flag (also D's q01c
	// TestQ01CNonRetroactivity); it implies the required gate and the release
	// mounts /roots and /approved.
	required := os.Getenv("Q01_V1_REPLAY_REQUIRED") == "1" || os.Getenv("ODYS_RELEASE_GATE") == "1"
	if os.Getenv("ODYS_RELEASE_GATE") == "1" {
		if roots == "" {
			roots = "/roots"
		}
		if approved == "" {
			approved = "/approved"
		}
	}
	if roots == "" || approved == "" {
		if required {
			t.Fatal("V1_REPLAY_ROOTS_ABSENT: Q01_V1_REPLAY_REQUIRED=1 but Q01_V1_REPLAY_ROOTS / Q01_V1_REPLAY_APPROVED are not set: the release gate cannot pass without the sealed roots")
		}
		t.Skip("Q01_V1_REPLAY_ROOTS / Q01_V1_REPLAY_APPROVED not set (the r3 release runs this gate with Q01_V1_REPLAY_REQUIRED=1)")
	}
	for _, d := range []string{roots, approved} {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			t.Fatalf("V1_REPLAY_ROOTS_ABSENT: %s is not a readable directory (%v)", d, err)
		}
	}
	records := map[string]Tolerances{}
	for _, r := range g.Records {
		raw, err := os.ReadFile(filepath.Join(approved, r.Path))
		if err != nil {
			t.Fatalf("approved record %s: %v", r.Path, err)
		}
		if got := sha256Hex(raw); got != r.SHA256 {
			t.Fatalf("approved record %s: sha256 %s, pinned %s", r.Path, got, r.SHA256)
		}
		tol, err := ParseTolerances(raw)
		if err != nil {
			t.Fatalf("%s: %v", r.Path, err)
		}
		records[r.SHA256] = tol
	}
	type row struct {
		Case          string `json:"case"`
		Contract      string `json:"sealed_contract"`
		Outcome       string `json:"sealed_outcome"`
		SealedSHA256  string `json:"sealed_verdict_sha256"`
		ReplaySHA256  string `json:"replay_verdict_sha256"`
		ByteIdentical bool   `json:"byte_identical"`
	}
	var table []row
	same, counts := 0, map[string]int{}
	for _, c := range g.Cases {
		dir := filepath.Join(roots, c.Case)
		in, vp, err := replayInput(dir)
		if err != nil {
			t.Errorf("%s: replayInput: %v", c.Case, err)

			continue
		}
		if rel, err := filepath.Rel(dir, vp); err != nil || rel != c.Verdict {
			t.Errorf("%s: the ledger names verdict %s, pinned %s", c.Case, rel, c.Verdict)

			continue
		}
		sealed, err := os.ReadFile(vp)
		if err != nil {
			t.Errorf("%s: %v", c.Case, err)

			continue
		}
		if got := sha256Hex(sealed); got != c.SealedSHA256 {
			t.Errorf("%s: sealed verdict sha256 %s, pinned %s", c.Case, got, c.SealedSHA256)

			continue
		}
		var sv Verdict
		if err := json.Unmarshal(sealed, &sv); err != nil {
			t.Fatal(err)
		}
		if sv.TolerancesSHA256 != c.RecordSHA256 || sv.Contract != c.Contract || sv.Outcome != c.Outcome {
			t.Errorf("%s: sealed %s %s under %s, pinned %s %s under %s", c.Case, sv.Contract, sv.Outcome, sv.TolerancesSHA256, c.Contract, c.Outcome, c.RecordSHA256)

			continue
		}
		in.Tolerances, in.TolerancesSHA256 = records[c.RecordSHA256], c.RecordSHA256
		got, err := json.MarshalIndent(Evaluate(in), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		r := row{Case: c.Case, Contract: sv.Contract, Outcome: sv.Outcome, SealedSHA256: c.SealedSHA256, ReplaySHA256: sha256Hex(got), ByteIdentical: bytes.Equal(got, sealed)}
		if r.ByteIdentical {
			same++
			counts[sv.Contract]++
		} else {
			t.Errorf("%s: the %s %s replay is NOT byte-identical to the sealed verdict:\n%s", c.Case, sv.Contract, sv.Outcome, got)
		}
		table = append(table, r)
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t.Logf("V1_REPLAY_GATE replayed %d of %d pinned cases, %d byte-identical, by contract %v", len(table), len(g.Cases), same, counts)
	if same != len(g.Cases) {
		t.Errorf("V1_REPLAY_GATE FAIL: %d of %d byte-identical", same, len(g.Cases))
	} else {
		t.Logf("V1_REPLAY_GATE PASS %d/%d", same, len(g.Cases))
	}
	if out := os.Getenv("Q01_V1_REPLAY_OUT"); out != "" {
		raw, _ := json.MarshalIndent(map[string]any{"schema": "day9.v2.q01-v1-sealed-replay-table.v1", "golden": v1ReplayGoldenPath, "rows": table}, "", " ")
		if err := os.WriteFile(filepath.Join(out, "REPLAY-TABLE.json"), append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

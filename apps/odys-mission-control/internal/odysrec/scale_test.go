package odysrec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// oldRecordFileCap is the bound live campaigns outgrew (38 services wrote
// 31 009 record files).
const oldRecordFileCap = 20000

// fillDir writes n small files that each refuse on their own (an unknown
// schema) under dir/fill, spread over sub-directories as a campaign is.
func fillDir(t *testing.T, dir string, n int) {
	t.Helper()
	for i := range n {
		sub := filepath.Join(dir, "fill", fmt.Sprintf("ep-%03d", i/1000))
		if i%1000 == 0 {
			if err := os.MkdirAll(sub, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("r%05d.json", i)), []byte(`{"schema":"odys.unknown.v1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLoadAboveOldRecordCap: a records directory above the old 20 000-file
// cap loads; the bound records are verified and served as before, and every
// other file is refused one by one.
func TestLoadAboveOldRecordCap(t *testing.T) {
	if MaxRecordFiles <= oldRecordFileCap {
		t.Fatalf("MaxRecordFiles %d", MaxRecordFiles)
	}
	dir := copyDir(t, filepath.Join("testdata", "records", "bound-synthetic"), nil)
	fill := oldRecordFileCap + 1 - 7
	fillDir(t, dir, fill)
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6ReplayIndex(t)}, AllowSynthetic: true})
	ix := index(t, s)
	if len(ix.Records) != 7 || len(ix.Refusals) != fill {
		t.Fatalf("records %d refusals %d (want 7, %d)", len(ix.Records), len(ix.Refusals), fill)
	}
	for _, r := range ix.Refusals {
		if r.Code != CodeUnknownSchema {
			t.Fatalf("refusal %+v", r)
		}
	}
	a, ok := s.Decision(ctx, "dec-test-bound-synthetic-0001")
	if !ok || a.State != providers.DataSynthetic {
		t.Fatalf("%v %s", ok, a.State)
	}
	// a score cited as evidence is read again from its file and resolves
	for _, e := range a.Data.(providers.DecisionView).Evidence {
		if e.EvidenceID == "ev-5" && (e.Status != Resolved || e.SourceKind != ContractScore) {
			t.Errorf("ev-5 %+v", e)
		}
	}
	if s.IntegrityFailed() {
		t.Error("integrity failed")
	}
}

// TestRecordFileBoundStillRefuses: a directory with more record files than
// the bound is refused as a whole, before any file is read.
func TestRecordFileBoundStillRefuses(t *testing.T) {
	defer func(n int) { recordFileLimit = n }(recordFileLimit)
	recordFileLimit = 50
	dir := copyDir(t, filepath.Join("testdata", "records", "bound-synthetic"), nil)
	fillDir(t, dir, 50-7)
	load(t, Options{RecordsDir: dir, AllowSynthetic: true}) // exactly at the bound
	fillDir(t, filepath.Join(dir, "more"), 1)
	_, err := Load(Options{RecordsDir: dir, AllowSynthetic: true})
	if err == nil || !strings.Contains(err.Error(), "more than 50 record files") {
		t.Fatalf("err %v", err)
	}
}

// TestCitedRecordReReadIsVerified: features and scores keep no bytes in
// memory; one cited as evidence is read again, and a file that no longer
// hashes to what was verified resolves nothing and marks the set.
func TestCitedRecordReReadIsVerified(t *testing.T) {
	dir := copyDir(t, filepath.Join("testdata", "records", "bound-synthetic"), nil)
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6ReplayIndex(t)}, AllowSynthetic: true})
	var score *record
	for _, r := range s.records {
		if r.contract == ContractScore {
			if r.raw != nil {
				t.Fatalf("%s keeps its bytes", r.file)
			}
			score = r
		}
		if r.contract == ContractDecision && r.raw == nil {
			t.Fatal("a decision lost its bytes")
		}
	}
	if got := s.resolveRecord(score, []string{"/status"}); got["/status"].Status != Resolved || s.IntegrityFailed() {
		t.Fatalf("%+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, score.file), []byte(`{"status":"SCORED"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.resolveRecord(score, []string{"/status"}); got["/status"].Status != SourceIntegrityFailed || !s.IntegrityFailed() {
		t.Fatalf("%+v", got)
	}
}

// TestDuplicateRecordIDRefused: of two verified records with one contract
// and id, the second (walk order) is refused.
func TestDuplicateRecordIDRefused(t *testing.T) {
	dir := copyDir(t, filepath.Join("testdata", "records", "bound-synthetic"), nil)
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6ReplayIndex(t)}, AllowSynthetic: true})
	var fr *record
	for _, r := range s.records {
		if r.contract == ContractFeatures {
			fr = r
		}
	}
	// the same id with another seal: admit sees it after the original
	dup := &record{file: "zz.json", contract: fr.contract, id: fr.id, sha: strings.Repeat("0", 64)}
	s.admit(checked{r: dup, raw: []byte("{}")})
	if codes := refusalCodes(s); codes["zz.json"] != CodeDuplicateID {
		t.Fatalf("%v", codes)
	}
}

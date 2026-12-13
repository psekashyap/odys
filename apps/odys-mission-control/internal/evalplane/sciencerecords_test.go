package evalplane

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sciFixture = "../odysrec/testdata/science/synthetic-incident"
const sciEp = "ep-5e0000045e5e5e5e5e5e"

func sciLookup(eps map[string]string) EpisodeLookup {
	return func(ep string) (string, bool) { s, ok := eps[ep]; return s, ok }
}

func copyFixture(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(sciFixture, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(sciFixture, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestScienceRecordsServedAsRecordedAndBoundToEpisodes(t *testing.T) {
	sc, err := LoadScience(sciFixture, sciLookup(map[string]string{sciEp: "SYNTHETIC"}))
	if err != nil {
		t.Fatal(err)
	}
	set := sc.Set()
	if len(set.Steps) != 1 || len(set.Refusals) != 0 || sc.state != "SYNTHETIC" {
		t.Fatalf("steps %d refusals %+v state %s", len(set.Steps), set.Refusals, sc.state)
	}
	st := set.Steps[0]
	if st.Origin != "synthetic-fixture" || !st.Criteria || len(st.Episodes) != 1 {
		t.Fatalf("step %+v", st)
	}
	e := st.Episodes[0]
	if e.Q1 != "VALID" || e.Q2 != "REFUSE" || e.Qualified || e.DataState != "SYNTHETIC" || len(e.Q2Criteria) != 11 {
		t.Fatalf("episode %+v", e)
	}
	if !strings.Contains(strings.Join(e.Q2Reasons, ","), "HEALTHY_CONTROL_UNAVAILABLE") {
		t.Fatalf("reasons %v", e.Q2Reasons)
	}

	// an episode without verified ODYS records on this server is refused, never served
	sc, err = LoadScience(sciFixture, sciLookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Set().Steps[0].Episodes) != 0 || len(sc.Set().Refusals) != 1 || sc.Set().Refusals[0].Code != SciCodeEpisodeMissing {
		t.Fatalf("unbound episode: %+v", sc.Set())
	}
}

func TestScienceRecordsMustHashToTheStep(t *testing.T) {
	dir := copyFixture(t)
	rp := filepath.Join(dir, "synthetic-fixture", ScienceRecordsFile)
	b, _ := os.ReadFile(rp)
	// a record that claims ADMIT and a passing qualification, without updating the step's binding
	forged := strings.Replace(strings.Replace(string(b), `"verdict": "REFUSE"`, `"verdict": "ADMIT"`, 1),
		`"reason": "QUALIFY_INSUFFICIENT_EVIDENCE", "source": "SYNTHETIC fixture (gen_science.py)", "status": "MISSING"`,
		`"reason": null, "source": "SYNTHETIC fixture (gen_science.py)", "status": "PASS"`, 1)
	if forged == string(b) {
		t.Fatal("fixture shape changed: the forgery did not apply")
	}
	if err := os.WriteFile(rp, []byte(forged), 0o600); err != nil {
		t.Fatal(err)
	}
	sc, err := LoadScience(dir, sciLookup(map[string]string{sciEp: "SYNTHETIC"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Set().Steps) != 0 || len(sc.Set().Refusals) != 1 || sc.Set().Refusals[0].Code != SciCodeRecordsMismatch {
		t.Fatalf("forged records: %+v", sc.Set())
	}

	// re-binding the step to the forged records is still refused: the step itself says REFUSE
	sp := filepath.Join(dir, "synthetic-fixture", ScienceStepFile)
	sb, _ := os.ReadFile(sp)
	h := sha256.Sum256([]byte(forged))
	var old string
	for _, l := range strings.Split(string(sb), "\n") {
		if strings.Contains(l, `"records_sha256"`) {
			old = l
		}
	}
	rebound := strings.Replace(string(sb), old, ` "records_sha256": "`+hex.EncodeToString(h[:])+`",`, 1)
	if err := os.WriteFile(sp, []byte(rebound), 0o600); err != nil {
		t.Fatal(err)
	}
	sc, err = LoadScience(dir, sciLookup(map[string]string{sciEp: "SYNTHETIC"}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(sc.Set().Steps[0].Episodes); n != 0 || sc.Set().Refusals[0].Code != SciCodeMalformed {
		t.Fatalf("step/records disagreement: %+v", sc.Set())
	}
}

func TestScienceQualifiedOnlyFromTheRecord(t *testing.T) {
	dir := copyFixture(t)
	rp := filepath.Join(dir, "synthetic-fixture", ScienceRecordsFile)
	sp := filepath.Join(dir, "synthetic-fixture", ScienceStepFile)
	b, _ := os.ReadFile(rp)
	admit := strings.Replace(strings.Replace(string(b), `"verdict": "REFUSE"`, `"verdict": "ADMIT"`, 1),
		`"reason": "QUALIFY_INSUFFICIENT_EVIDENCE", "source": "SYNTHETIC fixture (gen_science.py)", "status": "MISSING"`,
		`"reason": null, "source": "SYNTHETIC fixture (gen_science.py)", "status": "PASS"`, 1)
	h := sha256.Sum256([]byte(admit))
	sb, _ := os.ReadFile(sp)
	s := string(sb)
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, `"records_sha256"`) {
			s = strings.Replace(s, l, ` "records_sha256": "`+hex.EncodeToString(h[:])+`",`, 1)
		}
	}
	s = strings.Replace(s, `"q2": "REFUSE"`, `"q2": "ADMIT"`, 1)
	_ = os.WriteFile(rp, []byte(admit), 0o600)
	_ = os.WriteFile(sp, []byte(s), 0o600)
	sc, err := LoadScience(dir, sciLookup(map[string]string{sciEp: "SYNTHETIC"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Set().Steps) != 1 || len(sc.Set().Steps[0].Episodes) != 1 || !sc.Set().Steps[0].Episodes[0].Qualified {
		t.Fatalf("a record that says ADMIT with qualification_protocol PASS is shown QUALIFIED: %+v %+v", sc.Set().Steps, sc.Set().Refusals)
	}
}

// A failed step (status MISSING, defect D2 of 2026-11-20) names lifecycle
// records without an episode id: they are counted as unidentified MISSING
// rows, never bound and never given a verdict; only the error's class is
// served, not its text.
func TestFailedScienceStepIsShownAsMissing(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "recorded")
	_ = os.MkdirAll(d, 0o700)
	step := `{"schema": "odys.post-seal.episode-science-step.v1", "status": "MISSING", "finished_at": "2026-11-20T16:57:10Z",
 "records_sha256": null, "error": "RuntimeError: dataset_provider rc 1: tools/x.py line 3",
 "tools": {"episode_science.py": "` + strings.Repeat("ab", 32) + `"},
 "episodes": [{"episode_id": null, "lifecycle": "factory/x/EPISODE.json", "q1": "MISSING", "q2": "MISSING"}]}`
	_ = os.WriteFile(filepath.Join(d, ScienceStepFile), []byte(step), 0o600)
	sc, err := LoadScience(dir, sciLookup(map[string]string{sciEp: "REPLAY"}))
	if err != nil {
		t.Fatal(err)
	}
	s := sc.Set()
	if len(s.Refusals) != 0 || len(s.Steps) != 1 || s.Steps[0].Unidentified != 1 || len(s.Steps[0].Episodes) != 0 || s.Steps[0].ErrorClass != "RuntimeError" {
		t.Fatalf("%+v %+v", s.Steps, s.Refusals)
	}
	// a row without an episode id that claims a verdict is refused
	bad := strings.Replace(strings.Replace(step, `"q1": "MISSING"`, `"q1": "VALID"`, 1), `"status": "MISSING"`, `"status": "OK"`, 1)
	_ = os.WriteFile(filepath.Join(d, ScienceStepFile), []byte(bad), 0o600)
	sc, _ = LoadScience(dir, sciLookup(nil))
	if len(sc.Set().Steps) != 0 || sc.Set().Refusals[0].Code != SciCodeMalformed {
		t.Fatalf("unidentified verdict accepted: %+v", sc.Set())
	}
}

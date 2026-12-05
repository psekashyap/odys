package evalplane

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
)

const cardEp = "ep-5e0000045e5e5e5e5e5e"

// stampCard returns the JSON of rec with its content stamp (common.stamp).
func stampCard(t *testing.T, rec map[string]any) []byte {
	t.Helper()
	delete(rec, "content_sha256")
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	c, err := odysrec.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}
	rec["content_sha256"] = hexSHA(c)
	out, _ := json.MarshalIndent(rec, "", " ")

	return out
}

func episodeCard(ep, verdict string) map[string]any {
	return map[string]any{
		"schema": EpisodeScorecardSchema, "evaluator_version": "decision_eval-1", "episode_id": ep, "scenario": "SYNTHETIC-F06",
		"verdict": verdict, "reasons": []string{}, "evaluation_mode": "RETROSPECTIVE", "blinding": "NON_BLIND",
		"sealed_before_truth": true, "decisions": 2, "data_state": "SYNTHETIC",
		"detection": map[string]any{"verdict": "DETECTED_DURING_FAULT", "detected": true, "delay_s": 30.5, "score": 1},
		"leakage":   map[string]any{"rule": "LEAK-VERDICT-V2", "status": "PASS", "ok": true},
	}
}

func campaignCard(rows ...[3]string) map[string]any {
	detail := []map[string]any{}
	verdicts := map[string]int{}
	for _, r := range rows {
		detail = append(detail, map[string]any{"path": r[0], "episode_id": r[1], "scorecard_sha256": r[2], "verdict": "PASS"})
		verdicts["PASS"]++
	}
	return map[string]any{
		"schema": CampaignScorecardSchema, "evaluator_version": "decision_eval-1", "episodes": len(rows), "evaluable": len(rows),
		"verdicts": verdicts, "pass_rate": 1, "unreadable_scorecards": []string{}, "episodes_detail": detail,
		"blinding": map[string]int{"NON_BLIND": len(rows)},
	}
}

// writeEpisode writes <epDir>/eval-seq/INTAKE.json and <epDir>/SCORECARD.json bound to it, and returns
// the scorecard (with its content stamp).
func writeEpisode(t *testing.T, epDir string, card map[string]any) map[string]any {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(epDir, "eval-seq"), 0o700); err != nil {
		t.Fatal(err)
	}
	intake := map[string]any{"schema": IntakeSchema, "episode_id": card["episode_id"], "decisions": []any{}}
	iraw := stampCard(t, intake)
	if err := os.WriteFile(filepath.Join(epDir, IntakeFile), iraw, 0o600); err != nil {
		t.Fatal(err)
	}
	card["intake_sha256"] = intake["content_sha256"]
	card["records"] = map[string]any{"intake": map[string]any{"path": IntakeFile, "content_sha256": intake["content_sha256"], "file_sha256": hexSHA(iraw)}}
	if err := os.WriteFile(filepath.Join(epDir, EpisodeScorecardFile), stampCard(t, card), 0o600); err != nil {
		t.Fatal(err)
	}

	return card
}

// writeRun lays out <dir>/run/<ep>/SCORECARD.json (bound to its intake) and <dir>/run/CAMPAIGN-SCORECARD.json
// and returns the episode scorecard's content stamp.
func writeRun(t *testing.T, dir string) string {
	t.Helper()
	run := filepath.Join(dir, "run")
	card := writeEpisode(t, filepath.Join(run, cardEp), episodeCard(cardEp, "PASS"))
	sha := card["content_sha256"].(string)
	camp := stampCard(t, campaignCard([3]string{cardEp + "/" + EpisodeScorecardFile, cardEp, sha}))
	if err := os.WriteFile(filepath.Join(run, CampaignScorecardFile), camp, 0o600); err != nil {
		t.Fatal(err)
	}

	return sha
}

func TestScorecardsServedAsRecordedAndBoundToEpisodes(t *testing.T) {
	dir := t.TempDir()
	sha := writeRun(t, dir)
	sc, err := LoadScorecards(dir, sciLookup(map[string]string{cardEp: "REPLAY"}))
	if err != nil {
		t.Fatal(err)
	}
	set := sc.Set()
	if len(set.Episodes) != 1 || len(set.Campaigns) != 1 || len(set.Refusals) != 0 {
		t.Fatalf("%+v", set)
	}
	e := set.Episodes[0]
	// the least trusted of the bound records' state (REPLAY) and the card's own (SYNTHETIC)
	if e.EpisodeID != cardEp || e.Verdict != "PASS" || e.ContentSHA256 != sha || e.DataState != "SYNTHETIC" || e.Decisions != 2 ||
		e.File != "run/"+cardEp+"/SCORECARD.json" || !strings.Contains(string(e.Record), `"DETECTED_DURING_FAULT"`) {
		t.Fatalf("episode %+v", e)
	}
	c := set.Campaigns[0]
	if c.File != "run/CAMPAIGN-SCORECARD.json" || c.Episodes != 1 || c.Verdicts["PASS"] != 1 || c.DataState != "SYNTHETIC" ||
		c.PassRate == nil || *c.PassRate != 1 {
		t.Fatalf("campaign %+v", c)
	}
	if sc.state != "SYNTHETIC" || !hex64.MatchString(set.SetSHA256) {
		t.Fatalf("state %s set %s", sc.state, set.SetSHA256)
	}

	// an episode without verified ODYS records is refused, and so is the campaign that counts it
	sc, err = LoadScorecards(dir, sciLookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	set = sc.Set()
	if len(set.Episodes) != 0 || len(set.Campaigns) != 0 || len(set.Refusals) != 2 {
		t.Fatalf("unbound: %+v", set)
	}
	codes := map[string]string{}
	for _, r := range set.Refusals {
		codes[r.File] = r.Code
	}
	if codes["run/"+cardEp+"/SCORECARD.json"] != CardCodeEpisodeMissing || codes["run/CAMPAIGN-SCORECARD.json"] != CardCodeCampaignMismatch {
		t.Fatalf("codes %v", codes)
	}
}

func TestAScorecardWhoseStampDoesNotVerifyIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir)
	p := filepath.Join(dir, "run", cardEp, EpisodeScorecardFile)
	b, _ := os.ReadFile(p)
	forged := strings.Replace(string(b), `"verdict": "PASS"`, `"verdict": "FAIL"`, 1)
	if forged == string(b) {
		t.Fatal("fixture shape changed: the forgery did not apply")
	}
	_ = os.WriteFile(p, []byte(forged), 0o600)
	sc, err := LoadScorecards(dir, sciLookup(map[string]string{cardEp: "SYNTHETIC"}))
	if err != nil {
		t.Fatal(err)
	}
	set := sc.Set()
	if len(set.Episodes) != 0 || len(set.Campaigns) != 0 || len(set.Refusals) != 2 || set.Refusals[1].Code != CardCodeStamp {
		t.Fatalf("forged: %+v", set)
	}
}

func TestACampaignMustNameTheScorecardsBesideIt(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir)
	// a restamped campaign that names another digest for the same episode
	camp := stampCard(t, campaignCard([3]string{cardEp + "/" + EpisodeScorecardFile, cardEp, strings.Repeat("ab", 32)}))
	_ = os.WriteFile(filepath.Join(dir, "run", CampaignScorecardFile), camp, 0o600)
	sc, _ := LoadScorecards(dir, sciLookup(map[string]string{cardEp: "SYNTHETIC"}))
	if s := sc.Set(); len(s.Episodes) != 1 || len(s.Campaigns) != 0 || s.Refusals[0].Code != CardCodeCampaignMismatch {
		t.Fatalf("other digest: %+v", s)
	}
	// a path that leaves the run is malformed
	camp = stampCard(t, campaignCard([3]string{"../x/" + EpisodeScorecardFile, cardEp, strings.Repeat("ab", 32)}))
	_ = os.WriteFile(filepath.Join(dir, "run", CampaignScorecardFile), camp, 0o600)
	sc, _ = LoadScorecards(dir, sciLookup(map[string]string{cardEp: "SYNTHETIC"}))
	if s := sc.Set(); len(s.Campaigns) != 0 || s.Refusals[0].Code != CardCodeMalformed {
		t.Fatalf("escaping path: %+v", s)
	}
	// counts that disagree with the rows are malformed
	bad := campaignCard()
	bad["episodes"] = 3
	_ = os.WriteFile(filepath.Join(dir, "run", CampaignScorecardFile), stampCard(t, bad), 0o600)
	sc, _ = LoadScorecards(dir, sciLookup(map[string]string{cardEp: "SYNTHETIC"}))
	if s := sc.Set(); len(s.Campaigns) != 0 || s.Refusals[0].Code != CardCodeMalformed {
		t.Fatalf("counts: %+v", s)
	}
}

func TestAMalformedScorecardIsRefusedVisibly(t *testing.T) {
	cases := map[string]func(map[string]any){
		"another schema":     func(m map[string]any) { m["schema"] = "odys.decision-sequence-eval.5s.v1" },
		"an unknown verdict": func(m map[string]any) { m["verdict"] = "GOOD" },
		"no reasons":         func(m map[string]any) { delete(m, "reasons") },
		"a free-text reason": func(m map[string]any) { m["reasons"] = []string{"the brain was wrong"} },
		"an unknown state":   func(m map[string]any) { m["data_state"] = "LIVE_NOT_VERIFIED" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			card := episodeCard(cardEp, "PASS")
			edit(card)
			_ = os.WriteFile(filepath.Join(dir, EpisodeScorecardFile), stampCard(t, card), 0o600)
			sc, err := LoadScorecards(dir, sciLookup(map[string]string{cardEp: "SYNTHETIC"}))
			if err != nil {
				t.Fatal(err)
			}
			if s := sc.Set(); len(s.Episodes) != 0 || len(s.Refusals) != 1 || s.Refusals[0].Code != CardCodeMalformed {
				t.Fatalf("%+v", s)
			}
		})
	}
	// duplicate keys are not one strict JSON object
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, EpisodeScorecardFile), []byte(`{"verdict": "PASS", "verdict": "FAIL"}`), 0o600)
	sc, _ := LoadScorecards(dir, sciLookup(nil))
	if s := sc.Set(); len(s.Refusals) != 1 || s.Refusals[0].Code != CardCodeMalformed {
		t.Fatalf("%+v", s)
	}
}

// A scorecard is the evaluator's only where the evaluator writes it, bound to
// the sealed intake beside it: a self-stamped card planted in the Brain-writable
// brain/ directory, or one without (or with another) intake, is refused.
func TestAPlantedOrUnboundScorecardIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir)
	run := filepath.Join(dir, "run")
	// planted below the episode's Brain directory, with an intake beside it
	writeEpisode(t, filepath.Join(run, cardEp, "brain"), episodeCard(cardEp, "PASS"))
	// a PASS with no intake
	noIntake := episodeCard("ep-no-intake", "PASS")
	noIntake["intake_sha256"] = nil
	_ = os.MkdirAll(filepath.Join(run, "ep-no-intake"), 0o700)
	_ = os.WriteFile(filepath.Join(run, "ep-no-intake", EpisodeScorecardFile), stampCard(t, noIntake), 0o600)
	// a card naming another intake than the one beside it
	other := writeEpisode(t, filepath.Join(run, "ep-other"), episodeCard("ep-other", "PASS"))
	other["intake_sha256"] = strings.Repeat("ab", 32)
	_ = os.WriteFile(filepath.Join(run, "ep-other", EpisodeScorecardFile), stampCard(t, other), 0o600)
	look := sciLookup(map[string]string{cardEp: "SYNTHETIC", "ep-no-intake": "SYNTHETIC", "ep-other": "SYNTHETIC"})
	sc, err := LoadScorecards(dir, look)
	if err != nil {
		t.Fatal(err)
	}
	s := sc.Set()
	if len(s.Episodes) != 1 || s.Episodes[0].File != "run/"+cardEp+"/SCORECARD.json" || len(s.Campaigns) != 1 {
		t.Fatalf("served %+v %+v", s.Episodes, s.Campaigns)
	}
	codes := map[string]string{}
	for _, r := range s.Refusals {
		codes[r.File] = r.Code
	}
	want := map[string]string{"run/" + cardEp + "/brain/SCORECARD.json": CardCodeNotEvaluatorOwned,
		"run/ep-no-intake/SCORECARD.json": CardCodeIntake, "run/ep-other/SCORECARD.json": CardCodeIntake}
	for f, c := range want {
		if codes[f] != c {
			t.Fatalf("%s: %q, want %q (%v)", f, codes[f], c, codes)
		}
	}
	// a campaign row must name <episode>/SCORECARD.json beside it
	if _, code, err := parseCampaignCard(stampCard(t, campaignCard([3]string{cardEp + "/brain/SCORECARD.json", cardEp, strings.Repeat("ab", 32)}))); err == nil ||
		code != CardCodeMalformed {
		t.Fatalf("a nested campaign row was accepted: %v", err)
	}
}

// LIVE is accepted as an episode's data state; the served state is still the
// least trusted of the card's and its bound records'.
func TestALiveScorecardIsAccepted(t *testing.T) {
	dir := t.TempDir()
	card := episodeCard(cardEp, "PASS")
	card["data_state"] = "LIVE"
	writeEpisode(t, filepath.Join(dir, "run", cardEp), card)
	sc, err := LoadScorecards(dir, sciLookup(map[string]string{cardEp: "LIVE"}))
	if err != nil {
		t.Fatal(err)
	}
	if s := sc.Set(); len(s.Episodes) != 1 || s.Episodes[0].DataState != "LIVE" || sc.state != "LIVE" {
		t.Fatalf("%+v %+v", s.Episodes, s.Refusals)
	}
	w := httptest.NewRecorder()
	(&Store{scorecards: sc}).serveScorecards(w)
	if !strings.Contains(w.Body.String(), `"state":"LIVE_NOT_VERIFIED"`) {
		t.Fatalf("a LIVE set is served as %s", w.Body.String())
	}
	sc, _ = LoadScorecards(dir, sciLookup(map[string]string{cardEp: "REPLAY"}))
	if s := sc.Set(); len(s.Episodes) != 1 || s.Episodes[0].DataState != "REPLAY" {
		t.Fatalf("LIVE card over REPLAY records: %+v", s.Episodes)
	}
}

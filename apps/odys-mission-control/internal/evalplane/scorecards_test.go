package evalplane

import (
	"encoding/json"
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

// writeRun lays out <dir>/run/<ep>/SCORECARD.json and <dir>/run/CAMPAIGN-SCORECARD.json
// and returns the episode scorecard's content stamp.
func writeRun(t *testing.T, dir string) string {
	t.Helper()
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(filepath.Join(run, cardEp), 0o700); err != nil {
		t.Fatal(err)
	}
	card := episodeCard(cardEp, "PASS")
	raw := stampCard(t, card)
	if err := os.WriteFile(filepath.Join(run, cardEp, EpisodeScorecardFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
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
		"a live data state":  func(m map[string]any) { m["data_state"] = "LIVE" },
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

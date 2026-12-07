package brainplane

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The live remediation loop's TEST FIXTURE (internal/odysrec/testdata/gen_liveloop.py): the per-episode output of the
// live loop under <campaign>/live/ and the connector journal holding the executed answer of decision 0001.
var (
	loopFixture = filepath.Join("..", "odysrec", "testdata", "liveloop-test-fixture")
	loopEnded   = "ep-0a0a0a0a0a0a0a0a0a0a"
	loopRunning = "ep-0b0b0b0b0b0b0b0b0b0b"
)

// copyTree copies a fixture directory into a fresh temporary one.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), filepath.Base(src))
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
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

// rewrite applies edit to the observation seq of an episode directory and re-binds it in the episode's log.
func rewrite(t *testing.T, ep string, seq int, edit func(m map[string]any)) {
	t.Helper()
	p := filepath.Join(ep, "000"+string(rune('0'+seq)), "OBSERVATION.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
	relink(t, ep, seq, out)
}

// relink sets the log line of seq to the sha256 of body.
func relink(t *testing.T, ep string, seq int, body []byte) {
	t.Helper()
	logPath := filepath.Join(ep, "LIVE-OBSERVER.jsonl")
	raw, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	h := sha256.Sum256(body)
	line, _ := json.Marshal(map[string]any{"seq": seq, "status": "OK", "observation": filepath.ToSlash(filepath.Join("000"+string(rune('0'+seq)), "OBSERVATION.json")),
		"sha256": hex.EncodeToString(h[:])})
	for len(lines) < seq {
		lines = append(lines, "")
	}
	lines[seq-1] = string(line)
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openLoop(t *testing.T, dir string) *LiveObservations {
	t.Helper()
	l, err := OpenLiveObservations(LiveObservationsConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func liveNow(t *testing.T, l *LiveObservations) LiveSet {
	t.Helper()
	s, err := l.Current()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func byEpisode(s LiveSet, ep string, seq int) *LiveObservation {
	for i := range s.Observations {
		if s.Observations[i].EpisodeRef == ep && s.Observations[i].Seq == seq {
			return &s.Observations[i]
		}
	}
	return nil
}

// A live root (<campaign>/live) serves every episode the live loop wrote, the executed record among them, and each
// episode's loop summary once the loop ended; the statement no longer says that ODYS executed nothing.
func TestLiveLoopRootServesEveryEpisodeAndItsExecutedRecords(t *testing.T) {
	s := liveNow(t, openLoop(t, filepath.Join(loopFixture, "live")))
	if len(s.Refusals) != 0 || len(s.Observations) != 4 || len(s.Episodes) != 2 {
		t.Fatalf("%+v", s)
	}
	if strings.Contains(s.Statement, "executed nothing") || !strings.Contains(s.Statement, "connector journal") {
		t.Fatalf("statement: %s", s.Statement)
	}
	ended, running := s.Episodes[0], s.Episodes[1]
	if ended.EpisodeID != loopEnded || ended.Loop != "ENDED" || ended.Observations != 3 || ended.Summary == nil ||
		ended.Summary.Mode != "auto" || ended.Summary.EndedReason != "LANE_ENDED" || len(ended.Summary.Executions) != 1 ||
		ended.Summary.Executions[0].Outcome != "SUCCEEDED" || ended.Summary.Executions[0].Action != "restart" ||
		len(ended.Summary.Approvals) != 1 || ended.Summary.Approvals[0].Answer != "EXPIRED" || ended.Summary.Decisions != 2 {
		t.Fatalf("ended episode: %+v %+v", ended, ended.Summary)
	}
	if running.EpisodeID != loopRunning || running.Loop != "NO_LOOP_RECORD_YET" || running.Summary != nil || running.Observations != 1 {
		t.Fatalf("running episode: %+v", running)
	}
	o := byEpisode(s, loopEnded, 1)
	if o == nil || !claimsExecution(o.Governance) {
		t.Fatalf("the executed record is not served: %+v", o)
	}
}

// The served label of an executed record: LIVE only when this host's verified connector journal holds the executed
// answer of that decision (connector id gov:<decision id>) for the same episode, else LIVE_NOT_VERIFIED with the reason.
func TestExecutedLiveRecordsAreLabelledFromTheVerifiedJournal(t *testing.T) {
	l := openLoop(t, filepath.Join(loopFixture, "live"))
	serve := func(s *Store) (string, LiveSet) {
		t.Helper()
		s.SetLiveObservations(l)
		rec := httptest.NewRecorder()
		s.serveLive(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live", nil))
		var env struct {
			State string  `json:"state"`
			Data  LiveSet `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%v %s", err, rec.Body.String())
		}
		return env.State, env.Data
	}
	state, set := serve(&Store{})
	x := byEpisode(set, loopEnded, 1).Execution
	if state != "LIVE_NOT_VERIFIED" || x == nil || x.Label != "LIVE_NOT_VERIFIED" || x.Reason != "NO_CONNECTOR_JOURNAL" || !x.RecordSaysExecuted ||
		x.ConnectorDecisionID != "gov:dec-live-loop-0001" {
		t.Fatalf("without a journal: %s %+v", state, x)
	}
	if byEpisode(set, loopEnded, 2).Execution != nil || byEpisode(set, loopRunning, 1).Execution != nil {
		t.Fatal("a record that executed nothing carries an execution")
	}

	abs, _ := filepath.Abs(filepath.Join(loopFixture, "connector-state"))
	lr, err := NewLiveRemediation(LiveRemediationConfig{ConnectorState: abs})
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{}
	s.SetLiveRemediation(lr)
	state, set = serve(s)
	x = byEpisode(set, loopEnded, 1).Execution
	if state != "LIVE_NOT_VERIFIED" || x == nil || x.Label != "LIVE" || x.AuditSeq != 2 || x.ExecutionOK == nil || !*x.ExecutionOK ||
		x.Status != "ACCEPTED" || x.Reason != "" {
		t.Fatalf("with the journal: %s %+v", state, x)
	}
	if !strings.Contains(set.Statement, "LIVE_NOT_VERIFIED") {
		t.Fatalf("statement: %s", set.Statement)
	}

	// a journal that does not verify labels nothing LIVE
	bad := t.TempDir()
	j, _ := os.ReadFile(filepath.Join(abs, "AUDIT.jsonl"))
	_ = os.WriteFile(filepath.Join(bad, "AUDIT.jsonl"), []byte(strings.Replace(string(j), `"ACCEPTED"`, `"COMPLETED"`, 1)), 0o600)
	lr, _ = NewLiveRemediation(LiveRemediationConfig{ConnectorState: bad})
	s = &Store{}
	s.SetLiveRemediation(lr)
	_, set = serve(s)
	if x = byEpisode(set, loopEnded, 1).Execution; x.Label != "LIVE_NOT_VERIFIED" || x.Reason != "CONNECTOR_JOURNAL_DOES_NOT_VERIFY" {
		t.Fatalf("a forged journal: %+v", x)
	}
}

// The journal's answer counts only for the episode it was made for, and a decision the journal executed is labelled
// even when its record was written before the execution (a HIGH action approved later).
func TestTheJournalLabelIsBoundToTheEpisode(t *testing.T) {
	root := copyTree(t, filepath.Join(loopFixture, "live"))
	// the executed record of episode A copied into episode B's directory under B's name
	rewrite(t, filepath.Join(root, loopRunning), 1, func(m map[string]any) {
		src, _ := os.ReadFile(filepath.Join(loopFixture, "live", loopEnded, "0001", "OBSERVATION.json"))
		var a map[string]any
		_ = json.Unmarshal(src, &a)
		m["brain"], m["governance"] = a["brain"], a["governance"]
	})
	// episode A's record 0001 written before its execution: it does not claim one
	rewrite(t, filepath.Join(root, loopEnded), 1, func(m map[string]any) {
		m["governance"].(map[string]any)["executed"] = false
	})
	abs, _ := filepath.Abs(filepath.Join(loopFixture, "connector-state"))
	lr, _ := NewLiveRemediation(LiveRemediationConfig{ConnectorState: abs})
	s := &Store{}
	s.SetLiveRemediation(lr)
	s.SetLiveObservations(openLoop(t, root))
	rec := httptest.NewRecorder()
	s.serveLive(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live", nil))
	var env struct {
		Data LiveSet `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if len(env.Data.Refusals) != 0 {
		t.Fatalf("%+v", env.Data.Refusals)
	}
	if x := byEpisode(env.Data, loopRunning, 1).Execution; x == nil || x.Label != "LIVE_NOT_VERIFIED" || x.Reason != "EPISODE_MISMATCH" {
		t.Fatalf("another episode's execution: %+v", x)
	}
	if x := byEpisode(env.Data, loopEnded, 1).Execution; x == nil || x.Label != "LIVE" || x.RecordSaysExecuted {
		t.Fatalf("executed after its record: %+v", x)
	}
}

// A record may say it was executed only when its own verdict could authorize it: status OK, governance ALLOWED in the
// effective mode AUTO_RECOVER, in an episode whose loop did not run in mode observe. Anything else is refused.
func TestExecutionClaimsMustBeConsistent(t *testing.T) {
	for name, edit := range map[string]func(m map[string]any){
		"refused verdict":    func(m map[string]any) { m["governance"].(map[string]any)["result"] = "REFUSED" },
		"observe mode":       func(m map[string]any) { m["governance"].(map[string]any)["effective_mode"] = "OBSERVE" },
		"shadow mode":        func(m map[string]any) { m["governance"].(map[string]any)["effective_mode"] = "SHADOW" },
		"no executed flag":   func(m map[string]any) { delete(m["governance"].(map[string]any), "executed") },
		"executed as string": func(m map[string]any) { m["governance"].(map[string]any)["executed"] = "true" },
	} {
		t.Run(name, func(t *testing.T) {
			root := copyTree(t, filepath.Join(loopFixture, "live"))
			rewrite(t, filepath.Join(root, loopEnded), 1, edit)
			s := liveNow(t, openLoop(t, root))
			if byEpisode(s, loopEnded, 1) != nil || len(s.Refusals) != 1 || s.Refusals[0].Code != "RECORD_CLAIMS_EXECUTION" ||
				s.Refusals[0].Episode != loopEnded || s.Refusals[0].Seq != 1 {
				t.Fatalf("%+v", s.Refusals)
			}
		})
	}
	t.Run("loop in mode observe", func(t *testing.T) {
		root := copyTree(t, filepath.Join(loopFixture, "live"))
		p := filepath.Join(root, loopEnded, "LIVE-LOOP.json")
		b, _ := os.ReadFile(p)
		_ = os.WriteFile(p, []byte(strings.Replace(strings.Replace(string(b), `"mode": "auto"`, `"mode": "observe"`, 1),
			`"executions": [`, `"executions_withheld": [`, 1)), 0o600)
		s := liveNow(t, openLoop(t, root))
		if byEpisode(s, loopEnded, 1) != nil || len(s.Refusals) != 1 || s.Refusals[0].Code != "RECORD_CLAIMS_EXECUTION" {
			t.Fatalf("%+v", s.Refusals)
		}
		if s.Episodes[0].Loop != "ENDED" || s.Episodes[0].Summary.Mode != "observe" {
			t.Fatalf("%+v", s.Episodes[0])
		}
	})
}

// LIVE-LOOP.json is projected only when it is the live loop's summary of this very episode; a summary in mode observe
// that lists an execution is refused, and so is anything malformed.
func TestTheLoopSummaryIsVerified(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"another episode": func(s string) string {
			return strings.Replace(s, `"episode_id": "`+loopEnded, `"episode_id": "`+loopRunning, 1)
		},
		"another schema": func(s string) string { return strings.Replace(s, `odys.live-loop.v1`, `odys.live-loop.v2`, 1) },
		"unknown mode":   func(s string) string { return strings.Replace(s, `"mode": "auto"`, `"mode": "manual"`, 1) },
		"observe executes": func(s string) string {
			return strings.Replace(s, `"mode": "auto"`, `"mode": "observe"`, 1)
		},
		"unknown outcome": func(s string) string { return strings.Replace(s, `"SUCCEEDED"`, `"RECOVERED"`, 1) },
		"unknown reason":  func(s string) string { return strings.Replace(s, `"LANE_ENDED"`, `"DONE"`, 1) },
		"not json":        func(s string) string { return s[:20] },
	} {
		t.Run(name, func(t *testing.T) {
			root := copyTree(t, filepath.Join(loopFixture, "live"))
			p := filepath.Join(root, loopEnded, "LIVE-LOOP.json")
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, []byte(edit(string(b))), 0o600)
			s := liveNow(t, openLoop(t, root))
			if e := s.Episodes[0]; e.Loop != "LOOP_RECORD_REFUSED" || e.Summary != nil || e.LoopRefusal == "" {
				t.Fatalf("%+v", e)
			}
		})
	}
}

// In a live root, a record must belong to the episode directory it is in.
func TestARecordBelongsToItsEpisodeDirectory(t *testing.T) {
	root := copyTree(t, filepath.Join(loopFixture, "live"))
	rewrite(t, filepath.Join(root, loopRunning), 1, func(m map[string]any) { m["episode_ref"] = loopEnded })
	s := liveNow(t, openLoop(t, root))
	if len(s.Refusals) != 1 || s.Refusals[0].Code != "RECORD_NOT_OF_THIS_EPISODE" || s.Refusals[0].Episode != loopRunning {
		t.Fatalf("%+v", s.Refusals)
	}
}

// Records of an ended loop that no producer log binds are never served, and the episode says so; while the loop
// runs, a record directory written before its log line is not a refusal.
func TestRecordsWithoutTheirLogAreNotServed(t *testing.T) {
	root := copyTree(t, filepath.Join(loopFixture, "live"))
	for _, ep := range []string{loopEnded, loopRunning} {
		if err := os.Remove(filepath.Join(root, ep, "LIVE-OBSERVER.jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	s := liveNow(t, openLoop(t, root))
	if len(s.Observations) != 0 || len(s.Refusals) != 1 || s.Refusals[0].Code != "RECORDS_WITHOUT_PRODUCER_LOG" ||
		s.Refusals[0].Episode != loopEnded || s.Refusals[0].Seq != 0 {
		t.Fatalf("%+v", s)
	}
	// a log that is a link is not read: that episode's records are refused, the others still served
	root = copyTree(t, filepath.Join(loopFixture, "live"))
	p := filepath.Join(root, loopRunning, "LIVE-OBSERVER.jsonl")
	_ = os.Rename(p, p+".real")
	if err := os.Symlink(p+".real", p); err != nil {
		t.Fatal(err)
	}
	s = liveNow(t, openLoop(t, root))
	if len(s.Observations) != 3 || len(s.Refusals) != 1 || s.Refusals[0].Code != "PRODUCER_LOG_UNREADABLE" || s.Refusals[0].Episode != loopRunning {
		t.Fatalf("%+v", s.Refusals)
	}
}

// While the episode runs the records are re-read (at most once per interval, with the same verification): a new
// record, a new episode and a live root created after the server started all appear; a log line still being written
// (no newline yet) is not a refusal.
func TestLiveObservationsRefreshWhileTheEpisodeRuns(t *testing.T) {
	campaign := t.TempDir()
	root := filepath.Join(campaign, "live")
	now := time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC)
	l, err := OpenLiveObservations(LiveObservationsConfig{Dir: root, Rescan: 5 * time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("a live root not written yet: %v", err)
	}
	if s := liveNow(t, l); len(s.Observations) != 0 || len(s.Episodes) != 0 {
		t.Fatalf("%+v", s)
	}
	src := filepath.Join(loopFixture, "live", loopRunning)
	if err := os.MkdirAll(filepath.Join(root, loopRunning, "0001"), 0o700); err != nil {
		t.Fatal(err)
	}
	obs, _ := os.ReadFile(filepath.Join(src, "0001", "OBSERVATION.json"))
	_ = os.WriteFile(filepath.Join(root, loopRunning, "0001", "OBSERVATION.json"), obs, 0o444)
	logLine, _ := os.ReadFile(filepath.Join(src, "LIVE-OBSERVER.jsonl"))
	_ = os.WriteFile(filepath.Join(root, loopRunning, "LIVE-OBSERVER.jsonl"), logLine, 0o600)
	if s := liveNow(t, l); len(s.Observations) != 0 {
		t.Fatalf("re-read before the interval: %+v", s)
	}
	now = now.Add(5 * time.Second)
	s := liveNow(t, l)
	if len(s.Observations) != 1 || len(s.Episodes) != 1 || s.Episodes[0].Loop != "NO_LOOP_RECORD_YET" {
		t.Fatalf("after the interval: %+v", s)
	}
	// the next record: its log line still being written
	if err := os.MkdirAll(filepath.Join(root, loopRunning, "0002"), 0o700); err != nil {
		t.Fatal(err)
	}
	two := strings.Replace(strings.Replace(string(obs), `"seq": 1`, `"seq": 2`, 1), "live-0001", "live-0002", 1)
	_ = os.WriteFile(filepath.Join(root, loopRunning, "0002", "OBSERVATION.json"), []byte(two), 0o444)
	h := sha256.Sum256([]byte(two))
	full := `{"observation": "0002/OBSERVATION.json", "seq": 2, "sha256": "` + hex.EncodeToString(h[:]) + `", "status": "OK"}`
	f, _ := os.OpenFile(filepath.Join(root, loopRunning, "LIVE-OBSERVER.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(full[:30])
	now = now.Add(5 * time.Second)
	if s := liveNow(t, l); len(s.Observations) != 1 || len(s.Refusals) != 0 {
		t.Fatalf("a line being written: %+v", s)
	}
	_, _ = f.WriteString(full[30:] + "\n")
	_ = f.Close()
	// a second episode appears
	ended := copyTree(t, filepath.Join(loopFixture, "live", loopEnded))
	if err := os.Rename(ended, filepath.Join(root, loopEnded)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Second)
	s = liveNow(t, l)
	if len(s.Observations) != 5 || len(s.Refusals) != 0 || len(s.Episodes) != 2 || byEpisode(s, loopRunning, 2) == nil {
		t.Fatalf("after the episode moved on: %+v", s)
	}
	if s.ScannedAt != "2027-01-15T08:00:15Z" {
		t.Fatalf("scanned at %q", s.ScannedAt)
	}
}

// The configured directory: an observer output or a live root; one that does not exist yet only inside an existing
// campaign directory; never a link.
func TestOpenLiveObservationsRefusesWhatItCannotFollow(t *testing.T) {
	if _, err := OpenLiveObservations(LiveObservationsConfig{Dir: filepath.Join(t.TempDir(), "absent", "live")}); err == nil {
		t.Fatal("a live root without its campaign directory was accepted")
	}
	d := t.TempDir()
	if err := os.Symlink(filepath.Join(loopFixture, "live"), filepath.Join(d, "live")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLiveObservations(LiveObservationsConfig{Dir: filepath.Join(d, "live")}); err == nil {
		t.Fatal("a link was followed")
	}
	// an episode directory that is a link is not read
	root := copyTree(t, filepath.Join(loopFixture, "live"))
	_ = os.RemoveAll(filepath.Join(root, loopRunning))
	abs, _ := filepath.Abs(filepath.Join(loopFixture, "live", loopRunning))
	_ = os.Symlink(abs, filepath.Join(root, loopRunning))
	s := liveNow(t, openLoop(t, root))
	if len(s.Episodes) != 1 || s.Episodes[0].EpisodeID != loopEnded {
		t.Fatalf("%+v", s.Episodes)
	}
}

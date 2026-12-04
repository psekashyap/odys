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
)

const liveFixture = "testdata/liveobs"

func copyLive(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	for _, f := range []string{"LIVE-OBSERVER.jsonl", "0001/OBSERVATION.json"} {
		b, err := os.ReadFile(filepath.Join(liveFixture, f))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dst, f)), 0o700)
		if err := os.WriteFile(filepath.Join(dst, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestLiveObservationsServedAsLiveNotVerified(t *testing.T) {
	l, err := LoadLiveObservations(liveFixture)
	if err != nil {
		t.Fatal(err)
	}
	set := l.Set()
	if len(set.Observations) != 1 || len(set.Refusals) != 0 || set.Observations[0].Status != "OK" {
		t.Fatalf("%+v", set)
	}
	s := &Store{}
	rec := httptest.NewRecorder()
	s.serveLive(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live", nil))
	if !strings.Contains(rec.Body.String(), `"state":"UNAVAILABLE"`) {
		t.Fatalf("unconfigured: %s", rec.Body.String())
	}
	s.SetLiveObservations(l)
	rec = httptest.NewRecorder()
	s.serveLive(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live", nil))
	var env struct {
		State string `json:"state"`
		Data  LiveSet
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.State != "LIVE_NOT_VERIFIED" || len(env.Data.Observations) != 1 {
		t.Fatalf("served %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"state":"LIVE"`) {
		t.Fatal("LIVE served")
	}
}

func TestLiveObservationsRefuseForgedOrExecutingRecords(t *testing.T) {
	dir := copyLive(t)
	p := filepath.Join(dir, "0001", "OBSERVATION.json")
	b, _ := os.ReadFile(p)
	// a record changed after the observer logged it
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), `"NO_ACTION_NEEDED"`, `"ACT"`, 1)), 0o600)
	l, err := LoadLiveObservations(dir)
	if err != nil || len(l.Set().Observations) != 0 || l.Set().Refusals[0].Code != "RECORD_SHA256_MISMATCH" {
		t.Fatalf("forged: %+v %v", l, err)
	}
	// a record that claims an execution is refused even when re-logged
	claim := strings.Replace(string(b), `"executed": false`, `"executed": true`, 1)
	if claim == string(b) {
		t.Fatal("fixture shape changed")
	}
	_ = os.WriteFile(p, []byte(claim), 0o600)
	h := sha256.Sum256([]byte(claim))
	line := `{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "` + hex.EncodeToString(h[:]) + `", "status": "OK"}` + "\n"
	_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(line), 0o600)
	l, err = LoadLiveObservations(dir)
	if err != nil || len(l.Set().Observations) != 0 || l.Set().Refusals[0].Code != "RECORD_CLAIMS_EXECUTION" {
		t.Fatalf("execution claim: %+v %v", l.Set(), err)
	}
	// a record that states a verified state (here REPLAY) is not a live observation
	replay := strings.Replace(string(b), `"data_state": "LIVE",`, `"data_state": "REPLAY",`, 1)
	if replay == string(b) {
		t.Fatal("fixture shape changed")
	}
	_ = os.WriteFile(p, []byte(replay), 0o600)
	h = sha256.Sum256([]byte(replay))
	_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(`{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "`+hex.EncodeToString(h[:])+`", "status": "OK"}`+"\n"), 0o600)
	l, _ = LoadLiveObservations(dir)
	if len(l.Set().Refusals) != 1 || l.Set().Refusals[0].Code != "DATA_STATE_NOT_LIVE_OBSERVATION" {
		t.Fatalf("replay-stated record: %+v", l.Set())
	}
	// a log line naming another file is refused
	_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(strings.Replace(line, "0001/OBSERVATION.json", "../x/OBSERVATION.json", 1)), 0o600)
	l, _ = LoadLiveObservations(dir)
	if len(l.Set().Refusals) != 1 || l.Set().Refusals[0].Code != "LOG_LINE_MALFORMED" {
		t.Fatalf("path: %+v", l.Set())
	}
}

// The ODYS side of the recovery handoff is served; a record that claims the
// executor's outcome is not (ODYS only requests).
func TestLiveObservationsServeTheHandoffRequestNeverAnExecution(t *testing.T) {
	dir := copyLive(t)
	p := filepath.Join(dir, "0001", "OBSERVATION.json")
	b, _ := os.ReadFile(p)
	relog := func(body string) *LiveObservations {
		t.Helper()
		_ = os.WriteFile(p, []byte(body), 0o600)
		h := sha256.Sum256([]byte(body))
		_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(`{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "`+hex.EncodeToString(h[:])+`", "status": "OK"}`+"\n"), 0o600)
		l, err := LoadLiveObservations(dir)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	at := strings.LastIndex(string(b), "}")
	with := func(h string) string { return string(b[:at]) + `, "handoff": ` + h + string(b[at:]) }
	l := relog(with(`{"requested": true, "refusal": null, "request": {"action": "restart_workload", "target": "svc-002"}}`))
	if s := l.Set(); len(s.Observations) != 1 || !strings.Contains(string(s.Observations[0].Handoff), "restart_workload") {
		t.Fatalf("handoff not served: %+v", s)
	}
	for _, bad := range []string{`{"requested": true, "executed": true}`, `{"refusal": "x"}`, `"yes"`,
		`{"requested": true, "refusal": null, "request": {"action": "restart_workload", "executed": true}}`} {
		if s := relog(with(bad)).Set(); len(s.Observations) != 0 || s.Refusals[0].Code != "RECORD_CLAIMS_EXECUTION" {
			t.Fatalf("%s: %+v", bad, s)
		}
	}
}

// The view the models and the Brain read is served with its provenance: "5s"
// only with a verified, used BRAIN_5S view; any other combination, or an
// unknown field, is not served.
func TestLiveObservationsServeWhichViewWasUsed(t *testing.T) {
	dir := copyLive(t)
	p := filepath.Join(dir, "0001", "OBSERVATION.json")
	b, _ := os.ReadFile(p)
	relog := func(body string) LiveSet {
		t.Helper()
		_ = os.WriteFile(p, []byte(body), 0o600)
		h := sha256.Sum256([]byte(body))
		_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(`{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "`+hex.EncodeToString(h[:])+`", "status": "OK"}`+"\n"), 0o600)
		l, err := LoadLiveObservations(dir)
		if err != nil {
			t.Fatal(err)
		}
		return l.Set()
	}
	at := strings.LastIndex(string(b), "}")
	with := func(extra string) string { return string(b[:at]) + ", " + extra + string(b[at:]) }
	used := `"view_used": "5s", "view_5s": {"status": "USED", "file": "live-0001.brainview-5s.json", "sha256": "` + strings.Repeat("c", 64) + `", "cadence": "5s", "profile": "BRAIN_5S"}`
	if s := relog(with(used)); len(s.Observations) != 1 || s.Observations[0].ViewUsed != "5s" || !strings.Contains(string(s.Observations[0].View5s), "BRAIN_5S") {
		t.Fatalf("5 s view not served: %+v", s)
	}
	if s := relog(with(`"view_used": "15s", "view_5s": {"status": "ABSENT", "reason": "THIN_MISMATCH"}`)); len(s.Observations) != 1 || s.Observations[0].ViewUsed != "15s" {
		t.Fatalf("15 s fallback not served: %+v", s)
	}
	for _, bad := range []string{
		`"view_used": "5s", "view_5s": {"status": "ABSENT", "reason": "THIN_MISMATCH"}`, // says 5 s without a used 5 s view
		`"view_used": "15s", "view_5s": {"status": "USED", "file": "f", "sha256": "c", "cadence": "5s", "profile": "BRAIN_5S"}`,
		`"view_used": "5s"`,
		`"view_used": "5s", "view_5s": {"status": "USED", "verified_live": true}`,
	} {
		if s := relog(with(bad)); len(s.Observations) != 0 || s.Refusals[0].Code != "RECORD_MALFORMED" {
			t.Fatalf("%s: %+v", bad, s)
		}
	}
}

// Timing is served; a record whose freshness contradicts its own lag, or a
// stale skip, is handled explicitly.
func TestLiveObservationsServeTimingAndStaleSkips(t *testing.T) {
	dir := copyLive(t)
	p := filepath.Join(dir, "0001", "OBSERVATION.json")
	b, _ := os.ReadFile(p)
	relog := func(body string) LiveSet {
		t.Helper()
		_ = os.WriteFile(p, []byte(body), 0o600)
		h := sha256.Sum256([]byte(body))
		_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(`{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "`+hex.EncodeToString(h[:])+`", "status": "OK"}`+"\n"), 0o600)
		l, err := LoadLiveObservations(dir)
		if err != nil {
			t.Fatal(err)
		}
		return l.Set()
	}
	at := strings.LastIndex(string(b), "}")
	with := func(extra string) string { return string(b[:at]) + ", " + extra + string(b[at:]) }
	for _, good := range []string{
		`"timing": {"started_at": "2026-11-25T10:00:00Z", "finished_at": "2026-11-25T10:00:40Z", "lag_s": 3.5, "max_lag_s": 120, "freshness": "CURRENT"}`,
		`"timing": {"started_at": "2026-11-25T10:00:00Z", "lag_s": 400, "max_lag_s": 120, "freshness": "LATE"}`,
	} {
		if s := relog(with(good)); len(s.Observations) != 1 || len(s.Observations[0].Timing) == 0 {
			t.Fatalf("%s: %+v", good, s)
		}
	}
	for _, bad := range []string{
		`"timing": {"lag_s": 400, "max_lag_s": 120, "freshness": "CURRENT"}`,
		`"timing": {"lag_s": 3, "max_lag_s": 120, "freshness": "CURRENT", "verified": true}`,
	} {
		if s := relog(with(bad)); len(s.Observations) != 0 || s.Refusals[0].Code != "RECORD_MALFORMED" {
			t.Fatalf("%s: %+v", bad, s)
		}
	}
	skip := strings.Replace(string(b), `"status": "OK"`, `"status": "SKIPPED_STALE"`, 1)
	if s := relog(skip); len(s.Observations) != 1 || s.Observations[0].Status != "SKIPPED_STALE" {
		t.Fatalf("stale skip: %+v", s)
	}
}

// relogLive rewrites the fixture's observation with edit applied and binds it
// to the observer's log, so that only the data-state check can refuse it.
func relogLive(t *testing.T, edit func(m map[string]any)) string {
	t.Helper()
	dir := copyLive(t)
	p := filepath.Join(dir, "0001", "OBSERVATION.json")
	raw, _ := os.ReadFile(p)
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	_ = os.WriteFile(p, out, 0o600)
	h := sha256.Sum256(out)
	_ = os.WriteFile(filepath.Join(dir, "LIVE-OBSERVER.jsonl"), []byte(`{"observation": "0001/OBSERVATION.json", "seq": 1, "sha256": "`+
		hex.EncodeToString(h[:])+`", "status": "OK"}`+"\n"), 0o600)
	return dir
}

// liveStates collects every value of a "state" key anywhere in a served JSON body.
func liveStates(t *testing.T, body []byte) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			for k, e := range y {
				if s, ok := e.(string); ok && k == "state" {
					out = append(out, s)
				}
				walk(e)
			}
		case []any:
			for _, e := range y {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

func TestLiveObservationsAcceptOnlyTheStatedLiveDataState(t *testing.T) {
	set := func(top, brain any) func(map[string]any) {
		return func(m map[string]any) {
			if top == nil {
				delete(m, "data_state")
			} else {
				m["data_state"] = top
			}
			if b, ok := m["brain"].(map[string]any); ok && brain != nil {
				b["data_state"] = brain
			}
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"lowercase":    set("live", "live"),
		"mixed case":   set("Live", "Live"),
		"unknown":      set("FIXTURE", "FIXTURE"),
		"synthetic":    set("synthetic", "synthetic"),
		"a served one": set("SYNTHETIC", "SYNTHETIC"),
		"empty":        set("", ""),
		"missing":      set(nil, nil),
		// the record states LIVE, its Brain decision another state
		"contradictory": set("LIVE", "REPLAY"),
	} {
		t.Run(name, func(t *testing.T) {
			l, err := LoadLiveObservations(relogLive(t, edit))
			if err != nil || len(l.Set().Observations) != 0 || len(l.Set().Refusals) != 1 ||
				l.Set().Refusals[0].Code != "DATA_STATE_NOT_LIVE_OBSERVATION" {
				t.Fatalf("%+v %v", l.Set(), err)
			}
		})
	}
}

// Accepted LIVE input is served LIVE_NOT_VERIFIED, and no state anywhere in
// the answer is LIVE.
func TestAcceptedLiveObservationsNeverAnswerLive(t *testing.T) {
	l, err := LoadLiveObservations(relogLive(t, func(map[string]any) {}))
	if err != nil || len(l.Set().Observations) != 1 {
		t.Fatalf("%+v %v", l, err)
	}
	s := &Store{}
	s.SetLiveObservations(l)
	rec := httptest.NewRecorder()
	s.serveLive(rec, httptest.NewRequest("GET", "/api/v1/brain/odys/live", nil))
	states := liveStates(t, rec.Body.Bytes())
	if len(states) == 0 || states[0] == "" {
		t.Fatalf("no state served: %s", rec.Body.String())
	}
	for _, st := range states {
		if st == "LIVE" {
			t.Fatalf("a LIVE state was served: %s", rec.Body.String())
		}
	}
	var env struct {
		State string `json:"state"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &env) != nil || env.State != "LIVE_NOT_VERIFIED" {
		t.Fatalf("envelope: %s", rec.Body.String())
	}
}

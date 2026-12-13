package brainplane

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const seriesViewJSON = `{"window":{"start":"2026-12-10T10:00:00Z","end":"2026-12-10T10:01:30Z"},
"completeness":{"traces":{"status":"MISSING"},"metrics":{"status":"COMPLETE"}},"metrics":[
{"name":"http_requests_total","service":"svc-000","status":"200","endpoint":"/a","samples":[{"at":"2026-12-10T10:00:00Z","value":0},{"at":"2026-12-10T10:00:30Z","value":30},{"at":"2026-12-10T10:01:00Z","value":60},{"at":"2026-12-10T10:01:30Z","value":90}]},
{"name":"http_requests_total","service":"svc-000","status":"503","endpoint":"/a","samples":[{"at":"2026-12-10T10:00:00Z","value":0},{"at":"2026-12-10T10:00:30Z","value":0},{"at":"2026-12-10T10:01:00Z","value":6},{"at":"2026-12-10T10:01:30Z","value":6}]},
{"name":"http_request_duration_seconds_bucket","service":"svc-000","endpoint":"/a","le":"0.1","samples":[{"at":"2026-12-10T10:00:00Z","value":0},{"at":"2026-12-10T10:00:30Z","value":30},{"at":"2026-12-10T10:01:00Z","value":60},{"at":"2026-12-10T10:01:30Z","value":90}]},
{"name":"http_request_duration_seconds_bucket","service":"svc-000","endpoint":"/a","le":"0.5","samples":[{"at":"2026-12-10T10:00:00Z","value":0},{"at":"2026-12-10T10:00:30Z","value":30},{"at":"2026-12-10T10:01:00Z","value":66},{"at":"2026-12-10T10:01:30Z","value":96}]},
{"name":"http_request_duration_seconds_bucket","service":"svc-000","endpoint":"/a","le":"+Inf","samples":[{"at":"2026-12-10T10:00:00Z","value":0},{"at":"2026-12-10T10:00:30Z","value":30},{"at":"2026-12-10T10:01:00Z","value":66},{"at":"2026-12-10T10:01:30Z","value":96}]},
{"name":"datastore_ops_total","service":"svc-000","datastore_slot":"d0","kind":"postgres","op":"update","outcome":"timeout","samples":[{"at":"2026-12-10T10:00:30Z","value":0},{"at":"2026-12-10T10:01:30Z","value":4}]},
{"name":"datastore_ops_total","service":"svc-000","datastore_slot":"d0","kind":"postgres","op":"update","outcome":"ok","samples":[{"at":"2026-12-10T10:00:30Z","value":0},{"at":"2026-12-10T10:01:30Z","value":10}]},
{"name":"queue_depth","service":"svc-000","queue_slot":"q0","samples":[{"at":"2026-12-10T10:01:30Z","value":0}]},
{"name":"http_requests_total","service":"arena-trace-sink","status":"500","samples":[{"at":"2026-12-10T10:00:30Z","value":1},{"at":"2026-12-10T10:01:30Z","value":9}]}],
"kubernetes":{"pods":[]}}`

func TestLiveSeriesTrailingRatesP95BandsAndDeps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "live-0004.brainview.json")
	if err := os.WriteFile(p, []byte(seriesViewJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := BuildLiveSeries(p, "ep-0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.TS) != 4 || s.TS[0] != 0 || s.TS[3] != 90 || len(s.Services) != 1 || s.TracesStatus != "MISSING" || s.CallGraphKnown {
		t.Fatalf("grid %v services %d traces %q graph %v (only svc-* services; traces missing: no call graph)", s.TS, len(s.Services), s.TracesStatus, s.CallGraphKnown)
	}
	v := s.Services[0]
	if v.RPS[0] != nil || *v.RPS[1] != 1 || *v.RPS[2] != 1.1 || *v.ErrRPS[3] != 0.1 || v.Requests != 96 || v.Errors != 6 {
		t.Fatalf("rates rps %v err %v totals %d/%d", deref(v.RPS), deref(v.ErrRPS), v.Requests, v.Errors)
	}
	// at 10:01:00 the trailing 60 s holds 60 fast requests (<= 0.1 s) and 6 slow ones (0.1-0.5 s): p95 = 0.1 + 0.4*(62.7-60)/6
	if v.P95MS[2] == nil || math.Abs(*v.P95MS[2]-280) > 0.1 {
		t.Fatalf("p95 %v", deref(v.P95MS))
	}
	if s.TotalErrStep[0] != nil || *s.TotalErrStep[2] != 0.2 || *s.TotalErrStep[3] != 0 {
		t.Fatalf("5xx per step %v", deref(s.TotalErrStep))
	}
	if len(s.ErrorBands) != 1 || s.ErrorBands[0].FromS != 60 || s.ErrorBands[0].ToS != 90 {
		t.Fatalf("5xx bands %+v", s.ErrorBands)
	}
	if len(v.Deps) != 2 || v.Deps[0].Name != "d0 postgres" || v.Deps[0].Ops60S != 14 || v.Deps[0].Errors60S != 4 || v.Deps[1].Name != "queue q0" {
		t.Fatalf("deps %+v", v.Deps)
	}
}

func deref(xs []*float64) []float64 {
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = math.NaN()
		if x != nil {
			out[i] = *x
		}
	}
	return out
}

func TestLiveThoughtsKeepOnlyVerifiedDecisionsInWindowOrder(t *testing.T) {
	root := t.TempDir()
	ep := "ep-0123456789abcdef0123"
	write := func(seq, rec string, good bool) {
		dir := filepath.Join(root, ep, seq)
		_ = os.MkdirAll(filepath.Join(dir, "brain"), 0o700)
		_ = os.WriteFile(filepath.Join(dir, "brain", "decision.json"), []byte(rec), 0o600)
		sum := sha256.Sum256([]byte(rec))
		h := hex.EncodeToString(sum[:])
		if !good {
			h = "00" + h[2:]
		}
		_ = os.WriteFile(filepath.Join(dir, "OBSERVATION.json"), []byte(`{"brain":{"decision_sha256":"`+h+`"}}`), 0o600)
	}
	rec := func(id string, post float64) string {
		return `{"schema":"odys.decision.v2","decision_id":"` + id + `","decided_at":"2026-12-10T10:00:00Z","outcome":{"kind":"RECOMMEND","selected_action_id":"a-1"},` +
			`"confidence":{"value":0.6,"evidence_grade":"MODERATE"},"hypotheses":[{"hypothesis_id":"h-1","mechanism":"DB_LOCK_CONTENTION","suspected_component":"svc-021/datastore:d0:postgres","status":"LEADING","prior":0.15,"posterior":` +
			jsonNum(post) + `}]}`
	}
	write("0012", rec("dec-000000000000000000000012", 0.81), true)
	write("0003", rec("dec-000000000000000000000003", 0.40), true)
	write("0007", rec("dec-000000000000000000000007", 0.50), false) // the sha256 does not match: left out
	th := BuildLiveThoughts(root, ep)
	if len(th.Windows) != 2 || th.Windows[0].Seq != 3 || th.Windows[1].Seq != 12 || th.Windows[1].Hypotheses[0].Posterior != 0.81 || th.Windows[1].Hypotheses[0].Prior != 0.15 {
		t.Fatalf("thoughts %+v", th.Windows)
	}
}

func jsonNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

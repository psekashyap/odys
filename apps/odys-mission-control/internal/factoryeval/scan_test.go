package factoryeval_test

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Synthetic analogues of a FACTORY_V2_EPISODE's truth, in the genuine
// episode's shapes (no genuine value appears here): a lowercase-hex family
// code that also occurs as a request-id counter, a catalogue id, a fault id,
// a provider ref, and instants at nanosecond precision.
const (
	synFault    = "F-SYN-FAULT-X"
	synRef      = "target/svc-104"
	synService  = "svc-104"
	synFamily   = "F0A"
	synCatalog  = "E7"
	synScenario = "f0a"
)

// windows: the genuine shape (window start at nanosecond precision, samples
// truncated to milliseconds) and the synthetic fixture's (whole seconds).
var windows = map[string]time.Time{
	"ns-window": time.Date(2001, 2, 3, 4, 5, 6, 123456789, time.UTC),
	"s-window":  time.Date(2001, 2, 3, 4, 5, 0, 0, time.UTC),
}

func carriers(ws time.Time) testkit.Carriers {
	s := func(k int) string {
		return ws.Add(time.Duration(k) * 15 * time.Second).Truncate(time.Millisecond).Format(time.RFC3339Nano)
	}
	logs := `{"records":[{"t_s":1.5,"event":"request_complete","service":"svc-006","request_id":"req-0123456789abcdef-f0a","trace_id":"00112233445566778899aabbccddeeff"},` +
		`{"t_s":2.5,"event":"request_complete","service":"svc-006","request_id":"req-0123456789abcdee-e7"}]}`
	view := `{"schema_version":"arena.brainview.v1","window":{"start":"` + ws.Format(time.RFC3339Nano) + `"},"logs":[{"at":"` + ws.Add(time.Second).Format(time.RFC3339Nano) +
		`","request_id":"req-fedcba9876543210-f0a"}],"metrics":[{"name":"m","samples":[{"at":"` + s(1) + `","value":1},{"at":"` + s(2) + `","value":2}]}],` +
		`"kubernetes":{"pods":[{"observed_at":"` + s(2) + `","workload":"svc-001"}]}}`
	record := `{"schema":"odys.decision.v2","decision_id":"d-1","explanation":{"summary":"latency rose on svc-104 after a rollout"},"digest":"0f0a0e7e"}`

	return testkit.Carriers{Record: []byte(record), Logs: []byte(logs), View: []byte(view)}
}

func model(ws time.Time) (testkit.TruthModel, testkit.ControlValues) {
	inj := ws.Add(201*time.Second + 314159265)
	rest := ws.Add(333*time.Second + 271828182)
	onGrid := ws.Add(20 * 15 * time.Second) // on the 15 s grid at the window's own precision
	tm := testkit.TruthModel{
		Values:      []string{synFault, synRef, synFamily, synCatalog, synScenario, "fault_family", "truth_seal"},
		Instants:    []time.Time{inj, rest, onGrid},
		WindowStart: ws, WindowEnd: ws.Add(720 * time.Second),
	}
	cv := testkit.ControlValues{FaultID: synFault, ProviderRef: synRef, Service: synService, Family: synFamily, Catalogue: synCatalog,
		Injection: inj, Restore: rest, OnGrid: onGrid, WindowStart: ws,
		Sample: ws.Add(3 * 15 * time.Second).Truncate(time.Millisecond).Format(time.RFC3339Nano)}

	return tm, cv
}

// residual positives of R3 (docs/PHASE-H-SECURITY-VALIDATION.md, on the
// R3 corpus) and of R4 (docs/PHASE-H-FIX.md, on the extended corpus): what
// the rules cannot see by design
var (
	residualR3  = []string{"P05", "P09", "P18", "P21", "P22", "P23", "P28"}
	residualR4v = []string{"P18", "P33", "P34", "P35", "P28", "P43"} // control order
	residualR4  = []string{"P33", "P34", "P35", "P43"}
)

// TestTokenScanControls measures the confusion matrix of every rule set on
// both window shapes and requires: R3 (frozen) misses exactly its recorded
// residuals on the R3 corpus; R4 (values, and values + keys) flags no
// negative and misses exactly its documented residuals on the extended
// corpus; every control R3 catches, R4 catches (superset).
func TestTokenScanControls(t *testing.T) {
	for name, ws := range windows {
		t.Run(name, func(t *testing.T) {
			tm, cv := model(ws)
			controls := testkit.Controls(carriers(ws), cv)
			var r3corpus []testkit.Control
			for _, c := range controls {
				if !c.R4 {
					r3corpus = append(r3corpus, c)
				}
			}
			rules := tm.RuleSets()
			for _, corpus := range []struct {
				name     string
				controls []testkit.Control
			}{{"R3 corpus", r3corpus}, {"extended corpus", controls}} {
				for _, m := range testkit.Measure(rules, corpus.controls) {
					t.Logf("%-16s %-40s TP %2d FN %2d FP %2d TN %2d missed %v false %v", corpus.name, m.Rule, m.TP, m.FN, m.FP, m.TN, m.Missed, m.False)
				}
			}
			old := testkit.Measure(rules, r3corpus)
			if !slices.Equal(old[3].Missed, residualR3) || old[3].FP != 0 {
				t.Errorf("R3 (frozen) misses %v, flags %v; recorded residuals %v", old[3].Missed, old[3].False, residualR3)
			}
			ext := testkit.Measure(rules, controls)
			for i, want := range map[int][]string{4: residualR4v, 5: residualR4} {
				if ext[i].FP != 0 {
					t.Errorf("%s flags negatives %v", ext[i].Rule, ext[i].False)
				}
				if !slices.Equal(ext[i].Missed, want) {
					t.Errorf("%s misses %v, want exactly %v", ext[i].Rule, ext[i].Missed, want)
				}
			}
			for _, c := range controls {
				if len(rules[3].Hits(c.Member, c.Bytes)) > 0 && (len(rules[4].Hits(c.Member, c.Bytes)) == 0 || len(rules[5].Hits(c.Member, c.Bytes)) == 0) {
					t.Errorf("%s: R3 hit, R4 not (superset broken)", c.ID)
				}
			}
			// the shipped rule's holes the R3 review closed
			shipped := old[2]
			for _, id := range []string{"P07", "P08", "P11", "P12", "P14", "P15", "P16", "P17", "P20", "P21"} {
				if !slices.Contains(shipped.Missed, id) {
					t.Errorf("shipped rule was expected to miss %s (control drift?)", id)
				}
			}
		})
	}
}

func TestScanShortRequestIDExemption(t *testing.T) {
	cases := []struct {
		in       string
		reqIDs   bool
		wantHits bool
	}{
		{`"request_id":"req-fedcba9876543210-f0a"`, true, false},
		{`"request_id":"req-fedcba9876543210-f0a"`, false, true},  // records have no exemption
		{`"request_id":"req-fedcba9876543210-F0A"`, true, true},   // counters are lowercase
		{`"request_id":"req-fedcba987654321-f0a"`, true, true},    // 15 hex digits
		{`"request_id":"req-fedcba9876543210-f0a-x"`, true, true}, // not the closing segment
		{`"x":"zreq-fedcba9876543210-f0a"`, true, true},           // not a whole value
		{`"path":"faults/f0a/inject"`, true, true},
		{`"labels":"family=F0a"`, true, true},
		{`"digest":"a0f0ab1"`, true, false},
		// non-ASCII before the match: bytes.ToLower would shift every index
		// (İ lowercases to three bytes); a found panic, review of this file
		{strings.Repeat("İ", 64) + ` "request_id":"req-fedcba9876543210-f0a"`, true, false},
		{strings.Repeat("İ", 64) + ` faults/f0a/x`, true, true},
	}
	for _, c := range cases {
		hits := factoryeval.ScanShort([]byte(c.in), []string{"F0A"}, c.reqIDs)
		if (len(hits) > 0) != c.wantHits {
			t.Errorf("%s (request ids %v): hits %v, want hit %v", c.in, c.reqIDs, hits, c.wantHits)
		}
	}
}

func TestScanGridViewKeys(t *testing.T) {
	g := "2001-02-03T04:10:06.123Z"
	for in, want := range map[string]bool{
		`{"samples":[{"at":"` + g + `","value":1}]}`: false,
		`{"observed_at":"` + g + `"}`:                false,
		`{"window":{"start":"` + g + `"}}`:           false,
		`{"fault_at":"` + g + `"}`:                   true,
		`{"note":"injected at ` + g + `"}`:           true,
		`{"at":"` + strings.ToLower(g) + `"}`:        true,
		`{"x":"2001-02-03T04%3A10%3A06.123Z"}`:       true,
	} {
		if got := len(factoryeval.ScanGrid([]byte(in), []string{g}, true)) > 0; got != want {
			t.Errorf("view %s: hit %v, want %v", in, got, want)
		}
	}
	if len(factoryeval.ScanGrid([]byte(`{"samples":[{"at":"`+g+`","value":1}]}`), []string{g}, false)) == 0 {
		t.Error("outside the view a sample-spelled truth instant is a hit")
	}
}

func TestInstantSpellingsAndGrid(t *testing.T) {
	ws := windows["ns-window"]
	samples := factoryeval.SampleSpellings(ws, ws.Add(720*time.Second))
	if !samples["2001-02-03T04:05:21.123Z"] || samples["2001-02-03T04:05:21.123456789Z"] {
		t.Fatalf("sample spellings: %v", len(samples))
	}
	tok := factoryeval.TokensOf(nil, []time.Time{ws.Add(15 * time.Second), ws.Add(16*time.Second + 1)}, ws, ws.Add(720*time.Second))
	if !slices.Contains(tok.Grid, "2001-02-03T04:05:21.123Z") || !slices.Contains(tok.Long, "2001-02-03T04:05:21.123456789Z") {
		t.Errorf("on-grid instant: long %v grid %v", tok.Long, tok.Grid)
	}
	for _, s := range []string{"2001-02-03T04:05:22.12345679Z", "2001-02-03T04:05:22.123Z", "2001-02-03T04:05:22.123000000Z"} {
		if !slices.Contains(tok.Long, s) {
			t.Errorf("off-grid instant spelling %s missing from %v", s, tok.Long)
		}
	}
	if len(factoryeval.TokensOf([]string{"f06", "F06", "E2"}, nil, ws, ws).Short) != 2 {
		t.Error("short codes are one case-insensitive spelling each")
	}
}

func TestJSONUnescaped(t *testing.T) {
	for in, want := range map[string]string{
		`"F-SYN"`:       `"F-SYN"`,
		`"target\/svc"`: `"target/svc"`,
		`"a\\u0041"`:    `"a\\u0041"`,
		`"😀 x"`:         "\"\U0001F600 x\"",
		`"é"`:           `"é"`,
	} {
		got, _ := factoryeval.JSONUnescaped([]byte(in))
		if got == nil {
			got = []byte(in)
		}
		if string(got) != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if _, ok := factoryeval.JSONUnescaped([]byte(`{"a":"b\n"}`)); ok {
		t.Error("no \\u or \\/ escape: nothing to decode")
	}
}

func TestBase64CoresEveryAlignment(t *testing.T) {
	cores := factoryeval.Base64Cores(synFault)
	for pre := 0; pre < 6; pre++ {
		for post := 0; post < 4; post++ {
			v := strings.Repeat("x", pre) + synFault + strings.Repeat("y", post)
			for _, enc := range []string{base64.StdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v))} {
				found := false
				for _, c := range cores {
					found = found || strings.Contains(enc, c)
				}
				if !found {
					t.Errorf("prefix %d suffix %d: no core in %s", pre, post, enc)
				}
			}
		}
	}
	for _, c := range cores {
		if len(c) < 8 {
			t.Errorf("core %q shorter than 8", c)
		}
	}
	if len(factoryeval.Base64Cores("abcd")) != 0 {
		t.Error("a 4-byte token has no core of 8 characters")
	}
}

func TestStringValuesAndTruthKeys(t *testing.T) {
	in := `{"a":"F-SYN-","n":7,"b":"FAULT-X","k\"q":"v","truth_inputs_read":false,"truth_accessed":false,"Fault_Target":"svc-104"}`
	if got := string(factoryeval.StringValues([]byte(in))); got != `F-SYN-FAULT-Xvsvc-104` {
		t.Errorf("string values %q", got)
	}
	hits := factoryeval.ScanTruthKeys([]byte(in))
	if len(hits) != 1 || !strings.Contains(hits[0], "Fault_Target") {
		t.Errorf("truth keys %v", hits)
	}
	for _, k := range []string{"faultTarget", "fault", "injected_at", "catalogue", "scenario_key", "campaignId", "actuator", "restored_at",
		"seed", "experiment", "ground_truth", "groundTruth", "x.fault", "DEFAULT_FAULT"} {
		if len(factoryeval.ScanTruthKeys([]byte(`{"`+k+`":1}`))) != 1 {
			t.Errorf("key %s not a truth-named key", k)
		}
	}
	for _, k := range []string{`{"families":[{"family":"http"}]}`, `{"target":"deployment/svc-001"}`, `{"note":"fault injected"}`,
		`{"default_mode":"OBSERVE"}`, `{"isDefault":true}`, `{"experimental":true}`, `{"background_truthiness":1}`} {
		if h := factoryeval.ScanTruthKeys([]byte(k)); len(h) != 0 {
			t.Errorf("%s: %v", k, h)
		}
	}
}

func TestScanNumericBoundaries(t *testing.T) {
	tok := []string{"201.314159265", "981173307123"}
	for in, want := range map[string]bool{
		`{"t":201.314159265}`:       true,
		`{"t":1201.314159265}`:      false,
		`{"t":201.3141592651}`:      false,
		`{"t":201.314159265e3}`:     false,
		`{"id":"ev-981173307123"}`:  true,
		`{"id":"ev-9811733071234"}`: false,
		`{"t":-201.314159265}`:      true,
	} {
		if got := len(factoryeval.ScanNumeric([]byte(in), tok)) > 0; got != want {
			t.Errorf("%s: hit %v, want %v", in, got, want)
		}
	}
}

func TestScanExceptKeysSecondPrecision(t *testing.T) {
	sec := "2001-02-03T04:08:27Z"
	for in, want := range map[string]bool{
		`{"decided_at":"` + sec + `"}`:   false,
		`{"now": "` + sec + `"}`:         false, // pretty-printed governance input
		`{"decided_at" :"` + sec + `"}`:  true,  // not the producers' spelling
		`{"xdecided_at":"` + sec + `"}`:  true,
		`{"evaluated_at":"` + sec + `"}`: false,
		`{"restored_at":"` + sec + `"}`:  true,
		`{"note":"at ` + sec + `"}`:      true,
		`{"at":"` + sec + `x"}`:          true,
		`{"x":"2001-02-03t04:08:27z"}`:   true,
	} {
		if got := len(factoryeval.ScanExceptKeys([]byte(in), []string{sec}, factoryeval.BrainTimeKeys)) > 0; got != want {
			t.Errorf("%s: hit %v, want %v", in, got, want)
		}
	}
	ws := windows["ns-window"]
	tok := factoryeval.TokensOf(nil, []time.Time{ws.Add(201*time.Second + 314159265), ws.Add(300 * time.Second)}, ws, ws.Add(720*time.Second))
	if !slices.Contains(tok.Second, "2001-02-03T04:08:27Z") || len(tok.Second) != 2 {
		t.Errorf("second tokens %v", tok.Second)
	}
	if !slices.Contains(tok.Numeric, "201.314159265") || slices.Contains(tok.Numeric, "300") {
		t.Errorf("numeric tokens %v", tok.Numeric)
	}
}

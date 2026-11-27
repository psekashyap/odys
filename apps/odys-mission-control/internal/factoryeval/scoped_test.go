package factoryeval_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
)

// TestScopedSecondExemption (review MINOR-3): a second-precision truth
// spelling is exempt only as the exact value at one of the member kind's
// own time paths; the bare-key exemption of PHASE-H-FIX (any member, any
// depth) is gone.
func TestScopedSecondExemption(t *testing.T) {
	sec := "2001-02-03T04:08:27Z"
	s := factoryeval.NewScanner(factoryeval.Tokens{Second: []string{sec}})
	for _, tc := range []struct {
		m    factoryeval.Member
		in   string
		want bool
	}{
		// the review's probe: a generic key under a neutral parent
		{factoryeval.MemberDecision, `{"truthy":{"start":"` + sec + `"}}`, true},
		{factoryeval.MemberGovernance, `{"truthy":{"now":"` + sec + `"}}`, true},
		{factoryeval.MemberODYS, `{"a":{"from":"` + sec + `"}}`, true},
		// the member's own paths
		{factoryeval.MemberDecision, `{"decided_at":"` + sec + `"}`, false},
		{factoryeval.MemberDecision, `{"rounds":[{"started_at":"` + sec + `"}]}`, false},
		{factoryeval.MemberGovernance, `{"evaluated_at": "` + sec + `"}`, false},
		{factoryeval.MemberGovernance, `{"rules":[{"values":{"now":"` + sec + `"}}]}`, false},
		{factoryeval.MemberODYS, `{"window":{"from":"` + sec + `","to":"x"}}`, false},
		{factoryeval.MemberView, `{"kubernetes":{"events":[{"at":"` + sec + `"}]}}`, false},
		{factoryeval.MemberIndex, `{"episodes":[{"window":{"start":"` + sec + `"}}]}`, false},
		// another member kind's path is not this member's
		{factoryeval.MemberDecision, `{"evaluated_at":"` + sec + `"}`, true},
		{factoryeval.MemberRecord, `{"decided_at":"` + sec + `"}`, true},
		{factoryeval.MemberView, `{"decided_at":"` + sec + `"}`, true},
		// free text, other spellings, escapes
		{factoryeval.MemberDecision, `{"summary":"at ` + sec + `"}`, true},
		{factoryeval.MemberDecision, `{"decided_at":"` + strings.ToLower(sec) + `"}`, true},
		{factoryeval.MemberDecision, `{"decided_at":"2001-02-03T04:08:27` + "\\" + `u005a"}`, true},
		// an exempt occurrence does not cover a second one elsewhere
		{factoryeval.MemberDecision, `{"decided_at":"` + sec + `","note":"` + sec + `"}`, true},
		// not one JSON value: no path is known, so every occurrence hits
		{factoryeval.MemberDecision, `{"decided_at":"` + sec + `"} trailing`, true},
	} {
		if got := len(s.Scan(tc.m, []byte(tc.in))) > 0; got != tc.want {
			t.Errorf("member %d %s: hit %v, want %v (%v)", tc.m, tc.in, got, tc.want, s.Scan(tc.m, []byte(tc.in)))
		}
	}
}

// TestViewQuotedSeconds: the view-quoted rule (added after a genuine hit)
// exempts a second spelling only when the bundle's view holds it at its own
// time paths, only in Brain decision and trace records, and counts it.
func TestViewQuotedSeconds(t *testing.T) {
	sec, other := "2001-02-03T04:08:27Z", "2001-02-03T04:09:00Z"
	view := []byte(`{"kubernetes":{"events":[{"at":"` + sec + `"}]},"logs":[{"at":"2001-02-03T04:08:27.5Z"}]}`)
	vs := factoryeval.ViewSeconds(view)
	if !vs[sec] || len(vs) != 1 {
		t.Fatalf("view seconds %v", vs)
	}
	s := factoryeval.NewScanner(factoryeval.Tokens{Second: []string{sec, other}}).Context("ep-00000000000000000000", vs)
	for _, tc := range []struct {
		m    factoryeval.Member
		in   string
		want bool
	}{
		{factoryeval.MemberDecision, `{"summary":"event at ` + sec + `"}`, false},  // quoted from the view
		{factoryeval.MemberDecision, `{"summary":"event at ` + other + `"}`, true}, // not in the view
		{factoryeval.MemberGovernance, `{"note":"` + sec + `"}`, true},             // only decision/trace records
		{factoryeval.MemberODYS, `{"note":"` + sec + `"}`, true},                   // features and scores never quote
		{factoryeval.MemberRecord, `{"note":"` + sec + `"}`, true},                 // the chunk store never quotes
		{factoryeval.MemberDecision, `{"summary":"` + strings.ToLower(sec) + `"}`, true},
	} {
		if got := len(s.Scan(tc.m, []byte(tc.in))) > 0; got != tc.want {
			t.Errorf("member %d %s: hit %v, want %v", tc.m, tc.in, got, tc.want)
		}
	}
	if n, occ := s.ViewQuoted(); n != 1 || occ != 1 {
		t.Errorf("view-quoted count %d tokens, %d occurrences", n, occ)
	}
	// without a context nothing is view-quoted
	if len(factoryeval.NewScanner(factoryeval.Tokens{Second: []string{sec}}).Scan(factoryeval.MemberDecision, []byte(`{"summary":"`+sec+`"}`))) == 0 {
		t.Error("a scanner without the bundle's view exempted a quoted second")
	}
}

// TestScopedTruthKey: a truth-named key is exempt only at its one path, in
// governance, with the bundle's own episode id.
func TestScopedTruthKey(t *testing.T) {
	ep := "ep-0123456789abcdef0123"
	s := factoryeval.NewScanner(factoryeval.Tokens{}).Context(ep, nil)
	for _, tc := range []struct {
		m    factoryeval.Member
		in   string
		want bool
	}{
		{factoryeval.MemberGovernance, `{"connector_request":{"correlation":{"experiment_id":"` + ep + `"}}}`, false},
		{factoryeval.MemberGovernance, `{"connector_request":{"correlation":{"experiment_id":"ep-ffffffffffffffffffff"}}}`, true},
		{factoryeval.MemberGovernance, `{"correlation":{"experiment_id":"` + ep + `"}}`, true},
		{factoryeval.MemberDecision, `{"connector_request":{"correlation":{"experiment_id":"` + ep + `"}}}`, true},
		{factoryeval.MemberGovernance, `{"connector_request":{"correlation":{"experiment_id":"` + ep + `","fault_id":"x"}}}`, true},
	} {
		if got := len(s.Scan(tc.m, []byte(tc.in))) > 0; got != tc.want {
			t.Errorf("member %d %s: hit %v, want %v", tc.m, tc.in, got, tc.want)
		}
	}
}

// TestDualGridSpellings: a dual-cadence bundle's lattice is the 5 s one
// from 15 s before the window start; it contains the 15 s lattice, and a
// truth instant off it stays a long token.
func TestDualGridSpellings(t *testing.T) {
	ws := time.Date(2001, 2, 3, 4, 5, 6, 123456789, time.UTC)
	end := ws.Add(720 * time.Second)
	g15, g5 := factoryeval.SampleSpellingsGrid(ws, end, factoryeval.Grid15s), factoryeval.SampleSpellingsGrid(ws, end, factoryeval.GridDual)
	for sp := range g15 {
		if !g5[sp] {
			t.Fatalf("the dual lattice lacks the 15 s sample %s", sp)
		}
	}
	at := func(d time.Duration) time.Time { return ws.Add(d).Truncate(time.Millisecond) }
	for _, tc := range []struct {
		t    time.Time
		grid bool
	}{{at(5 * time.Second), true}, {at(-15 * time.Second), true}, {at(-10 * time.Second), true}, {at(-20 * time.Second), false},
		{at(7 * time.Second), false}} {
		tok := factoryeval.TokensOfGrid(nil, []time.Time{tc.t}, ws, end, factoryeval.GridDual)
		if got := len(tok.Grid)+len(tok.GridSample) > 0; got != tc.grid {
			t.Errorf("%s: grid %v, want %v (long %v)", tc.t.Format(time.RFC3339Nano), got, tc.grid, tok.Long)
		}
	}
	// a full-precision instant next to a 5 s sample stays a long token in
	// that spelling (only its millisecond truncation is spelled like the sample)
	near := ws.Add(5*time.Second + 1)
	if tok := factoryeval.TokensOfGrid(nil, []time.Time{near}, ws, end, factoryeval.GridDual); !slices.Contains(tok.Long, near.Format(time.RFC3339Nano)) {
		t.Errorf("full-precision spelling is not long: %v", tok.Long)
	}
	// numeric: a 5 s sample offset is not a token, another sub-ms offset is
	tok := factoryeval.TokensOfGrid(nil, []time.Time{at(10 * time.Second), ws.Add(201*time.Second + 314159265)}, ws, end, factoryeval.GridDual)
	if slices.Contains(tok.Numeric, factoryeval.NumericSpellingsGrid(at(10*time.Second), ws, end, factoryeval.Grid15s)[0]) {
		t.Errorf("a 5 s sample offset is a numeric token: %v", tok.Numeric)
	}
	if !slices.Contains(tok.Numeric, "201.314159265") {
		t.Errorf("numeric tokens %v", tok.Numeric)
	}
}

// TestSecurityReviewTightenings: the review's MINOR-1, -2, -4 and -5.
func TestSecurityReviewTightenings(t *testing.T) {
	sec := "2001-02-03T04:08:27Z"
	vs := map[string]bool{sec: true}
	ep := "ep-0123456789abcdef0123"
	s := factoryeval.NewScanner(factoryeval.Tokens{Second: []string{sec}}).Context(ep, vs)
	// MINOR-1: a view-held second beside a sub-second or offset fragment is a hit
	for in, want := range map[string]bool{
		`{"summary":"Killing event at ` + sec + ` after the baseline"}`:    false,
		`{"summary":"Killing event at ` + sec + ` (1 crash/kill events)"}`: false,
		`{"summary":"event at ` + sec + `."}`:                              false,
		`{"summary":"event at ` + sec + ` (+123.456789 ms)"}`:              true,
		`{"summary":"event at ` + sec + ` (123.4 ms)"}`:                    true,
		`{"summary":"event at ` + sec + `.123456"}`:                        true,
		`{"summary":"event at ` + sec + ` +0.5"}`:                          true,
		`{"summary":"event at ` + sec + `123"}`:                            true,
		`{"summary":"event at 12.5 ms + ` + sec + `"}`:                     true,
	} {
		if got := len(s.Scan(factoryeval.MemberDecision, []byte(in))) > 0; got != want {
			t.Errorf("MINOR-1 %s: hit %v, want %v", in, got, want)
		}
	}
	// MINOR-4: a key containing ".", "[" or "]" never matches a scoped path
	for in, want := range map[string]bool{
		`{"incident":{"opened_at":"` + sec + `"}}`:     false,
		`{"incident.opened_at":"` + sec + `"}`:         true,
		`{"rules[]":{"values":{"now":"` + sec + `"}}}`: true,
	} {
		m := factoryeval.MemberDecision
		if strings.Contains(in, "rules") {
			m = factoryeval.MemberGovernance
		}
		plain := factoryeval.NewScanner(factoryeval.Tokens{Second: []string{sec}})
		if got := len(plain.Scan(m, []byte(in))) > 0; got != want {
			t.Errorf("MINOR-4 %s: hit %v, want %v", in, got, want)
		}
	}
	kp := factoryeval.NewScanner(factoryeval.Tokens{}).Context(ep, nil)
	if len(kp.Scan(factoryeval.MemberGovernance, []byte(`{"connector_request.correlation.experiment_id":"`+ep+`"}`))) == 0 {
		t.Error("MINOR-4: a dotted key aliased the connector path")
	}
	// I-1: the unscopable sentinel quoted in a hit is printable (no NUL)
	hits := kp.Scan(factoryeval.MemberGovernance, []byte(`{"connector_request.correlation":{"experiment_id":"`+ep+`"}}`))
	if len(hits) == 0 {
		t.Error("I-1: a truth-named key under a dotted key was not a hit")
	}
	for _, h := range hits {
		if strings.ContainsRune(h, 0) || !strings.Contains(h, "[unscopable-key]") {
			t.Errorf("I-1: hit %q does not name the printable sentinel", h)
		}
	}
	// MINOR-5: the connector-key exemption is counted
	if len(kp.Scan(factoryeval.MemberGovernance, []byte(`{"connector_request":{"correlation":{"experiment_id":"`+ep+`"}}}`))) != 0 || kp.KeyExempted() != 1 {
		t.Errorf("MINOR-5: key exemptions %d", kp.KeyExempted())
	}
	// MINOR-2: a 5 s-only lattice instant is exempt in the view only at a metric sample time
	ws := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	five := ws.Add(5 * time.Second).Format(time.RFC3339Nano)
	tok := factoryeval.TokensOfGrid(nil, []time.Time{ws.Add(5 * time.Second)}, ws, ws.Add(720*time.Second), factoryeval.GridDual)
	if len(tok.GridSample) == 0 || len(tok.Grid) != 0 {
		t.Fatalf("tokens %+v", tok)
	}
	g := factoryeval.NewScanner(tok)
	for in, want := range map[string]bool{
		`{"metrics":[{"samples":[{"at":"` + five + `","value":1}]}]}`: false,
		`{"kubernetes":{"events":[{"at":"` + five + `"}]}}`:           true,
		`{"logs":[{"at":"` + five + `"}]}`:                            true,
		`{"traces":[{"start":"` + five + `"}]}`:                       true,
	} {
		if got := len(g.Scan(factoryeval.MemberView, []byte(in))) > 0; got != want {
			t.Errorf("MINOR-2 %s: hit %v, want %v", in, got, want)
		}
	}
	if len(g.Scan(factoryeval.MemberDecision, []byte(`{"x":"`+five+`"}`))) == 0 {
		t.Error("MINOR-2: a 5 s lattice spelling outside the view is not a hit")
	}
	// the 15 s lattice keeps its rule (unchanged)
	t15 := factoryeval.TokensOfGrid(nil, []time.Time{ws.Add(15 * time.Second)}, ws, ws.Add(720*time.Second), factoryeval.GridDual)
	if len(t15.Grid) == 0 || len(t15.GridSample) != 0 {
		t.Errorf("15 s lattice token %+v", t15)
	}
}

// TestPostSealCovers5s (security re-check R-2): only a 5 s evaluation bound
// to exactly the given 5 s view (cadence, profile, step, bound and scanned
// digest), with the record naming it ARCHIVED and ok exactly true, covers it.
func TestPostSealCovers5s(t *testing.T) {
	sha, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	yes, no := true, false
	mk := func(edit func(p *factoryeval.Parsed)) *factoryeval.Parsed {
		se := &factoryeval.SequenceEval{Schema: factoryeval.SequenceEval5sSchema}
		se.ViewBinding = &struct {
			BoundCadence        string  `json:"bound_cadence"`
			BoundProfile        string  `json:"bound_profile"`
			BoundSHA256         string  `json:"bound_sha256"`
			ScannedViewSHA256   string  `json:"scanned_view_sha256"`
			GridStepS           float64 `json:"grid_step_s"`
			DatasetRecordSHA256 string  `json:"dataset_record_sha256"`
		}{BoundCadence: "5s", BoundProfile: "BRAIN_5S", BoundSHA256: sha, ScannedViewSHA256: sha, GridStepS: 5}
		p := &factoryeval.Parsed{SeqEval: se, PostSeal: &yes, Plane5s: factoryeval.Plane5s{Status: "ARCHIVED", SHA256: sha, Exported: true}}
		if edit != nil {
			edit(p)
		}
		return p
	}
	for name, tc := range map[string]struct {
		p    *factoryeval.Parsed
		sha  string
		want bool
	}{
		"bound to the 5 s view, ok true":   {mk(nil), sha, true},
		"digest mismatch (another view)":   {mk(nil), other, false},
		"no 5 s view asked":                {mk(nil), "", false},
		"v1 schema":                        {mk(func(p *factoryeval.Parsed) { p.SeqEval.Schema = factoryeval.SequenceEvalSchema }), sha, false},
		"no view binding":                  {mk(func(p *factoryeval.Parsed) { p.SeqEval.ViewBinding = nil }), sha, false},
		"bound to the 15 s view":           {mk(func(p *factoryeval.Parsed) { p.SeqEval.ViewBinding.BoundCadence = "15s" }), sha, false},
		"profile not BRAIN_5S":             {mk(func(p *factoryeval.Parsed) { p.SeqEval.ViewBinding.BoundProfile = "FACTORY_72427B7" }), sha, false},
		"step 15":                          {mk(func(p *factoryeval.Parsed) { p.SeqEval.ViewBinding.GridStepS = 15 }), sha, false},
		"scanned another view":             {mk(func(p *factoryeval.Parsed) { p.SeqEval.ViewBinding.ScannedViewSHA256 = other }), sha, false},
		"ok false":                         {mk(func(p *factoryeval.Parsed) { p.PostSeal = &no }), sha, false},
		"unreadable verdict":               {mk(func(p *factoryeval.Parsed) { p.PostSeal, p.PostSealMalformed = nil, true }), sha, false},
		"no sequence evaluation":           {mk(func(p *factoryeval.Parsed) { p.SeqEval, p.PostSeal = nil, nil }), sha, false},
		"record does not name it ARCHIVED": {mk(func(p *factoryeval.Parsed) { p.Plane5s.Exported = false }), sha, false},
	} {
		if got := tc.p.PostSealCovers5s(tc.sha); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

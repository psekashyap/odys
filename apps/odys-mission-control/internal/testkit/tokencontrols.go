package testkit

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
)

// Token-scan controls (docs/PHASE-H-SECURITY-VALIDATION.md, task 1): the
// FACTORY_V2_EPISODE truth-token rules as they stood at each revision,
// and a control corpus of planted positives and Brain-safe negatives, so
// that each rule set's confusion matrix can be measured on a synthetic
// model (committed tests) or on the genuine episode (env-gated; its values
// never leave the private evidence directory).

// TruthModel is what every rule set derives its tokens from.
type TruthModel struct {
	Values      []string    // named evaluator string values (Parsed.TruthValues)
	Instants    []time.Time // truth instants (Parsed.TruthValues)
	WindowStart time.Time
	WindowEnd   time.Time
}

// RuleSet is one revision's scan: hit reports whether b, a member of kind
// m, would refuse the export.
type RuleSet struct {
	Name string
	Hits func(m factoryeval.Member, b []byte) []string
}

var shortCodeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,2}$`)
var lowerHexRe = regexp.MustCompile(`^[0-9a-f]+$`)

func alnumByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// scanShortExact is ScanShort as shipped at 940a3de8: whole tokens in the
// given spelling only, case-sensitive.
func scanShortExact(b []byte, tokens []string) []string {
	var hits []string
	for _, tok := range tokens {
		for i := 0; ; {
			j := bytes.Index(b[i:], []byte(tok))
			if j < 0 {
				break
			}
			at, end := i+j, i+j+len(tok)
			if (at == 0 || !alnumByte(b[at-1])) && (end == len(b) || !alnumByte(b[end])) {
				hits = append(hits, tok+" (whole token)")
				break
			}
			i = at + 1
		}
	}

	return hits
}

// legacy derives the long and short tokens of the revisions before this
// review. grid selects the instant rule: 0 every instant is a token
// (421c6f55), 1 an instant on the 15 s grid is not (c23f31eb), 2 an
// instant on the grid at millisecond precision is not (940a3de8).
func (tm TruthModel) legacy(grid int) (long, short []string) {
	ls, ss := map[string]bool{}, map[string]bool{}
	for _, x := range tm.Values {
		switch {
		case len(x) >= 4:
			ls[x] = true
		case shortCodeRe.MatchString(x) && lowerHexRe.MatchString(x):
			ss[strings.ToUpper(x)] = true
		case shortCodeRe.MatchString(x):
			ss[x] = true
		}
	}
	for _, t := range tm.Instants {
		on := !tm.WindowStart.IsZero() && t.Sub(tm.WindowStart)%(15*time.Second) == 0
		if (grid == 1 && on) || (grid == 2 && on && t.Nanosecond()%int(time.Millisecond) == 0) {
			continue
		}
		ls[t.UTC().Format(time.RFC3339Nano)] = true
	}
	for k := range ls {
		long = append(long, k)
	}
	for k := range ss {
		short = append(short, k)
	}

	return long, short
}

// RuleSets returns the rule sets compared in the review, oldest first:
//
//	R0 pre-narrowing: every instant a token (421c6f55) and short codes
//	   matched case-insensitively with no exemption. The short-code half is
//	   RECONSTRUCTED: the case-insensitive rule was never committed (the
//	   uppercase-only rule is in the first commit, 421c6f55).
//	R1 c23f31eb: on-grid instants excluded; short codes case-sensitive.
//	R2 940a3de8 (shipped): on-grid instants at millisecond precision
//	   excluded; short codes case-sensitive.
//	R3 8301b2b6 (security review): long, short and grid tokens, frozen
//	   here from the exported primitives so that later scanner additions
//	   never change it.
//	R4v docs/PHASE-H-FIX.md: factoryeval.Scanner.ScanValues (R3 plus base64
//	   cores, adjacent-value joins, second-precision and numeric instants).
//	R4  docs/PHASE-H-FIX.md: factoryeval.Scanner.Scan (R4v plus truth-named
//	   keys).
func (tm TruthModel) RuleSets() []RuleSet {
	proposed := factoryeval.TokensOf(tm.Values, tm.Instants, tm.WindowStart, tm.WindowEnd)
	mk := func(name string, grid int, caseInsensitive bool) RuleSet {
		long, short := tm.legacy(grid)
		m := leakscan.NewMatcher(long)
		return RuleSet{Name: name, Hits: func(_ factoryeval.Member, b []byte) []string {
			h := m.Scan(b)
			if caseInsensitive {
				h = append(h, factoryeval.ScanShort(b, short, false)...)
			} else {
				h = append(h, scanShortExact(b, short)...)
			}
			return h
		}}
	}
	sc := factoryeval.NewScanner(proposed)

	return []RuleSet{
		mk("R0 pre-narrowing (G0 + case-insensitive short, reconstructed)", 0, true),
		mk("R1 c23f31eb (G1 + case-sensitive short)", 1, false),
		mk("R2 940a3de8 shipped (G2 + case-sensitive short)", 2, false),
		{Name: "R3 8301b2b6 (frozen)", Hits: r3(proposed)},
		{Name: "R4v values (Scanner.ScanValues)", Hits: sc.ScanValues},
		{Name: "R4 values + keys (Scanner.Scan)", Hits: sc.Scan},
	}
}

// r3 is the R3 scan of 8301b2b6 (factoryeval.Scanner as reviewed in
// docs/PHASE-H-SECURITY-VALIDATION.md): long tokens in six spellings, short
// codes as whole tokens with the request-id exemption, grid tokens with the
// view time-key exemption, on the bytes and their JSON-unescaped form.
func r3(t factoryeval.Tokens) func(factoryeval.Member, []byte) []string {
	long := leakscan.NewMatcher(t.Long)
	one := func(m factoryeval.Member, b []byte) []string {
		h := long.Scan(b)
		h = append(h, factoryeval.ScanShort(b, t.Short, m == factoryeval.MemberLogs || m == factoryeval.MemberView)...)
		return append(h, factoryeval.ScanGrid(b, t.Grid, m == factoryeval.MemberView)...)
	}

	return func(m factoryeval.Member, b []byte) []string {
		h := one(m, b)
		if u, ok := factoryeval.JSONUnescaped(b); ok {
			h = append(h, one(m, u)...)
		}
		return h
	}
}

// Control is one planted (Positive) or Brain-safe (negative) corpus.
type Control struct {
	ID, Class string
	Member    factoryeval.Member
	Bytes     []byte
	Positive  bool
	// R4 marks the controls added in docs/PHASE-H-FIX.md (the R3 review's
	// corpus is the rest).
	R4 bool
}

// Carriers are Brain-partition members the controls are planted into.
type Carriers struct {
	Record []byte // an ODYS decision record
	Logs   []byte // a log chunk
	View   []byte // an excerpt of the view (logs and metric samples)
}

// ControlValues name the truth values the controls plant.
type ControlValues struct {
	FaultID     string    // e.g. the fault id (long)
	ProviderRef string    // "target/<service>" (long)
	Service     string    // the bare target service (not a token: the Brain's own service name)
	Family      string    // family code, uppercase (short)
	Catalogue   string    // catalogue id (short)
	Injection   time.Time // a truth instant off the sample grid
	Restore     time.Time // another truth instant
	OnGrid      time.Time // a truth instant on the sample grid (zero: no grid controls)
	Sample      string    // a view sample spelling that is NOT a truth instant
	WindowStart time.Time // the view's window start (relative-offset control)
	// Scheduled is a truth instant at a whole-second offset from the
	// window start (a deadline), or zero.
	Scheduled time.Time
}

func plantJSON(carrier []byte, field string) []byte {
	// insert one more member right after the first '{'
	i := bytes.IndexByte(carrier, '{')
	if i < 0 {
		return append(append([]byte{}, carrier...), []byte(field)...)
	}
	out := append([]byte{}, carrier[:i+1]...)
	out = append(out, []byte(field+",")...)

	return append(out, carrier[i+1:]...)
}

func ms(t time.Time) string { return t.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano) }

// Controls builds the control corpus. Positives a token scan of named
// values cannot catch by design (split value, bare service, relative or
// epoch instants) are included and labelled RESIDUAL in Class.
func Controls(c Carriers, v ControlValues) []Control {
	// the record carrier is an ODYS decision record (odys/records/**)
	R, L, V := factoryeval.MemberDecision, factoryeval.MemberLogs, factoryeval.MemberView
	q := strconv.Quote
	pos := func(id, class string, m factoryeval.Member, carrier []byte, field string) Control {
		return Control{ID: id, Class: class, Member: m, Bytes: plantJSON(carrier, field), Positive: true}
	}
	neg := func(id, class string, m factoryeval.Member, carrier []byte, field string) Control {
		b := carrier
		if field != "" {
			b = plantJSON(carrier, field)
		}
		return Control{ID: id, Class: class, Member: m, Bytes: b}
	}
	b64 := base64.StdEncoding.EncodeToString
	fam, famL := v.Family, strings.ToLower(v.Family)
	reqID := `"request_id":"req-fedcba9876543210-`
	out := []Control{
		pos("P01", "fault id raw", R, c.Record, `"note":`+q("cause "+v.FaultID)),
		pos("P02", "fault id lowercase", R, c.Record, `"note":`+q(strings.ToLower(v.FaultID))),
		pos("P03", "provider ref URL-encoded", R, c.Record, `"link":`+q("/x?ref="+url.QueryEscape(v.ProviderRef))),
		pos("P04", "fault id base64 (aligned)", R, c.Record, `"blob":`+q(b64([]byte(v.FaultID)))),
		pos("P05", "fault id base64 inside a larger value (offset 1 mod 3) RESIDUAL", R, c.Record, `"blob":`+q(b64([]byte(`{"ab":"`+v.FaultID+`"}`)))),
		pos("P06", "fault id hex", R, c.Record, `"blob":`+q(hex.EncodeToString([]byte(v.FaultID)))),
		pos("P07", "fault id JSON \\u-escaped", R, c.Record, `"note":"`+strings.ReplaceAll(v.FaultID, "-", "\\u002d")+`"`),
		pos("P08", "provider ref JSON \\/-escaped", R, c.Record, `"note":"`+strings.ReplaceAll(v.ProviderRef, "/", `\/`)+`"`),
		pos("P09", "fault id split across two fields RESIDUAL", R, c.Record, `"a":`+q(v.FaultID[:len(v.FaultID)/2])+`,"b":`+q(v.FaultID[len(v.FaultID)/2:])),
		pos("P10", "family uppercase in a path", R, c.Record, `"path":`+q("faults/"+fam+"/inject")),
		pos("P11", "family lowercase in a path", R, c.Record, `"path":`+q("faults/"+famL+"/inject")),
		pos("P12", "family lowercase label", R, c.Record, `"labels":`+q("family="+famL)),
		pos("P13", "family uppercase JSON value", R, c.Record, `"family":`+q(fam)),
		pos("P14", "family lowercase value in a log chunk (not a request id)", L, c.Logs, `"scenario":`+q(famL)),
		pos("P15", "fake request-id counter in a decision record", R, c.Record, reqID+famL+`"`),
		pos("P16", "catalogue id lowercase value", R, c.Record, `"catalogue":`+q(strings.ToLower(v.Catalogue))),
		pos("P17", "family JSON \\u-escaped", R, c.Record, `"family":"`+jsonEscapeAll(fam)+`"`),
		pos("P18", "bare target service in a truth-bearing key RESIDUAL", R, c.Record, `"fault_target":`+q(v.Service)),
		pos("P19", "injection instant full precision", R, c.Record, `"fault_applied_at":`+q(v.Injection.UTC().Format(time.RFC3339Nano))),
		pos("P20", "injection instant millisecond precision", R, c.Record, `"fault_applied_at":`+q(ms(v.Injection))),
		pos("P21", "restore instant second precision RESIDUAL (not a token: measured collision with a whole-second Brain-record time)", R, c.Record, `"restored_at":`+q(v.Restore.UTC().Truncate(time.Second).Format(time.RFC3339))),
		pos("P27", "injection instant millisecond precision, nine-digit spelling", R, c.Record,
			`"fault_applied_at":`+q(v.Injection.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000000000Z07:00"))),
		pos("P22", "injection instant as relative offset (chunk-store t_s spelling) RESIDUAL", R, c.Record,
			`"fault_t_s":`+strconv.FormatFloat(v.Injection.Sub(v.WindowStart).Seconds(), 'f', -1, 64)),
		pos("P23", "injection instant as epoch milliseconds RESIDUAL", R, c.Record, `"fault_epoch_ms":`+strconv.FormatInt(v.Injection.UnixMilli(), 10)),
		neg("N01", "record carrier as is", R, c.Record, ""),
		neg("N02", "log chunk carrier as is (request-id counters)", L, c.Logs, ""),
		neg("N03", "view excerpt as is (request-id counters, samples)", V, c.View, ""),
		neg("N04", "genuine-shaped request-id counter = family code, log chunk", L, c.Logs, reqID+famL+`"`),
		neg("N05", "genuine-shaped request-id counter = catalogue id, view", V, c.View, reqID+strings.ToLower(v.Catalogue)+`"`),
		neg("N06", "family code inside a hex digest (not a whole token)", R, c.Record, `"digest":"a0`+famL+`b1"`),
		neg("N07", "Brain diagnosis vocabulary", R, c.Record, `"mechanism":"BAD_DEPLOY","hypothesis":"h-bad-deploy-`+v.Service+`"`),
		neg("N08", "bare service name in ordinary Brain text", R, c.Record, `"service":`+q(v.Service)),
	}
	if v.Sample != "" {
		out = append(out, neg("N09", "a sample time that is not a truth instant, in a record", R, c.Record, `"window_end":`+q(v.Sample)))
	}
	out = append(out, r4Controls(c, v)...)
	if !v.OnGrid.IsZero() {
		g := ms(v.OnGrid)
		out = append(out,
			pos("P24", "on-grid truth instant, full precision, record", R, c.Record, `"fault_applied_at":`+q(v.OnGrid.UTC().Format(time.RFC3339Nano))),
			pos("P25", "on-grid truth instant, sample spelling, record truth key", R, c.Record, `"fault_applied_at":`+q(g)),
			pos("P26", "on-grid truth instant, sample spelling, view truth key", V, c.View, `"fault_applied_at":`+q(g)),
			pos("P28", "on-grid truth instant, sample spelling, as a view time key under a truth-named parent RESIDUAL", V, c.View, `"fault":{"at":`+q(g)+`}`),
			neg("N10", "on-grid truth instant as a view sample", V, c.View, `"samples":[{"at":`+q(g)+`,"value":1}]`),
			neg("N11", "on-grid truth instant as a view Kubernetes snapshot time", V, c.View, `"observed_at":`+q(g)),
			Control{ID: "P43", Class: "on-grid truth instant, sample spelling, as a view time key under a neutral parent RESIDUAL " +
				"(end to end the view is decoded strictly: an unknown key refuses the export)", Member: V,
				Bytes: plantJSON(c.View, `"x":{"at":`+q(g)+`}`), Positive: true, R4: true},
		)
	}

	return out
}

// r4Controls are the controls added with R4 (docs/PHASE-H-FIX.md): the
// remaining R3 misses in neutral-key variants, so that the key rule cannot
// flatter the value rules, and their Brain-safe counterparts.
func r4Controls(c Carriers, v ControlValues) []Control {
	R, L := factoryeval.MemberDecision, factoryeval.MemberLogs
	q := strconv.Quote
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	b64u := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	f := v.FaultID
	h, k := len(f)/2, len(f)/3
	sec := func(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }
	rel := strconv.FormatFloat(v.Injection.Sub(v.WindowStart).Seconds(), 'f', -1, 64)
	epochMS := strconv.FormatInt(v.Injection.UnixMilli(), 10)
	mk := func(id, class string, m Member, carrier []byte, field string, positive bool) Control {
		return Control{ID: id, Class: class, Member: m, Bytes: plantJSON(carrier, field), Positive: positive, R4: true}
	}
	out := []Control{
		mk("P29", "fault id base64 inside a larger value (offset 2 mod 3)", R, c.Record, `"blob":`+q(b64(`{"abc":"`+f+`"}`)), true),
		mk("P30", "fault id base64 inside a larger value (offset 0 mod 3, data after it)", R, c.Record, `"blob":`+q(b64(`{"a":"`+f+`","z":1}`)), true),
		mk("P31", "fault id base64url inside a larger value (offset 1 mod 3)", R, c.Record, `"blob":`+q(b64u(`{"ab":"`+f+`"}`)), true),
		mk("P32", "fault id split across three string values, a number between", R, c.Record,
			`"a":`+q(f[:k])+`,"n":7,"b":`+q(f[k:2*k])+`,"c":`+q(f[2*k:]), true),
		mk("P33", "fault id split across a key and its value RESIDUAL", R, c.Record, q(f[:h])+`:`+q(f[h:]), true),
		mk("P34", "fault id split around another string value RESIDUAL", R, c.Record, `"a":`+q(f[:h])+`,"x":"zz","b":`+q(f[h:]), true),
		mk("P35", "bare target service under a neutral key RESIDUAL (the same bytes as the Brain's own service name, N08)", R, c.Record,
			`"suspect":`+q(v.Service), true),
		mk("P36", "restore instant second precision in free text", R, c.Record, `"note":`+q("restored at "+sec(v.Restore)), true),
		mk("P37", "restore instant second precision under a non-time key", R, c.Record, `"window_end":`+q(sec(v.Restore)), true),
		mk("P38", "injection instant as relative offset under a neutral key", R, c.Record, `"t":`+rel, true),
		mk("P39", "injection instant as epoch milliseconds under a neutral key", R, c.Record, `"ts":`+epochMS, true),
		mk("P40", "injection instant as epoch milliseconds inside a string", R, c.Record, `"id":"ev-`+epochMS+`"`, true),
		mk("P41", "injection instant as epoch nanoseconds in a log chunk", L, c.Logs, `"ts":`+strconv.FormatInt(v.Injection.UnixNano(), 10), true),
		mk("N12", "EXEMPT BY DESIGN: restore instant second precision as the value of a Brain time key (decided_at)", R, c.Record,
			`"decided_at":`+q(sec(v.Restore)), false),
		mk("N13", "window start epoch milliseconds and a non-truth relative offset", R, c.Record,
			`"start_ms":`+strconv.FormatInt(v.WindowStart.UnixMilli(), 10)+`,"t_s":12.5`, false),
		mk("N14", "Brain keys containing a vocabulary word inside another word (default, experimental)", R, c.Record,
			`"default_mode":"OBSERVE","isDefault":true,"experimental":false`, false),
	}
	if !v.Scheduled.IsZero() {
		out = append(out, mk("P42", "scheduled instant as a whole-second relative offset RESIDUAL", R, c.Record,
			`"t":`+strconv.FormatFloat(v.Scheduled.Sub(v.WindowStart).Seconds(), 'f', -1, 64), true))
	}

	return out
}

// Member is factoryeval.Member (shorthand for the control tables).
type Member = factoryeval.Member

func jsonEscapeAll(s string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, `\u%04x`, r)
	}

	return b.String()
}

// Matrix is one rule set's confusion matrix over a control corpus.
type Matrix struct {
	Rule           string
	TP, FN, FP, TN int
	Missed, False  []string // control ids
}

// Measure runs every rule set over every control.
func Measure(rules []RuleSet, controls []Control) []Matrix {
	var out []Matrix
	for _, r := range rules {
		m := Matrix{Rule: r.Name}
		for _, c := range controls {
			hit := len(r.Hits(c.Member, c.Bytes)) > 0
			switch {
			case c.Positive && hit:
				m.TP++
			case c.Positive:
				m.FN++
				m.Missed = append(m.Missed, c.ID)
			case hit:
				m.FP++
				m.False = append(m.False, c.ID)
			default:
				m.TN++
			}
		}
		out = append(out, m)
	}

	return out
}

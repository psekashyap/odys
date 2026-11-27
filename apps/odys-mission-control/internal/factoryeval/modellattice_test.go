package factoryeval_test

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
)

// The F05 pilot shape: a view whose window starts at a nanosecond fraction,
// 5 s metric samples truncated to milliseconds, and a fault action scheduled
// exactly on the view's lattice (window.start + 35 x 15 s), so a model
// window bound equals the evaluator-private instant byte for byte.
const (
	latEP   = "ep-00000000000000000001"
	latSHA  = "1111111111111111111111111111111111111111111111111111111111111111"
	otherVS = "2222222222222222222222222222222222222222222222222222222222222222"
	nine    = "2006-01-02T15:04:05.000000000Z07:00"
)

var latStart = time.Date(2026, 11, 17, 18, 35, 24, 292762534, time.UTC)

func latView() []byte {
	var samples []string
	for k := -3; k <= 144; k++ {
		at := latStart.Add(time.Duration(k) * 5 * time.Second).Truncate(time.Millisecond)
		samples = append(samples, fmt.Sprintf(`{"at": %q, "v": 1}`, at.Format(time.RFC3339Nano)))
	}

	return []byte(fmt.Sprintf(`{"window": {"start": %q, "end": %q}, "metrics": [{"name": "m", "samples": [%s]}]}`,
		latStart.Format(time.RFC3339Nano), latStart.Add(720*time.Second).Format(time.RFC3339Nano), strings.Join(samples, ", ")))
}

func latScanner(t *testing.T, truth time.Time, withLattice bool) *factoryeval.Scanner {
	t.Helper()
	tok := factoryeval.TokensOfGrid(nil, []time.Time{truth}, latStart, latStart.Add(720*time.Second), factoryeval.GridDual)
	s := factoryeval.NewScanner(tok).Context(latEP, nil)
	if withLattice {
		l, err := factoryeval.NewViewLattice(latSHA, latView())
		if err != nil {
			t.Fatal(err)
		}
		s.WithModelLattice(l)
	}

	return s
}

// feature returns an odys.model.features.v1 record (json.dumps spacing) for
// window idx; edit rewrites it before it is returned.
func feature(idx int, sha string, edit func(string) string) []byte {
	from := latStart.Add(time.Duration(idx) * 15 * time.Second)
	to := from.Add(15 * time.Second)
	obs := latestSample(to) // the producer's observed_through (odys-models features.observed_through)
	r := fmt.Sprintf(`{"schema": "odys.model.features.v1", "features": {"x": 0.5}, "source": {"cadence_ok": true, "episode_ref": %q, "observed_through": %q, "sample_interval_s": 5.0, "schema_version": "arena.brainview.v1", "sha256": %q}, "window": {"alignment": "FIXED_GRID_FROM_SOURCE_START", "from": %q, "index": %d, "length_s": 15, "to": %q}}`,
		latEP, obs.Format(nine), sha, from.Format(nine), idx, to.Format(nine))
	if edit != nil {
		r = edit(r)
	}

	return []byte(r)
}

func score(idx int, sha, ep string, edit func(string) string) []byte {
	from := latStart.Add(time.Duration(idx) * 15 * time.Second)
	to := from.Add(15 * time.Second)
	obs := latestSample(to)
	r := fmt.Sprintf(`{"schema": "odys.model.score.v1", "binding": {"brainview_sha256": %q, "episode_ref": %q, "observed_through": %q, "subject": {"id": "svc-000", "kind": "SERVICE"}, "window": {"from": %q, "to": %q}}, "feature_record": {"feature_record_id": "fr:%s:svc-000:w%03d:M1"}, "score": 0.1}`,
		sha, latEP, obs.Format(nine), from.Format(nine), to.Format(nine), ep, idx)
	if edit != nil {
		r = edit(r)
	}

	return []byte(r)
}

// latestSample is the latest latView metric sample at or before t: the
// producer's observed_through for a window ending at t (odys-models
// brainview.View.latest_sample_at). The 5 s samples are millisecond
// truncations of latStart + k x 5 s, so for a window end on the lattice it
// is that end truncated to the millisecond.
func latestSample(t time.Time) time.Time {
	k := int(t.Sub(latStart) / (5 * time.Second))
	for ; k >= -3; k-- {
		if s := latStart.Add(time.Duration(k) * 5 * time.Second).Truncate(time.Millisecond); !s.After(t) {
			return s
		}
	}

	return time.Time{}
}

// truthSample is the nine-digit spelling of the truth instant truncated to
// the millisecond: a truth token, and a 5 s sample time of latView.
func truthSample(truth time.Time) string { return truth.Truncate(time.Millisecond).Format(nine) }

// TestModelLatticeGenuineShape: the genuine records validate and are not
// hits, only because the rule proves their provenance; without the rule they
// are hits (the F05 refusal), and the exemption and side channel are counted.
func TestModelLatticeGenuineShape(t *testing.T) {
	truth := latStart.Add(35 * 15 * time.Second) // = w034.to = w035.from
	for _, rec := range [][]byte{feature(34, latSHA, nil), feature(35, latSHA, nil), score(34, latSHA, latEP, nil), score(35, latSHA, latEP, nil)} {
		if h := latScanner(t, truth, false).Scan(factoryeval.MemberODYS, rec); len(h) == 0 {
			t.Fatalf("control: without the lattice rule the genuine record must be a hit: %s", rec)
		}
		s := latScanner(t, truth, true)
		if h := s.Scan(factoryeval.MemberODYS, rec); len(h) > 0 {
			t.Fatalf("validated record flagged: %v", h)
		}
		// w034: window.to is the truth instant and observed_through its
		// millisecond spelling (the latest sample at or before it); w035:
		// window.from is the truth instant
		want := 1
		if strings.Contains(string(rec), ":w034:") || strings.Contains(string(rec), `"index": 34`) {
			want = 2
		}
		occ, mem, tc := s.ModelLatticeExempted()
		if occ != 3 || mem != 1 || tc != want {
			t.Fatalf("exemption counts occ=%d members=%d truth-coincident=%d, want 3 1 %d", occ, mem, tc, want)
		}
	}
}

// TestModelLatticePlantedLeaks: every planted evaluator value outside a
// proven lattice position stays a hit (negative controls).
func TestModelLatticePlantedLeaks(t *testing.T) {
	truth := latStart.Add(35 * 15 * time.Second)
	tn := truth.Format(nine)
	tms := truth.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00")
	b64 := base64.StdEncoding.EncodeToString([]byte("x" + tn + "y"))
	cases := []struct {
		name string
		m    factoryeval.Member
		rec  []byte
	}{
		{"truth in another field of a valid record", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"features": {`, `"removed": "`+tn+`", "features": {`, 1)
		})},
		{"truth inside free text of a valid record", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"features": {`, `"note": "cleared at `+tn+`", "features": {`, 1)
		})},
		{"truth ms spelling in another field", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"features": {`, `"t": "`+tms+`", "features": {`, 1)
		})},
		{"truth base64 inside a valid record", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"features": {`, `"blob": "`+b64+`", "features": {`, 1)
		})},
		{"index does not match the window", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"index": 34`, `"index": 33`, 1)
		})},
		{"window off the view lattice by 1 ns", factoryeval.MemberODYS, []byte(strings.Replace(string(feature(35, latSHA, nil)),
			latStart.Add(36*15*time.Second).Format(nine), latStart.Add(36*15*time.Second+time.Nanosecond).Format(nine), 1))},
		{"bound to a view not in the bundle", factoryeval.MemberODYS, feature(34, otherVS, nil)},
		{"other episode", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"episode_ref": "`+latEP+`"`, `"episode_ref": "ep-99999999999999999999"`, 1)
		})},
		{"alignment not the fixed grid", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `FIXED_GRID_FROM_SOURCE_START`, `EVENT_ALIGNED`, 1)
		})},
		{"window length not 15 s", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			return strings.Replace(r, `"length_s": 15`, `"length_s": 5`, 1)
		})},
		{"observed_through is the truth instant, not a view sample", factoryeval.MemberODYS, feature(34, latSHA, func(r string) string {
			i := strings.Index(r, `"observed_through": "`) + len(`"observed_through": "`)
			return r[:i] + tn + r[i+len(tn):]
		})},
		{"escaped window value", factoryeval.MemberODYS, []byte(strings.Replace(string(feature(34, latSHA, nil)), `"to": "2026`, `"to": "`+"\\u0032"+`026`, 1))},
		{"same fields in a decision record (member scope)", factoryeval.MemberDecision, feature(34, latSHA, nil)},
		{"same fields in an unscoped record", factoryeval.MemberRecord, feature(34, latSHA, nil)},
		{"score whose feature id names another episode", factoryeval.MemberODYS, score(34, latSHA, "ep-99999999999999999999", nil)},
		{"score with the truth outside the binding", factoryeval.MemberODYS, score(34, latSHA, latEP, func(r string) string {
			return strings.Replace(r, `"score": 0.1`, `"score": 0.1, "at": "`+tn+`"`, 1)
		})},
		{"two JSON values", factoryeval.MemberODYS, append(feature(34, latSHA, nil), feature(35, latSHA, nil)...)},
		// p2 review (lane F): observed_through must be the producer-derived
		// value (the latest view sample at or before the window end), not
		// any earlier view sample: the truth instant's millisecond spelling
		// is itself a 5 s view sample, so a later window's record carrying
		// it is a leak, not provenance
		{"observed_through is a truth-coincident view sample of an earlier window (features)", factoryeval.MemberODYS, feature(40, latSHA, func(r string) string {
			return strings.Replace(r, latestSample(latStart.Add(41*15*time.Second)).Format(nine), truthSample(truth), 1)
		})},
		{"observed_through is a truth-coincident view sample of an earlier window (scores)", factoryeval.MemberODYS, score(40, latSHA, latEP, func(r string) string {
			return strings.Replace(r, latestSample(latStart.Add(41*15*time.Second)).Format(nine), truthSample(truth), 1)
		})},
	}
	for _, tc := range cases {
		if h := latScanner(t, truth, true).Scan(tc.m, tc.rec); len(h) == 0 {
			t.Errorf("%s: planted leak not detected", tc.name)
		}
	}
}

// TestModelLatticeUnrelatedRecordsUnchanged: records with no truth value give
// no hit with or without the rule, and the rule exempts nothing when the
// values are not truth (counts only, no side-channel coincidence).
func TestModelLatticeUnrelatedRecordsUnchanged(t *testing.T) {
	truth := latStart.Add(35*15*time.Second + 2*time.Second + 123456789) // off-lattice truth
	for _, withRule := range []bool{false, true} {
		s := latScanner(t, truth, withRule)
		if h := s.Scan(factoryeval.MemberODYS, feature(10, latSHA, nil)); len(h) > 0 {
			t.Fatalf("withRule=%v: unrelated record flagged: %v", withRule, h)
		}
		if _, _, tc := s.ModelLatticeExempted(); tc != 0 {
			t.Fatalf("truth-coincident count %d for an off-lattice truth", tc)
		}
	}
	// an off-lattice truth planted at window.to cannot validate: hit
	bad := []byte(strings.Replace(string(feature(35, latSHA, nil)), latStart.Add(36*15*time.Second).Format(nine), truth.Format(nine), 1))
	if h := latScanner(t, truth, true).Scan(factoryeval.MemberODYS, bad); len(h) == 0 {
		t.Fatal("off-lattice truth at window.to not detected")
	}
}

// TestModelLatticeAPIFields: in a captured Brain API response a proven
// lattice value is masked only at the endpoint's model-record paths (and in
// the admission detail text), and only when it occurs nowhere else.
func TestModelLatticeAPIFields(t *testing.T) {
	truth := latStart.Add(35 * 15 * time.Second)
	s := latScanner(t, truth, true)
	v := s.ValidatedLatticeValues(score(34, latSHA, latEP, nil))
	if v == nil {
		t.Fatal("genuine score record does not validate")
	}
	proven := map[string]bool{}
	for _, x := range v {
		proven[x] = true
	}
	to, from, obs := v["binding.window.to"], v["binding.window.from"], v["binding.observed_through"]
	dec := func(body string) []byte {
		return []byte("http://127.0.0.1:8796/api/v1/brain/odys/decisions/dec-x\n" + body)
	}
	obsv := func(body string) []byte {
		return []byte("http://127.0.0.1:8796/api/v1/brain/odys/observability\n" + body)
	}
	entry := fmt.Sprintf(`{"data":{"admission":{"entries":[{"window":{"from":%q,"to":%q},"observed_through":%q,"detail":"score window ends %s / observed through %s, after cutoff x"}]}}}`, from, to, obs, to, obs)
	row := fmt.Sprintf(`{"data":{"features":[{"window_from":%q,"window_to":%q,"observed_through":%q}],"subjects":[{"window_to":%q,"points":[{"window_to":%q}]}]}}`, from, to, obs, to, to)
	sc := latScanner(t, truth, false) // the unchanged rules
	for name, b := range map[string][]byte{"admission entry": dec(entry), "observability rows": obsv(row)} {
		if h := sc.Scan(factoryeval.MemberLogs, s.MaskAPIModelFields(b, proven)); len(h) > 0 {
			t.Fatalf("%s: validated fields flagged: %v", name, h)
		}
	}
	for name, b := range map[string][]byte{
		"value also in another field":     dec(strings.Replace(entry, `{"data"`, `{"x":"`+to+`","data"`, 1)),
		"value at a path not in the list": obsv(strings.Replace(row, `"window_to"`, `"cleared"`, 1)),
		"other endpoint":                  []byte(strings.Replace(string(dec(entry)), "/brain/odys/decisions/", "/brain/odys/governance/", 1)),
		"value not in the proven set":     dec(entry),
		"no proven set":                   dec(entry),
		"escaped value at a listed path":  dec(strings.Replace(entry, `"to":"2026`, `"to":"`+"\\u0032"+`026`, 1)),
		"value inside another free text":  dec(strings.Replace(entry, `"detail":"`, `"note":"cleared `+to+`","detail":"`, 1)),
	} {
		pr := proven
		switch name {
		case "no proven set":
			pr = nil
		case "value not in the proven set":
			pr = map[string]bool{from: true, obs: true}
		}
		if len(sc.Scan(factoryeval.MemberLogs, s.MaskAPIModelFields(b, pr))) == 0 {
			t.Errorf("%s: planted leak not detected", name)
		}
	}
}

// TestModelLatticeObservedThroughIsLatest (p2 review, lane F):
// observed_through validates only as the latest view sample at or before the
// window end (the producer's value); an earlier sample of the same window, a
// sample after the window end, or no sample at all does not validate.
func TestModelLatticeObservedThroughIsLatest(t *testing.T) {
	truth := latStart.Add(35 * 15 * time.Second)
	s := latScanner(t, truth, true)
	for _, idx := range []int{0, 10, 34, 35, 47} {
		if s.ValidatedLatticeValues(feature(idx, latSHA, nil)) == nil || s.ValidatedLatticeValues(score(idx, latSHA, latEP, nil)) == nil {
			t.Fatalf("w%03d: the producer-derived record does not validate", idx)
		}
	}
	end := latStart.Add(41 * 15 * time.Second)
	genuine := latestSample(end).Format(nine)
	for name, obs := range map[string]string{
		"earlier sample of the same window": latestSample(end.Add(-5 * time.Second)).Format(nine),
		"sample of an earlier window":       truthSample(truth),
		"first sample after the window end": latStart.Add(124 * 5 * time.Second).Truncate(time.Millisecond).Format(nine),
	} {
		for kind, rec := range map[string][]byte{"features": feature(40, latSHA, nil), "scores": score(40, latSHA, latEP, nil)} {
			bad := []byte(strings.Replace(string(rec), genuine, obs, 1))
			if string(bad) == string(rec) {
				t.Fatalf("%s/%s: edit did not apply", name, kind)
			}
			if v := s.ValidatedLatticeValues(bad); v != nil {
				t.Errorf("%s/%s: observed_through %s validated (want the latest sample %s only)", name, kind, obs, genuine)
			}
		}
	}
}

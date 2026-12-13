package factoryeval

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestKeysStrict (MEDIUM-2): duplicate, case-folded and non-ASCII keys are refused at any depth; distinct keys pass.
func TestKeysStrict(t *testing.T) {
	for name, tc := range map[string]struct {
		raw string
		bad string
	}{
		"plain":                    {`{"ok":true,"decision_hits":[],"a":{"b":[{"c":1},{"C2":2}]}}`, ""},
		"upper-case keys distinct": {`{"PASS":1,"NON_BLIND":2,"x":{"ACTION_ALLOWED":1}}`, ""},
		"exact duplicate":          {`{"ok":false,"ok":true}`, "duplicate key"},
		"case variant (P13)":       {`{"ok":false,"brainview_hits":["x"],"OK":true}`, "differ only by case"},
		"case variant nested":      {`{"leakage_post_seal":{"decision_hits":["x"],"Decision_Hits":[]}}`, "differ only by case"},
		"case variant in an array": {`{"a":[{"k":1},{"k":1,"K":2}]}`, "differ only by case"},
		"non-ASCII key":            {`{"oké":true}`, "non-ASCII key"},
		"non-ASCII key raw UTF-8":  {"{\"oK\":true}", "non-ASCII key"},
		"Kelvin sign fold":         {"{\"ok\":false,\"oK\":true}", "non-ASCII key"},
		"trailing data":            {`{"a":1}{"b":2}`, "trailing"},
	} {
		err := KeysStrict([]byte(tc.raw))
		switch {
		case tc.bad == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.bad != "" && (err == nil || !strings.Contains(err.Error(), tc.bad)):
			t.Errorf("%s: %v, want %q", name, err, tc.bad)
		}
	}
}

// TestExactCase (MEDIUM-2): a lone key that encoding/json would map to a field only case-insensitively is refused.
func TestExactCase(t *testing.T) {
	var ps struct {
		OK *bool `json:"ok"`
	}
	if err := Exact([]byte(`{"OK":true}`), &ps); err == nil {
		t.Error(`a lone "OK" was accepted for the field "ok"`)
	}
	if err := unmarshalExact([]byte(`{"ok":true,"other":1}`), &ps); err != nil || ps.OK == nil || !*ps.OK {
		t.Errorf("exact keys: %v", err)
	}
	var v PostSealV2Verdict
	for name, raw := range map[string]string{
		"nested struct field": `{"schema":"x","output_plane":{"o2":{"Coverage":"VERIFIED"}}}`,
		"pointer struct":      `{"evaluation":{"File_SHA256":"x"}}`,
		"top level status":    `{"Status":"PASS"}`,
	} {
		if err := Exact([]byte(raw), &v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var se SequenceEval
	if err := Exact([]byte(`{"view_binding":{"Bound_SHA256":"x"}}`), &se); err == nil {
		t.Error("a case variant inside the 5 s view binding was accepted")
	}
	if err := Exact([]byte(`{"sequence":{"N_Decisions":0}}`), &se); err == nil {
		t.Error("a case variant of n_decisions was accepted")
	}
	// raw sub-messages are checked where they are decoded, not here
	if err := Exact([]byte(`{"leakage_post_seal":{"OK":true}}`), &se); err != nil {
		t.Errorf("the raw member was descended: %v", err)
	}
	var lp struct {
		DecisionHits *[]json.RawMessage `json:"decision_hits"`
	}
	if err := unmarshalExact([]byte(`{"Decision_Hits":[]}`), &lp); err == nil {
		t.Error(`a lone "Decision_Hits" was accepted`)
	}
	if _, err := DecodeDataset([]byte(`{"schema":"x","Episode_ID":"ep-00000000000000000000"}`)); err == nil || !strings.Contains(err.Error(), "case-exact") {
		t.Errorf("dataset case variant: %v", err)
	}
}

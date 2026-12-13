package odysrec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEvidenceClassLabel: a bundle index whose export declared a reshaped
// source is labelled LabelReshaped, never LabelFreshLive, whatever its pack
// kind; without the class the labels are unchanged; any other class refuses.
func TestEvidenceClassLabel(t *testing.T) {
	ep := "ep-0123456789abcdef0123"
	entry := `{"brainview_sha256":"` + strings.Repeat("a", 64) + `","episode_id":"` + ep + `","file":"` + ep + `.brainview.json","leakage_precheck":"PASS","leakage_problems":[]}`
	for name, tc := range map[string]struct {
		extra, want string
		ok          bool
	}{
		"campaign":                      {``, LabelFreshLive, true},
		"campaign, reshaped":            {`,"evidence_class":"RESHAPED_QUALIFICATION_STORE","evidence_label":"RESHAPED (NOT AN INSTALLED RELEASE)"`, LabelReshaped, true},
		"campaign, label without class": {`,"evidence_label":"SOME SOURCE"`, LabelFreshLive, true},
		"another class":                 {`,"evidence_class":"LIVE"`, "", false},
		"label with a colon":            {`,"evidence_label":"a: b"`, "", false},
	} {
		f := filepath.Join(t.TempDir(), "BRAIN-INDEX.json")
		raw := `{"schema":"` + IndexBundle + `","data_state":"REPLAY","pack_kind":"CAMPAIGN"` + tc.extra + `,"episodes":[` + entry + `]}`
		if err := os.WriteFile(f, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		got, _, err := readIndex(f, false)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tc.ok && (len(got) != 1 || got[0].label != tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

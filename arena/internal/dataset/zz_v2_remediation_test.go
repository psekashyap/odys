package dataset

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/remediation"
)

// V2: a manifest without a remediation record encodes exactly as before
// (no "remediation" key); one with a record carries the mode and catalogue
// identity.
func TestV2ManifestRemediationRecordIsOptional(t *testing.T) {
	raw, err := encode(Manifest{Schema: ManifestSchema, EpisodeID: "ep-1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "remediation") {
		t.Fatalf("absent record encoded: %s", raw)
	}
	c, _ := remediation.NewController(false, nil)
	raw, err = encode(Manifest{Schema: ManifestSchema, EpisodeID: "ep-1", Remediation: c.NewReport()})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"remediation"`, `"factory_auto_remediation": false`, remediation.CatalogueDigest()} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
}

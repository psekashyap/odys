package odysrec

import (
	"strings"
	"testing"
)

// select_scores parity (contracts revision 2 fix): refusals are keyed by the
// record's own content hash, never by the seal it claims.
func TestSelectScoresKeysRefusalsByContent(t *testing.T) {
	tampered := []byte(`{"schema":"odys.model.score.v1","score":1.5,"seal":{"method":"sha256-canonical-json-without-seal","content_sha256":"` + strings.Repeat("a", 64) + `"}}`)
	_, rejected := SelectScores([][]byte{tampered, tampered}, AdmissionInputs{Cutoff: "2026-11-14T10:00:00Z"})
	want, err := ContentSHA256(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected) != 1 || rejected[0].ScoreSHA256 != want || want == strings.Repeat("a", 64) {
		t.Fatalf("rejected %+v, want one refusal keyed %s", rejected, want)
	}
}

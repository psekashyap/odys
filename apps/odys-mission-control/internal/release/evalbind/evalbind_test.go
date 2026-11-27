package evalbind_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// TestCommitmentIsDomainSeparated: the commitment is deterministic, hashes
// under its own domain (so it can never equal another document's digest
// over the same bytes), and changes with the nonce. Binding verification
// against releases is tested with the release fixtures
// (internal/release/evalbind_test.go).
func TestCommitmentIsDomainSeparated(t *testing.T) {
	b := evalbind.Binding{Schema: evalbind.Schema, ReleaseID: "rel-test-0001", Nonce: "00", EpisodeIDs: []string{}}
	c1, err := evalbind.Commitment(b)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := evalbind.Commitment(b); c2 != c1 {
		t.Fatal("not deterministic")
	}
	canon, _ := release.Canonical(b)
	plain := sha256.Sum256(canon)
	if hex.EncodeToString(plain[:]) == c1 {
		t.Fatal("commitment is not domain-separated")
	}
	b.Nonce = "01"
	if c3, _ := evalbind.Commitment(b); c3 == c1 {
		t.Fatal("nonce does not change the commitment")
	}
}

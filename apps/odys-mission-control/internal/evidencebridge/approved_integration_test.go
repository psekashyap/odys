//go:build odys_approved_replay

package evidencebridge

import (
	"context"
	"crypto/x509"
	"os"
	"strings"
	"testing"
	"time"
)

// TestApprovedAuthenticDay9Replay is the separately gated authentic smoke
// read: it is NOT part of the 25-step gate (its build tag is never set
// there) and has no synthetic fallback. It needs, on the isolated operator
// host only, a signed release of a genuine case served behind the approved
// local HTTPS front (REPLAY-RUNBOOK.md) and these operator inputs:
//
//	ODYS_APPROVED_BRAIN_ORIGIN   https://brain.odys.test:<pinned port>
//	ODYS_APPROVED_EPISODE_ID     ep-<20 hex>
//	ODYS_APPROVED_EPISODE_SHA256 the sealed odys.brain.episode.v2 digest from the approved release
//	ODYS_APPROVED_TEST_CA_PEM    the disposable local authority's ca.pem
//
// A missing input FAILS the test. That failure is a safety control doing its
// job; it is never a replay result, and a pass here verifies Brain-safe
// reads and origin/digest consistency only, not the B-1 acceptance chain.
func TestApprovedAuthenticDay9Replay(t *testing.T) {
	required := func(name string) string {
		t.Helper()
		v := os.Getenv(name)
		if v == "" {
			t.Fatalf("NOT EXECUTED: %s is required for an authentic read; there is no synthetic fallback", name)
		}

		return v
	}
	origin := required("ODYS_APPROVED_BRAIN_ORIGIN")
	if !strings.HasPrefix(origin, "https://brain.odys.test:") {
		t.Fatalf("an authentic read uses the approved local HTTPS Brain origin, not %q", origin)
	}
	episode := required("ODYS_APPROVED_EPISODE_ID")
	digest := required("ODYS_APPROVED_EPISODE_SHA256")
	pem, err := os.ReadFile(required("ODYS_APPROVED_TEST_CA_PEM"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("ODYS_APPROVED_TEST_CA_PEM holds no certificate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	out, err := (Adapter{Origin: origin, EpisodeSHA256: digest, RootCAs: pool}).Read(ctx, episode)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != ScientificReplay || out.Source.Kind != "SEALED_ARCHIVE" {
		t.Fatalf("not a sealed Brain replay: %+v", out.Source)
	}
	for name, value := range map[string][]byte{"summary": out.Summary, "topology": out.Topology, "metrics": out.Metrics, "logs": out.Logs, "spans": out.Spans} {
		if len(value) == 0 {
			t.Fatalf("empty approved %s plane", name)
		}
	}
	t.Logf("AUTHENTIC_BRAIN_READ episode=%s episode_sha256=%s brainview_sha256=%s (Brain-safe read only; not B-1 acceptance)", episode, out.Source.SHA256, out.BrainViewSHA256)
}

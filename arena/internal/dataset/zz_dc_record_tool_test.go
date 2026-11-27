package dataset

// DUAL-CADENCE CANDIDATE, gated scratch tool (skips without DC_RECORD_IN):
// rewrite a sealed dataset record into what the candidate admission writes
// for the same episode, through the real decoder and encoder. The input must
// round-trip byte for byte first, so only the named fields can change:
//
//	DC_RECORD_IN=<record> DC_RECORD_OUT=<file> DC_ARCHIVE_SHA256=<hex> \
//	  [DC_BV5S_SHA256=<hex>] [DC_BV5S_STATUS=<status>] go test -run TestDCRecordRewriteTool ./internal/dataset/

import (
	"bytes"
	"os"
	"testing"
)

func TestDCRecordRewriteTool(t *testing.T) {
	in := os.Getenv("DC_RECORD_IN")
	if in == "" {
		t.Skip("scratch tool: set DC_RECORD_IN")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Read(in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := encode(m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, raw) {
		t.Fatal("the sealed record does not round-trip through the candidate encoder byte for byte")
	}
	if m.BrainView5sSHA256 != "" || m.BrainView5sStatus != "" {
		t.Fatal("the input already names a Brain plane")
	}
	m.ArchiveSHA256 = os.Getenv("DC_ARCHIVE_SHA256")
	m.BrainView5sSHA256 = os.Getenv("DC_BV5S_SHA256")
	m.BrainView5sStatus = os.Getenv("DC_BV5S_STATUS")
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	out, err := encode(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("DC_RECORD_OUT"), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

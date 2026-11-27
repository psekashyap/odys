package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// EP-ERR-LOST-1: a provider refusal is reported on its own fault_error line,
// flattened to one tab-free line; the fault\t contract line is unchanged.
func TestEPERR1ReportPrintsActuationError(t *testing.T) {
	var out bytes.Buffer
	report(&out, episodeharness.E2, episodeharness.Result{Faults: []episodeharness.FaultReport{
		{FaultID: "F-BAD-DEPLOY", ActuationError: "provider INVALID_MUTATION (ref \"episode/f06\"):\n\tbad_variant is not a registered bad image"},
		{FaultID: "F-SERVICE-LATENCY"},
	}})
	got := out.String()
	want := "fault_error\tF-BAD-DEPLOY\tprovider INVALID_MUTATION (ref \"episode/f06\"): bad_variant is not a registered bad image\n"
	if !strings.Contains(got, want) {
		t.Fatalf("report output lacks %q:\n%s", want, got)
	}
	if strings.Count(got, "fault_error\t") != 1 || strings.Count(got, "\nfault\t") != 2 {
		t.Fatalf("report output:\n%s", got)
	}
}

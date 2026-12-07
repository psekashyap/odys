package controlstate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
)

// INTERFACES section 4: a remediation attribution is persisted as
// {"replaced_by_remediation": {"decision_id", "pre_intervention_sha256",
// "at"}} (or cleared_by_remediation), only on a removed record, never both
// and never with a TARGET_REPLACED failure.
func TestRemediationAttributionIsPersistedAndValidated(t *testing.T) {
	m := &Remediation{DecisionID: "dec-1", PreInterventionSHA256: strings.Repeat("ab", 32), At: epoch.Add(10 * time.Second)}
	rec := prepared("ep-1", "F-SERVICE-LATENCY")
	rec.State, rec.RemovedAt, rec.ReplacedByRemediation = episode.FaultRemoved, epoch.Add(10*time.Second), m
	if err := rec.Validate(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	var a map[string]any
	_ = json.Unmarshal(fields["replaced_by_remediation"], &a)
	if a["decision_id"] != "dec-1" || a["pre_intervention_sha256"] != m.PreInterventionSHA256 || a["at"] == nil || len(a) != 3 {
		t.Fatalf("persisted %s", data)
	}
	if plain, _ := json.Marshal(prepared("ep-1", "F-SERVICE-LATENCY")); strings.Contains(string(plain), "remediation") {
		t.Fatalf("an unattributed record changed its bytes: %s", plain)
	}
	c := cloneRecord(rec)
	c.ReplacedByRemediation.DecisionID = "other"
	if rec.ReplacedByRemediation.DecisionID != "dec-1" {
		t.Fatal("clone shares the attribution")
	}
	for name, mut := range map[string]func(*Record){
		"both":        func(r *Record) { r.ClearedByRemediation = m },
		"not removed": func(r *Record) { r.State, r.RemovedAt = episode.FaultActive, time.Time{} },
		"target replaced": func(r *Record) {
			r.State, r.Recovery, r.RecoveryFailure = episode.FaultRecoveryFailed, episode.RecoveryUnverifiable, RecoveryFailureTargetReplaced
		},
		"bad sha": func(r *Record) {
			r.ReplacedByRemediation = &Remediation{DecisionID: "dec-1", PreInterventionSHA256: "x", At: epoch}
		},
		"secret id": func(r *Record) {
			r.ReplacedByRemediation = &Remediation{DecisionID: "token-1", PreInterventionSHA256: m.PreInterventionSHA256, At: epoch}
		},
		"no instant": func(r *Record) {
			r.ReplacedByRemediation = &Remediation{DecisionID: "dec-1", PreInterventionSHA256: m.PreInterventionSHA256}
		},
	} {
		bad := cloneRecord(rec)
		mut(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

package odysrec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture is a TEST FIXTURE made by testdata/gen_liveops.py with the
// real producer (governance.py operations) over test doubles: nothing was
// executed on any cluster.
const liveOpsFixture = "testdata/liveops-test-fixture"

func copyLiveOps(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	for _, f := range []string{"LIVE-OPERATIONS.jsonl", "0001/OPERATION.json", "0002/OPERATION.json"} {
		b, err := os.ReadFile(filepath.Join(liveOpsFixture, f))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dst, f)), 0o700)
		if err := os.WriteFile(filepath.Join(dst, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestLiveOperationsLinkObservationDecisionVerdictExecutionAndOutcome(t *testing.T) {
	set, err := LoadLiveOperations(liveOpsFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Operations) != 2 || len(set.Refusals) != 0 {
		t.Fatalf("%+v", set)
	}
	a, b := set.Operations[0], set.Operations[1]
	if a.OperationRef != a.Decision.DecisionID || a.Observation.SHA256 == "" || a.Governance.VerdictSHA256 == "" ||
		a.Governance.Result != "ALLOWED" || a.Governance.AuthorizedBy == nil || *a.Governance.AuthorizedBy != "test-fixture-operator" {
		t.Fatalf("links: %+v", a)
	}
	if a.Execution.State != "ANSWERED" || a.Execution.Executed == nil || !*a.Execution.Executed || a.Execution.ExecutionReceiptSHA256 == nil {
		t.Fatalf("execution: %+v", a.Execution)
	}
	if a.Outcome.State != "MEASURED" || a.Outcome.Outcome == nil || *a.Outcome.Outcome != "RECOVERED" || a.Outcome.RecoveryS == nil ||
		*a.Outcome.RecoveryS != 90 || a.Outcome.MeasurementSHA256 == nil || a.Outcome.Evidence == nil {
		t.Fatalf("outcome: %+v", a.Outcome)
	}
	if a.Attribution.Status != "NOT_ESTABLISHED_NO_COUNTERFACTUAL" || a.Attribution.BrainCreditedForRecovery {
		t.Fatalf("attribution: %+v", a.Attribution)
	}
	if b.Execution.Status == nil || *b.Execution.Status != "REJECTED" || b.Execution.Executed == nil || *b.Execution.Executed ||
		b.Outcome.State != "NOT_APPLICABLE" || b.Attribution.Status != "NOT_APPLICABLE_NOT_EXECUTED" {
		t.Fatalf("rejected: %+v", b)
	}
	if !strings.Contains(set.Statement, "not proof") || !strings.Contains(a.Statement, "not proof") {
		t.Fatalf("statement: %q", set.Statement)
	}
}

// relog rewrites op 0001 (optionally re-stamped) and binds it to the log, so
// that only the check under test can refuse it.
func relog(t *testing.T, dir string, edit func(map[string]any), restamp bool) {
	t.Helper()
	p := filepath.Join(dir, "0001", "OPERATION.json")
	raw, _ := os.ReadFile(p)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	if restamp {
		c, err := Canonical(out, "content_sha256")
		if err != nil {
			t.Fatal(err)
		}
		m["content_sha256"] = sha256Hex(c)
		out, _ = json.Marshal(m)
	}
	_ = os.WriteFile(p, out, 0o600)
	h := sha256.Sum256(out)
	log, _ := os.ReadFile(filepath.Join(dir, "LIVE-OPERATIONS.jsonl"))
	lines := strings.SplitN(string(log), "\n", 2)
	lines[0] = fmt.Sprintf(`{"operation": "0001/OPERATION.json", "seq": 1, "sha256": "%s"}`, hex.EncodeToString(h[:]))
	_ = os.WriteFile(filepath.Join(dir, "LIVE-OPERATIONS.jsonl"), []byte(strings.Join(lines, "\n")), 0o600)
}

func sub(m map[string]any, k string) map[string]any { return m[k].(map[string]any) }

// pending and notExecuted turn op 0001 into a consistent pending or
// not-executed operation, whose attribution says the recovery followed the
// action as given.
func pending(followed bool) func(map[string]any) {
	return func(m map[string]any) {
		o := sub(m, "outcome")
		o["state"], o["outcome"], o["recovery_s"], o["measurement_sha256"], o["evidence"] = "PENDING", nil, nil, nil, nil
		sub(m, "attribution")["status"], sub(m, "attribution")["recovery_followed_action"] = "PENDING_MEASUREMENT", followed
	}
}

func notExecuted(followed bool) func(map[string]any) {
	return func(m map[string]any) {
		pending(followed)(m)
		x := sub(m, "execution")
		x["status"], x["executed"], x["execution_receipt_sha256"], x["final_outcome"] = "REJECTED", false, nil, nil
		sub(m, "outcome")["state"], sub(m, "attribution")["status"] = "NOT_APPLICABLE", "NOT_APPLICABLE_NOT_EXECUTED"
	}
}

func TestLiveOperationsRefuseForgedOrOverclaimingRecords(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(map[string]any)
		restamp bool
		want    string
	}{
		{"edited after stamping", func(m map[string]any) { sub(m, "outcome")["recovery_s"] = json.Number("1.0") }, false, "STAMP_MISMATCH"},
		{"a served data state", func(m map[string]any) { m["data_state"] = "REPLAY" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"no data state", func(m map[string]any) { m["data_state"] = "" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"credits the Brain", func(m map[string]any) { sub(m, "attribution")["brain_credited_for_recovery"] = true }, true, "RECORD_CLAIMS_CAUSALITY"},
		{"an attribution needing truth", func(m map[string]any) { sub(m, "attribution")["status"] = "EXCLUDED_EXPERIMENT_CLEANUP" }, true, "RECORD_CLAIMS_CAUSALITY"},
		{"an unknown field", func(m map[string]any) { sub(m, "execution")["authorized"] = true }, true, "RECORD_MALFORMED"},
		{"wrong schema", func(m map[string]any) { m["schema"] = "odys.live-operation.v2" }, true, "RECORD_MALFORMED"},
		{"a served-only field", func(m map[string]any) { m["file_sha256"] = strings.Repeat("0", 64) }, true, "RECORD_MALFORMED"},
		{"measured without an execution", func(m map[string]any) { sub(m, "execution")["executed"] = false }, true, "RECORD_INCONSISTENT"},
		{"measured for an answer that executed nothing", func(m map[string]any) {
			sub(m, "execution")["executed"], sub(m, "execution")["execution_receipt_sha256"] = false, nil
		}, true, "RECORD_INCONSISTENT"},
		{"executed without a receipt", func(m map[string]any) { sub(m, "execution")["execution_receipt_sha256"] = nil }, true, "RECORD_INCONSISTENT"},
		{"executed by a refused verdict", func(m map[string]any) { sub(m, "governance")["result"] = "REFUSED" }, true, "RECORD_INCONSISTENT"},
		{"a recovery time without a recovery", func(m map[string]any) { sub(m, "outcome")["outcome"] = "NOT_RECOVERED" }, true, "RECORD_INCONSISTENT"},
		{"measured without a measurement", func(m map[string]any) { sub(m, "outcome")["measurement_sha256"] = nil }, true, "RECORD_INCONSISTENT"},
		{"another decision", func(m map[string]any) { m["operation_ref"] = "dec-other" }, true, "RECORD_INCONSISTENT"},
		{"an unknown execution state", func(m map[string]any) { sub(m, "execution")["state"] = "EXECUTED" }, true, "RECORD_INCONSISTENT"},
		{"a recovery attributed as not executed", func(m map[string]any) {
			sub(m, "attribution")["status"], sub(m, "attribution")["recovery_followed_action"] = "NOT_APPLICABLE_NOT_EXECUTED", false
		}, true, "RECORD_INCONSISTENT"},
		{"a recovery attributed as pending", func(m map[string]any) { sub(m, "attribution")["status"] = "PENDING_MEASUREMENT" }, true, "RECORD_INCONSISTENT"},
		{"a recovery that did not follow the action", func(m map[string]any) { sub(m, "attribution")["recovery_followed_action"] = false }, true, "RECORD_INCONSISTENT"},
		{"no recovery attributed as one", func(m map[string]any) {
			o, a := sub(m, "outcome"), sub(m, "attribution")
			o["outcome"], o["recovery_s"], a["recovery_followed_action"] = "NOT_RECOVERED", nil, false
		}, true, "RECORD_INCONSISTENT"},
		{"an inconclusive outcome attributed as not recovered", func(m map[string]any) {
			o, a := sub(m, "outcome"), sub(m, "attribution")
			o["outcome"], o["recovery_s"], a["recovery_followed_action"], a["status"] = "INCONCLUSIVE", nil, false, "NOT_APPLICABLE_NOT_RECOVERED"
		}, true, "RECORD_INCONSISTENT"},
		{"a recovery without its recovery time", func(m map[string]any) { sub(m, "outcome")["recovery_s"] = nil }, true, "RECORD_INCONSISTENT"},
		{"a pending operation (control)", pending(false), true, ""},
		{"a pending operation crediting a recovery", pending(true), true, "RECORD_INCONSISTENT"},
		{"a not-executed operation (control)", notExecuted(false), true, ""},
		{"a not-executed operation crediting a recovery", notExecuted(true), true, "RECORD_INCONSISTENT"},
		{"a data state in another case", func(m map[string]any) { m["data_state"] = "synthetic" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"the live state in lowercase", func(m map[string]any) { m["data_state"] = "live" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"the live state in mixed case", func(m map[string]any) { m["data_state"] = "Live" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"a missing data state", func(m map[string]any) { delete(m, "data_state") }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
		{"a data state no contract names", func(m map[string]any) { m["data_state"] = "FIXTURE" }, true, "DATA_STATE_NOT_LIVE_OPERATION"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := copyLiveOps(t)
			relog(t, dir, c.edit, c.restamp)
			set, err := LoadLiveOperations(dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				if len(set.Operations) != 2 || len(set.Refusals) != 0 {
					t.Fatalf("the control was refused: %+v", set.Refusals)
				}
				return
			}
			if len(set.Operations) != 1 || set.Operations[0].Seq != 2 || len(set.Refusals) != 1 || set.Refusals[0].Code != c.want {
				t.Fatalf("want %s: %+v", c.want, set.Refusals)
			}
		})
	}
	t.Run("changed after logging", func(t *testing.T) {
		dir := copyLiveOps(t)
		p := filepath.Join(dir, "0001", "OPERATION.json")
		b, _ := os.ReadFile(p)
		_ = os.WriteFile(p, bytes.Replace(b, []byte(`"RECOVERED"`), []byte(`"NOT_RECOVERED"`), 1), 0o600)
		set, _ := LoadLiveOperations(dir)
		if len(set.Refusals) != 1 || set.Refusals[0].Code != "RECORD_SHA256_MISMATCH" {
			t.Fatalf("%+v", set.Refusals)
		}
	})
	t.Run("a link instead of a record", func(t *testing.T) {
		dir := copyLiveOps(t)
		p := filepath.Join(dir, "0001", "OPERATION.json")
		_ = os.Rename(p, p+".real")
		_ = os.Symlink(p+".real", p)
		set, _ := LoadLiveOperations(dir)
		if len(set.Refusals) != 1 || set.Refusals[0].Code != "RECORD_UNREADABLE" {
			t.Fatalf("%+v", set.Refusals)
		}
	})
	t.Run("a link instead of a record directory", func(t *testing.T) {
		dir := copyLiveOps(t)
		d := filepath.Join(dir, "0001")
		_ = os.Rename(d, d+".real")
		_ = os.Symlink(d+".real", d)
		set, _ := LoadLiveOperations(dir)
		if len(set.Refusals) != 1 || set.Refusals[0].Code != "RECORD_UNREADABLE" {
			t.Fatalf("%+v", set.Refusals)
		}
	})
	t.Run("a link instead of the log", func(t *testing.T) {
		dir := copyLiveOps(t)
		p := filepath.Join(dir, "LIVE-OPERATIONS.jsonl")
		_ = os.Rename(p, p+".real")
		_ = os.Symlink(p+".real", p)
		if _, err := LoadLiveOperations(dir); err == nil {
			t.Fatal("a linked log loaded")
		}
	})
	t.Run("a malformed log line", func(t *testing.T) {
		dir := copyLiveOps(t)
		log, _ := os.ReadFile(filepath.Join(dir, "LIVE-OPERATIONS.jsonl"))
		_ = os.WriteFile(filepath.Join(dir, "LIVE-OPERATIONS.jsonl"), bytes.Replace(log, []byte("0001/OPERATION.json"), []byte("../x.json"), 1), 0o600)
		set, _ := LoadLiveOperations(dir)
		if len(set.Refusals) != 1 || set.Refusals[0].Code != "LOG_LINE_MALFORMED" {
			t.Fatalf("%+v", set.Refusals)
		}
	})
	t.Run("no log", func(t *testing.T) {
		if _, err := LoadLiveOperations(t.TempDir()); err == nil {
			t.Fatal("a directory without LIVE-OPERATIONS.jsonl loaded")
		}
	})
}

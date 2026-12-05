package odysrec

// odys.live-operation.v1 (ops/factory/v2/governance.py operations): the
// operational records of governed LIVE decisions. They are read like the
// live observer's records (brainplane/liveobs.go): each one is bound to its
// producer's log by sha256, decoded strictly (no unknown field), and must
// carry its content_sha256 stamp. They are served LIVE_NOT_VERIFIED, never
// LIVE: this server cannot verify that anything ran live; it verifies that
// each record is the producer's, internally consistent, and claims no more
// than an operation can: a recovery measured after an action is not proof
// that the action caused it, and the Brain is never credited. A record that
// does not verify is listed as a refusal, never served. Nothing here can
// authorize or execute anything.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	LiveOperationSchema = "odys.live-operation.v1"
	liveOperationsLog   = "LIVE-OPERATIONS.jsonl"
	maxLiveOperations   = 2000
	maxLiveOpBytes      = 1 << 20
)

// LiveOperationsStatement heads every served set.
const LiveOperationsStatement = "Operational records of governed LIVE decisions, as stated by the governance state that " +
	"made them (not verifiable by this server): observation, decision, verdict, connector answer and recorded outcome. " +
	"A recovery measured after an action is not proof that the action caused it. Not evaluator truth; Mission Control " +
	"authorizes and executes nothing."

var (
	liveOpPath = regexp.MustCompile(`^[0-9]{4}/OPERATION\.json$`)
	hex64      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// attribution statuses an operation can reach without evaluator truth
	// (decision_eval_executed.score_attribution with truth=None, plus the
	// not-executed status); EXCLUDED_EXPERIMENT_CLEANUP needs truth.
	opAttribution = map[string]bool{"NOT_APPLICABLE_NOT_EXECUTED": true, "PENDING_MEASUREMENT": true,
		"NOT_APPLICABLE_NOT_RECOVERED": true, "NOT_APPLICABLE_INCONCLUSIVE": true, "EXCLUDED_RECOVERED_BEFORE_ACTION": true,
		"UNDETERMINED_NO_TRUTH": true, "NOT_ESTABLISHED_NO_COUNTERFACTUAL": true}
)

// openRegular opens p only as the regular file it was when checked: no link,
// no other kind of file, and the same file once open.
func openRegular(p string) (*os.File, os.FileInfo, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	if got, err := f.Stat(); err != nil || !os.SameFile(fi, got) {
		f.Close()
		return nil, nil, fmt.Errorf("%s changed while it was opened", p)
	}

	return f, fi, nil
}

type liveOpRecord struct {
	Schema    string `json:"schema"`
	DataState string `json:"data_state"`
	providers.LiveOperation
}

// LoadLiveOperations reads a governance.py operations --out directory.
func LoadLiveOperations(dir string) (providers.LiveOperationSet, error) {
	set := providers.LiveOperationSet{Statement: LiveOperationsStatement, Operations: []providers.LiveOperation{},
		Refusals: []providers.LiveOpRefusal{}}
	f, _, err := openRegular(filepath.Join(dir, liveOperationsLog))
	if err != nil {
		return set, fmt.Errorf("live operations: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	n := 0
	for sc.Scan() {
		n++
		if n > maxLiveOperations {
			return set, fmt.Errorf("live operations: more than %d", maxLiveOperations)
		}
		var line struct {
			Seq       int    `json:"seq"`
			Operation string `json:"operation"`
			SHA256    string `json:"sha256"`
		}
		if json.Unmarshal(sc.Bytes(), &line) != nil || line.Seq != n || !liveOpPath.MatchString(line.Operation) ||
			line.Operation != fmt.Sprintf("%04d/OPERATION.json", line.Seq) || !hex64.MatchString(line.SHA256) {
			set.Refusals = append(set.Refusals, providers.LiveOpRefusal{Seq: n, Code: "LOG_LINE_MALFORMED"})
			continue
		}
		op, code := loadLiveOperation(filepath.Join(dir, filepath.FromSlash(line.Operation)), line.Seq, line.SHA256)
		if code != "" {
			set.Refusals = append(set.Refusals, providers.LiveOpRefusal{Seq: line.Seq, Code: code})
			continue
		}
		set.Operations = append(set.Operations, op)
	}
	if err := sc.Err(); err != nil {
		return set, fmt.Errorf("live operations: %w", err)
	}

	return set, nil
}

func loadLiveOperation(p string, seq int, want string) (providers.LiveOperation, string) {
	if di, err := os.Lstat(filepath.Dir(p)); err != nil || !di.IsDir() {
		return providers.LiveOperation{}, "RECORD_UNREADABLE"
	}
	f, fi, err := openRegular(p)
	if err != nil {
		return providers.LiveOperation{}, "RECORD_UNREADABLE"
	}
	defer f.Close()
	if fi.Size() > maxLiveOpBytes {
		return providers.LiveOperation{}, "RECORD_UNREADABLE"
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxLiveOpBytes+1))
	if err != nil || len(raw) > maxLiveOpBytes {
		return providers.LiveOperation{}, "RECORD_UNREADABLE"
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != want {
		return providers.LiveOperation{}, "RECORD_SHA256_MISMATCH"
	}
	var r liveOpRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Schema != LiveOperationSchema || r.Seq != seq || r.FileSHA256 != "" {
		return providers.LiveOperation{}, "RECORD_MALFORMED"
	}
	c, err := Canonical(raw, "content_sha256")
	if err != nil || sha256Hex(c) != r.ContentSHA256 {
		return providers.LiveOperation{}, "STAMP_MISMATCH"
	}
	// An operation states the live data state exactly (input only: it is
	// served LIVE_NOT_VERIFIED, never in that state).
	if r.DataState != providers.DataStatedLive {
		return providers.LiveOperation{}, "DATA_STATE_NOT_LIVE_OPERATION"
	}
	a := r.Attribution
	if a.BrainCreditedForRecovery || !opAttribution[a.Status] {
		return providers.LiveOperation{}, "RECORD_CLAIMS_CAUSALITY"
	}
	if !consistentLiveOp(&r.LiveOperation) {
		return providers.LiveOperation{}, "RECORD_INCONSISTENT"
	}
	op := r.LiveOperation
	op.FileSHA256 = want
	if op.Execution.ConnectorRuleCodes == nil {
		op.Execution.ConnectorRuleCodes = []string{}
	}
	if op.Execution.Problems == nil {
		op.Execution.Problems = []string{}
	}
	if op.Outcome.Reasons == nil {
		op.Outcome.Reasons = []string{}
	}

	return op, ""
}

func isHex(p *string) bool { return p != nil && hex64.MatchString(*p) }

// measuredAttribution is the attribution each measured outcome can have
// without evaluator truth (decision_eval_executed.score_attribution).
var measuredAttribution = map[string]map[string]bool{
	"RECOVERED": {"EXCLUDED_RECOVERED_BEFORE_ACTION": true, "UNDETERMINED_NO_TRUTH": true,
		"NOT_ESTABLISHED_NO_COUNTERFACTUAL": true},
	"NOT_RECOVERED": {"NOT_APPLICABLE_NOT_RECOVERED": true},
	"INCONCLUSIVE":  {"NOT_APPLICABLE_INCONCLUSIVE": true},
}

// consistentLiveOp: an operation claims an execution only as the connector's
// answer with its receipt, an outcome only for an execution, a recovery time
// only for a recovery, and the attribution its outcome gives.
func consistentLiveOp(o *providers.LiveOperation) bool {
	x, out, g := o.Execution, o.Outcome, o.Governance
	executed := x.Executed != nil && *x.Executed
	if o.OperationRef != o.Decision.DecisionID || !hex64.MatchString(o.Decision.DecisionSHA256) ||
		!hex64.MatchString(o.Observation.SHA256) || !hex64.MatchString(g.VerdictSHA256) || !hex64.MatchString(g.LiveAuthoritySHA256) ||
		g.Result != "ALLOWED" {
		return false
	}
	switch x.State {
	case "ANSWERED":
		if x.Executed == nil || x.Status == nil || executed != isHex(x.ExecutionReceiptSHA256) {
			return false
		}
	case "NOT_SUBMITTED", "REFUSED":
		if x.Executed == nil || executed || x.ExecutionReceiptSHA256 != nil {
			return false
		}
	case "SUBMITTED_UNANSWERED", "INDETERMINATE":
		if x.Executed != nil || x.ExecutionReceiptSHA256 != nil {
			return false
		}
	default:
		return false
	}
	switch out.State {
	case "MEASURED":
		if !executed || !isHex(out.MeasurementSHA256) || out.Evidence == nil || out.Outcome == nil {
			return false
		}
		recovered := *out.Outcome == "RECOVERED"
		if !measuredAttribution[*out.Outcome][o.Attribution.Status] || o.Attribution.RecoveryFollowedAction != recovered ||
			recovered != (out.RecoveryS != nil) || recovered && *out.RecoveryS < 0 {
			return false
		}
	case "PENDING":
		if !executed || out.Outcome != nil || out.MeasurementSHA256 != nil || out.RecoveryS != nil ||
			o.Attribution.Status != "PENDING_MEASUREMENT" || o.Attribution.RecoveryFollowedAction {
			return false
		}
	case "NOT_APPLICABLE":
		if executed || out.Outcome != nil || out.MeasurementSHA256 != nil || out.RecoveryS != nil ||
			o.Attribution.Status != "NOT_APPLICABLE_NOT_EXECUTED" || o.Attribution.RecoveryFollowedAction {
			return false
		}
	default:
		return false
	}

	return true
}

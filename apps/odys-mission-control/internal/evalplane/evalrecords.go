package evalplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
)

// File-based decision evaluations (odys.decision.evaluation.v1, produced by
// the independent evaluator, lane D's ops/factory/v2/decision_eval.py
// projection). Evaluator-only: this file lives in the evaluator plane and
// nothing here flows to the Brain plane.
//
// The contract has no seal and no data-state field, so a record is served
// only when its subject_sha256 is the content seal of a verified decision
// loaded on this server; it then carries that decision's data state (an
// evaluation of a SYNTHETIC decision is SYNTHETIC). Unbound or malformed
// records are refused visibly.

// DecisionEvaluationContract is the only evaluation contract read from files.
const DecisionEvaluationContract = "odys.decision.evaluation.v1"

// Evaluation refusal codes.
const (
	EvalCodeMalformed      = "MALFORMED_EVALUATION"
	EvalCodeSubjectMissing = "SUBJECT_DECISION_NOT_LOADED"
	EvalCodeUnreadable     = "EVALUATION_UNREADABLE"
	EvalCodeDuplicate      = "DUPLICATE_EVALUATION"
)

// MaxEvaluationBytes bounds one evaluation file; MaxEvaluationFiles one
// directory.
const (
	MaxEvaluationBytes = 1 << 20
	MaxEvaluationFiles = 20000
)

var (
	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	truthSeal = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	evalKeys  = []string{"subject_sha256", "truth_seal", "verdict", "measures", "evaluator_tool_sha256"}
)

// SubjectLookup reports the verified decision whose content seal is sha.
type SubjectLookup func(sha string) (decisionID, state string, ok bool)

// ServedEvaluation is one verified evaluation record and its subject.
type ServedEvaluation struct {
	File            string           `json:"file"`
	FileSHA256      string           `json:"file_sha256"`
	DataState       string           `json:"data_state"`
	SubjectDecision string           `json:"subject_decision_id"`
	Record          EvaluationRecord `json:"record"`
}

// EvaluationRefusal is one evaluation file that is not served.
type EvaluationRefusal struct {
	File       string `json:"file"`
	FileSHA256 string `json:"file_sha256"`
	Code       string `json:"code"`
	Detail     string `json:"detail"`
}

// EvaluationSet is what the evaluator route serves.
type EvaluationSet struct {
	Evaluations []ServedEvaluation  `json:"evaluations"`
	Refusals    []EvaluationRefusal `json:"refusals"`
	SetSHA256   string              `json:"set_sha256"`
}

// EvaluationFiles is a verified directory of decision evaluations.
type EvaluationFiles struct {
	set   EvaluationSet
	state string
}

func hexSHA(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// parseEvaluation applies odys.decision.evaluation.v1 exactly: a closed
// object with the five required fields, the schema's patterns and types,
// no duplicate keys and no trailing data.
func parseEvaluation(raw []byte) (EvaluationRecord, error) {
	var rec EvaluationRecord
	if _, err := odysrec.Canonical(raw); err != nil {
		return rec, fmt.Errorf("not one strict JSON object (UTF-8, no duplicate keys, no trailing data)")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return rec, fmt.Errorf("not a JSON object")
	}
	if len(keys) != len(evalKeys) {
		return rec, fmt.Errorf("the record must have exactly the fields %s", strings.Join(evalKeys, ", "))
	}
	for _, k := range evalKeys {
		if _, ok := keys[k]; !ok {
			return rec, fmt.Errorf("missing required %s", k)
		}
	}
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&rec); err != nil {
		return rec, fmt.Errorf("field types do not match the contract")
	}
	if rec.Measures == nil {
		return rec, fmt.Errorf("measures must be an array")
	}
	var ms []map[string]json.RawMessage
	_ = json.Unmarshal(keys["measures"], &ms)
	for _, m := range ms {
		if len(m) != 2 || m["name"] == nil || m["value"] == nil || string(m["value"]) == "null" {
			return rec, fmt.Errorf("each measure must be exactly {name, value}")
		}
	}
	switch {
	case !hex64.MatchString(rec.SubjectSHA256):
		return rec, fmt.Errorf("subject_sha256 is not a sha256")
	case !truthSeal.MatchString(rec.TruthSeal):
		return rec, fmt.Errorf("truth_seal is not sha256:<hex>")
	case !hex64.MatchString(rec.EvaluatorToolSHA256):
		return rec, fmt.Errorf("evaluator_tool_sha256 is not a sha256")
	}

	return rec, nil
}

// LoadEvaluations reads every *.json file under dir (recursively, through
// os.Root) as odys.decision.evaluation.v1 and binds it to its subject.
func LoadEvaluations(dir string, subject SubjectLookup) (*EvaluationFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("evalplane: evaluation records: %w", err)
	}
	defer root.Close()
	out := &EvaluationFiles{set: EvaluationSet{Evaluations: []ServedEvaluation{}, Refusals: []EvaluationRefusal{}}}
	seen := map[string]bool{}
	n := 0
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".json") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if n++; n > MaxEvaluationFiles {
			return fmt.Errorf("more than %d evaluation files", MaxEvaluationFiles)
		}
		refuse := func(sha, code, detail string) {
			out.set.Refusals = append(out.set.Refusals, EvaluationRefusal{File: p, FileSHA256: sha, Code: code, Detail: detail})
		}
		f, err := root.Open(p)
		if err != nil {
			refuse("", EvalCodeUnreadable, "")
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(f, MaxEvaluationBytes+1))
		f.Close()
		if err != nil || len(raw) > MaxEvaluationBytes {
			refuse("", EvalCodeUnreadable, "unreadable or larger than 1 MiB")
			return nil
		}
		sha := hexSHA(raw)
		rec, err := parseEvaluation(raw)
		if err != nil {
			refuse(sha, EvalCodeMalformed, err.Error())
			return nil
		}
		id, state, ok := subject(rec.SubjectSHA256)
		if !ok {
			refuse(sha, EvalCodeSubjectMissing, "subject_sha256 is not the seal of a verified decision on this server")
			return nil
		}
		if seen[sha] {
			refuse(sha, EvalCodeDuplicate, "")
			return nil
		}
		seen[sha] = true
		out.set.Evaluations = append(out.set.Evaluations, ServedEvaluation{File: p, FileSHA256: sha, DataState: state, SubjectDecision: id, Record: rec})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("evalplane: evaluation records: %w", err)
	}
	sort.Slice(out.set.Evaluations, func(i, j int) bool { return out.set.Evaluations[i].File < out.set.Evaluations[j].File })
	sort.Slice(out.set.Refusals, func(i, j int) bool { return out.set.Refusals[i].File < out.set.Refusals[j].File })
	var parts []string
	out.state = "SYNTHETIC" // the label when nothing is served: claims nothing
	rank := map[string]int{"REPLAY": 2, "SYNTHETIC": 1}
	best := 3
	for _, e := range out.set.Evaluations {
		parts = append(parts, e.FileSHA256)
		if r, ok := rank[e.DataState]; ok && r < best {
			best, out.state = r, e.DataState
		} else if !ok {
			return nil, fmt.Errorf("evalplane: evaluation subject has unsupported data state %q", e.DataState)
		}
	}
	sort.Strings(parts)
	out.set.SetSHA256 = hexSHA([]byte(strings.Join(parts, "\n")))

	return out, nil
}

// State is the least trusted data state of the served evaluations.
func (e *EvaluationFiles) State() string { return e.state }

// Set is the served evaluation set.
func (e *EvaluationFiles) Set() EvaluationSet { return e.set }

func (s *Store) serveEvaluationFiles(w http.ResponseWriter) {
	st := envelope.StateSynthetic
	src := envelope.Source{Kind: envelope.SourceSyntheticFixture, Schema: DecisionEvaluationContract, SHA256: s.evalFiles.set.SetSHA256}
	if s.evalFiles.state == "REPLAY" {
		st = envelope.StateReplay
		src.Kind = envelope.SourceDerived
		src.Derivation = "odys.decision.evaluation.v1 files bound by subject_sha256 to sealed REPLAY decisions"
	}
	envelope.Write(w, http.StatusOK, envelope.OK(st, src, s.evalFiles.set))
}

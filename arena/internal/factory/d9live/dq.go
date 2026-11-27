package d9live

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

// DQAuthorityV4 is the only selectable external DQ generation (LW-2).
const DQAuthorityV4 = "day9-dq-v4"

// DQAuthorityV4C is the C14-COMPOUND generation (tools/day9/dq4c): v4 plus
// the ordered multi-actuator binding and the DC-1 compound requirements. It
// is selectable only through its own adoption record (AdoptionV4CSchema),
// never through the v4 adoption; v4 stays selectable and unchanged.
const DQAuthorityV4C = "day9-dq-v4c"

// AdoptionV4CSchema is the v4c adoption record (C14-COMPOUND,
// make_lr_c14_records.py adopt from one bounded delegated GO).
const AdoptionV4CSchema = "arena.day9.dq-adoption.v4c.v1"

// The bounded C14 delegation a v4c adoption must name (operator message
// go-inputs/OPERATOR-MESSAGE-C14-DELEGATED-LIVE.verbatim.md, decision X11).
const (
	DelegationNature = "DELEGATED_OPERATOR_AUTHORITY"
	C14DelegationSHA = "75814c72d41f97032a91c0eefc8bb20d313b157739ed7c43274546481f866106"
)

// AdoptionV4C is the v4c adoption record: the v4 record's fields (the exact
// reviewed pins, file names, schemas, accepted residuals, first-stage
// validation required, a named approver and time) plus the truthful
// delegated-approval disclosure of the bounded C14 delegation and the
// release it belongs to.
type AdoptionV4C struct {
	Schema                       string                     `json:"schema"`
	Decision                     string                     `json:"decision"`
	Adopts                       string                     `json:"adopts"`
	Status                       string                     `json:"status"`
	Release                      string                     `json:"release"`
	Revision                     string                     `json:"revision"`
	Tools                        map[externaldq.Tool]string `json:"tools"`
	FileNames                    map[externaldq.Tool]string `json:"file_names"`
	DQSchema                     string                     `json:"dq_schema"`
	EligibilitySchema            string                     `json:"eligibility_schema"`
	ResidualsAccepted            []string                   `json:"residuals_accepted"`
	FirstStageValidationRequired bool                       `json:"first_stage_validation_required"`
	Rule                         string                     `json:"rule"`
	DQV4Unchanged                map[string]string          `json:"dq_v4_unchanged"`
	AdoptedBy                    string                     `json:"adopted_by"`
	AdoptedAt                    time.Time                  `json:"adopted_at"`
	ApproverIsHuman              bool                       `json:"approver_is_human"`
	ApprovalNature               string                     `json:"approval_nature"`
	ApproverDisclosure           string                     `json:"approver_disclosure"`
	Delegation                   struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"delegation"`
	GoRecord string `json:"go_record"`
}

// DQAuthorityV3 is the L28 generation. It is no longer selectable: its
// episode check equates a healthy arm with the catalogue S-HEALTHY, so it
// refuses every Day 9 healthy slot (`run E1`, the pilot contract's healthy
// scenario), and it does not bind the verdict to the slot's contract
// scenario (LW-2). Its pinned files are unchanged.
const DQAuthorityV3 = "day9-dq-v3"

// AdoptionSchema is the recorded human dq adoption decision
// (DAY9-DQ3-ADOPTION-PACKAGE.md section 5).
const AdoptionSchema = "arena.day9.dq-adoption.v1"

// Adoption is the human dq_v4 adoption record. It must restate the exact
// reviewed pins: an adoption of other bytes is not an adoption of v4.
type Adoption struct {
	Schema   string                     `json:"schema"`
	Decision string                     `json:"decision"`
	Adopts   string                     `json:"adopts"`
	Tools    map[externaldq.Tool]string `json:"tools"`
	// FileNames and the schemas are restated too.
	FileNames         map[externaldq.Tool]string `json:"file_names"`
	DQSchema          string                     `json:"dq_schema"`
	EligibilitySchema string                     `json:"eligibility_schema"`
	// ResidualsAccepted names the accepted residuals (adoption package
	// section 4); FirstStageValidationRequired must be true (R1-F12).
	ResidualsAccepted            []string  `json:"residuals_accepted"`
	FirstStageValidationRequired bool      `json:"first_stage_validation_required"`
	AdoptedBy                    string    `json:"adopted_by"`
	AdoptedAt                    time.Time `json:"adopted_at"`
	ApproverIsHuman              bool      `json:"approver_is_human"`
}

// ErrDQAuthority reports an external DQ authority that cannot decide.
var ErrDQAuthority = errors.New("d9live: external DQ authority refused")

// ResolveDQAuthority returns the AUTHORITATIVE dq_v4 authority, or an error.
// Without an adoption record it refuses (fail closed): it never falls back to
// v1 (every Day 9 slot X01, D9-025), v2 (missing evidence passes, A4-P1-3)
// or v3 (every Day 9 healthy slot refused, LW-2). The tool files in toolDir
// must be the pinned bytes.
func ResolveDQAuthority(name string, adoption *FileRef, toolDir string) (externaldq.Authority, string, error) {
	if name == DQAuthorityV4C {
		return resolveDQV4C(adoption, toolDir)
	}
	proposed := externaldq.AuthorityV4Proposed()
	if name == DQAuthorityV3 {
		return proposed, "", fmt.Errorf("%w: %s is not selectable: it refuses every Day 9 healthy slot and does not bind the contract scenario (LW-2); only %s", ErrDQAuthority, name, DQAuthorityV4)
	}
	if name != DQAuthorityV4 {
		return proposed, "", fmt.Errorf("%w: %q is not selectable; only %s", ErrDQAuthority, name, DQAuthorityV4)
	}
	if err := verifyDQTools(proposed, toolDir); err != nil {
		return proposed, "", err
	}
	if adoption == nil {
		return proposed, "", fmt.Errorf("%w: dq_v4 is PROPOSED and no human adoption is recorded (DAY9-DQ3-ADOPTION-PACKAGE.md section 5, LW-2)", ErrDQAuthority)
	}
	if err := adoption.Verify(); err != nil {
		return proposed, "", fmt.Errorf("%w: adoption record: %v", ErrDQAuthority, err)
	}
	raw, err := os.ReadFile(adoption.Path)
	if err != nil || sha256Hex(raw) != adoption.SHA256 {
		return proposed, "", fmt.Errorf("%w: adoption record changed or unreadable", ErrDQAuthority)
	}
	var a Adoption
	if err := strictJSON(raw, &a); err != nil {
		return proposed, "", fmt.Errorf("%w: adoption record: %v", ErrDQAuthority, err)
	}
	var why []string
	if a.Schema != AdoptionSchema || a.Decision != "ADOPT" || a.Adopts != proposed.Name {
		why = append(why, fmt.Sprintf("schema/decision/adopts %q/%q/%q, want %q/ADOPT/%q", a.Schema, a.Decision, a.Adopts, AdoptionSchema, proposed.Name))
	}
	if !sameTools(a.Tools, proposed.Tools) || !sameTools(a.FileNames, proposed.FileNames) || a.DQSchema != proposed.DQSchema || a.EligibilitySchema != proposed.EligibilitySchema {
		why = append(why, "the recorded pins, file names or schemas are not the reviewed dq_v4 set")
	}
	if len(a.ResidualsAccepted) == 0 || !a.FirstStageValidationRequired {
		why = append(why, "the residuals are not accepted in writing or the first-stage validation (R1-F12) is not required")
	}
	if strings.TrimSpace(a.AdoptedBy) == "" || !a.ApproverIsHuman || a.AdoptedAt.IsZero() {
		why = append(why, "no named human approver and time")
	}
	if len(why) > 0 {
		return proposed, "", fmt.Errorf("%w: %s", ErrDQAuthority, strings.Join(why, "; "))
	}
	adopted := proposed
	adopted.Name, adopted.Status = DQAuthorityV4, externaldq.StatusAuthoritative

	return adopted, adoption.SHA256, adopted.Validate()
}

// resolveDQV4C returns the AUTHORITATIVE dq_v4c authority from its own
// adoption record, or an error (fail closed, exactly as v4: the tool files
// must be the pinned bytes; no adoption, another record or an undisclosed
// approval refuses).
func resolveDQV4C(adoption *FileRef, toolDir string) (externaldq.Authority, string, error) {
	proposed := externaldq.AuthorityV4CProposed()
	if err := verifyDQTools(proposed, toolDir); err != nil {
		return proposed, "", err
	}
	if adoption == nil {
		return proposed, "", fmt.Errorf("%w: dq_v4c is PROPOSED and no adoption is recorded", ErrDQAuthority)
	}
	if err := adoption.Verify(); err != nil {
		return proposed, "", fmt.Errorf("%w: v4c adoption record: %v", ErrDQAuthority, err)
	}
	raw, err := os.ReadFile(adoption.Path)
	if err != nil || sha256Hex(raw) != adoption.SHA256 {
		return proposed, "", fmt.Errorf("%w: v4c adoption record changed or unreadable", ErrDQAuthority)
	}
	var a AdoptionV4C
	if err := strictJSON(raw, &a); err != nil {
		return proposed, "", fmt.Errorf("%w: v4c adoption record: %v", ErrDQAuthority, err)
	}
	var why []string
	if a.Schema != AdoptionV4CSchema || a.Decision != "ADOPT" || a.Adopts != proposed.Name || a.Status != "ADOPTED" || a.Release != "C14-COMPOUND" ||
		!regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(a.Revision) {
		why = append(why, fmt.Sprintf("schema/decision/adopts/status/release/revision %q/%q/%q/%q/%q/%q, want %q/ADOPT/%q/ADOPTED/C14-COMPOUND/<commit>",
			a.Schema, a.Decision, a.Adopts, a.Status, a.Release, a.Revision, AdoptionV4CSchema, proposed.Name))
	}
	if !sameTools(a.Tools, proposed.Tools) || !sameTools(a.FileNames, proposed.FileNames) || a.DQSchema != proposed.DQSchema || a.EligibilitySchema != proposed.EligibilitySchema {
		why = append(why, "the recorded pins, file names or schemas are not the reviewed dq_v4c set")
	}
	if len(a.ResidualsAccepted) == 0 || !a.FirstStageValidationRequired {
		why = append(why, "the residuals are not accepted in writing or the first-stage validation (R1-F12) is not required")
	}
	if strings.TrimSpace(a.AdoptedBy) == "" || a.AdoptedAt.IsZero() || strings.TrimSpace(a.GoRecord) == "" {
		why = append(why, "no named approver, time and GO record")
	}
	// The approval is the bounded C14 delegation, disclosed as such: an
	// approver_is_human claim is never accepted without it.
	if a.ApprovalNature != DelegationNature || a.Delegation.SHA256 != C14DelegationSHA || !strings.HasPrefix(a.ApproverDisclosure, "DELEGATED:") {
		why = append(why, fmt.Sprintf("approval %q / delegation %q / disclosure %.20q is not the disclosed bounded C14 delegation", a.ApprovalNature, a.Delegation.SHA256, a.ApproverDisclosure))
	}
	if len(why) > 0 {
		return proposed, "", fmt.Errorf("%w: %s", ErrDQAuthority, strings.Join(why, "; "))
	}
	adopted := proposed
	adopted.Name, adopted.Status = DQAuthorityV4C, externaldq.StatusAuthoritative

	return adopted, adoption.SHA256, adopted.Validate()
}

func sameTools(a, b map[externaldq.Tool]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if a[k] != v {
			return false
		}
	}

	return true
}

func verifyDQTools(a externaldq.Authority, toolDir string) error {
	if !absClean(toolDir) {
		return fmt.Errorf("%w: tool dir %q", ErrDQAuthority, toolDir)
	}
	for _, t := range []externaldq.Tool{externaldq.ToolDQ, externaldq.ToolEligibility, externaldq.ToolCorpusBuild} {
		if err := (FileRef{Path: filepath.Join(toolDir, a.FileNames[t]), SHA256: a.Tools[t]}).Verify(); err != nil {
			return fmt.Errorf("%w: %s (X02): %v", ErrDQAuthority, t, err)
		}
	}

	return nil
}

// GateValidation is runbook step 8 / R1-F12: the pinned validator's verdict
// on the first real Day 9 Gate-A stage, gate layout.
type GateValidation struct {
	Argv     []string `json:"argv"`
	Exit     int      `json:"exit"`
	Report   string   `json:"report"`
	ReportSH string   `json:"report_sha256"`
}

// GateValidationArgv is the validator argv for a sealed Gate-A stage.
func GateValidationArgv(python string, a externaldq.Authority, toolDir, stageDir, sealFile, actuator, out string, x externaldq.Expectation) []string {
	return []string{python, "-I", "-B", filepath.Join(toolDir, a.FileNames[externaldq.ToolDQ]), stageDir, "gate",
		"--seal-file", sealFile, "--expect-source", x.SourceRevision, "--expect-gate-sha", x.GateSHA256,
		"--expect-image", x.ImageDigest, "--expect-cluster-uid", x.ClusterUID, "--expect-actuator", actuator, "--out", out}
}

// ValidateGateStage runs the pinned validator once on a sealed Gate-A stage
// and writes nothing but out (which must not exist and lies outside the
// stage). Exit 0 is QUALIFIED with every requirement evaluated; 3/5 are
// verdicts; anything else is a tool error.
func ValidateGateStage(ctx context.Context, run externaldq.ProcessRunner, argv []string, out string) (GateValidation, error) {
	gv := GateValidation{Argv: argv, Exit: -1, Report: out}
	if _, err := os.Lstat(out); err == nil {
		return gv, fmt.Errorf("%w: %s exists (no cached verdict is reused)", ErrDQAuthority, out)
	}
	if run == nil {
		run = externaldq.SharedStackRunner
	}
	_, stderr, err := run(ctx, argv)
	var ec interface{ ExitCode() int }
	switch {
	case err == nil:
		gv.Exit = 0
	case errors.As(err, &ec) && ec.ExitCode() >= 0:
		gv.Exit = ec.ExitCode()
	default:
		return gv, fmt.Errorf("validator did not complete: %v: %s", err, tail(stderr))
	}
	raw, rerr := os.ReadFile(out)
	if rerr == nil {
		gv.ReportSH = sha256Hex(raw)
	}
	if gv.Exit != 0 && gv.Exit != 3 && gv.Exit != 5 {
		return gv, fmt.Errorf("validator exit %d is a tool error (a validator defect: STOP before any episode): %s", gv.Exit, tail(stderr))
	}

	return gv, rerr
}

// FirstStageValidation checks the recorded runbook step 8 report: the pinned
// v4 validator, gate layout, exit 0, bound to this environment and build.
// d9-run refuses without it (R1-F12: no v3 verdict is used for admission
// before v4 was validated on a real Day 9 stage).
func FirstStageValidation(ref *FileRef, a externaldq.Authority, x externaldq.Expectation) error {
	if ref == nil {
		return fmt.Errorf("%w: no first-stage validation (runbook step 8 on the first real Day 9 Gate-A stage, R1-F12)", ErrDQAuthority)
	}
	if err := ref.Verify(); err != nil {
		return fmt.Errorf("%w: first-stage validation: %v", ErrDQAuthority, err)
	}
	raw, err := os.ReadFile(ref.Path)
	if err != nil || sha256Hex(raw) != ref.SHA256 {
		return fmt.Errorf("%w: first-stage validation changed or unreadable", ErrDQAuthority)
	}
	var r struct {
		Schema     string            `json:"schema"`
		Kind       string            `json:"kind"`
		ToolSHA256 string            `json:"tool_sha256"`
		ExitCode   int               `json:"exit_code"`
		Outcome    string            `json:"technical_outcome"`
		SealOK     bool              `json:"seal_ok"`
		Identities map[string]any    `json:"identities"`
		Reqs       map[string]reqDoc `json:"requirements"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("%w: first-stage validation: %v", ErrDQAuthority, err)
	}
	var why []string
	if r.Schema != a.DQSchema || r.Kind != "gate" || r.ToolSHA256 != a.Tools[externaldq.ToolDQ] || r.ExitCode != 0 {
		why = append(why, fmt.Sprintf("schema/kind/tool/exit %q/%q/%q/%d, want %q/gate/%q/0", r.Schema, r.Kind, r.ToolSHA256, r.ExitCode, a.DQSchema, a.Tools[externaldq.ToolDQ]))
	}
	if r.Outcome != "QUALIFIED" || !r.SealOK {
		why = append(why, fmt.Sprintf("technical outcome %q seal_ok %t, want QUALIFIED and a verified seal", r.Outcome, r.SealOK))
	}
	// R3-F3: the report is about this run's build, cluster and image.
	for k, want := range map[string]string{"gate_sha256": x.GateSHA256, "cluster_uid": x.ClusterUID, "image_digest": x.ImageDigest,
		"source_revision": x.SourceRevision} {
		if got, _ := r.Identities[k].(string); got != want {
			why = append(why, fmt.Sprintf("identity %s %q, want %q", k, got, want))
		}
	}
	// The identity requirements prove the run was bound to this cluster,
	// build and image (the expectations are validator arguments).
	for _, id := range []string{"ID_CLUSTER", "ID_GATE_SHA", "ID_IMAGE", "ID_SOURCE", "ID_ACTUATOR"} {
		if r.Reqs[id].Status != "PASS" {
			why = append(why, fmt.Sprintf("requirement %s is %q, want PASS", id, r.Reqs[id].Status))
		}
	}
	for id, q := range r.Reqs {
		if q.Status == "FAIL" {
			why = append(why, fmt.Sprintf("requirement %s FAILED", id))
		}
	}
	if len(r.Reqs) == 0 {
		why = append(why, "no requirement was evaluated")
	}
	if len(why) > 0 {
		return fmt.Errorf("%w: first-stage validation: %s", ErrDQAuthority, strings.Join(why, "; "))
	}

	return nil
}

type reqDoc struct {
	Status string `json:"status"`
}

func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}

	return nil
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func tail(b []byte) string {
	if len(b) > 300 {
		b = b[len(b)-300:]
	}

	return string(b)
}

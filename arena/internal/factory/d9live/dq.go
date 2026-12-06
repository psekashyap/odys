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
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

// DQAuthorityV4 is the external DQ generation of a Day 9 run (LW-2).
const DQAuthorityV4 = "day9-dq-v4"

// DQAuthorityV4C is the C14-COMPOUND generation (tools/data-quality/v4c): v4
// plus the ordered multi-actuator binding and the DC-1 compound requirements.
// v4 stays selectable and unchanged.
const DQAuthorityV4C = "day9-dq-v4c"

// DQAuthorityV3 is the L28 generation. It is no longer selectable: its
// episode check equates a healthy arm with the catalogue S-HEALTHY, so it
// refuses every Day 9 healthy slot (`run E1`, the pilot contract's healthy
// scenario), and it does not bind the verdict to the slot's contract
// scenario (LW-2). Its pinned files are unchanged.
const DQAuthorityV3 = "day9-dq-v3"

// ErrDQAuthority reports an external DQ authority that cannot decide.
var ErrDQAuthority = errors.New("d9live: external DQ authority refused")

// ResolveDQAuthority returns the AUTHORITATIVE authority of the selected
// generation (v4 or v4c) with the sha256 of its tool files in toolDir
// measured now (recorded, never compared with a hash in source: Rule 6),
// or an error. The run configuration selecting the generation is the
// decision: no adoption record is read (Rule 4). It never falls back to v1
// (every Day 9 slot X01, D9-025), v2 (missing evidence passes, A4-P1-3) or
// v3 (every Day 9 healthy slot refused, LW-2).
func ResolveDQAuthority(name, toolDir string) (externaldq.Authority, error) {
	var a externaldq.Authority
	switch name {
	case DQAuthorityV4:
		a = externaldq.AuthorityV4Proposed()
	case DQAuthorityV4C:
		a = externaldq.AuthorityV4CProposed()
	case DQAuthorityV3:
		return externaldq.AuthorityV4Proposed(), fmt.Errorf("%w: %s is not selectable: it refuses every Day 9 healthy slot and does not bind the contract scenario (LW-2); only %s or %s",
			ErrDQAuthority, name, DQAuthorityV4, DQAuthorityV4C)
	default:
		return externaldq.AuthorityV4Proposed(), fmt.Errorf("%w: %q is not selectable; only %s or %s", ErrDQAuthority, name, DQAuthorityV4, DQAuthorityV4C)
	}
	if !absClean(toolDir) {
		return a, fmt.Errorf("%w: tool dir %q", ErrDQAuthority, toolDir)
	}
	m, err := externaldq.MeasureTools(a, toolDir)
	if err != nil {
		return a, fmt.Errorf("%w: (X02): %v", ErrDQAuthority, err)
	}
	m.Name, m.Status = name, externaldq.StatusAuthoritative

	return m, m.Validate()
}

// verifyDQTools re-measures the tool files and refuses any that changed
// since ResolveDQAuthority measured them (the measured identities, never a
// hash kept in source).
func verifyDQTools(a externaldq.Authority, toolDir string) error {
	if !absClean(toolDir) {
		return fmt.Errorf("%w: tool dir %q", ErrDQAuthority, toolDir)
	}
	m, err := externaldq.MeasureTools(a, toolDir)
	if err != nil {
		return fmt.Errorf("%w: (X02): %v", ErrDQAuthority, err)
	}
	for _, t := range []externaldq.Tool{externaldq.ToolDQ, externaldq.ToolEligibility, externaldq.ToolCorpusBuild} {
		if m.Tools[t] != a.Tools[t] {
			return fmt.Errorf("%w: %s (X02): %s changed since it was measured (%s, now %s)", ErrDQAuthority, t, a.FileNames[t], a.Tools[t], m.Tools[t])
		}
	}

	return nil
}

// GateValidation is runbook step 8 / R1-F12: the measured validator's verdict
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

// ValidateGateStage runs the measured validator once on a sealed Gate-A stage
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

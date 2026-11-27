package externaldq

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// Invocation is one slot's external DQ + eligibility run.
type Invocation struct {
	// Python is the interpreter (absolute path). The tools always run
	// isolated (-I) and without bytecode writes (-B).
	Python string
	// ToolDir holds the authority's tool files under their FileNames.
	ToolDir   string
	Authority Authority
	// Stage is the stage label the eligibility record carries.
	Stage string
	// StageDir is the sealed slot directory (read-only for the tools).
	StageDir string
	// Kind is the validator kind: episode | healthy | fault.
	Kind string
	// SealFile holds the stage's SHA256SUMS sha256 (the external pin).
	SealFile string
	Expect   Expectation
	// ExpectActuator is the slot's actuator for a fault slot ("" healthy).
	ExpectActuator string
	// ExpectActuatorB is a C14-COMPOUND slot's member B; it is passed (as a
	// second --expect-actuator) only under a MultiActuator authority.
	ExpectActuatorB string
	// ExpectCompound ("DC-1") and ExpectPair (the sealed compound_proof
	// caller_x, callee_y) are a C14-COMPOUND compound episode's; passed only
	// under a CompoundBound authority (v4c), where they are then required
	// together with both actuators, kind fault and the scenario.
	ExpectCompound string
	ExpectPair     [2]string
	// OutDir must not exist and must lie outside StageDir. The DQ report is
	// written to OutDir/dq.json, the verdict to OutDir/eligibility.json.
	OutDir string
}

// Outputs are where an invocation wrote, and the tools' exit statuses.
type Outputs struct {
	DQOutputPath          string
	EligibilityOutputPath string
	ToolPaths             map[Tool]string
	DQExit                int
	EligibilityExit       int
	DQArgv                []string
	EligibilityArgv       []string
}

// Invoker runs the pinned external tools. Evaluate, not the Invoker,
// decides what the outputs mean; an Invoker error is not a verdict (the
// caller passes the expected output paths to Evaluate, which then refuses
// with X01 because they are absent).
type Invoker interface {
	Run(ctx context.Context, inv Invocation) (Outputs, error)
}

// ErrInvocation reports an invocation refused before any tool ran.
var ErrInvocation = errors.New("externaldq: invocation refused")

func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Plan validates an invocation and returns the two argument vectors and
// output paths. It runs nothing. The DQ argv is exactly the argv the
// eligibility tool itself passes to the validator (c4_training_eligibility
// lines 30-33), so the separately written DQ report is byte-identical to
// the one the verdict read and Evaluate can bind them by sha256.
func Plan(inv Invocation) (Outputs, error) {
	bad := func(format string, args ...any) (Outputs, error) {
		return Outputs{}, fmt.Errorf("%w: %s", ErrInvocation, fmt.Sprintf(format, args...))
	}
	if err := inv.Authority.Validate(); err != nil {
		return bad("%v", err)
	}
	if !filepath.IsAbs(inv.Python) || !filepath.IsAbs(inv.ToolDir) || !filepath.IsAbs(inv.StageDir) ||
		!filepath.IsAbs(inv.SealFile) || !filepath.IsAbs(inv.OutDir) {
		return bad("python, tool dir, stage dir, seal file and out dir must be absolute paths")
	}
	if inv.Stage == "" {
		return bad("no stage label")
	}
	switch inv.Kind {
	case "episode", "healthy", "fault":
	default:
		return bad("kind %q is not an episode kind", inv.Kind)
	}
	if miss := inv.Expect.missing(); len(miss) > 0 {
		return bad("expectation missing: %s", strings.Join(miss, ","))
	}
	if inv.Authority.ScenarioBound && (inv.Kind == "healthy" || inv.Kind == "fault") && strings.TrimSpace(inv.Expect.Scenario) == "" {
		return bad("expectation missing: scenario (the %s generation binds the slot's contract scenario)", inv.Authority.Name)
	}
	stage, out := filepath.Clean(inv.StageDir), filepath.Clean(inv.OutDir)
	if within(stage, out) {
		return bad("out dir %s lies inside the stage evidence %s", out, stage)
	}
	tools := map[Tool]string{}
	for _, t := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		tools[t] = filepath.Join(inv.ToolDir, inv.Authority.FileNames[t])
	}
	o := Outputs{
		DQOutputPath: filepath.Join(out, "dq.json"), EligibilityOutputPath: filepath.Join(out, "eligibility.json"),
		ToolPaths: tools,
	}
	x := inv.Expect
	o.DQArgv = []string{inv.Python, "-I", "-B", tools[ToolDQ], inv.StageDir, inv.Kind,
		"--seal-file", inv.SealFile, "--expect-source", x.SourceRevision, "--expect-gate-sha", x.GateSHA256,
		"--expect-image", x.ImageDigest, "--expect-cluster-uid", x.ClusterUID, "--out", o.DQOutputPath}
	o.EligibilityArgv = []string{inv.Python, "-I", "-B", tools[ToolEligibility], inv.Stage, inv.StageDir, inv.Kind, o.EligibilityOutputPath,
		"--dq-tool", tools[ToolDQ], "--seal-file", inv.SealFile, "--expect-source", x.SourceRevision,
		"--expect-gate-sha", x.GateSHA256, "--expect-image", x.ImageDigest, "--expect-bundle", x.WorldBundleSHA256,
		"--expect-episode-id", x.EpisodeID, "--expect-cluster-uid", x.ClusterUID}
	if inv.ExpectActuator != "" {
		o.DQArgv = append(o.DQArgv[:len(o.DQArgv)-2], "--expect-actuator", inv.ExpectActuator, "--out", o.DQOutputPath)
		o.EligibilityArgv = append(o.EligibilityArgv, "--expect-actuator", inv.ExpectActuator)
	}
	if inv.ExpectActuatorB != "" && inv.Authority.MultiActuator && inv.ExpectActuator != "" {
		o.DQArgv = append(o.DQArgv[:len(o.DQArgv)-2], "--expect-actuator", inv.ExpectActuatorB, "--out", o.DQOutputPath)
		o.EligibilityArgv = append(o.EligibilityArgv, "--expect-actuator", inv.ExpectActuatorB)
	}
	if inv.ExpectCompound != "" && inv.Authority.CompoundBound {
		// The eligibility tool's own validator argv order (c4_training_eligibility_v4c.py):
		// actuators, then --expect-compound/--expect-pair, then --expect-scenario.
		if inv.Kind != "fault" || inv.ExpectActuator == "" || inv.ExpectActuatorB == "" || strings.TrimSpace(inv.Expect.Scenario) == "" ||
			inv.ExpectPair[0] == "" || inv.ExpectPair[1] == "" || inv.ExpectPair[0] == inv.ExpectPair[1] {
			return bad("a compound expectation needs kind fault, both actuators, the scenario and a pair of two services")
		}
		x := []string{"--expect-compound", inv.ExpectCompound, "--expect-pair", inv.ExpectPair[0], inv.ExpectPair[1]}
		o.DQArgv = append(append(o.DQArgv[:len(o.DQArgv)-2:len(o.DQArgv)-2], x...), "--out", o.DQOutputPath)
		o.EligibilityArgv = append(o.EligibilityArgv, x...)
	}
	if inv.Authority.ScenarioBound && inv.Expect.Scenario != "" {
		o.DQArgv = append(o.DQArgv[:len(o.DQArgv)-2], "--expect-scenario", inv.Expect.Scenario, "--out", o.DQOutputPath)
		o.EligibilityArgv = append(o.EligibilityArgv, "--expect-scenario", inv.Expect.Scenario)
	}

	return o, nil
}

// ProcessRunner executes one argv and returns its captured output. A
// non-nil error that carries an ExitCode() is a completed process with that
// status; any other error means the process did not complete.
type ProcessRunner func(ctx context.Context, argv []string) (stdout, stderr []byte, err error)

// SharedStackRunner runs argv through the repository's single sanctioned
// process-execution primitive, kubectl.Invoke (guarded by
// liveworld.TestThereIsExactlyOneProcessExecutionStack): argv[0] is the
// binary, no --context is added, stdout/stderr are captured, and ctx bounds
// the run (cancellation or deadline kills the child). The child inherits the
// caller's environment (kubectl.Invoke has no environment control); the
// tools run with python -I -B, which ignores PYTHON* variables and the user
// site, and they take every input as an explicit argument.
func SharedStackRunner(ctx context.Context, argv []string) ([]byte, []byte, error) {
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("%w: empty argv", ErrInvocation)
	}
	res, err := kubectl.Invoke(ctx, kubectl.Options{Binary: argv[0]}, argv[1:]...)

	return res.Stdout, res.Stderr, err
}

// CommandInvoker runs the tools as child processes through a ProcessRunner
// (default SharedStackRunner). It needs no network and writes only OutDir.
type CommandInvoker struct {
	// Runner executes argv; nil means SharedStackRunner.
	Runner ProcessRunner
	// Timeout bounds each tool run; 0 means only ctx bounds it.
	Timeout time.Duration
}

type exitCoder interface{ ExitCode() int }

// Run executes the validator, then the eligibility tool. Exit statuses
// 0, 3 and 5 are verdicts; anything else (including a process that did not
// complete, a timeout or a cancellation) is reported as an error, and the
// caller still hands the output paths to Evaluate, which refuses X01.
func (ci CommandInvoker) Run(ctx context.Context, inv Invocation) (Outputs, error) {
	o, err := Plan(inv)
	if err != nil {
		return o, err
	}
	if _, err := os.Stat(inv.OutDir); err == nil {
		return o, fmt.Errorf("%w: out dir %s exists (no cached verdict is reused)", ErrInvocation, inv.OutDir)
	}
	if err := os.MkdirAll(inv.OutDir, 0o700); err != nil {
		return o, err
	}
	runner := ci.Runner
	if runner == nil {
		runner = SharedStackRunner
	}
	run := func(argv []string) (int, error) {
		rctx, cancel := ctx, context.CancelFunc(func() {})
		if ci.Timeout > 0 {
			rctx, cancel = context.WithTimeout(ctx, ci.Timeout)
		}
		defer cancel()
		stdout, stderr, err := runner(rctx, argv)
		if err == nil {
			return 0, nil
		}
		if cerr := rctx.Err(); cerr != nil {
			return -1, fmt.Errorf("%s: %w", filepath.Base(argv[3]), cerr)
		}
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() >= 0 {
			return ec.ExitCode(), nil
		}
		tail := string(append(stdout, stderr...))
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}

		return -1, fmt.Errorf("%s: %v: %s", filepath.Base(argv[3]), err, tail)
	}
	var errs []error
	if o.DQExit, err = run(o.DQArgv); err != nil {
		errs = append(errs, err)
	} else if !verdictExit(o.DQExit) {
		errs = append(errs, fmt.Errorf("validator exit %d is a tool error", o.DQExit))
	}
	if o.EligibilityExit, err = run(o.EligibilityArgv); err != nil {
		errs = append(errs, err)
	} else if !verdictExit(o.EligibilityExit) {
		errs = append(errs, fmt.Errorf("eligibility exit %d is a tool error", o.EligibilityExit))
	}

	return o, errors.Join(errs...)
}

func verdictExit(code int) bool { return code == 0 || code == 3 || code == 5 }

// InputFrom assembles Evaluate's input from an invocation's outputs.
func InputFrom(inv Invocation, o Outputs, internalDisposition string) Input {
	tools := map[Tool]string{ToolDQ: o.ToolPaths[ToolDQ], ToolEligibility: o.ToolPaths[ToolEligibility]}

	in := Input{
		Authority: inv.Authority, ToolPaths: tools, DQOutputPath: o.DQOutputPath,
		EligibilityOutputPath: o.EligibilityOutputPath, Expect: inv.Expect, InternalDisposition: internalDisposition,
	}
	if inv.Authority.CompoundBound && inv.ExpectCompound != "" {
		in.ExpectActuators = []string{inv.ExpectActuator, inv.ExpectActuatorB}
		in.ExpectCompound, in.ExpectPair = inv.ExpectCompound, []string{inv.ExpectPair[0], inv.ExpectPair[1]}
	}

	return in
}

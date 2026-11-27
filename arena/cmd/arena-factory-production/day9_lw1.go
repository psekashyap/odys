package main

// Day 9 command path (LW-1). These subcommands build productionrun.Config.D9
// from a sealed Day 9 run configuration (d9live). They never load the D7
// authority D7F4_CONTINUOUS_PRODUCTION_V1, never use gatea-plan/gatea-run,
// and are dispatched before the D7 flag set, so every D7 command is
// unchanged.
//
//	d9-check  -config F -config-sha S                    offline: build every seam, run the D9 preflight; no process, no cluster
//	d9-status -root DIR                                  read-only ledger state and root binding
//
// LIVE (separately authorized human steps; not used offline):
//
//	d9-gatea  -config F -config-sha S -authorization A -authorization-sha S -authorized-by NAME -live -i-am-the-operator NAME
//	d9-run    -config F -config-sha S -authorization A -authorization-sha S -authorized-by NAME -live -i-am-the-operator NAME
//	d9-resume -config F -config-sha S -resolution R -resolution-sha S -resolved-by NAME -scope GATE_A_ONLY|PILOT -live -i-am-the-operator NAME

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// d9Invocation is the parsed d9-* command line.
type d9Invocation struct {
	config, configSHA                string
	auth, authSHA, authorizedBy      string
	resolution, resolutionSHA, resBy string
	root, scope, operator            string
	live                             bool
}

// d9Deps are the seams the offline tests replace (nil in the binary).
var d9Deps struct {
	selfPath string
	observe  func(ctx context.Context, kubectl, kubeContext string) (string, error)
	inv      func(*d9live.Invocation)
}

func d9Command(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("arena-factory-production "+args[0], flag.ContinueOnError)
	var a d9Invocation
	fs.StringVar(&a.config, "config", "", "sealed Day 9 run configuration")
	fs.StringVar(&a.configSHA, "config-sha", "", "pinned run configuration SHA-256")
	fs.StringVar(&a.auth, "authorization", "", "human authorization")
	fs.StringVar(&a.authSHA, "authorization-sha", "", "pinned authorization SHA-256")
	fs.StringVar(&a.authorizedBy, "authorized-by", "", "the human named by the authorization")
	fs.StringVar(&a.resolution, "resolution", "", "d9-resume: human resolution")
	fs.StringVar(&a.resolutionSHA, "resolution-sha", "", "d9-resume: pinned resolution SHA-256")
	fs.StringVar(&a.resBy, "resolved-by", "", "d9-resume: the human resolving the stop")
	fs.StringVar(&a.root, "root", "", "d9-status: Day 9 root")
	fs.StringVar(&a.scope, "scope", "", "d9-resume: the root's scope (GATE_A_ONLY or PILOT)")
	fs.StringVar(&a.operator, "i-am-the-operator", "", "live: the operator")
	fs.BoolVar(&a.live, "live", false, "live: acknowledge a LIVE step")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fs.Args())
	}
	switch args[0] {
	case "d9-check":
		b, err := d9Build(ctx, a, d9live.ScopeCheck)
		writeReport(out, b)

		return err
	case "d9-status":
		return d9Status(out, a.root)
	case "d9-gatea":
		return d9Live(ctx, out, a, d9live.ScopeGateA)
	case "d9-run":
		return d9Live(ctx, out, a, d9live.ScopePilot)
	case "d9-resume":
		return d9Resume(ctx, out, a)
	}

	return fmt.Errorf("unknown subcommand %q", args[0])
}

func d9Build(ctx context.Context, a d9Invocation, scope d9live.Scope) (*d9live.Built, error) {
	inv := d9live.Invocation{ConfigPath: a.config, ConfigSHA256: a.configSHA, Scope: scope, AuthorizationSHA256: a.authSHA,
		Operator: a.operator, SelfPath: d9Deps.selfPath, ObserveClusterUID: d9live.ObserveKubeSystemUID}
	if scope == d9live.ScopeCheck {
		inv.ObserveClusterUID = nil
	} else if d9Deps.observe != nil {
		inv.ObserveClusterUID = d9Deps.observe
	}
	if d9Deps.inv != nil {
		d9Deps.inv(&inv)
	}

	return d9live.Build(ctx, inv)
}

func writeReport(out io.Writer, b *d9live.Built) {
	if b != nil {
		_, _ = out.Write(encode(b.Report))
	}
}

// d9LiveGate is the operator acknowledgement every live d9 step needs.
func d9LiveGate(a d9Invocation) error {
	if !a.live || strings.TrimSpace(a.operator) == "" {
		return errors.New("this d9 step is LIVE: it needs -live and -i-am-the-operator (a separately authorized human step)")
	}

	return nil
}

func d9Live(ctx context.Context, out io.Writer, a d9Invocation, scope d9live.Scope) error {
	if err := d9LiveGate(a); err != nil {
		return err
	}
	if strings.TrimSpace(a.authorizedBy) == "" {
		return errors.New("needs -authorized-by: the named human of the authorization")
	}
	auth, authSHA, err := productionrun.LoadAuthorization(a.auth, a.authSHA)
	if err != nil {
		return err
	}
	if auth.AuthorizedBy != a.authorizedBy {
		return fmt.Errorf("authorization names %q, not %q", auth.AuthorizedBy, a.authorizedBy)
	}
	if auth.Mode != productionrun.ModeLive {
		return fmt.Errorf("authorization mode %q is not %s", auth.Mode, productionrun.ModeLive)
	}
	a.authSHA = authSHA
	b, err := d9Build(ctx, a, scope)
	writeReport(out, b)
	if err != nil {
		return err
	}
	if err := b.Bind(false); err != nil {
		return err
	}
	fmt.Fprintf(out, "d9\tSTART\tscope=%s\tauthorization_sha256=%s\tauthorized_by=%s\toperator=%s\tpid=%d\n", scope, authSHA, a.authorizedBy, a.operator, os.Getpid())
	res, runErr := b.Controller.Run(ctx, auth, authSHA)
	_, _ = out.Write(encode(res))
	if scope != d9live.ScopeGateA {
		return runErr
	}
	// Runbook step 8 (R1-F12): the pinned dq_v4 validator on the sealed
	// Gate-A stage, whatever the controller's verdict was.
	seq, dir, binding, err := d9live.LastGateAStage(b.Config.Root)
	if err != nil {
		return errors.Join(runErr, fmt.Errorf("first-stage validation: %w", err))
	}
	gv, verr := b.ValidateFirstGateStage(ctx, nil, seq, dir, binding.ActuatorID)
	_, _ = out.Write(encode(gv))
	if verr != nil {
		return errors.Join(runErr, fmt.Errorf("first-stage validation: %w", verr))
	}
	fmt.Fprintf(out, "d9\tGATE_A_VALIDATION\texit=%d\treport=%s\tsha256=%s\n", gv.Exit, gv.Report, gv.ReportSH)

	return runErr
}

func d9Resume(ctx context.Context, out io.Writer, a d9Invocation) error {
	if err := d9LiveGate(a); err != nil {
		return err
	}
	scope := d9live.Scope(a.scope)
	if scope != d9live.ScopeGateA && scope != d9live.ScopePilot {
		return fmt.Errorf("d9-resume needs -scope %s or %s (the root's bound scope)", d9live.ScopeGateA, d9live.ScopePilot)
	}
	a.authSHA = strings.Repeat("0", 64) // a resume records a resolution; it starts no stage
	b, err := d9Build(ctx, a, scope)
	writeReport(out, b)
	if err != nil {
		return err
	}
	if err := b.Bind(true); err != nil {
		return err
	}
	if err := b.Controller.Resume(a.resolution, a.resolutionSHA, a.resBy); err != nil {
		return err
	}
	fmt.Fprintln(out, "d9\tRESUME_RECORDED")

	return nil
}

func d9Status(out io.Writer, root string) error {
	binding, err := os.ReadFile(d9live.BindingPath(root))
	if err != nil {
		return fmt.Errorf("%s is not a Day 9 root (no root binding): %w", root, err)
	}
	st, l, err := productionrun.Status(root, productionrun.ModeLive)
	if err != nil {
		return err
	}
	_, _ = out.Write(encode(map[string]any{"next_sequence": st.NextSequence(), "last_closed": st.LastClosed(), "epochs_sealed": len(st.Epochs),
		"aborted": st.Aborted, "terminated": st.Terminated, "unresolved": st.Unresolved, "in_flight": st.InFlight() != nil,
		"ledger_entries": l.Len(), "ledger_head_sha256": l.HeadSHA256(), "root_binding": string(binding)}))

	return nil
}

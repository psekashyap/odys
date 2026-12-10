package main

// Approve/deny in Mission Control for one server session. The decision is
// written by the one approvals writer (factory/connector/approvals.py)
// through the CLI a person runs, `./odys approve|deny <decision_hash>
// [--reason TEXT]`, with a fixed argv (no shell) and the approvals root this
// server reads: as the OS user this server runs as, exactly as the CLI does.
// This is the only place the brain server starts a process.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// writerRefusedExit is the exit status of a refused decision (governance.py
// _approvals_cmd: REFUSED, 3).
const writerRefusedExit = 3

const writerTimeout = 10 * time.Second

var decisionHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// approvalsCommand runs `<program> approve|deny <hash> [--reason TEXT]`
// with ODYS_APPROVALS_DIR set to root.
type approvalsCommand struct {
	program string
	root    string
}

// newApprovalsCommand: program is an absolute path to an executable regular
// file (the odys entry point); root is the approvals root this server reads.
func newApprovalsCommand(program, root string) (*approvalsCommand, error) {
	if !filepath.IsAbs(program) || !filepath.IsAbs(root) {
		return nil, errors.New("--approvals-writer and the approvals root must be absolute paths")
	}
	st, err := os.Stat(program)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return nil, fmt.Errorf("--approvals-writer %q is not an executable file", program)
	}

	return &approvalsCommand{program: program, root: root}, nil
}

func (c *approvalsCommand) Write(ctx context.Context, verdict, hash, reason string) error {
	if verdict != "approve" && verdict != "deny" {
		return errors.New("verdict must be approve or deny")
	}
	if !decisionHash.MatchString(hash) {
		return errors.New("a decision hash is 64 lowercase hex characters")
	}
	if !brainplane.ValidApprovalReason(reason) {
		return fmt.Errorf("%w: the reason is not printable text of at most 500 characters", brainplane.ErrApprovalRefused)
	}
	// channel mission-control: the decision record says the person decided here; everything else is the CLI's own path
	argv := []string{verdict, hash, "--channel", "mission-control"}
	if reason != "" {
		argv = append(argv, "--reason", reason)
	}
	ctx, cancel := context.WithTimeout(ctx, writerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.program, argv...)
	cmd.Env = writerEnv(os.Environ(), c.root)
	cmd.Stdin = nil
	var stderr bytes.Buffer
	cmd.Stdout = nil
	cmd.Stderr = &limited{b: &stderr, n: 4096}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // on timeout the whole group is stopped
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == writerRefusedExit:
		log.Printf("odys-brain-server: approvals writer refused %s %s: %s", verdict, hash[:16], firstLine(stderr.String()))
		return fmt.Errorf("%w: %s", brainplane.ErrApprovalRefused, firstLine(stderr.String()))
	default:
		log.Printf("odys-brain-server: approvals writer failed for %s %s: %v %s", verdict, hash[:16], err, firstLine(stderr.String()))
		return fmt.Errorf("the approvals writer failed: %w", err)
	}
}

// writerEnv is this server's environment with ODYS_APPROVALS_DIR set to the
// root it reads, so the CLI writes exactly where this server lists.
func writerEnv(env []string, root string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, approvalsRootEnv+"=") {
			out = append(out, kv)
		}
	}

	return append(out, approvalsRootEnv+"="+root)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")

	return s
}

type limited struct {
	b *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}

	return len(p), nil
}

// writeTokenFile writes the session token to a new file only this user can
// read (an earlier session's file is replaced), for `./odys ui` to print the
// URL; the token is never written to the log.
func writeTokenFile(path, token string) error {
	if !filepath.IsAbs(path) {
		return errors.New("--approval-token-file must be an absolute path")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		_ = f.Close()
		return err
	}

	return f.Close()
}

// decisionsConfig is what enableDecisions needs from the command line.
type decisionsConfig struct {
	writer, tokenFile    string
	release, allowRemote bool
	externalOrigin       string
}

// enableDecisions turns on approve/deny for this server session when
// --approvals-writer and --approval-token-file are given: only with an
// approvals root, never in release mode, never with --allow-non-loopback or
// --external-origin, and only on a loopback listener. It mints the session
// token (crypto/rand, 256 bits) and writes it to the token file.
func enableDecisions(lr *brainplane.LiveRemediation, c decisionsConfig, ln net.Listener) error {
	if c.writer == "" && c.tokenFile == "" {
		return nil
	}
	switch {
	case c.writer == "" || c.tokenFile == "":
		return errors.New("--approvals-writer and --approval-token-file go together")
	case c.release:
		return errors.New("approve/deny (--approvals-writer) is refused in release mode")
	case c.allowRemote || c.externalOrigin != "":
		return errors.New("approve/deny (--approvals-writer) is served on a loopback listener only: refused with --allow-non-loopback or --external-origin")
	case lr == nil || lr.ApprovalsRoot() == "":
		return errors.New("approve/deny (--approvals-writer) needs the approvals root (--approvals or " + approvalsRootEnv + ")")
	}
	if a, ok := ln.Addr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
		return fmt.Errorf("approve/deny (--approvals-writer) is served on a loopback listener only, not %s", ln.Addr())
	}
	cmd, err := newApprovalsCommand(c.writer, lr.ApprovalsRoot())
	if err != nil {
		return err
	}
	token, err := brainplane.NewApprovalToken()
	if err != nil {
		return err
	}
	if err := lr.EnableDecisions(token, httpx.ListenerOrigin(ln), cmd); err != nil {
		return err
	}
	if err := writeTokenFile(c.tokenFile, token); err != nil {
		return err
	}
	log.Printf("odys-brain-server: approve/deny enabled for this session on %s (session token in %s; writer %s)", httpx.ListenerOrigin(ln), c.tokenFile, c.writer)

	return nil
}

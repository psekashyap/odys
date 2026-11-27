package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Real-process lifecycle of durable sign-out: the built server binary,
// real signals, a real store, and (as root) a real ENOSPC failure on a
// size-limited tmpfs. LABELLED SYNTHETIC bundle only.

type life struct {
	t                      *testing.T
	bin, bundle, key, port string
	cmd                    *exec.Cmd
}

func newLife(t *testing.T) *life {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "odys-eval-server")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	key := filepath.Join(t.TempDir(), "session.key")
	if err := authz.NewKeyFile(key); err != nil {
		t.Fatal(err)
	}
	l, _ := net.Listen("tcp", "127.0.0.2:0") // the evaluator's own loopback address (H-2)
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	l.Close()

	return &life{t: t, bin: bin, bundle: testkit.Bundle(t, synth.Default), key: key, port: port}
}

// start launches a server process on store the way the operator does:
// --reset-sessions when no store exists yet, and --session-witness with the
// root-written witness of the previous clean stop when there is one (the
// witness is what lets an unrevoked session survive a clean restart).
func (l *life) start(store string) {
	l.t.Helper()
	args := []string{"serve", "--bundle", l.bundle, "--key-file", l.key, "--allow-synthetic", "--addr", "127.0.0.2:" + l.port,
		"--revocation-file", store}
	if fi, err := os.Stat(store); err != nil || fi.Size() == 0 {
		args = append(args, "--reset-sessions")
	} else if w := filepath.Join(l.t.TempDir(), "witness.json"); authz.WriteWitness(store, w) == nil {
		if os.Getuid() != 0 {
			l.t.Skip("SKIPPED: a trusted session witness is root-owned; run as root")
		}
		args = append(args, "--session-witness", w)
	}
	l.cmd = exec.Command(l.bin, args...)
	l.cmd.Stderr = os.Stderr
	if err := l.cmd.Start(); err != nil {
		l.t.Fatal(err)
	}
	cmd := l.cmd
	l.t.Cleanup(func() { // never leak a server when an assertion fails
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	for range 200 {
		if r, err := http.Get("http://127.0.0.2:" + l.port + "/api/v1/meta"); err == nil {
			r.Body.Close()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	l.t.Fatal("server did not start")
}

func (l *life) stop(sig syscall.Signal) {
	l.t.Helper()
	_ = l.cmd.Process.Signal(sig)
	err := l.cmd.Wait()
	var ee *exec.ExitError
	if sig == syscall.SIGTERM && err != nil && !errors.As(err, &ee) {
		l.t.Fatal(err)
	}
}

func (l *life) mint(sub string) string {
	l.t.Helper()
	k, err := authz.LoadKey(l.key)
	if err != nil {
		l.t.Fatal(err)
	}
	tok, err := k.Mint(authz.RoleEvaluator, sub, time.Hour, time.Now())
	if err != nil {
		l.t.Fatal(err)
	}

	return tok
}

func (l *life) code(method, path, tok string) int {
	l.t.Helper()
	req, _ := http.NewRequest(method, "http://127.0.0.2:"+l.port+path, nil)
	req.AddCookie(&http.Cookie{Name: "odys_session", Value: tok})
	if method == http.MethodPost {
		req.Header.Set("Origin", "http://127.0.0.2:"+l.port)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	r.Body.Close()

	return r.StatusCode
}

func TestDurableSignOutAcrossProcesses(t *testing.T) {
	l := newLife(t)
	store := filepath.Join(t.TempDir(), "revoked")
	l.start(store)
	out, kept := l.mint("out"), l.mint("kept")
	if c := l.code(http.MethodPost, "/api/v1/auth/logout", out); c != 204 {
		t.Fatalf("logout: %d", c)
	}
	l.stop(syscall.SIGTERM)
	l.start(store)
	if c := l.code(http.MethodGet, "/api/v1/evaluator/cases", out); c != 401 {
		t.Fatalf("signed-out session after SIGTERM + restart: %d", c)
	}
	if c := l.code(http.MethodGet, "/api/v1/evaluator/cases", kept); c != 200 {
		t.Fatalf("unrevoked session after a clean restart: %d", c)
	}
	// a second process cannot own the same store
	dup := exec.Command(l.bin, "serve", "--bundle", l.bundle, "--key-file", l.key, "--allow-synthetic", "--addr", "127.0.0.2:0", "--revocation-file", store)
	if out, err := dup.CombinedOutput(); err == nil || !strings.Contains(string(out), "another process") {
		t.Fatalf("a second server shared the revocation store: %v %s", err, out)
	}
	l.stop(syscall.SIGKILL)
	l.start(store)
	if c := l.code(http.MethodGet, "/api/v1/evaluator/cases", kept); c != 401 {
		t.Fatalf("a session survived SIGKILL + restart: %d", c)
	}
	l.stop(syscall.SIGTERM)
}

func TestUnpersistedSignOutFailsAndStaysRevoked(t *testing.T) {
	prlimit, err := exec.LookPath("prlimit")
	if err != nil {
		t.Skip("SKIPPED: prlimit (util-linux) is not installed")
	}
	l := newLife(t)
	store := filepath.Join(t.TempDir(), "revoked")
	l.start(store)
	a, b := l.mint("a"), l.mint("b")
	// the store may not grow any more: the next revocation write fails
	// (EFBIG) inside the running server
	fi, err := os.Stat(store)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(prlimit, "--pid", fmt.Sprint(l.cmd.Process.Pid), fmt.Sprintf("--fsize=%d", fi.Size())).CombinedOutput(); err != nil {
		t.Fatalf("prlimit: %v %s", err, out)
	}
	if c := l.code(http.MethodPost, "/api/v1/auth/logout", a); c != 503 {
		t.Fatalf("a sign-out that could not be persisted answered %d", c)
	}
	for _, tok := range []string{a, b} {
		if c := l.code(http.MethodGet, "/api/v1/evaluator/cases", tok); c != 401 {
			t.Fatalf("same process after a failed revocation: %d", c)
		}
	}
	l.stop(syscall.SIGTERM) // dirty run: no clean-shutdown record
	l.start(store)          // the new process has no size limit: the store is healthy
	for _, tok := range []string{a, b} {
		if c := l.code(http.MethodGet, "/api/v1/evaluator/cases", tok); c != 401 {
			t.Fatalf("a session revived after a failed sign-out and a restart: %d", c)
		}
	}
	l.stop(syscall.SIGTERM)
}

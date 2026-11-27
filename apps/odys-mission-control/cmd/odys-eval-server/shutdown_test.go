package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// recorder keeps the status a handler wrote, even when the connection is
// already gone (a forced shutdown).
type recorder struct {
	http.ResponseWriter
	status chan int
}

func (r *recorder) WriteHeader(code int) {
	select {
	case r.status <- code:
	default:
	}
	r.ResponseWriter.WriteHeader(code)
}

func cleanShutdownRecorded(t *testing.T, store string) bool {
	t.Helper()
	b, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Contains(string(b), `"clean_shutdown_ms"`)
}

type shutdownFixture struct {
	dir, keyFile, store string
	start               time.Time
	h                   http.Handler
	keys                *authz.Keyring
	out, kept           string
}

func newShutdownFixture(t *testing.T) *shutdownFixture {
	f := &shutdownFixture{dir: testkit.Bundle(t, synth.Default), keyFile: filepath.Join(t.TempDir(), "k"),
		store: filepath.Join(t.TempDir(), "revoked"), start: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)}
	if err := authz.NewKeyFile(f.keyFile); err != nil {
		t.Fatal(err)
	}
	f.h, f.keys = process(t, f.dir, f.keyFile, f.store, f.start)
	f.out, _ = f.keys.Mint(authz.RoleEvaluator, "out", time.Hour, f.start.Add(time.Millisecond))
	f.kept, _ = f.keys.Mint(authz.RoleEvaluator, "kept", time.Hour, f.start.Add(time.Millisecond))

	return f
}

func listen(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return ln
}

func logoutRequest(t *testing.T, ln net.Listener, token string) *http.Request {
	r, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/api/v1/auth/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	// the handler answers testkit.Hosts (example.com) only: name that host
	// over the real connection, with the matching Origin
	r.Host = "example.com"
	r.Header.Set("Origin", "http://example.com")
	r.AddCookie(&http.Cookie{Name: "odys_session", Value: token})

	return r
}

// TestDrainTimeoutIsUnclean: a sign-out still in flight when the drain
// times out reaches Revoke after the store closed. It is answered 503, never
// 204; no clean-shutdown record is written, and the next start revokes the
// session anyway.
func TestDrainTimeoutIsUnclean(t *testing.T) {
	f := newShutdownFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	status := make(chan int, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/logout" {
			close(entered)
			<-release // the request is in flight across the whole shutdown
			f.h.ServeHTTP(&recorder{ResponseWriter: w, status: status}, r)
			return
		}
		f.h.ServeHTTP(w, r)
	})
	ln := listen(t)
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- lifecycle(&http.Server{Handler: h}, ln, f.keys, stop, 50*time.Millisecond, time.Now) }()
	go func() {
		if resp, err := http.DefaultClient.Do(logoutRequest(t, ln, f.out)); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	stop <- syscall.SIGTERM
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "did not drain") {
		t.Fatalf("a timed-out drain reported %v", err)
	}
	close(release)
	select {
	case code := <-status:
		if code != http.StatusServiceUnavailable {
			t.Fatalf("a sign-out after the store closed answered %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight sign-out never answered")
	}
	if cleanShutdownRecorded(t, f.store) {
		t.Fatal("a timed-out drain recorded a clean shutdown")
	}
	h2, _ := process(t, f.dir, f.keyFile, f.store, f.start.Add(time.Minute))
	for _, tok := range []string{f.out, f.kept} {
		if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", tok); code != 401 {
			t.Fatalf("a session issued before an unclean stop is valid after restart: %d", code)
		}
	}
}

type failingServer struct{ err error }

func (s failingServer) Serve(net.Listener) error       { return s.err }
func (s failingServer) Shutdown(context.Context) error { return nil }
func (s failingServer) Close() error                   { return nil }

// TestUnexpectedServeExitIsUnclean: serving that ends without a stop signal
// never records a clean shutdown; the next start revokes earlier sessions.
func TestUnexpectedServeExitIsUnclean(t *testing.T) {
	f := newShutdownFixture(t)
	err := lifecycle(failingServer{errors.New("listener lost")}, listen(t), f.keys, make(chan os.Signal), time.Second, time.Now)
	if err == nil || !strings.Contains(err.Error(), "unexpectedly") {
		t.Fatalf("unexpected serve exit: %v", err)
	}
	if cleanShutdownRecorded(t, f.store) {
		t.Fatal("an unexpected serve exit recorded a clean shutdown")
	}
	h2, _ := process(t, f.dir, f.keyFile, f.store, f.start.Add(time.Minute))
	if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", f.kept); code != 401 {
		t.Fatalf("session valid after an unclean stop: %d", code)
	}
}

// TestCleanDrainRestart: a complete drain records a clean shutdown; the
// signed-out session stays revoked and the others survive the restart.
func TestCleanDrainRestart(t *testing.T) {
	f := newShutdownFixture(t)
	ln := listen(t)
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- lifecycle(&http.Server{Handler: f.h}, ln, f.keys, stop, 5*time.Second, time.Now) }()
	resp, err := http.DefaultClient.Do(logoutRequest(t, ln, f.out))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign-out: %d", resp.StatusCode)
	}
	stop <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !cleanShutdownRecorded(t, f.store) {
		t.Fatal("a complete drain recorded no clean shutdown")
	}
	h2, _ := process(t, f.dir, f.keyFile, f.store, f.start.Add(time.Minute))
	if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", f.out); code != 401 {
		t.Fatalf("signed-out session valid after restart: %d", code)
	}
	if code, _ := testkit.Get(t, h2, "/api/v1/evaluator/cases", f.kept); code != 200 {
		t.Fatalf("a clean restart revoked a live session: %d", code)
	}
}

// TestSignOutAfterCloseIsRefused: once the store is closed a sign-out can
// no longer be made durable, so it is answered 503 and the session is
// refused for the rest of the process.
func TestSignOutAfterCloseIsRefused(t *testing.T) {
	f := newShutdownFixture(t)
	if err := f.keys.Close(f.start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	r := logoutRequest(t, listen(t), f.out)
	if code, _ := testkit.Serve(f.h, r); code != http.StatusServiceUnavailable {
		t.Fatalf("sign-out after close: %d", code)
	}
	if code, _ := testkit.Get(t, f.h, "/api/v1/evaluator/cases", f.out); code != 401 {
		t.Fatalf("session still valid in this process: %d", code)
	}
}

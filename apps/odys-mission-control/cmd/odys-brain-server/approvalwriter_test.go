package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var writerHash = strings.Repeat("ab", 32)

// fakeCLI is a stand-in for the odys entry point: it records its argv (one
// argument per line) and ODYS_APPROVALS_DIR, and exits with $FAKE_EXIT.
func fakeCLI(t *testing.T) (program, record string) {
	t.Helper()
	d := t.TempDir()
	record = filepath.Join(d, "argv")
	program = filepath.Join(d, "odys")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + record + "\nprintf 'root=%s\\n' \"$ODYS_APPROVALS_DIR\" >> " + record +
		"\necho 'REFUSED: decision hash was already APPROVED' >&2\nexit ${FAKE_EXIT:-0}\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return program, record
}

func TestTheApprovalsWriterRunsTheCLIWithAFixedArgv(t *testing.T) {
	program, record := fakeCLI(t)
	root := t.TempDir()
	t.Setenv(approvalsRootEnv, "/elsewhere")
	c, err := newApprovalsCommand(program, root)
	if err != nil {
		t.Fatal(err)
	}
	reason := `two words; $(touch x) "quoted"`
	if err := c.Write(context.Background(), "approve", writerHash, reason); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(record)
	if want := "approve\n" + writerHash + "\n--channel\nmission-control\n--reason\n" + reason + "\nroot=" + root + "\n"; string(got) != want {
		t.Fatalf("argv/env:\n%s\nwant:\n%s", got, want)
	}
	if err := c.Write(context.Background(), "deny", writerHash, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(record); string(got) != "deny\n"+writerHash+"\n--channel\nmission-control\nroot="+root+"\n" {
		t.Fatalf("no reason: %s", got)
	}

	t.Setenv("FAKE_EXIT", "3")
	if err := c.Write(context.Background(), "approve", writerHash, ""); !errors.Is(err, brainplane.ErrApprovalRefused) {
		t.Fatalf("exit 3 is a refusal: %v", err)
	}
	t.Setenv("FAKE_EXIT", "64")
	if err := c.Write(context.Background(), "approve", writerHash, ""); err == nil || errors.Is(err, brainplane.ErrApprovalRefused) {
		t.Fatalf("exit 64 is a failure, not a refusal: %v", err)
	}

	t.Setenv("FAKE_EXIT", "0")
	_ = os.Remove(record)
	for _, bad := range [][3]string{{"approve", "ABAB", ""}, {"approve", writerHash + "0", ""}, {"--help", writerHash, ""}, {"approve", writerHash, "--approvals=/tmp"}} {
		if err := c.Write(context.Background(), bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("the CLI ran for a refused argument")
	}
	for _, p := range []string{"relative/odys", filepath.Join(root, "absent"), root} {
		if _, err := newApprovalsCommand(p, root); err == nil {
			t.Fatalf("writer %q accepted", p)
		}
	}
}

type fakeListener struct{ addr net.Addr }

func (l fakeListener) Accept() (net.Conn, error) { return nil, errors.New("closed") }
func (l fakeListener) Close() error              { return nil }
func (l fakeListener) Addr() net.Addr            { return l.addr }

func TestApproveDenyIsRefusedOffALoopbackListenerOrInRelease(t *testing.T) {
	program, _ := fakeCLI(t)
	root := t.TempDir()
	lr, err := brainplane.NewLiveRemediation(brainplane.LiveRemediationConfig{ApprovalsDir: root})
	if err != nil {
		t.Fatal(err)
	}
	loop := fakeListener{&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8740}}
	token := filepath.Join(t.TempDir(), "token")
	ok := decisionsConfig{writer: program, tokenFile: token}
	for name, c := range map[string]struct {
		cfg decisionsConfig
		lr  *brainplane.LiveRemediation
		ln  net.Listener
	}{
		"non-loopback bind":   {ok, lr, fakeListener{&net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 8740}}},
		"wildcard bind":       {ok, lr, fakeListener{&net.TCPAddr{IP: net.IPv4zero, Port: 8740}}},
		"allow-non-loopback":  {decisionsConfig{writer: program, tokenFile: token, allowRemote: true}, lr, loop},
		"external origin":     {decisionsConfig{writer: program, tokenFile: token, externalOrigin: "https://odys.example"}, lr, loop},
		"release":             {decisionsConfig{writer: program, tokenFile: token, release: true}, lr, loop},
		"no token file":       {decisionsConfig{writer: program}, lr, loop},
		"no writer":           {decisionsConfig{tokenFile: token}, lr, loop},
		"no approvals root":   {ok, nil, loop},
		"relative token file": {decisionsConfig{writer: program, tokenFile: "token"}, lr, loop},
	} {
		if err := enableDecisions(c.lr, c.cfg, c.ln); err == nil {
			t.Errorf("%s: approve/deny enabled", name)
		}
	}
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatal("a token was written for a refused configuration")
	}
	if err := enableDecisions(lr, decisionsConfig{}, fakeListener{&net.TCPAddr{IP: net.ParseIP("10.0.0.5")}}); err != nil {
		t.Fatalf("read only needs no loopback: %v", err)
	}
	err = run([]string{"--bundle", testkit.Bundle(t, synth.Default), "--allow-synthetic", "--addr", "127.0.0.1:0", "--allow-non-loopback",
		"--external-origin", "http://odys.example", "--approvals", root, "--approvals-writer", program, "--approval-token-file", token}, &discard{})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("the server started approve/deny behind --allow-non-loopback: %v", err)
	}
}

// TestApproveInTheUIWritesThroughTheOneApprovalsWriter: on a real loopback
// listener, a POST with the session token and this server's origin is
// written by `./odys approve` (governance.py, connector/approvals.py) as
// the OS user running the server; without the token nothing is written.
func TestApproveInTheUIWritesThroughTheOneApprovalsWriter(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	repo, _ := filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	odys := filepath.Join(repo, "odys")
	if _, err := os.Stat(filepath.Join(repo, "factory", "connector", "approvals.py")); err != nil {
		t.Skip("the connector is not in this checkout")
	}
	t.Setenv("HOME", t.TempDir()) // the CLI's defaults stay out of the real home
	root := filepath.Join(t.TempDir(), "approvals")
	hash := strings.Repeat("c3", 32)
	script := `import sys, time
sys.path.insert(0, sys.argv[1])
from factory.connector import approvals as ap
ap.Approvals(sys.argv[2]).request(sys.argv[3], {'decision_id': 'dec-0001', 'episode': 'ep1', 'incident': 'inc-1',
    'action': {'type': 'rollback', 'params': {}}, 'target': {'namespace': 'arena-ep1', 'workload': {'kind': 'deployment', 'name': 'checkout'}},
    'tier': 'HIGH', 'evidence_ref': None, 'summary': 'rollback'}, 600, time.time() - 5)`
	if out, err := exec.Command(py, "-I", "-B", "-c", script, repo, root, hash).CombinedOutput(); err != nil {
		t.Fatalf("the connector did not open the request: %v %s", err, out)
	}

	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	lr, err := brainplane.NewLiveRemediation(brainplane.LiveRemediationConfig{ApprovalsDir: root})
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveRemediation(lr)
	ln, err := httpx.Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "approval.token")
	if err := enableDecisions(lr, decisionsConfig{writer: odys, tokenFile: tokenFile}, ln); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(tokenFile)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v %v", st, err)
	}
	raw, _ := os.ReadFile(tokenFile)
	token := strings.TrimSpace(string(raw))
	origin := httpx.ListenerOrigin(ln)
	hosts, _ := httpx.NewHostPolicy(origin)
	srv := httpx.Server(Handler(store, nil, httpx.DefaultLimits, hosts))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	post := func(tok string) (int, []byte) {
		req, _ := http.NewRequest("POST", origin+"/api/v1/brain/odys/approvals/"+hash+"/approve", bytes.NewReader([]byte(`{"reason":"checked in the UI"}`)))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set(brainplane.ApprovalTokenHeader, tok)
		}
		c := &http.Client{Timeout: 20 * time.Second}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(res.Body)
		return res.StatusCode, b.Bytes()
	}
	if code, body := post(""); code != http.StatusForbidden {
		t.Fatalf("no token: %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(root, hash, "DECISION-0001.json")); !os.IsNotExist(err) {
		t.Fatal("a decision was written without the token")
	}
	code, body := post(token)
	if code != http.StatusOK {
		t.Fatalf("with the token: %d %s", code, body)
	}
	var e struct {
		State string                      `json:"state"`
		Data  brainplane.ApprovalDecision `json:"data"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.State != "LIVE" || e.Data.Verdict != "APPROVED" || e.Data.ApproverKind != "local_user" ||
		e.Data.Reason != "checked in the UI" || e.Data.Channel != "mission-control" {
		t.Fatalf("answer %s %v", body, err)
	}
	rec, err := os.ReadFile(filepath.Join(root, hash, "DECISION-0001.json"))
	if err != nil || !bytes.Contains(rec, []byte(`"schema": "odys.remediation-approval.v1"`)) || !bytes.Contains(rec, []byte(`"channel": "mission-control"`)) {
		t.Fatalf("the connector's record: %s %v", rec, err)
	}
	if code, body := post(token); code != http.StatusNotFound {
		t.Fatalf("a second approval: %d %s", code, body)
	}
}

// TestUIDenyExpiredAndUnknownHash: deny through the UI is written by the same CLI (channel mission-control); an expired
// request and a well-formed hash with no request are refused and leave no decision.
func TestUIDenyExpiredAndUnknownHash(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	_, file, _, _ := runtime.Caller(0)
	repo, _ := filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(repo, "factory", "connector", "approvals.py")); err != nil {
		t.Skip("the connector is not in this checkout")
	}
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "approvals")
	deny, expired, unknown := strings.Repeat("d4", 32), strings.Repeat("e5", 32), strings.Repeat("f6", 32)
	script := `import sys, time
sys.path.insert(0, sys.argv[1])
from factory.connector import approvals as ap
p = {'decision_id': 'dec-0002', 'episode': 'ep1', 'incident': 'inc-1', 'action': {'type': 'terminate_db_connections', 'params': {}},
     'target': {'namespace': 'arena-ep1', 'dependency': 'postgres'}, 'tier': 'HIGH', 'evidence_ref': None, 'summary': 'terminate'}
ap.Approvals(sys.argv[2]).request(sys.argv[3], p, 600, time.time() - 5)
ap.Approvals(sys.argv[2]).request(sys.argv[4], p, 2, time.time() - 30)`
	if out, err := exec.Command(py, "-I", "-B", "-c", script, repo, root, deny, expired).CombinedOutput(); err != nil {
		t.Fatalf("the connector did not open the requests: %v %s", err, out)
	}
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	lr, err := brainplane.NewLiveRemediation(brainplane.LiveRemediationConfig{ApprovalsDir: root})
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveRemediation(lr)
	ln, err := httpx.Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "approval.token")
	if err := enableDecisions(lr, decisionsConfig{writer: filepath.Join(repo, "odys"), tokenFile: tokenFile}, ln); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(tokenFile)
	token := strings.TrimSpace(string(raw))
	origin := httpx.ListenerOrigin(ln)
	hosts, _ := httpx.NewHostPolicy(origin)
	srv := httpx.Server(Handler(store, nil, httpx.DefaultLimits, hosts))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	post := func(hash, verdict string) (int, []byte) {
		req, _ := http.NewRequest("POST", origin+"/api/v1/brain/odys/approvals/"+hash+"/"+verdict, bytes.NewReader([]byte(`{"reason":"not now"}`)))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(brainplane.ApprovalTokenHeader, token)
		res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(res.Body)
		return res.StatusCode, b.Bytes()
	}
	for _, h := range []string{expired, unknown} {
		if code, body := post(h, "approve"); code == http.StatusOK {
			t.Fatalf("%s approved: %s", h[:8], body)
		}
		if _, err := os.Stat(filepath.Join(root, h, "DECISION-0001.json")); !os.IsNotExist(err) {
			t.Fatalf("%s: a decision was written", h[:8])
		}
	}
	code, body := post(deny, "deny")
	var e struct {
		Data brainplane.ApprovalDecision `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &e) != nil || e.Data.Verdict != "DENIED" || e.Data.Channel != "mission-control" {
		t.Fatalf("deny: %d %s", code, body)
	}
}

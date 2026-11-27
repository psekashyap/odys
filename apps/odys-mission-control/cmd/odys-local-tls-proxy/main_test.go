package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every test here writes disposable material into temporary directories
// only; nothing it creates is a credential.

func runOK(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if err := run(context.Background(), args, &out, &errb); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, errb.String())
	}

	return out.String()
}

func runErr(t *testing.T, want string, args ...string) {
	t.Helper()
	var out, errb bytes.Buffer
	err := run(context.Background(), args, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v: %v, want an error containing %q", args, err, want)
	}
}

func field(t *testing.T, out, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` (\S+)$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no %s in %q", name, out)
	}

	return m[1]
}

const hostA, hostB = "brain.odys.test", "eval.odys.test"

func issued(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tls")
	runOK(t, "issue", "--out", dir, "--host", hostA, "--host", hostB, "--validity", "2h")

	return dir
}

func TestIssueWritesDisposableMaterial(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	out := runOK(t, "issue", "--out", dir, "--host", hostA, "--host", hostB, "--validity", "2h")
	if !strings.HasPrefix(out, banner+"\n") || !strings.Contains(out, "\nca-key discarded\n") {
		t.Errorf("output:\n%s", out)
	}
	fp := field(t, out, "ca-sha256")
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	blk, rest := pem.Decode(caPEM)
	if blk == nil || blk.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("ca.pem: %v", blk)
	}
	sum := sha256.Sum256(blk.Bytes)
	if fp != hex.EncodeToString(sum[:]) {
		t.Errorf("ca-sha256 %s is not the digest of ca.pem's certificate", fp)
	}
	// F-1: the colon form the certificate viewer shows is the same digest
	if colon := field(t, out, "ca-fingerprint-sha256"); strings.ToLower(strings.ReplaceAll(colon, ":", "")) != fp || strings.Count(colon, ":") != 31 || colon != strings.ToUpper(colon) {
		t.Errorf("ca-fingerprint-sha256 %q does not spell ca-sha256 %s", colon, fp)
	}
	if na, err := time.Parse(time.RFC3339, field(t, out, "ca-not-after")); err != nil || time.Until(na) > 2*time.Hour || time.Until(na) < time.Hour {
		t.Errorf("ca-not-after %v %v", na, err)
	}
	if field(t, out, "leaf "+hostA) != filepath.Join(dir, hostA+".pem") {
		t.Errorf("leaf line: %s", out)
	}
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
		if fi, _ := e.Info(); strings.HasSuffix(e.Name(), "-key.pem") && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %04o", e.Name(), fi.Mode().Perm())
		}
	}
	if strings.Join(names, " ") != hostA+"-key.pem "+hostA+".pem ca.pem "+hostB+"-key.pem "+hostB+".pem" {
		t.Errorf("files %v (no authority key may exist)", names)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %04o", fi.Mode().Perm())
	}
	// never twice into the same directory
	runErr(t, "not empty", "issue", "--out", dir, "--host", hostA)
}

func TestIssueRefusals(t *testing.T) {
	git := t.TempDir()
	if err := os.Mkdir(filepath.Join(git, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := func() string { return filepath.Join(t.TempDir(), "tls") }
	runErr(t, "usage")
	runErr(t, "unknown subcommand", "frobnicate")
	runErr(t, "--out is required", "issue", "--host", hostA)
	runErr(t, "absolute", "issue", "--out", "tls", "--host", hostA)
	runErr(t, "git checkout", "issue", "--out", filepath.Join(git, "tls"), "--host", hostA)
	runErr(t, "--host is required", "issue", "--out", fresh())
	runErr(t, "not under .test", "issue", "--out", fresh(), "--host", "eval.odys.example")
	runErr(t, "not lowercase", "issue", "--out", fresh(), "--host", "Eval.odys.test")
	runErr(t, "trailing dot", "issue", "--out", fresh(), "--host", "eval.odys.test.")
	runErr(t, "IP literal", "issue", "--out", fresh(), "--host", "127.0.0.1")
	runErr(t, "given twice", "issue", "--out", fresh(), "--host", hostA, "--host", hostA)
	runErr(t, "--validity", "issue", "--out", fresh(), "--host", hostA, "--validity", "169h")
	runErr(t, "--validity", "issue", "--out", fresh(), "--host", hostA, "--validity", "0s")
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(shared, 0o755)
	runErr(t, "mode 0755", "issue", "--out", shared, "--host", hostA)
	for _, d := range []string{fresh(), filepath.Join(git, "tls"), shared} {
		if ents, _ := os.ReadDir(d); len(ents) != 0 {
			t.Errorf("a refused issue left files in %s", d)
		}
	}
}

func TestServeRefusals(t *testing.T) {
	dir := issued(t)
	ra, rb := hostA+"=http://127.0.0.1:8740", hostB+"=http://127.0.0.2:8741"
	runErr(t, "--listen and --cert-dir are required", "serve", "--cert-dir", dir, "--route", ra)
	runErr(t, "--listen and --cert-dir are required", "serve", "--listen", "127.0.0.1:0", "--route", ra)
	runErr(t, "absolute", "serve", "--listen", "127.0.0.1:0", "--cert-dir", "tls", "--route", ra)
	runErr(t, "--route is required", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir)
	for _, l := range []string{"0.0.0.0:8443", ":8443", "localhost:8443", "10.0.0.1:8443", "[::]:8443", "eval.odys.test:8443", "127.0.0.1"} {
		runErr(t, "loopback IP only", "serve", "--listen", l, "--cert-dir", dir, "--route", ra, "--route", rb)
	}
	runErr(t, "loopback IP literal", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", hostA+"=http://10.0.0.1:1", "--route", rb)
	runErr(t, "loopback IP literal", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", hostA+"=https://127.0.0.1:1", "--route", rb)
	runErr(t, "loopback IP literal", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", hostA+"=http://localhost:1", "--route", rb)
	runErr(t, "not <host>=<backend-url>", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", hostA, "--route", rb)
	runErr(t, "routed twice", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", ra, "--route", hostA+"=http://127.0.0.3:1")
	runErr(t, "routed from two hostnames", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", ra, "--route", hostB+"=http://127.0.0.1:8740")
	// one certificate directory serves exactly its routes
	runErr(t, "which no route uses", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", ra)
	runErr(t, "no such file", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", ra, "--route", rb, "--route", "other.odys.test=http://127.0.0.3:1")
	if err := os.Chmod(filepath.Join(dir, hostB+"-key.pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	runErr(t, "mode 0600 or 0400", "serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", ra, "--route", rb)
}

// backend records the Host header of every request.
type backend struct {
	mu    sync.Mutex
	hosts []string
}

func (b *backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.hosts = append(b.hosts, r.Host)
	b.mu.Unlock()
	_, _ = io.WriteString(w, "ok")
}

// syncBuffer is a goroutine-safe stdout for the serving run.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestServeEndToEnd(t *testing.T) {
	dir := issued(t)
	ba, bb := &backend{}, &backend{}
	sa, sb := httptest.NewServer(ba), httptest.NewServer(bb)
	defer sa.Close()
	defer sb.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var stdout syncBuffer
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--listen", "127.0.0.1:0", "--cert-dir", dir, "--route", hostA + "=" + sa.URL, "--route", hostB + "=" + sb.URL}, &stdout, &stderr)
	}()
	re := regexp.MustCompile(`(?m)^listening https://(127\.0\.0\.1:\d+) hosts ` + hostA + "," + hostB + ` \(loopback only`)
	var addr string
	for i := 0; i < 200 && addr == ""; i++ {
		if m := re.FindStringSubmatch(stdout.String()); m != nil {
			addr = m[1]
		} else {
			select {
			case err := <-done:
				t.Fatalf("serve ended early: %v %s", err, stderr.String())
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	if addr == "" {
		t.Fatalf("no listening line: %q", stdout.String())
	}
	_, port, _ := net.SplitHostPort(addr)
	caPEM, _ := os.ReadFile(filepath.Join(dir, "ca.pem"))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}} // bounded: a hang fails the test instead of stalling the gate (F-11)
	get := func(host, hostHeader string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, "https://"+host+":"+port+"/api/v1/meta", nil)
		if hostHeader != "" {
			req.Host = hostHeader
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)

		return resp.StatusCode, string(b)
	}
	for host, b := range map[string]*backend{hostA: ba, hostB: bb} {
		if code, body := get(host, ""); code != 200 || body != "ok" {
			t.Errorf("%s: %d %q", host, code, body)
		}
		b.mu.Lock()
		if len(b.hosts) != 1 || b.hosts[0] != host+":"+port {
			t.Errorf("%s: backend saw Host %v, want %q", host, b.hosts, host+":"+port)
		}
		b.mu.Unlock()
	}
	if code, body := get(hostB, hostA+":"+port); code != 421 || !strings.Contains(body, "odys-local-tls-proxy") {
		t.Errorf("cross Host: %d %q", code, body)
	}
	if code, body := get("other.odys.test", ""); code != 0 || !strings.Contains(body, "unrecognized name") {
		t.Errorf("unknown name: %d %q", code, body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Error("the port is still open after shutdown")
	}
	if strings.Contains(stderr.String(), "odys_session") {
		t.Error("stderr carries a header value")
	}
}

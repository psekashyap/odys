package liveworld

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// CP9-GATE-B-SOURCE-REPAIR, port-forward ownership. Historically Start
// returned only a URL and every kubectl port-forward lived as long as the
// caller's context: the deploy sequence's context (context.Background in
// arena-ctl) or the whole Gate-B run's. Six svc-000 forwards from traffic
// qualification had to be killed by hand after the V3 Gate-A deploy. A
// forward is now owned by the one operation that started it.

// fakeKubectl writes a stand-in kubectl that records its pid and then either
// announces a forward and stays alive, or stays alive without ever becoming
// ready.
func fakeKubectl(t *testing.T, ready bool) (binary, pidFile string) {
	t.Helper()
	dir := t.TempDir()
	pidFile = filepath.Join(dir, "pid")
	script := "#!/bin/sh\necho $$ > " + pidFile + "\n"
	if ready {
		script += "echo 'Forwarding from 127.0.0.1:34567 -> 8080'\n"
	}
	script += "exec sleep 300\n"
	binary = filepath.Join(dir, "kubectl")
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return binary, pidFile
}

func forwardPID(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}

			return pid
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in kubectl never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// startRetryingBusy retries only the ETXTBSY race between writing the
// stand-in binary and a concurrent fork elsewhere in the test process.
func startRetryingBusy(s kubectlPortForwardStarter) (string, func(), error) {
	for i := 0; ; i++ {
		url, release, err := s.Start(context.Background(), "arena-ep-1", "svc-000", 8080)
		if err == nil || i == 50 || !strings.Contains(err.Error(), "text file busy") {
			return url, release, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestReleaseStopsTheForwardUnderALongLivedContext: the caller's context is
// never cancelled (as in arena-ctl deploy), yet release stops and reaps the
// kubectl process before it returns, and repeating release is harmless.
func TestReleaseStopsTheForwardUnderALongLivedContext(t *testing.T) {
	binary, pidFile := fakeKubectl(t, true)
	starter := kubectlPortForwardStarter{binary: binary, contextName: "kind-test", startupTimeout: 5 * time.Second}

	url, release, err := startRetryingBusy(starter)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if url != "http://127.0.0.1:34567" || release == nil {
		t.Fatalf("url %q release %v", url, release != nil)
	}
	pid := forwardPID(t, pidFile)
	if !alive(pid) {
		t.Fatal("the forward is not running while in use")
	}

	release()
	if alive(pid) {
		t.Fatal("the kubectl port-forward outlived its release")
	}
	release()
}

// TestAForwardThatNeverBecomesReadyIsNotLeft: a startup timeout kills and
// reaps the process before Start returns its error.
func TestAForwardThatNeverBecomesReadyIsNotLeft(t *testing.T) {
	binary, pidFile := fakeKubectl(t, false)
	starter := kubectlPortForwardStarter{binary: binary, contextName: "kind-test", startupTimeout: 300 * time.Millisecond}

	_, release, err := startRetryingBusy(starter)
	if err == nil || release != nil {
		t.Fatalf("a forward that never became ready returned err=%v release=%v", err, release != nil)
	}
	if pid := forwardPID(t, pidFile); alive(pid) {
		t.Fatal("a forward that never became ready was left running")
	}
}

// countingResolver hands out releases and counts them.
type countingResolver struct {
	mu       sync.Mutex
	url      string
	issued   int
	released int
}

func (r *countingResolver) Resolve(context.Context, string, string) (string, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issued++

	return r.url, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.released++
	}, nil
}

// TestEveryProbeReleasesWhatItResolved: the semantic prober (readiness and
// traffic qualification) and the trace readback release their forward on
// every path, success or failure, instead of leaving it to the context.
func TestEveryProbeReleasesWhatItResolved(t *testing.T) {
	t.Parallel()
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()

	resolver := &countingResolver{url: server.URL}
	prober := readiness.HTTPProber{Client: server.Client(), Resolver: resolver}
	if err := prober.Probe(context.Background(), "arena-ep-1", "svc-000"); err != nil {
		t.Fatalf("probe: %v", err)
	}
	status = http.StatusInternalServerError
	if err := prober.Probe(context.Background(), "arena-ep-1", "svc-000"); err == nil {
		t.Fatal("a failing /work qualified")
	}
	if resolver.issued != 2 || resolver.released != 2 {
		t.Fatalf("issued %d released %d", resolver.issued, resolver.released)
	}

	store := tracesink.NewStore(0)
	sink := httptest.NewServer(tracesink.Handler(store))
	defer sink.Close()
	forward := &releasingForward{url: sink.URL}
	client := traceReadbackClient{starter: forward, client: sink.Client()}
	start := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	if _, err := client.Collect(context.Background(), "arena-ep-1", start, start.Add(time.Minute), time.Time{}); err != nil {
		t.Fatalf("collect: %v", err)
	}
	sink.Close()
	if _, err := client.Collect(context.Background(), "arena-ep-1", start, start.Add(time.Minute), time.Time{}); err == nil {
		t.Fatal("a readback from a closed sink succeeded")
	}
	if forward.started != 2 || forward.released != 2 {
		t.Fatalf("trace readback started %d released %d", forward.started, forward.released)
	}
}

type releasingForward struct {
	url               string
	started, released int
}

func (f *releasingForward) Start(context.Context, string, string, int) (string, func(), error) {
	f.started++

	return f.url, func() { f.released++ }, nil
}

// TestStartFailureReturnsNoRelease pins the contract every caller relies on.
func TestStartFailureReturnsNoRelease(t *testing.T) {
	t.Parallel()
	starter := kubectlPortForwardStarter{binary: "/nonexistent/kubectl", contextName: "kind-test", startupTimeout: time.Second}
	_, release, err := starter.Start(context.Background(), "arena-ep-1", "svc-000", 8080)
	if err == nil || release != nil {
		t.Fatalf("err=%v release=%v", err, release != nil)
	}
	var target *os.PathError
	_ = errors.As(err, &target)
}

// recordingRunner records kubectl invocations and answers one clusterIP.
type recordingRunner struct {
	calls  [][]string
	stdout string
	err    error
}

func (r *recordingRunner) Run(_ context.Context, args ...string) (kubectlResult, error) {
	r.calls = append(r.calls, append([]string(nil), args...))

	return kubectlResult{Stdout: []byte(r.stdout)}, r.err
}

// TestDatastoreAddressIsAReadOnlyServiceGet: the F4 datastore address is
// read by the live-world control plane with one read-only `get service`, and
// anything that is not an IP (a headless Service, garbage, an error) yields
// no address rather than a guess.
func TestDatastoreAddressIsAReadOnlyServiceGet(t *testing.T) {
	t.Parallel()
	r := &recordingRunner{stdout: "10.96.12.34\n"}
	ip, err := kubectlDatastoreAddressResolver{runner: r}.ClusterIP(context.Background(), "arena-ep-1", "ds-001")
	if err != nil || ip != "10.96.12.34" {
		t.Fatalf("ip %q err %v", ip, err)
	}
	if got := strings.Join(r.calls[0], " "); got != "get service ds-001 -n arena-ep-1 -o jsonpath={.spec.clusterIP}" {
		t.Fatalf("kubectl %q", got)
	}
	for _, bad := range []*recordingRunner{{stdout: "None"}, {stdout: ""}, {stdout: "10.96.0.1; rm"}, {err: errors.New("x")}} {
		if ip, err := (kubectlDatastoreAddressResolver{runner: bad}).ClusterIP(context.Background(), "arena-ep-1", "ds-001"); err == nil {
			t.Errorf("address %q accepted", ip)
		}
	}
	if _, err := (kubectlDatastoreAddressResolver{runner: r}).ClusterIP(context.Background(), "arena-ep-1", "ds-001 --all"); err == nil {
		t.Error("an injected service name reached kubectl")
	}
}

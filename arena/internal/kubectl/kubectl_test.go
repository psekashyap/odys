package kubectl

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

type scripted struct {
	calls [][]string
	out   map[string]string
	err   error
}

func (s *scripted) Run(_ context.Context, args ...string) (Result, error) {
	s.calls = append(s.calls, append([]string(nil), args...))

	return Result{Stdout: []byte(s.out[strings.Join(args, " ")])}, s.err
}

func adapter(t *testing.T, out map[string]string) (*Adapter, *scripted) {
	t.Helper()

	r := &scripted{out: out}
	a, err := New(r)
	if err != nil {
		t.Fatal(err)
	}

	return a, r
}

func TestExactArgumentsGenerated(t *testing.T) {
	a, r := adapter(t, nil)
	ctx := context.Background()

	_ = a.DeletePod(ctx, "arena-w1", "svc-a-abc")
	_ = a.SetImage(ctx, "arena-w1", "svc-a", "arena", "reg.example/arena/node@sha256:0123")
	_ = a.Annotate(ctx, "arena-w1", "svc-a", "arena.internal/x-1", `{"a":"b=c"}`)
	_, _ = a.ExecIn(ctx, "arena-w1", "svc-a-abc", "arena", "arena-node", "control", "inspect", `{"key":"k"}`)

	want := []string{
		"delete pod svc-a-abc -n arena-w1 --wait=false",
		"set image deployment/svc-a arena=reg.example/arena/node@sha256:0123 -n arena-w1",
		`annotate deployment/svc-a arena.internal/x-1={"a":"b=c"} --overwrite -n arena-w1`,
		`exec -n arena-w1 svc-a-abc -c arena -- arena-node control inspect {"key":"k"}`,
	}
	if len(r.calls) != len(want) {
		t.Fatalf("calls %v", r.calls)
	}
	for i, w := range want {
		if got := strings.Join(r.calls[i], " "); got != w {
			t.Errorf("call %d\n got %s\nwant %s", i, got, w)
		}
	}
}

func TestPodDeletionTargetsExactlyOnePodNeverASelector(t *testing.T) {
	a, r := adapter(t, nil)
	for _, bad := range []string{"", "-A", "--all", "pod,deploy", "a b", "svc-*", "../x", "UPPER", "a;b"} {
		if err := a.DeletePod(context.Background(), "ns", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("pod %q accepted: %v", bad, err)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("invalid input reached kubectl: %v", r.calls)
	}
}

func TestInvalidImageAndAnnotationRejected(t *testing.T) {
	a, r := adapter(t, nil)
	ctx := context.Background()
	for _, img := range []string{"", "-oops", "a b", "img;rm", "img\nx"} {
		if err := a.SetImage(ctx, "ns", "d", "c", img); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("image %q: %v", img, err)
		}
	}
	if err := a.Annotate(ctx, "ns", "d", "-bad", "v"); !errors.Is(err, ErrInvalidArgument) {
		t.Error("bad annotation key accepted")
	}
	if err := a.Annotate(ctx, "ns", "d", "ok/key", "a\nb"); !errors.Is(err, ErrInvalidArgument) {
		t.Error("multi-line annotation value accepted")
	}
	if len(r.calls) != 0 {
		t.Fatal("invalid input reached kubectl")
	}
}

func TestGetPodProjectionAndNotFound(t *testing.T) {
	a, _ := adapter(t, map[string]string{
		"get pod p1 -n ns --ignore-not-found -o json": `{"metadata":{"name":"p1","uid":"u-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}`,
		"get pod p2 -n ns --ignore-not-found -o json": ``,
		"get pod p3 -n ns --ignore-not-found -o json": `{"metadata":{"name":"p3","uid":"u-3","deletionTimestamp":"2026-01-01T00:00:00Z"},"status":{"phase":"Running"}}`,
	})
	ctx := context.Background()

	p, found, err := a.GetPod(ctx, "ns", "p1")
	if err != nil || !found || p.UID != "u-1" || !p.Ready || p.Terminating {
		t.Fatalf("%+v %v %v", p, found, err)
	}
	if _, found, err := a.GetPod(ctx, "ns", "p2"); err != nil || found {
		t.Fatalf("missing pod: %v %v", found, err)
	}
	if p, _, _ := a.GetPod(ctx, "ns", "p3"); !p.Terminating || p.Ready {
		t.Fatalf("terminating pod: %+v", p)
	}
}

func TestGetDeploymentProjection(t *testing.T) {
	a, _ := adapter(t, map[string]string{
		"get deployment d -n ns -o json": `{"metadata":{"annotations":{"a/b":"1"}},"spec":{"selector":{"matchLabels":{"z":"1","a":"2"}},"template":{"spec":{"containers":[{"name":"arena","image":"img:1"}]}}}}`,
	})
	d, err := a.GetDeployment(context.Background(), "ns", "d")
	if err != nil || d.Selector != "a=2,z=1" || d.Images["arena"] != "img:1" || d.Annotations["a/b"] != "1" {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestExecRunnerContextAndStderrPolicy(t *testing.T) {
	// An explicit context is refused when required but absent, before any
	// process is started.
	if _, err := (ExecRunner{RequireExplicitContext: true, Binary: "/nonexistent"}).Run(context.Background(), "get", "pods"); err == nil || !strings.Contains(err.Error(), "explicit kubectl context") {
		t.Fatalf("got %v", err)
	}
	// A failing process never leaks stderr into the error.
	res, err := (ExecRunner{Binary: "/bin/sh"}).Run(context.Background(), "-c", "echo SECRETDETAIL >&2; exit 3")
	if err == nil || strings.Contains(err.Error(), "SECRETDETAIL") || !strings.Contains(string(res.Stderr), "SECRETDETAIL") {
		t.Fatalf("stderr policy violated: %v %q", err, res.Stderr)
	}
}

// TestNoSecondKubernetesClientStack: the module has no Kubernetes client
// library and this package imports none.
func TestNoSecondKubernetesClientStack(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mod), "k8s.io/") {
		t.Fatal("go.mod pulls in a Kubernetes client library")
	}
	src, _ := os.ReadFile("kubectl.go")
	if strings.Contains(string(src), "k8s.io") || strings.Contains(string(src), "net/http") {
		t.Fatal("adapter imports a client stack")
	}
}

// ---- characterization of the shared primitive (behaviour arena-ctl relied on) ----

func TestInvokeCharacterization(t *testing.T) {
	ctx := context.Background()

	res, err := Invoke(ctx, Options{Binary: "/bin/echo", ContextName: "kind-x", RequireExplicitContext: true}, "get", "pods")
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "--context kind-x get pods" {
		t.Fatalf("context must be injected first: %q %v", res.Stdout, err)
	}

	res, err = Invoke(ctx, Options{Binary: "/bin/echo"}, "a")
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "a" {
		t.Fatalf("no context, none required: %q %v", res.Stdout, err)
	}

	var pre *PreflightError
	if _, err := Invoke(ctx, Options{Binary: "/bin/echo", RequireExplicitContext: true}, "a"); !errors.As(err, &pre) || err.Error() != "explicit kubectl context is required" {
		t.Fatalf("missing context: %v", err)
	}
	//nolint:staticcheck // the nil context is the case under test
	if _, err := Invoke(nil, Options{}, "a"); !errors.As(err, &pre) || err.Error() != "kubectl context is required" {
		t.Fatalf("nil context: %v", err)
	}

	res, err = InvokeWithStdin(ctx, Options{Binary: "/bin/cat", ContextName: "ignored"}, []byte("payload-on-stdin"))
	if err == nil {
		// cat receives "--context ignored" as a file argument and fails; the
		// point is that stdin is wired and args are prefixed.
		t.Fatalf("expected cat to reject the injected context arg, got %q", res.Stdout)
	}
	res, err = InvokeWithStdin(ctx, Options{Binary: "/bin/cat"}, []byte("payload-on-stdin"))
	if err != nil || string(res.Stdout) != "payload-on-stdin" {
		t.Fatalf("stdin: %q %v", res.Stdout, err)
	}

	res, err = Invoke(ctx, Options{Binary: "/bin/sh"}, "-c", "echo out; echo ERRTEXT >&2; exit 4")
	if err == nil || !strings.Contains(string(res.Stderr), "ERRTEXT") || !strings.Contains(string(res.Stdout), "out") {
		t.Fatalf("raw process error with captured streams expected: %v %q %q", err, res.Stdout, res.Stderr)
	}
}

func TestExecRunnerErrorPolicy(t *testing.T) {
	_, err := ExecRunner{Binary: "/bin/sh"}.Run(context.Background(), "-c", "echo LEAK >&2; exit 2")
	if err == nil || !strings.HasPrefix(err.Error(), "kubectl command failed: ") || strings.Contains(err.Error(), "LEAK") {
		t.Fatalf("%v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = ExecRunner{Binary: "/bin/sleep"}.Run(ctx, "5")
	if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "kubectl command canceled: ") {
		t.Fatalf("%v", err)
	}
}

func TestEnvAdapterIsAllowlistedAndExact(t *testing.T) {
	a, r := adapter(t, nil)
	ctx := context.Background()

	if err := a.SetEnv(ctx, "ns", "d", "arena-node", "ARENA_RUNTIME_CONTROL", "enabled"); err != nil {
		t.Fatal(err)
	}
	if err := a.UnsetEnv(ctx, "ns", "d", "arena-node", "ARENA_RUNTIME_CONTROL"); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveAnnotation(ctx, "ns", "d", "arena.internal/x"); err != nil {
		t.Fatal(err)
	}
	if err := a.RolloutStatus(ctx, "ns", "d", 90); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"set env deployment/d -c arena-node ARENA_RUNTIME_CONTROL=enabled -n ns",
		"set env deployment/d -c arena-node ARENA_RUNTIME_CONTROL- -n ns",
		"annotate deployment/d arena.internal/x- -n ns",
		"rollout status deployment/d -n ns --timeout=90s",
	}
	for i, w := range want {
		if got := strings.Join(r.calls[i], " "); got != w {
			t.Errorf("call %d\n got %s\nwant %s", i, got, w)
		}
	}

	// No arbitrary env injection.
	before := len(r.calls)
	for _, name := range []string{"PATH", "ARENA_REDIS_ADDR", "LD_PRELOAD", "ARENA_RUNTIME_CONTROL_PORT", "", "A=B"} {
		if err := a.SetEnv(ctx, "ns", "d", "c", name, "x"); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("env %q accepted: %v", name, err)
		}
	}
	for _, v := range []string{"", "a b", "x;y", "$(id)", strings.Repeat("a", 64)} {
		if err := a.SetEnv(ctx, "ns", "d", "c", "ARENA_RUNTIME_CONTROL", v); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("value %q accepted: %v", v, err)
		}
	}
	if len(r.calls) != before {
		t.Fatal("rejected input reached kubectl")
	}
}

func TestDeploymentEnvProjectionKeepsOnlyAllowlistedLiterals(t *testing.T) {
	a, _ := adapter(t, map[string]string{
		"get deployment d -n ns -o json": `{"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"spec":{"containers":[{"name":"c","image":"i","env":[
			{"name":"ARENA_RUNTIME_CONTROL","value":"enabled"},
			{"name":"ARENA_REDIS_ADDR","value":"secret-host:6379"},
			{"name":"MINIO_SECRET","valueFrom":{"secretKeyRef":{"name":"s","key":"k"}}}]}]}}}}`,
	})
	d, err := a.GetDeployment(context.Background(), "ns", "d")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Env["c"]) != 1 || d.Env["c"]["ARENA_RUNTIME_CONTROL"] != "enabled" {
		t.Fatalf("%+v", d.Env)
	}
}

func TestAdapterHasNoServiceOrExposeSurface(t *testing.T) {
	src, _ := os.ReadFile("kubectl.go")
	for _, banned := range []string{`"expose"`, `"service"`, `"port-forward"`, `"apply"`, `"create"`} {
		if strings.Contains(string(src), banned) {
			t.Errorf("adapter contains %s", banned)
		}
	}
}

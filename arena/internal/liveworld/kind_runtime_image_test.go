package liveworld

import (
	"context"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

type b1Runner struct {
	nodes        []string
	images       map[string]map[string]string
	calls        []string
	fail         string
	post         string
	sourceChange bool
	reads        map[string]int
	load         bool
}

func b1Fixture() (*b1Runner, kubernetesClusterIdentity, verifiedBuildProvenance) {
	return &b1Runner{nodes: []string{"arena-control-plane", "arena-worker"}, images: map[string]map[string]string{
		"arena-control-plane": {"unpredicted/import-name:build": gate07ArenaDigest},
		"arena-worker":        {"another:tag": gate07ArenaDigest},
	}, reads: map[string]int{}}, kubernetesClusterIdentity{"kind-arena", "kind-arena", "arena-uid"}, d22Valid(d22Request())
}

func (r *b1Runner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	call := binary + " " + strings.Join(args, " ")
	r.calls = append(r.calls, call)
	if strings.Contains(call, "aiops-cluster") {
		return nil, fmt.Errorf("cross-cluster operation")
	}
	if r.fail != "" && strings.Contains(call, r.fail) {
		return nil, fmt.Errorf("PRIVATE backend token")
	}
	switch {
	case strings.HasPrefix(call, "kind get kubeconfig"):
		return []byte("private kubeconfig"), nil
	case strings.Contains(call, "get namespace"):
		return []byte("arena-uid"), nil
	case strings.HasPrefix(call, "kind get nodes"), strings.Contains(call, "get nodes -o"):
		return []byte(strings.Join(r.nodes, "\n")), nil
	case strings.HasPrefix(call, "docker inspect"):
		return []byte("arena"), nil
	case strings.HasPrefix(call, "docker image save"):
		return nil, nil
	case strings.HasPrefix(call, "kind load"):
		if r.load {
			for _, node := range r.nodes {
				r.images[node]["loaded:unexpected"] = gate07ArenaDigest
			}
		}
		return nil, nil
	case binary == "docker" && len(args) > 6 && args[6] == "list":
		node := args[1]
		r.reads[node]++
		if r.sourceChange && r.reads[node] == 3 {
			for ref := range r.images[node] {
				r.images[node][ref] = "sha256:" + strings.Repeat("b", 64)
			}
		}
		out := "REF TYPE DIGEST SIZE PLATFORMS LABELS\n"
		for ref, digest := range r.images[node] {
			out += ref + " application/vnd.oci.image.manifest.v1+json " + digest + " 1 linux/amd64 -\n"
		}
		return []byte(out), nil
	case binary == "docker" && len(args) > 8 && args[6] == "tag":
		node, src, dst := args[1], args[7], args[8]
		if r.post != "missing" {
			r.images[node][dst] = r.images[node][src]
		}
		if r.post == "wrong" {
			r.images[node][dst] = "sha256:" + strings.Repeat("b", 64)
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected argv: %s", call)
}

func TestB1KindBinding(t *testing.T) {
	for _, scenario := range []string{"already", "bind", "no-source", "wrong-source", "wrong-destination", "second-node", "enumeration", "tag-error", "post-missing", "post-wrong", "source-changed", "load", "load-error", "wrong-target", "unresolved", "uid-mismatch", "membership", "coverage", "non-kind"} {
		t.Run(scenario, func(t *testing.T) {
			r, target, v := b1Fixture()
			required := v.RuntimeImageReference
			wantErr := true
			switch scenario {
			case "already":
				for _, n := range r.nodes {
					r.images[n][required] = gate07ArenaDigest
				}
				wantErr = false
			case "bind":
				wantErr = false
			case "no-source", "load", "load-error":
				r.images[r.nodes[0]] = map[string]string{}
				if scenario == "load" {
					r.load = true
					wantErr = false
				}
				if scenario == "load-error" {
					r.fail = "kind load"
				}
			case "wrong-source":
				r.images[r.nodes[0]] = map[string]string{"unpredicted/import-name:build": "sha256:" + strings.Repeat("b", 64)}
			case "wrong-destination":
				r.images[r.nodes[1]][required] = "sha256:" + strings.Repeat("b", 64)
			case "second-node":
				r.fail = "arena-worker ctr -n k8s.io images tag"
			case "enumeration":
				r.fail = "kind get nodes"
			case "tag-error":
				r.fail = "images tag"
			case "post-missing":
				r.post = "missing"
			case "post-wrong":
				r.post = "wrong"
			case "source-changed":
				r.sourceChange = true
			case "wrong-target":
				target.KubernetesCluster = "kind-aiops-cluster"
			case "unresolved":
				target.KubernetesCluster = "kind-"
			case "uid-mismatch":
				target.KubeSystemUID = "different-uid"
			case "membership":
				r.fail = "docker inspect"
			case "coverage":
				r.fail = "get nodes -o"
			case "non-kind":
				target.KubectlContext = "production"
				target.KubernetesCluster = "production"
				wantErr = false
			}
			p := kindRuntimeImagePreparer{runner: r}
			err := p.Prepare(context.Background(), target, v)
			if (err != nil) != wantErr {
				t.Fatalf("err=%v calls=%v", err, r.calls)
			}
			if err != nil && err.Error() != "prepare Kind runtime image failed" {
				t.Fatalf("diagnostic leak: %v", err)
			}
			calls := strings.Join(r.calls, "\n")
			if scenario == "already" && strings.Contains(calls, "images tag") {
				t.Fatal("unnecessary mutation")
			}
			if scenario == "non-kind" && len(r.calls) != 0 {
				t.Fatal("non-Kind dependencies")
			}
			if scenario == "wrong-destination" && (strings.Contains(calls, "images tag") || strings.Contains(calls, "kind load")) {
				t.Fatal("mutated conflicting destination")
			}
			if scenario == "wrong-target" || scenario == "unresolved" {
				if len(r.calls) != 0 {
					t.Fatal("ambiguous target reached backend")
				}
			}
			if scenario == "bind" || scenario == "load" || scenario == "already" {
				for _, n := range r.nodes {
					if r.images[n][required] != gate07ArenaDigest {
						t.Fatal("missing exact descriptor")
					}
				}
				r.calls = nil
				if err := p.Prepare(context.Background(), target, v); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(strings.Join(r.calls, "\n"), "images tag") {
					t.Fatal("replay mutated alias")
				}
			}
		})
	}
}

type b1PrepareFunc func(context.Context, kubernetesClusterIdentity, verifiedBuildProvenance) error

func (f b1PrepareFunc) Prepare(c context.Context, i kubernetesClusterIdentity, v verifiedBuildProvenance) error {
	return f(c, i, v)
}

func TestB1DeployBoundary(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			req := d22Request()
			h := d22New(d22Valid(req), nil)
			h.executor.runtimeImagePreparer = b1PrepareFunc(func(ctx context.Context, target kubernetesClusterIdentity, v verifiedBuildProvenance) error {
				if h.recorder.calls != 0 || h.applier.calls != 0 || h.provisioner.calls != 0 {
					t.Fatal("durable mutation before preparation")
				}
				if v.RuntimeImageReference != req.Profile.ArenaNodeImage {
					t.Fatal("identity changed")
				}
				*h.events = append(*h.events, "image")
				if fail {
					return fmt.Errorf("PRIVATE")
				}
				return nil
			})
			prepared, err := h.executor.Prepare(context.Background(), req)
			if fail {
				if err == nil || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal(err)
				}
				d22NoSideEffects(t, h)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(prepared.baselineManifestBytes), req.Profile.ArenaNodeImage) {
				t.Fatal("immutable reference changed")
			}
			if !reflect.DeepEqual((*h.events)[:2], []string{"verify", "image"}) {
				t.Fatalf("ordering %v", *h.events)
			}
		})
	}
}

func TestB1CanonicalReference(t *testing.T) {
	for _, repo := range []string{"arena-runtime", "library/arena-runtime", "docker.io/arena-runtime", "index.docker.io/library/arena-runtime", "docker.io/library/arena-runtime"} {
		ref, _, err := canonicalRuntimeReference(repo + "@" + gate07ArenaDigest)
		if err != nil || ref != "docker.io/library/arena-runtime@"+gate07ArenaDigest {
			t.Fatalf("%s %v", ref, err)
		}
	}
}

func TestB1DirectBoundedExecution(t *testing.T) {
	arg := "image;$(not-a-command)"
	r := execImagePreparationRunner{commandContext: func(ctx context.Context, binary string, args ...string) *exec.Cmd {
		if binary != "docker" || !reflect.DeepEqual(args, []string{"inspect", arg}) {
			t.Fatal("argv altered")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Minute {
			t.Fatal("missing bound")
		}
		return exec.CommandContext(ctx, "printf", "%s", args[1])
	}}
	out, err := r.Run(context.Background(), "docker", "inspect", arg)
	if err != nil || string(out) != arg {
		t.Fatalf("%q %v", out, err)
	}
	r.commandContext = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "head", "-c", "4194305", "/dev/zero")
	}
	if _, err := r.Run(context.Background(), "docker"); err == nil {
		t.Fatal("unbounded output")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Run(ctx, "docker"); err == nil {
		t.Fatal("ignored cancellation")
	}
}

type b1Observer struct {
	target kubernetesClusterIdentity
	events *[]string
}

func (o b1Observer) Observe(context.Context) (kubernetesClusterIdentity, error) {
	if o.events != nil {
		*o.events = append(*o.events, "target")
	}
	return o.target, nil
}

func TestB1BackendFailuresStopDeployment(t *testing.T) {
	for _, scenario := range []string{"second-node", "enumeration", "wrong-target", "unresolved", "success"} {
		t.Run(scenario, func(t *testing.T) {
			r, target, v := b1Fixture()
			switch scenario {
			case "second-node":
				r.fail = "arena-worker ctr -n k8s.io images tag"
			case "enumeration":
				r.fail = "kind get nodes"
			case "wrong-target":
				target.KubernetesCluster = "kind-aiops-cluster"
			case "unresolved":
				r.fail = "kind get kubeconfig"
			}
			h := d22New(v, nil)
			h.executor.clusterIdentityObserver = b1Observer{target: target, events: h.events}
			capacity := &fakeClusterCapacityVerifier{}
			h.executor.capacityVerifier = capacity
			h.executor.runtimeImagePreparer = b1PrepareFunc(func(ctx context.Context, observed kubernetesClusterIdentity, verified verifiedBuildProvenance) error {
				if capacity.calls != 1 || !reflect.DeepEqual(*h.events, []string{"verify", "target"}) {
					t.Fatal("preparation precedes verification, target or capacity")
				}
				if observed != target || verified != v {
					t.Fatal("authority changed")
				}
				return (kindRuntimeImagePreparer{runner: r}).Prepare(ctx, observed, verified)
			})
			_, err := h.executor.Prepare(context.Background(), d22Request())
			if scenario == "success" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("backend failure accepted")
			}
			d22NoSideEffects(t, h)
			if scenario == "second-node" && r.images[r.nodes[0]][v.RuntimeImageReference] != gate07ArenaDigest {
				t.Fatal("did not exercise partial preparation")
			}
		})
	}
}

func TestB1PrerequisitesPreventImagePreparation(t *testing.T) {
	for _, scenario := range []string{"provenance", "traffic", "capacity", "missing-provenance"} {
		t.Run(scenario, func(t *testing.T) {
			req := d22Request()
			h := d22New(d22Valid(req), nil)
			switch scenario {
			case "provenance":
				h.verifier.err = fmt.Errorf("private")
			case "traffic":
				req.Profile.TrafficImage = "other@" + gate07ArenaDigest
			case "capacity":
				h.executor.capacityVerifier = &fakeClusterCapacityVerifier{err: fmt.Errorf("capacity")}
			case "missing-provenance":
				h.executor.requireBuildProvenance = false
			}
			h.executor.runtimeImagePreparer = b1PrepareFunc(func(context.Context, kubernetesClusterIdentity, verifiedBuildProvenance) error {
				t.Fatal("image preparation before prerequisites")
				return nil
			})
			if _, err := h.executor.Prepare(context.Background(), req); err == nil {
				t.Fatal("accepted invalid prerequisite")
			}
			d22NoSideEffects(t, h)
		})
	}
}

func TestB1ProductionWiring(t *testing.T) {
	backend := productionDependencies().DeployBackend.(productionDeployBackend)
	executor := backend.executor.(deployExecutor)
	preparer, ok := executor.runtimeImagePreparer.(kindRuntimeImagePreparer)
	if !ok || preparer.runner == nil || !executor.requireBuildProvenance || !executor.requireClusterIdentity {
		t.Fatal("missing production preparation chain")
	}
}

package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// resourceFakeRunner answers the sampler's three read-only kubectl reads.
type resourceFakeRunner struct {
	mu        sync.Mutex
	calls     [][]string
	failNodes map[string]bool
	podsErr   error
	nodesErr  error
}

func (r *resourceFakeRunner) Run(_ context.Context, args ...string) (kubectlResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	r.mu.Unlock()
	switch {
	case len(args) >= 2 && args[0] == "get" && args[1] == "nodes":
		if r.nodesErr != nil {
			return kubectlResult{Stderr: []byte("forbidden")}, r.nodesErr
		}

		return kubectlResult{Stdout: []byte(`{"items":[{"metadata":{"name":"w1"}},{"metadata":{"name":"w2"}}]}`)}, nil
	case len(args) == 3 && args[1] == "--raw":
		node := strings.Split(args[2], "/")[4]
		if r.failNodes[node] {
			return kubectlResult{Stderr: []byte("Error from server (ServiceUnavailable)")}, errors.New("exit status 1")
		}
		ms := time.Now().UnixMilli()

		return kubectlResult{Stdout: []byte(fmt.Sprintf(`# TYPE container_cpu_usage_seconds_total counter
container_cpu_usage_seconds_total{container="arena-node",namespace="arena-ep-r4",pod="svc-000-a-%s"} 1.5 %d
container_cpu_usage_seconds_total{container="arena-node",namespace="arena-ep-other",pod="svc-000-a-b"} 9 %d
container_memory_working_set_bytes{container="arena-node",namespace="arena-ep-r4",pod="svc-000-a-%s"} 4096 %d
resource_scrape_error 0
`, node, ms, ms, node, ms))}, nil
	case len(args) >= 2 && args[1] == "pods":
		if r.podsErr != nil {
			return kubectlResult{}, r.podsErr
		}

		return kubectlResult{Stdout: []byte(`{"items":[{"metadata":{"name":"svc-000-a-w1","namespace":"arena-ep-r4","labels":{"app.kubernetes.io/name":"svc-000"}},
		  "spec":{"nodeName":"w1","containers":[{"name":"arena-node","resources":{"requests":{"cpu":"100m","memory":"128Mi"}}}]}}]}`)}, nil
	}

	return kubectlResult{}, fmt.Errorf("unexpected kubectl %v", args)
}

// Repair4: the sampler only reads (get nodes, get --raw the kubelet
// resource endpoint, get pods), keeps the episode namespace's readings,
// records per-node read failures as evidence and finishes with the pods'
// declared resources.
func TestRepair4ResourceSamplerReadsOnlyTheEpisodeNamespace(t *testing.T) {
	r := &resourceFakeRunner{failNodes: map[string]bool{"w2": true}}
	s, err := startEpisodeResourceSampling(context.Background(), r, "arena-ep-r4", time.Now, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	ev := s.Finish(context.Background())

	if ev.Namespace != "arena-ep-r4" || len(ev.Nodes) != 2 || len(ev.Rounds) < 2 || ev.NodesError != "" || ev.PodsError != "" {
		t.Fatalf("evidence %+v", ev)
	}
	for _, round := range ev.Rounds {
		if len(round.Fetches) != 2 {
			t.Fatalf("round %+v", round)
		}
		for _, f := range round.Fetches {
			switch f.Node {
			case "w1":
				if f.Error != "" || len(f.Samples) != 2 {
					t.Fatalf("w1 fetch %+v", f)
				}
				for _, smp := range f.Samples {
					if smp.Namespace != "arena-ep-r4" {
						t.Fatalf("another namespace's reading kept: %+v", smp)
					}
				}
			case "w2":
				if f.Error == "" || len(f.Samples) != 0 {
					t.Fatalf("a failed read carried samples: %+v", f)
				}
			}
		}
	}
	if len(ev.Pods) != 1 || ev.Pods[0].Workload != "svc-000" || *ev.Pods[0].Containers[0].CPURequestMilli != 100 {
		t.Fatalf("pods %+v", ev.Pods)
	}
	for _, c := range r.calls {
		if c[0] != "get" {
			t.Fatalf("the sampler issued a non-read kubectl command: %v", c)
		}
	}

	// Polling stopped with Finish.
	n := len(r.calls)
	time.Sleep(40 * time.Millisecond)
	if len(r.calls) != n {
		t.Fatal("the sampler kept polling after Finish")
	}
}

func TestRepair4ResourceSamplerRecordsFailuresAsEvidence(t *testing.T) {
	r := &resourceFakeRunner{nodesErr: errors.New("exit status 1")}
	s, err := startEpisodeResourceSampling(context.Background(), r, "arena-ep-r4", time.Now, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ev := s.Finish(context.Background())
	if ev.NodesError == "" || len(ev.Rounds) != 0 {
		t.Fatalf("a failed node list: %+v", ev)
	}

	r = &resourceFakeRunner{podsErr: errors.New("exit status 1")}
	s, err = startEpisodeResourceSampling(context.Background(), r, "arena-ep-r4", time.Now, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	ev = s.Finish(context.Background())
	if ev.PodsError == "" || len(ev.Pods) != 0 || len(ev.Rounds) == 0 {
		t.Fatalf("a failed pod read: %+v", ev)
	}

	// An undeployed session has no sampler.
	if _, err := (&EpisodeSession{}).StartResourceSampling(context.Background(), time.Now); !errors.Is(err, ErrEpisodeNotDeployed) {
		t.Fatalf("undeployed: %v", err)
	}
}

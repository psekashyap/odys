package liveworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/resourceusage"
)

// EpisodeResourceSampler is a running episode-scoped CPU/memory sampler.
// The caller owns it and must Finish or Stop it.
type EpisodeResourceSampler interface {
	// Finish stops polling, reads the namespace's pods (their declared
	// requests and limits) and returns everything read. It is evidence,
	// never a verdict: failures are recorded in it, not returned.
	Finish(ctx context.Context) resourceusage.Evidence
	// Stop ends polling without a result.
	Stop()
}

// maxResourceRounds caps the sampler's memory: at the default poll
// interval it is far beyond any episode's run.
const maxResourceRounds = 4000

// resourceReadTimeout bounds one kubectl read.
const resourceReadTimeout = 10 * time.Second

// kubeletResourceSampler polls every node's kubelet resource-metrics
// endpoint through the API server node proxy with the shared read-only
// kubectl runner, keeping the readings of the episode namespace only. It
// changes nothing in the cluster.
type kubeletResourceSampler struct {
	runner    kubectlRunner
	namespace string
	now       func() time.Time

	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	evidence resourceusage.Evidence
}

// StartResourceSampling starts the episode's CPU/memory sampler over the
// namespace (Factory-v4 evidence). It returns once the node list was read
// (or failed to be: that failure is recorded as evidence).
func (s *EpisodeSession) StartResourceSampling(ctx context.Context, now func() time.Time) (EpisodeResourceSampler, error) {
	if !s.deployed {
		return nil, ErrEpisodeNotDeployed
	}
	if s.deps.resourceReader == nil {
		return nil, fmt.Errorf("%w: no kubectl reader for the resource sampler", ErrEpisodeSession)
	}
	namespace := s.Namespace()
	if namespace == "" {
		return nil, fmt.Errorf("%w: no episode namespace to sample", ErrEpisodeSession)
	}

	return startEpisodeResourceSampling(ctx, s.deps.resourceReader, namespace, now, resourceusage.DefaultPollInterval)
}

func startEpisodeResourceSampling(
	ctx context.Context,
	runner kubectlRunner,
	namespace string,
	now func() time.Time,
	interval time.Duration,
) (*kubeletResourceSampler, error) {
	if ctx == nil || runner == nil || now == nil || namespace == "" || interval <= 0 {
		return nil, errors.New("resource sampler: context, runner, clock, namespace and interval are required")
	}
	s := &kubeletResourceSampler{
		runner:    runner,
		namespace: namespace,
		now:       now,
		done:      make(chan struct{}),
		evidence: resourceusage.Evidence{
			Namespace: namespace, PollInterval: interval, Started: now().UTC(),
			Rounds: []resourceusage.Round{}, Pods: []resourceusage.Pod{},
		},
	}

	nodes, err := s.readNodes(ctx)
	if err != nil {
		s.evidence.NodesError = err.Error()
		close(s.done)
		s.cancel = func() {}

		return s, nil
	}
	s.evidence.Nodes = nodes

	pollCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go s.run(pollCtx, interval)

	return s, nil
}

func (s *kubeletResourceSampler) readNodes(ctx context.Context) ([]string, error) {
	readCtx, cancel := context.WithTimeout(ctx, resourceReadTimeout)
	defer cancel()
	out, err := s.runner.Run(readCtx, "get", "nodes", "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w: %s", err, strings.TrimSpace(string(out.Stderr)))
	}

	return resourceusage.ParseNodeNames(out.Stdout)
}

func (s *kubeletResourceSampler) run(ctx context.Context, interval time.Duration) {
	defer close(s.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// poll reads every node once, concurrently, and records the round.
func (s *kubeletResourceSampler) poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	nodes := s.evidence.Nodes
	if len(s.evidence.Rounds) >= maxResourceRounds {
		s.evidence.Truncated = true
		s.mu.Unlock()

		return
	}
	s.mu.Unlock()

	round := resourceusage.Round{At: s.now().UTC(), Fetches: make([]resourceusage.NodeFetch, len(nodes))}
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			round.Fetches[i] = s.fetch(ctx, node)
		}(i, node)
	}
	wg.Wait()
	if ctx.Err() != nil {
		// A read cut short by Finish/Stop is not a collection failure.
		return
	}

	s.mu.Lock()
	s.evidence.Rounds = append(s.evidence.Rounds, round)
	s.mu.Unlock()
}

func (s *kubeletResourceSampler) fetch(ctx context.Context, node string) resourceusage.NodeFetch {
	readCtx, cancel := context.WithTimeout(ctx, resourceReadTimeout)
	defer cancel()
	f := resourceusage.NodeFetch{Node: node, Samples: []resourceusage.Sample{}}
	out, err := s.runner.Run(readCtx, "get", "--raw", "/api/v1/nodes/"+node+"/proxy/metrics/resource")
	if err != nil {
		f.Error = fmt.Sprintf("read: %v: %s", err, strings.TrimSpace(string(out.Stderr)))

		return f
	}
	samples, err := resourceusage.ParseExposition(out.Stdout, s.namespace)
	if err != nil {
		f.Error = err.Error()

		return f
	}
	f.Samples = samples

	return f
}

func (s *kubeletResourceSampler) stopPolling() {
	s.cancel()
	<-s.done
}

func (s *kubeletResourceSampler) Stop() { s.stopPolling() }

func (s *kubeletResourceSampler) Finish(ctx context.Context) resourceusage.Evidence {
	s.stopPolling()

	s.mu.Lock()
	ev := s.evidence
	s.mu.Unlock()

	readCtx, cancel := context.WithTimeout(ctx, resourceReadTimeout)
	defer cancel()
	out, err := s.runner.Run(readCtx, "get", "pods", "--namespace", s.namespace, "--output", "json")
	if err != nil {
		ev.PodsError = fmt.Sprintf("read pods: %v: %s", err, strings.TrimSpace(string(out.Stderr)))
	} else if pods, err := resourceusage.ParsePodList(out.Stdout, s.namespace); err != nil {
		ev.PodsError = err.Error()
	} else {
		ev.Pods = pods
	}
	ev.Finished = s.now().UTC()

	return ev
}

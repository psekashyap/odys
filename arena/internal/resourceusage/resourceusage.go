// Package resourceusage is the raw, episode-scoped container CPU and memory
// evidence of a live world, read from the kubelet resource-metrics endpoint
// (/metrics/resource, through the API server's node proxy).
//
// It is the one real CPU/memory source the arena runtime has: the arena
// Prometheus scrapes only the world's own arena-node application metrics
// (no cAdvisor, no kube-state-metrics, no process collector), and the
// observability stack is shared, so it is read here, from the operator side,
// without changing any cluster component.
//
// The endpoint reports, per running container (never the pod sandbox):
//
//	container_cpu_usage_seconds_total   cumulative CPU time, a counter that
//	                                    restarts from zero with the container
//	container_memory_working_set_bytes  working set (usage - inactive file),
//	                                    the kubelet's eviction signal
//
// each with the instant the kubelet's cAdvisor took the reading. This package
// only parses and carries that evidence; it decides nothing. Classification
// (OBSERVED / MISSING / COLLECTION_FAILED / NOT_APPLICABLE) and every derived
// rate is the evaluator's (internal/factory).
package resourceusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The two metrics read, exactly as the kubelet names them.
const (
	CPUMetric    = "container_cpu_usage_seconds_total"
	MemoryMetric = "container_memory_working_set_bytes"
)

// Source names the evidence source in records.
const Source = "kubelet /metrics/resource via the API server node proxy (cAdvisor container stats)"

// SourceStep is the resolution the source guarantees. The kubelet's cAdvisor
// refreshes container stats every housekeeping interval (10 s) with up to
// 100% jitter, so consecutive readings of a running container are at most
// 20 s apart. Measured on the kind-arena-day6 cluster on 2026-10-05: 330
// consecutive-reading gaps over 28 containers, min 10.0 s, mean 15.1 s,
// max 19.9 s. A completeness expectation for this source uses this step.
const SourceStep = 20 * time.Second

// DefaultPollInterval is how often the sampler reads every node: well under
// the 10 s minimum reading gap, so no reading is skipped.
const DefaultPollInterval = 5 * time.Second

// ErrMalformed reports evidence that does not parse.
var ErrMalformed = errors.New("resourceusage: malformed evidence")

// Sample is one kubelet reading of one container metric.
type Sample struct {
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Metric    string    `json:"metric"`
	Value     float64   `json:"value"`
	At        time.Time `json:"at"`
}

// NodeFetch is one read of one node's endpoint. Error is set when the read
// or its parse failed; a failed read carries no samples.
type NodeFetch struct {
	Node    string   `json:"node"`
	Error   string   `json:"error,omitempty"`
	Samples []Sample `json:"samples"`
}

// Round is one poll of every node.
type Round struct {
	At      time.Time   `json:"at"`
	Fetches []NodeFetch `json:"fetches"`
}

// Container is one pod container's declared resources. A nil field is a
// request or limit the container does not declare.
type Container struct {
	Name               string `json:"name"`
	CPURequestMilli    *int64 `json:"cpu_request_milli"`
	CPULimitMilli      *int64 `json:"cpu_limit_milli"`
	MemoryRequestBytes *int64 `json:"memory_request_bytes"`
	MemoryLimitBytes   *int64 `json:"memory_limit_bytes"`
}

// Pod is one pod of the episode namespace with its declared resources.
type Pod struct {
	Name string `json:"name"`
	// Workload is the pod's app.kubernetes.io/name label: the Deployment it
	// belongs to.
	Workload   string      `json:"workload"`
	Node       string      `json:"node"`
	Containers []Container `json:"containers"`
}

// Evidence is everything one episode's sampler read.
type Evidence struct {
	Namespace    string        `json:"namespace"`
	PollInterval time.Duration `json:"poll_interval"`
	Started      time.Time     `json:"started"`
	Finished     time.Time     `json:"finished"`
	Nodes        []string      `json:"nodes"`
	// NodesError is set when the node list could not be read: nothing was
	// polled.
	NodesError string  `json:"nodes_error,omitempty"`
	Rounds     []Round `json:"rounds"`
	// Truncated is set when the sampler stopped polling at its round cap.
	Truncated bool  `json:"truncated,omitempty"`
	Pods      []Pod `json:"pods"`
	// PodsError is set when the namespace's pods could not be read.
	PodsError string `json:"pods_error,omitempty"`
}

// ScrapeErrorMetric is the kubelet's own report that it failed to get
// container metrics for this read.
const ScrapeErrorMetric = "resource_scrape_error"

// ErrKubeletScrapeError reports a read in which the kubelet says its
// container stats could not be gathered.
var ErrKubeletScrapeError = errors.New("resourceusage: kubelet reports resource_scrape_error")

// ParseExposition reads the two container metrics of namespace from a
// kubelet text exposition. Every other metric and every other namespace is
// skipped. A line of either metric that does not parse, lacks a namespace,
// pod or container label, carries a non-finite or negative value, or has no
// reading timestamp is malformed: the whole read fails rather than yield a
// partial one. A read whose resource_scrape_error is not 0 failed, as does
// one that does not carry resource_scrape_error at all.
func ParseExposition(raw []byte, namespace string) ([]Sample, error) {
	var out []Sample
	scrapeReported := false
	for n, line := range bytes.Split(raw, []byte("\n")) {
		text := strings.TrimSpace(string(line))
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if f := strings.Fields(text); len(f) >= 2 && f[0] == ScrapeErrorMetric {
			if v, err := strconv.ParseFloat(f[1], 64); err != nil || v != 0 {
				return nil, fmt.Errorf("%w: %s", ErrKubeletScrapeError, f[1])
			}
			scrapeReported = true

			continue
		}
		metric := ""
		for _, m := range []string{CPUMetric, MemoryMetric} {
			if strings.HasPrefix(text, m) && len(text) > len(m) && (text[len(m)] == '{' || text[len(m)] == ' ') {
				metric = m
			}
		}
		if metric == "" {
			continue
		}
		bad := func(format string, args ...any) ([]Sample, error) {
			return nil, fmt.Errorf("%w: line %d: %s", ErrMalformed, n+1, fmt.Sprintf(format, args...))
		}
		labels, rest, err := parseLabels(text[len(metric):])
		if err != nil {
			return bad("%v", err)
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			return bad("want a value and a reading timestamp, got %q", rest)
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return bad("value %q", fields[0])
		}
		ms, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || ms <= 0 {
			return bad("timestamp %q", fields[1])
		}
		ns, pod, container := labels["namespace"], labels["pod"], labels["container"]
		if ns == "" || pod == "" {
			return bad("namespace/pod labels missing")
		}
		if ns != namespace {
			continue
		}
		out = append(out, Sample{Namespace: ns, Pod: pod, Container: container, Metric: metric, Value: value, At: time.UnixMilli(ms).UTC()})
	}
	if !scrapeReported {
		return nil, fmt.Errorf("%w: no %s line: not a complete kubelet resource read", ErrMalformed, ScrapeErrorMetric)
	}

	return out, nil
}

// parseLabels parses an optional {k="v",...} block, honouring the
// exposition escapes \\, \" and \n, and returns the rest of the line.
func parseLabels(s string) (map[string]string, string, error) {
	labels := map[string]string{}
	if !strings.HasPrefix(s, "{") {
		return labels, s, nil
	}
	i := 1
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			return nil, "", errors.New("unterminated label set")
		}
		if s[i] == '}' {
			return labels, s[i+1:], nil
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			return nil, "", errors.New("label without a value")
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		if i >= len(s) || s[i] != '"' {
			return nil, "", fmt.Errorf("label %q value is not quoted", key)
		}
		i++
		var v strings.Builder
		closed := false
		for i < len(s) {
			c := s[i]
			if c == '\\' && i+1 < len(s) {
				switch s[i+1] {
				case 'n':
					v.WriteByte('\n')
				default:
					v.WriteByte(s[i+1])
				}
				i += 2

				continue
			}
			if c == '"' {
				closed = true
				i++

				break
			}
			v.WriteByte(c)
			i++
		}
		if !closed {
			return nil, "", fmt.Errorf("label %q value is unterminated", key)
		}
		if _, dup := labels[key]; dup {
			return nil, "", fmt.Errorf("label %q repeated", key)
		}
		labels[key] = v.String()
	}
}

// podListProjection is the part of a Pod list this package reads.
type podListProjection struct {
	Items []struct {
		Metadata struct {
			Name      string            `json:"name"`
			Namespace string            `json:"namespace"`
			Labels    map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			NodeName   string `json:"nodeName"`
			Containers []struct {
				Name      string `json:"name"`
				Resources struct {
					Requests map[string]string `json:"requests"`
					Limits   map[string]string `json:"limits"`
				} `json:"resources"`
			} `json:"containers"`
		} `json:"spec"`
	} `json:"items"`
}

// WorkloadLabel is the label every arena-owned pod carries with the name of
// its Deployment.
const WorkloadLabel = "app.kubernetes.io/name"

// ParsePodList reads the pods of namespace and their declared container
// resources from a `kubectl get pods -o json` list. A pod of another
// namespace, or a quantity that does not parse, is malformed.
func ParsePodList(raw []byte, namespace string) ([]Pod, error) {
	var list podListProjection
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%w: pod list: %v", ErrMalformed, err)
	}
	out := make([]Pod, 0, len(list.Items))
	for _, item := range list.Items {
		if item.Metadata.Namespace != namespace || item.Metadata.Name == "" {
			return nil, fmt.Errorf("%w: pod %q of namespace %q in the list of %q", ErrMalformed, item.Metadata.Name, item.Metadata.Namespace, namespace)
		}
		p := Pod{Name: item.Metadata.Name, Workload: item.Metadata.Labels[WorkloadLabel], Node: item.Spec.NodeName}
		for _, c := range item.Spec.Containers {
			rc := Container{Name: c.Name}
			for _, q := range []struct {
				raw  map[string]string
				key  string
				dst  **int64
				conv func(string) (int64, error)
			}{
				{c.Resources.Requests, "cpu", &rc.CPURequestMilli, ParseCPUMilli},
				{c.Resources.Limits, "cpu", &rc.CPULimitMilli, ParseCPUMilli},
				{c.Resources.Requests, "memory", &rc.MemoryRequestBytes, ParseBytes},
				{c.Resources.Limits, "memory", &rc.MemoryLimitBytes, ParseBytes},
			} {
				s, ok := q.raw[q.key]
				if !ok {
					continue
				}
				v, err := q.conv(s)
				if err != nil {
					return nil, fmt.Errorf("%w: pod %s container %s %s %q: %v", ErrMalformed, p.Name, c.Name, q.key, s, err)
				}
				*q.dst = &v
			}
			p.Containers = append(p.Containers, rc)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

// ParseNodeNames reads the node names of a `kubectl get nodes -o json` list.
func ParseNodeNames(raw []byte) ([]string, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%w: node list: %v", ErrMalformed, err)
	}
	var out []string
	for _, item := range list.Items {
		if item.Metadata.Name == "" {
			return nil, fmt.Errorf("%w: node without a name", ErrMalformed)
		}
		out = append(out, item.Metadata.Name)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no nodes", ErrMalformed)
	}
	sort.Strings(out)

	return out, nil
}

// quantitySuffixes are the Kubernetes resource.Quantity suffixes.
var quantitySuffixes = []struct {
	suffix string
	factor *big.Rat
}{
	{"Ki", big.NewRat(1<<10, 1)}, {"Mi", big.NewRat(1<<20, 1)}, {"Gi", big.NewRat(1<<30, 1)},
	{"Ti", big.NewRat(1<<40, 1)}, {"Pi", big.NewRat(1<<50, 1)}, {"Ei", big.NewRat(1<<60, 1)},
	{"n", big.NewRat(1, 1_000_000_000)}, {"u", big.NewRat(1, 1_000_000)}, {"m", big.NewRat(1, 1000)},
	{"k", big.NewRat(1_000, 1)}, {"M", big.NewRat(1_000_000, 1)}, {"G", big.NewRat(1_000_000_000, 1)},
	{"T", big.NewRat(1_000_000_000_000, 1)}, {"P", big.NewRat(1_000_000_000_000_000, 1)},
	{"E", big.NewRat(1_000_000_000_000_000_000, 1)},
}

// parseQuantity parses a non-negative Kubernetes quantity into an exact
// rational number of base units.
func parseQuantity(s string) (*big.Rat, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty quantity")
	}
	num, factor := s, big.NewRat(1, 1)
	for _, q := range quantitySuffixes {
		if strings.HasSuffix(s, q.suffix) {
			num, factor = strings.TrimSuffix(s, q.suffix), q.factor

			break
		}
	}
	if num == "" || strings.Contains(num, "/") {
		return nil, fmt.Errorf("quantity %q", s)
	}
	r, ok := new(big.Rat).SetString(num)
	if !ok || r.Sign() < 0 {
		return nil, fmt.Errorf("quantity %q", s)
	}

	return r.Mul(r, factor), nil
}

// ceilInt64 rounds a non-negative rational up to an int64, as Kubernetes
// rounds a quantity up to its smallest unit.
func ceilInt64(r *big.Rat) (int64, error) {
	q, m := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, errors.New("quantity overflows")
	}

	return q.Int64(), nil
}

// ParseCPUMilli parses a CPU quantity ("100m", "0.5", "2") into
// millicores, rounded up.
func ParseCPUMilli(s string) (int64, error) {
	r, err := parseQuantity(s)
	if err != nil {
		return 0, err
	}

	return ceilInt64(r.Mul(r, big.NewRat(1000, 1)))
}

// ParseBytes parses a memory quantity ("128Mi", "1G", "1024") into bytes,
// rounded up.
func ParseBytes(s string) (int64, error) {
	r, err := parseQuantity(s)
	if err != nil {
		return 0, err
	}

	return ceilInt64(r)
}

// WorkloadOfPodName is the Deployment a pod name belongs to when no label
// says so: a Deployment pod is named <deployment>-<template hash>-<suffix>.
// A name that does not have that shape has no workload.
func WorkloadOfPodName(pod string) string {
	parts := strings.Split(pod, "-")
	if len(parts) < 3 {
		return ""
	}

	return strings.Join(parts[:len(parts)-2], "-")
}

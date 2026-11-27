package resourceusage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The parser reads a real kind v1.34 kubelet /metrics/resource capture
// (taken read-only from the arena-day6 cluster): only the two container
// metrics, only the asked namespace, with the kubelet's reading instants.
func TestParseExpositionReadsTheRealKubeletEndpoint(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "kubelet-metrics-resource-kind-v1.34.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseExposition(raw, "kube-system")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("kube-system readings %d, want 2 containers x 2 metrics: %+v", len(got), got)
	}
	for _, s := range got {
		if s.Namespace != "kube-system" || s.Pod == "" || s.Container == "" || s.At.IsZero() || s.Value <= 0 ||
			(s.Metric != CPUMetric && s.Metric != MemoryMetric) {
			t.Fatalf("reading %+v", s)
		}
	}
	// Pod-level and node-level series are never container readings.
	none, err := ParseExposition(raw, "arena-ep-absent")
	if err != nil || len(none) != 0 {
		t.Fatalf("another namespace: %v %+v", err, none)
	}
}

func TestParseExpositionRefusesBadReads(t *testing.T) {
	const ok = "resource_scrape_error 0\n"
	line := `container_cpu_usage_seconds_total{container="arena-node",namespace="arena-ep-1",pod="svc-000-7d9f8b6c4-abcde"} 1.5 1791219643280` + "\n"
	got, err := ParseExposition([]byte(line+ok), "arena-ep-1")
	if err != nil || len(got) != 1 || got[0].Value != 1.5 || !got[0].At.Equal(time.UnixMilli(1791219643280).UTC()) {
		t.Fatalf("valid read: %v %+v", err, got)
	}
	escaped := `container_memory_working_set_bytes{container="a\"b",namespace="arena-ep-1",pod="p-x-y"} 0 1791219643280` + "\n"
	if got, err := ParseExposition([]byte(escaped+ok), "arena-ep-1"); err != nil || got[0].Container != `a"b` || got[0].Value != 0 {
		t.Fatalf("escaped label / real zero: %v %+v", err, got)
	}
	for name, raw := range map[string]string{
		"kubelet scrape error": line + "resource_scrape_error 1\n",
		"truncated read":       line,
		"no timestamp":         strings.Replace(line, " 1791219643280", "", 1) + ok,
		"negative value":       strings.Replace(line, " 1.5 ", " -1 ", 1) + ok,
		"nan value":            strings.Replace(line, " 1.5 ", " NaN ", 1) + ok,
		"unterminated labels":  `container_cpu_usage_seconds_total{container="x 1 2` + "\n" + ok,
		"no pod label":         `container_cpu_usage_seconds_total{container="x",namespace="arena-ep-1"} 1 2` + "\n" + ok,
	} {
		if _, err := ParseExposition([]byte(raw), "arena-ep-1"); err == nil {
			t.Errorf("%s: accepted", name)
		} else if name == "kubelet scrape error" && !errors.Is(err, ErrKubeletScrapeError) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestQuantities(t *testing.T) {
	for in, want := range map[string]int64{"100m": 100, "0.5": 500, "2": 2000, "1": 1000, "250m": 250, "0": 0, "1500u": 2} {
		if got, err := ParseCPUMilli(in); err != nil || got != want {
			t.Errorf("cpu %q = %d %v, want %d", in, got, err, want)
		}
	}
	for in, want := range map[string]int64{"128Mi": 128 << 20, "1728Mi": 1728 << 20, "1Gi": 1 << 30, "1G": 1e9, "1024": 1024, "64k": 64000, "0": 0} {
		if got, err := ParseBytes(in); err != nil || got != want {
			t.Errorf("memory %q = %d %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "1/2", "abc", "12Qi"} {
		if _, err := ParseBytes(in); err == nil {
			t.Errorf("quantity %q accepted", in)
		}
	}
}

func TestParsePodListKeepsDeclaredResourcesOnly(t *testing.T) {
	raw := []byte(`{"items":[{"metadata":{"name":"svc-000-7d9f8b6c4-abcde","namespace":"arena-ep-1","labels":{"app.kubernetes.io/name":"svc-000"}},
	  "spec":{"nodeName":"w1","containers":[{"name":"arena-node","resources":{"requests":{"cpu":"100m","memory":"128Mi"}}}]}},
	 {"metadata":{"name":"arena-trace-sink-1-2","namespace":"arena-ep-1","labels":{"app.kubernetes.io/name":"arena-trace-sink"}},
	  "spec":{"nodeName":"w2","containers":[{"name":"arena-trace-sink","resources":{"requests":{"cpu":"100m","memory":"1728Mi"},"limits":{"memory":"1728Mi"}}}]}}]}`)
	pods, err := ParsePodList(raw, "arena-ep-1")
	if err != nil || len(pods) != 2 {
		t.Fatalf("%v %+v", err, pods)
	}
	svc := pods[1]
	c := svc.Containers[0]
	if svc.Workload != "svc-000" || svc.Node != "w1" || *c.CPURequestMilli != 100 || *c.MemoryRequestBytes != 128<<20 ||
		c.CPULimitMilli != nil || c.MemoryLimitBytes != nil {
		t.Fatalf("an undeclared limit was invented: %+v %+v", svc, c)
	}
	if l := pods[0].Containers[0]; l.MemoryLimitBytes == nil || *l.MemoryLimitBytes != 1728<<20 || l.CPULimitMilli != nil {
		t.Fatalf("declared limit: %+v", l)
	}
	if _, err := ParsePodList(raw, "arena-ep-2"); err == nil {
		t.Fatal("a pod of another namespace was accepted")
	}
}

func TestWorkloadOfPodName(t *testing.T) {
	for pod, want := range map[string]string{
		"svc-000-7d9f8b6c4-abcde":          "svc-000",
		"mq-rabbit-001-5c7d8f9b6-x2k9q":    "mq-rabbit-001",
		"arena-trace-sink-6f7c8d9b5-qwert": "arena-trace-sink",
		"bare":                             "",
	} {
		if got := WorkloadOfPodName(pod); got != want {
			t.Errorf("%s -> %q, want %q", pod, got, want)
		}
	}
}

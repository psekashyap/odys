package brainview_test

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// planeJSON serializes each plane of a view separately.
func planeJSON(t *testing.T, v brainview.BrainView) (logs, metrics, traces, kube string) {
	t.Helper()

	return mustJSON(t, v.Logs), mustJSON(t, v.Metrics), mustJSON(t, v.Traces), mustJSON(t, v.Kubernetes)
}

// The four-plane asymmetry: the callee's real identity is present in the
// trace plane as the emitting service of the callee's server span, whose
// parent is the caller's client span, and absent from logs and metrics even
// though the raw log lines and metric labels were given it under many keys.
func TestPlaneAsymmetryDependencyIdentityOnlyInTraces(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)
	logs, metrics, traces, _ := planeJSON(t, v)

	// 1. Real dependency identity is in the trace plane, as topology.
	var client, callee *brainview.Span
	for i := range v.Traces {
		switch v.Traces[i].SpanID {
		case spanClient:
			client = &v.Traces[i]
		case spanCallee:
			callee = &v.Traces[i]
		}
	}
	if client == nil || callee == nil {
		t.Fatal("client or callee span missing from trace plane")
	}
	if callee.Service != depService || callee.ParentSpanID != client.SpanID || client.Service != frontService || client.CallSlot != "c0" {
		t.Fatalf("trace plane does not carry the real edge %s -[c0]-> %s: client=%+v callee=%+v", frontService, depService, *client, *callee)
	}
	if !strings.Contains(traces, depService) {
		t.Fatal("trace plane over-sanitized: dependency identity absent")
	}

	// 2. and 3. The same identity is absent from logs and metrics.
	if strings.Contains(logs, depService) {
		t.Error("log plane leaks the callee identity")
	}
	if strings.Contains(metrics, depService) {
		t.Error("metric plane leaks the callee identity")
	}
	// 7. Nor did any trace attribute turn into a log field or metric label:
	// no URL, host or global resource attribute survived anywhere.
	for _, s := range []string{calleeURL, "server.address", "peer.service", "db.system", "messaging.destination", sentinelQueue, sentinelDatastore} {
		for name, plane := range map[string]string{"logs": logs, "metrics": metrics, "traces": traces} {
			if strings.Contains(plane, s) {
				t.Errorf("%s plane contains %q", name, s)
			}
		}
	}
}

// 5. Opaque service-local slots are present where the contract permits.
func TestOpaqueSlotsPresentInLogsMetricsAndTraces(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)
	logs, metrics, traces, _ := planeJSON(t, v)

	for _, want := range []string{`"call_slot":"c0"`, `"queue_slot":"q0"`, `"datastore_slot":"d0"`, `"kind":"postgres"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %s", want)
		}
	}
	for _, want := range []string{`"call_slot":"c0"`, `"queue_slot":"q0"`, `"datastore_slot":"d0"`, `"kind":"postgres"`} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics missing %s", want)
		}
	}
	for _, want := range []string{`"call_slot":"c0"`, `"queue_slot":"q0"`, `"datastore_slot":"d0"`} {
		if !strings.Contains(traces, want) {
			t.Errorf("traces missing %s", want)
		}
	}
}

// 6. The private slot -> real target mapping is not in the view: no record
// pairs a slot with its real target, and queue/datastore real names (which
// no plane may carry) appear nowhere. The only slot/identity link left is
// the frozen trace structure (client span slot -> child span service).
func TestPrivateSlotMappingAbsentFromBrainView(t *testing.T) {
	in, p := hostileInput(t)
	v, b := buildAndMarshal(t, in)

	for _, m := range p.truth.SlotMappings {
		for _, s := range m.Slots {
			for _, target := range s.Targets {
				for _, r := range v.Logs {
					if strings.Contains(mustJSON(t, r), target) {
						t.Errorf("log record carries target %q", target)
					}
				}
				for _, ms := range v.Metrics {
					if strings.Contains(mustJSON(t, ms), target) {
						t.Errorf("metric series carries target %q", target)
					}
				}
				for _, sp := range v.Traces {
					if sp.Service == target && (sp.CallSlot != "" || sp.QueueSlot != "" || sp.DatastoreSlot != "") {
						t.Errorf("one span pairs slot and target %q", target)
					}
				}
				if s.Slot[0] == 'q' || s.Slot[0] == 'd' {
					if strings.Contains(string(b), target) {
						t.Errorf("queue/datastore real name %q present in BrainView", target)
					}
				}
			}
		}
	}
}

// 4. Kubernetes is a typed runtime projection: no spec, image, env, volume,
// ConfigMap/Secret body, annotation (other than revision), arbitrary label or
// event/condition message text survives, and only the runtime facts remain.
func TestKubernetesProjectionExcludesRawObjectContent(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)
	_, _, _, kube := planeJSON(t, v)

	for _, s := range []string{
		sentinelEnv, sentinelSecret, sentinelConfig, sentinelImage, sentinelJournal, sentinelEventMsg,
		sentinelNamespace, sentinelFaultID, sentinelArm, sentinelDatastore, sentinelQueue, sentinelOwnership,
		"ARENA_RUNTIME_CONTROL", "arena-config", "arena-secret", "10.0.0.7", "10.1.0.1", "/etc/arena",
		"fault-controller", "last-applied", depService,
	} {
		if strings.Contains(kube, s) {
			t.Errorf("Kubernetes projection contains %q", s)
		}
	}

	if len(v.Kubernetes.Pods) != 1 || len(v.Kubernetes.Deployments) != 2 {
		t.Fatalf("pods=%d deployments=%d, want only the arena-owned workload (two Deployment reads)", len(v.Kubernetes.Pods), len(v.Kubernetes.Deployments))
	}
	pod := v.Kubernetes.Pods[0]
	c := pod.Containers[0]
	if pod.Workload != frontService || pod.Phase != "Running" || pod.Ready == nil || *pod.Ready ||
		c.RestartCount != 3 || c.State != "waiting" || c.StateReason != "CrashLoopBackOff" ||
		c.LastTerminationReason != "Error" || c.LastExitCode == nil || *c.LastExitCode != 2 {
		t.Errorf("pod runtime facts not projected: %+v %+v", pod, c)
	}
	d := v.Kubernetes.Deployments[1] // the faulted read; [0] is the revision before
	if d.Revision == nil || *d.Revision != 4 || d.DesiredReplicas == nil || *d.DesiredReplicas != 1 ||
		d.UnavailableReplicas != 1 || d.Available != "False" || d.ProgressingReason != "ReplicaSetUpdated" {
		t.Errorf("deployment runtime facts not projected: %+v", d)
	}
}

// Traces keep real identity even for a span the fixture did not poison: the
// trace plane is not sanitized merely because logs and metrics are.
func TestTracePlaneIsNotOverSanitized(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)

	services := map[string]bool{}
	for _, s := range v.Traces {
		services[s.Service] = true
	}
	if !services[frontService] || !services[depService] {
		t.Fatalf("trace services = %v, want both %s and %s", services, frontService, depService)
	}
}

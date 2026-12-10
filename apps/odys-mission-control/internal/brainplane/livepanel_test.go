package brainplane

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

const liveViewJSON = `{"window":{"start":"2026-12-10T10:00:00Z","end":"2026-12-10T10:05:00Z"},"metrics":[
{"name":"http_requests_total","service":"svc-000","status":"200","samples":[{"at":"2026-12-10T10:03:00Z","value":100},{"at":"2026-12-10T10:04:00Z","value":110},{"at":"2026-12-10T10:05:00Z","value":120}]},
{"name":"http_requests_total","service":"svc-000","status":"500","samples":[{"at":"2026-12-10T10:03:00Z","value":5},{"at":"2026-12-10T10:04:00Z","value":5},{"at":"2026-12-10T10:05:00Z","value":15}]},
{"name":"http_requests_total","service":"svc-001","status":"200","samples":[{"at":"2026-12-10T10:04:00Z","value":10},{"at":"2026-12-10T10:05:00Z","value":40}]},
{"name":"http_requests_total","service":"arena-trace-sink","status":"500","samples":[{"at":"2026-12-10T10:04:00Z","value":1},{"at":"2026-12-10T10:05:00Z","value":9}]}],
"kubernetes":{"pods":[{"observed_at":"2026-12-10T10:04:59Z","workload":"svc-001","pod":"svc-001-a","ready":false,"containers":[{"restart_count":1}]}]}}`

func TestLiveWorldMeasuresTheLastMinutePerApplicationService(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ep-0123456789abcdef0123")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"live-0001.brainview.json", "live-0002.brainview.json", "live-0002.brainview-5s.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(liveViewJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := newestLiveView(dir)
	if err != nil || filepath.Base(p) != "live-0002.brainview-5s.json" {
		t.Fatalf("newest view %q %v", p, err)
	}
	w, err := LiveWorld(p, "ep-0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Services) != 2 || len(w.Edges) != 0 {
		t.Fatalf("services %+v edges %+v (only svc-* services, no edges live)", w.Services, w.Edges)
	}
	a, b := w.Services[0], w.Services[1]
	if a.Service != "svc-000" || a.Requests != 20 || a.Errors != 10 || a.ErrorRate == nil || *a.ErrorRate != 0.5 || a.Symptoms[0] != "ERRORS_OBSERVED" {
		t.Fatalf("svc-000 over the last 60 s: %+v", a)
	}
	if b.Service != "svc-001" || b.Requests != 30 || b.Errors != 0 || b.Pods != 1 || b.PodsReady != 0 || b.Symptoms[0] != "PODS_NOT_READY" {
		t.Fatalf("svc-001: %+v", b)
	}
}

func TestLiveDecisionIsServedOnlyWhenItMatchesItsObservation(t *testing.T) {
	root := t.TempDir()
	ep := "ep-0123456789abcdef0123"
	dir := filepath.Join(root, ep, "0007")
	if err := os.MkdirAll(filepath.Join(dir, "brain"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := []byte(`{"schema":"odys.decision.v2","decision_id":"dec-0123456789abcdef01234567","outcome":{"selected_action_id":"a-1"},` +
		`"candidate_actions":[{"action_id":"a-1","kind":"terminate_db_connections"}]}`)
	sum := sha256.Sum256(rec)
	_ = os.WriteFile(filepath.Join(dir, "brain", "decision.json"), rec, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "OBSERVATION.json"), []byte(`{"brain":{"decision_sha256":"`+hex.EncodeToString(sum[:])+`"}}`), 0o600)
	d, ok := liveBrainDecision(root, ep, 7)
	if !ok || d.Seq != 7 {
		t.Fatalf("the sealed decision was not served: %+v", d)
	}
	if id, kind := decisionKind(d.Record); id != "dec-0123456789abcdef01234567" || kind != "terminate_db_connections" {
		t.Fatalf("decision %s kind %s", id, kind)
	}
	_ = os.WriteFile(filepath.Join(dir, "brain", "decision.json"), append(rec, ' '), 0o600)
	if _, ok := liveBrainDecision(root, ep, 7); ok {
		t.Fatal("a decision that does not match its observation's sha256 was served")
	}
	pol := filepath.Join(t.TempDir(), "remediation-policy.json")
	_ = os.WriteFile(pol, []byte(`{"schema":"odys.remediation-policy.v1","actions":{"terminate_db_connections":{"tier":"HIGH","ttl_s":300,"cooldown_s":1800,"blast_radius":{"max_pods":1}}}}`), 0o600)
	if p := actionPolicy(pol, "terminate_db_connections"); p == nil || p.Tier != "HIGH" || p.TTLS != 300 || p.CooldownS != 1800 || *p.MaxPods != 1 {
		t.Fatalf("policy %+v", p)
	}
}

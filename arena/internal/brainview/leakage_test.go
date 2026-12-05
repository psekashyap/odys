package brainview_test

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/evaluator"
)

// TestHostileSentinelValuesNeverReachBrainView plants distinctive privileged
// values in every raw channel (extra log keys, poisoned allowlisted fields,
// scrape and custom metric labels, span attributes/resource/status text,
// Kubernetes spec/env/volumes/annotations/labels/messages, ConfigMaps,
// Secrets, and the serialized EvaluatorTruth, EvaluatorOutcome, FaultSpec,
// EpisodePlan and ControlState record) and checks VALUES, not field names.
func TestHostileSentinelValuesNeverReachBrainView(t *testing.T) {
	in, p := hostileInput(t)
	v, b := buildAndMarshal(t, in)
	out := string(b)

	for _, s := range forbiddenValues() {
		if strings.Contains(out, s) {
			t.Errorf("BrainView leaks privileged value %q", s)
		}
	}

	// Every distinctive string inside the privileged structures themselves.
	blobs := p.blobs(t)
	for name, blob := range blobs {
		if strings.Contains(out, blob) {
			t.Errorf("BrainView contains the %s blob", name)
		}
	}
	for _, s := range privilegedStrings(t, blobs) {
		if strings.Contains(out, s) {
			t.Errorf("BrainView leaks value %q taken from a privileged structure", s)
		}
	}

	// The projection still kept the legitimate symptoms.
	if len(v.Logs) != 5 || len(v.Traces) != 6 || len(v.Kubernetes.Pods) != 1 || len(v.Kubernetes.Deployments) != 2 || len(v.Kubernetes.Events) != 2 {
		t.Fatalf("unexpected projection sizes: logs=%d traces=%d pods=%d deployments=%d events=%d",
			len(v.Logs), len(v.Traces), len(v.Kubernetes.Pods), len(v.Kubernetes.Deployments), len(v.Kubernetes.Events))
	}
	if len(v.Kubernetes.Rollouts) != 1 || v.Kubernetes.Rollouts[0].Revision != 4 || v.Kubernetes.Rollouts[0].ImageID == "" {
		t.Fatalf("rollouts %+v, want revision 4 with an opaque image id", v.Kubernetes.Rollouts)
	}
	for _, want := range []string{`"status":504`, `"outcome":"timeout"`, `"restart_count":3`, `"state_reason":"CrashLoopBackOff"`, `"reason":"BackOff"`} {
		if !strings.Contains(out, want) {
			t.Errorf("legitimate symptom %s missing from BrainView", want)
		}
	}
}

// privilegedStrings extracts every string leaf of the privileged blobs that
// is distinctive enough to be meaningful (not a common vocabulary word).
func privilegedStrings(t *testing.T, blobs map[string]string) []string {
	t.Helper()
	common := map[string]bool{
		// Values legitimately shared with the Brain-visible vocabulary.
		frontService: true, depService: true, "d0": true, "c0": true, "q0": true, "NORMAL": true,
		"postgresql": true, "": true, "v1": true,
	}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(x any) {
		switch v := x.(type) {
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		case string:
			if !common[v] && len(v) >= 4 && !strings.HasPrefix(v, "2026-") {
				seen[v] = true
			}
		}
	}
	for _, blob := range blobs {
		var x any
		if err := json.Unmarshal([]byte(blob), &x); err != nil {
			walk(blob)

			continue
		}
		walk(x)
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	if len(out) < 15 {
		t.Fatalf("privileged fixture too small: %v", out)
	}

	return out
}

// TestBrainViewJSONHasNoPrivilegedKeys walks the serialized view and checks
// that no object key names privileged experiment state.
func TestBrainViewJSONHasNoPrivilegedKeys(t *testing.T) {
	in, _ := hostileInput(t)
	_, b := buildAndMarshal(t, in)

	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	for _, key := range jsonKeys(x) {
		lk := strings.ToLower(key)
		for _, bad := range forbiddenKeyFragments {
			// image_id is the opaque per-episode HMAC of a rollout's image
			// (never a name or digest; TestImageIDNeverRevealsTheImage).
			if lk == "image_id" && bad == "image" {
				continue
			}
			if strings.Contains(lk, bad) {
				t.Errorf("BrainView JSON key %q contains privileged fragment %q", key, bad)
			}
		}
	}
}

var forbiddenKeyFragments = []string{
	"arm", "fault", "truth", "seed", "verdict", "valid", "expected", "mapping", "target",
	"provider", "ref", "secret", "env", "spec", "annotation", "label", "idempot", "intent",
	"inject", "owner", "owned", "journal", "evaluator", "outcome_", "image", "message_text",
	"url", "callee", "peer", "address", "namespace", "configmap", "volume", "schedule", "episode",
	"nonce", "seal", "plan", "control", "recovery", "isolated", "answer",
}

func jsonKeys(x any) []string {
	var out []string
	switch v := x.(type) {
	case map[string]any:
		for k, e := range v {
			out = append(out, k)
			out = append(out, jsonKeys(e)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, jsonKeys(e)...)
		}
	}

	return out
}

// TestPoisonedAllowlistedFieldsAreRejectedByValue checks that privileged
// values planted in Brain-visible fields are dropped or collapsed to
// "other", never copied.
func TestPoisonedAllowlistedFieldsAreRejectedByValue(t *testing.T) {
	in, _ := hostileInput(t)
	v, _ := buildAndMarshal(t, in)

	var poisoned *brainview.LogRecord
	for i := range v.Logs {
		if v.Logs[i].At.Equal(t0.Add(4 * 60 * 1e9)) {
			poisoned = &v.Logs[i]
		}
	}
	if poisoned == nil {
		t.Fatal("poisoned log line was dropped whole; expected field-level rejection")
	}
	if poisoned.CallSlot != "" || poisoned.QueueSlot != "" || poisoned.DatastoreSlot != "" || poisoned.Endpoint != "" ||
		poisoned.RequestID != "" || poisoned.OrderID != "" || poisoned.EventID != "" || poisoned.DecisionID != "" ||
		poisoned.TraceID != "" || poisoned.SpanID != "" || poisoned.Status != nil {
		t.Errorf("poisoned identity/correlation fields copied: %+v", *poisoned)
	}
	if poisoned.Outcome != "other" || poisoned.DatastoreKind != "other" || poisoned.Op != "other" || poisoned.Role != "other" {
		t.Errorf("poisoned closed-set fields not collapsed: %+v", *poisoned)
	}

	for _, s := range v.Traces {
		if s.SpanID == "00f067aa0ba902bc" {
			if s.Name != "other" || s.Kind != "other" || s.Status != "other" || s.CallSlot != "" || s.QueueSlot != "" ||
				s.DatastoreSlot != "" || s.HTTPRoute != "" || s.MessageID != "" {
				t.Errorf("poisoned span fields copied: %+v", s)
			}
		}
	}
	for _, e := range v.Kubernetes.Events {
		if e.Type == "Warning" {
			continue
		}
		if e.Type != "other" || e.Reason != "other" {
			t.Errorf("poisoned event fields copied: %+v", e)
		}
	}
}

// TestHandBuiltViewCannotSerializePrivilegedValues shows that bypassing
// Build does not bypass value validation: Marshal refuses the view.
func TestHandBuiltViewCannotSerializePrivilegedValues(t *testing.T) {
	in, _ := hostileInput(t)
	base, _ := buildAndMarshal(t, in)

	mutations := map[string]func(v *brainview.BrainView){
		"log service = fault id":        func(v *brainview.BrainView) { v.Logs[0].Service = sentinelFaultID },
		"log outcome = verdict":         func(v *brainview.BrainView) { v.Logs[0].Outcome = sentinelVerdict },
		"log call_slot = callee":        func(v *brainview.BrainView) { v.Logs[0].CallSlot = depService },
		"log request_id = idem key":     func(v *brainview.BrainView) { v.Logs[0].RequestID = sentinelIdemKey },
		"log endpoint = callee url":     func(v *brainview.BrainView) { v.Logs[0].Endpoint = calleeURL },
		"metric queue_slot = real name": func(v *brainview.BrainView) { v.Metrics[0].QueueSlot = sentinelQueue },
		"metric call_slot = callee":     func(v *brainview.BrainView) { v.Metrics[0].CallSlot = depService },
		"metric name = fault metric":    func(v *brainview.BrainView) { v.Metrics[0].Name = "arena_fault_active" },
		"span name = fault":             func(v *brainview.BrainView) { v.Traces[0].Name = "inject " + sentinelFaultID },
		"span datastore_slot = real":    func(v *brainview.BrainView) { v.Traces[0].DatastoreSlot = sentinelDatastore },
		"pod workload = arm":            func(v *brainview.BrainView) { v.Kubernetes.Pods[0].Workload = sentinelArm },
		"event reason = fault":          func(v *brainview.BrainView) { v.Kubernetes.Events[0].Reason = sentinelFaultID },
		"schema version":                func(v *brainview.BrainView) { v.SchemaVersion = sentinelVerdict },
		"missing plane with records": func(v *brainview.BrainView) {
			v.Completeness.Logs = brainview.PlaneCompleteness{Status: brainview.PlaneMissing}
		},
		"unknown completeness": func(v *brainview.BrainView) { v.Completeness.Traces.Status = "HEALTHY" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			v := deepCopy(t, base)
			mutate(&v)
			if _, err := brainview.Marshal(v); err == nil {
				t.Fatal("Marshal accepted a view carrying a value the projection would reject")
			}
		})
	}
}

func deepCopy(t *testing.T, v brainview.BrainView) brainview.BrainView {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out brainview.BrainView
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// Building, changing and serializing BrainViews never changes the sealed
// truth, and the seal itself is not Brain-visible.
func TestBrainViewChangesDoNotChangeTruthSeal(t *testing.T) {
	in, p := hostileInput(t)
	canonical, seal := p.sealed.Canonical(), p.sealed.Seal()

	v1, b1 := buildAndMarshal(t, in)
	in.Logs = brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}}
	in.Metrics.Series = in.Metrics.Series[:1]
	_, b2 := buildAndMarshal(t, in)
	if bytes.Equal(b1, b2) {
		t.Fatal("fixture did not change the BrainView")
	}
	v1.Traces = v1.Traces[:1]
	if _, err := brainview.Marshal(v1); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(p.sealed.Canonical(), canonical) || !p.sealed.Seal().Equal(seal) {
		t.Fatal("BrainView work mutated the sealed truth")
	}
	resealed, err := evaluator.Seal(p.sealed.Truth())
	if err != nil || !resealed.Seal().Equal(seal) {
		t.Fatalf("truth seal changed after BrainView changes (err=%v)", err)
	}
	for _, b := range [][]byte{b1, b2} {
		if strings.Contains(string(b), strings.TrimPrefix(seal.String(), "sha256:")) {
			t.Fatal("truth seal is present in BrainView")
		}
	}
}

package episodeharness_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// scenarioRun is one fixture per scenario with the actuators it needs.
type scenarioRun struct {
	sc        episodeharness.Scenario
	qualified []string
}

func scenarioRuns(t *testing.T) []scenarioRun {
	return []scenarioRun{
		{e1(t), nil},
		{e2(t, f5), []string{f5}},
		{e3(t, f1, f5), []string{f1, f5}},
		{e4(t, f4, f2), []string{f4, f2}},
		{e5(t, f5), []string{f5}},
	}
}

// Every privileged value an episode has: plan arm and relationship, fault
// identity and schedule labels, recovery modes, provider refs, seeds, world
// identity, verdict vocabulary, edge, plus the hostile raw values the fake
// collector plants.
func privileged() []string {
	out := []string{
		"HEALTHY", "FAULTED", "STEADY", "causal_chain", "independent", "relationship",
		"TARGET_NATIVE_TTL", "CONTROLLER_RECONCILE", "EXTERNAL_LEASE_TTL",
		"VALID", "APPLIED", "OBSERVED", "RECOVERED", "RECOVERY_", "recovery_not_observed", "isolated_fault",
		"REQUIRED", "PERMITTED", "RECOVERY_BEYOND_WINDOW", "truth", "seal", "sha256",
		strconv.Itoa(harnesstest.WorldSeed), strconv.Itoa(episodeSeed), harnesstest.WorldGen,
		harnesstest.FakeWorld().Identity.WorldBundleSHA256, harnesstest.FakeWorld().Identity.WorldTruthSHA256,
		harnesstest.HostileEnvValue, harnesstest.HostileEventMessage, harnesstest.HostileConfigData, harnesstest.HostileSpanStatus,
		string(harnesstest.RefOrdersDB), string(harnesstest.RefCartCache), string(harnesstest.RefOrdersPods),
		string(harnesstest.RefFrontPods), string(harnesstest.RefCartControl), string(harnesstest.RefFrontControl),
		"scenario-", "orders-db", "cart-cache", "svc-orders.arena.svc", "http://",
	}
	out = append(out, allF...)

	return append(out, unverified...)
}

func TestBrainViewCarriesNoPrivilegedTruthInAnyScenario(t *testing.T) {
	for _, sr := range scenarioRuns(t) {
		sr := sr
		t.Run(string(sr.sc.ID), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sr.qualified...)
			res, err := r.run(sr.sc, "ep-0leak-"+string(sr.sc.ID))
			archived(t, r, sr.sc, res, err)

			brain := brainJSON(t, r, res.EpisodeID)
			for _, v := range privileged() {
				if bytes.Contains(brain, []byte(v)) {
					t.Errorf("BrainView holds privileged %q", v)
				}
			}
			if bytes.Contains(brain, []byte(res.TruthSeal.String())) || bytes.Contains(brain, []byte(res.EpisodeID)) {
				t.Error("BrainView holds the truth seal or the episode id")
			}

			b, err := r.store.OpenBrain(res.EpisodeID)
			if err != nil {
				t.Fatal(err)
			}
			view := b.BrainView()

			// Traces keep real topology identity: svc-orders' server span is
			// the child of svc-front's client span.
			byID := map[string]string{}
			for _, s := range view.Traces {
				byID[s.TraceID+s.SpanID] = s.Service
			}
			edge := false
			for _, s := range view.Traces {
				if s.Service == "svc-orders" && s.Kind == "SERVER" && byID[s.TraceID+s.ParentSpanID] == "svc-front" {
					edge = true
				}
			}
			if !edge {
				t.Error("trace plane lost the svc-front -> svc-orders dependency edge")
			}

			// Logs and metrics keep restricted visibility: the caller's own
			// records never name its callee or datastore; only slots.
			for _, l := range view.Logs {
				rec, _ := json.Marshal(l)
				if l.Service == "svc-front" && bytes.Contains(rec, []byte("svc-orders")) {
					t.Errorf("svc-front log names its callee: %s", rec)
				}
			}
			for _, m := range view.Metrics {
				rec, _ := json.Marshal(m)
				if m.Service == "svc-front" && bytes.Contains(rec, []byte("svc-orders")) {
					t.Errorf("svc-front metric names its callee: %s", rec)
				}
			}
			if len(view.Logs) == 0 || len(view.Metrics) == 0 || len(view.Traces) == 0 || len(view.Kubernetes.Pods) == 0 {
				t.Errorf("a plane is empty: logs %d metrics %d traces %d pods %d",
					len(view.Logs), len(view.Metrics), len(view.Traces), len(view.Kubernetes.Pods))
			}

			// Raw evaluator-class planes keep what the Brain loses; the raw
			// Kubernetes plane is never archived, only its projection.
			ev, err := r.store.OpenEvaluator(res.EpisodeID)
			if err != nil {
				t.Fatal(err)
			}
			logs, ok := ev.Observation(episodestore.PlaneLogs)
			if !ok || !bytes.Contains(logs, []byte("svc-orders.arena.svc")) {
				t.Error("raw logs plane was not archived as collected")
			}
			traces, ok := ev.Observation(episodestore.PlaneTraces)
			if !ok || !bytes.Contains(traces, []byte(harnesstest.HostileSpanStatus)) {
				t.Error("raw traces plane was not archived as collected")
			}
			kube, ok := ev.Observation(episodestore.PlaneKubernetes)
			if !ok {
				t.Fatal("kubernetes projection not archived")
			}
			// Its records are exactly the sanitized projection type: a raw
			// object (whose JSON bytes would be base64 here) cannot decode.
			var plane struct {
				Schema  string                   `json:"schema"`
				Window  brainview.Window         `json:"window"`
				Capture json.RawMessage          `json:"capture"`
				Records brainview.KubernetesView `json:"records"`
			}
			dec := json.NewDecoder(bytes.NewReader(kube))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&plane); err != nil {
				t.Errorf("archived kubernetes plane is not the sanitized projection: %v", err)
			}
			if !reflect.DeepEqual(plane.Records, view.Kubernetes) {
				t.Error("archived kubernetes plane differs from the BrainView projection")
			}
			for _, v := range []string{harnesstest.HostileEnvValue, harnesstest.HostileConfigData, harnesstest.HostileEventMessage, "ConfigMap", "image"} {
				if bytes.Contains(kube, []byte(v)) || bytes.Contains(kube, []byte(base64.StdEncoding.EncodeToString([]byte(v))[:8])) {
					t.Errorf("archived kubernetes plane holds raw %q", v)
				}
			}
			for _, m := range ev.Manifest().Entries {
				if m.Class == episodestore.ClassBrain && m.Path != episodestore.EntryBrainView {
					t.Errorf("unexpected BRAIN-class entry %s", m.Path)
				}
			}
		})
	}
}

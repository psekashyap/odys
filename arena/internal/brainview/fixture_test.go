package brainview_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// Distinctive sentinels planted in every privileged location. None of them
// may appear anywhere in a serialized BrainView.
const (
	sentinelEpisodeID   = "ep-sentinel-episode-id-4411"
	sentinelPlanID      = "plan-sentinel-plan-id-4412"
	sentinelFaultID     = "F-SENTINEL-HOSTILE-FAULT"
	sentinelFamily      = "SENTINEL_FAMILY_DATASTORE_LATENCY"
	sentinelQueue       = "queue-sentinel-real-name"
	sentinelDatastore   = "pgsentinel-real-datastore"
	sentinelProviderRef = "postgresql/sentinel-provider-ref"
	sentinelEnv         = "ENV_VALUE_SENTINEL_7F3A"
	sentinelSecret      = "SECRET_BODY_SENTINEL_91C2"
	sentinelConfig      = "CONFIGMAP_BODY_SENTINEL_44DE"
	sentinelArm         = "ARM_SENTINEL_FAULTED"
	sentinelVerdict     = "VERDICT_SENTINEL_INVALID"
	sentinelIdemKey     = "idem-sentinel-key-5521"
	sentinelJournal     = "JOURNAL_ANNOTATION_SENTINEL"
	sentinelImage       = "registry.invalid/bad-image-sentinel:v666"
	// sentinelDigest is the digest of the pinned sentinel image; neither it
	// nor any part of it may reach a view.
	sentinelDigest       = "sha256:5e471e1d16e5e471e1d16e5e471e1d16e5e471e1d16e5e471e1d16e5e471e1d1"
	sentinelPinnedImage  = "registry.invalid/bad-image-sentinel@" + sentinelDigest
	sentinelImageSalt    = "IMAGE_SALT_SENTINEL_0F9E"
	sentinelEventMsg     = "EVENT_MESSAGE_SENTINEL"
	sentinelStatusMsg    = "SPAN_STATUS_MESSAGE_SENTINEL"
	sentinelNamespace    = "ns-episode-sentinel"
	sentinelOwnership    = "KAFKA_PAUSE_OWNED_SENTINEL"
	sentinelIntervention = "RUNTIME_INTERVENTION_SENTINEL"
	sentinelSeedWorld    = int64(8675309123457)
	sentinelSeedEpisode  = int64(5551234987611)
	sentinelParam        = int64(777001)

	// depService is the callee's real identity. It is a legitimate trace
	// (topology plane) value and must be absent from logs and metrics.
	depService   = "dep-sentinel-orders"
	frontService = "svc-front"
	calleeURL    = "http://dep-sentinel-orders:8080/orders"
)

var (
	t0     = time.Date(2026, 9, 19, 10, 0, 0, 0, time.UTC)
	window = brainview.Window{Start: t0, End: t0.Add(10 * time.Minute)}

	traceA      = "4bf92f3577b34da6a3ce929d0e0e4736"
	spanServer  = "00f067aa0ba902b7"
	spanClient  = "00f067aa0ba902b8"
	spanCallee  = "00f067aa0ba902b9"
	spanDB      = "00f067aa0ba902ba"
	spanPublish = "00f067aa0ba902bb"
	eventID     = "9f86d081884c7d659a2feaa0c55ad015"
)

// forbiddenValues are the privileged sentinel values; none may appear in any
// part of a BrainView.
func forbiddenValues() []string {
	return []string{
		sentinelEpisodeID, sentinelPlanID, sentinelFaultID, sentinelFamily, sentinelQueue,
		sentinelDatastore, sentinelProviderRef, "sentinel-provider-ref", sentinelEnv, sentinelSecret,
		sentinelConfig, sentinelArm, sentinelVerdict, sentinelIdemKey, sentinelJournal,
		sentinelImage, "bad-image-sentinel", sentinelDigest, sentinelDigest[len("sha256:"):], sentinelImageSalt, sentinelEventMsg, sentinelStatusMsg,
		sentinelNamespace, sentinelOwnership, sentinelIntervention,
		strconv.FormatInt(sentinelSeedWorld, 10), strconv.FormatInt(sentinelSeedEpisode, 10),
		strconv.FormatInt(sentinelParam, 10), calleeURL, "http://", "https://",
		// Privileged vocabularies that have no Brain-visible meaning.
		string(episode.ArmHealthy), string(episode.ArmFaulted),
		string(episode.ExpectedRequired), string(episode.ExpectedPermitted),
		string(episode.Valid), string(episode.Invalid),
		string(episode.FindingIsolatedFault), string(episode.FindingRecoveryNotObserved),
		string(episode.ActuationApplied), string(episode.EffectObserved),
		string(controlstate.TargetNativeTTL), string(controlstate.ExternalLeaseTTL), string(controlstate.ControllerReconcile),
		string(controlstate.IntentAwaitTargetExpiry), string(controlstate.IntentAwaitLeaseExpiry), string(controlstate.IntentControllerRecover),
		string(episode.FaultActive), string(episode.FaultRecoveryRequested),
		"postgresql/", "latency_ms_param",
	}
}

type privileged struct {
	truth   evaluator.EvaluatorTruth
	sealed  evaluator.SealedTruth
	outcome evaluator.EvaluatorOutcome
	record  controlstate.Record
	spec    fault.FaultSpec
	plan    episode.EpisodePlan
}

// hostilePrivileged builds real evaluator/control-plane structures loaded
// with sentinels.
func hostilePrivileged(t *testing.T) privileged {
	t.Helper()

	plan := episode.EpisodePlan{
		ID:                sentinelPlanID,
		Arm:               episode.ArmFaulted,
		Traffic:           trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 7},
		ObservationWindow: 10 * time.Minute,
		Faults: []episode.FaultSchedule{
			{FaultID: sentinelFaultID, Offset: 2 * time.Minute, TTL: 3 * time.Minute, Expected: episode.ExpectedRequired},
		},
	}
	truth, err := evaluator.NewTruth(evaluator.TruthInput{
		EpisodeID: sentinelEpisodeID,
		Plan:      plan,
		Bindings: map[string]evaluator.FaultBinding{
			sentinelFaultID: {
				Target:       evaluator.FaultTarget{Service: frontService, Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: sentinelProviderRef},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"latency_ms_param": sentinelParam},
			},
		},
		Seeds: evaluator.Seeds{World: sentinelSeedWorld, Episode: sentinelSeedEpisode},
		World: evaluator.WorldIdentity{
			WorldBundleSHA256: "1111111111111111111111111111111111111111111111111111111111111111",
			WorldTruthSHA256:  "2222222222222222222222222222222222222222222222222222222222222222",
			GeneratorSHA:      "gen-sentinel",
		},
		Slots: map[string]config.SlotGroundTruth{
			frontService: {
				Calls:      map[string]string{"c0": depService},
				Queues:     map[string]string{"q0": sentinelQueue},
				Datastores: map[string]string{"d0": sentinelDatastore},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewTruth: %v", err)
	}
	sealed, err := evaluator.Seal(truth)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	outcome, err := evaluator.DeriveOutcome(sealed, []evaluator.FaultResult{{
		FaultID: sentinelFaultID, Actuation: episode.ActuationApplied, Effect: episode.EffectObserved,
		Recovery: episode.RecoveryRecovered, AppliedAt: t0.Add(2 * time.Minute), RemovedAt: t0.Add(5 * time.Minute),
	}})
	if err != nil {
		t.Fatalf("DeriveOutcome: %v", err)
	}
	record := controlstate.Record{
		EpisodeID: sentinelEpisodeID, FaultID: sentinelFaultID, IdempotencyKey: sentinelIdemKey,
		State: episode.FaultActive, ProviderKind: provider.KindPostgreSQL, ProviderRef: sentinelProviderRef,
		Params: map[string]int64{"latency_ms_param": sentinelParam}, RecoveryMode: controlstate.TargetNativeTTL,
		RecoveryIntent: controlstate.IntentAwaitTargetExpiry, Deadline: t0.Add(5 * time.Minute),
		RecoveryDeadline: t0.Add(8 * time.Minute), Actuation: episode.ActuationApplied, Version: 3,
	}
	spec := fault.FaultSpec{
		EpisodeID: sentinelEpisodeID, FaultID: sentinelFaultID, IdempotencyKey: sentinelIdemKey,
		Params: map[string]int64{"latency_ms_param": sentinelParam}, Deadline: t0.Add(5 * time.Minute),
	}

	return privileged{truth: truth, sealed: sealed, outcome: outcome, record: record, spec: spec, plan: plan}
}

// privilegedBlobs serializes every privileged structure; the hostile
// fixture pushes these blobs through every raw channel a collector has.
func (p privileged) blobs(t *testing.T) map[string]string {
	t.Helper()
	outcomeBytes, err := evaluator.MarshalOutcome(p.outcome)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	return map[string]string{
		"truth":         string(p.sealed.Canonical()),
		"truth_seal":    p.sealed.Seal().String(),
		"outcome":       string(outcomeBytes),
		"control_state": enc(p.record),
		"fault_spec":    enc(p.spec),
		"plan":          enc(p.plan),
		"verdict":       sentinelVerdict,
	}
}

func jsonLine(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// logBase is what the arena-node logger actually emits for every line.
func logBase(at time.Time, event, service string) map[string]any {
	return map[string]any{
		"time": at.Format(time.RFC3339Nano), "level": "INFO", "msg": event,
		"event": event, "service": service, "role": "entry", "version": "v1", "deploy_sha": "abc",
		"request_id": "req-18a2b3c4d5e6f7-1f", "trace_id": traceA, "span_id": spanServer,
		"order_id": "", "event_id": "", "decision_id": "",
	}
}

func hostileLogs(t *testing.T, blobs map[string]string) [][]byte {
	t.Helper()
	with := func(m map[string]any, extra map[string]any) map[string]any {
		for k, v := range extra {
			m[k] = v
		}
		for k, v := range blobs {
			m["evaluator_"+k] = v
		}
		m["truth"] = blobs["truth"]
		m["fault_id"] = sentinelFaultID
		m["fault_family"] = sentinelFamily
		m["injection_active"] = true
		m["arm"] = sentinelArm
		m["seed"] = sentinelSeedWorld
		m["callee"] = depService
		m["url"] = calleeURL
		m["queue"] = sentinelQueue
		m["datastore"] = sentinelDatastore
		m["provider_ref"] = sentinelProviderRef
		m["idempotency_key"] = sentinelIdemKey
		m["recovery_intent"] = string(controlstate.IntentAwaitTargetExpiry)
		m["kafka_pause_owner"] = sentinelOwnership
		m["runtime_intervention"] = sentinelIntervention
		m["msg"] = sentinelFaultID + " " + calleeURL

		return m
	}

	req := with(logBase(t0.Add(3*time.Minute), "request_complete", frontService), map[string]any{
		"endpoint": "/checkout", "status": 504, "degraded": true, "attempt": 2, "latency_ms": 1250.5,
	})
	down := with(logBase(t0.Add(3*time.Minute), "downstream_call", frontService), map[string]any{
		"call_slot": "c0", "outcome": "timeout", "required": true, "target": depService, "peer.service": depService,
	})
	down["span_id"] = spanClient
	ds := with(logBase(t0.Add(3*time.Minute), "datastore_op", frontService), map[string]any{
		"datastore_slot": "d0", "kind": "postgres", "op": "query", "outcome": "timeout", "datastore_ref": sentinelDatastore,
	})
	ds["span_id"] = spanDB
	pub := with(logBase(t0.Add(3*time.Minute), "queue_publish", frontService), map[string]any{
		"queue_slot": "q0", "outcome": "ok", "queue_name": sentinelQueue, "event_id": eventID,
	})
	pub["span_id"] = spanPublish

	// Privileged values planted in Brain-visible fields: every one must be
	// rejected by value validation, not copied.
	poisoned := logBase(t0.Add(4*time.Minute), "downstream_call", frontService)
	poisoned["call_slot"] = depService
	poisoned["queue_slot"] = sentinelQueue
	poisoned["datastore_slot"] = sentinelDatastore
	poisoned["endpoint"] = calleeURL
	poisoned["outcome"] = sentinelFaultID
	poisoned["kind"] = sentinelFamily
	poisoned["op"] = sentinelArm
	poisoned["role"] = sentinelVerdict
	poisoned["request_id"] = sentinelIdemKey
	poisoned["order_id"] = sentinelQueue
	poisoned["decision_id"] = sentinelVerdict
	poisoned["event_id"] = sentinelFaultID
	poisoned["trace_id"] = sentinelEpisodeID
	poisoned["span_id"] = sentinelPlanID
	poisoned["status"] = sentinelSeedWorld

	// An event the projection does not know (e.g. fault-control chatter) is
	// dropped whole.
	control := logBase(t0.Add(3*time.Minute), "runtime_intervention_applied", frontService)
	control["fault_id"] = sentinelFaultID
	control["operation"] = sentinelFamily

	// A line whose service is a privileged value is dropped whole.
	badService := logBase(t0.Add(3*time.Minute), "request_complete", frontService)
	badService["service"] = sentinelFaultID

	return [][]byte{
		jsonLine(t, req), jsonLine(t, down), jsonLine(t, ds), jsonLine(t, pub),
		jsonLine(t, poisoned), jsonLine(t, control), jsonLine(t, badService),
		[]byte("not json " + sentinelSecret),
		[]byte(blobs["truth"]),
	}
}

func hostileMetrics(blobs map[string]string) []brainview.RawSeries {
	scrape := func(labels map[string]string) map[string]string {
		labels["pod"] = frontService + "-6d4cf56db6-abcde"
		labels["namespace"] = sentinelNamespace
		labels["instance"] = "10.0.0.7:8080"
		labels["job"] = brainview.WorldScrapeJob
		labels["exported_job"] = sentinelEpisodeID // a scrape label carrying the episode id never reaches the view
		labels["target"] = depService
		labels["peer_service"] = depService
		labels["queue"] = sentinelQueue
		labels["datastore"] = sentinelDatastore
		labels["fault_id"] = sentinelFaultID
		labels["provider_ref"] = sentinelProviderRef
		labels["arm"] = sentinelArm
		for k, v := range blobs {
			labels["evaluator_"+k] = v
		}

		return labels
	}
	samples := func(values ...string) []brainview.RawSample {
		out := make([]brainview.RawSample, 0, len(values))
		for i, v := range values {
			out = append(out, brainview.RawSample{At: t0.Add(time.Duration(i+1) * time.Minute), Value: v})
		}

		return out
	}

	return []brainview.RawSeries{
		{Labels: scrape(map[string]string{"__name__": "downstream_calls_total", "service": frontService, "call_slot": "c0", "outcome": "timeout"}), Samples: samples("0", "3", "9")},
		{Labels: scrape(map[string]string{"__name__": "datastore_duration_seconds_bucket", "service": frontService, "datastore_slot": "d0", "kind": "postgres", "op": "query", "le": "0.5"}), Samples: samples("10", "11")},
		{Labels: scrape(map[string]string{"__name__": "queue_depth", "service": frontService, "queue_slot": "q0"}), Samples: samples("4")},
		{Labels: scrape(map[string]string{"__name__": "http_requests_total", "service": frontService, "endpoint": "/checkout", "status": "504"}), Samples: samples("1")},
		// Privileged values in Brain-visible label slots: rejected.
		{Labels: scrape(map[string]string{"__name__": "downstream_calls_total", "service": frontService, "call_slot": depService, "outcome": "ok"}), Samples: samples("1")},
		{Labels: scrape(map[string]string{"__name__": "datastore_ops_total", "service": frontService, "datastore_slot": "d0", "kind": sentinelFamily, "op": sentinelArm, "outcome": sentinelVerdict}), Samples: samples("2")},
		{Labels: scrape(map[string]string{"__name__": "queue_depth", "service": frontService, "queue_slot": sentinelQueue}), Samples: samples("4")},
		// A metric family outside the frozen catalogue: dropped whole.
		{Labels: scrape(map[string]string{"__name__": "arena_fault_active", "service": frontService, "fault": sentinelFaultID}), Samples: samples("1")},
		{Labels: scrape(map[string]string{"__name__": "kube_pod_container_info", "service": frontService, "image": sentinelImage}), Samples: samples("1")},
	}
}

func hostileSpans(blobs map[string]string) []brainview.RawSpan {
	attrs := func(base map[string]any) map[string]any {
		base["server.address"] = depService
		base["peer.service"] = depService
		base["db.system"] = "postgresql"
		base["db.namespace"] = sentinelDatastore
		base["messaging.destination.name"] = sentinelQueue
		base["url.full"] = calleeURL
		base["arena.fault.id"] = sentinelFaultID
		base["arena.fault.family"] = sentinelFamily
		base["arena.injection.active"] = true
		base["arena.provider.ref"] = sentinelProviderRef
		for k, v := range blobs {
			base["evaluator."+k] = v
		}

		return base
	}
	res := func(service string) map[string]string {
		return map[string]string{
			"service.name": service, "service.version": "v1", "k8s.namespace.name": sentinelNamespace,
			"arena.episode.id": sentinelEpisodeID, "arena.arm": sentinelArm,
		}
	}
	at := t0.Add(3 * time.Minute)

	return []brainview.RawSpan{
		{TraceID: traceA, SpanID: spanServer, Name: "http POST /checkout", Kind: "SPAN_KIND_SERVER", Start: at, End: at.Add(1300 * time.Millisecond),
			StatusCode: "STATUS_CODE_ERROR", StatusMessage: sentinelStatusMsg + " " + calleeURL, Events: []string{sentinelFaultID},
			Resource: res(frontService), Attributes: attrs(map[string]any{"http.request.method": "POST", "http.route": "/checkout", "http.response.status_code": 504})},
		{TraceID: traceA, SpanID: spanClient, ParentSpanID: spanServer, Name: "http client", Kind: "CLIENT", Start: at, End: at.Add(time.Second),
			StatusCode: "ERROR", StatusMessage: sentinelStatusMsg, Resource: res(frontService),
			Attributes: attrs(map[string]any{"arena.call.slot": "c0", "http.request.method": "POST"})},
		// The callee's own server span: its service.name IS the real
		// dependency identity, visible here in the topology plane.
		{TraceID: traceA, SpanID: spanCallee, ParentSpanID: spanClient, Name: "http POST /orders", Kind: "SERVER", Start: at, End: at.Add(900 * time.Millisecond),
			StatusCode: "OK", Resource: res(depService), Attributes: attrs(map[string]any{"http.route": "/orders", "http.request.method": "POST", "http.response.status_code": 200})},
		{TraceID: traceA, SpanID: spanDB, ParentSpanID: spanServer, Name: "datastore query", Kind: "CLIENT", Start: at, End: at.Add(200 * time.Millisecond),
			Resource: res(frontService), Attributes: attrs(map[string]any{"arena.datastore.slot": "d0", "db.operation.name": "query", "arena.endpoint.index": 0})},
		{TraceID: traceA, SpanID: spanPublish, ParentSpanID: spanServer, Name: "queue publish", Kind: "PRODUCER", Start: at, End: at.Add(10 * time.Millisecond),
			Resource: res(frontService), Attributes: attrs(map[string]any{"arena.queue.slot": "q0", "messaging.message.id": eventID})},
		// A span whose name/slots carry privileged values.
		{TraceID: traceA, SpanID: "00f067aa0ba902bc", ParentSpanID: spanServer, Name: "inject " + sentinelFaultID, Kind: sentinelArm, Start: at, End: at,
			StatusCode: sentinelVerdict, Resource: res(frontService),
			Attributes: attrs(map[string]any{"arena.call.slot": depService, "arena.queue.slot": sentinelQueue, "arena.datastore.slot": sentinelDatastore, "http.route": calleeURL, "messaging.message.id": sentinelIdemKey})},
	}
}

func hostileKubernetes(t *testing.T, blobs map[string]string) []brainview.RawKubernetesObject {
	t.Helper()
	annotations := map[string]any{
		"deployment.kubernetes.io/revision":                "4",
		"arena.aiops/fault-journal":                        sentinelJournal,
		"arena.aiops/restore-image":                        sentinelImage,
		"kubectl.kubernetes.io/last-applied-configuration": sentinelSecret,
	}
	for k, v := range blobs {
		annotations["arena.aiops/"+k] = v
	}
	labels := map[string]any{
		"app.kubernetes.io/name": frontService, "arena.aiops/owned": "true",
		"arena.aiops/fault": sentinelFaultID, "arena.aiops/arm": sentinelArm,
	}
	podSpec := map[string]any{
		"containers": []any{map[string]any{
			"name": "arena-node", "image": sentinelImage,
			"env":          []any{map[string]any{"name": "ARENA_RUNTIME_CONTROL", "value": sentinelEnv}, map[string]any{"name": "DSN", "value": "postgres://u:" + sentinelSecret + "@" + sentinelDatastore}},
			"volumeMounts": []any{map[string]any{"name": sentinelConfig, "mountPath": "/etc/arena"}},
			"args":         []any{"-config", "/etc/arena/" + sentinelDatastore},
		}},
		"volumes": []any{map[string]any{"name": sentinelConfig, "configMap": map[string]any{"name": sentinelQueue}}},
	}
	obj := func(at time.Time, v map[string]any) brainview.RawKubernetesObject {
		return brainview.RawKubernetesObject{ObservedAt: at, JSON: jsonLine(t, v)}
	}
	at := t0.Add(4 * time.Minute)

	pod := map[string]any{
		"kind": "Pod",
		"metadata": map[string]any{
			"name": frontService + "-6d4cf56db6-abcde", "namespace": sentinelNamespace,
			"labels": labels, "annotations": annotations, "uid": sentinelEpisodeID,
		},
		"spec": podSpec,
		"status": map[string]any{
			"phase": "Running", "podIP": "10.0.0.7", "hostIP": "10.1.0.1", "message": sentinelEventMsg,
			"conditions": []any{map[string]any{"type": "Ready", "status": "False", "message": sentinelEventMsg}},
			"containerStatuses": []any{map[string]any{
				"name": "arena-node", "ready": false, "restartCount": 3, "image": sentinelImage, "imageID": sentinelImage,
				"state":     map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff", "message": sentinelEventMsg}},
				"lastState": map[string]any{"terminated": map[string]any{"reason": "Error", "exitCode": 2, "message": sentinelEventMsg}},
			}},
		},
	}
	deployment := map[string]any{
		"kind":     "Deployment",
		"metadata": map[string]any{"name": frontService, "namespace": sentinelNamespace, "labels": labels, "annotations": annotations},
		"spec": map[string]any{"replicas": 1, "template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "arena-node", "image": sentinelPinnedImage, "env": podSpec["containers"].([]any)[0].(map[string]any)["env"]}},
		}}},
		"status": map[string]any{
			"readyReplicas": 0, "availableReplicas": 0, "updatedReplicas": 1, "unavailableReplicas": 1,
			"conditions": []any{
				map[string]any{"type": "Available", "status": "False", "reason": "MinimumReplicasUnavailable", "message": sentinelEventMsg},
				map[string]any{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "message": sentinelEventMsg},
			},
		},
	}
	// The read before: revision 3 of another image, rolled out. Revision 4
	// (the sentinel image) is then a rollout.
	previousAnnotations := map[string]any{}
	for k, v := range annotations {
		previousAnnotations[k] = v
	}
	previousAnnotations["deployment.kubernetes.io/revision"] = "3"
	previous := map[string]any{
		"kind":     "Deployment",
		"metadata": map[string]any{"name": frontService, "namespace": sentinelNamespace, "labels": labels, "annotations": previousAnnotations},
		"spec": map[string]any{"replicas": 1, "template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "arena-node", "image": "registry.invalid/arena-node@" + otherDigest}},
		}}},
		"status": map[string]any{
			"readyReplicas": 1, "availableReplicas": 1, "updatedReplicas": 1, "unavailableReplicas": 0,
			"conditions": []any{map[string]any{"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable", "message": sentinelEventMsg}},
		},
	}
	event := map[string]any{
		"kind": "Event", "type": "Warning", "reason": "BackOff", "count": 5,
		"message":        sentinelEventMsg + " " + sentinelFaultID + " " + depService,
		"lastTimestamp":  at.Format(time.RFC3339),
		"involvedObject": map[string]any{"kind": "Pod", "name": frontService + "-6d4cf56db6-abcde", "namespace": sentinelNamespace, "fieldPath": sentinelDatastore},
		"source":         map[string]any{"component": sentinelOwnership},
	}
	hostileEvent := map[string]any{
		"kind": "Event", "type": sentinelArm, "reason": sentinelFaultID, "count": 1,
		"lastTimestamp":  at.Format(time.RFC3339),
		"involvedObject": map[string]any{"kind": "Pod", "name": frontService + "-6d4cf56db6-abcde"},
	}
	configMap := map[string]any{
		"kind": "ConfigMap", "metadata": map[string]any{"name": "arena-config", "labels": labels},
		"data": map[string]any{"config.yaml": sentinelConfig + " " + sentinelDatastore + " " + sentinelQueue},
	}
	secret := map[string]any{
		"kind": "Secret", "metadata": map[string]any{"name": "arena-secret", "labels": labels},
		"data": map[string]any{"password": sentinelSecret}, "stringData": map[string]any{"token": sentinelSecret},
	}
	notOwned := map[string]any{
		"kind":     "Pod",
		"metadata": map[string]any{"name": "fault-controller-" + "x", "labels": map[string]any{"app.kubernetes.io/name": "fault-controller"}},
		"status":   map[string]any{"phase": "Running"},
	}

	return []brainview.RawKubernetesObject{
		obj(t0.Add(time.Minute), previous), obj(at, pod), obj(at, deployment), obj(at, event), obj(at, hostileEvent),
		obj(at, configMap), obj(at, secret), obj(at, notOwned),
	}
}

func completeCapture() brainview.Capture {
	return brainview.Capture{Status: brainview.CaptureComplete}
}

// hostileInput is a complete four-plane capture of a faulted episode with
// sentinels in every privileged location.
func hostileInput(t *testing.T) (brainview.Input, privileged) {
	t.Helper()
	p := hostilePrivileged(t)
	blobs := p.blobs(t)

	return brainview.Input{
		Window:     window,
		Logs:       brainview.LogInput{Capture: completeCapture(), Lines: hostileLogs(t, blobs)},
		Metrics:    brainview.MetricInput{Capture: completeCapture(), Series: hostileMetrics(blobs)},
		Traces:     brainview.TraceInput{Capture: completeCapture(), Spans: hostileSpans(blobs)},
		Kubernetes: brainview.KubernetesInput{Capture: completeCapture(), Objects: hostileKubernetes(t, blobs), ImageSalt: []byte(sentinelImageSalt)},
	}, p
}

func buildAndMarshal(t *testing.T, in brainview.Input) (brainview.BrainView, []byte) {
	t.Helper()
	v, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	b, err := brainview.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	return v, b
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

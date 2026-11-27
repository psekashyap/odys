package production

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// NF-ADM: a revision-3 pilot authority (and only revision 3) may admit any
// of the nine families, each through a fully validated wave binding.

// nfAdmBinding is a valid schedule binding of each family the pilot did not
// admit (DB_LOCK_CONTENTION through wave1, the other five through wave1NF).
func nfAdmBinding(family string) map[string]any {
	receipt := func(signal string) map[string]any {
		return map[string]any{"affected_signal": signal, "min_affected_ops": 10, "min_affected_fraction": 0.5}
	}
	b := map[string]map[string]any{
		"POD_CRASH_RESTART": {"actuator_id": "F-POD-CRASH", "provider_kind": "kubernetes", "operation": "kubernetes.pod_crash",
			"expected_experimental_condition": "POD_CRASH_RESTART", "target_rule": TargetRuleSyncCalledSingleReplica,
			"ladder": []any{map[string]any{"pod_count": 1}}, "effect_receipt": receipt("crashed_path_ops")},
		"BAD_DEPLOY": {"actuator_id": "F-BAD-DEPLOY", "provider_kind": "kubernetes", "operation": "kubernetes.image_swap",
			"expected_experimental_condition": "BAD_DEPLOY_IMAGE_REGRESSION", "target_rule": TargetRuleSyncCalledSingleReplica,
			"ladder": []any{map[string]any{"bad_variant": 1, "restore_on_recover": 1}}, "effect_receipt": receipt("bad_image_ops")},
		"KAFKA_CONSUMER_SLOWDOWN": {"actuator_id": "F-KAFKA-CONSUMER-SLOWDOWN", "provider_kind": "kafka", "operation": "kafka.fetch_pause",
			"expected_experimental_condition": "KAFKA_CONSUMER_SLOWDOWN_FETCH_PAUSE", "target_rule": TargetRuleKafkaConsumer,
			"ladder": []any{map[string]any{"partition": -1}}, "effect_receipt": receipt("fetch_held_polls")},
		"RABBIT_CONSUMER_SLOWDOWN": {"actuator_id": "F-RABBIT-CONSUMER-SLOWDOWN", "provider_kind": "rabbitmq", "operation": "rabbitmq.consumer_slowdown",
			"expected_experimental_condition": "RABBIT_CONSUMER_SLOWDOWN_HANDLER_DELAY", "target_rule": TargetRuleRabbitConsumer,
			"ladder": []any{map[string]any{"delay_ms": 200}, map[string]any{"delay_ms": 500}}, "effect_receipt": receipt("consumer_delayed_messages")},
		"MINIO_LATENCY": {"actuator_id": "F-MINIO-LATENCY", "provider_kind": "minio", "operation": "minio.latency",
			"expected_experimental_condition": "MINIO_LATENCY_CLIENT_PATH", "target_rule": TargetRuleMinIOSlotExercised,
			"ladder":           []any{map[string]any{"latency_ms": 50}, map[string]any{"latency_ms": 200}},
			"timeout_boundary": "latency_ms + the service's worst healthy execution latency < every in-world caller's call timeout",
			"effect_receipt":   receipt("client_path_delayed_ops")},
		"DB_LOCK_CONTENTION": {"actuator_id": "F-PG-LOCK-CONTENTION", "provider_kind": "postgresql", "operation": "postgres.held_lock",
			"expected_experimental_condition": "PG_LOCK_CONTENTION", "target_rule": TargetRulePostgresContention,
			"ladder": []any{map[string]any{"hold_ms": 240000, "lock_rows": 1}}, "effect_receipt": receipt("lock_waiting_ops")},
	}[family]
	b["family"], b["wave"] = family, 1

	return b
}

// nfAdmSix are the six families revision 2 never admits.
var nfAdmSix = []string{"POD_CRASH_RESTART", "DB_LOCK_CONTENTION", "BAD_DEPLOY", "KAFKA_CONSUMER_SLOWDOWN", "RABBIT_CONSUMER_SLOWDOWN", "MINIO_LATENCY"}

// nfAdmEntry returns the actuator_families entry of family.
func nfAdmEntry(t *testing.T, m map[string]any, family string) map[string]any {
	t.Helper()
	for _, x := range m["actuator_families"].([]any) {
		if e := x.(map[string]any); e["family"] == family {
			return e
		}
	}
	t.Fatalf("no actuator family %s", family)

	return nil
}

// nfAdmit admits family with binding b (nil: admitted with no binding).
func nfAdmit(t *testing.T, m map[string]any, family string, b map[string]any) {
	t.Helper()
	e := nfAdmEntry(t, m, family)
	e["pilot_admitted"] = true
	delete(e, "not_admitted_reason")
	if b != nil {
		e["schedule_binding"] = b
	} else {
		delete(e, "schedule_binding")
	}
}

// nfUnadmit withdraws family's admission (with a reason, no binding).
func nfUnadmit(t *testing.T, m map[string]any, family string) {
	t.Helper()
	e := nfAdmEntry(t, m, family)
	e["pilot_admitted"] = false
	e["not_admitted_reason"] = "not admitted by this test authority"
	delete(e, "schedule_binding")
}

func nfAdmRev2Raw(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(mustLoadPilot(t).Raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// Revision 2 admits exactly the three pilot families: a valid binding of
// any other family is refused, while the same edit under revision 3
// validates (the refusal is the revision's, not the binding's).
func TestNFAdmRevision2RefusesEveryNonPilotFamily(t *testing.T) {
	for _, fam := range nfAdmSix {
		t.Run(fam, func(t *testing.T) {
			edit := func(m map[string]any) { nfAdmit(t, m, fam, nfAdmBinding(fam)) }
			_, err := DecodePilot(nfAdmRev2Raw(t, edit), EmbeddedNovelty)
			if !errors.Is(err, ErrInvalidAuthority) || !strings.Contains(err.Error(), "the pilot admits exactly") {
				t.Fatalf("revision 2 admitted %s: %v", fam, err)
			}
			s, err := DecodePilot(rev3Raw(t, "nf-case-0", 0, 2, edit), EmbeddedNovelty)
			if err != nil {
				t.Fatalf("revision 3 refused a valid %s binding: %v", fam, err)
			}
			if b, ok := s.Authority.Family(fam); !ok || b.Family != fam {
				t.Fatalf("revision 3 %s not admitted: %+v", fam, b)
			}
		})
	}
	// Revision 2 still refuses withdrawing a pilot family.
	if _, err := DecodePilot(nfAdmRev2Raw(t, func(m map[string]any) { nfUnadmit(t, m, "REDIS_SLOW") }), EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
		t.Fatalf("revision 2 withdrew REDIS_SLOW: %v", err)
	}
	// The embedded revision-2 authority still loads and judges wave-1 only.
	a := mustLoadPilot(t).Authority
	if j := a.WorldJudge(pilotTestRuntime); j.NineFamily || j.Authority.CampaignID != a.CampaignID || j.Runtime != pilotTestRuntime {
		t.Fatalf("revision-2 judge %+v", j)
	}
}

// All nine families admitted at once validate under revision 3.
func TestNFAdmRevision3AdmitsAllNine(t *testing.T) {
	s, err := DecodePilot(rev3Raw(t, "nf-case-0", 0, 2, func(m map[string]any) {
		for _, fam := range nfAdmSix {
			nfAdmit(t, m, fam, nfAdmBinding(fam))
		}
	}), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, x := range s.Authority.Actuators {
		if _, ok := s.Authority.Family(x.Family); ok {
			n++
		}
	}
	if n != 9 || !s.Authority.WorldJudge(pilotTestRuntime).NineFamily {
		t.Fatalf("%d admitted / judge %+v", n, s.Authority.WorldJudge(pilotTestRuntime))
	}
}

func TestNFAdmRevision3Refusals(t *testing.T) {
	type edit func(t *testing.T, m map[string]any)
	with := func(fam string, mut func(b map[string]any)) edit {
		return func(t *testing.T, m map[string]any) {
			b := nfAdmBinding(fam)
			mut(b)
			nfAdmit(t, m, fam, b)
		}
	}
	rung := func(b map[string]any, i int) map[string]any { return b["ladder"].([]any)[i].(map[string]any) }
	cases := map[string]edit{
		"admitted with no binding": func(t *testing.T, m map[string]any) { nfAdmit(t, m, "POD_CRASH_RESTART", nil) },
		"admitted wave-1 family with no binding": func(t *testing.T, m map[string]any) {
			nfAdmit(t, m, "DB_LOCK_CONTENTION", nil)
		},
		"non-admitted with a binding": func(t *testing.T, m map[string]any) {
			nfAdmEntry(t, m, "BAD_DEPLOY")["schedule_binding"] = nfAdmBinding("BAD_DEPLOY")
		},
		"non-admitted with no reason": func(t *testing.T, m map[string]any) {
			nfAdmEntry(t, m, "BAD_DEPLOY")["not_admitted_reason"] = " "
		},
		"wrong actuator":            with("POD_CRASH_RESTART", func(b map[string]any) { b["actuator_id"] = "F-BAD-DEPLOY" }),
		"binding of another family": with("BAD_DEPLOY", func(b map[string]any) { b["family"] = "POD_CRASH_RESTART" }),
		"wrong provider kind":       with("MINIO_LATENCY", func(b map[string]any) { b["provider_kind"] = "redis" }),
		"wrong target rule":         with("KAFKA_CONSUMER_SLOWDOWN", func(b map[string]any) { b["target_rule"] = TargetRuleRabbitConsumer }),
		"wave-1 rule on NF family":  with("MINIO_LATENCY", func(b map[string]any) { b["target_rule"] = TargetRuleRedisSlotExercised }),
		"wrong operation":           with("POD_CRASH_RESTART", func(b map[string]any) { b["operation"] = "kubernetes.image_swap" }),
		"empty operation":           with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { b["operation"] = "" }),
		"empty condition":           with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { b["expected_experimental_condition"] = "" }),
		"unpinned condition":        with("MINIO_LATENCY", func(b map[string]any) { b["expected_experimental_condition"] = "OBJECT_STORE_SLOW" }),
		"wave 2":                    with("BAD_DEPLOY", func(b map[string]any) { b["wave"] = 2 }),
		"missing parameter":         with("BAD_DEPLOY", func(b map[string]any) { delete(rung(b, 0), "restore_on_recover") }),
		"extra parameter":           with("POD_CRASH_RESTART", func(b map[string]any) { rung(b, 0)["grace_seconds"] = 0 }),
		"renamed parameter": with("MINIO_LATENCY", func(b map[string]any) {
			b["ladder"] = []any{map[string]any{"delay_ms": 50}, map[string]any{"delay_ms": 200}}
		}),
		"pod_count above bound":        with("POD_CRASH_RESTART", func(b map[string]any) { rung(b, 0)["pod_count"] = 2 }),
		"bad_variant above bound":      with("BAD_DEPLOY", func(b map[string]any) { rung(b, 0)["bad_variant"] = 17 }),
		"restore_on_recover 0":         with("BAD_DEPLOY", func(b map[string]any) { rung(b, 0)["restore_on_recover"] = 0 }),
		"partition below bound":        with("KAFKA_CONSUMER_SLOWDOWN", func(b map[string]any) { rung(b, 0)["partition"] = -2 }),
		"partition above bound":        with("KAFKA_CONSUMER_SLOWDOWN", func(b map[string]any) { rung(b, 0)["partition"] = 1<<20 + 1 }),
		"delay_ms above bound":         with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { rung(b, 1)["delay_ms"] = 10001 }),
		"latency_ms zero":              with("MINIO_LATENCY", func(b map[string]any) { rung(b, 0)["latency_ms"] = 0 }),
		"no rung":                      with("POD_CRASH_RESTART", func(b map[string]any) { b["ladder"] = []any{} }),
		"empty rung":                   with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { b["ladder"].([]any)[0] = map[string]any{} }),
		"two rungs on single-rung pod": with("POD_CRASH_RESTART", func(b map[string]any) { b["ladder"] = append(b["ladder"].([]any), map[string]any{"pod_count": 1}) }),
		"two increasing rungs on single-rung kafka": with("KAFKA_CONSUMER_SLOWDOWN", func(b map[string]any) {
			b["ladder"] = []any{map[string]any{"partition": -1}, map[string]any{"partition": 0}}
		}),
		"two increasing rungs on single-rung bad deploy": with("BAD_DEPLOY", func(b map[string]any) {
			b["ladder"] = []any{map[string]any{"bad_variant": 1, "restore_on_recover": 1}, map[string]any{"bad_variant": 2, "restore_on_recover": 1}}
		}),
		"single rung on a ladder family": with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { b["ladder"] = b["ladder"].([]any)[:1] }),
		"ladder not increasing":          with("RABBIT_CONSUMER_SLOWDOWN", func(b map[string]any) { rung(b, 1)["delay_ms"] = 200 }),
		"ladder decreasing":              with("MINIO_LATENCY", func(b map[string]any) { rung(b, 0)["latency_ms"] = 300 }),
		"minio latency at the boundary":  with("MINIO_LATENCY", func(b map[string]any) { rung(b, 1)["latency_ms"] = CallTimeoutBoundaryMs }),
		"minio latency above the boundary": with("MINIO_LATENCY", func(b map[string]any) {
			rung(b, 1)["latency_ms"] = CallTimeoutBoundaryMs + 500
		}),
		"minio without a timeout boundary": with("MINIO_LATENCY", func(b map[string]any) { delete(b, "timeout_boundary") }),
		"wrong affected signal": with("POD_CRASH_RESTART", func(b map[string]any) {
			b["effect_receipt"].(map[string]any)["affected_signal"] = "failed_ops"
		}),
		"minio affected signal of rabbit": with("MINIO_LATENCY", func(b map[string]any) {
			b["effect_receipt"].(map[string]any)["affected_signal"] = "consumer_delayed_messages"
		}),
		"no affected ops":                    with("BAD_DEPLOY", func(b map[string]any) { b["effect_receipt"].(map[string]any)["min_affected_ops"] = 0 }),
		"affected fraction above 1":          with("KAFKA_CONSUMER_SLOWDOWN", func(b map[string]any) { b["effect_receipt"].(map[string]any)["min_affected_fraction"] = 1.5 }),
		"selection contract declared":        with("POD_CRASH_RESTART", func(b map[string]any) { b["selection_unit"] = "TRACE" }),
		"db lock hold not the active window": with("DB_LOCK_CONTENTION", func(b map[string]any) { rung(b, 0)["hold_ms"] = 60000 }),
		"db lock two rows":                   with("DB_LOCK_CONTENTION", func(b map[string]any) { rung(b, 0)["lock_rows"] = 2 }),
		"fault slot names a non-admitted family": func(t *testing.T, m map[string]any) {
			m["epoch"].(map[string]any)["slots"].([]any)[1].(map[string]any)["fault_family"] = "POD_CRASH_RESTART"
		},
		"nothing admitted": func(t *testing.T, m map[string]any) {
			for _, fam := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "REDIS_SLOW"} {
				nfUnadmit(t, m, fam)
			}
			e := m["epoch"].(map[string]any)
			e["size"], e["healthy_slots"], e["controlled_fault_slots"] = 1, 1, 0
			e["slots"] = e["slots"].([]any)[:1]
		},
	}
	for name, ed := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := DecodePilot(rev3Raw(t, "nf-case-0", 0, 2, func(m map[string]any) { ed(t, m) }), EmbeddedNovelty)
			if !errors.Is(err, ErrInvalidAuthority) {
				t.Fatalf("accepted: %v", err)
			}
			t.Log(err)
			if name == "nothing admitted" && !strings.Contains(err.Error(), "admits no actuator family") {
				t.Fatalf("refused for another reason: %v", err)
			}
		})
	}
}

// wave1NF is the actuator Definitions' contract, exactly: actuator ID and
// family (PilotActuators), provider kind, operation, parameter names and
// bounds, and affected signal. wave1 and wave1NF partition the nine
// families.
func TestNFAdmWave1NFIsTheActuatorDefinitions(t *testing.T) {
	defs := map[string]actuator.Definition{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		defs[r.Definition.ID] = r.Definition
	}
	all := map[string]bool{}
	for fam, b := range wave1NF {
		d, ok := defs[b.actuator]
		if !ok || PilotActuators[b.actuator] != fam {
			t.Fatalf("%s: actuator %s registered=%t family %q", fam, b.actuator, ok, PilotActuators[b.actuator])
		}
		if string(d.Requirements.Provider) != b.kind || string(d.Requirements.Operation) != b.operation || d.AffectedSignal != b.affectedSignal {
			t.Errorf("%s: binding %s/%s/%s, actuator %s/%s/%s", fam, b.kind, b.operation, b.affectedSignal, d.Requirements.Provider, d.Requirements.Operation, d.AffectedSignal)
		}
		got := map[string]nfParamBound{}
		for k, p := range d.Requirements.Params {
			got[k] = nfParamBound{p.Min, p.Max}
		}
		if !reflect.DeepEqual(got, b.params) {
			t.Errorf("%s: params %v, actuator %v", fam, b.params, got)
		}
		if b.latencyParam != "" {
			if _, ok := b.params[b.latencyParam]; !ok {
				t.Errorf("%s: latency param %s is not a parameter", fam, b.latencyParam)
			}
		}
		if b.condition == "" || !strings.Contains(b.condition, fam) {
			t.Errorf("%s: condition %q", fam, b.condition)
		}
		if _, dup := wave1[fam]; dup {
			t.Errorf("%s is in wave1 and wave1NF", fam)
		}
		all[fam] = true
	}
	for fam, w := range wave1 {
		if PilotActuators[w.actuator] != fam {
			t.Errorf("wave1 %s actuator %s", fam, w.actuator)
		}
		all[fam] = true
	}
	var want []string
	for _, fam := range PilotActuators {
		want = append(want, fam)
	}
	sort.Strings(want)
	if !reflect.DeepEqual(keysOf(all), want) {
		t.Fatalf("wave1 + wave1NF cover %v, the nine are %v", keysOf(all), want)
	}
	// Target rules: the NF-TARGET rules, one per family; pod crash and bad
	// deploy share the single-replica rule.
	rules := map[string]string{"POD_CRASH_RESTART": TargetRuleSyncCalledSingleReplica, "BAD_DEPLOY": TargetRuleSyncCalledSingleReplica,
		"KAFKA_CONSUMER_SLOWDOWN": TargetRuleKafkaConsumer, "RABBIT_CONSUMER_SLOWDOWN": TargetRuleRabbitConsumer, "MINIO_LATENCY": TargetRuleMinIOSlotExercised}
	for fam, r := range rules {
		if wave1NF[fam].rule != r {
			t.Errorf("%s rule %s", fam, wave1NF[fam].rule)
		}
	}
	// Single-rung families are those whose parameter does not grade
	// severity; only MinIO carries a sync-path latency.
	for fam, b := range wave1NF {
		wantSingle := fam == "POD_CRASH_RESTART" || fam == "BAD_DEPLOY" || fam == "KAFKA_CONSUMER_SLOWDOWN"
		if b.single != wantSingle || (b.latencyParam != "") != (fam == "MINIO_LATENCY") {
			t.Errorf("%s single=%t latency=%q", fam, b.single, b.latencyParam)
		}
	}
}

// Every pinned NF condition is an evaluator-only word the
// authority-independent vocabulary scan already catches (it contains its
// family name), so no leak-scan vocabulary entry is needed.
func TestNFAdmConditionsAreCaughtByTheStaticVocabulary(t *testing.T) {
	for fam, b := range wave1NF {
		for _, spelling := range []string{b.condition, strings.ToLower(strings.ReplaceAll(b.condition, "_", "-"))} {
			raw, _ := json.Marshal(map[string]any{"note": "observed " + spelling})
			found := false
			for _, f := range externaldq.ScanBrainViewLeaks(raw, []string{"nf-adm-unrelated-token"}, externaldq.StaticVocabulary()) {
				found = found || f.Defense == externaldq.LeakDefenseVocabulary
			}
			if !found {
				t.Errorf("%s condition %q is not caught by the static vocabulary", fam, spelling)
			}
		}
	}
}

// The MinIO rule keeps added latency plus the worst healthy call below
// every in-world caller's timeout (as REDIS_SLOW).
func TestNFAdmMinIOTargetsStayBelowTheCallTimeout(t *testing.T) {
	f := FaultFamily{Family: "MINIO_LATENCY", TargetRule: TargetRuleMinIOSlotExercised}
	facts := []TargetFact{
		{Family: "MINIO_LATENCY", Service: "a", Slot: "d0", ExpectedRPS: 2, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 100},
		{Family: "MINIO_LATENCY", Service: "b", Slot: "d0", ExpectedRPS: 2, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 700},
		{Family: "MINIO_LATENCY", Service: "c", Slot: "d0", ExpectedRPS: 2, MinCallerTimeoutMs: 0, WorstCallLatencyMs: 0},
		{Family: "MINIO_LATENCY", Service: "d", Slot: "d0", ExpectedRPS: 0.5, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 0},
		{Family: "REDIS_SLOW", Service: "e", Slot: "d0", ExpectedRPS: 2, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 0},
	}
	got := func(lat int64) []string {
		var s []string
		for _, x := range EligibleTargets(f, map[string]int64{"latency_ms": lat}, facts) {
			s = append(s, x.Service)
		}

		return s
	}
	if g := got(200); !reflect.DeepEqual(g, []string{"a", "b"}) {
		t.Fatalf("200 ms: %v", g)
	}
	if g := got(300); !reflect.DeepEqual(g, []string{"a"}) {
		t.Fatalf("300 ms: %v", g)
	}
	if g := got(900); len(g) != 0 {
		t.Fatalf("900 ms: %v", g)
	}
}

// nfJudge is the fake judge plus POD_CRASH_RESTART facts (the single-replica
// rule's facts are the LATENCY_DEGRADATION services'). wave1Only drops them
// again, as the revision-2 (wave-1) judge would.
type nfJudge struct {
	fake      fakeJudge
	wave1Only bool
}

func (n *nfJudge) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	j, err := n.fake.Judge(regime, seed, profile, episodeID)
	if err != nil || n.wave1Only {
		return j, err
	}
	for _, f := range j.Targets {
		if f.Family == "LATENCY_DEGRADATION" {
			f.Family = "POD_CRASH_RESTART"
			j.Targets = append(j.Targets, f)
		}
	}

	return j, nil
}

// nfPodCrashAuthority is a revision-3 authority admitting POD_CRASH_RESTART
// only, with a two-slot epoch (HEALTHY + CONTROLLED_FAULT).
func nfPodCrashAuthority(t *testing.T) PilotSealed {
	t.Helper()
	raw := rev3Raw(t, "nf-case-5", 5, 8, func(m map[string]any) {
		for _, fam := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "REDIS_SLOW"} {
			nfUnadmit(t, m, fam)
		}
		nfAdmit(t, m, "POD_CRASH_RESTART", nfAdmBinding("POD_CRASH_RESTART"))
		e := m["epoch"].(map[string]any)
		slots := e["slots"].([]any)
		slots[1].(map[string]any)["fault_family"] = "POD_CRASH_RESTART"
		e["size"], e["healthy_slots"], e["controlled_fault_slots"] = 2, 1, 1
		e["slots"] = slots[:2]
	})
	s, err := DecodePilot(raw, EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// End to end (offline, fake judge): a revision-3 POD_CRASH_RESTART authority
// derives, plans, binds its single predeclared rung and verifies; the
// verifier refuses a judge that has no POD_CRASH_RESTART target.
func TestNFAdmRevision3PodCrashDerivesPlansAndVerifies(t *testing.T) {
	s := nfPodCrashAuthority(t)
	if !s.Authority.WorldJudge(pilotTestRuntime).NineFamily {
		t.Fatal("revision-3 judge is not nine-family")
	}
	j := &nfJudge{}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	again, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &nfJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, sha2, _ := again.Encode(); sha2 != sha {
		t.Fatal("the revision-3 schedule does not replay")
	}
	if len(sched.Slots) != 2 || sched.Slots[0].Empty || sched.Slots[1].Empty {
		t.Fatalf("slots %+v", sched.Slots)
	}
	fs := sched.Slots[1]
	if fs.EpisodeMode != factory.EpisodeModeControlledFault || fs.Fault == nil || fs.Fault.Family != "POD_CRASH_RESTART" || fs.Fault.ActuatorID != "F-POD-CRASH" ||
		fs.Fault.ProviderKind != "kubernetes" || fs.Fault.TargetSlot != "" || fs.Fault.ExpectedCondition != "POD_CRASH_RESTART" || fs.Fault.ParametersSealed {
		t.Fatalf("fault slot %+v", fs.Fault)
	}
	f := pilotFixture{s: s, sched: sched, raw: raw, sha: sha, judge: &fakeJudge{}}
	hp := healthyPlan(t, f)
	if _, _, err := VerifyPilotEpisode(s, pilotClaimFor(f, hp, raw), j, nil); err != nil {
		t.Fatalf("healthy claim refused: %v", err)
	}
	p, err := BuildPilotSlotPlan(s, raw, sha, layout(), fs.Sequence, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AwaitingGateA() || len(p.Fault.AdmissibleRungs) != 1 || p.Fault.AdmissibleRungs[0]["pod_count"] != 1 {
		t.Fatalf("pending %+v", p.Fault)
	}
	if _, err := p.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"pod_count": 2}}); err == nil {
		t.Fatal("a non-predeclared pod_count was bound")
	}
	plan, err := p.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"pod_count": 1}})
	if err != nil {
		t.Fatal(err)
	}
	att := &fakeAttestor{}
	if _, _, err := VerifyPilotEpisode(s, pilotClaimFor(f, plan, raw), j, att); err != nil {
		t.Fatalf("POD_CRASH_RESTART claim refused: %v", err)
	}
	if len(att.seen) != 1 || att.seen[0].Family != "POD_CRASH_RESTART" || att.seen[0].ActuatorID != "F-POD-CRASH" || att.seen[0].Params["pod_count"] != 1 {
		t.Fatalf("attestor saw %+v", att.seen)
	}
	if _, _, err := VerifyPilotEpisode(s, pilotClaimFor(f, plan, raw), j, nil); refusal(t, err) != RefuseGateAAttestationMissing {
		t.Fatalf("no attestation: %v", err)
	}
	// A wave-1-only judge (the revision-2 judge) cannot reproduce the target.
	if _, _, err := VerifyPilotEpisode(s, pilotClaimFor(f, plan, raw), &nfJudge{wave1Only: true}, att); refusal(t, err) != RefuseTargetNotReproduced {
		t.Fatalf("wave-1 judge: %v", err)
	}
	// Under the wave-1 judge the slot has no POD_CRASH_RESTART target at all.
	w1, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &nfJudge{wave1Only: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !w1.Slots[1].Empty {
		t.Fatalf("wave-1 judge selected a POD_CRASH_RESTART target %+v", w1.Slots[1].Fault)
	}
}

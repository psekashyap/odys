package evaluator

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

func faultedInput() TruthInput {
	return TruthInput{
		EpisodeID: "ep-cp5-0001",
		Plan: episode.EpisodePlan{
			ID:                "plan-cp5-0001",
			Arm:               episode.ArmFaulted,
			Traffic:           trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 20, BurstDuration: 10 * time.Second, BurstPeriod: time.Minute},
			ObservationWindow: 10 * time.Minute,
			Relationship:      episode.RelationshipIndependent,
			Faults: []episode.FaultSchedule{
				{FaultID: "F-REDIS-LATENCY", Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired},
				{FaultID: "F-PG-LOCK-CONTENTION", Offset: time.Minute, TTL: 3 * time.Minute, Expected: episode.ExpectedPermitted},
			},
		},
		Bindings: map[string]FaultBinding{
			"F-REDIS-LATENCY": {
				Target:       FaultTarget{Service: "svc-cart", Slot: "d1", ProviderKind: provider.KindRedis, ProviderRef: "redis/cache-a"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"latency_ms": 200, "jitter_ms": 5, "ttl_s": 120},
			},
			"F-PG-LOCK-CONTENTION": {
				Target:       FaultTarget{Service: "svc-orders", Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: "postgresql/orders-db"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"hold_ms": 5000, "rows": 3},
			},
		},
		Seeds: Seeds{World: 42, Episode: 7},
		World: WorldIdentity{
			WorldBundleSHA256: strings.Repeat("a", 64),
			WorldTruthSHA256:  strings.Repeat("b", 64),
			GeneratorSHA:      "gen-0f3c",
		},
		Slots: map[string]config.SlotGroundTruth{
			"svc-orders": {Calls: map[string]string{"c0": "svc-cart", "c1": "svc-pay", "c10": "svc-ship"}, Datastores: map[string]string{"d0": "orders-db"}},
			"svc-cart":   {Datastores: map[string]string{"d0": "cart-db", "d1": "cache-a"}, Queues: map[string]string{"q0": "cart-events"}, Routes: map[string][]string{"r0": {"svc-b", "svc-a"}}},
		},
	}
}

func healthyInput() TruthInput {
	in := faultedInput()
	in.Plan = episode.EpisodePlan{
		ID: "plan-cp5-0002", Arm: episode.ArmHealthy, Variant: episode.VariantSteady,
		Traffic: trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 5}, ObservationWindow: 10 * time.Minute,
	}
	in.Bindings = nil

	return in
}

func mustSeal(t *testing.T, in TruthInput) SealedTruth {
	t.Helper()
	truth, err := NewTruth(in)
	if err != nil {
		t.Fatalf("NewTruth: %v", err)
	}
	s, err := Seal(truth)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	return s
}

func TestSameTruthSameCanonicalBytesAndSeal(t *testing.T) {
	want := mustSeal(t, faultedInput())
	// Map iteration order is randomized on every build; repeat to exercise it.
	for i := 0; i < 50; i++ {
		got := mustSeal(t, faultedInput())
		if !bytes.Equal(got.Canonical(), want.Canonical()) {
			t.Fatalf("iteration %d: canonical bytes differ", i)
		}
		if !got.Seal().Equal(want.Seal()) || got.Seal().String() != want.Seal().String() {
			t.Fatalf("iteration %d: seal differs", i)
		}
	}
	// Sealing an already-sealed truth is stable.
	again, err := Seal(want.Truth())
	if err != nil || !again.Seal().Equal(want.Seal()) {
		t.Fatalf("re-seal: %v", err)
	}
}

func TestInputOrderIsNormalized(t *testing.T) {
	want := mustSeal(t, faultedInput())

	in := faultedInput()
	in.Plan.Faults[0], in.Plan.Faults[1] = in.Plan.Faults[1], in.Plan.Faults[0]
	if got := mustSeal(t, in); !got.Seal().Equal(want.Seal()) {
		t.Fatal("independent fault order changed the seal")
	}

	// Hand-built truth with shuffled params, slots and services.
	truth := want.Truth()
	for i := range truth.Faults {
		p := truth.Faults[i].Params
		for a, b := 0, len(p)-1; a < b; a, b = a+1, b-1 {
			p[a], p[b] = p[b], p[a]
		}
	}
	for i := range truth.SlotMappings {
		s := truth.SlotMappings[i].Slots
		for a, b := 0, len(s)-1; a < b; a, b = a+1, b-1 {
			s[a], s[b] = s[b], s[a]
		}
	}
	truth.SlotMappings[0], truth.SlotMappings[1] = truth.SlotMappings[1], truth.SlotMappings[0]
	truth.Faults[0], truth.Faults[1] = truth.Faults[1], truth.Faults[0]
	got, err := Seal(truth)
	if err != nil || !got.Seal().Equal(want.Seal()) {
		t.Fatalf("reordered truth sealed differently (err=%v)", err)
	}

	// Slots are ordered numerically within a kind (c2 < c10) and route
	// targets keep their configured order.
	c := string(want.Canonical())
	if !(strings.Index(c, `"slot":"c1"`) < strings.Index(c, `"slot":"c10"`)) {
		t.Error("slot order is lexical, not numeric")
	}
	if !strings.Contains(c, `"targets":["svc-b","svc-a"]`) {
		t.Error("route target order was not preserved")
	}
}

func TestCausalChainOrderIsPreserved(t *testing.T) {
	in := faultedInput()
	in.Plan.Relationship = episode.RelationshipCausalChain
	in.Plan.Faults = []episode.FaultSchedule{
		{FaultID: "F-PG-LOCK-CONTENTION", Offset: time.Minute, TTL: 4 * time.Minute, Expected: episode.ExpectedRequired},
		{FaultID: "F-REDIS-LATENCY", Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired},
	}
	s := mustSeal(t, in)
	f := s.Truth().Faults
	if f[0].FaultID != "F-PG-LOCK-CONTENTION" || f[1].FaultID != "F-REDIS-LATENCY" {
		t.Fatalf("causal order lost: %v, %v", f[0].FaultID, f[1].FaultID)
	}
	if err := s.Truth().Plan().Validate(); err != nil {
		t.Fatalf("reconstructed causal plan invalid: %v", err)
	}
}

// Two truths built independently, by different construction paths and with
// different collection orders, that represent the same semantic experiment
// truth have identical canonical bytes and identical seals.
func TestIndependentlyConstructedSameTruthSealsIdentically(t *testing.T) {
	a, err := NewTruth(faultedInput())
	if err != nil {
		t.Fatal(err)
	}

	// B is written out by hand, not derived from A or from faultedInput,
	// with every collection in a different order.
	b := EvaluatorTruth{
		EpisodeID:         "ep-cp5-0001",
		PlanID:            "plan-cp5-0001",
		Arm:               episode.ArmFaulted,
		Traffic:           trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 20, BurstDuration: 10 * time.Second, BurstPeriod: time.Minute},
		ObservationWindow: 10 * time.Minute,
		Relationship:      episode.RelationshipIndependent,
		Faults: []FaultTruth{
			{
				FaultID: "F-REDIS-LATENCY", Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired,
				Target:       FaultTarget{Service: "svc-cart", Slot: "d1", ProviderKind: provider.KindRedis, ProviderRef: "redis/cache-a"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       []Param{{"ttl_s", 120}, {"latency_ms", 200}, {"jitter_ms", 5}},
			},
			{
				FaultID: "F-PG-LOCK-CONTENTION", Offset: time.Minute, TTL: 3 * time.Minute, Expected: episode.ExpectedPermitted,
				Target:       FaultTarget{Service: "svc-orders", Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: "postgresql/orders-db"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       []Param{{"rows", 3}, {"hold_ms", 5000}},
			},
		},
		Seeds: Seeds{World: 42, Episode: 7},
		World: WorldIdentity{WorldBundleSHA256: strings.Repeat("a", 64), WorldTruthSHA256: strings.Repeat("b", 64), GeneratorSHA: "gen-0f3c"},
		SlotMappings: []ServiceSlotMapping{
			{Service: "svc-orders", Slots: []SlotBinding{{"d0", []string{"orders-db"}}, {"c10", []string{"svc-ship"}}, {"c1", []string{"svc-pay"}}, {"c0", []string{"svc-cart"}}}},
			{Service: "svc-cart", Slots: []SlotBinding{{"r0", []string{"svc-b", "svc-a"}}, {"q0", []string{"cart-events"}}, {"d1", []string{"cache-a"}}, {"d0", []string{"cart-db"}}}},
		},
	}

	sa, err := Seal(a)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := Seal(b)
	if err != nil {
		t.Fatal(err)
	}
	ca, cb := sa.Canonical(), sb.Canonical()
	if &ca[0] == &cb[0] {
		t.Fatal("canonical bytes are shared, not independently produced")
	}
	if !bytes.Equal(ca, cb) {
		t.Fatalf("canonical bytes differ:\n A %s\n B %s", ca, cb)
	}
	if !sa.Seal().Equal(sb.Seal()) || sa.Seal().String() != sb.Seal().String() {
		t.Fatal("seals differ for the same semantic truth")
	}

	// The seal is a pure function of the truth: recomputing the domain-
	// separated SHA-256 over the canonical bytes reproduces it.
	if want := sealOf(cb); !want.Equal(sa.Seal()) {
		t.Fatal("seal is not SHA-256(domain || canonical bytes)")
	}

	// No shared state: mutating B afterwards does not affect A's seal.
	b.Seeds.World = 43
	if resealed, _ := Seal(a); !resealed.Seal().Equal(sa.Seal()) {
		t.Fatal("sealing B shares state with A")
	}
}

// The canonical truth carries no nonce, salt, random commitment or
// generated/sealed-at timestamp, in its wire keys or in the Go types.
func TestCanonicalTruthHasNoNonceSaltOrGeneratedField(t *testing.T) {
	forbidden := []string{"nonce", "salt", "random", "commitment", "generated", "created", "sealed_at", "sealedat", "timestamp", "_at", "time"}

	var x any
	if err := json.Unmarshal(mustSeal(t, faultedInput()).Canonical(), &x); err != nil {
		t.Fatal(err)
	}
	var keys func(v any) []string
	keys = func(v any) []string {
		var out []string
		switch m := v.(type) {
		case map[string]any:
			for k, e := range m {
				out = append(append(out, k), keys(e)...)
			}
		case []any:
			for _, e := range m {
				out = append(out, keys(e)...)
			}
		}

		return out
	}
	for _, k := range keys(x) {
		for _, f := range forbidden {
			if strings.Contains(strings.ToLower(k), f) {
				t.Errorf("canonical truth key %q contains %q", k, f)
			}
		}
	}

	for _, typ := range []reflect.Type{reflect.TypeOf(EvaluatorTruth{}), reflect.TypeOf(canonicalTruth{}), reflect.TypeOf(TruthInput{})} {
		checkFieldNames(t, typ, forbidden, map[reflect.Type]bool{})
	}
}

func checkFieldNames(t *testing.T, typ reflect.Type, forbidden []string, seen map[reflect.Type]bool) {
	t.Helper()
	if seen[typ] || typ.PkgPath() != reflect.TypeOf(EvaluatorTruth{}).PkgPath() && typ.Kind() == reflect.Struct {
		return
	}
	seen[typ] = true
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		checkFieldNames(t, typ.Elem(), forbidden, seen)
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			for _, bad := range forbidden {
				if strings.HasPrefix(bad, "_") {
					continue // wire-key suffix only; "at" is a substring of ordinary names
				}
				if strings.Contains(strings.ToLower(f.Name), strings.ReplaceAll(bad, "_", "")) {
					t.Errorf("%s.%s names %q", typ.Name(), f.Name, bad)
				}
			}
			checkFieldNames(t, f.Type, forbidden, seen)
		}
	}
}

// Every privileged truth mutation changes the seal.
func TestAnyTruthMutationChangesSeal(t *testing.T) {
	base := mustSeal(t, faultedInput())
	mutations := map[string]func(in *TruthInput){
		"arm":        func(in *TruthInput) { *in = healthyInput() },
		"episode id": func(in *TruthInput) { in.EpisodeID = "ep-cp5-0009" },
		"plan id":    func(in *TruthInput) { in.Plan.ID = "plan-cp5-0009" },
		"traffic":    func(in *TruthInput) { in.Plan.Traffic.PeakRPS = 21 },
		"window":     func(in *TruthInput) { in.Plan.ObservationWindow = 11 * time.Minute },
		"relationship": func(in *TruthInput) {
			// Same faults and timings; causal_chain needs schedule order = causal order.
			in.Plan.Relationship = episode.RelationshipCausalChain
			in.Plan.Faults[0], in.Plan.Faults[1] = in.Plan.Faults[1], in.Plan.Faults[0]
		},
		"fault id":        func(in *TruthInput) { renameFault(in, "F-REDIS-LATENCY", "F-SERVICE-LATENCY") },
		"schedule offset": func(in *TruthInput) { in.Plan.Faults[0].Offset += time.Second },
		"schedule ttl":    func(in *TruthInput) { in.Plan.Faults[1].TTL += time.Second },
		"expected effect": func(in *TruthInput) { in.Plan.Faults[0].Expected = episode.ExpectedPermitted },
		"target service": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.Service = "svc-other" })
		},
		"target slot": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.Slot = "d0" })
		},
		"provider kind": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.ProviderKind = provider.KindRedisStreams })
		},
		"provider ref": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.ProviderRef = "redis/cache-b" })
		},
		"recovery mode": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.RecoveryMode = controlstate.ControllerReconcile })
		},
		"param value": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Params = map[string]int64{"latency_ms": 201, "jitter_ms": 5, "ttl_s": 120} })
		},
		"world seed":   func(in *TruthInput) { in.Seeds.World = 43 },
		"episode seed": func(in *TruthInput) { in.Seeds.Episode = 8 },
		"world bundle": func(in *TruthInput) { in.World.WorldBundleSHA256 = strings.Repeat("c", 64) },
		"world truth":  func(in *TruthInput) { in.World.WorldTruthSHA256 = strings.Repeat("d", 64) },
		"generator":    func(in *TruthInput) { in.World.GeneratorSHA = "gen-0f3d" },
		"private mapping": func(in *TruthInput) {
			in.Slots["svc-orders"] = config.SlotGroundTruth{Calls: map[string]string{"c0": "svc-cart", "c1": "svc-pay", "c10": "svc-ship"}, Datastores: map[string]string{"d0": "orders-db-2"}}
		},
		"mapping slot swap": func(in *TruthInput) {
			in.Slots["svc-orders"] = config.SlotGroundTruth{Calls: map[string]string{"c0": "svc-pay", "c1": "svc-cart", "c10": "svc-ship"}, Datastores: map[string]string{"d0": "orders-db"}}
		},
		"route target order": func(in *TruthInput) {
			g := in.Slots["svc-cart"]
			g.Routes = map[string][]string{"r0": {"svc-a", "svc-b"}}
			in.Slots["svc-cart"] = g
		},
		"mapping service set": func(in *TruthInput) { delete(in.Slots, "svc-cart") },
	}
	seen := map[string]string{base.Seal().String(): "base"}
	for name, mutate := range mutations {
		in := faultedInput()
		mutate(&in)
		s := mustSeal(t, in)
		if prev, dup := seen[s.Seal().String()]; dup {
			t.Errorf("mutation %q produced the same seal as %q", name, prev)
		}
		seen[s.Seal().String()] = name
	}
}

func renameFault(in *TruthInput, from, to string) {
	for i := range in.Plan.Faults {
		if in.Plan.Faults[i].FaultID == from {
			in.Plan.Faults[i].FaultID = to
		}
	}
	in.Bindings[to] = in.Bindings[from]
	delete(in.Bindings, from)
}

func setBinding(in *TruthInput, id string, f func(b *FaultBinding)) {
	b := in.Bindings[id]
	f(&b)
	in.Bindings[id] = b
}

func TestCanonicalTruthHasNoRuntimeTimestamps(t *testing.T) {
	a := mustSeal(t, faultedInput())
	time.Sleep(2 * time.Millisecond)
	b := mustSeal(t, faultedInput())
	if !a.Seal().Equal(b.Seal()) {
		t.Fatal("seal depends on when it was computed")
	}
	if regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}`).Match(a.Canonical()) {
		t.Fatalf("canonical truth contains a timestamp: %s", a.Canonical())
	}
}

// The canonical wire schema is pinned; adding a truth field is a reviewed
// change to what is sealed.
func TestCanonicalTruthSchemaIsPinned(t *testing.T) {
	var x map[string]any
	if err := json.Unmarshal(mustSeal(t, faultedInput()).Canonical(), &x); err != nil {
		t.Fatal(err)
	}
	var keys []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch m := v.(type) {
		case map[string]any:
			for k, e := range m {
				keys = append(keys, prefix+k)
				walk(prefix+k+".", e)
			}
		case []any:
			if len(m) > 0 {
				walk(prefix, m[0])
			}
		}
	}
	walk("", x)
	sort.Strings(keys)
	want := "arm episode_id faults faults.expected faults.fault_id faults.offset_ns faults.params faults.params.name " +
		"faults.params.value faults.recovery_mode faults.target faults.target.provider_kind faults.target.provider_ref faults.target.service " +
		"faults.target.slot faults.ttl_ns observation_window_ns plan_id relationship schema_version seeds seeds.episode seeds.world " +
		"slot_mappings slot_mappings.service slot_mappings.slots slot_mappings.slots.slot slot_mappings.slots.targets traffic traffic.base_rps " +
		"traffic.burst_duration_ns traffic.burst_period_ns traffic.kind traffic.peak_rps traffic.ramp_duration_ns variant world " +
		"world.generator_sha world.world_bundle_sha256 world.world_truth_sha256"
	if got := strings.Join(keys, " "); got != want {
		t.Errorf("canonical truth schema changed:\n got %s\nwant %s", got, want)
	}
}

func TestVerifySealedTruth(t *testing.T) {
	s := mustSeal(t, faultedInput())

	got, err := VerifySealedTruth(s.Canonical(), s.Seal())
	if err != nil {
		t.Fatalf("verify round trip: %v", err)
	}
	if !reflect.DeepEqual(got.Truth(), s.Truth()) || !got.Seal().Equal(s.Seal()) {
		t.Fatal("verified truth differs from the sealed truth")
	}

	// The seal survives a text round trip (what the episode store persists).
	text, err := s.Seal().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var parsed TruthSeal
	if err := parsed.UnmarshalText(text); err != nil || !parsed.Equal(s.Seal()) {
		t.Fatalf("seal text round trip: %v", err)
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).Match(text) {
		t.Fatalf("seal text %q is not an opaque digest", text)
	}

	c := s.Canonical()
	other := mustSeal(t, healthyInput())
	cases := map[string]struct {
		bytes []byte
		seal  TruthSeal
		want  error
	}{
		"wrong seal":        {c, other.Seal(), ErrSealMismatch},
		"zero seal":         {c, TruthSeal{}, ErrInvalidTruthSeal},
		"tampered seed":     {bytes.Replace(c, []byte(`"world":42`), []byte(`"world":43`), 1), s.Seal(), ErrSealMismatch},
		"reformatted":       {append([]byte(" "), c...), s.Seal(), ErrNonCanonical},
		"unknown field":     {bytes.Replace(c, []byte(`{"schema_version"`), []byte(`{"extra":1,"schema_version"`), 1), s.Seal(), ErrNonCanonical},
		"trailing document": {append(append([]byte(nil), c...), []byte(" {}")...), s.Seal(), ErrNonCanonical},
		"reordered faults":  {swapFaults(t, c), s.Seal(), ErrNonCanonical},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := VerifySealedTruth(tc.bytes, tc.seal); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func swapFaults(t *testing.T, c []byte) []byte {
	t.Helper()
	var ct canonicalTruth
	if err := json.Unmarshal(c, &ct); err != nil {
		t.Fatal(err)
	}
	ct.Faults[0], ct.Faults[1] = ct.Faults[1], ct.Faults[0]
	b, err := json.Marshal(ct)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func TestTruthValidationFailsClosed(t *testing.T) {
	cases := map[string]func(in *TruthInput){
		"missing binding":      func(in *TruthInput) { delete(in.Bindings, "F-REDIS-LATENCY") },
		"extra binding":        func(in *TruthInput) { in.Bindings["F-POD-CRASH"] = in.Bindings["F-REDIS-LATENCY"] },
		"healthy with binding": func(in *TruthInput) { b := in.Bindings; *in = healthyInput(); in.Bindings = b },
		"invalid plan":         func(in *TruthInput) { in.Plan.ObservationWindow = time.Minute },
		"bad episode id":       func(in *TruthInput) { in.EpisodeID = "../ep" },
		"secret in ref": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.ProviderRef = "redis/password-a" })
		},
		"dsn as ref": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.ProviderRef = "redis://u:p@h:6379" })
		},
		"bad recovery mode": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.RecoveryMode = "SOMETIMES" })
		},
		"bad slot": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Target.Slot = "cache-a" })
		},
		"secret param": func(in *TruthInput) {
			setBinding(in, "F-REDIS-LATENCY", func(b *FaultBinding) { b.Params = map[string]int64{"token": 1} })
		},
		"bad world sha": func(in *TruthInput) { in.World.WorldBundleSHA256 = "abc" },
		"bad mapping slot": func(in *TruthInput) {
			in.Slots["svc-x"] = config.SlotGroundTruth{Calls: map[string]string{"x0": "svc-y"}}
		},
		"empty mapping target": func(in *TruthInput) {
			in.Slots["svc-x"] = config.SlotGroundTruth{Routes: map[string][]string{"r0": {}}}
		},
		"causal order reversed": func(in *TruthInput) { in.Plan.Relationship = episode.RelationshipCausalChain },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := faultedInput()
			mutate(&in)
			if _, err := NewTruth(in); !errors.Is(err, ErrInvalidTruth) {
				t.Fatalf("err = %v, want ErrInvalidTruth", err)
			}
		})
	}
}

func results(actuation episode.ActuationStatus, effect episode.EffectStatus, recovery episode.RecoveryOutcome) []FaultResult {
	at := time.Date(2026, 9, 19, 10, 0, 0, 0, time.UTC)

	return []FaultResult{
		{FaultID: "F-REDIS-LATENCY", Actuation: actuation, Effect: effect, Recovery: recovery, AppliedAt: at, RemovedAt: at.Add(2 * time.Minute)},
		{FaultID: "F-PG-LOCK-CONTENTION", Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryRecovered, AppliedAt: at, RemovedAt: at.Add(time.Minute)},
	}
}

func TestDeriveOutcomeUsesCP1VerdictAndSealedExpectations(t *testing.T) {
	s := mustSeal(t, faultedInput())
	o, err := DeriveOutcome(s, results(episode.ActuationApplied, episode.EffectNotObserved, episode.RecoveryRecovered))
	if err != nil {
		t.Fatal(err)
	}
	// F-REDIS-LATENCY is REQUIRED in the sealed truth: NOT_OBSERVED -> INVALID.
	want := episode.DeriveVerdict([]episode.FaultOutcome{
		{FaultID: "F-PG-LOCK-CONTENTION", Expected: episode.ExpectedPermitted, Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryRecovered},
		{FaultID: "F-REDIS-LATENCY", Expected: episode.ExpectedRequired, Actuation: episode.ActuationApplied, Effect: episode.EffectNotObserved, Recovery: episode.RecoveryRecovered},
	})
	if !reflect.DeepEqual(o.Verdict, want) || o.Verdict.Validity != episode.Invalid {
		t.Fatalf("verdict = %+v, want %+v", o.Verdict, want)
	}
	if !o.TruthSeal.Equal(s.Seal()) {
		t.Fatal("outcome not bound to the sealed truth")
	}

	// Healthy: empty result set, VALID.
	h := mustSeal(t, healthyInput())
	ho, err := DeriveOutcome(h, nil)
	if err != nil || ho.Verdict.Validity != episode.Valid {
		t.Fatalf("healthy outcome = %+v, %v", ho, err)
	}
}

func TestDeriveOutcomeRejectsMismatchedResultSets(t *testing.T) {
	s := mustSeal(t, faultedInput())
	full := results(episode.ActuationApplied, episode.EffectObserved, episode.RecoveryRecovered)
	cases := map[string][]FaultResult{
		"missing fault":   full[:1],
		"extra fault":     append(append([]FaultResult(nil), full...), FaultResult{FaultID: "F-POD-CRASH"}),
		"duplicate fault": {full[0], full[0]},
		"unknown fault":   {full[0], {FaultID: "F-POD-CRASH"}},
	}
	for name, rs := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DeriveOutcome(s, rs); !errors.Is(err, ErrInvalidOutcome) {
				t.Fatalf("err = %v, want ErrInvalidOutcome", err)
			}
		})
	}
	if _, err := DeriveOutcome(SealedTruth{}, nil); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatal("unsealed truth accepted")
	}
}

// EvaluatorOutcome is separate from the truth seal: deriving, changing and
// serializing outcomes never changes the truth's canonical bytes or seal.
func TestOutcomeChangesDoNotMutateTruthSeal(t *testing.T) {
	s := mustSeal(t, faultedInput())
	canonical, seal := s.Canonical(), s.Seal()

	a, err := DeriveOutcome(s, results(episode.ActuationApplied, episode.EffectObserved, episode.RecoveryRecovered))
	if err != nil {
		t.Fatal(err)
	}
	b, err := DeriveOutcome(s, results(episode.ActuationUnverifiable, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	a.Faults[0].Recovery = episode.RecoveryNotObserved
	ab, err := MarshalOutcome(a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := MarshalOutcome(b)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ab, bb) {
		t.Fatal("different outcomes serialize identically")
	}
	if !bytes.Equal(s.Canonical(), canonical) || !s.Seal().Equal(seal) {
		t.Fatal("outcome derivation mutated the sealed truth")
	}
	resealed, err := Seal(s.Truth())
	if err != nil || !resealed.Seal().Equal(seal) {
		t.Fatal("truth seal changed after outcomes were derived")
	}
	// The outcome carries the seal reference only, never truth fields.
	for _, leak := range []string{"redis/cache-a", "postgresql/orders-db", "orders-db", `"seeds"`, "svc-cart", `"arm"`} {
		if strings.Contains(string(ab), leak) {
			t.Errorf("outcome encoding contains truth value %q", leak)
		}
	}
}

func TestMarshalOutcomeIsDeterministicAndDistinguishesUnrecordedInstants(t *testing.T) {
	s := mustSeal(t, faultedInput())
	rs := results(episode.ActuationApplied, episode.EffectObserved, episode.RecoveryRecovered)
	rs[0].RemovedAt = time.Time{}
	o1, _ := DeriveOutcome(s, rs)
	o2, _ := DeriveOutcome(s, []FaultResult{rs[1], rs[0]})
	b1, err := MarshalOutcome(o1)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := MarshalOutcome(o2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("outcome bytes depend on result order")
	}
	if !strings.Contains(string(b1), `"removed_at":""`) || strings.Contains(string(b1), "0001-01-01") {
		t.Fatalf("unrecorded instant rendered as a time: %s", b1)
	}
	if _, err := MarshalOutcome(EvaluatorOutcome{}); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatal("outcome without a truth seal serialized")
	}
}

// The evaluator package must never depend on the Brain-facing projection:
// truth is not derived from, or fed into, BrainView.
func TestEvaluatorDoesNotImportBrainView(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			if strings.Contains(imp.Path.Value, "brainview") {
				t.Errorf("%s imports %s", f, imp.Path.Value)
			}
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(EvaluatorTruth{}), reflect.TypeOf(EvaluatorOutcome{}), reflect.TypeOf(SealedTruth{}), reflect.TypeOf(TruthInput{})} {
		checkNoBrainView(t, typ, map[reflect.Type]bool{})
	}
}

func checkNoBrainView(t *testing.T, typ reflect.Type, seen map[reflect.Type]bool) {
	t.Helper()
	if seen[typ] {
		return
	}
	seen[typ] = true
	if strings.Contains(typ.PkgPath(), "brainview") {
		t.Errorf("evaluator type graph reaches %s", typ)
	}
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		checkNoBrainView(t, typ.Elem(), seen)
	case reflect.Map:
		checkNoBrainView(t, typ.Key(), seen)
		checkNoBrainView(t, typ.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			checkNoBrainView(t, typ.Field(i).Type, seen)
		}
	}
}

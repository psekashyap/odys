package slotgatea_test

// SYNTHETIC test fixtures. Every receipt here is issued by the
// qualification package's own builders (actuator.Qualify /
// QualifyProviderUnverified over provider.Fake, then qualification.Issue)
// with a synthetic build and cluster identity. None of it is live evidence,
// and a QUALIFIED verdict on it is not a Gate-A qualification.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var (
	synNow    = time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	synIssued = synNow.Add(-10 * time.Minute)
)

const (
	synBuild   = "1111111111111111111111111111111111111111111111111111111111111111"
	synRev     = "2222222222222222222222222222222222222222"
	synWorld   = "3333333333333333333333333333333333333333333333333333333333333333"
	synContext = "kind-day9-synthetic"
	synUID     = "5e5e0001-0000-4000-8000-5e5e00000001"
	synNS      = "arena-d9-synthetic"
	synRef     = "target/slot-gatea"
)

// synFamily is a SYNTHETIC per-family slot (targets and params mirror the
// Day 8 Gate-A stages, Day 8 values [REP]).
type synFamily struct {
	id     string
	target slotgatea.Target
	params map[string]int64
}

var synFamilies = []synFamily{
	{actuator.ActuatorPodCrash, slotgatea.Target{Kind: "kubernetes", Service: "svc-003"}, map[string]int64{"pod_count": 1}},
	{actuator.ActuatorServiceLatency, slotgatea.Target{Kind: "workload_control", Service: "svc-020"}, map[string]int64{"latency_ms": 300}},
	{actuator.ActuatorErrorRate, slotgatea.Target{Kind: "workload_control", Service: "svc-001"}, map[string]int64{"error_ppm": 50000}},
	{actuator.ActuatorPostgresLock, slotgatea.Target{Kind: "postgresql", Service: "svc-006", Slot: "d0"}, map[string]int64{"hold_ms": 240000, "lock_rows": 1}},
	{actuator.ActuatorRedisLatency, slotgatea.Target{Kind: "redis", Service: "svc-017", Slot: "d0"}, map[string]int64{"latency_ms": 300}},
	{actuator.ActuatorBadDeploy, slotgatea.Target{Kind: "kubernetes", Service: "svc-003"}, map[string]int64{"bad_variant": 1, "restore_on_recover": 1}},
	{actuator.ActuatorKafkaConsumerSlowdown, slotgatea.Target{Kind: "kafka", Service: "svc-020", Slot: "q0"}, map[string]int64{"partition": -1}},
	{actuator.ActuatorRabbitConsumerSlowdown, slotgatea.Target{Kind: "rabbitmq", Service: "svc-004", Slot: "q0"}, map[string]int64{"delay_ms": 3000}},
	{actuator.ActuatorMinIOLatency, slotgatea.Target{Kind: "minio", Service: "svc-001", Slot: "d0"}, map[string]int64{"latency_ms": 200}},
}

func synFor(t *testing.T, id string) synFamily {
	t.Helper()
	for _, s := range synFamilies {
		if s.id == id {
			return s
		}
	}
	t.Fatalf("no synthetic family %s", id)

	return synFamily{}
}

// synWant is the SYNTHETIC Day 9 slot binding for id.
func synWant(t *testing.T, id string) slotgatea.Binding {
	t.Helper()
	s := synFor(t, id)
	fam, ok := slotgatea.FamilyFor(id)
	if !ok {
		t.Fatalf("no family %s", id)
	}
	p := map[string]int64{}
	for k, v := range s.params {
		p[k] = v
	}

	return slotgatea.Binding{BuildSHA256: synBuild, GoVersion: "go1.22.12", Revision: synRev, KubeContext: synContext, ClusterUID: synUID,
		WorldBundleSHA256: synWorld, ActuatorID: id, Family: fam.Family, Target: s.target, Params: p}
}

func policyFor(id string) slotgatea.Policy {
	p := slotgatea.DefaultPolicy()
	if fam, _ := slotgatea.FamilyFor(id); fam.RegistryState == fault.ImplementedUnverified {
		p.AllowProviderUnverified = true
	}

	return p
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func attemptFor(got slotgatea.Binding) string {
	return "gatea-" + sha([]byte(got.ActuatorID+"|"+got.Target.Service+"|"+got.WorldBundleSHA256))
}

// issueReceipt runs the existing fake-backed exact-ID harness for got and
// issues the canonical receipt with qualification.Issue.
func issueReceipt(t *testing.T, got slotgatea.Binding, episodeID string, issuedAt time.Time) []byte {
	t.Helper()
	now := issuedAt.Add(-5 * time.Minute)
	clock := func() time.Time { return now }
	f := provider.NewFake(clock)
	fam, ok := slotgatea.FamilyFor(got.ActuatorID)
	if !ok {
		t.Fatalf("unknown actuator %s", got.ActuatorID)
	}
	ref := provider.Ref(synRef)
	if err := f.AddTarget(ref, fam.ProviderKind); err != nil {
		t.Fatal(err)
	}
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: f, Now: clock}
	if err := actuator.RegisterAll(reg, env); err != nil {
		t.Fatal(err)
	}
	if err := actuator.RegisterUnverified(reg, env); err != nil {
		t.Fatal(err)
	}
	qenv := actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: ref, Now: clock, EpisodeID: episodeID, Params: got.Params,
		Traffic: func(context.Context, actuator.Phase) error {
			f.Exercise(ref, 5)
			now = now.Add(time.Second)
			return nil
		}}
	var rep actuator.QualificationReport
	var err error
	if fam.RegistryState == fault.ImplementedUnverified {
		optIn, oerr := fault.NewOperatorOptIn("operator.synthetic", got.ActuatorID)
		if oerr != nil {
			t.Fatal(oerr)
		}
		rep, err = actuator.QualifyProviderUnverified(context.Background(), got.ActuatorID, optIn, qenv)
	} else {
		rep, err = actuator.Qualify(context.Background(), got.ActuatorID, qenv)
	}
	if err != nil || !rep.Passed {
		t.Fatalf("%s: synthetic qualification did not pass: %v", got.ActuatorID, err)
	}
	att, ok := rep.Attestation()
	if !ok {
		t.Fatalf("%s: no attestation", got.ActuatorID)
	}
	r, err := qualification.Issue(att, got.QualificationBinding(), issuedAt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := r.Canonical()
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// stage is a SYNTHETIC sealed Gate-A stage in the Day 8 layout.
type stage struct {
	t    *testing.T
	got  slotgatea.Binding
	docs map[string][]byte
}

func jsonDoc(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return append(b, '\n')
}

// newStage builds the stage that actually ran for got, issued at issuedAt.
func newStage(t *testing.T, got slotgatea.Binding, issuedAt time.Time) *stage {
	t.Helper()

	return newStageAttempt(t, got, issuedAt, attemptFor(got))
}

// newStageAttempt is newStage with an explicit attempt/episode identity.
func newStageAttempt(t *testing.T, got slotgatea.Binding, issuedAt time.Time, att string) *stage {
	t.Helper()
	receipt := issueReceipt(t, got, att, issuedAt)
	build := map[string]string{"ArenaGateSHA256": got.BuildSHA256, "GeneratorSHA": got.Revision, "KubeContext": got.KubeContext, "ClusterUID": got.ClusterUID}
	identity := map[string]any{"build": build, "world_bundle_sha256": got.WorldBundleSHA256, "regime": "synthetic"}
	inst := string(fault.IdempotencyKeyFor(att, got.ActuatorID))
	s := &stage{t: t, got: got, docs: map[string][]byte{}}
	s.docs[slotgatea.DocResult] = jsonDoc(t, map[string]any{"schema": "synthetic", "result": "COMPLETE",
		"guard": map[string]any{"outcome": "EXPERIMENT_EXITED", "cleanup_verified": true}, "namespace_present_after": false})
	s.docs[slotgatea.DocQualSteps] = jsonDoc(t, map[string]any{"schema": "synthetic", "steps": []map[string]any{
		{"name": "WORLD_IDENTITY", "world_bundle_sha256": got.WorldBundleSHA256},
		{"name": "QUALIFY_RETURNED", "exit": 0},
		{"name": "RECEIPT", "sha256": sha(receipt), "result": "QUALIFIED"},
		{"name": "DONE", "exit": 0},
	}})
	s.docs[slotgatea.DocAttemptBinding] = jsonDoc(t, map[string]any{"attempt_id": att, "actuator_instance": inst, "binding": map[string]any{
		"family": got.Family, "actuator_id": got.ActuatorID, "target_identity": identity, "namespace": synNS, "target_ref": synRef,
		"params": got.Params, "attempt_id": att, "actuator_instance": inst}})
	s.docs[slotgatea.DocTarget] = jsonDoc(t, map[string]any{"ref": synRef, "target": map[string]any{"kind": got.Target.Kind, "namespace": synNS,
		"deployment": got.Target.Service, "slot": got.Target.Slot, "container": "arena-node"}, "identity": identity})
	s.docs[slotgatea.ReceiptDoc(got.ActuatorID)] = receipt
	s.reseal()

	return s
}

func (s *stage) reseal() {
	var paths []string
	for p := range s.docs {
		if p != slotgatea.DocSeal {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "%s  ./%s\n", sha(s.docs[p]), p)
	}
	s.docs[slotgatea.DocSeal] = []byte(b.String())
}

// edit rewrites one JSON document through fn (generic map form).
func (s *stage) edit(p string, fn func(m map[string]any)) {
	s.t.Helper()
	var m map[string]any
	if err := json.Unmarshal(s.docs[p], &m); err != nil {
		s.t.Fatal(err)
	}
	fn(m)
	s.docs[p] = jsonDoc(s.t, m)
}

func (s *stage) binding() map[string]any {
	var m map[string]any
	_ = json.Unmarshal(s.docs[slotgatea.DocAttemptBinding], &m)

	return m
}

func (s *stage) receiptPath() string { return slotgatea.ReceiptDoc(s.got.ActuatorID) }

func (s *stage) envelope() []byte {
	s.t.Helper()
	b, err := slotgatea.PackSlotReceipt(s.docs)
	if err != nil {
		s.t.Fatal(err)
	}

	return b
}

// writeDir writes the stage to dir (for LoadStageDir / AdmitStageDir).
func (s *stage) writeDir(dir string) {
	s.t.Helper()
	for p, b := range s.docs {
		fp := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(fp), 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(fp, b, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
}

func compact(t *testing.T, b []byte) []byte {
	t.Helper()
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		t.Fatal(err)
	}

	return c.Bytes()
}

// expect asserts the verdict state and rule, and that at least one reason
// contains each of the given substrings.
func expect(t *testing.T, v slotgatea.Verdict, state slotgatea.State, rule string, substr ...string) {
	t.Helper()
	if v.State != state || v.RuleID != rule {
		t.Fatalf("verdict %s/%q, want %s/%q; reasons:\n  %s", v.State, v.RuleID, state, rule, strings.Join(v.Reasons, "\n  "))
	}
	if state == slotgatea.GateAQualified {
		if !v.Admitted() || len(v.Reasons) != 0 {
			t.Fatalf("QUALIFIED verdict not admitted or carries reasons: %+v", v)
		}

		return
	}
	if v.Admitted() || len(v.Reasons) == 0 {
		t.Fatalf("refusal admitted or without reasons: %+v", v)
	}
	for _, s := range substr {
		found := false
		for _, r := range v.Reasons {
			if strings.Contains(r, s) {
				found = true
			}
		}
		if !found {
			t.Fatalf("no reason contains %q; reasons:\n  %s", s, strings.Join(v.Reasons, "\n  "))
		}
	}
}

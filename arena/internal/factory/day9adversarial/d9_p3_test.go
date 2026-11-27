//go:build a7d9

package day9adversarial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/gatea"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// sealedPilotSchedule runs one HEALTHY slot so the controller seals the
// epoch-1 pilot schedule, and returns its bytes and sha256.
func sealedPilotSchedule(t *testing.T, d *d9fx) ([]byte, string) {
	t.Helper()
	if _, err := d.runD9(1, nil); err != nil {
		t.Fatalf("seal pilot schedule: %v", err)
	}
	st := d.mustStatus()
	er, ok := st.Epochs[1]
	if !ok {
		t.Fatal("epoch 1 not sealed")
	}
	raw, err := os.ReadFile(er.SchedulePath)
	if err != nil {
		t.Fatal(err)
	}
	return raw, er.ScheduleSHA256
}

// TestA7D9_P3_BindGateA: only BindGateA turns a pilot fault slot into a
// runnable plan, and only with a predeclared rung and a receipt digest.
func TestA7D9_P3_BindGateA(t *testing.T) {
	d := newD9Fx(t, []string{famLat})
	raw, sum := sealedPilotSchedule(t, d)
	lay := production.Layout{Root: filepath.Join(t.TempDir(), "plan-layout")}
	faultSeq := d.pilotSeq(factory.EpisodeModeControlledFault, famLat)
	healthySeq := d.pilotSeq(factory.EpisodeModeHealthy, "")
	pp, err := production.BuildPilotSlotPlan(d.pilot, raw, sum, lay, faultSeq, d.ref)
	if err != nil {
		t.Fatalf("BuildPilotSlotPlan: %v", err)
	}
	mustPass(t, "P3.BG1", "a pilot fault slot has no runnable plan before Gate-A (Plan nil, AwaitingGateA)",
		"plan_nil="+btoa(pp.Plan == nil)+" awaiting="+btoa(pp.AwaitingGateA()), pp.Plan == nil && pp.AwaitingGateA() && pp.Fault != nil)
	rung := pp.Fault.AdmissibleRungs[0]
	off := cloneParams(rung)
	for k, v := range off {
		off[k] = v + 1
	}
	_, e1 := pp.BindGateA(production.GateAParameters{ReceiptSHA256: hsum("r"), Params: off})
	mustPass(t, "P3.BG2", "BindGateA refuses params that are not a predeclared rung", errString(e1), e1 != nil)
	_, e2 := pp.BindGateA(production.GateAParameters{ReceiptSHA256: "not-a-sha", Params: rung})
	mustPass(t, "P3.BG3", "BindGateA refuses a malformed receipt digest", errString(e2), e2 != nil)
	missing := cloneParams(rung)
	for k := range missing {
		delete(missing, k)
		break
	}
	_, e3 := pp.BindGateA(production.GateAParameters{ReceiptSHA256: hsum("r"), Params: missing})
	mustPass(t, "P3.BG4", "BindGateA refuses a missing param (never defaulted)", errString(e3), e3 != nil)
	hp, err := production.BuildPilotSlotPlan(d.pilot, raw, sum, lay, healthySeq, d.ref)
	if err != nil {
		t.Fatalf("BuildPilotSlotPlan healthy: %v", err)
	}
	_, e4 := hp.BindGateA(production.GateAParameters{ReceiptSHA256: hsum("r"), Params: rung})
	mustPass(t, "P3.BG5", "BindGateA refuses a HEALTHY slot (healthy plan is complete without Gate-A)",
		errString(e4)+" healthy_plan_present="+btoa(hp.Plan != nil), e4 != nil && hp.Plan != nil)
	sched, err := production.DecodePilotSchedule(raw, sum, d.pilot.Authority)
	if err != nil {
		t.Fatal(err)
	}
	_, e5 := production.BuildSlotPlan(productionrun.PilotView(d.pilot), sched, sum, lay, faultSeq, factory.QualificationNone, d.ref)
	mustPass(t, "P3.BG6", "the D7 BuildSlotPlan path never yields a pilot fault plan", errString(e5), e5 != nil)
	receipt := hsum("a7-admitted-envelope")
	plan, e6 := pp.BindGateA(production.GateAParameters{ReceiptSHA256: receipt, Params: rung})
	ctxPinned := false
	for _, f := range plan.Files {
		if bytes.Contains(f.Raw, []byte(receipt)) {
			ctxPinned = true
		}
	}
	mustPass(t, "P3.BG7", "positive: a predeclared rung + receipt digest binds a plan whose context pins that receipt",
		errString(e6)+" receipt_pinned_in_plan_files="+btoa(ctxPinned), e6 == nil && ctxPinned && len(plan.FaultIDs) > 0)
}

// stageEnvelope writes an A7 synthetic Gate-A stage for want (optionally
// lying via mut) and returns the slot receipt envelope plus the embedded
// canonical qualification receipt.
func stageEnvelope(t *testing.T, want slotgatea.Binding, at time.Time, mut func(b *slotgatea.Binding)) ([]byte, []byte) {
	t.Helper()
	d := newD9Fx(t, nil)
	<-d.sim.Clock.After(at.Sub(d.sim.Clock.Now()))
	q := newQualifier(d.sim.Clock)
	q.mutate = mut
	dir := filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := q.Qualify(context.Background(), slotgatea.Request{Want: want, EvidenceDir: dir}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	env, err := slotgatea.LoadStageDir(dir, want.ActuatorID)
	if err != nil {
		t.Fatalf("LoadStageDir: %v", err)
	}
	qr, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(slotgatea.ReceiptDoc(want.ActuatorID))))
	if err != nil {
		t.Fatal(err)
	}
	return env, qr
}

// TestA7D9_P3_ArenaGateObservedCluster: A3 P1-A3-7. arena-gate admits the
// slot Gate-A receipt against the OBSERVED cluster and the receipt store
// (pilotgate.Pending.AdmitObserved, called before anything is deployed).
func TestA7D9_P3_ArenaGateObservedCluster(t *testing.T) {
	s, _ := production.Load()
	uid := s.Authority.Cohort.KubeSystemUID
	fam, _ := slotgatea.FamilyFor("F-SERVICE-LATENCY")
	params := map[string]int64{}
	for n, bd := range fam.Params {
		params[n] = bd.Min
	}
	at := time.Date(2026, 10, 15, 6, 0, 0, 0, time.UTC)
	want := slotgatea.Binding{BuildSHA256: a7GateBuild.ExecutableSHA256, GoVersion: a7GateBuild.GoVersion, Revision: a7GateBuild.VCSRevision,
		KubeContext: a7KubeContext, ClusterUID: uid, WorldBundleSHA256: hsum("a7-world"), ActuatorID: fam.ActuatorID, Family: fam.Family,
		Target: slotgatea.Target{Kind: fam.TargetKind, Service: "svc-007"}, Params: params}
	env, storeQR := stageEnvelope(t, want, at, nil)
	pending := func(declared string) *pilotgate.Pending {
		return &pilotgate.Pending{Receipt: env, DeclaredClusterUID: declared, Policy: slotgatea.DefaultPolicy(),
			Now: func() time.Time { return at.Add(10 * time.Minute) },
			Binding: production.PilotFaultBinding{WorldBundleSHA256: want.WorldBundleSHA256, ActuatorID: want.ActuatorID, Family: want.Family,
				TargetKind: want.Target.Kind, TargetService: want.Target.Service, TargetSlot: want.Target.Slot, Params: want.Params, ReceiptSHA256: sha(env)}}
	}
	obs := qualification.EnvironmentIdentity{KubeContext: a7KubeContext, ClusterUID: uid}
	v, reason, err := pending(uid).AdmitObserved(obs, a7GateBuild, storeQR, nil)
	mustPass(t, "P3.AG0", "positive: observed == declared == receipt cluster, store holds the embedded receipt -> admitted",
		"reason="+reason+" err="+errString(err), err == nil && reason == "" && v.Admitted())
	cases := []struct {
		id, what, want string
		declared       string
		obs            qualification.EnvironmentIdentity
		build          qualification.BuildIdentity
		store          []byte
		storeErr       error
		envMut         func(b *slotgatea.Binding)
	}{
		{"P3.AG1", "cluster UID not declared", pilotgate.RefuseClusterUIDUndeclared, "", obs, a7GateBuild, storeQR, nil, nil},
		{"P3.AG2", "observed cluster differs from the declared one", pilotgate.RefuseClusterUIDMismatch, uid,
			qualification.EnvironmentIdentity{KubeContext: a7KubeContext, ClusterUID: otherUID()}, a7GateBuild, storeQR, nil, nil},
		{"P3.AG3", "observed cluster empty (probe failed)", pilotgate.RefuseClusterUIDMismatch, uid,
			qualification.EnvironmentIdentity{KubeContext: a7KubeContext}, a7GateBuild, storeQR, nil, nil},
		{"P3.AG4", "declared == observed, but the receipt is bound to another cluster", production.RefuseGateAAttestationRejected, otherUID(),
			qualification.EnvironmentIdentity{KubeContext: a7KubeContext, ClusterUID: otherUID()}, a7GateBuild, storeQR, nil, nil},
		{"P3.AG5", "observed kube context differs from the receipt's", production.RefuseGateAAttestationRejected, uid,
			qualification.EnvironmentIdentity{KubeContext: "kind-a7-other", ClusterUID: uid}, a7GateBuild, storeQR, nil, nil},
		{"P3.AG6", "running arena-gate build differs (vcs_modified)", production.RefuseGateAAttestationRejected, uid, obs,
			qualification.BuildIdentity{ExecutableSHA256: a7GateBuild.ExecutableSHA256, GoVersion: a7GateBuild.GoVersion, VCSRevision: a7GateBuild.VCSRevision, VCSModified: true},
			storeQR, nil, nil},
		{"P3.AG7", "receipt store holds a different receipt", pilotgate.RefuseReceiptStoreMismatch, uid, obs, a7GateBuild,
			append(append([]byte(nil), storeQR...), ' '), nil, nil},
		{"P3.AG8", "receipt store holds the compact projection", pilotgate.RefuseReceiptStoreMismatch, uid, obs, a7GateBuild, compactJSON(storeQR), nil, nil},
		{"P3.AG9", "receipt store unreadable", pilotgate.RefuseReceiptStoreMismatch, uid, obs, a7GateBuild, nil, errors.New("a7: store missing"), nil},
	}
	for _, c := range cases {
		_, r, err := pending(c.declared).AdmitObserved(c.obs, c.build, c.store, c.storeErr)
		mustPass(t, c.id, "refused "+c.want+" ("+c.what+")", "reason="+r+" err="+errString(err), err != nil && r == c.want)
	}
	// Envelope whose own binding lies about the world: refused even with the
	// right cluster and store.
	lie, lieQR := stageEnvelope(t, want, at, func(b *slotgatea.Binding) { b.WorldBundleSHA256 = hsum("a7-other-world") })
	p := pending(uid)
	p.Receipt = lie
	p.Binding.ReceiptSHA256 = sha(lie)
	_, r, err := p.AdmitObserved(obs, a7GateBuild, lieQR, nil)
	mustPass(t, "P3.AG10", "refused GATE_A_ATTESTATION_REJECTED (envelope bound to another world)", "reason="+r+" err="+errString(err),
		err != nil && r == production.RefuseGateAAttestationRejected)
}

func compactJSON(b []byte) []byte {
	var out bytes.Buffer
	_ = json.Compact(&out, b)
	return out.Bytes()
}

// TestA7D9_P3_GateARegistryGuard: D9-010. The historical entry point fails
// closed; the sealed entry point refuses unset, protected or foreign roots
// before any probe or qualification. Everything lives under t.TempDir(): the
// guard's Home is a temp dir, so the real historical roots are never touched.
func TestA7D9_P3_GateARegistryGuard(t *testing.T) {
	probes, quals := 0, 0
	probe := func(context.Context, gatea.Plan, int) (gatea.Baseline, error) { probes++; return gatea.Baseline{}, nil }
	qualify := func(context.Context, gatea.Plan, int) ([]byte, error) { quals++; return nil, nil }
	plan := gatea.Plan{AuthoritySHA256: hsum("a7-authority"), Family: famLat}
	_, err := gatea.RunLadderOnce(context.Background(), plan, gatea.Build{}, probe, qualify)
	mustPass(t, "P3.RG1", "RunLadderOnce (compiled-in Day 7 root) fails closed before any probe/qualification",
		errString(err)+" probes="+itoa(probes)+" quals="+itoa(quals), err != nil && probes == 0 && quals == 0)
	home := t.TempDir()
	state := filepath.Join(home, "arena-day9-state")
	for _, d := range []string{"arena-day7-state", "arena-day8-state", "arena-day9-state"} {
		_ = os.MkdirAll(filepath.Join(home, d), 0o700)
	}
	_ = os.Symlink(filepath.Join(home, "arena-day8-state"), filepath.Join(state, "a7-link"))
	guard := gatea.RootGuard{Home: home, Within: state}
	cases := []struct {
		id, what string
		spec     gatea.RegistrySpec
	}{
		{"P3.RG2", "no registry root", gatea.RegistrySpec{AuthoritySHA256: plan.AuthoritySHA256}},
		{"P3.RG3", "root inside a protected historical state root", gatea.RegistrySpec{Root: filepath.Join(home, "arena-day7-state", "reg"), AuthoritySHA256: plan.AuthoritySHA256}},
		{"P3.RG4", "historical registry name as a path component", gatea.RegistrySpec{Root: filepath.Join(state, "factory-v4-gate-a-attempt-registry-v1"), AuthoritySHA256: plan.AuthoritySHA256}},
		{"P3.RG5", "symlink that resolves into protected state", gatea.RegistrySpec{Root: filepath.Join(state, "a7-link", "reg"), AuthoritySHA256: plan.AuthoritySHA256}},
		{"P3.RG6", "root outside the Day 9 state root (Within)", gatea.RegistrySpec{Root: filepath.Join(home, "elsewhere", "reg"), AuthoritySHA256: plan.AuthoritySHA256}},
		{"P3.RG7", "spec authority is not the plan's", gatea.RegistrySpec{Root: filepath.Join(state, "reg"), AuthoritySHA256: hsum("a7-other-authority")}},
		{"P3.RG8", "relative root", gatea.RegistrySpec{Root: "arena-day9-state/reg", AuthoritySHA256: plan.AuthoritySHA256}},
	}
	for _, c := range cases {
		probes, quals = 0, 0
		_, err := gatea.RunLadderOnceAt(context.Background(), c.spec, guard, plan, gatea.Build{}, probe, qualify)
		created := false
		if c.spec.Root != "" && filepath.IsAbs(c.spec.Root) {
			_, serr := os.Stat(c.spec.Root)
			created = serr == nil
		}
		mustPass(t, c.id, "refused before any probe/qualification and nothing created ("+c.what+")",
			errString(err)+" probes="+itoa(probes)+" quals="+itoa(quals)+" root_created="+btoa(created), err != nil && probes == 0 && quals == 0 && !created)
	}
	note(t, "P3.RG9", "OBSERVATION", "gatea-run uses only the sealed registry (static review of cmd/arena-factory-production)",
		"gatea-run loads a sha256-pinned run config, sets RootGuard.Within to its state root, opens RunLadderOnceAt with ExpectHead from the external "+
			"witness ledger and appends the post-run head; no flag names a root. Main-package code: not black-box testable, reviewed statically.")
	_ = strings.TrimSpace
}

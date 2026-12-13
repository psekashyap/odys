package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The golden slot: LOCAL-RESEARCH-V1 lr-d4-p14 P000002 (F06 BAD_DEPLOY,
// sealed, QUALIFIED Gate-A, TRAINABLE). testdata holds byte-identical
// copies of its pilot authority (sha256 8da91a61...) and plan/targets.json
// (sha256 85dad680...).
const (
	goldenAuthority = "testdata/bad-deploy-authority.json"
	goldenTargets   = "testdata/bad-deploy-targets.json"
	goldenEpisode   = "ep-5e0000a25e5e5e5e5e5e"
	// goldenDerivedEpisode is the episode id the slot's candidate key
	// derives; goldenEpisode carries the public scrub's 5e..5e pattern, so
	// it is not what the key derives (the draw key and candidate id are).
	goldenDerivedEpisode = "ep-630753cdef09dd2a1b5f"
	goldenGateA          = "ep-5e0000675e5e5e5e5e5e"
	goldenBundle         = "d4e2abeccabca3bc72e3ecd56e874a63c435137753c34a2106b4b79ad85d8091"
	goldenAuthSHA        = "ac685fa88dac573e981d08204968b437518cc114e1a1f33032e28bac56271319"
	// From the sealed epoch schedule (epochs/E0001/SCHEDULE.json, P000002).
	goldenMaterialized = "f14b892d0e4677761243355ba57b41b68f2d845929333f4a8ca5c74db614e075"
	goldenDrawKey      = "164117401201553ced6111451d3a924675df7930ddc7afa075c15f1f4959372d"
	goldenCandidate    = "D9_MULTISEED_PILOT_V1-P000002-small_sparse-1885251172-HEALTHY_LOW"
)

// goldenGateAArgs is the sealed Gate-A QUAL-DRIVER.json deploy_args of the
// golden slot (gate-a/config/QUAL-DRIVER.json).
var goldenGateAArgs = []string{"-seed", "1885251172", "-regime", "small_sparse", "-generator-sha", "970428482ea627741b65b9580209f74c3f7f5b51",
	"-world-schema-version", "v1", "-generation-config-version", "v4", "-load-profile", "HEALTHY_LOW", "-episode-id", goldenGateA,
	"-profile-name", "kind-local", "-arena-image-repository", "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	"-arena-image-digest", "sha256:c2b9b0bc3f6a38ee1343d4aa54de10cebff302eaa89e4d70a57dab070d4eefaf", "-cluster-cpu-milli", "12000",
	"-cluster-memory-mib", "48128", "-cluster-pods", "165", "-trace-sink", "-episode-load-profile-traffic"}

func runTool(t *testing.T, args ...string) (Output, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	var o Output
	if code == 0 {
		if err := json.Unmarshal(out.Bytes(), &o); err != nil {
			t.Fatalf("output: %v", err)
		}
	}

	return o, errb.String(), code
}

// TestGoldenLRD4P14P000002 reproduces the sealed V1 slot's world and its
// F06 target from the production judge and eligibility code: in the
// unkeyed (service-name) order svc-018 is one of the 5 eligible targets
// with exactly the sealed Gate-A target fact; in the pilot selector's keyed
// order at the slot's sequence 2 it is the first, as sealed, and the
// candidate identities are the sealed ones.
func TestGoldenLRD4P14P000002(t *testing.T) {
	// The sealed stage environment (RUNNER.json experiment_env).
	t.Setenv("ARENA_MINIO_IMAGE_CONTRACT", "arena.minio-image.v2")
	o, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode, "-gate-a-episode-id", goldenGateA)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if o.AuthoritySHA256 != goldenAuthSHA || o.MinIOImageContract != "arena.minio-image.v2" {
		t.Fatalf("authority sha %s", o.AuthoritySHA256)
	}
	if o.Verdict != "ELIGIBLE" || o.WorldBundle != goldenBundle || o.Materialized != goldenMaterialized {
		t.Fatalf("verdict %s bundle %s materialized %s (%s)", o.Verdict, o.WorldBundle, o.Materialized, o.Detail)
	}
	if o.TargetMilli != 348 || o.TargetPeakMilli != 348 || o.SafePeakMilli != 1395 || o.AsyncProvider != "kafka" {
		t.Fatalf("load %d/%d/%d %s", o.TargetMilli, o.TargetPeakMilli, o.SafePeakMilli, o.AsyncProvider)
	}
	if o.Family != "BAD_DEPLOY" || o.ActuatorID != "F-BAD-DEPLOY" || o.TargetRule != "SERVICE_WITH_SYNC_CALLERS_SINGLE_REPLICA" ||
		!reflect.DeepEqual(o.Rung, map[string]int64{"bad_variant": 1, "restore_on_recover": 1}) {
		t.Fatalf("family %+v", o)
	}
	if len(o.Eligible) != 5 { // schedule controlled_fault.eligible_targets
		t.Fatalf("eligible %+v", o.Eligible)
	}
	var svc018 *Target
	for i := range o.Eligible {
		if o.Eligible[i].Service == "svc-018" {
			svc018 = &o.Eligible[i]
		}
	}
	// The sealed slot's Gate-A target fact (QUAL-DRIVER.json target_fact).
	if svc018 == nil || svc018.ExpectedRPS != 2.5404 || svc018.MinCallerTimeoutMs != 1000 || svc018.WorstCallLatencyMs != 10 {
		t.Fatalf("svc-018 is not an eligible target with the sealed fact: %+v", o.Eligible)
	}
	if o.First == nil || o.First.Service != "svc-004" || o.Sequence != 0 || o.PilotCandidate != nil {
		t.Fatalf("unkeyed first %+v", o.First)
	}
	if !reflect.DeepEqual(o.GateAArgs, goldenGateAArgs) {
		t.Fatalf("gate-a deploy args\n got %q\nwant %q", o.GateAArgs, goldenGateAArgs)
	}

	k, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode, "-sequence", "2")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if k.First == nil || k.First.Service != "svc-018" || k.First.ExpectedRPS != 2.5404 || len(k.Eligible) != 5 {
		t.Fatalf("keyed order at sequence 2: %+v", k.Eligible)
	}
	if c := k.PilotCandidate; c == nil || c.EpisodeID != goldenDerivedEpisode || c.DrawKey != goldenDrawKey || c.CandidateID != goldenCandidate {
		t.Fatalf("pilot candidate %+v", k.PilotCandidate)
	}
	t.Logf("unkeyed %+v; keyed(seq 2) %+v", o.Eligible, k.Eligible)
}

// TestOverridesAndRefusals: a seed override judges another world; a
// mismatched deployment, an unadmitted family and missing flags refuse.
func TestOverridesAndRefusals(t *testing.T) {
	o, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode, "-seed", "1901000001")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if o.World.Seed != 1901000001 || o.WorldBundle == goldenBundle {
		t.Fatalf("override not applied: %+v", o.World)
	}
	if _, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode, "-family", "REDIS_SLOW"); code != 1 || !strings.Contains(stderr, "not admitted") {
		t.Fatalf("unadmitted family: %d %s", code, stderr)
	}
	if _, _, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets); code != 2 {
		t.Fatalf("missing -episode-id: %d", code)
	}
	if _, stderr, code := runTool(t, "-authority", goldenTargets, "-world", goldenTargets, "-episode-id", goldenEpisode); code != 1 || !strings.Contains(stderr, "authority") {
		t.Fatalf("a targets file is not an authority: %d %s", code, stderr)
	}
}

// TestAnotherGeneratorSHA records what a V2 runtime revision does to the
// judgment: the deploy path refuses a runtime image whose OCI revision is
// not the executable's, so a V2 controller needs a V2-revision runtime and
// its generator SHA changes. The judgment is reported, never assumed.
func TestAnotherGeneratorSHA(t *testing.T) {
	base, _, _ := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode)
	alt, stderr, code := runTool(t, "-authority", goldenAuthority, "-world", goldenTargets, "-episode-id", goldenEpisode,
		"-generator-sha", "0123456789abcdef0123456789abcdef01234567")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if alt.WorldBundle == base.WorldBundle && alt.WorldBundle != "" {
		t.Fatalf("the bundle digest does not bind the generator SHA")
	}
	t.Logf("other generator SHA: verdict %s (%s) bundle %s eligible %+v; C12: %s %+v", alt.Verdict, alt.Detail, alt.WorldBundle, alt.Eligible, base.Verdict, base.Eligible)
}

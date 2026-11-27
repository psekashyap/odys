package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// B, D: the live producer joins the real campaign context with the
// deployed world's generator identity, keeps requested, effective and
// observed load apart, and derives the observed load from the archived
// observation window only.
func TestLiveProducerRecordsRealProvenanceAndObservedLoad(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	target := (float64(w.world.LoadProfile.TargetMilliRPS) / 1000)
	brain := view(t, brainview.CaptureComplete, healthySeries(w, 0.95*target, 6, 0.2, 0.1)...)
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if err != nil {
		t.Fatal(err)
	}

	p := s.Provenance
	c := validCampaign()
	if p == nil || p.Program != c.Program || p.CampaignOrigin != c.CampaignOrigin || *p.CampaignGeneration != *c.CampaignGeneration ||
		p.RuntimeCohortID != c.RuntimeCohortID || p.CampaignAuthoritySHA256 != c.CampaignAuthoritySHA256 ||
		p.SelectionMode != c.SelectionMode || p.QualificationMode != c.QualificationMode {
		t.Fatalf("provenance is not the campaign context: %+v", p)
	}
	if p.GeneratorSHA != w.world.GeneratorSHA || p.GeneratorConfigVersion != "v4" || p.WorldSchemaVersion != w.world.WorldSchemaVersion {
		t.Fatalf("generator identity is not the deployed world's: %+v", p)
	}

	l := s.LoadProfile
	if l == nil || l.Requested != *w.world.LoadProfile || l.Effective == nil || l.Effective.EffectiveMilliRPS != w.world.LoadProfile.TargetMilliRPS {
		t.Fatalf("requested/effective load: %+v", l)
	}
	if l.Observed.ObservedRPS == nil || math.Abs(*l.Observed.ObservedRPS-0.95*target) > 1e-9 {
		t.Fatalf("observed rps %v, the ingress counters carried %v", l.Observed.ObservedRPS, 0.95*target)
	}
	if l.Observed.ObservedIngressErrorRatio == nil || *l.Observed.ObservedIngressErrorRatio != 0 {
		t.Fatalf("observed ingress error ratio %v", l.Observed.ObservedIngressErrorRatio)
	}
	if l.Observed.ObservedConcurrency == nil || *l.Observed.ObservedConcurrency != 6 {
		t.Fatalf("observed concurrency %v", l.Observed.ObservedConcurrency)
	}
	// No resource evidence was supplied: pressure is never synthesized.
	if l.Observed.ObservedCPUPressure != nil || l.Observed.ObservedMemoryPressure != nil {
		t.Fatal("cpu/memory pressure was synthesized")
	}
	raw, _ := json.Marshal(l)
	for _, want := range []string{`"requested":{`, `"effective":{`, `"observed":{`, `"observed_cpu_pressure":null`, `"observed_memory_pressure":null`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("load record lacks %s", want)
		}
	}
	if s.ScientificManifestSHA256 == "" || s.TopologyReferenceSet == nil || s.TopologyReferenceSet.Mode != ReferenceSetEmpty {
		t.Fatalf("sidecar not bound to its manifest/reference set: %+v", s)
	}
}

// G, B: missing evidence the profile needs never yields
// LOAD_PROFILE_QUALIFIED=YES, whether the signal was not scraped, the metric
// plane failed or nothing was archived -- while CPU and memory without a
// sampler are MISSING (never zero) and alone do not fail a valid NORMAL
// episode's load qualification (they make its dataset fitness REVIEW).
func TestLiveProducerMissingTelemetryNeverQualifies(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	target := (float64(w.world.LoadProfile.TargetMilliRPS) / 1000)

	full, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, healthySeries(w, target, 2, 0.2, 0.1)...)))
	if err != nil {
		t.Fatal(err)
	}
	if full.LoadProfile.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("a valid NORMAL episode failed for want of CPU/memory evidence: %+v", full.LoadProfile)
	}
	if stateOf(t, full, SignalCPUUsage+"/svc-000") != SignalMissing || stateOf(t, full, SignalMemoryWorkingSet+"/svc-000") != SignalMissing {
		t.Fatal("unsampled CPU/memory is not MISSING")
	}
	if full.LoadProfile.Observed.ObservedCPUPressure != nil || full.LoadProfile.Observed.ObservedMemoryPressure != nil {
		t.Fatal("missing CPU/memory pressure became a value")
	}

	noIngress, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete,
		raw("inflight_requests", map[string]string{"service": "svc-000"}, constantValue(1)))))
	if err != nil {
		t.Fatal(err)
	}
	if stateOf(t, noIngress, SignalIngressRequests+"/svc-000") != SignalMissing ||
		noIngress.LoadProfile.Observed.ObservedRPS != nil || !hasLoadReason(noIngress, LoadReasonObservedRPSMissing) {
		t.Fatalf("missing ingress counters: %+v", noIngress.LoadProfile)
	}

	failed, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureIncomplete, healthySeries(w, target, 2, 0.2, 0.1)...)))
	if err != nil {
		t.Fatal(err)
	}
	if stateOf(t, failed, SignalIngressRequests+"/svc-000") != SignalCollectionFailed ||
		failed.LoadProfile.Observed.ObservedRPS != nil || failed.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("a failed metric plane produced observations: %+v", failed.LoadProfile)
	}

	none, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.NotTrainable, nil))
	if err != nil {
		t.Fatal(err)
	}
	if none.TelemetryCompleteness != nil || none.DatasetFitness != FitnessExclude || none.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("an episode with no archived view: %+v", none)
	}
}

// H: an observed zero stays a zero, distinct from MISSING.
func TestLiveProducerObservedZeroIsNotMissing(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete,
		healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 0, 0, 0)...)))
	if err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, SignalIngressInflight+"/svc-000"); got != SignalObservedZero {
		t.Fatalf("all-zero in-flight gauge classified %s", got)
	}
	if got := stateOf(t, s, SignalCPUUsage+"/svc-000"); got != SignalMissing {
		t.Fatalf("unsampled cpu usage classified %s", got)
	}
	if c := s.LoadProfile.Observed.ObservedConcurrency; c == nil || *c != 0 {
		t.Fatalf("observed zero concurrency %v", c)
	}
}

// I: the queue-pressure profile requires queue evidence: absent consumer
// series leave queue pressure unknown (never zero) and the profile
// unqualified; present series yield the consumer utilization.
func TestLiveProducerQueuePressureNeedsQueueEvidence(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyQueuePressure, eligible(5))
	req := *w.world.LoadProfile
	target := (float64(req.TargetMilliRPS) / 1000)
	ingressOnly := healthySeries(w, target, 2, 0, 0)[:2]
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, ingressOnly...)))
	if err != nil {
		t.Fatal(err)
	}
	if s.LoadProfile.Observed.ObservedQueuePressure != nil || !hasLoadReason(s, LoadReasonQueuePressureMissing) ||
		s.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("queue pressure without queue evidence: %+v", s.LoadProfile)
	}

	s, err = ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete,
		healthySeries(w, target, 2, req.PredictedQueuePressure, 0)...)))
	if err != nil {
		t.Fatal(err)
	}
	if q := s.LoadProfile.Observed.ObservedQueuePressure; q == nil || math.Abs(*q-req.PredictedQueuePressure) > 1e-9 ||
		hasLoadReason(s, LoadReasonQueuePressureMissing) || s.LoadProfile.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("queue pressure from consumer evidence: %v %+v", q, s.LoadProfile)
	}
}

// J: the datastore-pressure profile requires datastore evidence.
func TestLiveProducerDBPressureNeedsDatastoreEvidence(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyDBPressure, eligible(5))
	target := (float64(w.world.LoadProfile.TargetMilliRPS) / 1000)
	ingressOnly := healthySeries(w, target, 2, 0, 0)[:2]
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, ingressOnly...)))
	if err != nil {
		t.Fatal(err)
	}
	if s.LoadProfile.Observed.ObservedDBPressure != nil || !hasLoadReason(s, LoadReasonDBPressureMissing) ||
		s.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("db pressure without datastore evidence: %+v", s.LoadProfile)
	}

	s, err = ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, healthySeries(w, target, 2, 0.2, 1)...)))
	if err != nil {
		t.Fatal(err)
	}
	// One in-flight contention-row update on average: N/(1+N) = 0.5.
	if d := s.LoadProfile.Observed.ObservedDBPressure; d == nil || math.Abs(*d-0.5) > 1e-9 {
		t.Fatalf("db pressure from datastore evidence: %v", d)
	}
}

// C: a qualification episode is recorded as one and is never dataset-fit
// as a campaign sample.
func TestLiveProducerQualificationEpisodeIsNotACampaignSample(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	in := liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 2, 0.2, 0.1)...))
	in.Campaign.SelectionMode, in.Campaign.QualificationMode = SelectionQualificationTarget, QualificationLive
	s, err := ProduceEpisodeEvidence(in)
	if err != nil {
		t.Fatal(err)
	}
	if s.Provenance.IsCampaignSample() || !hasDQ(s, DQNotCampaignSample) || s.DatasetFitness == FitnessInclude {
		t.Fatalf("qualification episode: %+v", s)
	}

	// A qualification run claiming campaign sampling is invalid provenance:
	// excluded, never a sample.
	in.Campaign.SelectionMode = SelectionCampaignSampling
	s, err = ProduceEpisodeEvidence(in)
	if err != nil {
		t.Fatal(err)
	}
	if s.DatasetFitness != FitnessExclude || !hasDQ(s, DQProvenanceInvalid) {
		t.Fatalf("masquerading qualification episode: %+v", s)
	}
}

// K: the verdict is the written manifest's, for both verdicts and every
// evidence variant; the manifest is never written; a manifest of another
// episode is refused.
func TestLiveProducerNeverRewritesTheScientificVerdict(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	views := [][]byte{
		nil,
		view(t, brainview.CaptureComplete, healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 2, 0.2, 0.1)...),
		view(t, brainview.CaptureIncomplete, healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 2, 0.2, 0.1)...),
	}
	var sidecars []DQSidecar
	authoritative := map[string]dataset.Disposition{}
	n := 0
	for _, verdict := range []dataset.Disposition{dataset.Trainable, dataset.NotTrainable} {
		for _, brain := range views {
			n++
			in := liveEvidence(t, w, verdict, brain)
			in.EpisodeID = "ep-k-" + string(rune('a'+n))
			in.Manifest.EpisodeID = in.EpisodeID
			before, _ := json.Marshal(in.Manifest)
			s, err := ProduceEpisodeEvidence(in)
			if err != nil {
				t.Fatal(err)
			}
			after, _ := json.Marshal(in.Manifest)
			if !bytes.Equal(before, after) {
				t.Fatal("the producer mutated the manifest")
			}
			if s.ScientificVerdict != verdict {
				t.Fatalf("verdict %s rewritten to %s", verdict, s.ScientificVerdict)
			}
			if verdict == dataset.NotTrainable && s.DatasetFitness != FitnessExclude {
				t.Fatalf("NOT_TRAINABLE fitness %s", s.DatasetFitness)
			}
			sidecars = append(sidecars, s)
			authoritative[in.EpisodeID] = verdict
		}
	}
	review, err := ReviewCorpus(sidecars, authoritative)
	if err != nil || review.ScientificVerdictRewriteCount != 0 {
		t.Fatalf("review %+v %v", review, err)
	}
	t.Logf("SCIENTIFIC_VERDICT_REWRITE_COUNT=%d over %d live sidecars", review.ScientificVerdictRewriteCount, review.Episodes)

	in := liveEvidence(t, w, dataset.Trainable, nil)
	in.EpisodeID = "ep-other"
	if _, err := ProduceEpisodeEvidence(in); !errors.Is(err, ErrInvalidLiveEvidence) {
		t.Fatalf("a manifest of another episode was accepted: %v", err)
	}
	in = liveEvidence(t, w, dataset.Trainable, nil)
	in.Manifest.Decision.Reasons = []dataset.Reason{dataset.ReasonWorkloadNotObserved}
	if _, err := ProduceEpisodeEvidence(in); !errors.Is(err, ErrInvalidLiveEvidence) {
		t.Fatalf("an invalid manifest was accepted: %v", err)
	}
}

// M: deterministic inputs give a byte-identical sidecar; the inputs are
// never mutated.
func TestLiveProducerIsDeterministic(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	brain := view(t, brainview.CaptureComplete, healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 2, 0.2, 0.1)...)
	brainCopy := append([]byte(nil), brain...)
	enc := func() []byte {
		s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := canonicalIndentedJSON(s)
		if err != nil {
			t.Fatal(err)
		}

		return raw
	}
	a, b := enc(), enc()
	if !bytes.Equal(a, b) {
		t.Fatal("same live evidence, different sidecar bytes")
	}
	if !bytes.Equal(brain, brainCopy) {
		t.Fatal("the producer mutated the archived BrainView bytes")
	}

	root := t.TempDir()
	s, _ := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if _, err := WriteDQSidecar(root, s); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDQSidecar(root, s); err != nil {
		t.Fatalf("an identical re-write was refused: %v", err)
	}
}

// L: the sidecar carries the evaluator-private material it exists for, and
// none of it can reach the Brain-visible view: the producer only reads the
// view, and the view's schema has no field for any of it.
func TestLiveSidecarIsPrivateAndTheViewCannotCarryIt(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	brain := view(t, brainview.CaptureComplete, healthySeries(w, (float64(w.world.LoadProfile.TargetMilliRPS)/1000), 2, 0.2, 0.1)...)
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if err != nil {
		t.Fatal(err)
	}
	private := []string{
		s.Topology.NormalizedTopologyFingerprint, s.Topology.ExactTopologyFingerprint,
		s.Provenance.CampaignOrigin, s.Provenance.RuntimeCohortID, s.Provenance.CampaignAuthoritySHA256,
		string(s.LoadProfile.Requested.Profile), "novelty_score", "near_duplicate", "dataset_fitness", "scientific_verdict",
	}
	for _, token := range private {
		if strings.Contains(string(brain), token) {
			t.Fatalf("Brain-visible view carries private %q", token)
		}
	}
	// A sidecar is never a decodable BrainView.
	if _, err := decodeArchivedBrainView(mustJSON(t, s)); err == nil {
		t.Fatal("a DQ sidecar decodes as a BrainView")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// burstCounter is the ingress counter of the driver's bursty shape: base
// rps throughout, peak rps in the first 5 s of every minute.
func burstCounter(base, peak float64) func(int) float64 {
	return func(i int) float64 {
		at := float64(i) * liveStep.Seconds()
		bursts := 0.0
		if at >= 5 {
			bursts = math.Floor((at-5)/60) + 1
		}

		return base*at + (peak-base)*5*bursts
	}
}

// B: the burst profile requires burst evidence. A burst-shaped ingress
// counter qualifies; a flat one does not realize the burst; too few steps
// leave the shape unobserved (missing, never assumed).
func TestLiveProducerBurstProfileNeedsBurstEvidence(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyBurst, eligible(10))
	req := *w.world.LoadProfile
	base, peak := (float64(req.TargetMilliRPS) / 1000), (float64(req.TargetPeakMilliRPS) / 1000)
	inflight := raw("inflight_requests", map[string]string{"service": "svc-000"}, constantValue(2))
	ingress := func(counter func(int) float64) brainview.RawSeries {
		return raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counter)
	}

	shaped, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, ingress(burstCounter(base, peak)), inflight)))
	if err != nil {
		t.Fatal(err)
	}
	e := shaped.LoadProfile.Observed.ObservedBurstExcess
	if e == nil || math.Abs(*e-RequestedBurstExcess(req)) > 1e-9 || shaped.LoadProfile.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("burst-shaped ingress: excess %v want %v, %+v", e, RequestedBurstExcess(req), shaped.LoadProfile)
	}

	flat, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, ingress(counterPerSecond(ExpectedMeanRPS(req))), inflight)))
	if err != nil {
		t.Fatal(err)
	}
	if !hasLoadReason(flat, LoadReasonBurstNotRealized) || flat.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("flat ingress for a burst profile: %+v", flat.LoadProfile)
	}

	short := ingress(burstCounter(base, peak))
	short.Samples = short.Samples[:4]
	sparse, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, short, inflight)))
	if err != nil {
		t.Fatal(err)
	}
	if sparse.LoadProfile.Observed.ObservedBurstExcess != nil || !hasLoadReason(sparse, LoadReasonBurstMissing) ||
		sparse.LoadProfile.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("unobserved burst shape: %+v", sparse.LoadProfile)
	}

	// The same flat counter fully qualifies a steady profile: burst
	// evidence is required of the burst profile only.
	normal := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	steady, err := ProduceEpisodeEvidence(liveEvidence(t, normal, dataset.Trainable, view(t, brainview.CaptureComplete,
		ingress(counterPerSecond((float64(normal.world.LoadProfile.TargetMilliRPS)/1000))), inflight)))
	if err != nil {
		t.Fatal(err)
	}
	if steady.LoadProfile.LoadProfileQualified != LoadQualifiedYes || steady.LoadProfile.Observed.ObservedBurstExcess != nil {
		t.Fatalf("a steady profile asked for burst evidence: %+v", steady.LoadProfile)
	}
}

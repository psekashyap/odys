package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrInvalidLiveEvidence reports live episode evidence the producer cannot
// use. It never produces a sidecar from it.
var ErrInvalidLiveEvidence = errors.New("factory: invalid live episode evidence")

// Factory-v4 expected signals. Every one is classified by the telemetry
// completeness contract; the observed load is derived only from signals in
// an OBSERVED state.
const (
	SignalIngressRequests  = "ingress_http_requests"
	SignalIngressInflight  = "ingress_inflight"
	SignalQueueConsumeBusy = "queue_consume_busy"
	SignalPostgresUpdate   = "postgres_update_busy"
)

// Evidence notes the producer always records about its derivations.
const (
	NoteIngestionLagUnknown = "ingestion lag is not measured by the Prometheus range capture or the kubelet resource sampler; ingestion_lag_seconds is null"
	NoteDBPressureModel     = "observed_db_pressure is N/(1+N), N the mean number of in-flight PostgreSQL contention-row updates over the window (Little's law on datastore_duration_seconds_sum, lock wait included)"
	NoteQueuePressureModel  = "observed_queue_pressure is the busiest queue's consumer busy time per second (queue_consume_duration_seconds_sum) divided by its consumer concurrency"
	NoteObservedRPSWindow   = "observed_rps, observed_concurrency and observed_ingress_error_ratio are the world's own ingress counters over the archived observation window"
	NoteBurstExcessModel    = "observed_burst_excess is (max - median) / median of the ingress per-step rates, times step / burst window: (peak - base) / base when a burst falls inside one step"
)

// LiveEpisodeEvidence is the real evidence of one finished live episode,
// gathered after scientific admission wrote its manifest. Every field comes
// from the run; nothing is synthesized.
type LiveEpisodeEvidence struct {
	EpisodeID string
	Campaign  CampaignProvenance
	// World is the generated world the episode deployed.
	World worldgen.WorldSpec
	// ServiceSlots is the deployed world's private per-service slot truth.
	ServiceSlots map[string]config.SlotGroundTruth
	// IngressServices are the services the traffic driver sends to.
	IngressServices []string
	// Effective is the arrival process the driver was configured with; nil
	// when the episode never got that far.
	Effective *EffectiveLoad
	// BrainView is the archived observation-window BrainView; nil when the
	// episode archived none.
	BrainView []byte
	// MetricStep is the metric capture step.
	MetricStep time.Duration
	// Manifest is the written dataset manifest, read back, and
	// ManifestSHA256 the SHA-256 of its bytes.
	Manifest       dataset.Manifest
	ManifestSHA256 string
	Reference      ReferenceSet
	// Resources is the episode's kubelet CPU/memory sampler evidence; nil
	// when no sampler ran (every resource signal is then MISSING).
	Resources *resourceusage.Evidence
	// SelectionNotes record how the episode was selected (a campaign
	// sample's verified selection freeze); evidence notes only, they never
	// change any outcome.
	SelectionNotes []string
	// ControlledFault is set only for a CONTROLLED_FAULT production episode:
	// its load is then qualified by controlled_fault_load_qualification v1
	// over the pre-injection segment. It is nil for every HEALTHY episode,
	// whose sidecar is produced exactly as before.
	ControlledFault *ControlledFaultEvidence
	// CompoundFault (compound episodes) is member B's target on the same
	// pre-fault segment [window start, member A's application): B's own
	// segment would contain A's active fault. Nil for every other episode.
	CompoundFault *ControlledFaultEvidence
}

// ProduceEpisodeEvidence builds the evaluator-private Factory-v4 DQ sidecar
// of one live episode. The scientific verdict is read from the written
// manifest and only copied: the sidecar references it and never owns it.
func ProduceEpisodeEvidence(in LiveEpisodeEvidence) (DQSidecar, error) {
	bad := func(format string, args ...any) (DQSidecar, error) {
		return DQSidecar{}, fmt.Errorf("%w: %s", ErrInvalidLiveEvidence, fmt.Sprintf(format, args...))
	}
	if in.Manifest.EpisodeID != in.EpisodeID {
		return bad("manifest episode %q is not episode %q", in.Manifest.EpisodeID, in.EpisodeID)
	}
	if err := in.Manifest.Validate(); err != nil {
		return bad("scientific manifest: %v", err)
	}
	if !sha256Pattern.MatchString(in.ManifestSHA256) {
		return bad("scientific manifest sha256 %q", in.ManifestSHA256)
	}
	if in.Reference.Mode != ReferenceSetEmpty && in.Reference.Mode != ReferenceSetFile {
		return bad("topology reference set mode %q", in.Reference.Mode)
	}

	notes := append([]string{NoteIngestionLagUnknown}, in.SelectionNotes...)
	var telemetry *TelemetryCompletenessReport
	var resources *ResourceUsageRecord
	var observed ObservedLoad
	var archived *brainview.BrainView
	if in.BrainView == nil {
		notes = append(notes, "no archived observation-window BrainView: telemetry completeness and observed load are unavailable")
	} else {
		view, err := decodeArchivedBrainView(in.BrainView)
		if err != nil {
			return bad("archived BrainView: %v", err)
		}
		archived = &view
		report, obs, rec, more, err := observeLiveEpisode(in, view)
		if err != nil {
			return DQSidecar{}, err
		}
		telemetry, observed, resources = &report, obs, &rec
		notes = append(notes, more...)
	}

	var cf *ControlledFaultLoadRecord
	if in.ControlledFault != nil {
		pre, rec, more, err := observeControlledFault(in, archived)
		if err != nil {
			return DQSidecar{}, err
		}
		observed, cf = pre, &rec
		notes = append(notes, more...)
	}

	var cfB *ControlledFaultLoadRecord
	if in.CompoundFault != nil {
		if in.ControlledFault == nil || !in.CompoundFault.InjectionAt.Equal(in.ControlledFault.InjectionAt) ||
			in.CompoundFault.TargetService == in.ControlledFault.TargetService {
			return bad("compound member B is judged on member A's pre-fault segment, at another target")
		}
		b := in
		b.ControlledFault = in.CompoundFault
		_, rec, more, err := observeControlledFault(b, archived)
		if err != nil {
			return DQSidecar{}, err
		}
		cfB = &rec
		notes = append(notes, "compound_fault_load: member B "+in.CompoundFault.TargetService+" on member A's pre-fault segment")
		notes = append(notes, more...)
	}

	load, err := QualifyLoadProfile(in.World, in.Effective, observed)
	if err != nil {
		return DQSidecar{}, err
	}
	if cf != nil {
		done := finishControlledFault(*cf, load)
		cf = &done
	}
	if cfB != nil {
		done := finishControlledFault(*cfB, load)
		cfB = &done
	}
	topology, err := AssessTopologyDiversity(in.World, in.EpisodeID, in.Reference.Worlds)
	if err != nil {
		return DQSidecar{}, err
	}
	provenance := provenanceFor(in.Campaign, in.World)
	record := in.Reference.Record()

	return EvaluateDQ(DQInput{
		EpisodeID:                in.EpisodeID,
		ScientificVerdict:        in.Manifest.Decision.Disposition,
		World:                    in.World,
		Provenance:               &provenance,
		Load:                     &load,
		Telemetry:                telemetry,
		ResourceUsage:            resources,
		Topology:                 &topology,
		ScientificManifestSHA256: in.ManifestSHA256,
		ReferenceSet:             &record,
		EvidenceNotes:            notes,
		ControlledFaultLoad:      cf,
		CompoundFaultLoad:        cfB,
	})
}

func decodeArchivedBrainView(raw []byte) (brainview.BrainView, error) {
	var v brainview.BrainView
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return brainview.BrainView{}, err
	}

	return v, v.Validate()
}

// derivedSignal is one expected signal with the series it is read from.
type derivedSignal struct {
	exp    SignalExpectation
	series []brainview.MetricSeries
	// collected is false when no collector exists for the signal at all.
	collected bool
}

// observeLiveEpisode classifies every Factory-v4 expected signal of the
// observation window and derives the observed load from the observed ones.
func observeLiveEpisode(in LiveEpisodeEvidence, view brainview.BrainView) (TelemetryCompletenessReport, ObservedLoad, ResourceUsageRecord, []string, error) {
	fail := func(err error) (TelemetryCompletenessReport, ObservedLoad, ResourceUsageRecord, []string, error) {
		return TelemetryCompletenessReport{}, ObservedLoad{}, ResourceUsageRecord{}, nil, err
	}
	if in.MetricStep <= 0 {
		return fail(fmt.Errorf("%w: metric step is required", ErrInvalidLiveEvidence))
	}
	if len(in.IngressServices) == 0 {
		return fail(fmt.Errorf("%w: ingress services are required", ErrInvalidLiveEvidence))
	}
	expect := func(name string, kind SignalKind) SignalExpectation {
		return SignalExpectation{Signal: name, Kind: kind, Applicable: true,
			WindowStart: view.Window.Start, WindowEnd: view.Window.End, Step: in.MetricStep}
	}
	notApplicable := func(name, reason string) SignalExpectation {
		e := expect(name, SignalCounter)
		e.Applicable, e.NotApplicableReason = false, reason

		return e
	}
	pick := func(match func(brainview.MetricSeries) bool) []brainview.MetricSeries {
		var out []brainview.MetricSeries
		for _, s := range view.Metrics {
			if match(s) {
				out = append(out, s)
			}
		}

		return out
	}

	var signals []derivedSignal
	ingress := append([]string(nil), in.IngressServices...)
	sort.Strings(ingress)
	for _, svc := range ingress {
		signals = append(signals,
			derivedSignal{exp: expect(SignalIngressRequests+"/"+svc, SignalCounter), collected: true,
				series: pick(func(s brainview.MetricSeries) bool { return s.Name == "http_requests_total" && s.Service == svc })},
			derivedSignal{exp: expect(SignalIngressInflight+"/"+svc, SignalGauge), collected: true,
				series: pick(func(s brainview.MetricSeries) bool { return s.Name == "inflight_requests" && s.Service == svc })},
		)
	}

	queues := append([]worldgen.QueueSpec(nil), in.World.Queues...)
	sort.Slice(queues, func(i, j int) bool { return queues[i].Name < queues[j].Name })
	if len(queues) == 0 {
		signals = append(signals, derivedSignal{exp: notApplicable(SignalQueueConsumeBusy, "world has no asynchronous queues")})
	}
	for _, q := range queues {
		slot := slotFor(in.ServiceSlots[q.Consumer].Queues, q.Name)
		consumer := q.Consumer
		signals = append(signals, derivedSignal{exp: expect(SignalQueueConsumeBusy+"/"+q.Name, SignalCounter), collected: true,
			series: pick(func(s brainview.MetricSeries) bool {
				return slot != "" && s.Name == "queue_consume_duration_seconds_sum" && s.Service == consumer && s.QueueSlot == slot
			})})
	}

	var postgres []string
	for _, d := range in.World.Datastores {
		if d.Kind == "postgres" {
			postgres = append(postgres, d.Name)
		}
	}
	sort.Strings(postgres)
	if len(postgres) == 0 {
		signals = append(signals, derivedSignal{exp: notApplicable(SignalPostgresUpdate, "world has no PostgreSQL datastore")})
	}
	for _, name := range postgres {
		name := name
		signals = append(signals, derivedSignal{exp: expect(SignalPostgresUpdate+"/"+name, SignalCounter), collected: true,
			series: pick(func(s brainview.MetricSeries) bool {
				return s.Name == "datastore_duration_seconds_sum" && s.DatastoreKind == "postgres" && s.Op == "update" &&
					in.ServiceSlots[s.Service].Datastores[s.DatastoreSlot] == name
			})})
	}

	// CPU/memory: every world workload's kubelet readings, from the
	// episode's own sampler (a separate source from the metric plane).
	resources, err := deriveResources(in.EpisodeID, in.World, in.Resources, view.Window.Start, view.Window.End)
	if err != nil {
		return fail(err)
	}

	planeFailed := view.Completeness.Metrics.Status != brainview.PlaneComplete
	expected := make([]SignalExpectation, 0, len(signals))
	collected := map[string]SignalCollection{}
	for _, s := range signals {
		expected = append(expected, s.exp)
		if !s.exp.Applicable || !s.collected {
			continue
		}
		c := SignalCollection{Samples: sumByTimestamp(s.series)}
		if planeFailed {
			c.Failed, c.FailureClass = true, "METRICS_PLANE_"+string(view.Completeness.Metrics.Status)
		}
		collected[s.exp.Signal] = c
	}
	expected = append(expected, resources.expectations...)
	for name, c := range resources.collections {
		collected[name] = c
	}
	report, err := BuildTelemetryCompleteness(expected, collected)
	if err != nil {
		return fail(err)
	}
	// A cpu_usage signal's samples are its reset-free cumulative usage; its
	// reset count is the containers' own.
	for i, s := range report.Signals {
		if n, ok := resources.resets[s.Signal]; ok && s.CounterResetCount != nil {
			n := n
			report.Signals[i].CounterResetCount = &n
		}
	}
	state := map[string]SignalState{}
	for _, s := range report.Signals {
		state[s.Signal] = s.State
	}
	observedState := func(name string) bool {
		return state[name] == SignalObservedZero || state[name] == SignalObservedValue
	}
	byName := map[string]derivedSignal{}
	for _, s := range signals {
		byName[s.exp.Signal] = s
	}

	notes := append([]string{NoteObservedRPSWindow}, resources.notes...)
	var obs ObservedLoad
	if p := resources.record.CPUPressure; p.observed() {
		v := *p.Value
		obs.ObservedCPUPressure = &v
	}
	if p := resources.record.MemoryPressure; p.observed() {
		v := *p.Value
		obs.ObservedMemoryPressure = &v
	}

	// Ingress rate and concurrency: only when every ingress service's
	// signal is observed.
	rps, inflight, ok := 0.0, map[time.Time]float64{}, true
	for _, svc := range ingress {
		req, conc := SignalIngressRequests+"/"+svc, SignalIngressInflight+"/"+svc
		if !observedState(req) || !observedState(conc) {
			ok = false

			break
		}
		r, st := segmentRate(byName[req].series)
		if st != RateObserved {
			ok = false
			notes = append(notes, req+": "+string(st)+", no rate")

			break
		}
		rps += r
		for _, sm := range sumByTimestamp(byName[conc].series) {
			inflight[sm.At] += sm.Value
		}
	}
	if ok {
		obs.ObservedRPS = &rps
		peak := 0.0
		for _, v := range inflight {
			peak = math.Max(peak, v)
		}
		obs.ObservedConcurrency = &peak

		var requests []brainview.MetricSeries
		for _, svc := range ingress {
			requests = append(requests, byName[SignalIngressRequests+"/"+svc].series...)
		}
		if ratio, ok := ingressErrorRatio(requests); ok {
			obs.ObservedIngressErrorRatio = &ratio
		} else {
			notes = append(notes, "ingress carried no requests: ingress error ratio unknown")
		}
		if req := in.World.LoadProfile; req != nil && RequestedBurstExcess(*req) > 0 {
			notes = append(notes, NoteBurstExcessModel)
			if excess, ok := burstExcess(sumByTimestamp(requests), in.MetricStep, req.BurstWindowSeconds); ok {
				obs.ObservedBurstExcess = &excess
			} else {
				notes = append(notes, "too few ingress steps to observe the burst shape")
			}
		}
	}

	// Queue pressure: only when every queue's consumer signal is observed.
	if len(queues) > 0 {
		notes = append(notes, NoteQueuePressureModel)
		concurrency := worldgen.QueueConsumerConcurrency(in.World)
		worst, ok := 0.0, true
		for _, q := range queues {
			name := SignalQueueConsumeBusy + "/" + q.Name
			busy, rateOK := seriesRate(byName[name].series)
			c := concurrency[q.Name]
			if !observedState(name) || !rateOK || c < 1 {
				ok = false
				notes = append(notes, name+": not observed, queue pressure unknown")

				break
			}
			worst = math.Max(worst, busy/float64(c))
		}
		switch {
		case ok && worst <= 1:
			obs.ObservedQueuePressure = &worst
		case ok:
			notes = append(notes, fmt.Sprintf("queue pressure %.4f exceeds one consumer-second per second: measurement out of domain, recorded unknown", worst))
		}
	}

	// Datastore pressure: only when every PostgreSQL signal is observed.
	if len(postgres) > 0 {
		notes = append(notes, NoteDBPressureModel)
		worst, ok := 0.0, true
		for _, name := range postgres {
			sig := SignalPostgresUpdate + "/" + name
			n, rateOK := seriesRate(byName[sig].series)
			if !observedState(sig) || !rateOK {
				ok = false
				notes = append(notes, sig+": not observed, datastore pressure unknown")

				break
			}
			worst = math.Max(worst, n/(1+n))
		}
		if ok {
			obs.ObservedDBPressure = &worst
		}
	}

	return report, obs, resources.record, notes, nil
}

// minBurstSteps is the fewest per-step rates a burst shape is read from.
const minBurstSteps = 8

// ingressErrorRatio is the share of ingress requests whose status is not
// 2xx/3xx, from the per-series counter increases.
func ingressErrorRatio(series []brainview.MetricSeries) (float64, bool) {
	total, errs := 0.0, 0.0
	for _, s := range series {
		r, ok := seriesRate([]brainview.MetricSeries{s})
		if !ok {
			continue
		}
		total += r
		if !(strings.HasPrefix(s.Status, "2") || strings.HasPrefix(s.Status, "3")) {
			errs += r
		}
	}
	if total <= 0 {
		return 0, false
	}

	return errs / total, true
}

// burstExcess estimates (peak - base) / base of an arrival process from its
// aggregated counter: the busiest step's rate over the median step rate,
// rescaled from one metric step to one burst window.
func burstExcess(samples []Sample, step time.Duration, windowSeconds int) (float64, bool) {
	if step <= 0 || windowSeconds <= 0 {
		return 0, false
	}
	var rates []float64
	for i := 1; i < len(samples); i++ {
		d := samples[i].Value - samples[i-1].Value
		dt := samples[i].At.Sub(samples[i-1].At).Seconds()
		if d < 0 || dt <= 0 {
			continue // counter reset or duplicate instant: no step rate
		}
		rates = append(rates, d/dt)
	}
	if len(rates) < minBurstSteps {
		return 0, false
	}
	sorted := append([]float64(nil), rates...)
	sort.Float64s(sorted)
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = (sorted[len(sorted)/2-1] + sorted[len(sorted)/2]) / 2
	}
	if median <= 0 {
		return 0, false
	}

	return (sorted[len(sorted)-1] - median) / median * step.Seconds() / float64(windowSeconds), true
}

// slotFor is the local slot whose target is name.
func slotFor(slots map[string]string, name string) string {
	keys := make([]string, 0, len(slots))
	for k := range slots {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if slots[k] == name {
			return k
		}
	}

	return ""
}

// sumByTimestamp merges series into one sample per instant, summing the
// values present at that instant.
func sumByTimestamp(series []brainview.MetricSeries) []Sample {
	sum := map[time.Time]float64{}
	for _, s := range series {
		for _, sm := range s.Samples {
			sum[sm.At.UTC()] += sm.Value
		}
	}
	out := make([]Sample, 0, len(sum))
	for at, v := range sum {
		out = append(out, Sample{At: at, Value: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })

	return out
}

// RateStatus is the outcome of a segment-scoped counter rate.
type RateStatus string

const (
	// RateObserved: at least one series participates and every
	// participating series has two or more samples over a positive span. A
	// zero increase is an observed zero, never a missing value.
	RateObserved RateStatus = "OBSERVED"
	// RateRequiredSignalMissing: no series of the required signal has a
	// single sample in the segment.
	RateRequiredSignalMissing RateStatus = "REQUIRED_SIGNAL_MISSING"
	// RateInsufficientSamples: a participating series has one sample (or a
	// zero span), so no rate exists for it.
	RateInsufficientSamples RateStatus = "INSUFFICIENT_SAMPLES_FOR_RATE"
)

// segmentRate is the summed per-second increase of counter series over
// their own observed spans within one evaluation segment, reset-aware.
//
// The series must already be restricted to the segment's samples. A
// series with ZERO samples in the segment (for example an error-status
// series a fault creates only after injection, seen in the pre-injection
// segment) does not exist in that segment: it does not participate. Every
// participating series needs two samples; a single-sample series fails the
// rate. If nothing participates the required signal is missing. Missing
// never becomes zero.
func segmentRate(series []brainview.MetricSeries) (float64, RateStatus) {
	total, participating := 0.0, 0
	for _, s := range series {
		if len(s.Samples) == 0 {
			continue // ZERO_SAMPLES_IN_THIS_SEGMENT
		}
		participating++
		samples := append([]brainview.Sample(nil), s.Samples...)
		sort.Slice(samples, func(i, j int) bool { return samples[i].At.Before(samples[j].At) })
		if len(samples) < 2 {
			return 0, RateInsufficientSamples
		}
		span := samples[len(samples)-1].At.Sub(samples[0].At).Seconds()
		if span <= 0 {
			return 0, RateInsufficientSamples
		}
		increase := 0.0
		for i := 1; i < len(samples); i++ {
			d := samples[i].Value - samples[i-1].Value
			if d < 0 {
				d = samples[i].Value // counter reset: the new value is the increase since the reset
			}
			increase += d
		}
		total += increase / span
	}
	if participating == 0 {
		return 0, RateRequiredSignalMissing
	}

	return total, RateObserved
}

// seriesRate is segmentRate reduced to observed-or-not.
func seriesRate(series []brainview.MetricSeries) (float64, bool) {
	r, st := segmentRate(series)

	return r, st == RateObserved
}

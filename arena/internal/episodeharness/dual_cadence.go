package episodeharness

// DUAL-CADENCE CANDIDATE (not activated): the Brain plane of an episode.
//
// The Factory plane (observation/metrics.json, brain/brainview.json, the
// telemetry policy, the verdict and every Factory consumer) is built from
// the environment's Collect exactly as on 72427b7. When the environment also
// read the BRAIN_5S metric plane for the same window, the runner builds a
// second view from the same logs, traces and Kubernetes input with that
// metric plane, and archives it with its raw record:
//
//   - brain/brainview-5s.json (BRAIN): brainview.BuildBrain5s;
//   - observation/brain-metrics-5s.json (EVALUATOR): the raw Brain-plane
//     series and pre-roll, from which the view's metric plane is rebuilt
//     and verified (VerifyBrainView5s).
//
// Nothing about the Brain plane can fail, stall or change a Factory episode:
// any failure to build, encode or verify it simply leaves both entries out.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

const rawBrainMetrics5sSchema = "arena.episodeharness.observation.brain-metrics-5s.v1"

// BrainPlaneSource is an environment that may have read the BRAIN_5S metric
// plane with an observation window (liveenv.Environment). Optional.
type BrainPlaneSource interface {
	BrainPlane5s(window brainview.Window) (brainview.MetricInput, time.Time, bool)
}

// BrainPlaneStatusSource is a BrainPlaneSource that also says why it has no
// Brain plane for a window ("" when the Brain plane is disabled).
type BrainPlaneStatusSource interface {
	BrainPlane5sStatus(window brainview.Window) brainview.Plane5sStatus
}

// rawBrainPlane5s is the observation/brain-metrics-5s.json record.
type rawBrainPlane5s struct {
	Schema      string                `json:"schema"`
	Profile     brainview.Profile     `json:"profile"`
	Window      brainview.Window      `json:"window"`
	MetricsFrom time.Time             `json:"metrics_from"`
	Capture     rawCapture            `json:"capture"`
	Records     []brainview.RawSeries `json:"records"`
}

// brainPlane5s builds the episode's BRAIN_5S view and its raw record, or
// nothing with the reason (Brain-plane provenance: brainview.Plane5sStatus).
// The status is "" when there is a plane (the store then decides ARCHIVED or
// a drop) and when the environment has no Brain plane at all (disabled, or
// a 72427b7 environment): nothing is recorded then.
func brainPlane5s(env Environment, raw brainview.Input) (*brainview.BrainView5s, []byte, brainview.Plane5sStatus) {
	src, ok := env.(BrainPlaneSource)
	if !ok {
		return nil, nil, ""
	}
	metrics, from, ok := src.BrainPlane5s(raw.Window)
	if !ok {
		status := brainview.Plane5sNotRead
		if ss, ok := env.(BrainPlaneStatusSource); ok {
			status = ss.BrainPlane5sStatus(raw.Window)
		}
		return nil, nil, status
	}
	view, record, err := buildBrainPlane5s(raw, metrics, from)
	if err != nil {
		return nil, nil, brainview.Plane5sBuildRefused
	}

	return view, record, ""
}

func buildBrainPlane5s(raw brainview.Input, metrics brainview.MetricInput, from time.Time) (*brainview.BrainView5s, []byte, error) {
	in := raw
	in.Metrics = metrics
	view, err := brainview.BuildBrain5s(in, &from)
	if err != nil {
		return nil, nil, err
	}
	if _, err := brainview.MarshalBrain5s(view); err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rawBrainPlane5s{
		Schema: rawBrainMetrics5sSchema, Profile: brainview.ProfileBrain5S,
		Window: raw.Window, MetricsFrom: from.UTC(), Capture: captureOf(metrics.Capture),
		Records: append([]brainview.RawSeries{}, metrics.Series...),
	}); err != nil {
		return nil, nil, err
	}
	record := bytes.TrimRight(buf.Bytes(), "\n")
	if err := verifyBrainPlane5s(view, record); err != nil {
		return nil, nil, err
	}

	return &view, record, nil
}

// verifyBrainPlane5s rebuilds the view's metric plane from its raw record
// and requires it byte for byte.
func verifyBrainPlane5s(view brainview.BrainView5s, record []byte) error {
	var rec rawBrainPlane5s
	dec := json.NewDecoder(bytes.NewReader(record))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return fmt.Errorf("brain-metrics-5s: %w", err)
	}
	if rec.Schema != rawBrainMetrics5sSchema || rec.Profile != brainview.ProfileBrain5S {
		return fmt.Errorf("brain-metrics-5s: schema %q profile %q", rec.Schema, rec.Profile)
	}
	if !rec.Window.Start.Equal(view.Window.Start) || !rec.Window.End.Equal(view.Window.End) ||
		view.Window.MetricsFrom == nil || !rec.MetricsFrom.Equal(*view.Window.MetricsFrom) {
		return fmt.Errorf("brain-metrics-5s: window is not the view's")
	}
	// Only the metric plane is rebuilt; the other planes are the Factory
	// view's own raw input.
	capture := brainview.Capture{Status: brainview.CaptureStatus(rec.Capture.Status)}
	if rec.Capture.CoveredFrom != nil {
		capture.CoveredFrom = *rec.Capture.CoveredFrom
	}
	if rec.Capture.CoveredTo != nil {
		capture.CoveredTo = *rec.Capture.CoveredTo
	}
	again, err := brainview.BuildBrain5s(brainview.Input{
		Window:  rec.Window,
		Metrics: brainview.MetricInput{Series: rec.Records, Capture: capture},
	}, &rec.MetricsFrom)
	if err != nil {
		return fmt.Errorf("brain-metrics-5s: %w", err)
	}
	want, err := json.Marshal(view.Metrics)
	if err != nil {
		return err
	}
	got, err := json.Marshal(again.Metrics)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, got) || again.Completeness.Metrics.Status != view.Completeness.Metrics.Status {
		return fmt.Errorf("brain-metrics-5s: the view's metric plane is not the projection of its raw record")
	}

	return nil
}

// VerifyBrainView5s is the evaluator-side check of an archived Brain plane:
// either both BRAIN_5S entries are absent, or the view is canonical and its
// metric plane is exactly the BRAIN_5S projection of its raw record.
func VerifyBrainView5s(ev *episodestore.EvaluatorArchive) (present bool, err error) {
	view, hasView := ev.BrainView5sJSON()
	record, hasRecord := ev.Observation(episodestore.PlaneBrainMetrics5s)
	if !hasView && !hasRecord {
		return false, nil
	}
	if !hasView || !hasRecord {
		return true, fmt.Errorf("brain plane: brainview-5s present %v, raw record present %v", hasView, hasRecord)
	}
	v, err := brainview.DecodeBrain5s(view)
	if err != nil {
		return true, err
	}

	return true, verifyBrainPlane5s(v, record)
}

// ArchivedBrainView5s reads the archived BRAIN_5S view (if any) with the
// privileged values of the episode it must not contain, exactly like
// ArchivedViews does for the Factory view.
func ArchivedBrainView5s(store *episodestore.LocalStore, sc Scenario, res Result, extra ...string) (brainJSON []byte, present bool, leaked []string, err error) {
	ev, err := store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		return nil, false, nil, fmt.Errorf("evaluator reader: %w", err)
	}
	if present, err := VerifyBrainView5s(ev); !present || err != nil {
		return nil, present, nil, err
	}
	brainJSON, _ = ev.BrainView5sJSON()
	tokens := append(truthTokens(sc, res, ev), extra...)

	return brainJSON, true, PrivilegedValuesIn(brainJSON, tokens), nil
}

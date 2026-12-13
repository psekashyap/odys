package episodeharness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// Raw observation entries. They are EVALUATOR-class archive members: the
// logs, metrics and traces planes as collected (they may hold identity the
// BrainView drops), each with its capture report. The Kubernetes entry is
// the sanitized allowlist projection only: a raw Kubernetes object can hold
// specs, env values and message text, so it is never archived.
const (
	rawLogsSchema       = "arena.episodeharness.observation.logs.v1"
	rawMetricsSchema    = "arena.episodeharness.observation.metrics.v1"
	rawTracesSchema     = "arena.episodeharness.observation.traces.v1"
	rawKubernetesSchema = "arena.episodeharness.observation.kubernetes.v1"
)

type rawCapture struct {
	Status      string     `json:"status"`
	CoveredFrom *time.Time `json:"covered_from,omitempty"`
	CoveredTo   *time.Time `json:"covered_to,omitempty"`
}

func captureOf(c brainview.Capture) rawCapture {
	out := rawCapture{Status: string(c.Status)}
	if !c.CoveredFrom.IsZero() {
		t := c.CoveredFrom.UTC()
		out.CoveredFrom = &t
	}
	if !c.CoveredTo.IsZero() {
		t := c.CoveredTo.UTC()
		out.CoveredTo = &t
	}

	return out
}

type rawPlane[T any] struct {
	Schema  string           `json:"schema"`
	Window  brainview.Window `json:"window"`
	Capture rawCapture       `json:"capture"`
	Records T                `json:"records"`
}

func encodePlane[T any](schema string, w brainview.Window, c brainview.Capture, records T) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rawPlane[T]{Schema: schema, Window: w, Capture: captureOf(c), Records: records}); err != nil {
		return nil, fmt.Errorf("episodeharness: encode %s: %w", schema, err)
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func encodeObservations(in brainview.Input, view brainview.BrainView) (episodestore.Observations, error) {
	lines := make([]string, 0, len(in.Logs.Lines))
	for _, l := range in.Logs.Lines {
		lines = append(lines, string(l))
	}
	series := append([]brainview.RawSeries{}, in.Metrics.Series...)
	spans := append([]brainview.RawSpan{}, in.Traces.Spans...)

	var out episodestore.Observations
	var err error
	if out.Logs, err = encodePlane(rawLogsSchema, view.Window, in.Logs.Capture, lines); err != nil {
		return out, err
	}
	if out.Metrics, err = encodePlane(rawMetricsSchema, view.Window, in.Metrics.Capture, series); err != nil {
		return out, err
	}
	if out.Traces, err = encodePlane(rawTracesSchema, view.Window, in.Traces.Capture, spans); err != nil {
		return out, err
	}
	if out.Kubernetes, err = encodePlane(rawKubernetesSchema, view.Window, in.Kubernetes.Capture, view.Kubernetes); err != nil {
		return out, err
	}

	return out, nil
}

// archivedOutcome is the part of the canonical evaluator outcome Verify reads.
type archivedOutcome struct {
	TruthSeal string `json:"truth_seal"`
	Validity  string `json:"validity"`
	Faults    []struct {
		FaultID  string `json:"fault_id"`
		Recovery string `json:"recovery"`
	} `json:"faults"`
	Findings []struct {
		Kind string `json:"kind"`
	} `json:"findings"`
}

// Verify re-opens a finished run's archive through both episode-store readers and
// checks it against the scenario. It is the assertion a later real run is
// judged by, and it reads only through OpenBrain / OpenEvaluator (which
// verify completion, archive SHA, structure and truth seal themselves):
//
//   - the episode reached ARCHIVED along the full path and is finalized;
//   - the archive SHA and truth seal match the run;
//   - the truth holds the scenario's arm, relationship and exact fault set;
//   - the outcome exists, references the seal and meets the expectation;
//   - the BrainView holds none of the truth's privileged values.
func Verify(store *episodestore.LocalStore, sc Scenario, res Result) error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if res.State != episode.EpisodeArchived || !res.Finalized() {
		return fmt.Errorf("episode %s is %s (finalized=%v), not an archived episode", res.EpisodeID, res.State, res.Finalized())
	}
	if !reflect.DeepEqual(res.History, episode.EpisodePath()) {
		bad("history %v is not the frozen episode path", res.History)
	}
	brain, err := store.OpenBrain(res.EpisodeID)
	if err != nil {
		return fmt.Errorf("brain-safe reader: %w", err)
	}
	ev, err := store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		return fmt.Errorf("evaluator reader: %w", err)
	}
	if ev.ArchiveSHA256() != res.Archive.ArchiveSHA256 {
		bad("archive sha %s, run finalized %s", ev.ArchiveSHA256(), res.Archive.ArchiveSHA256)
	}
	if !ev.TruthSeal().Equal(res.TruthSeal) {
		bad("archived truth seal differs from the run's")
	}
	if m := ev.Meta(); m.State != string(episode.EpisodeArchived) {
		bad("archived meta state %s", m.State)
	}

	truth := ev.Truth().Truth()
	if truth.Arm != sc.Plan.Arm || truth.Relationship != sc.Plan.Relationship || truth.ObservationWindow != sc.Plan.ObservationWindow {
		bad("truth arm/relationship/window differ from the scenario")
	}
	if len(truth.Faults) != len(sc.Plan.Faults) {
		bad("truth holds %d fault(s), scenario %d", len(truth.Faults), len(sc.Plan.Faults))
	}

	var out archivedOutcome
	if err := json.Unmarshal(ev.OutcomeJSON(), &out); err != nil {
		bad("outcome: %v", err)
	}
	want := sc.Expectation()
	if out.TruthSeal != ev.TruthSeal().String() {
		bad("outcome does not reference the truth seal")
	}
	if out.Validity != string(want.Validity) {
		bad("outcome validity %s, want %s", out.Validity, want.Validity)
	}
	if len(out.Faults) != len(sc.Plan.Faults) {
		bad("outcome holds %d fault result(s), scenario %d", len(out.Faults), len(sc.Plan.Faults))
	}
	for _, f := range out.Faults {
		if f.Recovery != string(want.Recovery) {
			bad("fault %s recovery %s, want %s", f.FaultID, f.Recovery, want.Recovery)
		}
	}
	var findings []episode.FindingKind
	for _, f := range out.Findings {
		findings = append(findings, episode.FindingKind(f.Kind))
	}
	for _, w := range want.Findings {
		n := 0
		for _, f := range findings {
			if f == w {
				n++
			}
		}
		if n != len(sc.Plan.Faults) {
			bad("finding %s on %d fault(s), want %d", w, n, len(sc.Plan.Faults))
		}
	}
	if len(want.Findings) == 0 && len(findings) != 0 {
		bad("unexpected findings %v", findings)
	}

	if leaked := PrivilegedValuesIn(brain.BrainViewJSON(), truthTokens(sc, res, ev)); len(leaked) > 0 {
		bad("BrainView holds privileged value(s) %q", leaked)
	}

	return errors.Join(errs...)
}

// truthTokens are values that exist only on the evaluator side and must
// never appear in a BrainView. Slot-mapping targets are deliberately not
// among them: a mapped target can be a service whose own name is legitimate
// Brain-visible emitter identity.
func truthTokens(sc Scenario, res Result, ev *episodestore.EvaluatorArchive) []string {
	truth := ev.Truth().Truth()
	tokens := []string{
		res.EpisodeID + "\"", // the plan id equals the episode id; the BrainView carries neither
		ev.TruthSeal().String(),
		truth.World.WorldBundleSHA256,
		truth.World.WorldTruthSHA256,
		`"` + string(truth.Arm) + `"`,
	}
	if truth.Relationship != episode.RelationshipNone {
		tokens = append(tokens, string(truth.Relationship))
	}
	for _, f := range truth.Faults {
		tokens = append(tokens, f.FaultID, string(f.Target.ProviderRef))
	}
	for _, f := range sc.Faults {
		tokens = append(tokens, string(f.Target.ProviderRef))
	}

	return tokens
}

// PrivilegedValuesIn returns the tokens that occur in the BrainView bytes.
func PrivilegedValuesIn(brainJSON []byte, tokens []string) []string {
	var leaked []string
	for _, t := range tokens {
		if t != "" && bytes.Contains(brainJSON, []byte(t)) {
			leaked = append(leaked, t)
		}
	}

	return leaked
}

// ArchivedViews re-opens a finalized episode through both episode-store readers and
// returns the archived BrainView bytes and the privileged truth values (plus
// the caller's extra label-side tokens, such as a catalogue ID) that occur
// in them. It is the dataset-admission leak probe; a reader error means the
// archive is not usable.
func ArchivedViews(store *episodestore.LocalStore, sc Scenario, res Result, extra ...string) (brainJSON []byte, leaked []string, err error) {
	brain, err := store.OpenBrain(res.EpisodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("brain-safe reader: %w", err)
	}
	ev, err := store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("evaluator reader: %w", err)
	}
	brainJSON = brain.BrainViewJSON()
	tokens := append(truthTokens(sc, res, ev), extra...)

	return brainJSON, PrivilegedValuesIn(brainJSON, tokens), nil
}

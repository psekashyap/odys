package odysrec

// odys.self-telemetry.v1 (factory/self_observability.py): ODYS's own
// telemetry, one stamped record per run (<run>/self-telemetry/
// SELF-TELEMETRY.json). It is read like the other ODYS records: a regular
// file of bounded size, decoded strictly (no unknown field), its
// content_sha256 stamp re-derived, its data state from the closed set and
// every label from the enumeration its producer exposes. The record states
// its data state; a LIVE one is served LIVE_NOT_VERIFIED, never LIVE, and an
// empty one (NONE: no episode was read) as an empty state. It is
// displayed only: it never reaches the Brain, the policy or governance.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	SelfTelemetrySchema = "odys.self-telemetry.v1"
	// SelfTelemetryEmpty is the data state of an explicit empty record: the
	// collect read no episode (factory/self_observability.py
	// EMPTY_DATA_STATE). It is shown as an empty state, never as REPLAY.
	SelfTelemetryEmpty  = "NONE"
	selfTelemetryFile   = "SELF-TELEMETRY.json"
	maxSelfTelemetry    = 1 << 20
	maxSelfInferenceLog = 50
	// maxSelfInferenceSubject is the longest inference-log subject in bytes.
	// The producer folds a longer subject id to this limit
	// (INFERENCE_SUBJECT_MAX, factory/self_observability.py).
	maxSelfInferenceSubject = 128
)

// enumerations of factory/self_metrics.py LABEL_VALUES (folded values are "other")
var (
	selfStages = []string{"ingest", "features", "scoring", "detection", "investigation", "decision", "governance",
		"execution", "verification", "evaluation", "report"}
	selfStreams     = enum("M1", "M2", "M3", "M4", "M5-D01", "M5-D02")
	selfSeverity    = enum("high", "low", "none")
	selfModes       = enum("OBSERVE", "SHADOW", "other")
	selfTiers       = enum("HIGH", "LOW", "NONE", "other")
	selfVerdicts    = enum("ALLOWED", "REFUSED", "other")
	selfLevels      = enum("SHADOW", "ADVISE", "ACT_LOW")
	selfConformance = enum("PASS", "VIOLATION", "UNAVAILABLE", "NONE")
	selfLabel       = labelPattern()
)

func enum(xs ...string) map[string]bool { return set(xs) }

type selfTelemetryRecord struct {
	Schema    string `json:"schema"`
	DataState string `json:"data_state"`
	providers.SelfTelemetry
}

// LoadSelfTelemetry reads <dir>/SELF-TELEMETRY.json and returns the record
// with the data state it states.
func LoadSelfTelemetry(dir string) (providers.SelfTelemetry, string, error) {
	f, fi, err := openRegular(filepath.Join(dir, selfTelemetryFile))
	if err != nil {
		return providers.SelfTelemetry{}, "", fmt.Errorf("self telemetry: %w", err)
	}
	defer f.Close()
	if fi.Size() > maxSelfTelemetry {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: record too large")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSelfTelemetry+1))
	if err != nil || len(raw) > maxSelfTelemetry {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: record unreadable")
	}
	var r selfTelemetryRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Schema != SelfTelemetrySchema || r.FileSHA256 != "" {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: record malformed")
	}
	c, err := Canonical(raw, "content_sha256")
	if err != nil || sha256Hex(c) != r.ContentSHA256 {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: stamp mismatch")
	}
	if r.DataState != "REPLAY" && r.DataState != "SYNTHETIC" && r.DataState != providers.DataStatedLive && r.DataState != SelfTelemetryEmpty {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: data state outside the closed set")
	}
	if (r.DataState == SelfTelemetryEmpty) != (r.Episodes == 0) {
		return providers.SelfTelemetry{}, "", errors.New("self telemetry: an empty record (NONE) is exactly one with no episode")
	}
	if err := selfBounded(&r.SelfTelemetry); err != nil {
		return providers.SelfTelemetry{}, "", fmt.Errorf("self telemetry: %w", err)
	}
	sum := sha256.Sum256(raw)
	t := r.SelfTelemetry
	t.FileSHA256 = hex.EncodeToString(sum[:])

	return t, r.DataState, nil
}

func labelPattern() func(string) bool {
	return func(s string) bool {
		if s == "" || len(s) > 64 {
			return false
		}
		for _, ch := range s {
			if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
				return false
			}
		}

		return true
	}
}

// counts checks a labelled count list: one label field, from its set (or any
// bounded label when allowed is nil), and a count >= 0.
func counts(xs []providers.SelfCount, field string, allowed map[string]bool) error {
	for _, x := range xs {
		labels := map[string]string{"severity": x.Severity, "reason": x.Reason, "outcome": x.Outcome, "result": x.Result, "kind": x.Kind}
		v := labels[field]
		for k, other := range labels {
			if k != field && other != "" {
				return fmt.Errorf("%s count carries %s", field, k)
			}
		}
		if x.Count < 0 || !selfLabel(v) || allowed != nil && !allowed[v] {
			return fmt.Errorf("%s %q is not a bounded label", field, v)
		}
	}

	return nil
}

func selfBounded(t *providers.SelfTelemetry) error {
	if len(t.Stages) != len(selfStages) || t.Episodes < 0 {
		return errors.New("stages")
	}
	for i, s := range t.Stages {
		if s.Stage != selfStages[i] || s.Count < 0 {
			return fmt.Errorf("stage %q", s.Stage)
		}
	}
	b, g := t.Brain, t.Governance
	for _, err := range []error{
		counts(b.Incidents, "severity", selfSeverity), counts(b.InvestigationEnd, "reason", nil),
		counts(g.Approvals.Outcomes, "outcome", nil), counts(t.Reports.Results, "result", nil),
		counts(t.Safety.GuardEvents, "kind", nil),
	} {
		if err != nil {
			return err
		}
	}
	for _, d := range b.Decisions {
		if !selfModes[d.Mode] || !selfTiers[d.Tier] || d.Count < 0 {
			return errors.New("decision count")
		}
	}
	for _, v := range g.Verdicts {
		if !selfVerdicts[v.Verdict] || !selfLabel(v.Reason) || v.Count < 0 {
			return errors.New("verdict count")
		}
	}
	for _, x := range g.TokenBuckets {
		if !selfLabel(x.Action) {
			return errors.New("token bucket")
		}
	}
	for _, x := range g.Cooldowns {
		if !selfLabel(x.Action) {
			return errors.New("cooldown")
		}
	}
	for _, x := range g.Actions {
		if !selfLabel(x.Action) || !selfLabel(x.Outcome) || x.Count < 0 {
			return errors.New("action count")
		}
	}
	if len(t.Models) > len(selfStreams) {
		return errors.New("models")
	}
	for _, m := range t.Models {
		if !selfStreams[m.Stream] || !selfLevels[m.AuthorityLevel] || m.Scored < 0 || m.Abstained < 0 {
			return fmt.Errorf("model %q", m.Stream)
		}
		if err := counts(m.AbstainReasons, "reason", nil); err != nil {
			return err
		}
	}
	if len(t.InferenceLog) > maxSelfInferenceLog {
		return errors.New("inference log")
	}
	for _, e := range t.InferenceLog {
		if !selfStreams[e.Stream] || len(e.Subject) > maxSelfInferenceSubject {
			return errors.New("inference log entry")
		}
	}
	if !selfConformance[t.Safety.Conformance.Status] || t.Safety.Conformance.Violations < 0 {
		return errors.New("conformance")
	}

	return nil
}

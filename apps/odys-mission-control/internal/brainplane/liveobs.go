package brainplane

// odys-live-v1: the live observer's records (apps/odys-demo/live_observer.py)
// on the Brain-safe origin. They are the ODYS Brain's decisions, the SHADOW
// model counts and the governance verdicts made on the live lane's
// Brain-safe views while an episode ran. Nothing in them is evaluator truth.
//
// The data state is LIVE_NOT_VERIFIED, never LIVE: the records say they were
// made live (data_state LIVE), and this server cannot verify that. Every
// served observation is bound to the observer's own log: its file must hash
// to the log line's sha256, carry the observation schema and the log line's
// sequence, and name only known fields. A record that does not verify is
// listed as a refusal, never served. Nothing here is ever an execution:
// "executed" must be false on every served record.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	LiveObservationSchema = "odys.live-observation.v1"
	liveObserverLog       = "LIVE-OBSERVER.jsonl"
	maxLiveObservations   = 2000
	maxLiveRecordBytes    = 1 << 20
)

var liveObsPath = regexp.MustCompile(`^[0-9]{4}/OBSERVATION\.json$`)

// LiveObservation is one served record (a projection: the fields a person needs).
type LiveObservation struct {
	Seq        int             `json:"seq"`
	EpisodeRef string          `json:"episode_ref"`
	Status     string          `json:"status"`
	Refusal    *string         `json:"refusal"`
	Window     json.RawMessage `json:"window"`
	ViewSHA256 string          `json:"view_sha256"`
	// ViewUsed is the view the models and the Brain read: "5s" (the live
	// BRAIN_5S view, whose sha256 is View5s's) or "15s" (the Factory-step
	// view); "" in a record from before the 5 s live lane.
	ViewUsed string          `json:"view_used,omitempty"`
	View5s   json.RawMessage `json:"view_5s,omitempty"`
	// Timing: when the record was processed against its data cutoff
	// (freshness CURRENT or LATE); absent in records from before it.
	Timing     json.RawMessage `json:"timing,omitempty"`
	Models     json.RawMessage `json:"models,omitempty"`
	Brain      json.RawMessage `json:"brain,omitempty"`
	Governance json.RawMessage `json:"governance,omitempty"`
	// Handoff is ODYS's side of the recovery handoff (a request written or
	// why not); whether the executor acted is evaluator-side, never here.
	Handoff json.RawMessage `json:"handoff,omitempty"`
	SHA256  string          `json:"sha256"`
}

// LiveRefusal names a record that was not served.
type LiveRefusal struct {
	Seq  int    `json:"seq"`
	Code string `json:"code"`
}

// LiveSet is what the route answers.
type LiveSet struct {
	Statement    string            `json:"statement"`
	Observations []LiveObservation `json:"observations"`
	Refusals     []LiveRefusal     `json:"refusals"`
}

// LiveObservations is a loaded observer directory (nil: not configured).
type LiveObservations struct{ set LiveSet }

// LoadLiveObservations reads an observer --out directory.
func LoadLiveObservations(dir string) (*LiveObservations, error) {
	f, err := os.Open(filepath.Join(dir, liveObserverLog))
	if err != nil {
		return nil, fmt.Errorf("live observations: %w", err)
	}
	defer f.Close()
	set := LiveSet{Statement: "made by the live observer during the episode (data_state LIVE as stated by each record; not verifiable by this server); the Brain in OBSERVE; ODYS executed nothing (a recovery handoff column shows only what ODYS requested; whether the executor acted is evaluator-side and not shown here)",
		Observations: []LiveObservation{}, Refusals: []LiveRefusal{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	n := 0
	for sc.Scan() {
		n++
		if n > maxLiveObservations {
			return nil, fmt.Errorf("live observations: more than %d", maxLiveObservations)
		}
		var line struct {
			Seq         int    `json:"seq"`
			Status      string `json:"status"`
			Observation string `json:"observation"`
			SHA256      string `json:"sha256"`
		}
		if json.Unmarshal(sc.Bytes(), &line) != nil || line.Seq != n || !liveObsPath.MatchString(line.Observation) ||
			line.Observation != fmt.Sprintf("%04d/OBSERVATION.json", line.Seq) {
			set.Refusals = append(set.Refusals, LiveRefusal{Seq: n, Code: "LOG_LINE_MALFORMED"})
			continue
		}
		o, code := loadLiveObservation(filepath.Join(dir, filepath.FromSlash(line.Observation)), line.Seq, line.SHA256)
		if code != "" {
			set.Refusals = append(set.Refusals, LiveRefusal{Seq: line.Seq, Code: code})
			continue
		}
		set.Observations = append(set.Observations, o)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("live observations: %w", err)
	}

	return &LiveObservations{set: set}, nil
}

func loadLiveObservation(p string, seq int, want string) (LiveObservation, string) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxLiveRecordBytes {
		return LiveObservation{}, "RECORD_UNREADABLE"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return LiveObservation{}, "RECORD_UNREADABLE"
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != want {
		return LiveObservation{}, "RECORD_SHA256_MISMATCH"
	}
	var r struct {
		Schema     string          `json:"schema"`
		EpisodeRef string          `json:"episode_ref"`
		Seq        int             `json:"seq"`
		DataState  string          `json:"data_state"`
		Status     string          `json:"status"`
		Refusal    *string         `json:"refusal"`
		Window     json.RawMessage `json:"window"`
		View       struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"view"`
		ViewUsed   string          `json:"view_used"`
		View5s     json.RawMessage `json:"view_5s"`
		Timing     json.RawMessage `json:"timing"`
		Models     json.RawMessage `json:"models"`
		Brain      json.RawMessage `json:"brain"`
		Governance json.RawMessage `json:"governance"`
		Handoff    json.RawMessage `json:"handoff"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Schema != LiveObservationSchema || r.Seq != seq ||
		!episodeRoute.MatchString(r.EpisodeRef) && !liveEpisodeRef.MatchString(r.EpisodeRef) {
		return LiveObservation{}, "RECORD_MALFORMED"
	}
	// The stated data state is never named here (TestNoLiveState): it must be
	// one this server cannot verify, i.e. none of the states it serves as
	// verified, and the Brain decision's own stated state must agree with it.
	switch r.DataState {
	case "", providers.DataReplay, providers.DataShadow, providers.DataSynthetic:
		return LiveObservation{}, "DATA_STATE_NOT_LIVE_OBSERVATION"
	}
	if len(r.Brain) > 0 {
		var b struct {
			DataState *string `json:"data_state"`
		}
		if json.Unmarshal(r.Brain, &b) != nil || b.DataState != nil && *b.DataState != r.DataState {
			return LiveObservation{}, "DATA_STATE_NOT_LIVE_OBSERVATION"
		}
	}
	switch r.Status {
	case "OK", "REFUSED", "BRAIN_FAILED", "SKIPPED_STALE":
	default:
		return LiveObservation{}, "RECORD_MALFORMED"
	}
	if len(r.Timing) > 0 {
		var tm struct {
			StartedAt  string   `json:"started_at"`
			FinishedAt string   `json:"finished_at"`
			LagS       *float64 `json:"lag_s"`
			MaxLagS    int      `json:"max_lag_s"`
			Freshness  string   `json:"freshness"`
		}
		td := json.NewDecoder(bytes.NewReader(r.Timing))
		td.DisallowUnknownFields()
		if td.Decode(&tm) != nil {
			return LiveObservation{}, "RECORD_MALFORMED"
		}
		switch {
		case tm.Freshness == "UNKNOWN" && tm.LagS == nil:
		case tm.LagS != nil && tm.Freshness == "CURRENT" && *tm.LagS <= float64(tm.MaxLagS):
		case tm.LagS != nil && tm.Freshness == "LATE" && *tm.LagS > float64(tm.MaxLagS):
		default:
			// a record may not call itself current when its own lag says otherwise
			return LiveObservation{}, "RECORD_MALFORMED"
		}
	}
	if len(r.View5s) > 0 || r.ViewUsed != "" {
		var v struct {
			Status  string `json:"status"`
			Reason  string `json:"reason"`
			File    string `json:"file"`
			SHA256  string `json:"sha256"`
			Cadence string `json:"cadence"`
			Profile string `json:"profile"`
		}
		vd := json.NewDecoder(bytes.NewReader(r.View5s))
		vd.DisallowUnknownFields()
		if len(r.View5s) == 0 || vd.Decode(&v) != nil {
			return LiveObservation{}, "RECORD_MALFORMED"
		}
		// "5s" exactly when the 5 s view was verified and used
		used5 := v.Status == "USED" && v.Cadence == "5s" && v.Profile == "BRAIN_5S" && v.SHA256 != ""
		switch {
		case r.ViewUsed == "5s" && used5:
		case r.ViewUsed == "15s" && (v.Status == "OFF" || v.Status == "ABSENT" || v.Status == "REFUSED"):
		default:
			return LiveObservation{}, "RECORD_MALFORMED"
		}
	}
	if len(r.Governance) > 0 {
		var g struct {
			Executed *bool `json:"executed"`
		}
		if json.Unmarshal(r.Governance, &g) != nil || g.Executed == nil || *g.Executed {
			// an observer never executes: a record that says otherwise is not served
			return LiveObservation{}, "RECORD_CLAIMS_EXECUTION"
		}
	}

	if len(r.Handoff) > 0 {
		var h struct {
			Requested *bool           `json:"requested"`
			Request   json.RawMessage `json:"request"`
			Refusal   *string         `json:"refusal"`
		}
		hd := json.NewDecoder(bytes.NewReader(r.Handoff))
		hd.DisallowUnknownFields() // an "executed" (or any other) claim is not ODYS's to make
		if hd.Decode(&h) != nil || h.Requested == nil {
			// ODYS only requests; a record claiming the executor's outcome is not served
			return LiveObservation{}, "RECORD_CLAIMS_EXECUTION"
		}
		if len(h.Request) > 0 && !bytes.Equal(bytes.TrimSpace(h.Request), []byte("null")) {
			// the request itself: exactly the odys.recovery-request.v1 fields, nothing nested
			var q struct {
				Schema        string `json:"schema"`
				EpisodeID     string `json:"episode_id"`
				DecisionID    string `json:"decision_id"`
				VerdictSHA256 string `json:"verdict_sha256"`
				GrantSHA256   string `json:"grant_sha256"`
				Action        string `json:"action"`
				Target        string `json:"target"`
				IssuedAt      string `json:"issued_at"`
				ExpiresAt     string `json:"expires_at"`
			}
			qd := json.NewDecoder(bytes.NewReader(h.Request))
			qd.DisallowUnknownFields()
			if qd.Decode(&q) != nil {
				return LiveObservation{}, "RECORD_CLAIMS_EXECUTION"
			}
		}
	}

	return LiveObservation{Seq: r.Seq, EpisodeRef: r.EpisodeRef, Status: r.Status, Refusal: r.Refusal, Window: r.Window,
		ViewSHA256: r.View.SHA256, ViewUsed: r.ViewUsed, View5s: r.View5s, Timing: r.Timing, Models: r.Models, Brain: r.Brain, Governance: r.Governance, Handoff: r.Handoff, SHA256: want}, ""
}

var liveEpisodeRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Set is the served answer.
func (l *LiveObservations) Set() LiveSet { return l.set }

// SetLiveObservations attaches an observer directory to the Brain-safe routes.
func (s *Store) SetLiveObservations(l *LiveObservations) { s.live = l }

func (s *Store) serveLive(w http.ResponseWriter, _ *http.Request) {
	if s.live == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: LiveObservationSchema}, s.live.Set()))
}

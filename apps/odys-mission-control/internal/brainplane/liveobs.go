package brainplane

// odys-live-v1: the live records ODYS writes on the Brain-safe side while an
// episode runs, on the Brain-safe origin: the live observer's output
// (apps/odys-cli/live_observer.py --out) or the live remediation loop's
// per-episode output under <campaign>/live/<episode-id>/ (the same
// OBSERVATION.json layout, plus LIVE-LOOP.json once the loop ended). They are
// the ODYS Brain's decisions, the SHADOW model counts and the governance
// verdicts made on the live lane's Brain-safe views. Nothing in them is
// evaluator truth, and nothing here reads the evaluator's records.
//
// The data state is LIVE_NOT_VERIFIED, never more: the records say they were
// made live (data_state LIVE), and this server cannot verify that. Every
// served observation is bound to its producer's log: its file must hash to
// the log line's sha256, carry the observation schema and the log line's
// sequence, and name only known fields. A record that does not verify is
// listed as a refusal, never served.
//
// In mode auto governance may allow an action and the connector execute it:
// a record may say so (governance.executed true) only when its own verdict
// could have authorized it (status OK, result ALLOWED, effective mode
// AUTO_RECOVER, a loop not in mode observe); any other execution claim is
// refused. When served, each record of a decision is labelled from this
// host's verified connector journal (approvals.go Executions): the journal's
// data state when it holds the executed answer of that decision for the same
// episode, else LIVE_NOT_VERIFIED with the reason.
//
// The records are re-read while the episode runs (Rescan; each record file is
// written once, so a verified record is kept by its log line's sha256).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	LiveObservationSchema = "odys.live-observation.v1"
	// LiveLoopSchema is the live loop's per-episode summary (LIVE-LOOP.json).
	LiveLoopSchema      = "odys.live-loop.v1"
	liveObserverLog     = "LIVE-OBSERVER.jsonl"
	liveLoopFile        = "LIVE-LOOP.json"
	maxLiveObservations = 2000
	maxLiveTotal        = 10000
	maxLiveEpisodes     = 64
	maxLiveRecordBytes  = 1 << 20
	maxLiveLogBytes     = 16 << 20
	// liveExecutionMode is the only effective mode in which governance lets
	// the connector execute (factory/governance.py LIVE_MODE).
	liveExecutionMode = "AUTO_RECOVER"
)

// LiveStatement heads every served set.
const LiveStatement = "Made by ODYS during the episode (the live observer, or the live remediation loop), as stated by each " +
	"record: data_state LIVE, which this server cannot verify. Each record holds the Brain's decision on one live Brain-safe " +
	"view, the SHADOW model counts and governance's verdict. In mode auto governance may allow an action and the connector " +
	"execute it: a record of an executed decision is labelled LIVE only when this host's verified connector journal holds " +
	"that decision's executed answer for the same episode, else LIVE_NOT_VERIFIED with the reason. A recovery handoff shows " +
	"only what ODYS requested; whether the fault cleared is evaluator-side and not shown here."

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
	// Execution is set when served, for a record whose governance says it
	// executed or whose decision the verified connector journal executed.
	Execution *LiveExecution `json:"execution,omitempty"`
}

// LiveExecution labels the execution of one record's decision.
type LiveExecution struct {
	// Label: the connector journal's data state when this host's verified
	// journal holds the executed answer of the decision for the record's
	// episode; LIVE_NOT_VERIFIED when only the record says so (Reason).
	Label               string `json:"label"`
	RecordSaysExecuted  bool   `json:"record_says_executed"`
	ConnectorDecisionID string `json:"connector_decision_id"`
	// Reason: NO_CONNECTOR_JOURNAL, CONNECTOR_JOURNAL_DOES_NOT_VERIFY,
	// NOT_EXECUTED_IN_CONNECTOR_JOURNAL or EPISODE_MISMATCH.
	Reason       string `json:"reason,omitempty"`
	AuditSeq     int64  `json:"audit_seq,omitempty"`
	Status       string `json:"status,omitempty"`
	FinalOutcome string `json:"final_outcome,omitempty"`
	ExecutionOK  *bool  `json:"execution_ok,omitempty"`
}

// LiveRefusal names a record that was not served (Episode: its episode
// directory in a live root).
type LiveRefusal struct {
	Episode string `json:"episode,omitempty"`
	Seq     int    `json:"seq"`
	Code    string `json:"code"`
}

// LiveEpisode is one episode directory of a live root (or the one observer
// output). Loop: ENDED (its LIVE-LOOP.json verified), NO_LOOP_RECORD_YET
// (the loop still runs, or an observer output), LOOP_RECORD_REFUSED.
type LiveEpisode struct {
	EpisodeID    string           `json:"episode_id"`
	Loop         string           `json:"loop"`
	LoopRefusal  string           `json:"loop_refusal,omitempty"`
	Observations int              `json:"observations"`
	Summary      *LiveLoopSummary `json:"summary,omitempty"`
}

// LiveLoopSummary projects LIVE-LOOP.json (odys.live-loop.v1).
type LiveLoopSummary struct {
	Mode        string              `json:"mode"`
	CampaignID  string              `json:"campaign_id"`
	StartedAt   string              `json:"started_at"`
	EndedAt     string              `json:"ended_at"`
	EndedReason string              `json:"ended_reason"`
	IncidentID  string              `json:"incident_id"`
	Decisions   int                 `json:"decisions"`
	Executions  []LiveLoopExecution `json:"executions"`
	Approvals   []LiveLoopApproval  `json:"approvals"`
	SHA256      string              `json:"sha256"`
}

// LiveLoopExecution is one execution the loop records.
type LiveLoopExecution struct {
	DecisionID string `json:"decision_id"`
	Action     string `json:"action"`
	Outcome    string `json:"outcome"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

// LiveLoopApproval is one approval round the loop records.
type LiveLoopApproval struct {
	DecisionHash string `json:"decision_hash"`
	RequestedAt  string `json:"requested_at"`
	Answer       string `json:"answer"`
	AnsweredAt   string `json:"answered_at"`
}

// LiveSet is what the route answers.
type LiveSet struct {
	Statement    string            `json:"statement"`
	ScannedAt    string            `json:"scanned_at"`
	Episodes     []LiveEpisode     `json:"episodes"`
	Observations []LiveObservation `json:"observations"`
	Refusals     []LiveRefusal     `json:"refusals"`
}

// LiveObservationsConfig configures OpenLiveObservations.
type LiveObservationsConfig struct {
	// Dir: an observer output (LIVE-OBSERVER.jsonl at its top) or a live
	// root of episode directories (<campaign>/live). A live root that does
	// not exist yet is accepted when its parent directory exists.
	Dir string
	// Rescan: the records are read again at most this often, when asked
	// for (0: read once).
	Rescan time.Duration
	Now    func() time.Time
}

// LiveObservations is a configured live record source (nil: not configured).
type LiveObservations struct {
	dir    string
	rescan time.Duration
	now    func() time.Time

	mu      sync.Mutex
	scanned time.Time
	set     LiveSet
	err     error
	cache   map[string]LiveObservation // verified records by episode directory, seq and log sha256
}

// OpenLiveObservations checks the configured directory and reads it once. A
// read that fails (more records than the bounds allow, an unreadable
// directory) is an error here and UNAVAILABLE when served later.
func OpenLiveObservations(c LiveObservationsConfig) (*LiveObservations, error) {
	fi, err := os.Lstat(c.Dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if pi, perr := os.Lstat(filepath.Dir(c.Dir)); perr != nil || !pi.IsDir() {
			return nil, fmt.Errorf("live observations: %s does not exist, nor does its parent directory", c.Dir)
		}
	case err != nil:
		return nil, fmt.Errorf("live observations: %w", err)
	case !fi.IsDir():
		return nil, fmt.Errorf("live observations: %s is not a directory (a link is not followed)", c.Dir)
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	l := &LiveObservations{dir: c.Dir, rescan: c.Rescan, now: now, cache: map[string]LiveObservation{}}
	if _, err := l.Current(); err != nil {
		return nil, err
	}

	return l, nil
}

// LoadLiveObservations reads an observer --out directory (or a live root) once.
func LoadLiveObservations(dir string) (*LiveObservations, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("live observations: %w", err)
	}

	return OpenLiveObservations(LiveObservationsConfig{Dir: dir})
}

// Set is the answer of the latest read.
func (l *LiveObservations) Set() LiveSet {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.set
}

// Current is the answer, read again first when the last read is at least
// Rescan old.
func (l *LiveObservations) Current() (LiveSet, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.scanned.IsZero() || l.rescan > 0 && now.Sub(l.scanned) >= l.rescan {
		l.scanned = now
		l.set, l.err = l.scan(now)
	}

	return l.set, l.err
}

type liveSource struct{ dir, id string }

func (l *LiveObservations) scan(now time.Time) (LiveSet, error) {
	set := LiveSet{Statement: LiveStatement, ScannedAt: now.UTC().Format(isoSecond), Episodes: []LiveEpisode{},
		Observations: []LiveObservation{}, Refusals: []LiveRefusal{}}
	var sources []liveSource
	if fi, err := os.Lstat(filepath.Join(l.dir, liveObserverLog)); err == nil && fi.Mode().IsRegular() {
		// one observer output (its directory name need not be an episode id)
		sources = []liveSource{{dir: l.dir, id: filepath.Base(l.dir)}}
	} else {
		ents, err := os.ReadDir(l.dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return set, fmt.Errorf("live observations: %w", err)
		}
		for _, e := range ents {
			// the loop's own files (loop.log, STOP-LOOP) and links are not episodes
			if !e.IsDir() || !liveEpisodeRef.MatchString(e.Name()) {
				continue
			}
			sources = append(sources, liveSource{dir: filepath.Join(l.dir, e.Name()), id: e.Name()})
		}
		if len(sources) > maxLiveEpisodes {
			return set, fmt.Errorf("live observations: more than %d episode directories", maxLiveEpisodes)
		}
		sort.Slice(sources, func(i, j int) bool { return sources[i].id < sources[j].id })
	}
	single := len(sources) == 1 && sources[0].dir == l.dir
	cache := map[string]LiveObservation{}
	for _, src := range sources {
		ep, err := l.episode(src, single, &set, cache)
		if err != nil {
			return set, err
		}
		set.Episodes = append(set.Episodes, ep)
		if len(set.Observations) > maxLiveTotal {
			return set, fmt.Errorf("live observations: more than %d", maxLiveTotal)
		}
	}
	l.cache = cache

	return set, nil
}

// readLog reads a producer log: complete lines only (a line still being
// written, without its newline yet, is not a record yet).
func readLog(p string) ([][]byte, error) {
	f, fi, err := openRegularFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi.Size() > maxLiveLogBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, maxLiveLogBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLiveLogBytes+1))
	if err != nil {
		return nil, err
	}
	b = b[:bytes.LastIndexByte(b, '\n')+1]
	var out [][]byte
	for _, line := range bytes.SplitAfter(b, []byte("\n")) {
		if len(line) > 0 {
			out = append(out, bytes.TrimSuffix(line, []byte("\n")))
		}
	}

	return out, nil
}

// openRegularFile opens p only as the regular file it was when checked: no
// link, no other kind of file, and the same file once open.
func openRegularFile(p string) (*os.File, os.FileInfo, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	if got, err := f.Stat(); err != nil || !os.SameFile(fi, got) {
		f.Close()
		return nil, nil, fmt.Errorf("%s changed while it was opened", p)
	}

	return f, fi, nil
}

func (l *LiveObservations) episode(src liveSource, single bool, set *LiveSet, cache map[string]LiveObservation) (LiveEpisode, error) {
	ep := LiveEpisode{EpisodeID: src.id, Loop: "NO_LOOP_RECORD_YET"}
	switch summary, refusal, found := loadLoopSummary(filepath.Join(src.dir, liveLoopFile), src.id); {
	case !found:
	case refusal != "":
		ep.Loop, ep.LoopRefusal = "LOOP_RECORD_REFUSED", refusal
	default:
		ep.Loop, ep.Summary = "ENDED", summary
	}
	refuse := func(seq int, code string) {
		r := LiveRefusal{Seq: seq, Code: code}
		if !single {
			r.Episode = src.id
		}
		set.Refusals = append(set.Refusals, r)
	}
	lines, err := readLog(filepath.Join(src.dir, liveObserverLog))
	if err != nil {
		// a log that is not a plain file of this episode, or too large: none of its records is served
		refuse(0, "PRODUCER_LOG_UNREADABLE")
		return ep, nil
	}
	if len(lines) > maxLiveObservations {
		return ep, fmt.Errorf("live observations: more than %d in %s", maxLiveObservations, src.id)
	}
	if ep.Loop != "NO_LOOP_RECORD_YET" && hasRecordDirs(src.dir) {
		if _, err := os.Lstat(filepath.Join(src.dir, liveObserverLog)); errors.Is(err, os.ErrNotExist) {
			// the loop ended and nothing binds its records: never served, and said so (seq 0: the episode as a whole)
			refuse(0, "RECORDS_WITHOUT_PRODUCER_LOG")
		}
	}
	for i, raw := range lines {
		n := i + 1
		var line struct {
			Seq         int    `json:"seq"`
			Status      string `json:"status"`
			Observation string `json:"observation"`
			SHA256      string `json:"sha256"`
		}
		if json.Unmarshal(raw, &line) != nil || line.Seq != n || !liveObsPath.MatchString(line.Observation) ||
			line.Observation != fmt.Sprintf("%04d/OBSERVATION.json", line.Seq) {
			refuse(n, "LOG_LINE_MALFORMED")
			continue
		}
		key := src.dir + "\x00" + strconv.Itoa(line.Seq) + "\x00" + line.SHA256
		o, ok := l.cache[key]
		if !ok {
			var code string
			o, code = loadLiveObservation(filepath.Join(src.dir, filepath.FromSlash(line.Observation)), line.Seq, line.SHA256)
			if code != "" {
				refuse(line.Seq, code)
				continue
			}
		}
		cache[key] = o
		if !single && o.EpisodeRef != src.id {
			refuse(line.Seq, "RECORD_NOT_OF_THIS_EPISODE")
			continue
		}
		// a loop that ran in mode observe executed nothing: a record of it that says otherwise is not served
		if ep.Summary != nil && ep.Summary.Mode == "observe" && claimsExecution(o.Governance) {
			refuse(line.Seq, "RECORD_CLAIMS_EXECUTION")
			continue
		}
		set.Observations = append(set.Observations, o)
		ep.Observations++
	}

	return ep, nil
}

var liveRecordDir = regexp.MustCompile(`^[0-9]{4}$`)

// hasRecordDirs reports whether an episode directory holds an NNNN record directory.
func hasRecordDirs(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if e.IsDir() && liveRecordDir.MatchString(e.Name()) {
			return true
		}
	}

	return false
}

func claimsExecution(g json.RawMessage) bool {
	var v struct {
		Executed *bool `json:"executed"`
	}

	return len(g) > 0 && json.Unmarshal(g, &v) == nil && v.Executed != nil && *v.Executed
}

var (
	loopEndedReason = regexp.MustCompile(`^(LANE_ENDED|STOP_REQUESTED|ERROR:.{0,500})$`)
	loopOutcomes    = map[string]bool{"SUCCEEDED": true, "FAILED": true, "INTERRUPTED": true, "REFUSED": true, "NO_ACTION": true}
	loopAnswers     = map[string]bool{"APPROVED": true, "DENIED": true, "EXPIRED": true}
)

// loadLoopSummary reads LIVE-LOOP.json: (summary, "", true) when it is the
// live loop's summary of this episode, (nil, why, true) when it is refused,
// (nil, "", false) when it does not exist (yet).
func loadLoopSummary(p, episode string) (*LiveLoopSummary, string, bool) {
	f, fi, err := openRegularFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", false
	}
	if err != nil {
		return nil, "LOOP_RECORD_UNREADABLE", true
	}
	defer f.Close()
	if fi.Size() > maxLiveRecordBytes {
		return nil, "LOOP_RECORD_UNREADABLE", true
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLiveRecordBytes+1))
	if err != nil {
		return nil, "LOOP_RECORD_UNREADABLE", true
	}
	var r struct {
		Schema      string              `json:"schema"`
		EpisodeID   string              `json:"episode_id"`
		Mode        string              `json:"mode"`
		CampaignID  string              `json:"campaign_id"`
		StartedAt   string              `json:"started_at"`
		EndedAt     string              `json:"ended_at"`
		EndedReason string              `json:"ended_reason"`
		IncidentID  string              `json:"incident_id"`
		Decisions   []json.RawMessage   `json:"decisions"`
		Executions  []LiveLoopExecution `json:"executions"`
		Approvals   []LiveLoopApproval  `json:"approvals"`
	}
	if json.Unmarshal(b, &r) != nil || r.Schema != LiveLoopSchema {
		return nil, "LOOP_RECORD_MALFORMED", true
	}
	if r.EpisodeID != episode {
		return nil, "LOOP_RECORD_NOT_OF_THIS_EPISODE", true
	}
	if r.Mode != "auto" && r.Mode != "observe" || !loopEndedReason.MatchString(r.EndedReason) {
		return nil, "LOOP_RECORD_MALFORMED", true
	}
	if r.Mode == "observe" && len(r.Executions) > 0 {
		return nil, "LOOP_RECORD_CLAIMS_EXECUTION_IN_OBSERVE", true
	}
	for _, x := range r.Executions {
		if !loopOutcomes[x.Outcome] {
			return nil, "LOOP_RECORD_MALFORMED", true
		}
	}
	for _, a := range r.Approvals {
		if !loopAnswers[a.Answer] {
			return nil, "LOOP_RECORD_MALFORMED", true
		}
	}
	sum := sha256.Sum256(b)
	s := &LiveLoopSummary{Mode: r.Mode, CampaignID: r.CampaignID, StartedAt: r.StartedAt, EndedAt: r.EndedAt, EndedReason: r.EndedReason,
		IncidentID: r.IncidentID, Decisions: len(r.Decisions), Executions: r.Executions, Approvals: r.Approvals, SHA256: hex.EncodeToString(sum[:])}
	if s.Executions == nil {
		s.Executions = []LiveLoopExecution{}
	}
	if s.Approvals == nil {
		s.Approvals = []LiveLoopApproval{}
	}

	return s, "", true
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
	// A live observation states the live data state exactly (input only: it
	// is served LIVE_NOT_VERIFIED, never in that state), and the Brain
	// decision's own stated state must agree with it.
	if r.DataState != providers.DataStatedLive {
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
			Executed      *bool  `json:"executed"`
			Result        string `json:"result"`
			EffectiveMode string `json:"effective_mode"`
		}
		if json.Unmarshal(r.Governance, &g) != nil || g.Executed == nil {
			return LiveObservation{}, "RECORD_CLAIMS_EXECUTION"
		}
		// an execution only under a verdict that could authorize it: ALLOWED in the one effective mode that executes
		if *g.Executed && (r.Status != "OK" || g.Result != "ALLOWED" || g.EffectiveMode != liveExecutionMode) {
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

// SetLiveObservations attaches a live record source to the Brain-safe routes.
func (s *Store) SetLiveObservations(l *LiveObservations) { s.live = l }

func (s *Store) serveLive(w http.ResponseWriter, _ *http.Request) {
	if s.live == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	set, err := s.live.Current()
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_OBSERVATIONS_UNREADABLE"))
		return
	}
	var execs map[string]JournalExecution
	var jerr error
	journaled := s.liveRem.Journaled()
	if journaled {
		execs, jerr = s.liveRem.Executions()
	}
	set.Observations = labelExecutions(set.Observations, journaled, execs, jerr)
	envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: LiveObservationSchema}, set))
}

var connectorIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9_.:-]`)

// connectorDecisionID is the connector decision id governance submits a
// decision under (factory/governance.py request_decision_id).
func connectorDecisionID(decisionID string) string {
	s := connectorIDUnsafe.ReplaceAllString("gov:"+decisionID, "-")
	if len(s) > 128 {
		s = s[:128]
	}

	return s
}

// labelExecutions returns a copy of obs in which every record whose
// governance says it executed, or whose decision the verified journal
// executed, carries its execution label.
func labelExecutions(obs []LiveObservation, journaled bool, execs map[string]JournalExecution, jerr error) []LiveObservation {
	out := make([]LiveObservation, len(obs))
	for i, o := range obs {
		out[i] = o
		var b struct {
			DecisionID string `json:"decision_id"`
		}
		if len(o.Brain) == 0 || json.Unmarshal(o.Brain, &b) != nil || b.DecisionID == "" {
			continue
		}
		claimed := claimsExecution(o.Governance)
		x := &LiveExecution{Label: string(envelope.StateLiveNotVerified), RecordSaysExecuted: claimed, ConnectorDecisionID: connectorDecisionID(b.DecisionID)}
		j, found := execs[x.ConnectorDecisionID]
		switch {
		case !journaled:
			x.Reason = "NO_CONNECTOR_JOURNAL"
		case jerr != nil:
			x.Reason = "CONNECTOR_JOURNAL_DOES_NOT_VERIFY"
		case !found:
			x.Reason = "NOT_EXECUTED_IN_CONNECTOR_JOURNAL"
		case j.Episode != o.EpisodeRef:
			x.Reason = "EPISODE_MISMATCH"
		default:
			ok := j.ExecutionOK
			x.Label, x.AuditSeq, x.Status, x.FinalOutcome, x.ExecutionOK = j.Label, j.AuditSeq, j.Status, j.FinalOutcome, &ok
		}
		if claimed || x.Reason == "" {
			out[i].Execution = x
		}
	}

	return out
}

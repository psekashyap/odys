package evalplane

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
)

// Episode science records (Q1 "did the experiment work?", Q2 "can the
// episode be used scientifically?"), produced by the post-seal step
// apps/odys-demo/episode_science_step.py and by `odys evaluate science`
// (requalification). Evaluator-only: they name evaluator criteria (fault
// application, causal timing, healthy controls) and never reach the Brain
// plane.
//
// The step file EPISODE-SCIENCE-STEP.json lists every episode's Q1/Q2 verdict
// and reasons and binds the full records (science/EPISODE-SCIENCE-RECORDS.jsonl)
// by records_sha256. An episode row is served only when its episode is the
// episode of a verified ODYS decision or sequence on this server, and it
// carries that episode's data state. Nothing is recomputed: a verdict is
// shown as recorded, and QUALIFIED is shown only where the record itself
// says Q2 ADMIT with its qualification_protocol criterion PASS.

// Science record schemas.
const (
	ScienceStepSchema   = "odys.post-seal.episode-science-step.v1"
	ScienceRecordSchema = "odys.factory.v2.episode-science.v1"
	ScienceRecordsFile  = "science/EPISODE-SCIENCE-RECORDS.jsonl"
	ScienceStepFile     = "EPISODE-SCIENCE-STEP.json"
)

// Science refusal codes.
const (
	SciCodeMalformed       = "MALFORMED_SCIENCE_RECORD"
	SciCodeRecordsMismatch = "SCIENCE_RECORDS_SHA256_MISMATCH"
	SciCodeEpisodeMissing  = "EPISODE_NOT_LOADED"
	SciCodeUnreadable      = "SCIENCE_RECORD_UNREADABLE"
)

// MaxScienceBytes bounds one step or records file; MaxScienceFiles the
// number of step files.
const (
	MaxScienceBytes = 8 << 20
	MaxScienceFiles = 2000
)

var (
	sciEpisode = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	sciReason  = regexp.MustCompile(`^[A-Z0-9_]{1,96}$`)
	sciOrigin  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	q1Verdicts = map[string]bool{"VALID": true, "INVALID": true, "INDETERMINATE": true, "MISSING": true}
	q2Verdicts = map[string]bool{"ADMIT": true, "REFUSE": true, "MISSING": true}
	critStates = map[string]bool{"PASS": true, "FAIL": true, "MISSING": true}
	errClass   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]{0,63}(?:Error|Exception|Exit|Timeout|Interrupt))\b`)
)

// ScienceCriterion is one recorded Q1 or Q2 criterion (its value is not
// served: it can hold evaluator detail beyond the verdict).
type ScienceCriterion struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	Reason *string `json:"reason"`
	Source string  `json:"source"`
}

// ScienceEpisode is one served episode verdict.
type ScienceEpisode struct {
	EpisodeID  string             `json:"episode_id"`
	Scenario   string             `json:"scenario,omitempty"`
	DataState  string             `json:"data_state"`
	Q1         string             `json:"q1"`
	Q1Reasons  []string           `json:"q1_reasons"`
	Q2         string             `json:"q2"`
	Q2Reasons  []string           `json:"q2_reasons"`
	Qualified  bool               `json:"qualified"`
	Q1Criteria []ScienceCriterion `json:"q1_criteria"`
	Q2Criteria []ScienceCriterion `json:"q2_criteria"`
}

// ScienceStep is one served step file.
type ScienceStep struct {
	File          string            `json:"file"`
	FileSHA256    string            `json:"file_sha256"`
	Origin        string            `json:"origin"`
	Status        string            `json:"status"`
	FinishedAt    string            `json:"finished_at"`
	RecordsSHA256 *string           `json:"records_sha256"`
	Criteria      bool              `json:"criteria"`
	Tools         map[string]string `json:"tools"`
	Episodes      []ScienceEpisode  `json:"episodes"`
	// Unidentified counts the rows of a failed step (status MISSING) that
	// name no episode: Q1 and Q2 MISSING, bound to nothing
	Unidentified int `json:"unidentified"`
	// ErrorClass is the exception class of a failed step's error (its text
	// can carry host paths and is not served)
	ErrorClass string `json:"error_class,omitempty"`
}

// ScienceRefusal is one step file or episode row that is not served.
type ScienceRefusal struct {
	File    string `json:"file"`
	Episode string `json:"episode,omitempty"`
	Code    string `json:"code"`
	Detail  string `json:"detail"`
}

// ScienceSet is what the science route serves.
type ScienceSet struct {
	Steps     []ScienceStep    `json:"steps"`
	Refusals  []ScienceRefusal `json:"refusals"`
	SetSHA256 string           `json:"set_sha256"`
}

// ScienceFiles is a verified directory of episode science records.
type ScienceFiles struct {
	set   ScienceSet
	state string
}

// EpisodeLookup reports the least trusted data state of the verified ODYS
// records of one episode.
type EpisodeLookup func(episode string) (state string, ok bool)

type stepJSON struct {
	Schema        string            `json:"schema"`
	Status        string            `json:"status"`
	FinishedAt    string            `json:"finished_at"`
	RecordsSHA256 *string           `json:"records_sha256"`
	Tools         map[string]string `json:"tools"`
	Error         *string           `json:"error"`
	Episodes      []struct {
		EpisodeID *string  `json:"episode_id"`
		Q1        string   `json:"q1"`
		Q1Reasons []string `json:"q1_reasons"`
		Q2        string   `json:"q2"`
		Q2Reasons []string `json:"q2_reasons"`
	} `json:"episodes"`
}

type recordJSON struct {
	Schema    string `json:"schema"`
	EpisodeID string `json:"episode_id"`
	Scenario  string `json:"scenario"`
	Q1        struct {
		Verdict  string             `json:"verdict"`
		Criteria []ScienceCriterion `json:"criteria"`
	} `json:"q1"`
	Q2 struct {
		Verdict  string             `json:"verdict"`
		Criteria []ScienceCriterion `json:"criteria"`
	} `json:"q2"`
}

func reasonsOK(rs []string) bool {
	if rs == nil {
		return false
	}
	for _, r := range rs {
		if !sciReason.MatchString(r) {
			return false
		}
	}

	return true
}

func criteriaOK(cs []ScienceCriterion) bool {
	for _, c := range cs {
		if !sciReason.MatchString(strings.ToUpper(c.ID)) || !critStates[c.Status] || len(c.Source) > 256 {
			return false
		}
		if c.Reason != nil && !sciReason.MatchString(*c.Reason) {
			return false
		}
	}

	return true
}

func parseStep(raw []byte) (stepJSON, error) {
	var st stepJSON
	if _, err := odysrec.Canonical(raw); err != nil {
		return st, fmt.Errorf("not one strict JSON object (UTF-8, no duplicate keys, no trailing data)")
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("field types do not match %s", ScienceStepSchema)
	}
	switch {
	case st.Schema != ScienceStepSchema:
		return st, fmt.Errorf("schema is not %s", ScienceStepSchema)
	case st.Status != "OK" && st.Status != "MISSING":
		return st, fmt.Errorf("status must be OK or MISSING")
	case st.RecordsSHA256 != nil && !hex64.MatchString(*st.RecordsSHA256):
		return st, fmt.Errorf("records_sha256 is not a sha256")
	case st.Episodes == nil:
		return st, fmt.Errorf("episodes must be an array")
	}
	for k, v := range st.Tools {
		if len(k) > 128 || !hex64.MatchString(v) {
			return st, fmt.Errorf("tools must map a tool name to its sha256")
		}
	}
	for _, e := range st.Episodes {
		if e.EpisodeID == nil {
			// a failed step names a lifecycle record it could not read: only MISSING, never a verdict
			if st.Status != "MISSING" || e.Q1 != "MISSING" || e.Q2 != "MISSING" {
				return st, fmt.Errorf("a row without an episode id must be MISSING in a MISSING step")
			}
			continue
		}
		if e.Q1 == "MISSING" && e.Q1Reasons == nil {
			e.Q1Reasons = []string{}
		}
		if e.Q2 == "MISSING" && e.Q2Reasons == nil {
			e.Q2Reasons = []string{}
		}
		if !sciEpisode.MatchString(*e.EpisodeID) || !q1Verdicts[e.Q1] || !q2Verdicts[e.Q2] || !reasonsOK(e.Q1Reasons) || !reasonsOK(e.Q2Reasons) {
			return st, fmt.Errorf("an episode row does not match the contract (episode id, Q1/Q2 verdicts, reason codes)")
		}
	}

	return st, nil
}

// parseRecords reads the JSONL records the step binds: one strict object per
// line, each an odys.factory.v2.episode-science.v1 record.
func parseRecords(raw []byte) (map[string]recordJSON, error) {
	out := map[string]recordJSON{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), MaxScienceBytes)
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if _, err := odysrec.Canonical(line); err != nil {
			return nil, fmt.Errorf("a records line is not one strict JSON object")
		}
		var r recordJSON
		if err := json.Unmarshal(line, &r); err != nil || r.Schema != ScienceRecordSchema || !sciEpisode.MatchString(r.EpisodeID) {
			return nil, fmt.Errorf("a records line is not an %s record", ScienceRecordSchema)
		}
		if !q1Verdicts[r.Q1.Verdict] || !q2Verdicts[r.Q2.Verdict] || !criteriaOK(r.Q1.Criteria) || !criteriaOK(r.Q2.Criteria) || len(r.Scenario) > 32 {
			return nil, fmt.Errorf("a record's verdicts or criteria do not match the contract")
		}
		if _, dup := out[r.EpisodeID]; dup {
			return nil, fmt.Errorf("two records for one episode")
		}
		out[r.EpisodeID] = r
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("records unreadable")
	}

	return out, nil
}

func readBounded(root *os.Root, p string) ([]byte, error) {
	f, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxScienceBytes+1))
	if err != nil || len(raw) > MaxScienceBytes {
		return nil, fmt.Errorf("unreadable or larger than %d bytes", MaxScienceBytes)
	}

	return raw, nil
}

// LoadScience reads every EPISODE-SCIENCE-STEP.json under dir (recursively,
// through os.Root). The step's parent directory names its origin (the
// staging writes recorded/ and requalified-<reason>/).
func LoadScience(dir string, episode EpisodeLookup) (*ScienceFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("evalplane: science records: %w", err)
	}
	defer root.Close()
	out := &ScienceFiles{set: ScienceSet{Steps: []ScienceStep{}, Refusals: []ScienceRefusal{}}}
	n := 0
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != ScienceStepFile {
			return nil
		}
		if n++; n > MaxScienceFiles {
			return fmt.Errorf("more than %d science step files", MaxScienceFiles)
		}
		refuse := func(ep, code, detail string) {
			out.set.Refusals = append(out.set.Refusals, ScienceRefusal{File: p, Episode: ep, Code: code, Detail: detail})
		}
		raw, err := readBounded(root, p)
		if err != nil {
			refuse("", SciCodeUnreadable, err.Error())
			return nil
		}
		st, err := parseStep(raw)
		if err != nil {
			refuse("", SciCodeMalformed, err.Error())
			return nil
		}
		origin := path.Base(path.Dir(p))
		if !sciOrigin.MatchString(origin) {
			origin = "unlabelled"
		}
		recs := map[string]recordJSON{}
		rp := path.Join(path.Dir(p), ScienceRecordsFile)
		if st.RecordsSHA256 != nil {
			rraw, err := readBounded(root, rp)
			if err == nil {
				if hexSHA(rraw) != *st.RecordsSHA256 {
					refuse("", SciCodeRecordsMismatch, "the records next to the step do not hash to its records_sha256")
					return nil
				}
				if recs, err = parseRecords(rraw); err != nil {
					refuse("", SciCodeMalformed, err.Error())
					return nil
				}
			} else if !os.IsNotExist(err) {
				refuse("", SciCodeUnreadable, "records: "+err.Error())
				return nil
			}
		}
		step := ScienceStep{File: p, FileSHA256: hexSHA(raw), Origin: origin, Status: st.Status, FinishedAt: st.FinishedAt,
			RecordsSHA256: st.RecordsSHA256, Criteria: len(recs) > 0, Tools: st.Tools, Episodes: []ScienceEpisode{}}
		if st.Error != nil {
			if m := errClass.FindStringSubmatch(*st.Error); m != nil {
				step.ErrorClass = m[1]
			} else {
				step.ErrorClass = "UNCLASSIFIED"
			}
		}
		for _, e := range st.Episodes {
			if e.EpisodeID == nil {
				step.Unidentified++
				continue
			}
			id := *e.EpisodeID
			state, ok := episode(id)
			if !ok {
				refuse(id, SciCodeEpisodeMissing, "the episode has no verified ODYS record on this server")
				continue
			}
			q1r, q2r := e.Q1Reasons, e.Q2Reasons
			if q1r == nil {
				q1r = []string{}
			}
			if q2r == nil {
				q2r = []string{}
			}
			se := ScienceEpisode{EpisodeID: id, DataState: state, Q1: e.Q1, Q1Reasons: q1r, Q2: e.Q2,
				Q2Reasons: q2r, Q1Criteria: []ScienceCriterion{}, Q2Criteria: []ScienceCriterion{}}
			if r, ok := recs[id]; ok {
				if r.Q1.Verdict != e.Q1 || r.Q2.Verdict != e.Q2 {
					refuse(id, SciCodeMalformed, "the step's verdicts differ from its records")
					continue
				}
				se.Scenario, se.Q1Criteria, se.Q2Criteria = r.Scenario, r.Q1.Criteria, r.Q2.Criteria
				for _, c := range r.Q2.Criteria {
					if c.ID == "qualification_protocol" && c.Status == "PASS" && e.Q2 == "ADMIT" {
						se.Qualified = true
					}
				}
			}
			step.Episodes = append(step.Episodes, se)
		}
		out.set.Steps = append(out.set.Steps, step)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("evalplane: science records: %w", err)
	}
	sort.Slice(out.set.Steps, func(i, j int) bool { return out.set.Steps[i].File < out.set.Steps[j].File })
	var parts []string
	out.state = "SYNTHETIC" // the label when nothing is served: claims nothing
	rank := map[string]int{"REPLAY": 2, "SYNTHETIC": 1}
	best := 3
	for _, s := range out.set.Steps {
		parts = append(parts, s.FileSHA256)
		for _, e := range s.Episodes {
			r, ok := rank[e.DataState]
			if !ok {
				return nil, fmt.Errorf("evalplane: science episode has unsupported data state %q", e.DataState)
			}
			if r < best {
				best, out.state = r, e.DataState
			}
		}
	}
	sort.Strings(parts)
	out.set.SetSHA256 = hexSHA([]byte(strings.Join(parts, "\n")))

	return out, nil
}

// Set is the served science set.
func (s *ScienceFiles) Set() ScienceSet { return s.set }

func (s *Store) serveScience(w http.ResponseWriter) {
	if s.science == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	st := envelope.StateSynthetic
	src := envelope.Source{Kind: envelope.SourceSyntheticFixture, Schema: ScienceStepSchema, SHA256: s.science.set.SetSHA256}
	if s.science.state == "REPLAY" {
		st = envelope.StateReplay
		src.Kind = envelope.SourceDerived
		src.Derivation = "episode science records bound by episode to verified REPLAY ODYS records"
	}
	envelope.Write(w, http.StatusOK, envelope.OK(st, src, s.science.set))
}

package evalplane

import (
	"encoding/json"
	"fmt"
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

// Evaluator scorecards, written by ops/factory/v2/decision_eval.py:
//
//	<run>/<episode>/SCORECARD.json     odys.episode-scorecard.v1, one per evaluated episode
//	<run>/CAMPAIGN-SCORECARD.json      odys.campaign-scorecard.v1, recomputed over every scorecard below <run>
//
// Evaluator-only: a scorecard names the scenario, the truth seal and the
// evaluator's verdicts, and never reaches the Brain plane. Both records carry
// a content stamp (common.stamp: sha256 of the canonical JSON without
// content_sha256), verified here. An episode scorecard is served only when its
// episode has verified ODYS records on this server, with the least trusted of
// their data state and its own. A campaign scorecard is served only when every
// scorecard it lists is served from the same run with the digest it names:
// its aggregates are never shown over an episode this server cannot show.
// Nothing is recomputed: values are served as recorded.

// Scorecard schemas and file names.
const (
	EpisodeScorecardSchema  = "odys.episode-scorecard.v1"
	CampaignScorecardSchema = "odys.campaign-scorecard.v1"
	EpisodeScorecardFile    = "SCORECARD.json"
	CampaignScorecardFile   = "CAMPAIGN-SCORECARD.json"
)

// Scorecard refusal codes.
const (
	CardCodeMalformed        = "MALFORMED_SCORECARD"
	CardCodeStamp            = "SCORECARD_STAMP_MISMATCH"
	CardCodeUnreadable       = "SCORECARD_UNREADABLE"
	CardCodeEpisodeMissing   = "EPISODE_NOT_LOADED"
	CardCodeCampaignMismatch = "CAMPAIGN_SCORECARD_MISMATCH"
)

// MaxScorecardFiles bounds the number of scorecard files read from one
// directory (each file is bounded by MaxScienceBytes).
const MaxScorecardFiles = 20000

var (
	cardEpisode  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	cardReason   = regexp.MustCompile(`^[A-Z0-9][A-Za-z0-9_:.-]{0,159}$`)
	cardVerdicts = map[string]bool{"PASS": true, "PARTIAL": true, "FAIL": true, "NOT_EVALUABLE": true}
	cardStates   = map[string]int{"REPLAY": 2, "SYNTHETIC": 1}
)

// EpisodeScorecard is one served episode scorecard: its headline fields and
// the verified record as recorded.
type EpisodeScorecard struct {
	File              string          `json:"file"`
	FileSHA256        string          `json:"file_sha256"`
	ContentSHA256     string          `json:"content_sha256"`
	DataState         string          `json:"data_state"`
	EpisodeID         string          `json:"episode_id"`
	Scenario          *string         `json:"scenario"`
	Verdict           string          `json:"verdict"`
	Reasons           []string        `json:"reasons"`
	EvaluationMode    *string         `json:"evaluation_mode"`
	Blinding          *string         `json:"blinding"`
	SealedBeforeTruth *bool           `json:"sealed_before_truth"`
	Decisions         int             `json:"decisions"`
	Record            json.RawMessage `json:"record"`
}

// CampaignScorecard is one served campaign scorecard.
type CampaignScorecard struct {
	File          string          `json:"file"`
	FileSHA256    string          `json:"file_sha256"`
	ContentSHA256 string          `json:"content_sha256"`
	DataState     string          `json:"data_state"`
	Episodes      int             `json:"episodes"`
	Evaluable     int             `json:"evaluable"`
	Verdicts      map[string]int  `json:"verdicts"`
	PassRate      *float64        `json:"pass_rate"`
	Unreadable    []string        `json:"unreadable_scorecards"`
	Record        json.RawMessage `json:"record"`
}

// ScorecardRefusal is one scorecard file that is not served.
type ScorecardRefusal struct {
	File    string `json:"file"`
	Episode string `json:"episode,omitempty"`
	Code    string `json:"code"`
	Detail  string `json:"detail"`
}

// ScorecardSet is what the scorecard route serves.
type ScorecardSet struct {
	Episodes  []EpisodeScorecard  `json:"episodes"`
	Campaigns []CampaignScorecard `json:"campaigns"`
	Refusals  []ScorecardRefusal  `json:"refusals"`
	SetSHA256 string              `json:"set_sha256"`
}

// ScorecardFiles is a verified directory of evaluator scorecards.
type ScorecardFiles struct {
	set   ScorecardSet
	state string
}

type episodeCardJSON struct {
	Schema            string   `json:"schema"`
	EpisodeID         string   `json:"episode_id"`
	Scenario          *string  `json:"scenario"`
	Verdict           string   `json:"verdict"`
	Reasons           []string `json:"reasons"`
	EvaluationMode    *string  `json:"evaluation_mode"`
	Blinding          *string  `json:"blinding"`
	SealedBeforeTruth *bool    `json:"sealed_before_truth"`
	Decisions         int      `json:"decisions"`
	DataState         *string  `json:"data_state"`
	ContentSHA256     string   `json:"content_sha256"`
}

type campaignCardJSON struct {
	Schema         string         `json:"schema"`
	Episodes       int            `json:"episodes"`
	Evaluable      int            `json:"evaluable"`
	Verdicts       map[string]int `json:"verdicts"`
	PassRate       *float64       `json:"pass_rate"`
	Unreadable     []string       `json:"unreadable_scorecards"`
	ContentSHA256  string         `json:"content_sha256"`
	EpisodesDetail []struct {
		Path            string `json:"path"`
		EpisodeID       string `json:"episode_id"`
		ScorecardSHA256 string `json:"scorecard_sha256"`
	} `json:"episodes_detail"`
}

// verifyCard checks the strict JSON, the content stamp and the schema of one
// scorecard file and decodes it into v. code is the refusal code on failure.
func verifyCard(raw []byte, schema string, stampOf func() string, v any) (code string, err error) {
	if _, err := odysrec.Canonical(raw); err != nil {
		return CardCodeMalformed, fmt.Errorf("not one strict JSON object (UTF-8, no duplicate keys, no trailing data)")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return CardCodeMalformed, fmt.Errorf("field types do not match %s", schema)
	}
	c, err := odysrec.Canonical(raw, "content_sha256")
	if err != nil {
		return CardCodeStamp, fmt.Errorf("the content stamp cannot be reproduced: %v", err)
	}
	if want := stampOf(); !hex64.MatchString(want) || hexSHA(c) != want {
		return CardCodeStamp, fmt.Errorf("content_sha256 does not verify")
	}

	return "", nil
}

func parseEpisodeCard(raw []byte) (episodeCardJSON, string, error) {
	var c episodeCardJSON
	if code, err := verifyCard(raw, EpisodeScorecardSchema, func() string { return c.ContentSHA256 }, &c); err != nil {
		return c, code, err
	}
	switch {
	case c.Schema != EpisodeScorecardSchema:
		return c, CardCodeMalformed, fmt.Errorf("schema is not %s", EpisodeScorecardSchema)
	case !cardEpisode.MatchString(c.EpisodeID):
		return c, CardCodeMalformed, fmt.Errorf("episode_id is not an episode id")
	case !cardVerdicts[c.Verdict]:
		return c, CardCodeMalformed, fmt.Errorf("verdict must be PASS, PARTIAL, FAIL or NOT_EVALUABLE")
	case c.Reasons == nil:
		return c, CardCodeMalformed, fmt.Errorf("reasons must be an array")
	case c.Decisions < 0:
		return c, CardCodeMalformed, fmt.Errorf("decisions must not be negative")
	}
	for _, r := range c.Reasons {
		if !cardReason.MatchString(r) {
			return c, CardCodeMalformed, fmt.Errorf("a reason is not a reason code")
		}
	}
	if c.DataState != nil {
		if _, ok := cardStates[*c.DataState]; !ok {
			return c, CardCodeMalformed, fmt.Errorf("unsupported data_state %q", *c.DataState)
		}
	}

	return c, "", nil
}

func parseCampaignCard(raw []byte) (campaignCardJSON, string, error) {
	var c campaignCardJSON
	if code, err := verifyCard(raw, CampaignScorecardSchema, func() string { return c.ContentSHA256 }, &c); err != nil {
		return c, code, err
	}
	switch {
	case c.Schema != CampaignScorecardSchema:
		return c, CardCodeMalformed, fmt.Errorf("schema is not %s", CampaignScorecardSchema)
	case c.Verdicts == nil || c.Unreadable == nil || c.EpisodesDetail == nil:
		return c, CardCodeMalformed, fmt.Errorf("verdicts, unreadable_scorecards and episodes_detail are required")
	case c.Episodes != len(c.EpisodesDetail) || c.Evaluable < 0 || c.Evaluable > c.Episodes:
		return c, CardCodeMalformed, fmt.Errorf("the episode counts do not match episodes_detail")
	}
	for v := range c.Verdicts {
		if !cardVerdicts[v] {
			return c, CardCodeMalformed, fmt.Errorf("unknown verdict %q", v)
		}
	}
	for _, d := range c.EpisodesDetail {
		if !hex64.MatchString(d.ScorecardSHA256) || path.Clean(d.Path) != d.Path || path.IsAbs(d.Path) || strings.HasPrefix(d.Path, "..") ||
			path.Base(d.Path) != EpisodeScorecardFile {
			return c, CardCodeMalformed, fmt.Errorf("an episodes_detail row does not name a scorecard below the campaign by its digest")
		}
	}

	return c, "", nil
}

// LoadScorecards reads every SCORECARD.json and CAMPAIGN-SCORECARD.json under
// dir (recursively, through os.Root). episode reports the data state of the
// verified ODYS records of an episode.
func LoadScorecards(dir string, episode EpisodeLookup) (*ScorecardFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("evalplane: scorecards: %w", err)
	}
	defer root.Close()
	out := &ScorecardFiles{set: ScorecardSet{Episodes: []EpisodeScorecard{}, Campaigns: []CampaignScorecard{}, Refusals: []ScorecardRefusal{}}}
	var campaigns []string
	n := 0
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (d.Name() != EpisodeScorecardFile && d.Name() != CampaignScorecardFile) {
			return nil
		}
		if n++; n > MaxScorecardFiles {
			return fmt.Errorf("more than %d scorecard files", MaxScorecardFiles)
		}
		if d.Name() == CampaignScorecardFile {
			campaigns = append(campaigns, p) // after every episode scorecard is known
			return nil
		}
		refuse := func(ep, code, detail string) {
			out.set.Refusals = append(out.set.Refusals, ScorecardRefusal{File: p, Episode: ep, Code: code, Detail: detail})
		}
		raw, err := readBounded(root, p)
		if err != nil {
			refuse("", CardCodeUnreadable, err.Error())
			return nil
		}
		c, code, err := parseEpisodeCard(raw)
		if err != nil {
			refuse("", code, err.Error())
			return nil
		}
		state, ok := episode(c.EpisodeID)
		if !ok {
			refuse(c.EpisodeID, CardCodeEpisodeMissing, "the episode has no verified ODYS record on this server")
			return nil
		}
		if _, known := cardStates[state]; !known {
			return fmt.Errorf("episode %s has unsupported data state %q", c.EpisodeID, state)
		}
		if c.DataState != nil && cardStates[*c.DataState] < cardStates[state] {
			state = *c.DataState
		}
		out.set.Episodes = append(out.set.Episodes, EpisodeScorecard{File: p, FileSHA256: hexSHA(raw), ContentSHA256: c.ContentSHA256,
			DataState: state, EpisodeID: c.EpisodeID, Scenario: c.Scenario, Verdict: c.Verdict, Reasons: c.Reasons,
			EvaluationMode: c.EvaluationMode, Blinding: c.Blinding, SealedBeforeTruth: c.SealedBeforeTruth, Decisions: c.Decisions,
			Record: json.RawMessage(raw)})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("evalplane: scorecards: %w", err)
	}
	served := map[string]EpisodeScorecard{}
	for _, e := range out.set.Episodes {
		served[e.File] = e
	}
	for _, p := range campaigns {
		refuse := func(code, detail string) {
			out.set.Refusals = append(out.set.Refusals, ScorecardRefusal{File: p, Code: code, Detail: detail})
		}
		raw, err := readBounded(root, p)
		if err != nil {
			refuse(CardCodeUnreadable, err.Error())
			continue
		}
		c, code, err := parseCampaignCard(raw)
		if err != nil {
			refuse(code, err.Error())
			continue
		}
		state, why := "SYNTHETIC", "" // a campaign over no episode claims nothing
		best := 3
		for i, d := range c.EpisodesDetail {
			e, ok := served[path.Join(path.Dir(p), d.Path)]
			switch {
			case !ok:
				why = fmt.Sprintf("episodes_detail[%d] (%s) is not a served scorecard of this run", i, d.Path)
			case e.ContentSHA256 != d.ScorecardSHA256 || e.EpisodeID != d.EpisodeID:
				why = fmt.Sprintf("episodes_detail[%d] (%s) names another scorecard than the one beside it", i, d.Path)
			case cardStates[e.DataState] < best:
				best, state = cardStates[e.DataState], e.DataState
			}
			if why != "" {
				break
			}
		}
		if why != "" {
			refuse(CardCodeCampaignMismatch, why)
			continue
		}
		out.set.Campaigns = append(out.set.Campaigns, CampaignScorecard{File: p, FileSHA256: hexSHA(raw), ContentSHA256: c.ContentSHA256,
			DataState: state, Episodes: c.Episodes, Evaluable: c.Evaluable, Verdicts: c.Verdicts, PassRate: c.PassRate,
			Unreadable: c.Unreadable, Record: json.RawMessage(raw)})
	}
	sort.Slice(out.set.Episodes, func(i, j int) bool { return out.set.Episodes[i].File < out.set.Episodes[j].File })
	sort.Slice(out.set.Campaigns, func(i, j int) bool { return out.set.Campaigns[i].File < out.set.Campaigns[j].File })
	sort.Slice(out.set.Refusals, func(i, j int) bool { return out.set.Refusals[i].File < out.set.Refusals[j].File })
	var parts []string
	out.state = "SYNTHETIC" // the label when nothing is served: claims nothing
	best := 3
	for _, e := range out.set.Episodes {
		parts = append(parts, e.FileSHA256)
		if cardStates[e.DataState] < best {
			best, out.state = cardStates[e.DataState], e.DataState
		}
	}
	for _, c := range out.set.Campaigns {
		parts = append(parts, c.FileSHA256)
	}
	sort.Strings(parts)
	out.set.SetSHA256 = hexSHA([]byte(strings.Join(parts, "\n")))

	return out, nil
}

// Set is the served scorecard set.
func (s *ScorecardFiles) Set() ScorecardSet { return s.set }

func (s *Store) serveScorecards(w http.ResponseWriter) {
	if s.scorecards == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	st := envelope.StateSynthetic
	src := envelope.Source{Kind: envelope.SourceSyntheticFixture, Schema: EpisodeScorecardSchema, SHA256: s.scorecards.set.SetSHA256}
	if s.scorecards.state == "REPLAY" {
		st = envelope.StateReplay
		src.Kind = envelope.SourceDerived
		src.Derivation = "evaluator scorecards bound by episode to verified REPLAY ODYS records"
	}
	envelope.Write(w, http.StatusOK, envelope.OK(st, src, s.scorecards.set))
}

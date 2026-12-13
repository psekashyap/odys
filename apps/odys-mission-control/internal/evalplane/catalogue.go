package evalplane

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/families"
)

// CatalogueSourceSchema is the factory catalogue schema ODYS accepts.
const CatalogueSourceSchema = "day9.factory.catalogue.v1"

// ErrCatalogue reports a catalogue that is not sealed or not parseable.
var ErrCatalogue = errors.New("evalplane: catalogue")

var hostPath = regexp.MustCompile(`/home/[^/\s"']+/`)

// Redact replaces absolute home paths (which carry an account name) with
// "~/" so no host identity leaves the evaluator server.
func Redact(s string) string { return hostPath.ReplaceAllString(s, "~/") }

// Catalogue is the ODYS projection of one sealed factory catalogue version.
type Catalogue struct {
	Source               CatalogueSource  `json:"source"`
	Version              string           `json:"version"`
	BuiltAt              string           `json:"built_at"`
	Notice               string           `json:"notice"`
	CanonicalAdmitted    int              `json:"canonical_admitted"`
	SlotCategories       []Count          `json:"slot_categories_factory"`
	SlotCategoriesAll    []Count          `json:"slot_categories_total_including_pre_factory"`
	Families             []FamilyCoverage `json:"families"`
	Cases                []CaseResult     `json:"cases"`
	Releases             []Release        `json:"releases"`
	Dataset              Dataset          `json:"dataset"`
	PreservedNotAdmitted []Preserved      `json:"preserved_not_admitted"`
	RetiredSeeds         []int64          `json:"retired_seeds"`
	Tools                []Hashed         `json:"tools"`
}

// CatalogueSource binds the projection to the sealed bytes.
type CatalogueSource struct {
	Schema     string `json:"schema"`
	RepoPath   string `json:"repo_path"`
	SHA256     string `json:"sha256"`
	SealedBy   string `json:"sealed_by"`
	SealStatus string `json:"seal_status"`
}

// Count is one category count.
type Count struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// Hashed is a named sha256.
type Hashed struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// FamilyCoverage is one family's qualification record.
type FamilyCoverage struct {
	Code        string      `json:"code"`
	ActuatorID  string      `json:"actuator_id"`
	Label       string      `json:"label"`
	Status      string      `json:"status"`
	Campaign    string      `json:"campaign,omitempty"`
	Case        string      `json:"case,omitempty"`
	Designation string      `json:"designation,omitempty"`
	Slots       []string    `json:"slots"`
	Attempts    []Attempt   `json:"attempts"`
	LabelNotes  []LabelNote `json:"label_notes"`
}

// Attempt is one qualifying attempt of a family.
type Attempt struct {
	Campaign  string   `json:"campaign"`
	Case      string   `json:"case"`
	Status    string   `json:"status"`
	Slots     []string `json:"slots"`
	LabelNote string   `json:"label_note,omitempty"`
}

// LabelNote is a recorded label note with its record hash.
type LabelNote struct {
	Case         string `json:"case"`
	Slot         string `json:"slot"`
	Note         string `json:"note"`
	RecordSHA256 string `json:"record_sha256"`
}

// CaseResult is one case of the catalogue's case_results.
type CaseResult struct {
	CaseID  string     `json:"case_id"`
	Release string     `json:"release"`
	Verdict string     `json:"verdict"`
	Halt    []string   `json:"halt"`
	Slots   []CaseSlot `json:"slots"`
}

// CaseSlot is [sequence, episode_mode, seed, category].
type CaseSlot struct {
	Sequence    int    `json:"sequence"`
	EpisodeMode string `json:"episode_mode"`
	Seed        int64  `json:"seed"`
	Category    string `json:"category"`
}

// Release is one release identity.
type Release struct {
	Name            string   `json:"name"`
	Revision        string   `json:"revision"`
	Q01Contract     string   `json:"q01_contract"`
	Q01RecordSHA256 string   `json:"q01_record_sha256"`
	LRInspectSHA256 string   `json:"lr_inspect_sha256"`
	Cases           []string `json:"cases"`
}

// Dataset is the catalogue's dataset section.
type Dataset struct {
	SplitRule                  string       `json:"split_rule"`
	Sufficiency                string       `json:"sufficiency"`
	Rows                       int          `json:"rows"`
	BoundaryCheck              string       `json:"boundary_check"`
	LeakageCheck               string       `json:"leakage_check"`
	SelectionCheck             string       `json:"selection_check"`
	SelectionDisclosedEpisodes int          `json:"selection_disclosed_episodes"`
	CountsByArmPhaseLabel      []Count      `json:"counts_by_arm_phase_label"`
	ExporterSHA256             string       `json:"reviewed_exporter_sha256"`
	Disclosures                []Disclosure `json:"selection_disclosures"`
}

// Disclosure is one selection disclosure reference.
type Disclosure struct {
	Campaign       string `json:"campaign"`
	CampaignSHA256 string `json:"campaign_sha256"`
	Statement      string `json:"statement"`
	Episodes       int    `json:"episodes"`
}

// Preserved is one preserved, non-admitted episode.
type Preserved struct {
	CaseID               string   `json:"case_id"`
	Sequence             int      `json:"sequence"`
	EpisodeMode          string   `json:"episode_mode"`
	Designation          string   `json:"designation"`
	Outcome              string   `json:"outcome"`
	LocalResearchVerdict string   `json:"local_research_verdict"`
	Halt                 []string `json:"halt"`
}

// raw shapes of day9.factory.catalogue.v1 (tolerant: the source is a
// foreign record; required fields are checked after decoding).
type rawCatalogue struct {
	Schema            string               `json:"schema"`
	Version           string               `json:"version"`
	BuiltAt           string               `json:"built_at"`
	Notice            string               `json:"notice"`
	CanonicalAdmitted *int                 `json:"canonical_admitted"`
	SlotFactory       map[string]int       `json:"slot_categories_factory"`
	SlotAll           map[string]int       `json:"slot_categories_total_including_pre_factory"`
	FamilyCoverage    map[string]rawFamily `json:"family_coverage"`
	CaseResults       map[string]rawCase   `json:"case_results"`
	ReleaseIdentities struct {
		Releases map[string]rawRelease `json:"releases"`
	} `json:"release_identities"`
	Dataset struct {
		SelectionDisclosures []struct {
			Campaign       string            `json:"campaign"`
			CampaignSHA256 string            `json:"campaign_sha256"`
			Statement      string            `json:"statement"`
			Episodes       []json.RawMessage `json:"episodes"`
		} `json:"selection_disclosures"`
		Splits struct {
			Rule        string `json:"rule"`
			Sufficiency string `json:"sufficiency"`
		} `json:"splits"`
		Validation struct {
			Rows                       int            `json:"rows"`
			BoundaryCheck              string         `json:"boundary_check"`
			LeakageCheck               string         `json:"leakage_check"`
			SelectionCheck             string         `json:"selection_check"`
			SelectionDisclosedEpisodes int            `json:"selection_disclosed_episodes"`
			Counts                     map[string]int `json:"counts_by_arm_phase_label"`
			ExporterSHA256             string         `json:"reviewed_exporter_sha256"`
		} `json:"validation"`
	} `json:"dataset"`
	Preserved []struct {
		CaseID               string   `json:"case_id"`
		Sequence             int      `json:"sequence"`
		EpisodeMode          string   `json:"episode_mode"`
		Designation          string   `json:"designation"`
		Outcome              string   `json:"outcome"`
		LocalResearchVerdict string   `json:"local_research_verdict"`
		Halt                 []string `json:"halt"`
	} `json:"preserved_non_admitted"`
	RetiredSeeds []int64           `json:"retired_seeds"`
	Tools        map[string]string `json:"tools"`
}

type rawFamily struct {
	Status      string   `json:"status"`
	Campaign    string   `json:"campaign"`
	Case        string   `json:"case"`
	Designation string   `json:"designation"`
	Slots       []string `json:"slots"`
	Attempts    []struct {
		Campaign  string   `json:"campaign"`
		Case      string   `json:"case"`
		Status    string   `json:"status"`
		Slots     []string `json:"slots"`
		LabelNote string   `json:"label_note"`
	} `json:"attempts"`
	LabelNotes []struct {
		Case         string `json:"case"`
		Slot         string `json:"slot"`
		Note         string `json:"note"`
		RecordSHA256 string `json:"record_sha256"`
	} `json:"label_notes"`
}

type rawCase struct {
	Verdict string              `json:"verdict"`
	Halt    []string            `json:"halt"`
	Slots   [][]json.RawMessage `json:"slots"`
}

type rawRelease struct {
	Revision        string   `json:"revision"`
	Q01Contract     string   `json:"q01_contract"`
	LRInspectSHA256 string   `json:"lr_inspect_sha256"`
	Cases           []string `json:"cases"`
	Q01Record       struct {
		SHA256 string `json:"sha256"`
	} `json:"q01_record"`
}

// LoadCatalogue reads a committed catalogue, verifies it against the
// SHA256SUMS that seals it, and projects it. repoPath is the display path.
func LoadCatalogue(path, sumsPath, repoPath string) (Catalogue, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Catalogue{}, fmt.Errorf("%w: read %s: %v", ErrCatalogue, Redact(filepath.ToSlash(repoPath)), pathFree(err))
	}
	sha := bundle.SHA256Hex(raw)
	want, err := sealedDigest(sumsPath, filepath.Base(path))
	if err != nil {
		return Catalogue{}, err
	}
	if want != sha {
		return Catalogue{}, fmt.Errorf("%w: SEAL_MISMATCH (%s sealed %s, file is %s)", ErrCatalogue, filepath.Base(sumsPath), want, sha)
	}

	return ProjectCatalogue(raw, CatalogueSource{Schema: CatalogueSourceSchema, RepoPath: repoPath, SHA256: sha,
		SealedBy: Redact(filepath.ToSlash(filepath.Join(filepath.Dir(repoPath), filepath.Base(sumsPath)))), SealStatus: "VERIFIED"})
}

func sealedDigest(sumsPath, name string) (string, error) {
	b, err := os.ReadFile(sumsPath)
	if err != nil {
		return "", fmt.Errorf("%w: read seal %s of %s: %v", ErrCatalogue, filepath.Base(sumsPath), name, pathFree(err))
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "./") == name && len(f[0]) == 64 {
			return f[0], nil
		}
	}

	return "", fmt.Errorf("%w: %s is not sealed by %s", ErrCatalogue, name, filepath.Base(sumsPath))
}

// pathFree is the reason of a file error without the path it names: the
// refusal is served to the browser, which never sees a host path.
func pathFree(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}

	return err
}

// ProjectCatalogue maps the raw catalogue to the ODYS projection.
func ProjectCatalogue(raw []byte, src CatalogueSource) (Catalogue, error) {
	var rc rawCatalogue
	if err := json.Unmarshal(raw, &rc); err != nil {
		return Catalogue{}, fmt.Errorf("%w: decode: %v", ErrCatalogue, err)
	}
	if rc.Schema != CatalogueSourceSchema {
		return Catalogue{}, fmt.Errorf("%w: unsupported_schema %q", ErrCatalogue, rc.Schema)
	}
	if rc.Version == "" || rc.CanonicalAdmitted == nil || len(rc.FamilyCoverage) == 0 || len(rc.CaseResults) == 0 {
		return Catalogue{}, fmt.Errorf("%w: required fields missing", ErrCatalogue)
	}
	c := Catalogue{
		Source: src, Version: rc.Version, BuiltAt: rc.BuiltAt, Notice: Redact(rc.Notice),
		CanonicalAdmitted: *rc.CanonicalAdmitted,
		SlotCategories:    counts(rc.SlotFactory), SlotCategoriesAll: counts(rc.SlotAll),
		Families: []FamilyCoverage{}, Cases: []CaseResult{}, Releases: []Release{},
		PreservedNotAdmitted: []Preserved{}, RetiredSeeds: rc.RetiredSeeds, Tools: []Hashed{},
	}
	if c.RetiredSeeds == nil {
		c.RetiredSeeds = []int64{}
	}

	caseRelease := map[string]string{}
	relNames := sortedKeys(rc.ReleaseIdentities.Releases)
	for _, name := range relNames {
		r := rc.ReleaseIdentities.Releases[name]
		cases := append([]string{}, r.Cases...)
		sort.Strings(cases)
		for _, k := range cases {
			caseRelease[k] = name
		}
		c.Releases = append(c.Releases, Release{Name: name, Revision: r.Revision, Q01Contract: r.Q01Contract,
			Q01RecordSHA256: r.Q01Record.SHA256, LRInspectSHA256: r.LRInspectSHA256, Cases: cases})
	}

	for _, code := range sortedKeys(rc.FamilyCoverage) {
		rf := rc.FamilyCoverage[code]
		f, ok := families.ByCode(code)
		if !ok {
			return Catalogue{}, fmt.Errorf("%w: unknown family %q", ErrCatalogue, code)
		}
		fc := FamilyCoverage{Code: code, ActuatorID: f.ActuatorID, Label: f.Label, Status: rf.Status, Campaign: rf.Campaign,
			Case: rf.Case, Designation: rf.Designation, Slots: nonNil(rf.Slots), Attempts: []Attempt{}, LabelNotes: []LabelNote{}}
		for _, a := range rf.Attempts {
			fc.Attempts = append(fc.Attempts, Attempt{Campaign: a.Campaign, Case: a.Case, Status: a.Status, Slots: nonNil(a.Slots), LabelNote: Redact(a.LabelNote)})
		}
		for _, n := range rf.LabelNotes {
			fc.LabelNotes = append(fc.LabelNotes, LabelNote{Case: n.Case, Slot: n.Slot, Note: Redact(n.Note), RecordSHA256: n.RecordSHA256})
		}
		c.Families = append(c.Families, fc)
	}

	for _, id := range sortedKeys(rc.CaseResults) {
		r := rc.CaseResults[id]
		cr := CaseResult{CaseID: id, Release: caseRelease[id], Verdict: r.Verdict, Halt: redactAll(r.Halt), Slots: []CaseSlot{}}
		if cr.Release == "" {
			cr.Release = "UNATTRIBUTED"
		}
		for _, s := range r.Slots {
			if len(s) != 4 {
				return Catalogue{}, fmt.Errorf("%w: case %s slot shape", ErrCatalogue, id)
			}
			var cs CaseSlot
			if json.Unmarshal(s[0], &cs.Sequence) != nil || json.Unmarshal(s[1], &cs.EpisodeMode) != nil ||
				json.Unmarshal(s[2], &cs.Seed) != nil || json.Unmarshal(s[3], &cs.Category) != nil {
				return Catalogue{}, fmt.Errorf("%w: case %s slot values", ErrCatalogue, id)
			}
			cr.Slots = append(cr.Slots, cs)
		}
		c.Cases = append(c.Cases, cr)
	}

	v := rc.Dataset.Validation
	c.Dataset = Dataset{SplitRule: rc.Dataset.Splits.Rule, Sufficiency: rc.Dataset.Splits.Sufficiency, Rows: v.Rows,
		BoundaryCheck: v.BoundaryCheck, LeakageCheck: v.LeakageCheck, SelectionCheck: v.SelectionCheck,
		SelectionDisclosedEpisodes: v.SelectionDisclosedEpisodes, CountsByArmPhaseLabel: counts(v.Counts),
		ExporterSHA256: v.ExporterSHA256, Disclosures: []Disclosure{}}
	for _, d := range rc.Dataset.SelectionDisclosures {
		c.Dataset.Disclosures = append(c.Dataset.Disclosures, Disclosure{Campaign: d.Campaign, CampaignSHA256: d.CampaignSHA256,
			Statement: Redact(d.Statement), Episodes: len(d.Episodes)})
	}
	for _, p := range rc.Preserved {
		c.PreservedNotAdmitted = append(c.PreservedNotAdmitted, Preserved{CaseID: p.CaseID, Sequence: p.Sequence, EpisodeMode: p.EpisodeMode,
			Designation: p.Designation, Outcome: p.Outcome, LocalResearchVerdict: p.LocalResearchVerdict, Halt: redactAll(p.Halt)})
	}
	for _, n := range sortedKeys(rc.Tools) {
		c.Tools = append(c.Tools, Hashed{Name: n, SHA256: rc.Tools[n]})
	}

	return c, nil
}

func counts(m map[string]int) []Count {
	out := []Count{}
	for _, k := range sortedKeys(m) {
		out = append(out, Count{Key: k, Count: m[k]})
	}

	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}

func redactAll(s []string) []string {
	out := make([]string, 0, len(s))
	for _, v := range s {
		out = append(out, Redact(v))
	}

	return out
}

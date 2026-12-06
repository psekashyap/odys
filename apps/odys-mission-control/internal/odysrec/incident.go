package odysrec

// odys.incident-report.v1 (apps/odys-reports/incident_report.py): the
// incident report of each sealed decision of an episode, written after the
// evaluator into <post-seal dir>/reports/<episode>/dNNN/INCIDENT-REPORT.json.
// Each record is decoded strictly (no unknown field) and must carry its
// content_sha256 stamp, its own episode and decision index, and a shown text
// that agrees with its badge: the template exactly, or an LLM text whose
// request was ACCEPTED and whose grounding check passed. A record that does
// not verify is listed as a refusal, never served. The brain server serves a
// report only bound to a verified decision (brainplane/incident.go). These
// records are display text: nothing here decides, suggests or executes.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	IncidentReportSchema = "odys.incident-report.v1"
	incidentReportFile   = "INCIDENT-REPORT.json"
	incidentTemplate     = "Template report"
	maxIncidentReports   = 10000
	maxIncidentBytes     = 1 << 20
)

var (
	incidentEpisode  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	incidentDecision = regexp.MustCompile(`^d([0-9]{3})$`)
	// the decision and evidence ids a route or an in-app anchor can take
	incidentID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`)
)

// LoadIncidentReports reads a reports directory (<post-seal dir>/reports).
func LoadIncidentReports(dir string) (providers.IncidentReports, error) {
	set := providers.IncidentReports{Reports: map[string]providers.IncidentReport{}, Refusals: []providers.IncidentReportRefusal{}}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return set, fmt.Errorf("incident reports: %s is not a directory", dir)
	}
	eps, err := os.ReadDir(dir)
	if err != nil {
		return set, fmt.Errorf("incident reports: %w", err)
	}
	seen := map[string]string{}
	n := 0
	for _, ep := range eps {
		if !ep.IsDir() || !incidentEpisode.MatchString(ep.Name()) {
			continue
		}
		ds, err := os.ReadDir(filepath.Join(dir, ep.Name()))
		if err != nil {
			continue
		}
		for _, d := range ds {
			m := incidentDecision.FindStringSubmatch(d.Name())
			if !d.IsDir() || m == nil {
				continue
			}
			if n++; n > maxIncidentReports {
				return set, fmt.Errorf("incident reports: more than %d", maxIncidentReports)
			}
			rel := ep.Name() + "/" + d.Name() + "/" + incidentReportFile
			var index int
			_, _ = fmt.Sscanf(m[1], "%d", &index)
			r, code := loadIncidentReport(filepath.Join(dir, ep.Name(), d.Name(), incidentReportFile), ep.Name(), index)
			if code == "" {
				if _, dup := seen[r.DecisionID]; dup {
					code = "DUPLICATE_DECISION"
				}
			}
			if code != "" {
				set.Refusals = append(set.Refusals, providers.IncidentReportRefusal{Path: rel, Code: code})
				continue
			}
			seen[r.DecisionID] = rel
			set.Reports[r.DecisionID] = r
		}
	}
	sort.Slice(set.Refusals, func(i, j int) bool { return set.Refusals[i].Path < set.Refusals[j].Path })

	return set, nil
}

func loadIncidentReport(p, episode string, index int) (providers.IncidentReport, string) {
	f, fi, err := openRegular(p)
	if err != nil {
		return providers.IncidentReport{}, "RECORD_UNREADABLE"
	}
	defer f.Close()
	if fi.Size() > maxIncidentBytes {
		return providers.IncidentReport{}, "RECORD_UNREADABLE"
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxIncidentBytes+1))
	if err != nil || len(raw) > maxIncidentBytes {
		return providers.IncidentReport{}, "RECORD_UNREADABLE"
	}
	var r providers.IncidentReport
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Schema != IncidentReportSchema {
		return providers.IncidentReport{}, "RECORD_MALFORMED"
	}
	c, err := Canonical(raw, "content_sha256")
	if err != nil || sha256Hex(c) != r.ContentSHA256 {
		return providers.IncidentReport{}, "STAMP_MISMATCH"
	}
	if !consistentIncident(&r, episode, index) {
		return providers.IncidentReport{}, "RECORD_INCONSISTENT"
	}
	if r.Inputs == nil {
		r.Inputs = []providers.IncidentInput{}
	}
	if r.Notes == nil {
		r.Notes = []string{}
	}
	if r.Grounding.Problems == nil {
		r.Grounding.Problems = []string{}
	}
	if r.Grounding.Failures == nil {
		r.Grounding.Failures = []providers.IncidentGroundingFailure{}
	}

	return r, ""
}

// consistentIncident: a record of its own episode and decision index, bound
// to a decision by its seal, citing only ids an in-app anchor can take, and
// showing either the template exactly (template badge) or an ACCEPTED,
// grounded LLM text under the badge that names its provider and model.
func consistentIncident(r *providers.IncidentReport, episode string, index int) bool {
	if r.EpisodeRef != episode || r.DecisionIndex != index || !incidentID.MatchString(r.DecisionID) ||
		!hex64.MatchString(r.DecisionSHA256) || !hex64.MatchString(r.BundleSHA256) || r.TemplateMarkdown == "" {
		return false
	}
	for _, c := range r.Citations {
		if !incidentID.MatchString(c.ID) {
			return false
		}
	}
	passed := r.Grounding.Passed != nil && *r.Grounding.Passed
	switch r.Shown {
	case "template":
		return r.Badge == incidentTemplate && r.Markdown == r.TemplateMarkdown && r.LLM.Status != "ACCEPTED"
	case "llm":
		return r.LLM.Status == "ACCEPTED" && passed && r.LLM.Model != nil && r.Markdown != "" &&
			r.Badge == fmt.Sprintf("Written by %s %s from ODYS evidence", r.LLM.Provider, *r.LLM.Model) && isHex(r.LLM.ResponseSHA256)
	}

	return false
}

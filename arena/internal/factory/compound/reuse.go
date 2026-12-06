package compound

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// This file holds functions ported unchanged (apart from the receiver and
// the check id) from package q01, so that the compound contract measures
// with the reviewed single-family code. prom.go is a byte copy of
// q01/prom.go (only the package line differs; nonretroactivity_test.go
// proves it).

func unix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func readJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	return json.NewDecoder(bytes.NewReader(raw)).Decode(out)
}

// targetPodRE is q01's (bounded_exceptions.go): the pod names of service's
// Deployment pods.
func targetPodRE(service string) *regexp.Regexp {
	re, err := regexp.Compile(`^` + regexp.QuoteMeta(service) + `-[bcdfghjklmnpqrstvwxz2456789]{6,10}-[bcdfghjklmnpqrstvwxz2456789]{5}$`)
	if err != nil {
		return nil
	}

	return re
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}

	return true
}

// podScrapes is q01's: the scrape-instant series of the one scrape target of
// pod.
func podScrapes(scrapes map[string]scrapeSeries, pod string) (scrapeSeries, bool) {
	var out scrapeSeries
	n := 0
	for k, sc := range scrapes {
		if parts := strings.Split(k, "|"); len(parts) == 3 && parts[2] == pod {
			out, n = sc, n+1
		}
	}

	return out, n == 1
}

// diagPod is q01's: one pod of the streaming log capture's diagnostics.
type diagPod struct {
	Name     string `json:"name"`
	UID      string `json:"uid"`
	Restarts *int64 `json:"restarts"`
	Deleted  bool   `json:"deleted"`
}

func describePods(ps []diagPod) string {
	var out []string
	for _, p := range ps {
		r := "unknown"
		if p.Restarts != nil {
			r = fmt.Sprint(*p.Restarts)
		}
		out = append(out, fmt.Sprintf("%s deleted=%t restarts=%s", p.Name, p.Deleted, r))
	}
	if len(out) == 0 {
		return "none"
	}

	return strings.Join(out, ", ")
}

// capture is q01's Q01-CAPTURE, unchanged (check id Q01C-CAPTURE).
func (e *evaluation) capture(run string) {
	const id = "Q01C-CAPTURE"
	one := func(pattern string) (map[string]any, string) {
		m, _ := filepath.Glob(filepath.Join(run, pattern))
		if len(m) != 1 {
			return nil, fmt.Sprintf("%d files match %s", len(m), pattern)
		}
		var doc map[string]any
		if err := readJSON(m[0], &doc); err != nil {
			return nil, err.Error()
		}
		return doc, ""
	}
	var probs []string
	tel, why := one("telemetry/episodes/*-phase-final-telemetry.json")
	if why != "" {
		e.add(id, StatusMissing, "final telemetry capture: "+why, nil)
		return
	}
	if idm, _ := tel["identity"].(map[string]any); tel["capture_status"] != "telemetry_complete" || idm == nil || idm["episode_id"] != e.in.EpisodeID {
		probs = append(probs, fmt.Sprintf("final telemetry capture %v for %v", tel["capture_status"], idm["episode_id"]))
	}
	diag, why := one("logs/episodes/*-phase-final-log-capture-diagnostics.json")
	if why != "" {
		e.add(id, StatusMissing, "streaming log capture diagnostics: "+why, nil)
		return
	}
	totals, _ := diag["totals"].(map[string]any)
	watch, _ := diag["watch"].(map[string]any)
	num := func(m map[string]any, k string) float64 { v, _ := m[k].(float64); return v }
	if diag["complete"] != true || totals == nil || num(totals, "containers_uncovered") != 0 || num(totals, "containers_tainted") != 0 ||
		num(totals, "read_errors") != 0 || num(watch, "decode_errors") != 0 {
		probs = append(probs, fmt.Sprintf("streaming log capture complete=%v uncovered=%v tainted=%v read_errors=%v",
			diag["complete"], num(totals, "containers_uncovered"), num(totals, "containers_tainted"), num(totals, "read_errors")))
	}
	logs, why := one("logs/episodes/*-phase-final-logs.json")
	if why != "" {
		e.add(id, StatusMissing, "final log capture: "+why, nil)
		return
	}
	churn := num(totals, "pods_deleted") > 0
	if pods, ok := diag["pods"].([]any); ok {
		for _, p := range pods {
			if pm, ok := p.(map[string]any); ok && num(pm, "restarts") > 0 {
				churn = true
			}
		}
	}
	switch {
	case logs["capture_status"] == "logs_complete":
	case logs["capture_status"] == "logs_incomplete" && logs["reason"] == "pod_identity_discontinuity" && churn:
	default:
		probs = append(probs, fmt.Sprintf("final log capture %v (%v) without the pod turnover that explains it", logs["capture_status"], logs["reason"]))
	}
	if len(probs) > 0 {
		e.add(id, StatusMissing, "incomplete capture: "+strings.Join(probs, "; "), nil)
		return
	}
	e.add(id, StatusPass, "", nil)
}

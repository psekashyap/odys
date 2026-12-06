package quiescence

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C13 real-data adversarial controls (ANALYSIS ONLY, never a verdict): the
// sealed lr-d2-p02 and lr-case-p29 E2 stages are COPIED (the case roots are
// read-only and never written) and perturbed in the copy, then evaluated
// under the UNSIGNED v3 template completed in memory (Q01_C13_V3_RECORD).
// They exercise the Go v3 code on real exports: every perturbation that
// breaks a genuine drain or a genuine pod turnover must be refused, and the
// unperturbed copy must reproduce the replay's v3 analysis. Skipped without
// Q01_C13_ROOTS / Q01_C13_V3_RECORD.
func TestC13RealDataAdversarialControls(t *testing.T) {
	roots, rec := os.Getenv("Q01_C13_ROOTS"), os.Getenv("Q01_C13_V3_RECORD")
	if roots == "" || rec == "" {
		t.Skip("Q01_C13_ROOTS / Q01_C13_V3_RECORD not set")
	}
	raw, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	var tmpl Tolerances
	if err := json.Unmarshal(raw, &tmpl); err != nil {
		t.Fatal(err)
	}
	stage := func(t *testing.T, c string) Input {
		in, _, err := replayInput(filepath.Join(roots, c))
		if err != nil {
			t.Fatal(err)
		}
		dst := t.TempDir()
		for _, rel := range []string{"run/dataset", "run/journal", "run/logs", "run/telemetry", "run/world-artifacts", "prometheus-export"} {
			copyTree(t, filepath.Join(in.StageDir, rel), filepath.Join(dst, rel))
		}
		in.StageDir = dst
		in.Tolerances = analysisRecord(tmpl, in)
		in.TolerancesSHA256 = "ANALYSIS-ONLY"
		return in
	}
	series := func(t *testing.T, dir, metric string, edit func(labels map[string]any, vals []any)) {
		editJSON(t, filepath.Join(dir, "prometheus-export", metric+".json"), func(m map[string]any) {
			for _, r := range m["data"].(map[string]any)["result"].([]any) {
				rm := r.(map[string]any)
				edit(rm["metric"].(map[string]any), rm["values"].([]any))
			}
		})
	}
	// lr-d2-p02: svc-015's queue read 80 (pre-removal scrape), 74 at +2.24 s,
	// 31 at +7.24 s, 0 at +12.24 s; svc-003's 42, 36, 0. Limit 6.
	// queue_dlq_publish_total is listed in its SUMMARY.json (svc-015
	// dead-lettered: 76 at the reference step, 77 after the removal), and
	// svc-003, which also drained from above the limit, has no DLQ series:
	// under the D5 evidence rule (review MAJOR-3) that is MISSING, never zero,
	// so the unperturbed copy is REJECT (the v2 FAIL stands). The perturbation
	// controls run on a SYNTHETIC base that adds a constant-0 DLQ series for
	// svc-003 (code-path analysis only, never evidence): it shows that this
	// absent series is the only reason, and each perturbation is then
	// attributable to its own condition.
	t.Run("lr-d2-p02", func(t *testing.T) {
		base := stage(t, "lr-d2-p02")
		v := Evaluate(base)
		if qd := check(v, "Q01-QUEUE-DRAIN"); v.Outcome != OutcomeReject || qd.Status != StatusMissing ||
			!strings.Contains(qd.Detail, "queue svc-003/q0 dead-letter publications: no series") || strings.Contains(qd.Detail, "svc-015") {
			t.Fatalf("unperturbed copy: %s %+v", v.Outcome, qd)
		}
		for _, c := range v.Checks {
			if c.Status != StatusPass && c.ID != "Q01-QUEUE-DRAIN" && c.ID != "Q01-POST-RECOVERY" {
				t.Fatalf("unperturbed copy: %s %s %s", c.ID, c.Status, c.Detail)
			}
		}
		removal := v3RemovalOf(t, base)
		synthetic := func(t *testing.T, dir string) {
			var labels map[string]any
			series(t, dir, "queue_depth", func(l map[string]any, vals []any) {
				if l["service"] == "svc-003" {
					labels = l
				}
			})
			editJSON(t, filepath.Join(dir, "prometheus-export", metricDLQPublish+".json"), func(m map[string]any) {
				res := m["data"].(map[string]any)["result"].([]any)
				var zero []any
				for _, pv := range res[0].(map[string]any)["values"].([]any) {
					zero = append(zero, []any{pv.([]any)[0], "0"})
				}
				l := map[string]any{"__name__": metricDLQPublish, "outcome": "success"}
				for k, v := range labels {
					if k != "__name__" {
						l[k] = v
					}
				}
				m["data"].(map[string]any)["result"] = append(res, map[string]any{"metric": l, "values": zero})
			})
			editJSON(t, filepath.Join(dir, "prometheus-export", "SUMMARY.json"), func(m map[string]any) {
				m["metrics"].(map[string]any)[metricDLQPublish].(map[string]any)["series"] = 2
			})
		}
		sb := stage(t, "lr-d2-p02")
		synthetic(t, sb.StageDir)
		sv := Evaluate(sb)
		if qd := check(sv, "Q01-QUEUE-DRAIN"); sv.Outcome != OutcomePass || qd.Status != StatusPass || qd.Values["dead_letter_margin_min"] != 0 || qd.Values["consumption_margin_min"] != 12 {
			t.Fatalf("synthetic base: %s %+v", sv.Outcome, qd)
		}
		world := func(t *testing.T, dir string, edit func(svc, cfg string) string) {
			m, _ := filepath.Glob(filepath.Join(dir, "run", "world-artifacts", "worlds", "*.json"))
			editJSON(t, m[0], func(doc map[string]any) {
				wf := doc["WorldFiles"].(map[string]any)
				for k, v := range wf {
					raw, err := base64.StdEncoding.DecodeString(v.(string))
					if err != nil {
						t.Fatal(err)
					}
					wf[k] = base64.StdEncoding.EncodeToString([]byte(edit(k, string(raw))))
				}
			})
		}
		type ctl struct {
			edit  func(t *testing.T, dir string)
			drain string
		}
		atOffset := func(lo, hi float64, val string, svc string) func(t *testing.T, dir string) {
			return func(t *testing.T, dir string) {
				series(t, dir, "queue_depth", func(l map[string]any, vals []any) {
					if l["service"] != svc {
						return
					}
					for _, pv := range vals {
						p := pv.([]any)
						if ts := p[0].(float64); ts-removal >= lo && ts-removal < hi {
							p[1] = val
						}
					}
				})
			}
		}
		for name, c := range map[string]ctl{
			"relapse inside the drain interval (svc-015 85 at the +7 s scrape)": {atOffset(5, 10, "85", "svc-015"), StatusFail},
			"surge after the drain (svc-003 40 at the +12 s scrape)":            {atOffset(10, 15, "40", "svc-003"), StatusFail},
			"slow drain (svc-015 31 held through QJ)":                           {atOffset(5, 45, "31", "svc-015"), StatusNotApplicable},
			"no scrape instants for svc-015": {func(t *testing.T, dir string) {
				editJSON(t, filepath.Join(dir, "prometheus-export", ScrapeTimestampsFile), func(m map[string]any) {
					var kept []any
					for _, r := range m["data"].(map[string]any)["result"].([]any) {
						if !strings.HasPrefix(fmt.Sprint(r.(map[string]any)["metric"].(map[string]any)["pod"]), "svc-015-") {
							kept = append(kept, r)
						}
					}
					m["data"].(map[string]any)["result"] = kept
				})
			}, StatusMissing},
			"drained by loss (svc-015 consume count frozen from the removal)": {func(t *testing.T, dir string) {
				series(t, dir, "queue_consume_duration_seconds_count", func(l map[string]any, vals []any) {
					if l["service"] != "svc-015" {
						return
					}
					var hold any
					for _, pv := range vals {
						p := pv.([]any)
						if p[0].(float64) <= removal-6 {
							hold = p[1]
						} else {
							p[1] = hold
						}
					}
				})
			}, StatusFail},
			"no consumption series": {func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "prometheus-export", "queue_consume_duration_seconds_count.json")); err != nil {
					t.Fatal(err)
				}
			}, StatusMissing},
			// D6 (review MAJOR-2): svc-015 dead-letters one more message
			// after the removal (2 > concurrency 1).
			"svc-015 dead-letters a second message after the removal": {func(t *testing.T, dir string) {
				series(t, dir, metricDLQPublish, func(l map[string]any, vals []any) {
					if l["service"] != "svc-015" {
						return
					}
					for _, pv := range vals {
						p := pv.([]any)
						if p[0].(float64)-removal > 30 {
							p[1] = "78"
						}
					}
				})
			}, StatusFail},
			// MAJOR-3: the listed DLQ file absent.
			"the DLQ file absent (listed in SUMMARY.json)": {func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "prometheus-export", metricDLQPublish+".json")); err != nil {
					t.Fatal(err)
				}
			}, StatusMissing},
			// D7 (review MINOR-6): a consumer that drops instead of
			// dead-lettering.
			"svc-015's consumer without a DLQ (sealed world)": {func(t *testing.T, dir string) {
				world(t, dir, func(k, cfg string) string {
					if k != "configs/svc-015.yaml" {
						return cfg
					}
					return strings.Replace(cfg, "dlq: true", "dlq: false", 1)
				})
			}, StatusMissing},
			"no sealed world": {func(t *testing.T, dir string) {
				if err := os.RemoveAll(filepath.Join(dir, "run", "world-artifacts")); err != nil {
					t.Fatal(err)
				}
			}, StatusMissing},
		} {
			t.Run(name, func(t *testing.T) {
				in := stage(t, "lr-d2-p02")
				synthetic(t, in.StageDir)
				c.edit(t, in.StageDir)
				v := Evaluate(in)
				if v.Outcome == OutcomePass || v.Established() {
					t.Fatalf("PASS: %v", v.Reasons)
				}
				if got := check(v, "Q01-QUEUE-DRAIN"); got.Status != c.drain {
					t.Fatalf("Q01-QUEUE-DRAIN %s %q (want %s)", got.Status, got.Detail, c.drain)
				}
				t.Logf("%s: %s %v", name, v.Outcome, v.Reasons)
			})
		}
	})
	// lr-case-p29: under the template only the harness-record conditions
	// (C11, C12, C14's readiness record) are missing; perturbing the real
	// pod-turnover evidence makes C13 / C14 / C15 fail as well.
	t.Run("lr-case-p29", func(t *testing.T) {
		base := stage(t, "lr-case-p29")
		v := Evaluate(base)
		d := check(v, "Q01-RECOVERY").Detail
		for _, c := range []string{"C2 ", "C3 ", "C4 ", "C5 ", "C6 ", "C7 ", "C8 ", "C9 ", "C10 ", "C13 ", "C15 "} {
			if strings.Contains(d, "; "+c) || strings.Contains(d, ": "+c) {
				t.Fatalf("the real p29 evidence fails %s: %s", c, d)
			}
		}
		for _, c := range []string{"C11 ", "C12 ", "C14 "} {
			if !strings.Contains(d, c) {
				t.Fatalf("p29 has no harness record, %s must be named: %s", c, d)
			}
		}
		diag := func(t *testing.T, dir string, edit func(p map[string]any)) {
			m, _ := filepath.Glob(filepath.Join(dir, "run", "logs", "episodes", "*-phase-final-log-capture-diagnostics.json"))
			editJSON(t, m[0], func(doc map[string]any) {
				for _, p := range doc["pods"].([]any) {
					edit(p.(map[string]any))
				}
			})
		}
		for name, c := range map[string]struct {
			edit func(t *testing.T, dir string)
			cond string
		}{
			"the replacement restarted": {func(t *testing.T, dir string) {
				diag(t, dir, func(p map[string]any) {
					if p["name"] == "svc-012-b88676877-pltcd" {
						p["restarts"] = 2
					}
				})
			}, "C14 "},
			"the crashed pod never terminated": {func(t *testing.T, dir string) {
				diag(t, dir, func(p map[string]any) {
					if p["name"] == "svc-012-b88676877-t4pgd" {
						delete(p, "deleted")
					}
				})
			}, "C13 "},
			"the replacement served no request in RJ": {func(t *testing.T, dir string) {
				r := v3RecoveryStartOf(t, base)
				series(t, dir, "http_requests_total", func(l map[string]any, vals []any) {
					if l["pod"] != "svc-012-b88676877-pltcd" {
						return
					}
					var hold any
					for _, pv := range vals {
						p := pv.([]any)
						if p[0].(float64) <= r-5 {
							hold = p[1]
						} else {
							p[1] = hold
						}
					}
				})
			}, "C15 "},
			"the replacement down in the recovery window": {func(t *testing.T, dir string) {
				r := v3RecoveryStartOf(t, base)
				series(t, dir, "up", func(l map[string]any, vals []any) {
					if l["pod"] != "svc-012-b88676877-pltcd" {
						return
					}
					for _, pv := range vals {
						if ts := pv.([]any)[0].(float64); ts > r+10 && ts < r+20 {
							pv.([]any)[1] = "0"
						}
					}
				})
			}, "C14 the replacement"},
		} {
			t.Run(name, func(t *testing.T) {
				in := stage(t, "lr-case-p29")
				c.edit(t, in.StageDir)
				v := Evaluate(in)
				if v.Established() || !strings.Contains(check(v, "Q01-RECOVERY").Detail, c.cond) {
					t.Fatalf("%s not named: %s", c.cond, check(v, "Q01-RECOVERY").Detail)
				}
			})
		}
	})
}

func v3RemovalOf(t *testing.T, in Input) float64 {
	t.Helper()
	var m manifestV3
	if err := readJSON(filepath.Join(in.StageDir, "run", "dataset", in.EpisodeID+".json"), &m); err != nil {
		t.Fatal(err)
	}
	var j journalV3
	if err := readJSON(filepath.Join(in.StageDir, "run", "journal", in.EpisodeID, in.ActuatorID+".json"), &j); err != nil {
		t.Fatal(err)
	}
	return math.Max(unix(m.Phases.Faults[0].ClearedAt), unix(j.RemovedAt))
}

func v3RecoveryStartOf(t *testing.T, in Input) float64 {
	t.Helper()
	var m manifestV3
	if err := readJSON(filepath.Join(in.StageDir, "run", "dataset", in.EpisodeID+".json"), &m); err != nil {
		t.Fatal(err)
	}
	return unix(m.Phases.Faults[0].Recovery.Start)
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestGenuineTokenScanControls measures the truth-token rule sets
// (testkit.RuleSets: R0 pre-narrowing, R1 c23f31eb, R2 shipped 940a3de8,
// R3 8301b2b6 frozen, R4v and R4 of docs/PHASE-H-FIX.md) on the genuine
// TEST-authority FACTORY_V2_EPISODE bundle, on the R3 review's control
// corpus and on the extended one:
//
//   - negative control at scale: every Brain-partition member (as the
//     exporter names it) scanned by every rule set; R3 and R4 must
//     flag none;
//   - the planted control corpus (testkit.Controls) built from the genuine
//     truth values and planted into genuine carriers (a decision record, a
//     log chunk holding request-id counters, a view excerpt holding
//     request-id counters and samples), once as recorded and once with a
//     hypothetical extra truth instant on the view's 15 s grid (the
//     genuine episode has none).
//
// Only counts and control ids are logged; the hits (evaluator truth) go to
// ODYS_PHASE_H_OUT/token-controls.json (mode 0600).
func TestGenuineTokenScanControls(t *testing.T) {
	dir, out := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_PHASE_H_OUT")
	if dir == "" || out == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE and ODYS_PHASE_H_OUT name the genuine bundle and a private output directory")
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("ODYS_PHASE_H_OUT must be a mode-0700 directory (%v)", err)
	}
	p := genuineParsed(t, dir)
	vals, instants := p.TruthValues()
	ws, we := p.Dataset.WindowStart, p.Dataset.WindowEnd
	tm := testkit.TruthModel{Values: vals, Instants: instants, WindowStart: ws, WindowEnd: we}
	report := map[string]any{}

	// 1. the whole Brain partition, member by member
	brain := filepath.Join(dir, "brain")
	type file struct {
		name string
		b    []byte
	}
	var files []file
	err := filepath.WalkDir(brain, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(brain, path)
		if rel == "SHA256SUMS" { // written by the bundle writer after the scan
			return nil
		}
		b, err := os.ReadFile(path)
		files = append(files, file{filepath.ToSlash(rel), b})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	partition := map[string]any{}
	for _, r := range tm.RuleSets() {
		flagged := map[string][]string{}
		for _, f := range files {
			if h := r.Hits(factoryeval.MemberOf(f.name), f.b); len(h) > 0 {
				flagged[f.name] = h
			}
		}
		t.Logf("partition (%d members): %-62s flags %d members", len(files), r.Name, len(flagged))
		partition[r.Name] = flagged
		if (strings.HasPrefix(r.Name, "R3") || strings.HasPrefix(r.Name, "R4")) && len(flagged) > 0 {
			t.Errorf("%s refuses the genuine episode: %d members", r.Name, len(flagged))
		}
	}
	report["partition"] = partition
	report["members"] = len(files)

	// 2. the planted corpus
	read := func(rel string) []byte {
		for _, f := range files {
			if f.name == rel {
				return f.b
			}
		}
		t.Fatalf("no member %s", rel)
		return nil
	}
	var decision, logs []byte
	for _, f := range files {
		if decision == nil && strings.HasPrefix(f.name, "odys/records/brain/") && strings.HasSuffix(f.name, "/decision.json") {
			decision = f.b
		}
		if logs == nil && factoryeval.MemberOf(f.name) == factoryeval.MemberLogs && bytes.Contains(f.b, []byte(`-f06"`)) {
			logs = f.b
		}
	}
	if decision == nil || logs == nil {
		t.Fatal("no decision record or no log chunk with a request-id counter")
	}
	view := read("odys/" + p.EpisodeID + ".brainview.json")
	excerpt := append([]byte{}, view[:1<<20]...)
	for _, needle := range []string{`-f06"`, `-e2"`, `"samples":[`, `"kubernetes":`} {
		if i := bytes.Index(view, []byte(needle)); i >= 0 {
			lo, hi := max(0, i-4096), min(len(view), i+65536)
			excerpt = append(append(excerpt, '\n'), view[lo:hi]...)
		} else {
			t.Fatalf("view has no %s", needle)
		}
	}
	tok := p.TruthTokens()
	family := ""
	for _, s := range tok.Short {
		if strings.HasPrefix(s, "F") {
			family = s
		}
	}
	if len(p.Truth.Faults) == 0 || p.Dataset.Phases == nil || len(p.Dataset.Phases.Faults) == 0 || family == "" {
		t.Fatal("the genuine records lack a fault, a phase or a family code")
	}
	ref := p.Truth.Faults[0].Target.ProviderRef
	cv := testkit.ControlValues{FaultID: p.Truth.Faults[0].FaultID, ProviderRef: ref, Service: ref[strings.LastIndex(ref, "/")+1:],
		Family: family, Catalogue: p.Dataset.CatalogueID, Injection: p.Dataset.Phases.Faults[0].AppliedAt, Restore: p.Dataset.Phases.Faults[0].ClearedAt,
		WindowStart: ws, Sample: ws.Add(3 * 15 * time.Second).Truncate(time.Millisecond).Format(time.RFC3339Nano)}
	for _, x := range instants {
		if d := x.Sub(ws); d > 0 && d%time.Second == 0 {
			cv.Scheduled = x // a deadline: a whole-second offset (residual P42)
			break
		}
	}
	car := testkit.Carriers{Record: decision, Logs: logs, View: excerpt}
	matrices := map[string]any{}
	for _, run := range []struct {
		name string
		tm   testkit.TruthModel
		cv   testkit.ControlValues
	}{
		{"genuine", tm, cv},
		{"genuine + hypothetical on-grid instant", func() testkit.TruthModel {
			x := tm
			x.Instants = append(append([]time.Time{}, tm.Instants...), ws.Add(20*15*time.Second))
			return x
		}(), func() testkit.ControlValues { x := cv; x.OnGrid = ws.Add(20 * 15 * time.Second); return x }()},
	} {
		rules := run.tm.RuleSets()
		controls := testkit.Controls(car, run.cv)
		var r3corpus []testkit.Control
		for _, c := range controls {
			if !c.R4 {
				r3corpus = append(r3corpus, c)
			}
		}
		for _, corpus := range []struct {
			name     string
			controls []testkit.Control
		}{{"R3 corpus", r3corpus}, {"extended corpus", controls}} {
			ms := testkit.Measure(rules, corpus.controls)
			for _, m := range ms {
				t.Logf("%-40s %-16s %-40s TP %2d FN %2d FP %2d TN %2d missed %v false %v", run.name, corpus.name, m.Rule, m.TP, m.FN, m.FP, m.TN, m.Missed, m.False)
			}
			for _, m := range ms[3:] {
				if m.FP != 0 {
					t.Errorf("%s, %s: %s flags negatives %v", run.name, corpus.name, m.Rule, m.False)
				}
			}
			matrices[run.name+" / "+corpus.name] = ms
		}
		for _, c := range controls {
			if len(rules[3].Hits(c.Member, c.Bytes)) > 0 && len(rules[5].Hits(c.Member, c.Bytes)) == 0 {
				t.Errorf("%s: %s: R3 hit, R4 not (superset broken)", run.name, c.ID)
			}
		}
	}
	report["matrices"] = matrices
	report["tokens"] = map[string]int{"long": len(tok.Long), "short": len(tok.Short), "grid": len(tok.Grid), "second": len(tok.Second), "numeric": len(tok.Numeric)}
	t.Logf("token set: %d long, %d short, %d grid, %d second, %d numeric", len(tok.Long), len(tok.Short), len(tok.Grid), len(tok.Second), len(tok.Numeric))
	b, _ := json.MarshalIndent(report, "", " ")
	if err := os.WriteFile(filepath.Join(out, "token-controls.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

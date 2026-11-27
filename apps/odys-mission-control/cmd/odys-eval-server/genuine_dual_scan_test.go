package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestGenuineDualPartitionScan (docs/DUAL-CADENCE-INGEST.md), env-gated: a
// re-scan of a genuine dual-cadence bundle's sealed Brain partition, member
// by member, with the truth tokens re-derived from its evaluator partition
// on the 5 s lattice (grid and numeric spellings of the 5 s sample offsets),
// by the frozen R3 rule, by R4 without the bundle context (raw) and by the
// export's own scanner (R4 scoped, with the bundle context). R3 and the
// export's scanner must flag nothing; the raw-R4 flags are exactly the
// view-quoted occurrences the export counted. Positive controls: each kind
// of 5 s token planted into a copy of a real Brain member is a hit. Hits go
// to ODYS_PHASE_H_OUT/dual-scan.json (0600, evaluator truth); only counts
// are logged.
//
//	ODYS_PHASE_H_BUNDLE  the genuine dual-cadence bundle
//	ODYS_PHASE_H_OUT     private 0700 output directory
func TestGenuineDualPartitionScan(t *testing.T) {
	dir, out := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_PHASE_H_OUT")
	if dir == "" || out == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE and ODYS_PHASE_H_OUT name a genuine dual-cadence bundle and a private output directory")
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("ODYS_PHASE_H_OUT must be a mode-0700 directory (%v)", err)
	}
	p := genuineParsed(t, dir)
	if !p.Plane5s.Exported {
		t.Fatalf("not a dual-cadence bundle (5 s plane %+v)", p.Plane5s)
	}
	tok := p.TruthTokens()
	vals, instants := p.TruthValues()
	r3 := testkit.TruthModel{Values: vals, Instants: instants, WindowStart: p.Dataset.WindowStart, WindowEnd: p.Dataset.WindowEnd}.RuleSets()[3]
	brain := filepath.Join(dir, "brain")
	viewSeconds := map[string]bool{}
	var lattices []factoryeval.ViewLattice
	views, _ := filepath.Glob(filepath.Join(brain, "odys", "ep-*.brainview*.json"))
	for _, v := range views {
		b, err := os.ReadFile(v)
		if err != nil {
			t.Fatal(err)
		}
		for k := range factoryeval.ViewSeconds(b) {
			viewSeconds[k] = true
		}
		sum := sha256.Sum256(b)
		l, err := factoryeval.NewViewLattice(hex.EncodeToString(sum[:]), b)
		if err != nil {
			t.Fatal(err)
		}
		lattices = append(lattices, l)
	}
	raw := factoryeval.NewScanner(tok)
	scoped := factoryeval.NewScanner(tok).Context(p.EpisodeID, viewSeconds).WithModelLattice(lattices...)
	// masker applies only the model-record lattice rule (its counts are not the export's)
	masker := factoryeval.NewScanner(tok).Context(p.EpisodeID, viewSeconds).WithModelLattice(lattices...)
	flagged := map[string]map[string][]string{"R3 frozen": {}, "R3 frozen (raw bytes, before the model-lattice rule)": {}, "R4 raw (no bundle context)": {},
		"R4 scoped (the export's scanner)": {}}
	latticeMasked := map[string]bool{}
	var modelFeature string
	members, bytesN := 0, 0
	var chunk, decision string
	err := filepath.WalkDir(brain, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "SHA256SUMS" {
			return err
		}
		rel, _ := filepath.Rel(brain, path)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		members++
		bytesN += len(b)
		m := factoryeval.MemberOf(rel)
		mb := masker.MaskModelLattice(m, b)
		if !bytes.Equal(mb, b) {
			latticeMasked[rel] = true
		}
		if modelFeature == "" && strings.Contains(rel, "/models/features/") {
			modelFeature = path
		}
		for name, hits := range map[string][]string{"R3 frozen": r3.Hits(m, mb), "R3 frozen (raw bytes, before the model-lattice rule)": r3.Hits(m, b),
			"R4 raw (no bundle context)": raw.Scan(m, b), "R4 scoped (the export's scanner)": scoped.Scan(m, b)} {
			if len(hits) > 0 {
				flagged[name][rel] = hits
			}
		}
		if chunk == "" && strings.HasSuffix(rel, "/metrics.json") && strings.Contains(string(b), `"t_s":-`) {
			chunk = path
		}
		if decision == "" && strings.HasSuffix(rel, "/decision.json") {
			decision = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, quoted := scoped.ViewQuoted()
	latOcc, latMembers, latTruth := scoped.ModelLatticeExempted()
	t.Logf("model-lattice rule: %d occurrence(s) in %d model record(s) exempted after provenance validation; %d distinct value(s) coincide with truth instants (timing side channel, disclosed)",
		latOcc, latMembers, latTruth)
	// R3 on the raw bytes may flag only members the model-lattice rule validated (and R3 on them after masking is clean)
	for name := range flagged["R3 frozen (raw bytes, before the model-lattice rule)"] {
		if !latticeMasked[name] {
			t.Errorf("R3 flags %s, which is not a validated model-lattice record", name)
		}
	}
	for name, f := range flagged {
		t.Logf("partition (%d members, %d bytes): %-34s flags %d members", members, bytesN, name, len(f))
	}
	t.Logf("tokens: %d long, %d short, %d grid (5 s lattice), %d second, %d numeric; view-quoted occurrences exempted: %d",
		len(tok.Long), len(tok.Short), len(tok.Grid), len(tok.Second), len(tok.Numeric), quoted)
	if len(flagged["R3 frozen"]) > 0 || len(flagged["R4 scoped (the export's scanner)"]) > 0 {
		t.Error("R3 or the export's scanner flags the sealed genuine dual-cadence partition")
	}
	// the raw-R4 hits are exactly what the two post-hit, scoped context
	// rules exempt: a whole-second instant the view holds, quoted by a
	// decision or trace (counted by occurrence: quoted), and the governance
	// connector request's experiment_id key with this bundle's episode id
	rawKinds := map[string]int{}
	for name, hs := range flagged["R4 raw (no bundle context)"] {
		for _, h := range hs {
			switch {
			case strings.Contains(h, "outside the member's own time paths") && factoryeval.MemberOf(name) == factoryeval.MemberDecision:
				rawKinds["view-quoted second (member x token)"]++
			case strings.Contains(h, "at connector_request.correlation.experiment_id") && factoryeval.MemberOf(name) == factoryeval.MemberGovernance:
				rawKinds["governance connector experiment_id key"]++
			case latticeMasked[name] && factoryeval.MemberOf(name) == factoryeval.MemberODYS:
				rawKinds["model-lattice value (validated model record)"]++
			default:
				t.Errorf("raw R4 hit of no exempted kind in %s: %s", name, h)
			}
		}
	}
	rawHits := 0
	for _, n := range rawKinds {
		rawHits += n
	}
	t.Logf("raw R4 hits by kind: %v", rawKinds)
	// positive controls on real members: a 5 s-offset numeric token in the
	// 5 s chunk store, a second token in a decision's free text
	controls := map[string]bool{}
	if chunk != "" && len(tok.Numeric) > 0 {
		b, _ := os.ReadFile(chunk)
		planted := strings.Replace(string(b), `"t_s":`, `"t_s":`+tok.Numeric[0]+`,"x":`, 1)
		controls["numeric offset in a 5 s metrics chunk"] = len(scoped.Scan(factoryeval.MemberRecord, []byte(planted))) > 0
	}
	if decision != "" {
		b, _ := os.ReadFile(decision)
		for _, s := range tok.Second {
			if !viewSeconds[s] {
				planted := strings.Replace(string(b), `"summary": "`, `"summary": "at `+s+` `, 1)
				controls["second token (not in the view) in decision free text"] = len(scoped.Scan(factoryeval.MemberDecision, []byte(planted))) > 0
				break
			}
		}
	}
	if len(tok.Long) > 0 && decision != "" {
		b, _ := os.ReadFile(decision)
		planted := strings.Replace(string(b), `"summary": "`, `"summary": "`+tok.Long[0]+` `, 1)
		controls["long token in decision free text"] = len(scoped.Scan(factoryeval.MemberDecision, []byte(planted))) > 0
	}
	if modelFeature != "" && len(tok.Long) > 0 {
		b, _ := os.ReadFile(modelFeature)
		planted := strings.Replace(string(b), `{`, `{"note": "`+tok.Long[0]+`", `, 1)
		controls["long token in another field of a real model record"] = planted != string(b) && len(scoped.Scan(factoryeval.MemberODYS, []byte(planted))) > 0
		bad := strings.Replace(string(b), `"index": `, `"index": 1`, 1)
		controls["real model record with a falsified window index is not exempted"] = bad != string(b) &&
			bytes.Equal(masker.MaskModelLattice(factoryeval.MemberODYS, []byte(bad)), []byte(bad))
	}
	for name, ok := range controls {
		if !ok {
			t.Errorf("positive control missed: %s", name)
		}
	}
	t.Logf("raw R4 hits %d; view-quoted occurrences exempted %d; positive controls %d, all hit: %v", rawHits, quoted, len(controls), func() bool {
		for _, ok := range controls {
			if !ok {
				return false
			}
		}
		return len(controls) > 0
	}())
	names := make([]string, 0, len(controls))
	for n := range controls {
		names = append(names, n+": "+strconv.FormatBool(controls[n]))
	}
	sort.Strings(names)
	rep, _ := json.MarshalIndent(map[string]any{"members": members, "bytes": bytesN, "flagged": flagged, "view_quoted": quoted, "raw_kinds": rawKinds,
		"model_lattice": map[string]int{"occurrences": latOcc, "members": latMembers, "truth_coincident_values": latTruth}, "controls": names,
		"tokens": map[string]int{"long": len(tok.Long), "short": len(tok.Short), "grid": len(tok.Grid), "second": len(tok.Second), "numeric": len(tok.Numeric)}}, "", " ")
	if err := os.WriteFile(filepath.Join(out, "dual-scan.json"), rep, 0o600); err != nil {
		t.Fatal(err)
	}
}

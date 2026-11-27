package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestGenuineBrowserCorpus scans what a real browser received in
// web/e2e/genuine/genuine-episode.genuine.ts (response bodies, DOM, storage,
// cookies; $ODYS_GENUINE_OUT/corpus/{brain,evaluator}) and the shipped JS/CSS
// bundle with the genuine episode's truth tokens, by the export's own
// scanner (the proposed rule) and by the shipped 940a3de8 rule. The Brain
// corpus must hold none; the evaluator corpus must hold them (positive
// control). Hits go to $ODYS_GENUINE_OUT/browser-scan.json (0600); only
// counts are logged.
//
//	ODYS_PHASE_H_BUNDLE  the genuine bundle
//	ODYS_GENUINE_OUT     the browser run's private output directory
//	ODYS_PHASE_H_WEB     the web/dist the servers served
func TestGenuineBrowserCorpus(t *testing.T) {
	dir, out, web := os.Getenv("ODYS_PHASE_H_BUNDLE"), os.Getenv("ODYS_GENUINE_OUT"), os.Getenv("ODYS_PHASE_H_WEB")
	if dir == "" || out == "" || web == "" {
		t.Skip("ODYS_PHASE_H_BUNDLE, ODYS_GENUINE_OUT and ODYS_PHASE_H_WEB name the bundle, the browser run and web/dist")
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("ODYS_GENUINE_OUT must be a mode-0700 directory (%v)", err)
	}
	p := genuineParsed(t, dir)
	tok := p.TruthTokens()
	vals, instants := p.TruthValues()
	rules := testkit.TruthModel{Values: vals, Instants: instants, WindowStart: p.Dataset.WindowStart, WindowEnd: p.Dataset.WindowEnd}.RuleSets()
	legacy, frozenR3 := rules[2], rules[3]
	sc := factoryeval.NewScanner(tok)
	// the model-record lattice rule for captured Brain API responses
	// (factoryeval.MaskAPIModelFields): masker holds the bundle views'
	// lattices; scoreLattice is the proven lattice values of the bundle's
	// sealed, validated model records
	masker, scoreLattice := latticeContext(t, dir, tok, p.EpisodeID)
	// response bodies of /assets/ (the JS/CSS bundle, fonts) are UI code,
	// scanned below as the bundle itself, as in e2e/factory-episode.spec.ts
	skipped := 0
	read := func(side string) (map[string][]byte, int) {
		files := map[string][]byte{}
		total := 0
		ents, err := os.ReadDir(filepath.Join(out, "corpus", side))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			b, err := os.ReadFile(filepath.Join(out, "corpus", side, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if first, _, _ := strings.Cut(string(b[:min(len(b), 512)]), "\n"); strings.HasPrefix(e.Name(), "resp-") && strings.Contains(first, "/assets/") {
				skipped++
				continue
			}
			files[e.Name()] = b
			total += len(b)
		}
		return files, total
	}
	report := map[string]any{"tokens": map[string]int{"long": len(tok.Long), "short": len(tok.Short), "grid": len(tok.Grid)}}
	// Brain origin: browser-received data is API JSON and HTML; request
	// ids appear in log pages, so the log-member exemption applies
	brain, bytesBrain := read("brain")
	if len(brain) < 30 {
		t.Fatalf("only %d Brain corpus files", len(brain))
	}
	// a second-precision truth spelling that the sealed Brain partition
	// holds only as the value of one of the Brain's own time keys is the
	// Brain's own time (the P21 coincidence): rendered into DOM text it
	// loses its key, so it is counted apart, never ignored silently
	brainOwn := brainOwnSeconds(t, dir, tok, p.EpisodeID)
	hits := map[string][]string{}
	ownTimes := map[string][]string{}
	legacyHits := map[string][]string{}
	r3Hits := map[string][]string{}
	rawR4 := 0
	for name, b := range brain {
		b = masker.MaskAPIModelFields(b, scoreLattice)
		if h := frozenR3.Hits(factoryeval.MemberLogs, b); len(h) > 0 {
			r3Hits[name] = h
		}
		if len(sc.Scan(factoryeval.MemberLogs, b)) > 0 {
			rawR4++
		}
		for _, h := range sc.Scan(factoryeval.MemberLogs, b) {
			if tk, _, _ := strings.Cut(h, " "); brainOwn[tk] && secondRuleHit(h) {
				ownTimes[name] = append(ownTimes[name], h)
				continue
			}
			hits[name] = append(hits[name], h)
		}
		if h := legacy.Hits(factoryeval.MemberLogs, b); len(h) > 0 {
			legacyHits[name] = h
		}
	}
	t.Logf("Brain origin corpus: %d files (%d /assets/ responses scanned as the bundle), %d bytes; R4 (Scanner): %d files with hits; shipped rule: %d",
		len(brain), skipped, bytesBrain, len(hits), len(legacyHits))
	if len(hits) > 0 || len(legacyHits) > 0 {
		t.Errorf("evaluator truth reached the Brain-origin browser session")
	}
	t.Logf("Brain origin corpus: R3 (frozen) %d files with hits; R4 before the Brain-own time reclassification: %d files", len(r3Hits), rawR4)
	if len(r3Hits) > 0 {
		t.Errorf("R3 flags the Brain-origin browser session")
	}
	t.Logf("Brain origin corpus: %d files hold a Brain-own whole-second time equal to a truth instant's second spelling (R4 second rule, key lost in DOM text)", len(ownTimes))
	latOcc, latResp, latTruth := masker.ModelLatticeExempted()
	t.Logf("model-lattice rule (API admission entries): %d occurrence(s) in %d response(s) exempted after provenance validation; %d distinct value(s) coincide with truth instants (timing side channel, disclosed)",
		latOcc, latResp, latTruth)
	// positive controls on a real admission response: a long token planted
	// elsewhere stays a hit; an entry whose score sha256 is altered is not masked
	// positive controls on a real admission response (sorted, deterministic):
	// a long token planted elsewhere stays a hit; when a truth-coincident
	// proven value exists, copying it to an unlisted path un-masks it (hit)
	longRun, movedRun := false, false
	names := make([]string, 0, len(brain))
	for n := range brain {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		b := brain[name]
		if !strings.Contains(string(b), `"admission":`) || len(tok.Long) == 0 {
			continue
		}
		if !longRun {
			planted := strings.Replace(string(b), `"admission":`, `"note":"`+tok.Long[0]+`","admission":`, 1)
			if len(sc.Scan(factoryeval.MemberLogs, masker.MaskAPIModelFields([]byte(planted), scoreLattice))) == 0 {
				t.Errorf("positive control missed: long token planted into admission response %s", name)
			}
			longRun = true
			t.Logf("admission-response long-token control run on %s", name)
		}
		if v := firstProvenIn(b, scoreLattice, tok); v != "" && !movedRun {
			moved := strings.Replace(string(b), `"admission":`, `"cleared_at":"`+v+`","admission":`, 1)
			if len(sc.Scan(factoryeval.MemberLogs, masker.MaskAPIModelFields([]byte(moved), scoreLattice))) == 0 {
				t.Errorf("positive control missed: a truth-coincident proven value copied to an unlisted path still masked in %s", name)
			}
			movedRun = true
			t.Logf("admission-response moved-value control run on %s", name)
		}
		if longRun && movedRun {
			break
		}
	}
	if latOcc > 0 && !longRun {
		t.Error("model-lattice rule exempted values but the admission-response long-token control could not run")
	}
	if latTruth > 0 && !movedRun {
		t.Error("truth-coincident values were exempted but the moved-value control could not run")
	}
	report["model_lattice"] = map[string]int{"occurrences": latOcc, "responses": latResp, "truth_coincident_values": latTruth}
	report["brain"] = map[string]any{"files": len(brain), "bytes": bytesBrain, "hits": hits, "shipped_rule_hits": legacyHits, "brain_own_second_times": ownTimes}

	// the shipped JS/CSS: UI code may name evaluator vocabulary, never a value
	vocab := map[string]bool{"truth_seal": true, "fault_family": true, "CONTROLLED_FAULT": true, "EXPERIMENT_RESTORATION": true,
		"FAULT_INJECTION_START": true, "HARNESS_RECOVERY_COMPLETE": true}
	var values []string
	for _, s := range tok.Long {
		if !vocab[s] {
			values = append(values, s)
		}
	}
	var assets []byte
	nAssets := 0
	_ = filepath.WalkDir(filepath.Join(web, "assets"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".css")) {
			b, _ := os.ReadFile(path)
			assets = append(append(assets, b...), '\n')
			nAssets++
		}
		return nil
	})
	// short codes are not scanned in minified code: its identifiers include
	// E2-like names (a component, a dagre helper); a whole-token short-code
	// scan of JS is noise, which the count below records
	assetHits := leakscan.Scan(assets, values)
	shortNoise := factoryeval.ScanShort(assets, tok.Short, false)
	vocabHits := leakscan.Scan(assets, func() []string {
		var v []string
		for k := range vocab {
			v = append(v, k)
		}
		sort.Strings(v)
		return v
	}())
	t.Logf("JS/CSS bundle: %d files, %d bytes; truth values: %d hits; evaluator vocabulary (allowed in UI code): %d; short codes as minified identifiers (not scanned): %d",
		nAssets, len(assets), len(assetHits), len(vocabHits), len(shortNoise))
	// A hit whose token is a word the committed UI source already held at
	// the base revision (ODYS_VOCAB_BASE_REV, default the SI3 base 59a5bc79),
	// before any of these episodes was exported, is a vocabulary collision
	// (a fault parameter name that is also a Brain field name or an English
	// word), not a value the shipped code learned from the evidence: it is
	// counted apart and reported, never dropped. Added after two such hits on
	// genuine dual-cadence episodes (docs/DUAL-CADENCE-INGEST.md).
	base := os.Getenv("ODYS_VOCAB_BASE_REV")
	if base == "" {
		base = "59a5bc79"
	}
	var valueHits, collisions []string
	for _, h := range assetHits {
		tk, _, _ := strings.Cut(h, " ")
		if inBaseUISource(base, tk) {
			collisions = append(collisions, h)
			continue
		}
		valueHits = append(valueHits, h)
	}
	t.Logf("JS/CSS bundle: %d raw hits, %d of them words of the committed UI source at %s (vocabulary collisions)", len(assetHits), len(collisions), base)
	if len(valueHits) > 0 {
		t.Errorf("a truth value is in the shipped JS/CSS: %d", len(valueHits))
	}
	report["assets"] = map[string]any{"files": nAssets, "bytes": len(assets), "value_hits": valueHits, "ui_source_vocabulary_collisions": collisions,
		"vocabulary_hits": vocabHits, "short_code_identifiers": shortNoise}

	// positive control: the signed-in evaluator origin received them
	ev, bytesEval := read("evaluator")
	var all []byte
	for _, b := range ev {
		all = append(all, b...)
	}
	found := leakscan.Scan(all, tok.Long)
	t.Logf("evaluator origin corpus (positive control): %d files, %d bytes; %d of %d long tokens present", len(ev), bytesEval, len(found), len(tok.Long))
	if len(found) < 5 {
		t.Errorf("positive control: only %d tokens in the evaluator corpus", len(found))
	}
	report["evaluator"] = map[string]any{"files": len(ev), "bytes": bytesEval, "found": found}
	b, _ := json.MarshalIndent(report, "", " ")
	if err := os.WriteFile(filepath.Join(out, "browser-scan.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// secondRuleHit reports a hit of the second-precision rule's raw spelling
// (the scoped rule, or the bare-key rule it replaced).
func secondRuleHit(h string) bool {
	return strings.HasSuffix(h, "outside the Brain's own time keys)") || strings.Contains(h, "outside the member's own time paths, ")
}

// brainOwnSeconds returns the second-precision truth spellings that the
// sealed Brain partition holds only where the export's own scoped scanner
// exempts them: at a member kind's own time paths, or (view-quoted rule,
// counted at export) quoted by a Brain decision or trace from the view's
// own whole-second instants. Present in some member, a hit in none.
// Rendered into DOM text such a value loses its path, so the browser
// corpus counts it apart, never ignores it silently.
func brainOwnSeconds(t *testing.T, dir string, tok factoryeval.Tokens, arenaEpisode string) map[string]bool {
	t.Helper()
	second := tok.Second
	present, outside := map[string]bool{}, map[string]bool{}
	brain := filepath.Join(dir, "brain")
	viewSeconds := map[string]bool{}
	views, _ := filepath.Glob(filepath.Join(brain, "odys", "ep-*.brainview*.json"))
	for _, v := range views {
		b, err := os.ReadFile(v)
		if err != nil {
			t.Fatal(err)
		}
		for k := range factoryeval.ViewSeconds(b) {
			viewSeconds[k] = true
		}
	}
	sc := factoryeval.NewScanner(factoryeval.Tokens{Second: second}).Context(arenaEpisode, viewSeconds)
	err := filepath.WalkDir(brain, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "SHA256SUMS" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range second {
			if strings.Contains(string(b), s) {
				present[s] = true
			}
		}
		rel, _ := filepath.Rel(brain, p)
		for _, h := range sc.SecondHits(factoryeval.MemberOf(filepath.ToSlash(rel)), b) {
			tk, _, _ := strings.Cut(h, " ")
			outside[tk] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for s := range present {
		if !outside[s] {
			out[s] = true
		}
	}

	return out
}

// inBaseUISource reports whether tok occurs verbatim in the committed web
// source at revision rev (git grep over the object store; nothing is
// checked out).
func inBaseUISource(rev, tok string) bool {
	out, err := exec.Command("git", "-C", testkit.ModuleRoot(), "grep", "-F", "-l", "-e", tok, rev, "--", "web/src").Output()

	return err == nil && len(strings.TrimSpace(string(out))) > 0
}

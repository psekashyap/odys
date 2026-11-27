package datasetsplit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// lookup walks a decoded JSON object along path; ok is false when any step
// is absent or the leaf is not a non-empty string.
func lookup(doc any, path []string) (string, bool) {
	cur := doc
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		if cur, ok = m[k]; !ok {
			return "", false
		}
	}
	s, ok := cur.(string)

	return s, ok && s != ""
}

// FieldPaths names where a source keeps the episode and its world.
type FieldPaths struct {
	// Kind, when non-empty, selects only lines whose top-level "kind"
	// equals it (ledger entries); other lines are skipped.
	Kind    string
	Episode []string
	World   []string
}

// LedgerSlotPaths reads the production ledger's SLOT_SELECTED entries. At
// IC1 the SelectedRecord (productionrun/state.go) carries episode_id but NOT
// world_bundle_sha256, so a ledger read refuses until A1 adds the field
// (docs/day9/a4/INTERFACE.md §E7); it is never defaulted.
var LedgerSlotPaths = FieldPaths{Kind: "SLOT_SELECTED", Episode: []string{"record", "episode_id"}, World: []string{"record", GroupKey}}

// EligibilityPaths reads one c4 training-eligibility record (v1 or v2).
var EligibilityPaths = FieldPaths{Episode: []string{"identities", "episode_id"}, World: []string{"identities", GroupKey}}

// ReadJSONL reads one record per selected JSON line. A selected line
// without an episode id or a world key refuses the whole read: a missing
// group key is never defaulted and never silently dropped.
func ReadJSONL(r io.Reader, source string, p FieldPaths) ([]Record, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var out []Record
	line := 0
	for sc.Scan() {
		line++
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("%w: %s:%d: %v", ErrRefused, source, line, err)
		}
		if p.Kind != "" {
			if k, _ := lookup(doc, []string{"kind"}); k != p.Kind {
				continue
			}
		}
		rec, err := recordFrom(doc, p, fmt.Sprintf("%s:%d", source, line))
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	return out, nil
}

// ReadEligibility reads one eligibility record. Only an ELIGIBLE episode
// verdict is a corpus member; any other verdict is returned as skip=true
// (with the reason) so the caller can count it, never as a record.
func ReadEligibility(raw []byte, source string) (rec Record, skip string, err error) {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Record{}, "", fmt.Errorf("%w: %s: %v", ErrRefused, source, err)
	}
	kind, _ := lookup(doc, []string{"kind"})
	verdict, _ := lookup(doc, []string{"training_eligibility"})
	schema, _ := lookup(doc, []string{"schema"})
	if !strings.HasPrefix(schema, "day8-c4.training-eligibility.") {
		return Record{}, "", fmt.Errorf("%w: %s: schema %q", ErrRefused, source, schema)
	}
	if kind != "episode" || verdict != "ELIGIBLE" {
		return Record{}, fmt.Sprintf("%s: kind %q verdict %q", source, kind, verdict), nil
	}
	rec, err = recordFrom(doc, EligibilityPaths, source)

	return rec, "", err
}

func recordFrom(doc any, p FieldPaths, source string) (Record, error) {
	e, ok := lookup(doc, p.Episode)
	if !ok {
		return Record{}, fmt.Errorf("%w: %s: no episode id at %s", ErrRefused, source, strings.Join(p.Episode, "."))
	}
	w, ok := lookup(doc, p.World)
	if !ok {
		return Record{}, fmt.Errorf("%w: %s: episode %s has no %s at %s (never defaulted)", ErrRefused, source, e, GroupKey, strings.Join(p.World, "."))
	}

	return Record{EpisodeID: e, WorldBundleSHA256: w, Source: source}, nil
}

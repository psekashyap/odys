package episodestore

// R2 review probes RV-P1 / RV-P1b, kept as tests (R2-2): the record
// parser must refuse every record whose four authorization fields
// encoding/json (the dataset record's own decoder) would read differently,
// and serve the view only for a record both read the same way.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/dataset"
)

type r2Fields struct {
	EpisodeID string `json:"episode_id"`
	Archive   string `json:"archive_sha256"`
	Status    string `json:"brainview_5s_status"`
	SHA       string `json:"brainview_5s_sha256"`
}

// RV-P1, the reviewer's table plus JSON-escaped and other non-ASCII variants.
func TestR2ReviewRecordParserConfusion(t *testing.T) {
	root, auth, view, _ := r2DualArchive(t)
	ep, arc, sha := auth.EpisodeID, auth.ArchiveSHA256, auth.BrainView5sSHA256
	head := `{"episode_id":"` + ep + `","archive_sha256":"` + arc + `"`
	ok := head + `,"brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`
	cases := map[string]struct {
		raw   string
		serve bool
	}{
		"base":                      {ok, true},
		"escaped key alone":         {head + `,"brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, true},
		"escaped value":             {head + `,"brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, true},
		"trailing newline":          {ok + "\n", true},
		"exact duplicate":           {head + `,"brainview_5s_status":"WITHHELD","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, false},
		"escaped key duplicate":     {head + `,"brainview_5s_status":"WITHHELD","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, false},
		"status number":             {head + `,"brainview_5s_status":1,"brainview_5s_sha256":"` + sha + `"}`, false},
		"status null":               {head + `,"brainview_5s_status":null,"brainview_5s_sha256":"` + sha + `"}`, false},
		"episode null":              {`{"episode_id":null,"archive_sha256":"` + arc + `","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, false},
		"trailing garbage":          {ok + ` x`, false},
		"bom":                       {"\ufeff" + ok, false},
		"nested only":               {`{"x":` + ok + `}`, false},
		"upper case key dup":        {head + `,"brainview_5s_status":"WITHHELD","BRAINVIEW_5S_STATUS":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, false},
		"long-s key (U+017F) after": {head + `,"brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `","brainview_5ſ_status":"WITHHELD","brainview_5ſ_sha256":""}`, false},
		"long-s escaped after":      {head + `,"brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `","brainview_5ſ_status":"WITHHELD"}`, false},
		"long-s episode id dup":     {ok[:len(ok)-1] + `,"epiſode_id":"ep-other"}`, false},
		"long-s key alone":          {head + `,"brainview_5ſ_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `"}`, false},
		"other non-ASCII key":       {ok[:len(ok)-1] + `,"é":1}`, false},
		"duplicate archive digest":  {`{"episode_id":"` + ep + `","archive_sha256":"` + arc + `","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + sha + `","archive_sha256":"` + arc + `"}`, false},
	}
	for name, c := range cases {
		a, perr := brainexport.Plane5sAuthorizationOf([]byte(c.raw))
		served := false
		if perr == nil {
			e, err := brainexport.ReadBrainView5s(root, a)
			served = err == nil && string(e.Raw) == string(view)
		}
		if served != c.serve {
			t.Errorf("RV-P1 %s: served=%v, want %v (parse err %v, status %q)", name, served, c.serve, perr, a.Status)
		}
		// No differential: whenever the parser accepts, encoding/json reads
		// the same four values.
		if perr == nil {
			var m r2Fields
			if err := json.Unmarshal([]byte(c.raw), &m); err == nil &&
				(m.EpisodeID != a.EpisodeID || m.Archive != a.ArchiveSHA256 || m.Status != a.Status || m.SHA != a.BrainView5sSHA256) {
				t.Errorf("RV-P1 %s: the parser reads %+v, encoding/json %+v", name, a, m)
			}
		}
		if perr != nil && !errors.Is(perr, brainexport.ErrNotAuthorized) {
			t.Errorf("RV-P1 %s: refusal class %v", name, perr)
		}
	}
}

// RV-P1b: the strict dataset decoder and the 5 s authorization never
// disagree on a record both accept; the long-s record is refused by the
// authorization and so by dataset.ReadBrainView5sForRecord.
func TestR2ReviewLongSDatasetDifferential(t *testing.T) {
	root, auth, _, _ := r2DualArchive(t)
	raw := `{"episode_id":"` + auth.EpisodeID + `","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` + auth.BrainView5sSHA256 +
		`","brainview_5ſ_status":"WITHHELD","brainview_5ſ_sha256":""}`
	if _, err := brainexport.Plane5sAuthorizationOf([]byte(raw)); !errors.Is(err, brainexport.ErrNotAuthorized) {
		t.Fatalf("the long-s record was accepted: %v", err)
	}
	var dm dataset.Manifest
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&dm); err != nil || dm.BrainView5sStatus != "WITHHELD" {
		t.Fatalf("premise: the strict decoder reads status %q (%v)", dm.BrainView5sStatus, err)
	}
	p := filepath.Join(t.TempDir(), auth.EpisodeID+".json")
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if e, err := dataset.ReadBrainView5sForRecord(root, p); err == nil || e.Raw != nil {
		t.Fatal("dataset.ReadBrainView5sForRecord served the long-s record")
	}
}

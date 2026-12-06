package episodestore

// R2 M2: every 5 s read path that returns the view checks the authorized
// dataset-record identity first (brainview_5s_status ARCHIVED and
// brainview_5s_sha256 equal to the member's digest, the record's episode and
// archive) and fails closed on any mismatch. The only reader without a record
// is the authorization itself, which runs before the record exists; its
// callers are pinned here.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/brainview"
)

func r2DualArchive(t *testing.T) (root string, auth brainexport.Plane5sAuthorization, view []byte, ev *EvaluatorArchive) {
	t.Helper()
	s, root := newStore(t, nil)
	in := dcDualFixture(t)
	mustFinalize(t, s, in)
	ev, err := s.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	view, _ = brainview.MarshalBrain5s(*in.BrainView5s)

	return root, brainexport.Plane5sAuthorization{EpisodeID: dcEpisodeID, ArchiveSHA256: ev.ArchiveSHA256(),
		Status: string(brainview.Plane5sArchived), BrainView5sSHA256: sumHex(view)}, view, ev
}

func TestR2BrainExportServesOnlyAnAuthorizedView(t *testing.T) {
	root, auth, view, ev := r2DualArchive(t)
	e, err := brainexport.ReadBrainView5s(root, auth)
	if err != nil || string(e.Raw) != string(view) {
		t.Fatalf("the authorized view: %v", err)
	}
	// The probe-P3 case: the same archive, a record that WITHHELD the view
	// (the admission names no digest), is refused and returns nothing.
	if !strings.Contains(string(view), `"r0"`) {
		t.Fatal("fixture changed: the withheld stand-in token is gone")
	}
	factory15 := ev.Manifest()
	var factoryDigest string
	for _, en := range factory15.Entries {
		if en.Path == EntryBrainView {
			factoryDigest = en.SHA256
		}
	}
	other := strings.Repeat("e", 64)
	for name, a := range map[string]brainexport.Plane5sAuthorization{
		"withheld":              {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: string(brainview.Plane5sWithheld)},
		"withheld with digest":  {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: string(brainview.Plane5sWithheld), BrainView5sSHA256: auth.BrainView5sSHA256},
		"no status":             {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, BrainView5sSHA256: auth.BrainView5sSHA256},
		"READ_TIMEOUT":          {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: string(brainview.Plane5sReadTimeout), BrainView5sSHA256: auth.BrainView5sSHA256},
		"archived, no digest":   {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: auth.Status},
		"another digest":        {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: auth.Status, BrainView5sSHA256: other},
		"the 15 s view digest":  {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: auth.Status, BrainView5sSHA256: factoryDigest},
		"another archive":       {EpisodeID: auth.EpisodeID, ArchiveSHA256: other, Status: auth.Status, BrainView5sSHA256: auth.BrainView5sSHA256},
		"no archive digest":     {EpisodeID: auth.EpisodeID, Status: auth.Status, BrainView5sSHA256: auth.BrainView5sSHA256},
		"upper-case digest":     {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: auth.Status, BrainView5sSHA256: strings.ToUpper(auth.BrainView5sSHA256)},
		"archived (lower case)": {EpisodeID: auth.EpisodeID, ArchiveSHA256: auth.ArchiveSHA256, Status: "archived", BrainView5sSHA256: auth.BrainView5sSHA256},
	} {
		e, err := brainexport.ReadBrainView5s(root, a)
		if !errors.Is(err, brainexport.ErrNotAuthorized) || e.Raw != nil {
			t.Fatalf("%s: err %v, %d bytes returned", name, err, len(e.Raw))
		}
	}
	// Another episode's record cannot reach this archive.
	wrong := auth
	wrong.EpisodeID = "ep-0123456789abcdef0124"
	if e, err := brainexport.ReadBrainView5s(root, wrong); err == nil || e.Raw != nil {
		t.Fatal("a record of another episode served this archive's view")
	}
}

func TestR2BrainExportReadsTheAuthorizationFromTheSealedRecord(t *testing.T) {
	root, auth, view, _ := r2DualArchive(t)
	dir := t.TempDir()
	put := func(sub, name string, b []byte) string {
		d := filepath.Join(dir, sub)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(d, name)
		if b != nil {
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		return p
	}
	good, _ := json.Marshal(map[string]any{"schema_version": "x", "episode_id": auth.EpisodeID, "archive_sha256": auth.ArchiveSHA256,
		"brainview_5s_status": auth.Status, "brainview_5s_sha256": auth.BrainView5sSHA256, "decision": map[string]any{"status": "TRAINABLE"}})
	// The record bytes through brainexport's own reading (the record-file
	// reader with the strict dataset decoder is dataset.ReadBrainView5sForRecord,
	// tested with real admitted records in the gate package).
	viaParser := func(p string) (brainexport.Export, error) {
		raw, err := os.ReadFile(p)
		if err != nil {
			return brainexport.Export{}, fmt.Errorf("%w: %v", brainexport.ErrNotAuthorized, err)
		}
		a, err := brainexport.Plane5sAuthorizationOf(raw)
		if err != nil {
			return brainexport.Export{}, err
		}
		return brainexport.ReadBrainView5s(root, a)
	}
	e, err := viaParser(put("ok", auth.EpisodeID+".json", good))
	if err != nil || string(e.Raw) != string(view) {
		t.Fatalf("the sealed record's authorization: %v", err)
	}
	withheld, _ := json.Marshal(map[string]any{"episode_id": auth.EpisodeID, "archive_sha256": auth.ArchiveSHA256, "brainview_5s_status": "WITHHELD"})
	dup := []byte(`{"episode_id":"` + auth.EpisodeID + `","archive_sha256":"` + auth.ArchiveSHA256 +
		`","brainview_5s_status":"WITHHELD","brainview_5s_sha256":"","brainview_5s_status":"ARCHIVED","brainview_5s_sha256":"` +
		auth.BrainView5sSHA256 + `"}`)
	caseDup := []byte(`{"episode_id":"` + auth.EpisodeID + `","archive_sha256":"` + auth.ArchiveSHA256 +
		`","brainview_5s_status":"WITHHELD","BRAINVIEW_5S_STATUS":"ARCHIVED","brainview_5s_sha256":"` + auth.BrainView5sSHA256 + `"}`)
	caseOnly := []byte(`{"episode_id":"` + auth.EpisodeID + `","archive_sha256":"` + auth.ArchiveSHA256 +
		`","Brainview_5s_Status":"ARCHIVED","brainview_5s_sha256":"` + auth.BrainView5sSHA256 + `"}`)
	notString := []byte(`{"episode_id":"` + auth.EpisodeID + `","archive_sha256":"` + auth.ArchiveSHA256 +
		`","brainview_5s_status":["ARCHIVED"],"brainview_5s_sha256":"` + auth.BrainView5sSHA256 + `"}`)
	for name, p := range map[string]string{
		"case-folded duplicate": put("c", auth.EpisodeID+".json", caseDup),
		"case variant only":     put("v", auth.EpisodeID+".json", caseOnly),
		"status not a string":   put("s", auth.EpisodeID+".json", notString),
		"withheld":              put("w", auth.EpisodeID+".json", withheld),
		"duplicate keys":        put("d", auth.EpisodeID+".json", dup),
		"not an object":         put("a", auth.EpisodeID+".json", []byte(`[`+string(good)+`]`)),
		"trailing data":         put("t", auth.EpisodeID+".json", append(append([]byte(nil), good...), []byte(`{}`)...)),
		"empty":                 put("e", auth.EpisodeID+".json", []byte{}),
		"missing":               put("none", auth.EpisodeID+".json", nil),
	} {
		e, err := viaParser(p)
		if !errors.Is(err, brainexport.ErrNotAuthorized) || e.Raw != nil {
			t.Fatalf("%s: err %v, %d bytes", name, err, len(e.Raw))
		}
	}
}

func TestR2EvaluatorRecordReaderFailsClosed(t *testing.T) {
	_, auth, view, ev := r2DualArchive(t)
	b, err := ev.AuthorizedBrainView5sJSON(auth.Status, auth.ArchiveSHA256, auth.BrainView5sSHA256)
	if err != nil || string(b) != string(view) {
		t.Fatalf("authorized: %v", err)
	}
	for name, c := range map[string][3]string{
		"withheld":        {string(brainview.Plane5sWithheld), auth.ArchiveSHA256, ""},
		"another digest":  {auth.Status, auth.ArchiveSHA256, strings.Repeat("e", 64)},
		"another archive": {auth.Status, strings.Repeat("e", 64), auth.BrainView5sSHA256},
		"no status":       {"", auth.ArchiveSHA256, auth.BrainView5sSHA256},
	} {
		if b, err := ev.AuthorizedBrainView5sJSON(c[0], c[1], c[2]); !errors.Is(err, ErrBrainView5sNotAuthorized) || b != nil {
			t.Fatalf("%s: err %v, %d bytes", name, err, len(b))
		}
	}
	// A 72427b7 archive has nothing to authorize.
	s, _ := newStore(t, nil)
	mustFinalize(t, s, fixture(t, dcEpisodeID))
	lev, err := s.OpenEvaluator(dcEpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := lev.AuthorizedBrainView5sJSON(auth.Status, lev.ArchiveSHA256(), auth.BrainView5sSHA256); err == nil || b != nil {
		t.Fatal("a 72427b7 archive yielded an authorized 5 s view")
	}
}

// The Brain-safe Factory reader has no 5 s accessor at all.
func TestR2OpenBrainExposesNo5sView(t *testing.T) {
	ty := reflect.TypeOf(&BrainArchive{})
	for i := 0; i < ty.NumMethod(); i++ {
		if n := ty.Method(i).Name; strings.Contains(n, "5s") || strings.Contains(n, "5S") {
			t.Fatalf("BrainArchive exposes %s", n)
		}
	}
}

package envelope

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoLiveState pins that no Go source in the module can name a LIVE
// state value: LIVE is reserved until a verified live producer exists.
func TestNoLiveState(t *testing.T) {
	for _, s := range States {
		if s == "LIVE" {
			t.Fatal("LIVE must not be a v1 state")
		}
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	live := regexp.MustCompile(`"LIVE"`)
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "web" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if live.Match(b) {
			t.Errorf("%s names a LIVE state", p)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOKRejectsValueFreeStates(t *testing.T) {
	for _, s := range []State{StateUnavailable, StateNotImplemented, StateLiveNotVerified} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("OK(%s) did not panic", s)
				}
			}()
			OK(s, Source{}, 1)
		}()
	}
}

func TestValueFreeEnvelopesCarryNoData(t *testing.T) {
	for _, e := range []Envelope{Unavailable("X"), NotImplemented("odys.x.v1"), LiveNotVerified("Y")} {
		if e.Data != nil {
			t.Errorf("%s envelope carries data", e.State)
		}
		if e.Source.Kind != SourceNone {
			t.Errorf("%s envelope claims a source", e.State)
		}
	}
}

func TestOversizedAnswerIsResourceLimit(t *testing.T) {
	old := MaxResponseBytes
	MaxResponseBytes = 1 << 10
	defer func() { MaxResponseBytes = old }()
	rec := httptest.NewRecorder()
	Write(rec, http.StatusOK, OK(StateSynthetic, Source{Kind: "SYNTHETIC_FIXTURE"}, strings.Repeat("x", 4<<10)))
	var e Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.State != StateUnavailable || e.ReasonCode != ReasonResourceLimit || e.Data != nil || rec.Body.Len() > 1<<10 {
		t.Fatalf("oversized answer: %s", rec.Body)
	}
}

package brainexport_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/brainexport/brainexporttest"
)

const ep = "ep-0123456789abcdef0123"

var t0 = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

func fixture(t *testing.T, class string) (string, []byte) {
	t.Helper()
	brain, err := brainexporttest.View(t0, 720*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	truth := []byte(`{"episode_mode":"CONTROLLED_FAULT","fault_family":"LATENCY_DEGRADATION"}`)
	if err := brainexporttest.Write(root, ep, brain, map[string][]byte{"evaluator/truth.json": truth, "observation/logs.json": []byte(`[]`)}, class); err != nil {
		t.Fatal(err)
	}

	return root, brain
}

func TestReadsOnlyTheBrainMember(t *testing.T) {
	root, brain := fixture(t, "")
	e, err := brainexport.ReadBrainView(root, ep)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(e.Raw, brain) || bytes.Contains(e.Raw, []byte("CONTROLLED_FAULT")) {
		t.Fatal("export is not exactly the brain member")
	}
	s, err := brainexport.StructureOf(e.Raw)
	if err != nil || s.WindowSeconds != 720 || !s.CoverageMatchesWindow || len(s.SampleStepsSeconds) != 1 || s.SampleStepsSeconds[0] != 15 {
		t.Fatalf("structure %+v %v", s, err)
	}
}

func TestRefusesNonFinalizedOrTamperedArchives(t *testing.T) {
	root, _ := fixture(t, "EVALUATOR")
	if _, err := brainexport.ReadBrainView(root, ep); !errors.Is(err, brainexport.ErrArchive) {
		t.Fatalf("brain member classed EVALUATOR accepted: %v", err)
	}
	root, _ = fixture(t, "")
	arch := filepath.Join(root, "episodes", ep, "archive.tar.zst")
	raw, _ := os.ReadFile(arch)
	_ = os.Chmod(arch, 0o600)
	raw[len(raw)/2] ^= 1
	_ = os.WriteFile(arch, raw, 0o600)
	if _, err := brainexport.ReadBrainView(root, ep); !errors.Is(err, brainexport.ErrArchive) {
		t.Fatalf("tampered archive accepted: %v", err)
	}
	root, _ = fixture(t, "")
	_ = os.WriteFile(filepath.Join(root, "episodes", ep, "FINALIZING"), nil, 0o600)
	if _, err := brainexport.ReadBrainView(root, ep); !errors.Is(err, brainexport.ErrArchive) {
		t.Fatal("finalizing archive accepted")
	}
}

func TestAllowlistIsNotANamingConvention(t *testing.T) {
	_, brain := fixture(t, "")
	if err := brainexport.CheckAllowlisted(brain); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(brain, &m)
	m["notes"] = "harmless-looking"
	extra, _ := json.Marshal(m)
	if err := brainexport.CheckAllowlisted(extra); !errors.Is(err, brainexport.ErrNotAllowlisted) {
		t.Fatal("an unknown key with an innocuous name passed the allowlist")
	}
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, brain, "", " ")
	if err := brainexport.CheckAllowlisted(pretty.Bytes()); !errors.Is(err, brainexport.ErrNotAllowlisted) {
		t.Fatal("non-canonical bytes passed the allowlist")
	}
}

// The package boundary: it imports the standard library, zstd and
// brainview only, so it cannot name any evaluator-side type.
func TestImportBoundary(t *testing.T) {
	allowed := map[string]bool{"github.com/klauspost/compress/zstd": true, "github.com/psekashyap/odys/arena/internal/brainview": true}
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if strings.Contains(p, ".") && !allowed[p] {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

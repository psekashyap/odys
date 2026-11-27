package factory

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const factoryImportPath = "github.com/psekashyap/odys/arena/internal/factory"

// The Brain-visible observation schema (internal/brainview) is an
// allowlisted typed schema. Factory-v4 evaluator metadata -- provenance,
// load-profile labels, completeness bookkeeping, topology fingerprints and
// DQ fitness -- must never become part of it: brainview may not import this
// package, and none of its JSON fields may carry a Factory-v4 private key.
func TestFactoryMetadataIsNotBrainVisible(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "brainview", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("brainview sources: %v %d", err, len(files))
	}

	private := []string{
		"provenance", "program", "campaign", "selection_mode", "qualification_mode", "authority",
		"cohort", "generator", "generation_config", "load_profile", "target_rps", "target_concurrency",
		"observed_rps", "pressure", "fingerprint", "novelty", "near_duplicate", "nearest", "fitness",
		"dataset_quality", "verdict", "seed", "regime", "topology",
	}

	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == factoryImportPath {
				t.Fatalf("%s imports the evaluator-only factory package", path)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			field, ok := n.(*ast.Field)
			if !ok || field.Tag == nil {
				return true
			}
			tag, _ := strconv.Unquote(field.Tag.Value)
			key := strings.ToLower(strings.Split(reflect.StructTag(tag).Get("json"), ",")[0])
			for _, p := range private {
				if key != "" && strings.Contains(key, p) {
					t.Errorf("%s: Brain-visible JSON field %q carries Factory-v4 private key %q", path, key, p)
				}
			}

			return true
		})
	}
}

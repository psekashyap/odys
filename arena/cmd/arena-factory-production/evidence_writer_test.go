package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type rawEnvelope struct {
	ID      string          `json:"id"`
	Receipt json.RawMessage `json:"qualification_receipt"`
}

// Gate-A evidence written by the CLI must read back with the exact raw
// bytes that were hashed (D7A-GATEA-CLI-001).
func TestGateAEvidenceWriterPreservesRawBytes(t *testing.T) {
	inner, _ := json.MarshalIndent(map[string]any{"schema": "arena.fault.qualification.receipt.v1", "note": "<a&b>", "n": 791}, "", "  ")
	hashed, _ := json.Marshal(rawEnvelope{ID: "x", Receipt: inner}) // as wrapReceipt does
	var live rawEnvelope
	if err := json.Unmarshal(hashed, &live); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "RESULTS.json")
	if _, err := writeEvidence(path, []rawEnvelope{live}); err != nil {
		t.Fatal(err)
	}
	var back []rawEnvelope
	if _, err := readJSON(path, &back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back[0].Receipt, live.Receipt) {
		t.Fatalf("CLI round trip changed raw receipt bytes:\n%s\n%s", live.Receipt, back[0].Receipt)
	}
	// The pretty encoder is the defect and must stay unusable for evidence.
	var legacy []rawEnvelope
	if err := json.Unmarshal(encode([]rawEnvelope{live}), &legacy); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(legacy[0].Receipt, live.Receipt) {
		t.Fatal("expected the indenting encoder to rewrite raw bytes")
	}
}

// Every gatea-* subcommand writes evidence only through writeEvidence.
func TestGateASubcommandsNeverUsePrettyEncoder(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	ast.Inspect(f, func(n ast.Node) bool {
		cc, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		gate := false
		for _, e := range cc.List {
			if lit, ok := e.(*ast.BasicLit); ok {
				if v, _ := strconv.Unquote(lit.Value); strings.HasPrefix(v, "gatea-") {
					gate = true
				}
			}
		}
		if !gate {
			return true
		}
		seen++
		ast.Inspect(cc, func(m ast.Node) bool {
			if call, ok := m.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "encode" || id.Name == "writeOnce") {
					t.Errorf("a gatea-* subcommand calls %s; use writeEvidence", id.Name)
				}
			}
			return true
		})
		return false
	})
	if seen != 5 {
		t.Fatalf("found %d gatea-* subcommands, want 5", seen)
	}
}

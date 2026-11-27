package bundle_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestDescriptorKeysAreUnambiguous (S-1): BUNDLE.json must hold each key of
// odys.bundle.v1 exactly once, spelled exactly, partitions included.
// encoding/json alone would let the last of two equal keys win and would
// match "Synthetic" or "ſynthetic" to the synthetic field, so a
// descriptor could read differently to different parsers. Descriptors
// written by the real writer, compacted or reordered, are still accepted.
func TestDescriptorKeysAreUnambiguous(t *testing.T) {
	written, err := os.ReadFile(filepath.Join(testkit.Bundle(t, synth.Default), "BUNDLE.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d bundle.Descriptor
	if err := json.Unmarshal(written, &d); err != nil {
		t.Fatal(err)
	}
	b, e := d.Partitions.Brain, d.Partitions.Evaluator
	// body renders a descriptor from its members, in the given order
	body := func(members ...string) string { return "{" + strings.Join(members, ",") + "}" }
	schema, kind, synthetic, by := `"schema":"odys.bundle.v1"`, `"bundle_kind":"SYNTHETIC_TEST"`, `"synthetic":true`, `"created_by":"odys-synth"`
	parts := `"partitions":{"brain":"` + b + `","evaluator":"` + e + `"}`
	esc := string(rune(92)) // a backslash: esc+"u0065" is the JSON escape of "e"
	valid := body(schema, kind, synthetic, by, parts)
	var compact bytes.Buffer
	if err := json.Compact(&compact, written); err != nil {
		t.Fatal(err)
	}

	accepted := map[string]string{
		"written by the writer": string(written),
		"compacted":             compact.String(),
		"keys reordered":        body(parts, by, synthetic, kind, schema),
		"trailing whitespace":   valid + " \n\t\n",
	}
	for name, raw := range accepted {
		if _, _, err := readDescriptor(t, raw); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}

	refused := map[string]string{
		"duplicate key, same value":          body(schema, kind, synthetic, synthetic, by, parts),
		"duplicate key, last value relabels": body(schema, `"bundle_kind":"SEALED_EXPORT"`, `"synthetic":false`, kind, synthetic, by, parts),
		"duplicate partitions object":        body(schema, kind, synthetic, by, parts, parts),
		"duplicate key inside partitions":    body(schema, kind, synthetic, by, `"partitions":{"brain":"`+b+`","brain":"`+e+`","evaluator":"`+e+`"}`),
		"escaped duplicate key":              body(schema, kind, synthetic, `"synth`+esc+`u0065tic":true`, by, parts),
		"escaped fold variant of the key":    body(schema, kind, `"`+esc+`u017fynthetic":true`, by, parts),
		"case variant beside the key":        body(schema, kind, synthetic, `"Synthetic":false`, by, parts),
		"case variant instead of the key":    body(`"SCHEMA":"odys.bundle.v1"`, kind, synthetic, by, parts),
		"unicode fold variant of the key":    body(schema, kind, `"`+string(rune(0x17f))+`ynthetic":true`, by, parts),
		"case variant inside partitions":     body(schema, kind, synthetic, by, `"partitions":{"Brain":"`+b+`","evaluator":"`+e+`"}`),
		"missing key":                        body(schema, kind, synthetic, parts),
		"extra key":                          body(schema, kind, synthetic, by, parts, `"note":"x"`),
		"extra key inside partitions":        body(schema, kind, synthetic, by, `"partitions":{"brain":"`+b+`","evaluator":"`+e+`","x":"`+e+`"}`),
		"missing key inside partitions":      body(schema, kind, synthetic, by, `"partitions":{"brain":"`+b+`"}`),
		"partitions not an object":           body(schema, kind, synthetic, by, `"partitions":["`+b+`","`+e+`"]`),
		"not an object":                      `["odys.bundle.v1"]`,
		// C1: the walker consumes the whole root object and requires io.EOF
		"second document, empty":             valid + `{}`,
		"second document, a full descriptor": valid + "\n" + valid,
		"trailing garbage":                   valid + ` xyz`,
		"trailing bracket":                   valid + `]`,
		"trailing comma":                     valid + `,`,
		"truncated":                          valid[:40],
		"truncated inside partitions":        valid[:len(valid)-2],
		"unterminated root":                  valid[:len(valid)-1],
		"key without value":                  `{"schema":}`,
		"malformed value":                    body(schema, kind, `"synthetic":tru`, by, parts),
		"only an opening brace":              `{`,
		"empty":                              ``,
		"whitespace only":                    " \n",
	}
	for name, raw := range refused {
		// every refusal must come from the key walker itself (its errors
		// read "BUNDLE.json keys"), not from the generic strict decoder
		d, _, err := readDescriptor(t, raw)
		if !errors.Is(err, bundle.ErrInvalid) || !strings.Contains(err.Error(), "BUNDLE.json keys") {
			t.Errorf("%s: want a key-walker refusal, got %v (kind %q)", name, err, d.BundleKind)
		}
	}
}

func readDescriptor(t *testing.T, raw string) (bundle.Descriptor, string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "BUNDLE.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	return bundle.ReadDescriptor(dir)
}

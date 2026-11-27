package oracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// TestDigestFieldIsCompact: the streamed digest equals sha256(json.Compact)
// of the field's value, for indented and compact output, escapes and
// nested structures, and the teed bytes are exactly the compact value.
func TestDigestFieldIsCompact(t *testing.T) {
	vb := []byte(`{"schema_version":"arena.brainview.v1","logs":[{"msg":"a \"quoted\", {braces} [x] : \\ é <, \"brain_view\":"}],"n":1.5,"empty":[],"o":{}}`)
	doc := map[string]json.RawMessage{"mode": json.RawMessage(`"brain-safe"`), "brain_view": vb, "zz": json.RawMessage(`{"brain_view":1}`)}
	for name, enc := range map[string]func() []byte{
		"indented": func() []byte { b, _ := json.MarshalIndent(doc, "", "  "); return b },
		"compact":  func() []byte { b, _ := json.Marshal(doc); return b },
		"tabs":     func() []byte { b, _ := json.MarshalIndent(doc, "\t", "\t"); return append(b, '\n') },
	} {
		// the reference: json.Compact of the field as the document holds it
		// (what the buffered parity check computed)
		raw := enc()
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		_ = json.Compact(&compact, parsed["brain_view"])
		want := sha256.Sum256(compact.Bytes())
		var tee bytes.Buffer
		got, err := DigestField(bytes.NewReader(raw), "brain_view", &tee)
		if err != nil || !got.Found || got.SHA256 != hex.EncodeToString(want[:]) || got.Bytes != int64(compact.Len()) || !bytes.Equal(tee.Bytes(), compact.Bytes()) {
			t.Errorf("%s: %+v %v (tee %q)", name, got, err, tee.String())
		}
	}
	for name, bad := range map[string]string{"two objects": `{"a":1}{"b":2}`, "array": `[1]`, "truncated": `{"brain_view":{"x":1}`,
		"scalar": `7`, "trailing": `{"a":1} x`} {
		if _, err := DigestField(strings.NewReader(bad), "brain_view", nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got, err := DigestField(strings.NewReader(`{"other":1}`), "brain_view", nil); err != nil || got.Found {
		t.Errorf("absent field: %+v %v", got, err)
	}
}

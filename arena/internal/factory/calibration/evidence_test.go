package calibration

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// liveShapedReceipt mirrors production: arena-gate writes an INDENTED receipt
// file and ArenaGateQualifier embeds it with json.Marshal (wrapReceipt), so
// the hashed envelope carries the compact form.
func liveShapedReceipt(p Plan, idx int, exercised, affected float64, b Build) []byte {
	var env AttemptReceipt
	if err := json.Unmarshal(receipt(p, idx, exercised, affected, b), &env); err != nil {
		panic(err)
	}
	var inner any
	_ = json.Unmarshal(env.Receipt, &inner)
	indented, _ := json.MarshalIndent(inner, "", "  ")
	env.Receipt = indented
	out, _ := json.Marshal(env)
	return out
}

// legacyEncode is the defective pre-fix CLI writer (indenting encoder).
func legacyEncode(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return buf.Bytes()
}

// readEvidence decodes like the CLI's readJSON (strict, unknown fields refused).
func readEvidence[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func encodeEvidence(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := EncodeEvidence(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type evidenceCase struct {
	s       production.Sealed
	p       Plan
	results []RungResult // live, in-process (bytes as hashed)
}

// passing ladder: rung 0 passes, exactly like the consumed LATENCY attempt.
func newEvidenceCase(t *testing.T) evidenceCase {
	t.Helper()
	s, _ := production.Load()
	p, err := BuildPlan(s, "LATENCY_DEGRADATION", target(actuator.KindWorkloadControl), "/x")
	if err != nil {
		t.Fatal(err)
	}
	probe := func(_ context.Context, p Plan, i int) (Baseline, error) { return *baseline(p, i), nil }
	qualify := func(_ context.Context, p Plan, i int) ([]byte, error) {
		return liveShapedReceipt(p, i, 791, 791, build), nil
	}
	results, err := RunLadder(context.Background(), p, build, probe, qualify, testCleaner)
	if err != nil || len(results) != 1 || !results[0].Passed {
		t.Fatalf("fixture ladder: %v %+v", err, results)
	}
	return evidenceCase{s: s, p: p, results: results}
}

func innerReceipt(t *testing.T, envelope []byte) []byte {
	t.Helper()
	var env AttemptReceipt
	if err := json.Unmarshal(envelope, &env); err != nil {
		t.Fatal(err)
	}
	return env.Receipt
}

func (c evidenceCase) calibrate(t *testing.T, results []RungResult) (Calibration, error) {
	t.Helper()
	return Calibrate(c.p, build, results, finalCleanup(c.p, results))
}

// 1, 11, 12, 13: raw bytes in -> CLI write -> CLI read -> identical bytes,
// through rung results, cleanup, calibration and sealing.
func TestEvidenceRoundTripPreservesRawReceiptBytes(t *testing.T) {
	c := newEvidenceCase(t)
	live := c.results[0]
	before := append([]byte(nil), live.ReceiptRaw...)
	if hexDigest(before) != live.AttemptReceiptSHA256 || hexDigest(innerReceipt(t, before)) != live.ReceiptSHA256 {
		t.Fatal("fixture hashes are not over the live bytes")
	}

	results := readEvidence[[]RungResult](t, encodeEvidence(t, c.results))
	after := results[0].ReceiptRaw
	if !bytes.Equal(before, after) || hexDigest(after) != live.AttemptReceiptSHA256 {
		t.Fatal("rung-results round trip changed the raw attempt receipt bytes")
	}
	if !bytes.Equal(innerReceipt(t, after), innerReceipt(t, before)) {
		t.Fatal("round trip changed the inner arena-gate receipt bytes")
	}

	cleanup := readEvidence[CleanupProof](t, encodeEvidence(t, finalCleanup(c.p, results)))
	if cleanup.RestorationSHA256 != live.AttemptReceiptSHA256 {
		t.Fatal("cleanup does not bind the original attempt receipt hash")
	}
	cal, err := Calibrate(c.p, build, results, cleanup)
	if err != nil || cal.Verdict != VerdictSealable || *cal.SelectedIndex != 0 {
		t.Fatalf("calibration refused round-tripped evidence: %v %+v", err, cal)
	}
	if !bytes.Equal(cal.Rungs[0].ReceiptRaw, before) {
		t.Fatal("calibration did not consume the original raw bytes")
	}

	calRaw := encodeEvidence(t, cal)
	stored := readEvidence[Calibration](t, calRaw)
	if !bytes.Equal(stored.Rungs[0].ReceiptRaw, before) {
		t.Fatal("calibration file round trip changed the raw bytes")
	}
	sp, err := Seal(c.s, build, []Calibration{stored}, map[string][]byte{c.p.Family: calRaw}, "human", time.Now())
	if err != nil {
		t.Fatalf("seal refused round-tripped calibration: %v", err)
	}
	if len(sp.Families) != 1 || sp.Families[0].ReceiptSHA256 != live.ReceiptSHA256 || sp.Families[0].Params["latency_ms"] != 100 || sp.Families[0].LadderIndex != 0 {
		t.Fatalf("sealed %+v", sp.Families)
	}
	spRaw := encodeEvidence(t, sp)
	if readEvidence[production.SealedParameters](t, spRaw).Families[0].ReceiptSHA256 != live.ReceiptSHA256 {
		t.Fatal("sealed parameter receipt hash changed through the writer")
	}
}

// The pre-fix indenting writer reproduces the live defect: cleanup/calibration
// and sealing refuse. The hash check itself is not relaxed.
func TestLegacyIndentedEvidenceIsRefused(t *testing.T) {
	c := newEvidenceCase(t)
	indented := readEvidence[[]RungResult](t, legacyEncode(c.results))
	if bytes.Equal(indented[0].ReceiptRaw, c.results[0].ReceiptRaw) {
		t.Fatal("legacy writer unexpectedly preserved bytes")
	}
	if _, err := c.calibrate(t, indented); err == nil {
		t.Fatal("re-indented receipt accepted by calibration")
	}
	cal, err := c.calibrate(t, c.results)
	if err != nil {
		t.Fatal(err)
	}
	calRaw := legacyEncode(cal)
	if _, err := Seal(c.s, build, []Calibration{readEvidence[Calibration](t, calRaw)}, map[string][]byte{c.p.Family: calRaw}, "human", time.Now()); err == nil {
		t.Fatal("seal accepted a re-indented calibration")
	}
}

// 2-5: any byte-level change of the stored receipt, including semantically
// equivalent JSON, is refused under the raw-byte v1 schema.
func TestRawReceiptByteChangesAreRefused(t *testing.T) {
	c := newEvidenceCase(t)
	raw := c.results[0].ReceiptRaw
	swapFirstKeys := func(b []byte) []byte {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		var buf bytes.Buffer
		keys := []string{"receipt", "ended_at", "started_at", "attempt_binding", "target_pod_uid", "target_config"} // reversed declaration order
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.Write(m[k])
		}
		buf.WriteByte('}')
		return buf.Bytes()
	}
	for name, mutate := range map[string]func([]byte) []byte{
		"whitespace":              func(b []byte) []byte { return append([]byte(" "), b...) },
		"inner whitespace":        func(b []byte) []byte { return bytes.Replace(b, []byte(`":`), []byte(`": `), 1) },
		"indentation":             func(b []byte) []byte { var out bytes.Buffer; _ = json.Indent(&out, b, "", "  "); return out.Bytes() },
		"semantically equivalent": swapFirstKeys,
		"one byte": func(b []byte) []byte {
			x := append([]byte(nil), b...)
			i := bytes.Index(x, []byte(`791`))
			x[i] = '8'
			return x
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := mutate(append([]byte(nil), raw...))
			if bytes.Equal(changed, raw) {
				t.Fatal("mutation is a no-op")
			}
			if !json.Valid(changed) && name != "one byte" {
				t.Fatal("mutation must stay valid JSON")
			}
			results := readEvidence[[]RungResult](t, encodeEvidence(t, c.results))
			results[0].ReceiptRaw = changed
			if _, err := c.calibrate(t, results); err == nil {
				t.Fatal("changed raw receipt bytes accepted")
			}
		})
	}
}

// 6-10: a receipt bound to another attempt, rung, family, authority or
// arena-gate build is refused even when its own bytes are intact.
func TestForeignReceiptsAreRefused(t *testing.T) {
	c := newEvidenceCase(t)
	otherBuild := build
	otherBuild.ArenaGateSHA256 = strings.Repeat("e", 64)
	otherAttempt := c.p
	otherAttempt.Target = cloneTarget(c.p.Target)
	otherAttempt.Target.PhaseSec = c.p.Target.PhaseSec + 1
	otherAuthority := c.p
	otherAuthority.AuthoritySHA256 = strings.Repeat("9", 64)
	otherFamily := planFixture(t, "SERVICE_ERROR")
	for name, raw := range map[string][]byte{
		"another attempt":          liveShapedReceipt(otherAttempt, 0, 791, 791, build),
		"another rung":             liveShapedReceipt(c.p, 1, 791, 791, build),
		"another family":           liveShapedReceipt(otherFamily, 0, 791, 791, build),
		"another authority":        liveShapedReceipt(otherAuthority, 0, 791, 791, build),
		"another arena-gate build": liveShapedReceipt(c.p, 0, 791, 791, otherBuild),
	} {
		t.Run(name, func(t *testing.T) {
			r := EvaluateRung(c.p, build, 0, baseline(c.p, 0), raw)
			cl := cleanupFixture(c.p, r, false)
			r.Cleanup = &cl
			results := readEvidence[[]RungResult](t, encodeEvidence(t, []RungResult{r}))
			if cal, err := c.calibrate(t, results); err == nil && cal.Verdict == VerdictSealable {
				t.Fatal("foreign receipt calibrated as sealable")
			}
		})
	}
}

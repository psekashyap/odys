package slotadmission

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// SlotReceiptSchema identifies the slot Gate-A receipt envelope.
const SlotReceiptSchema = "arena.day9.slot-gate-a.receipt.v1"

// Stage evidence layout. It is the recorded Gate-A stage layout that
// c3_gate_qualified.py reads (GATE_STAGE evidence_dir).
const (
	DocSeal           = "SHA256SUMS"
	DocResult         = "state/RESULT.json"
	DocQualSteps      = "qual/QUAL-STEPS.json"
	DocAttemptBinding = "qual/live-ATTEMPT-BINDING.json"
	DocTarget         = "qual/live-TARGET.json"
	receiptDir        = "receipts"
)

// ReceiptDoc is the stage path of the qualification receipt of actuatorID.
func ReceiptDoc(actuatorID string) string { return receiptDir + "/" + actuatorID + ".json" }

// requiredDocs are the documents an envelope carries, besides the receipt.
var requiredDocs = []string{DocSeal, DocResult, DocQualSteps, DocAttemptBinding, DocTarget}

// envelope is the slot receipt. Documents maps each stage path to the exact
// bytes of that file. It is canonical: encoding/json with sorted map keys,
// two-space indent, no HTML escaping, one trailing newline.
type envelope struct {
	Schema    string            `json:"schema"`
	Documents map[string]string `json:"documents"`
}

func encodeEnvelope(e envelope) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(e); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// PackSlotReceipt builds the canonical slot receipt envelope from the stage
// documents. docs must hold exactly the required documents and one
// receipts/<actuator>.json. It does not judge the evidence: Admit does.
func PackSlotReceipt(docs map[string][]byte) ([]byte, error) {
	e := envelope{Schema: SlotReceiptSchema, Documents: map[string]string{}}
	for p, b := range docs {
		if !utf8.Valid(b) {
			return nil, fmt.Errorf("slotgatea: document %s is not UTF-8 text", p)
		}
		e.Documents[p] = string(b)
	}

	return encodeEnvelope(e)
}

// ErrStageUnsealed reports that a stage directory carries no SHA256SUMS.
var ErrStageUnsealed = errors.New("slotgatea: stage evidence is not sealed (no SHA256SUMS)")

// ErrStageSealMismatch reports that a stage directory's seal does not verify.
var ErrStageSealMismatch = errors.New("slotgatea: stage evidence seal does not verify")

// ErrStageEvidenceMissing reports a required stage document is absent.
var ErrStageEvidenceMissing = errors.New("slotgatea: stage evidence missing")

// LoadStageDir reads a sealed Gate-A stage directory for actuatorID. It
// first verifies every line of the directory's SHA256SUMS against the files
// on disk (c3 check C1, `sha256sum --quiet -c SHA256SUMS`), then packs the
// required documents into a slot receipt envelope. The directory is only
// read. Errors wrap ErrStageUnsealed, ErrStageSealMismatch or
// ErrStageEvidenceMissing so a caller can classify them (AdmitStageDir).
func LoadStageDir(dir, actuatorID string) ([]byte, error) {
	sealRaw, err := os.ReadFile(filepath.Join(dir, DocSeal))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrStageUnsealed
	}
	if err != nil {
		return nil, err
	}
	lines, err := parseSeal(sealRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStageSealMismatch, err)
	}
	for _, l := range lines {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(l.path)))
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrStageSealMismatch, l.path, err)
		}
		if sha256Hex(raw) != l.sum {
			return nil, fmt.Errorf("%w: %s", ErrStageSealMismatch, l.path)
		}
	}
	docs := map[string][]byte{DocSeal: sealRaw}
	for _, p := range requiredDocs[1:] {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrStageEvidenceMissing, p, err)
		}
		docs[p] = raw
	}
	// Receipts: every seal-listed receipts/*.json, plus the wanted actuator's
	// receipt if it exists unlisted (Admit then refuses it as unsealed).
	// Admit decides; a stage qualifies exactly one root.
	receipts := []string{ReceiptDoc(actuatorID)}
	for _, l := range lines {
		if strings.HasPrefix(l.path, receiptDir+"/") && path.Dir(l.path) == receiptDir {
			receipts = append(receipts, l.path)
		}
	}
	for _, p := range receipts {
		if _, done := docs[p]; done {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if errors.Is(err, fs.ErrNotExist) && p == ReceiptDoc(actuatorID) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrStageEvidenceMissing, p, err)
		}
		docs[p] = raw
	}

	return PackSlotReceipt(docs)
}

type sealLine struct{ sum, path string }

// parseSeal parses sha256sum output: "<64 hex><2 spaces|space-star><path>".
// A leading "./" is dropped. Absolute paths, ".." components, duplicates and
// blank or malformed lines are refused.
func parseSeal(raw []byte) ([]sealLine, error) {
	var out []sealLine
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if len(line) < 67 || !hex64.MatchString(line[:64]) || (line[64:66] != "  " && line[64:66] != " *") {
			return nil, fmt.Errorf("seal line %d malformed", n)
		}
		p := strings.TrimPrefix(line[66:], "./")
		if p == "" || strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.HasPrefix(p, "../") || p == ".." {
			return nil, fmt.Errorf("seal line %d path %q not a clean relative path", n, line[66:])
		}
		if seen[p] {
			return nil, fmt.Errorf("seal lists %s twice", p)
		}
		seen[p] = true
		out = append(out, sealLine{sum: line[:64], path: p})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("seal is empty")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })

	return out, nil
}

func sha256Hex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Writer assembles a bundle in a fresh directory: files are added per
// partition, then Seal writes each partition's SHA256SUMS and BUNDLE.json.
// Output is deterministic: identical inputs give identical bytes.
type Writer struct {
	dir   string
	files map[string]map[string][]byte
	// staged files: written elsewhere already, moved into place by Seal
	staged map[string]map[string]stagedFile
}

type stagedFile struct {
	path string
	sha  string
}

// NewWriter prepares dir, which must not exist yet.
func NewWriter(dir string) (*Writer, error) {
	if _, err := os.Lstat(dir); err == nil {
		return nil, fmt.Errorf("bundle: %s already exists", dir)
	}

	return &Writer{dir: dir, files: map[string]map[string][]byte{PartitionBrain: {}, PartitionEvaluator: {}},
		staged: map[string]map[string]stagedFile{PartitionBrain: {}, PartitionEvaluator: {}}}, nil
}

func (w *Writer) check(partition, rel string) error {
	m, ok := w.files[partition]
	if !ok || !safeRelPath.MatchString(rel) || rel == "SHA256SUMS" {
		return fmt.Errorf("bundle: bad add %s/%s", partition, rel)
	}
	_, dup := m[rel]
	_, dupStaged := w.staged[partition][rel]
	if dup || dupStaged {
		return fmt.Errorf("bundle: duplicate %s/%s", partition, rel)
	}

	return nil
}

// Add stores rel in partition.
func (w *Writer) Add(partition, rel string, b []byte) error {
	if err := w.check(partition, rel); err != nil {
		return err
	}
	w.files[partition][rel] = b

	return nil
}

// AddFile stores rel in partition from the file at src, whose sha256 the
// caller computed when writing it. Seal moves the file into place (or
// copies it, verifying the digest) so large partitions never sit in memory.
func (w *Writer) AddFile(partition, rel, src, sha string) error {
	if err := w.check(partition, rel); err != nil {
		return err
	}
	w.staged[partition][rel] = stagedFile{path: src, sha: sha}

	return nil
}

// AddJSON stores v as indented JSON with a trailing newline.
func (w *Writer) AddJSON(partition, rel string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return err
	}

	return w.Add(partition, rel, buf.Bytes())
}

// Seal writes every file, both SHA256SUMS and BUNDLE.json, and returns the
// bundle id. Ownership narrowing for OS-level isolation is applied
// separately (scripts/isolate-bundle.sh).
func (w *Writer) Seal(kind, createdBy string) (string, error) {
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return "", err
	}
	digests := map[string]string{}
	for _, part := range []string{PartitionBrain, PartitionEvaluator} {
		files, staged := w.files[part], w.staged[part]
		names := make([]string, 0, len(files)+len(staged))
		for n := range files {
			names = append(names, n)
		}
		for n := range staged {
			names = append(names, n)
		}
		sort.Strings(names)
		var sums strings.Builder
		for _, n := range names {
			p := filepath.Join(w.dir, part, filepath.FromSlash(n))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return "", err
			}
			sum := ""
			if sf, ok := staged[n]; ok {
				if err := placeStaged(sf, p); err != nil {
					return "", err
				}
				sum = sf.sha
			} else {
				if err := os.WriteFile(p, files[n], 0o644); err != nil {
					return "", err
				}
				sum = sha256Hex(files[n])
			}
			fmt.Fprintf(&sums, "%s  %s\n", sum, n)
		}
		if err := os.MkdirAll(filepath.Join(w.dir, part), 0o755); err != nil {
			return "", err
		}
		sb := []byte(sums.String())
		if err := os.WriteFile(filepath.Join(w.dir, part, "SHA256SUMS"), sb, 0o644); err != nil {
			return "", err
		}
		digests[part] = sha256Hex(sb)
	}
	d := Descriptor{Schema: BundleSchema, BundleKind: kind, Synthetic: kind == KindSyntheticTest, CreatedBy: createdBy,
		Partitions: PartitionDigests{Brain: digests[PartitionBrain], Evaluator: digests[PartitionEvaluator]}}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", " ")
	if err := enc.Encode(d); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(w.dir, "BUNDLE.json"), buf.Bytes(), 0o644); err != nil {
		return "", err
	}

	return sha256Hex(buf.Bytes()), nil
}

// placeStaged moves a staged file into place, or copies it when a rename
// is impossible; either way the placed bytes must match the staged digest.
func placeStaged(sf stagedFile, dst string) error {
	if err := os.Rename(sf.path, dst); err != nil {
		in, err := os.Open(sf.path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, cerr := io.Copy(out, in)
		if err := out.Close(); cerr == nil {
			cerr = err
		}
		if cerr != nil {
			return cerr
		}
	}
	if err := os.Chmod(dst, 0o644); err != nil {
		return err
	}
	got, err := fileSHA(dst)
	if err != nil {
		return err
	}
	if got != sf.sha {
		return fmt.Errorf("bundle: staged file %s changed before sealing", dst)
	}

	return nil
}

func fileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

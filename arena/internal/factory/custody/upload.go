package custody

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// Uploader writes one object to the off-VM destination. Contract for any
// future implementation (none exists; LiveUploaderStatus = NOT_EXECUTED):
//
//   - Put is write-once: it must refuse (error) when key already exists at
//     the destination. It never overwrites, deletes or retries over an
//     existing object, so a bad copy stays visible as evidence.
//   - Put streams exactly the bytes of the local file; it may verify the
//     destination's own checksum, but that is not the read-back.
//   - Principal names the credential that writes (for the ledger and for
//     the separation check). It is self-declared: the separation check
//     catches wiring mistakes, it does not prove two principals are
//     controlled by different people.
type Uploader interface {
	Principal() string
	Put(ctx context.Context, key, localPath string, size int64, sha256Hex string) error
}

// Reader is the independent read-back path. Contract:
//
//   - Open returns a fresh read of the object as stored at the destination
//     (no local cache, no reuse of the upload stream or the uploader's
//     session), ideally under a read-only principal that cannot write or
//     delete, and ideally executed from a host other than the producer VM.
//   - Principal must differ from the uploader's.
type Reader interface {
	Principal() string
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

// Receipt is one object's upload and read-back result, for the ledger.
type Receipt struct {
	Key             string `json:"key"`
	LocalSHA256     string `json:"local_sha256"`
	RemoteSHA256    string `json:"remote_sha256"`
	Size            int64  `json:"size"`
	RemoteSize      int64  `json:"remote_size"`
	WriterPrincipal string `json:"writer_principal"`
	ReaderPrincipal string `json:"reader_principal"`
	Durable         bool   `json:"durable"`
	Error           string `json:"error,omitempty"`
}

// UploadVerdict is the result of UploadSealed.
type UploadVerdict struct {
	// RuleID is "", C01 (the local seal failed re-verify; nothing was
	// uploaded) or C02 (an upload or read-back failed or mismatched).
	RuleID   string    `json:"rule_id"`
	Receipts []Receipt `json:"receipts,omitempty"`
	Reasons  []string  `json:"reasons,omitempty"`
}

// OK reports that every object was uploaded and independently read back
// with the sealed hash and size.
func (v UploadVerdict) OK() bool { return v.RuleID == RuleNone }

// readbackSlack: the read-back reads one byte past the sealed size, so a
// longer remote object is detected as a size mismatch without reading an
// unbounded stream.
const readbackSlack = 1

func validPrefix(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || path.Clean(p) != p || strings.Contains(p, "..") {
		return fmt.Errorf("prefix %q must be a clean relative key prefix", p)
	}

	return validRel(p)
}

// UploadSealed is the E6 orchestration for one sealed directory:
//
//  1. Reverify(dir, manifestSHA256) first; on failure return C01 and upload
//     nothing.
//  2. Refuse (C02) a missing uploader or reader, or a reader whose principal
//     is empty or equals the uploader's.
//  3. Put every sealed file and then SHA256SUMS itself under prefix/<path>
//     (write-once). The local file is re-hashed immediately before Put.
//  4. Read every object back through the Reader, re-hash the stream and
//     compare hash and size with the sealed manifest (the manifest object is
//     compared with manifestSHA256).
//
// The first failure stops the sequence: no retry, no re-upload, no
// overwrite (a mismatch is evidence; a human decides). Every attempted
// object has a Receipt. This mirrors the Day 6 gcs_put.sh read-back
// (upload, then re-read the remote object and compare sha256), with three
// deliberate differences documented in docs/day9/a5/INTERFACE.md:
// write-once instead of overwrite-on-retry, no automatic retries, and a
// reader principal distinct from the writer.
func UploadSealed(ctx context.Context, up Uploader, rd Reader, dir, manifestSHA256, prefix string) UploadVerdict {
	if v := Reverify(dir, manifestSHA256); !v.OK() {
		return UploadVerdict{RuleID: RuleSealReverify, Reasons: append([]string{"local seal failed re-verify; nothing uploaded"}, v.Reasons...)}
	}
	fail := func(out UploadVerdict, format string, args ...any) UploadVerdict {
		out.RuleID = RuleReadbackFailed
		out.Reasons = append(out.Reasons, fmt.Sprintf(format, args...))

		return out
	}
	var out UploadVerdict
	if up == nil || rd == nil {
		return fail(out, "uploader or independent reader missing (live uploader %s)", LiveUploaderStatus)
	}
	wp, rp := up.Principal(), rd.Principal()
	if wp == "" || rp == "" || wp == rp {
		return fail(out, "read-back principal %q must be non-empty and differ from the writer %q", rp, wp)
	}
	if err := validPrefix(prefix); err != nil {
		return fail(out, "%v", err)
	}
	raw, err := readManifest(dir)
	if err != nil {
		return fail(out, "manifest: %v", err)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return fail(out, "manifest: %v", err)
	}
	type obj struct{ rel, sha string }
	objs := make([]obj, 0, len(m.Entries)+1)
	for _, e := range m.Entries {
		objs = append(objs, obj{e.Path, e.SHA256})
	}
	objs = append(objs, obj{ManifestName, manifestSHA256})
	for _, o := range objs {
		local := filepath.Join(dir, filepath.FromSlash(o.rel))
		r := Receipt{Key: prefix + "/" + o.rel, LocalSHA256: o.sha, WriterPrincipal: wp, ReaderPrincipal: rp}
		sum, size, err := hashLocal(local)
		if err != nil || sum != o.sha {
			r.Error = fmt.Sprintf("local re-hash before upload: %s %v", sum, err)
			out.Receipts = append(out.Receipts, r)

			return fail(out, "%s changed or unreadable before upload", o.rel)
		}
		r.Size = size
		if err := up.Put(ctx, r.Key, local, size, o.sha); err != nil {
			r.Error = "put: " + err.Error()
			out.Receipts = append(out.Receipts, r)

			return fail(out, "upload of %s failed: %v", r.Key, err)
		}
		rsum, rsize, err := readBack(ctx, rd, r.Key, size)
		r.RemoteSHA256, r.RemoteSize = rsum, rsize
		if err != nil {
			r.Error = "read-back: " + err.Error()
			out.Receipts = append(out.Receipts, r)

			return fail(out, "read-back of %s failed: %v", r.Key, err)
		}
		if rsum != o.sha || rsize != size {
			r.Error = "read-back mismatch"
			out.Receipts = append(out.Receipts, r)

			return fail(out, "read-back of %s: sha256 %s size %d, sealed %s size %d", r.Key, rsum, rsize, o.sha, size)
		}
		r.Durable = true
		out.Receipts = append(out.Receipts, r)
	}

	return out
}

func hashLocal(p string) (string, int64, error) {
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", 0, err
	}
	f := os.NewFile(uintptr(fd), p)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !st.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a regular file", p)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)

	return hex.EncodeToString(h.Sum(nil)), n, err
}

func readBack(ctx context.Context, rd Reader, key string, size int64) (string, int64, error) {
	rc, err := rd.Open(ctx, key)
	if err != nil {
		return "", 0, err
	}
	if rc == nil {
		return "", 0, errors.New("reader returned no stream")
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(rc, size+readbackSlack))
	if err != nil {
		return "", n, err
	}

	return hex.EncodeToString(h.Sum(nil)), n, nil
}

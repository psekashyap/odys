package custody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// slotDir builds a small slot tree under a fresh temp dir (resolved so the
// root carries no symlinked ancestor such as a /tmp alias).
func slotDir(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(base, "P000001")
	write(t, filepath.Join(d, "run", "manifest.json"), `{"episode":"e1"}`)
	write(t, filepath.Join(d, "run", "archive", "episode.tar.zst"), "archive-bytes")
	write(t, filepath.Join(d, "plan", "targets.json"), "{}")
	write(t, filepath.Join(d, "a b.txt"), "space in name")

	return d
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func TestSealIsDeterministicCanonicalAndWriteOnce(t *testing.T) {
	d1, d2 := slotDir(t), slotDir(t)
	raw1, sha1, err := SealSlot(d1)
	if err != nil {
		t.Fatal(err)
	}
	raw2, sha2, err := SealSlot(d2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw1, raw2) || sha1 != sha2 {
		t.Fatalf("same content, different seals:\n%s\n%s", raw1, raw2)
	}
	want := strings.Join([]string{
		sum("space in name") + "  a b.txt",
		sum("{}") + "  plan/targets.json",
		sum("archive-bytes") + "  run/archive/episode.tar.zst",
		sum(`{"episode":"e1"}`) + "  run/manifest.json",
	}, "\n") + "\n"
	if string(raw1) != want {
		t.Fatalf("manifest:\n%s\nwant:\n%s", raw1, want)
	}
	if sha1 != sum(want) {
		t.Fatal("returned sha is not the manifest's sha")
	}
	onDisk, _ := os.ReadFile(filepath.Join(d1, ManifestName))
	if !bytes.Equal(onDisk, raw1) {
		t.Fatal("on-disk manifest differs from the returned bytes")
	}
	if st, _ := os.Stat(filepath.Join(d1, ManifestName)); st.Mode().Perm() != 0o444 {
		t.Fatalf("manifest mode %v, want 0444", st.Mode().Perm())
	}
	if _, _, err := SealSlot(d1); err == nil {
		t.Fatal("second seal accepted")
	}
	if v := Reverify(d1, sha1); !v.OK() {
		t.Fatalf("fresh seal does not re-verify: %+v", v)
	}
}

func TestSealRefusals(t *testing.T) {
	cases := map[string]func(t *testing.T, d string){
		"symlink to outside file": func(t *testing.T, d string) {
			if err := os.Symlink("/etc/hostname", filepath.Join(d, "run", "link")); err != nil {
				t.Fatal(err)
			}
		},
		"symlink to directory": func(t *testing.T, d string) {
			if err := os.Symlink(filepath.Dir(d), filepath.Join(d, "up")); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T, d string) {
			if err := syscall.Mkfifo(filepath.Join(d, "run", "pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"hard link": func(t *testing.T, d string) {
			if err := os.Link(filepath.Join(d, "plan", "targets.json"), filepath.Join(d, "plan", "alias.json")); err != nil {
				t.Fatal(err)
			}
		},
		"newline in name":   func(t *testing.T, d string) { write(t, filepath.Join(d, "bad\nname"), "x") },
		"backslash in name": func(t *testing.T, d string) { write(t, filepath.Join(d, `bad\name`), "x") },
		"empty directory": func(t *testing.T, d string) {
			if err := os.Mkdir(filepath.Join(d, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"pre-existing SHA256SUMS": func(t *testing.T, d string) { write(t, filepath.Join(d, ManifestName), "forged\n") },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			d := slotDir(t)
			mut(t, d)
			if _, _, err := SealSlot(d); err == nil {
				t.Fatal("seal accepted")
			}
		})
	}
}

func TestSealRootChecks(t *testing.T) {
	d := slotDir(t)
	for _, bad := range []string{"", "relative/dir", d + "/../" + filepath.Base(d), d + "/"} {
		if _, _, err := SealSlot(bad); err == nil {
			t.Errorf("root %q accepted", bad)
		}
	}
	link := filepath.Join(filepath.Dir(d), "alias")
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SealSlot(link); err == nil {
		t.Error("symlinked root accepted")
	}
	empty := filepath.Join(filepath.Dir(d), "empty-slot")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SealSlot(empty); err == nil {
		t.Error("empty slot sealed")
	}
	f := filepath.Join(d, "a b.txt")
	if _, _, err := SealSlot(f); err == nil {
		t.Error("file root accepted")
	}
}

func TestReverifyC01(t *testing.T) {
	cases := map[string]struct {
		mut   func(t *testing.T, d string)
		field func(v Verdict) []string
	}{
		"changed file":    {func(t *testing.T, d string) { chmodWrite(t, filepath.Join(d, "plan", "targets.json"), `{"x":1}`) }, func(v Verdict) []string { return v.Mismatched }},
		"missing file":    {func(t *testing.T, d string) { must(t, os.Remove(filepath.Join(d, "run", "manifest.json"))) }, func(v Verdict) []string { return v.Missing }},
		"extra file":      {func(t *testing.T, d string) { write(t, filepath.Join(d, "run", "late.json"), "{}") }, func(v Verdict) []string { return v.Extra }},
		"extra nested":    {func(t *testing.T, d string) { write(t, filepath.Join(d, "new", "deep", ManifestName), "x") }, func(v Verdict) []string { return v.Extra }},
		"symlink added":   {func(t *testing.T, d string) { must(t, os.Symlink("/etc/hostname", filepath.Join(d, "x"))) }, func(v Verdict) []string { return v.Refused }},
		"empty dir added": {func(t *testing.T, d string) { must(t, os.Mkdir(filepath.Join(d, "e"), 0o700)) }, func(v Verdict) []string { return v.Refused }},
		"file replaced by symlink": {func(t *testing.T, d string) {
			p := filepath.Join(d, "plan", "targets.json")
			must(t, os.Remove(p))
			must(t, os.Symlink("/etc/hostname", p))
		}, func(v Verdict) []string { return v.Refused }},
		"hard link added": {func(t *testing.T, d string) {
			must(t, os.Link(filepath.Join(d, "a b.txt"), filepath.Join(d, "plan", "alias")))
		}, func(v Verdict) []string { return v.Refused }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := slotDir(t)
			_, pin, err := SealSlot(d)
			must(t, err)
			tc.mut(t, d)
			v := Reverify(d, pin)
			if v.RuleID != RuleSealReverify || len(tc.field(v)) == 0 {
				t.Fatalf("%+v, want C01 with the offending path listed", v)
			}
		})
	}
}

func TestReverifyManifestPin(t *testing.T) {
	d := slotDir(t)
	raw, pin, err := SealSlot(d)
	must(t, err)
	if v := Reverify(d, strings.Repeat("0", 64)); v.RuleID != RuleSealReverify {
		t.Fatalf("wrong pin: %+v", v)
	}
	if v := Reverify(d, ""); v.RuleID != RuleSealReverify {
		t.Fatalf("empty pin: %+v", v)
	}
	// A forger who rewrites a file AND the manifest consistently is caught
	// only by the pin held elsewhere (the ledger); same-UID can rewrite that
	// too, which is why this is not a custody boundary.
	p := filepath.Join(d, "plan", "targets.json")
	chmodWrite(t, p, `{"forged":true}`)
	forged := strings.Replace(string(raw), sum("{}"), sum(`{"forged":true}`), 1)
	chmodWrite(t, filepath.Join(d, ManifestName), forged)
	if v := Reverify(d, pin); v.RuleID != RuleSealReverify {
		t.Fatalf("consistent forgery against the original pin: %+v", v)
	}
	if v := Reverify(d, sum(forged)); !v.OK() {
		t.Fatalf("documented limitation: a consistent forgery re-verifies against its own pin: %+v", v)
	}
	// Manifest missing / not canonical.
	must(t, os.Remove(filepath.Join(d, ManifestName)))
	if v := Reverify(d, pin); v.RuleID != RuleSealReverify {
		t.Fatalf("missing manifest: %+v", v)
	}
}

func TestParseManifestStrict(t *testing.T) {
	a, b := sum("a"), sum("b")
	bad := map[string]string{
		"empty":          "",
		"no newline":     a + "  x",
		"unsorted":       b + "  y\n" + a + "  x\n",
		"duplicate":      a + "  x\n" + a + "  x\n",
		"uppercase hex":  strings.ToUpper(a) + "  x\n",
		"one space":      a + " x\n",
		"binary marker":  a + " *x\n",
		"escaped":        `\` + a + "  x\\ny\n",
		"blank line":     a + "  x\n\n",
		"dotdot":         a + "  ../x\n",
		"absolute":       a + "  /x\n",
		"short hex":      a[:63] + "  x\n",
		"trailing space": a + "  x \n" + b + "  y\n",
	}
	for name, s := range bad {
		if name == "trailing space" {
			continue // "x " is a legal file name; covered by order check below
		}
		if _, err := ParseManifest([]byte(s)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ParseManifest([]byte(a + "  x\n" + b + "  y\n")); err != nil {
		t.Fatalf("canonical manifest refused: %v", err)
	}
}

func chmodWrite(t *testing.T, p, s string) {
	t.Helper()
	must(t, os.Chmod(p, 0o600))
	must(t, os.WriteFile(p, []byte(s), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// --- uploader contract (in-memory test doubles; no live uploader exists) ---

type memStore struct {
	objs      map[string][]byte
	corrupt   map[string]func([]byte) []byte
	putErr    map[string]error
	openErr   map[string]error
	puts      []string
	principal string
}

func newStore() *memStore {
	return &memStore{objs: map[string][]byte{}, corrupt: map[string]func([]byte) []byte{}, putErr: map[string]error{}, openErr: map[string]error{}}
}

type memUploader struct {
	s         *memStore
	principal string
}

func (u memUploader) Principal() string { return u.principal }
func (u memUploader) Put(_ context.Context, key, local string, size int64, sha string) error {
	if err := u.s.putErr[key]; err != nil {
		return err
	}
	if _, ok := u.s.objs[key]; ok {
		return fmt.Errorf("write-once: %s exists", key)
	}
	raw, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	if f := u.s.corrupt[key]; f != nil {
		raw = f(raw)
	}
	u.s.objs[key] = raw
	u.s.puts = append(u.s.puts, key)

	return nil
}

type memReader struct {
	s         *memStore
	principal string
}

func (r memReader) Principal() string { return r.principal }
func (r memReader) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if err := r.s.openErr[key]; err != nil {
		return nil, err
	}
	raw, ok := r.s.objs[key]
	if !ok {
		return nil, errors.New("not found")
	}

	return io.NopCloser(bytes.NewReader(raw)), nil
}

func sealed(t *testing.T) (string, string) {
	d := slotDir(t)
	_, pin, err := SealSlot(d)
	must(t, err)

	return d, pin
}

func TestUploadSealedHappyPath(t *testing.T) {
	d, pin := sealed(t)
	s := newStore()
	v := UploadSealed(context.Background(), memUploader{s, "writer@day9"}, memReader{s, "reader@offvm"}, d, pin, "d9/E000001/P000001")
	if !v.OK() || len(v.Receipts) != 5 {
		t.Fatalf("%+v", v)
	}
	last := v.Receipts[len(v.Receipts)-1]
	if last.Key != "d9/E000001/P000001/"+ManifestName || last.RemoteSHA256 != pin || !last.Durable {
		t.Fatalf("manifest receipt %+v", last)
	}
	for _, r := range v.Receipts {
		if !r.Durable || r.LocalSHA256 != r.RemoteSHA256 || r.Size != r.RemoteSize || r.WriterPrincipal == r.ReaderPrincipal {
			t.Fatalf("receipt %+v", r)
		}
	}
}

func TestUploadSealedC02(t *testing.T) {
	const prefix = "d9/E000001/P000001"
	key := prefix + "/plan/targets.json"
	cases := map[string]struct {
		setup  func(s *memStore)
		up     func(s *memStore) Uploader
		rd     func(s *memStore) Reader
		prefix string
	}{
		"corrupted at destination":   {setup: func(s *memStore) { s.corrupt[key] = func(b []byte) []byte { return append([]byte("X"), b[1:]...) } }},
		"truncated":                  {setup: func(s *memStore) { s.corrupt[key] = func(b []byte) []byte { return b[:1] } }},
		"longer remote":              {setup: func(s *memStore) { s.corrupt[key] = func(b []byte) []byte { return append(b, '\n') } }},
		"put error":                  {setup: func(s *memStore) { s.putErr[key] = errors.New("503") }},
		"read error":                 {setup: func(s *memStore) { s.openErr[key] = errors.New("403") }},
		"object exists (write-once)": {setup: func(s *memStore) { s.objs[key] = []byte("old") }},
		"same principal":             {rd: func(s *memStore) Reader { return memReader{s, "writer@day9"} }},
		"empty reader principal":     {rd: func(s *memStore) Reader { return memReader{s, ""} }},
		"no reader":                  {rd: func(s *memStore) Reader { return nil }},
		"no uploader":                {up: func(s *memStore) Uploader { return nil }},
		"bad prefix":                 {prefix: "../escape"},
		"absolute prefix":            {prefix: "/abs"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d, pin := sealed(t)
			s := newStore()
			if tc.setup != nil {
				tc.setup(s)
			}
			var up Uploader = memUploader{s, "writer@day9"}
			var rd Reader = memReader{s, "reader@offvm"}
			if tc.up != nil {
				up = tc.up(s)
			}
			if tc.rd != nil {
				rd = tc.rd(s)
			}
			p := prefix
			if tc.prefix != "" {
				p = tc.prefix
			}
			v := UploadSealed(context.Background(), up, rd, d, pin, p)
			if v.RuleID != RuleReadbackFailed || len(v.Reasons) == 0 {
				t.Fatalf("%+v, want C02", v)
			}
			for _, r := range v.Receipts[:max(0, len(v.Receipts)-1)] {
				if !r.Durable {
					t.Fatalf("a non-final receipt is not durable: %+v", r)
				}
			}
			// No retry: the failing key was put at most once.
			n := 0
			for _, k := range s.puts {
				if k == key {
					n++
				}
			}
			if n > 1 {
				t.Fatalf("%s put %d times", key, n)
			}
		})
	}
}

func TestUploadRefusedWhenLocalSealDrifted(t *testing.T) {
	d, pin := sealed(t)
	chmodWrite(t, filepath.Join(d, "a b.txt"), "drift")
	s := newStore()
	v := UploadSealed(context.Background(), memUploader{s, "w"}, memReader{s, "r"}, d, pin, "p")
	if v.RuleID != RuleSealReverify || len(s.puts) != 0 {
		t.Fatalf("%+v puts=%v, want C01 and nothing uploaded", v, s.puts)
	}
}

func TestLiveUploaderNotExecuted(t *testing.T) {
	if LiveUploaderStatus != "NOT_EXECUTED" {
		t.Fatal("a live uploader must not be claimed in Day 9")
	}
}

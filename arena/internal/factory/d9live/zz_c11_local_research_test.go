package d9live_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// C11 LOCAL-RESEARCH-1 at the command path: the local_research block is a
// versioned, explicit mode that replaces the custody commands with the
// local custodian and marks the controller; canonical runs may not borrow
// it.

func localCfg(f *d9livetest.Fixture) {
	root := filepath.Join(f.Dir, "local-custody")
	if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		f.T.Fatal(err)
	}
	f.Cfg.LocalResearch = &d9live.LocalResearchConfig{Schema: productionrun.LocalResearchSchemaV1, Notice: productionrun.LocalResearchNotice, CustodyRoot: root}
	f.Cfg.Custody.Uploader, f.Cfg.Custody.Reader = d9live.CommandSpec{}, d9live.CommandSpec{}
}

func checkBuild(t *testing.T, f *d9livetest.Fixture) (*d9live.Built, error) {
	t.Helper()
	f.Save()
	inv := f.Invocation(d9live.ScopeCheck)
	inv.Getenv = func(string) string { return "" }
	return d9live.Build(context.Background(), inv)
}

func TestC11LocalResearchBuildsTheLocalCustodianAndMarksTheController(t *testing.T) {
	f := d9livetest.New(t)
	localCfg(f)
	b, err := checkBuild(t, f)
	if b == nil {
		t.Fatalf("no build: %v", err)
	}
	checkStatus(t, b, "local_research", "PASS")
	d := b.Controller.Cfg.D9
	if d.LocalResearch == nil || d.Uploader.Principal() != productionrun.LocalUploaderPrincipal || d.Reader.Principal() != productionrun.LocalReaderPrincipal {
		t.Fatalf("controller D9 local %+v principals %q/%q", d.LocalResearch, d.Uploader.Principal(), d.Reader.Principal())
	}
	gate := false
	for _, c := range b.Report.Checks {
		gate = gate || (c.Status == "HUMAN_GATE" && strings.Contains(c.Detail, "independent off-VM custody") && strings.Contains(c.Detail, "NOT PROVIDED"))
	}
	if !gate || !strings.Contains(b.Report.Seams["custody"], "NOT independent") {
		t.Fatalf("the report does not say custody is not independent: %+v %q", b.Report.Checks, b.Report.Seams["custody"])
	}
	// The canonical build of the same fixture is unchanged (no local mark).
	g := d9livetest.New(t)
	cb, _ := checkBuild(t, g)
	if cb == nil || cb.Controller.Cfg.D9.LocalResearch != nil || strings.HasPrefix(cb.Controller.Cfg.D9.Uploader.Principal(), productionrun.LocalPrincipalPrefix) {
		t.Fatal("a canonical build carries the local-research mark")
	}
}

func TestC11LocalResearchRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*d9livetest.Fixture)
		want string
	}{
		"custody commands kept": {func(f *d9livetest.Fixture) { localCfg(f); f.Cfg.Custody.Reader.Principal = "someone" }, "run_config"},
		"notice paraphrased":    {func(f *d9livetest.Fixture) { localCfg(f); f.Cfg.LocalResearch.Notice = "local research" }, "run_config"},
		"other schema":          {func(f *d9livetest.Fixture) { localCfg(f); f.Cfg.LocalResearch.Schema = "arena.d9.local-research.v2" }, "run_config"},
		"custody root relative": {func(f *d9livetest.Fixture) { localCfg(f); f.Cfg.LocalResearch.CustodyRoot = "custody" }, "run_config"},
		"custody root in the production root": {func(f *d9livetest.Fixture) {
			localCfg(f)
			f.Cfg.LocalResearch.CustodyRoot = filepath.Join(f.Cfg.Root, "custody")
		}, "run_config"},
		"custody root not 0700": {func(f *d9livetest.Fixture) {
			localCfg(f)
			_ = os.Chmod(f.Cfg.LocalResearch.CustodyRoot, 0o755)
		}, "local_research"},
		"canonical with local principals": {func(f *d9livetest.Fixture) {
			f.Cfg.Custody.Uploader.Principal = productionrun.LocalUploaderPrincipal
		}, "run_config"},
	} {
		f := d9livetest.New(t)
		c.edit(f)
		b, err := checkBuild(t, f)
		if !errors.Is(err, d9live.ErrRefused) {
			t.Fatalf("%s accepted", name)
		}
		checkStatus(t, b, c.want, "REFUSED")
	}
}

func TestC11LocalCustodianNoClobberAndFreshRead(t *testing.T) {
	root := t.TempDir()
	_ = os.Chmod(root, 0o700)
	src := filepath.Join(t.TempDir(), "obj")
	body := []byte("sealed object bytes")
	_ = os.WriteFile(src, body, 0o600)
	s := sha256.Sum256(body)
	sha := hex.EncodeToString(s[:])
	u, r := d9live.LocalUploader{Root: root}, d9live.LocalReader{Root: root}
	ctx := context.Background()
	if err := u.Put(ctx, "camp/P000001/episode/a.json", src, int64(len(body)), sha); err != nil {
		t.Fatal(err)
	}
	if err := u.Put(ctx, "camp/P000001/episode/a.json", src, int64(len(body)), sha); err == nil {
		t.Fatal("an existing object was replaced (no clobber)")
	}
	rc, err := r.Open(ctx, "camp/P000001/episode/a.json")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != string(body) {
		t.Fatalf("read back %q", got)
	}
	if err := u.Put(ctx, "camp/P000001/episode/b.json", src, int64(len(body)), strings.Repeat("0", 64)); err == nil {
		t.Fatal("a sha mismatch was stored")
	}
	if _, err := os.Stat(filepath.Join(root, "camp/P000001/episode/b.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a mismatched object reads back under its key")
	}
	if _, err := os.Stat(filepath.Join(root, "camp/P000001/episode/b.json.bad.1")); err != nil {
		t.Fatalf("the bad copy was not kept as evidence: %v", err)
	}
	// A second bad copy never overwrites the first.
	if err := u.Put(ctx, "camp/P000001/episode/b.json", src, int64(len(body)), strings.Repeat("0", 64)); err == nil {
		t.Fatal("a sha mismatch was stored")
	}
	if _, err := os.Stat(filepath.Join(root, "camp/P000001/episode/b.json.bad.2")); err != nil {
		t.Fatalf("the second bad copy overwrote the first: %v", err)
	}
	// A symlinked directory under the root, a symlinked root and a missing
	// root are refused.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "camp", "link")); err != nil {
		t.Fatal(err)
	}
	if err := u.Put(ctx, "camp/link/x.json", src, int64(len(body)), sha); err == nil {
		t.Fatal("a write through a symlinked directory was accepted")
	}
	lroot := filepath.Join(t.TempDir(), "lroot")
	_ = os.Symlink(root, lroot)
	if err := (d9live.LocalUploader{Root: lroot}).Put(ctx, "camp/y.json", src, int64(len(body)), sha); err == nil {
		t.Fatal("a symlinked custody root was accepted")
	}
	if err := (d9live.LocalUploader{Root: filepath.Join(t.TempDir(), "absent")}).Put(ctx, "camp/y.json", src, int64(len(body)), sha); err == nil {
		t.Fatal("a missing custody root was created")
	}
	for _, k := range []string{"../escape", "/abs", "a/../../x", "", "a/./b"} {
		if err := u.Put(ctx, k, src, int64(len(body)), sha); err == nil {
			t.Fatalf("key %q accepted", k)
		}
		if _, err := r.Open(ctx, k); err == nil {
			t.Fatalf("read key %q accepted", k)
		}
	}
}

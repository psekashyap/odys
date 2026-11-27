package d9live_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// C12 local custody with the case-and-episode-scoped keys, on the real
// local custodian: distinct cases with identical slot numbers, concurrent
// and interrupted attempts, and deliberate key collisions. Local custody is
// still local VM storage, never independent off-VM custody.

func sealedTree(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, sha, err := custody.SealSlot(dir)
	if err != nil {
		t.Fatal(err)
	}

	return dir, sha
}

func custodyRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	_ = os.Chmod(root, 0o700)

	return root
}

func readKey(t *testing.T, root, key string) string {
	t.Helper()
	rc, err := (d9live.LocalReader{Root: root}).Open(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)

	return string(b)
}

func TestC12DistinctCasesWithTheSameSlotNumbersNeverCollide(t *testing.T) {
	root := custodyRoot(t)
	up, rd := d9live.LocalUploader{Root: root}, d9live.LocalReader{Root: root}
	ctx := context.Background()
	const prefix, campaign = "day9-private/local-research-v1/evaluator", "D9_MULTISEED_PILOT_V1"
	dirA, shaA := sealedTree(t, map[string]string{"a.json": "case A slot 1"})
	dirB, shaB := sealedTree(t, map[string]string{"a.json": "case B slot 1"})
	kA, _ := productionrun.CustodyKeyBase(prefix, campaign, "lr-case-p24", 1, "ep-5e00019c5e5e5e5e5e5e")
	kB, _ := productionrun.CustodyKeyBase(prefix, campaign, "lr-case-p25", 1, "ep-0123456789abcdef0123")
	for _, u := range []struct{ dir, sha, key string }{{dirA, shaA, kA}, {dirB, shaB, kB}} {
		if v := custody.UploadSealed(ctx, up, rd, u.dir, u.sha, u.key+"/episode"); !v.OK() {
			t.Fatalf("%s: %v", u.key, v.Reasons)
		}
	}
	if readKey(t, root, kA+"/episode/a.json") != "case A slot 1" || readKey(t, root, kB+"/episode/a.json") != "case B slot 1" {
		t.Fatal("cross-case content")
	}
	// The C11 layout (<prefix>/<campaign>/<P000001>) of the second case
	// would have collided with the first: refused, never overwritten.
	old := prefix + "/" + campaign + "/P000001"
	if v := custody.UploadSealed(ctx, up, rd, dirA, shaA, old+"/episode"); !v.OK() {
		t.Fatal(v.Reasons)
	}
	if v := custody.UploadSealed(ctx, up, rd, dirB, shaB, old+"/episode"); v.OK() {
		t.Fatal("a colliding key was accepted")
	}
	if readKey(t, root, old+"/episode/a.json") != "case A slot 1" {
		t.Fatal("the colliding upload replaced the first object")
	}
}

func TestC12ConcurrentWritersOfOneKeyExactlyOneWins(t *testing.T) {
	root := custodyRoot(t)
	up := d9live.LocalUploader{Root: root}
	key := "camp/lr-case-p24/P000001/ep-1/episode/x.json"
	var wg sync.WaitGroup
	results := make([]error, 16)
	bodies := make([]string, 16)
	for i := range results {
		src := filepath.Join(t.TempDir(), "x")
		bodies[i] = "writer " + string(rune('a'+i))
		_ = os.WriteFile(src, []byte(bodies[i]), 0o600)
		s := sha256.Sum256([]byte(bodies[i]))
		wg.Add(1)
		go func(i int, src, sha string) {
			defer wg.Done()
			results[i] = up.Put(context.Background(), key, src, int64(len(bodies[i])), sha)
		}(i, src, hex.EncodeToString(s[:]))
	}
	wg.Wait()
	won := -1
	for i, err := range results {
		if err == nil {
			if won >= 0 {
				t.Fatalf("writers %d and %d both succeeded", won, i)
			}
			won = i
		}
	}
	if won < 0 || readKey(t, root, key) != bodies[won] {
		t.Fatalf("winner %d, object %q", won, readKey(t, root, key))
	}
}

// An upload interrupted after some objects are durable cannot be resumed
// over them: the retry is refused at the first existing key (the slot stops
// C02 for a human), and every durable object is unchanged.
func TestC12InterruptedUploadIsNeverClobbered(t *testing.T) {
	root := custodyRoot(t)
	ctx := context.Background()
	dir, sha := sealedTree(t, map[string]string{"a.json": "A", "b.json": "B", "c.json": "C"})
	prefix := "camp/lr-case-p24/P000001/ep-1/episode"
	// Interrupt: the writer fails on the second object.
	fail := failAfter{LocalUploader: d9live.LocalUploader{Root: root}, n: 1}
	if v := custody.UploadSealed(ctx, &fail, d9live.LocalReader{Root: root}, dir, sha, prefix); v.OK() {
		t.Fatal("the interrupted upload reported OK")
	}
	before := readKey(t, root, prefix+"/a.json")
	v := custody.UploadSealed(ctx, d9live.LocalUploader{Root: root}, d9live.LocalReader{Root: root}, dir, sha, prefix)
	if v.OK() || v.RuleID != custody.RuleReadbackFailed {
		t.Fatalf("a retry over durable objects was accepted: %+v", v)
	}
	if readKey(t, root, prefix+"/a.json") != before {
		t.Fatal("a durable object changed")
	}
}

type failAfter struct {
	d9live.LocalUploader
	n, done int
}

func (f *failAfter) Put(ctx context.Context, key, local string, size int64, sha string) error {
	if f.done >= f.n {
		return io.ErrUnexpectedEOF
	}
	f.done++

	return f.LocalUploader.Put(ctx, key, local, size, sha)
}

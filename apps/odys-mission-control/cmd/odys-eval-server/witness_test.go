package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
)

// TestWitnessSubcommand: `odys-eval-server witness` writes the continuity
// witness of a cleanly stopped store (0640, atomically), refuses a store
// that did not stop cleanly or has no genesis, and needs both flags. The
// witness is what `--session-witness` later checks; it is meant to run as
// root after a clean stop.
func TestWitnessSubcommand(t *testing.T) {
	dir := t.TempDir()
	key, store, out := filepath.Join(dir, "k"), filepath.Join(dir, "revoked"), filepath.Join(dir, "witness.json")
	if err := authz.NewKeyFile(key); err != nil {
		t.Fatal(err)
	}
	k, err := authz.LoadKey(key)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	if err := k.OpenStore(store, t0, authz.StoreOptions{Reset: true}); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	// a store still owned by a running process has not stopped cleanly
	if err := run([]string{"witness", "--revocation-file", store, "--out", out}, &errb, &errb); err == nil || !strings.Contains(err.Error(), "did not stop cleanly") {
		t.Fatalf("witness of a running store: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a refused witness left a file")
	}
	if err := k.Close(t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := run([]string{"witness", "--revocation-file", store, "--out", out}, &stdout, &errb); err != nil {
		t.Fatalf("witness: %v %s", err, errb.String())
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Mode().Perm() != 0o640 || !strings.Contains(stdout.String(), "witness written") {
		t.Fatalf("witness file: %v %v %q", fi, err, stdout.String())
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), `"schema":"`+authz.WitnessSchema+`"`) || !strings.Contains(string(b), `"head_sha256":"`) {
		t.Fatalf("witness content: %s", b)
	}
	// the witness lets the sessions of a clean stop survive the next start (as root)
	if os.Getuid() == 0 {
		k2, _ := authz.LoadKey(key)
		if err := k2.OpenStore(store, t0.Add(2*time.Second), authz.StoreOptions{Witness: out}); err != nil {
			t.Fatal(err)
		}
		if k2.CutoffReason() != "" {
			t.Fatalf("a matching witness still cut off: %q", k2.CutoffReason())
		}
		_ = k2.Close(t0.Add(3 * time.Second))
	}
	// flags
	for _, args := range [][]string{{"witness"}, {"witness", "--revocation-file", store}, {"witness", "--out", out}} {
		if err := run(args, &errb, &errb); err == nil || !strings.Contains(err.Error(), "required") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// a legacy (unbound) store has no genesis: no witness
	legacy := filepath.Join(dir, "legacy")
	_ = os.WriteFile(legacy, []byte(`{"start_ms":1}`+"\n"+`{"clean_shutdown_ms":2}`+"\n"), 0o600)
	if err := run([]string{"witness", "--revocation-file", legacy, "--out", filepath.Join(dir, "w2")}, &errb, &errb); err == nil || !strings.Contains(err.Error(), "genesis") {
		t.Fatalf("legacy store: %v", err)
	}
	// --session-witness without a store is refused at serve time
	if err := run([]string{"serve", "--bundle", dir, "--key-file", key, "--session-witness", out, "--addr", "127.0.0.2:0"}, &errb, &errb); err == nil || !strings.Contains(err.Error(), "--session-witness needs --revocation-file") {
		t.Fatalf("witness without a store: %v", err)
	}
}

// TestWitnessRefusesSymlinkedStore (RB9, F-8): the witness command reads
// the store through a descriptor that follows no symlink. A symlink at
// --revocation-file, even one pointing at a valid cleanly stopped store, is
// refused with the kernel's no-follow error, and no witness file is left.
// The semantics matter, not the wording: the pre-RB9 code (Lstat, then
// ReadFile) refused a symlink with "is not a regular file" while still
// following links on the read; only an error that is ELOOP (errors.Is, the
// kernel's answer to O_NOFOLLOW on a link) proves the no-follow descriptor
// is in use. O_NOFOLLOW governs the final path component only: a symlinked
// parent directory is followed by the kernel, which is why the witness's
// own directory is custody-checked by checkWitness, not by this open.
func TestWitnessRefusesSymlinkedStore(t *testing.T) {
	dir := t.TempDir()
	key, store := filepath.Join(dir, "k"), filepath.Join(dir, "revoked")
	if err := authz.NewKeyFile(key); err != nil {
		t.Fatal(err)
	}
	k, err := authz.LoadKey(key)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	if err := k.OpenStore(store, t0, authz.StoreOptions{Reset: true}); err != nil {
		t.Fatal(err)
	}
	if err := k.Close(t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	// control: the real path is witnessed
	if err := run([]string{"witness", "--revocation-file", store, "--out", filepath.Join(dir, "w-real.json")}, &out, &errb); err != nil {
		t.Fatalf("witness of the real store: %v %s", err, errb.String())
	}
	for name, target := range map[string]string{"link to a valid store": store, "dangling link": filepath.Join(dir, "missing")} {
		link := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		witness := filepath.Join(dir, "w-"+strings.ReplaceAll(name, " ", "-")+".json")
		err := run([]string{"witness", "--revocation-file", link, "--out", witness}, &out, &errb)
		if !errors.Is(err, authz.ErrRevocationStore) || !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("%s: %v, want ErrRevocationStore carrying ELOOP (the kernel's no-follow refusal)", name, err)
		}
		if _, err := os.Lstat(witness); err == nil {
			t.Fatalf("%s: a refused witness left a file", name)
		}
	}
	// control: an absent store is refused for its own reason (ENOENT), never mistaken for the no-follow refusal
	err = run([]string{"witness", "--revocation-file", filepath.Join(dir, "absent"), "--out", filepath.Join(dir, "w-absent.json")}, &out, &errb)
	if !errors.Is(err, authz.ErrRevocationStore) || errors.Is(err, syscall.ELOOP) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent store: %v, want ErrRevocationStore carrying ENOENT, not ELOOP", err)
	}
}

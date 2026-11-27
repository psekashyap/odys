package authz

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Revocation persistence (odys.revocation-store.v1).
//
// Every start of the evaluator server revokes every session issued before
// it (the restart cutoff): a restart signs everyone out, and no deleted,
// emptied, swapped, truncated or rolled-back store can revive a signed-out
// session, because the store never extends validity. The store carries the
// revocations and cutoffs of the current run durably, so a sign-out is
// reported only once it is on disk, and a crash or a failed persistence
// never leaves a session alive that was meant to be dead.
//
// Continuity across a clean restart (sessions surviving) exists only with a
// witness: a root-owned file the evaluator account cannot write, holding
// the store's id and the digest of its content at the last clean stop
// (odys-eval-server witness). A store whose head matches its witness is
// continued; any other store, witness or none, gets the restart cutoff.
//
// The store is an append-only log of JSON records, one per line, each
// bound to the store and to its predecessor:
//
//	{"schema":"odys.revocation-store.v1","store_id":…,"kid":…,"mac":…}  genesis, first line only
//	{"not_before_ms":…,"kid":…,"mac":…}      every session issued at or before it is revoked
//	{"nonce":…,"exp":…,"kid":…,"mac":…}      a revoked session (until exp)
//	{"start_ms":…,"kid":…,"mac":…}           a process started on this store
//	{"clean_shutdown_ms":…,"kid":…,"mac":…}  that process stopped with every revocation persisted
//	{"rotation_ms":…,"prev_kid":…,"kid":…,"mac":…}  the previous key was retired to verify-only at that instant
//
// mac = hex(HMAC-SHA256(K[kid], previous mac + "\n" + record without mac)),
// K[kid] = HKDF-SHA256(ikm = session key kid, salt = store_id,
// info = StoreSchema). A record signed by an unknown key, a broken chain, a
// missing genesis or a store of another id is unbound and refused; so is a
// missing or empty store, unless --reset-sessions creates a fresh one with
// a cutoff at now. One process at a time owns a store (an exclusive lock on
// <store>.lock).
const StoreSchema = "odys.revocation-store.v1"

// WitnessSchema is the root-owned continuity witness.
const WitnessSchema = "odys.session-witness.v1"

type revRecord struct {
	Schema          string `json:"schema,omitempty"`
	StoreID         string `json:"store_id,omitempty"`
	Nonce           string `json:"nonce,omitempty"`
	Exp             int64  `json:"exp,omitempty"`
	NotBeforeMs     int64  `json:"not_before_ms,omitempty"`
	StartMs         int64  `json:"start_ms,omitempty"`
	CleanShutdownMs int64  `json:"clean_shutdown_ms,omitempty"`
	RotationMs      int64  `json:"rotation_ms,omitempty"`
	PrevKeyID       string `json:"prev_kid,omitempty"`
	KeyID           string `json:"kid"`
	MAC             string `json:"mac,omitempty"`
}

func (r revRecord) kinds() int {
	n := 0
	for _, set := range []bool{r.Schema != "" || r.StoreID != "", r.Nonce != "" || r.Exp != 0, r.NotBeforeMs != 0, r.StartMs != 0,
		r.CleanShutdownMs != 0, r.RotationMs != 0 || r.PrevKeyID != ""} {
		if set {
			n++
		}
	}

	return n
}

// ErrRevocationStore reports an unusable revocation file.
var ErrRevocationStore = errors.New("authz: revocation file refused")

// StoreOptions configure OpenStore.
type StoreOptions struct {
	// Reset creates a fresh store (new id, cutoff at now) when the store is
	// missing, empty or unbound; without it those refuse startup.
	Reset bool
	// Witness is the root-owned continuity witness (optional). Sessions
	// survive this start only if the store's head matches it.
	Witness string
}

func checkStoreFile(fi os.FileInfo, path string) error {
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s must be a regular file accessible to its owner only", ErrRevocationStore, path)
	}

	return nil
}

func openOwnerOnly(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRevocationStore, err)
	}
	fi, err := f.Stat()
	if err == nil {
		err = checkStoreFile(fi, path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}

	return f, nil
}

// macKey derives the store MAC key of a session key.
func macKey(sessionKey []byte, storeID string) []byte {
	k, err := hkdf.Key(sha256.New, sessionKey, []byte(storeID), StoreSchema, 32)
	if err != nil {
		panic(err) // fixed, valid parameters
	}

	return k
}

// recordMAC binds r (without its mac) to the store and to prev.
func recordMAC(key []byte, prev string, r revRecord) string {
	r.MAC = ""
	b, _ := json.Marshal(r)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(prev))
	m.Write([]byte("\n"))
	m.Write(b)

	return hex.EncodeToString(m.Sum(nil))
}

// keyByID is a loaded key (current or verify-only) by id.
func (k *Keyring) keyByID(id string) ([]byte, bool) {
	for _, v := range k.verify {
		if v.id == id {
			return v.key, true
		}
	}

	return nil, false
}

// OpenStore takes exclusive ownership of the revocation store at path,
// verifies it, applies the restart cutoff (or continues it under a matching
// witness), records this start durably and persists every cutoff before
// returning. See the package comment for what refuses.
func (k *Keyring) OpenStore(path string, now time.Time, o StoreOptions) error {
	lock, err := openOwnerOnly(path+".lock", os.O_RDWR)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return fmt.Errorf("%w: another process owns %s (%v)", ErrRevocationStore, path, err)
	}
	fail := func(err error) error {
		lock.Close()

		return err
	}
	f, err := openOwnerOnly(path, os.O_RDWR|os.O_APPEND) // appends go to the end, after a truncation too
	if err != nil {
		return fail(err)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return fail(fmt.Errorf("%w: %v", ErrRevocationStore, err))
	}
	// a torn final record (no newline) is the trace of a crash: drop it and
	// treat the previous run as unclean
	torn := false
	if i := bytes.LastIndexByte(raw, '\n'); i < len(raw)-1 {
		torn = true
		raw = raw[:i+1]
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.store, k.storePath, k.storeLock, k.dirty, k.startMs = f, path, lock, false, now.UnixMilli()
	reset := func(why string) error {
		if !o.Reset {
			k.store, k.storeLock = nil, nil
			f.Close()
			return fail(fmt.Errorf("%w: %s %s; --reset-sessions creates a fresh store (every earlier session is revoked)", ErrRevocationStore, path, why))
		}
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return fail(err)
		}
		if err := f.Truncate(0); err != nil {
			return fail(fmt.Errorf("%w: %v", ErrRevocationStore, err))
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fail(fmt.Errorf("%w: %v", ErrRevocationStore, err))
		}
		k.storeID, k.chain = hex.EncodeToString(id[:]), ""
		k.notBefore = max(k.notBefore, now.UnixMilli())
		k.cutoffReason = "fresh store: the previous one " + why
		for _, r := range []revRecord{{Schema: StoreSchema, StoreID: k.storeID}, {NotBeforeMs: k.notBefore}, {StartMs: now.UnixMilli()}} {
			if err := k.appendLocked(r); err != nil {
				return fail(fmt.Errorf("%w: cannot create the store: %v", ErrRevocationStore, err))
			}
		}

		return k.rotateLocked(now)
	}
	if len(raw) == 0 {
		return reset("is missing or empty")
	}
	if torn {
		if err := f.Truncate(int64(len(raw))); err != nil {
			f.Close()
			return fail(fmt.Errorf("%w: %v", ErrRevocationStore, err))
		}
	}
	// verify the chain
	var (
		prev     string
		last     revRecord
		notBef   int64
		revoked  = map[string]int64{}
		rotation = map[string]int64{}
		retired  bool // some record was written under a key that is not the current one
	)
	lines := bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
	for i, line := range lines {
		var r revRecord
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil || r.kinds() != 1 || (r.Nonce == "") != (r.Exp == 0) || r.KeyID == "" || r.MAC == "" {
			return reset(fmt.Sprintf("line %d is malformed", i+1))
		}
		if i == 0 {
			if r.Schema != StoreSchema || len(r.StoreID) != 32 || !isHex(r.StoreID) {
				return reset("has no genesis record")
			}
			k.storeID = r.StoreID
		} else if r.Schema != "" || r.StoreID != "" {
			return reset(fmt.Sprintf("line %d repeats the genesis", i+1))
		}
		key, ok := k.keyByID(r.KeyID)
		if !ok {
			return reset(fmt.Sprintf("line %d was written under an unknown session key", i+1))
		}
		if r.KeyID != k.current.id {
			retired = true
		}
		if !hmac.Equal([]byte(r.MAC), []byte(recordMAC(macKey(key, k.storeID), prev, r))) {
			return reset(fmt.Sprintf("line %d breaks the chain", i+1))
		}
		prev = r.MAC
		switch {
		case r.NotBeforeMs != 0:
			notBef = max(notBef, r.NotBeforeMs)
		case r.Nonce != "" && r.Exp > now.Unix():
			revoked[r.Nonce] = r.Exp
		case r.RotationMs != 0:
			rotation[r.PrevKeyID] = r.RotationMs
		}
		last = r
	}
	k.chain = prev
	k.notBefore = max(k.notBefore, notBef)
	for n, e := range revoked {
		k.revoked[n] = e
	}
	for id, ms := range rotation {
		k.rotations[id] = ms
	}
	// the restart cutoff: every session issued before this start is revoked,
	// unless a matching witness vouches for a clean, unchanged store
	cutoff := true
	reason := "restart"
	if o.Witness != "" {
		switch err := checkWitness(o.Witness, k.storeID, raw, f); {
		case err != nil:
			reason = "witness: " + err.Error()
		case torn || last.CleanShutdownMs == 0:
			reason = "the previous run did not stop cleanly"
		default:
			cutoff, reason = false, ""
		}
	}
	if cutoff {
		k.notBefore = max(k.notBefore, now.UnixMilli())
	}
	k.cutoffReason = reason
	if cutoff || torn {
		if err := k.appendLocked(revRecord{NotBeforeMs: k.notBefore}); err != nil {
			k.store, k.storeLock = nil, nil
			f.Close()
			return fail(fmt.Errorf("%w: cannot record the cutoff: %v", ErrRevocationStore, err))
		}
	}
	if err := k.appendLocked(revRecord{StartMs: now.UnixMilli()}); err != nil {
		k.store, k.storeLock = nil, nil
		f.Close()
		return fail(fmt.Errorf("%w: cannot record this start: %v", ErrRevocationStore, err))
	}
	if err := k.rotateLocked(now); err != nil {
		k.store, k.storeLock = nil, nil
		f.Close()
		return fail(err)
	}
	// after a rotation the whole chain is rewritten under the current key
	// (same store id, same content), so the next start no longer needs the
	// retired key to verify the store
	if retired {
		if err := k.compactLocked(); err != nil {
			if k.store != nil {
				k.store.Close()
			}
			k.store, k.storeLock = nil, nil
			return fail(fmt.Errorf("%w: cannot rewrite the store under the current key: %v", ErrRevocationStore, err))
		}
	}

	return nil
}

// CutoffReason says why this start revoked earlier sessions ("" when a
// witness continued them).
func (k *Keyring) CutoffReason() string {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.cutoffReason
}

// rotateLocked records the retirement of every verify-only key that has no
// rotation record yet: tokens it signed are accepted only if issued before
// now, and only until MaxTTL after now. A rotation record that cannot be
// written is an error (the run would otherwise lose the window at the next
// start). k.mu is held.
func (k *Keyring) rotateLocked(now time.Time) error {
	for _, v := range k.verify {
		if v.id == k.current.id {
			continue
		}
		if _, ok := k.rotations[v.id]; ok {
			continue
		}
		k.rotations[v.id] = now.UnixMilli()
		if err := k.appendLocked(revRecord{RotationMs: now.UnixMilli(), PrevKeyID: v.id}); err != nil {
			k.dirty = true

			return fmt.Errorf("%w: cannot record the key rotation: %v", ErrRevocationStore, err)
		}
	}

	return nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)

	return err == nil
}

// Witness is the root-owned continuity record of a store.
type Witness struct {
	Schema     string `json:"schema"`
	StoreID    string `json:"store_id"`
	HeadSHA256 string `json:"head_sha256"`
	Records    int    `json:"records"`
}

// checkWitness refuses a witness the evaluator account could have written
// (not owned by root, or writable by group or others, or in a directory
// that is), one for another store, one whose head is not the store's
// current content, and one older than the store: the store's change time
// (which no unprivileged account can set back) must not be later than the
// witness's, so a store truncated or rewritten after root wrote the witness
// is never continued under it, even when its bytes equal the witnessed
// ones again.
func checkWitness(path, storeID string, raw []byte, store *os.File) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return errors.New("not a regular file")
	case !ok || st.Uid != 0:
		return errors.New("not owned by root")
	case fi.Mode().Perm()&0o022 != 0:
		return errors.New("writable by group or others")
	case fi.Size() > 4096:
		return errors.New("too large")
	}
	if pfi, err := os.Lstat(filepath.Dir(path)); err != nil {
		return err
	} else if pst, ok := pfi.Sys().(*syscall.Stat_t); !ok || pst.Uid != 0 || pfi.Mode().Perm()&0o022 != 0 || !pfi.IsDir() {
		return errors.New("its directory is not a root-owned directory unwritable by group and others")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var w Witness
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil || w.Schema != WitnessSchema {
		return errors.New("not a " + WitnessSchema + " record")
	}
	sum := sha256.Sum256(raw)
	switch {
	case w.StoreID != storeID:
		return errors.New("for another store")
	case w.HeadSHA256 != hex.EncodeToString(sum[:]):
		return errors.New("the store has changed since the witness was written")
	}
	// the bytes match; they must also be the bytes root witnessed, not a
	// later rewrite of them (RB1): the store's change time cannot be later
	sfi, err := store.Stat()
	if err != nil {
		return err
	}
	if sst, ok := sfi.Sys().(*syscall.Stat_t); !ok || sst.Ctim.Sec > st.Ctim.Sec || (sst.Ctim.Sec == st.Ctim.Sec && sst.Ctim.Nsec > st.Ctim.Nsec) {
		return errors.New("the store was changed after the witness was written")
	}

	return nil
}

// WriteWitness reads the store at path (a store this process does not own)
// and writes its witness to out (0640, atomically). It is meant to run as
// root after a clean stop: the evaluator account must never be able to
// write the witness.
func WriteWitness(path, out string) error {
	// the store is read through a descriptor opened without following a
	// symlink and checked on that descriptor (root runs this)
	sf, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		// the kernel's error stays in the chain (F-8): a symlink is ELOOP, which errors.Is can test, not a wording
		return fmt.Errorf("%w: %w", ErrRevocationStore, err)
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrRevocationStore, path)
	}
	raw, err := io.ReadAll(io.LimitReader(sf, 64<<20))
	if err != nil {
		return err
	}
	lines := bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
	var genesis revRecord
	if len(raw) == 0 || json.Unmarshal(lines[0], &genesis) != nil || genesis.Schema != StoreSchema || len(genesis.StoreID) != 32 {
		return fmt.Errorf("%w: %s has no genesis record", ErrRevocationStore, path)
	}
	if bytes.LastIndexByte(raw, '\n') != len(raw)-1 {
		return fmt.Errorf("%w: %s ends in a torn record; it did not stop cleanly", ErrRevocationStore, path)
	}
	var last revRecord
	if json.Unmarshal(lines[len(lines)-1], &last) != nil || last.CleanShutdownMs == 0 {
		return fmt.Errorf("%w: %s did not stop cleanly; no witness is written", ErrRevocationStore, path)
	}
	sum := sha256.Sum256(raw)
	w := Witness{Schema: WitnessSchema, StoreID: genesis.StoreID, HeadSHA256: hex.EncodeToString(sum[:]), Records: len(lines)}
	b, _ := json.Marshal(w)
	tmp, err := os.CreateTemp(filepath.Dir(out), ".witness-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(b, '\n'))
	if werr == nil {
		werr = tmp.Chmod(0o640)
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), out)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}

	return werr
}

// Close ends this process's ownership of the store after a clean shutdown
// (every request finished). Only a run in which every revocation was
// persisted records a clean shutdown; otherwise the next start revokes
// every earlier session (which, without a witness, it does anyway).
func (k *Keyring) Close(now time.Time) error { return k.close(now, true) }

// CloseUnclean ends ownership after an incomplete shutdown (a timed-out
// drain, an unexpected end of serving): no clean-shutdown record is
// written.
func (k *Keyring) CloseUnclean(now time.Time) error { return k.close(now, false) }

func (k *Keyring) close(now time.Time, clean bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	// from here on no revocation can be persisted: Revoke fails closed
	k.closed = true
	if k.storeLock != nil && k.store == nil { // the store handle was lost (a failed compaction): release the lock
		k.storeLock.Close()
		k.storeLock = nil
	}
	if k.store == nil {
		return nil
	}
	var err error
	if clean && !k.dirty {
		err = k.appendLocked(revRecord{CleanShutdownMs: now.UnixMilli()})
	}
	k.store.Close()
	k.storeLock.Close()
	k.store, k.storeLock = nil, nil

	return err
}

// errStoreUnavailable reports a revocation file this process can no longer
// write (closed at shutdown, or lost after a failed compaction).
var errStoreUnavailable = errors.New("authz: revocation file is closed or unavailable")

// appendLocked writes r durably, chained to its predecessor and bound to the
// store under the current key. k.mu is held.
func (k *Keyring) appendLocked(r revRecord) error {
	if k.store == nil {
		if k.storePath == "" {
			return nil // no store configured: a restart revokes every session
		}

		return errStoreUnavailable
	}
	r.KeyID = k.current.id
	r.MAC = recordMAC(macKey(k.current.key, k.storeID), k.chain, r)
	b, _ := json.Marshal(r)
	if _, err := k.store.Write(append(b, '\n')); err != nil {
		return err
	}
	if err := k.store.Sync(); err != nil {
		return err
	}
	k.chain = r.MAC

	return nil
}

// compactLocked rewrites the store (atomically: temp file, fsync, rename,
// directory fsync) as a fresh chain under the current key: genesis, the
// not-before mark, the unexpired revocations, the rotations and this run's
// start. k.mu is held.
func (k *Keyring) compactLocked() error {
	if k.store == nil {
		if k.storePath == "" {
			return nil
		}

		return errStoreUnavailable
	}
	tmp, err := os.CreateTemp(filepath.Dir(k.storePath), ".revoked-*")
	if err != nil {
		return err
	}
	records := []revRecord{{Schema: StoreSchema, StoreID: k.storeID}, {NotBeforeMs: k.notBefore}}
	for n, e := range k.revoked {
		records = append(records, revRecord{Nonce: n, Exp: e})
	}
	for id, ms := range k.rotations {
		records = append(records, revRecord{RotationMs: ms, PrevKeyID: id})
	}
	records = append(records, revRecord{StartMs: k.startMs})
	var buf bytes.Buffer
	chain := ""
	mk := macKey(k.current.key, k.storeID)
	for _, r := range records {
		r.KeyID = k.current.id
		r.MAC = recordMAC(mk, chain, r)
		chain = r.MAC
		b, _ := json.Marshal(r)
		buf.Write(append(b, '\n'))
	}
	_, werr := tmp.Write(buf.Bytes())
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), k.storePath)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return werr
	}
	if d, err := os.Open(filepath.Dir(k.storePath)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	k.store.Close()
	k.store, err = os.OpenFile(k.storePath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		k.chain = chain
	}

	return err
}

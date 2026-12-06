package calibration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// There is no compiled-in registry root (D9-010). The root is a sealed input
// (RegistrySpec, registry_root.go) checked against protected historical
// state. Within one sealed root, attempts are consumed per authority and
// family; choosing a new root is choosing a new sealed input.

func hexDigest(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }

type RegistryEvent struct {
	Sequence int            `json:"sequence"`
	Previous string         `json:"previous_sha256"`
	State    string         `json:"state"`
	Binding  AttemptBinding `json:"binding"`
	At       time.Time      `json:"at"`
	Result   *RungResult    `json:"result,omitempty"`
}

// Head is the registry's replayed head: the number of events and the
// sha256 of the last event file ("" when there is none).
type Head struct {
	Sequence int    `json:"sequence"`
	SHA256   string `json:"sha256"`
}

// headFile is rewritten atomically after every append. A registry whose
// events replay to fewer events than its HEAD records had an entry deleted
// (H02 / O3D B07) and is refused; it is never treated as fresh.
const headFile = "HEAD"

type Registry struct {
	dir    string
	lock   *os.File
	Events []RegistryEvent
	head   string
	plan   Plan
	build  Build
}

// Head returns the replayed head. A caller with its own durable ledger
// records it after every Append and passes it back as RegistrySpec.ExpectHead.
func (r *Registry) Head() Head { return Head{Sequence: len(r.Events), SHA256: r.head} }

// OpenRegistry is OpenRegistryAt without an external witness, under the
// default guard (the current user's protected historical roots). root is
// required: an empty root is ErrRegistryRootUnset, never a default.
func OpenRegistry(root string, p Plan, b Build) (*Registry, error) {
	g, err := DefaultRootGuard()
	if err != nil {
		return nil, err
	}
	resolved, err := ResolveRegistryRoot(root, g)
	if err != nil {
		return nil, err
	}

	return openRegistry(resolved, p, b, nil)
}

// openRegistry locks the authority/family, binds the fixed target on first
// use, and replays every append-only record. Partial/tampered/truncated
// records refuse execution; they are never repaired by deleting evidence or
// retrying. root has already been resolved and checked.
func openRegistry(root string, p Plan, b Build, expect *Head) (*Registry, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if b != p.Target.Identity.Build {
		return nil, fmt.Errorf("%w: registry build mismatch", ErrGateA)
	}
	dir := filepath.Join(root, p.AuthoritySHA256, p.Family)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for _, parent := range []string{filepath.Dir(root), root, filepath.Dir(dir), dir} {
		d, e := os.Open(parent)
		if e != nil {
			return nil, e
		}
		e = d.Sync()
		_ = d.Close()
		if e != nil {
			return nil, e
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "LOCK"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: authority/family already owned", ErrGateA)
	}
	r := &Registry{dir: dir, lock: f, plan: p, build: b}
	fail := func(e error) (*Registry, error) { r.Close(); return nil, e }
	binding := p.Binding(0)
	raw, _ := json.Marshal(binding)
	path := filepath.Join(dir, "TARGET.json")
	fresh := false
	if prior, e := os.ReadFile(path); e == nil {
		if string(prior) != string(raw) {
			return fail(fmt.Errorf("%w: authority/family already binds another target/build", ErrGateA))
		}
	} else if !os.IsNotExist(e) {
		return fail(e)
	} else {
		fresh = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fail(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".event" {
			continue
		}
		if fresh {
			return fail(fmt.Errorf("%w: registry events without a target binding", ErrGateA))
		}
		raw, e := os.ReadFile(filepath.Join(dir, entry.Name()))
		if e != nil {
			return fail(e)
		}
		var ev RegistryEvent
		if e = json.Unmarshal(raw, &ev); e != nil {
			return fail(e)
		}
		if entry.Name() != fmt.Sprintf("%08d.event", len(r.Events)+1) || ev.Sequence != len(r.Events)+1 || ev.Previous != r.head || ev.At.IsZero() {
			return fail(fmt.Errorf("%w: registry chain/order invalid", ErrGateA))
		}
		if e = r.check(ev); e != nil {
			return fail(e)
		}
		r.Events = append(r.Events, ev)
		r.head = hexDigest(raw)
	}
	if fresh {
		if _, e := os.Stat(filepath.Join(dir, headFile)); e == nil {
			return fail(fmt.Errorf("%w: registry head without a target binding (deleted entry, H02)", ErrGateA))
		}
		if e := writeExclusive(path, raw); e != nil {
			return fail(e)
		}
		if e := r.writeHead(); e != nil {
			return fail(e)
		}
	} else {
		recorded, e := r.readHead()
		if e != nil {
			return fail(fmt.Errorf("%w: registry head missing or unreadable (deleted entry, H02): %v", ErrGateA, e))
		}
		got := r.Head()
		switch {
		case got == recorded:
		case got.Sequence == recorded.Sequence+1 && r.Events[len(r.Events)-1].Previous == recorded.SHA256:
			// Crash between the exclusive event write and the head update:
			// the event is durable and chained to the recorded head. Roll
			// the head forward; a deletion can only ever shorten the replay.
			if e := r.writeHead(); e != nil {
				return fail(e)
			}
		default:
			return fail(fmt.Errorf("%w: registry replays to %+v but its head records %+v (deleted or truncated entry, H02)", ErrGateA, got, recorded))
		}
	}
	if expect != nil && r.Head() != *expect {
		return fail(fmt.Errorf("%w: registry head %+v is not the externally witnessed head %+v (H02)", ErrGateA, r.Head(), *expect))
	}
	return r, nil
}

func (r *Registry) readHead() (Head, error) {
	raw, err := os.ReadFile(filepath.Join(r.dir, headFile))
	if err != nil {
		return Head{}, err
	}
	var h Head
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return Head{}, err
	}
	if h.Sequence < 0 || (h.Sequence == 0) != (h.SHA256 == "") {
		return Head{}, fmt.Errorf("malformed head %+v", h)
	}
	return h, nil
}

// writeHead atomically replaces HEAD with the replayed head.
func (r *Registry) writeHead() error {
	raw, _ := json.Marshal(r.Head())
	tmp := filepath.Join(r.dir, "."+headFile+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(r.dir, headFile)); err != nil {
		return err
	}
	d, err := os.Open(r.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (r *Registry) Close() {
	if r.lock != nil {
		_ = syscall.Flock(int(r.lock.Fd()), syscall.LOCK_UN)
		_ = r.lock.Close()
		r.lock = nil
	}
}

func writeExclusive(path string, raw []byte) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
	if e != nil {
		return e
	}
	_, e = f.Write(raw)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

func (r *Registry) check(ev RegistryEvent) error {
	i := ev.Binding.RungIndex
	if i < 0 || i >= len(r.plan.Rungs) || !sameBinding(ev.Binding, r.plan.Binding(i)) {
		return fmt.Errorf("%w: registry attempt binding", ErrGateA)
	}
	var last *RegistryEvent
	var prev *RegistryEvent
	var verdict string
	for j := range r.Events {
		e := &r.Events[j]
		if e.Binding.RungIndex == i {
			last = e
			if e.State == "PASS" || e.State == "FAIL" {
				verdict = e.State
			}
		}
		if e.Binding.RungIndex == i-1 {
			prev = e
		}
		if e.State == "PASS" && e.Binding.RungIndex < i {
			return fmt.Errorf("%w: no stronger rung after PASS", ErrGateA)
		}
	}
	if len(r.Events) > 0 && ev.At.Before(r.Events[len(r.Events)-1].At) {
		return fmt.Errorf("%w: registry time reversed", ErrGateA)
	}
	bad := func() error {
		return fmt.Errorf("%w: illegal/consumed rung %d transition to %s", ErrGateA, i, ev.State)
	}
	switch ev.State {
	case "PLANNED":
		if last != nil || i > 0 && (prev == nil || prev.State != "CLEANED") {
			return bad()
		}
	case "STARTED":
		if last == nil || last.State != "PLANNED" {
			return bad()
		}
	case "PASS", "FAIL":
		if last == nil || last.State != "STARTED" || ev.Result == nil {
			return bad()
		}
		checked := EvaluateRung(r.plan, r.build, i, ev.Result.Baseline, ev.Result.ReceiptRaw)
		if checked.Passed != (ev.State == "PASS") || checked.ReceiptSHA256 != ev.Result.ReceiptSHA256 || checked.AttemptReceiptSHA256 != ev.Result.AttemptReceiptSHA256 {
			return bad()
		}
	case "RESTORED":
		if last == nil || (last.State != "PASS" && last.State != "FAIL") || ev.Result == nil {
			return bad()
		}
		checked := EvaluateRung(r.plan, r.build, i, ev.Result.Baseline, ev.Result.ReceiptRaw)
		if !checked.RestorationOK || last.Result == nil || checked.ReceiptSHA256 != last.Result.ReceiptSHA256 || checked.AttemptReceiptSHA256 != last.Result.AttemptReceiptSHA256 {
			return bad()
		}
	case "CLEANED":
		if last == nil || last.State != "RESTORED" || ev.Result == nil || ev.Result.Cleanup == nil || verdict == "" {
			return bad()
		}
		checked := EvaluateRung(r.plan, r.build, i, ev.Result.Baseline, ev.Result.ReceiptRaw)
		if last.Result == nil || checked.ReceiptSHA256 != last.Result.ReceiptSHA256 || checked.AttemptReceiptSHA256 != last.Result.AttemptReceiptSHA256 || ev.Result.Cleanup.State == nil || ev.Result.Baseline == nil || ev.Result.Cleanup.State.PodUID != ev.Result.Baseline.StateBefore.PodUID || !checked.RestorationOK || ev.Result.Cleanup.check(ev.Binding, checked.RestoredAt, false) != nil || ev.Result.Cleanup.RestorationSHA256 != checked.AttemptReceiptSHA256 {
			return bad()
		}
	default:
		return bad()
	}
	return nil
}

func (r *Registry) Append(state string, idx int, result *RungResult) error {
	if idx < 0 || idx >= len(r.plan.Rungs) {
		return fmt.Errorf("%w: registry rung index out of range", ErrGateA)
	}
	ev := RegistryEvent{Sequence: len(r.Events) + 1, Previous: r.head, State: state, Binding: r.plan.Binding(idx), At: time.Now().UTC(), Result: result}
	if err := r.check(ev); err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if err = writeExclusive(filepath.Join(r.dir, fmt.Sprintf("%08d.event", ev.Sequence)), raw); err != nil {
		return err
	}
	// The event is immutable in memory as well as on disk. Later additions
	// to a rung result must not rewrite earlier FAIL/RESTORED history.
	var stored RegistryEvent
	if err = json.Unmarshal(raw, &stored); err != nil {
		return err
	}
	r.Events = append(r.Events, stored)
	r.head = hexDigest(raw)
	return r.writeHead()
}

// Next refuses interrupted STARTED/terminal-but-unclean attempts. Only
// PLANNED without STARTED is resumable. PASS is terminal for the family.
func (r *Registry) Next() (int, error) {
	if len(r.Events) == 0 {
		return 0, nil
	}
	last := r.Events[len(r.Events)-1]
	for _, ev := range r.Events {
		if ev.State == "PASS" {
			return 0, fmt.Errorf("%w: family already passed", ErrGateA)
		}
	}
	if last.State == "PLANNED" {
		return last.Binding.RungIndex, nil
	}
	if last.State == "CLEANED" && last.Binding.RungIndex+1 < len(r.plan.Rungs) {
		return last.Binding.RungIndex + 1, nil
	}
	return 0, fmt.Errorf("%w: interrupted/consumed attempt; no automatic retry", ErrGateA)
}

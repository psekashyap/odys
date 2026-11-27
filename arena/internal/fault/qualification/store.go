package qualification

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// Store is the local qualification artifact directory: one file per
// actuator, <actuator-id>.json, written with the fsseam durable publish.
type Store struct {
	dir string
	fs  fsseam.FS
}

func OpenStore(dir string, fsys fsseam.FS) (*Store, error) {
	if fsys == nil {
		fsys = fsseam.OS{}
	}
	if dir == "" {
		return nil, errors.New("qualification: empty store directory")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := fsseam.MkdirAllDurable(fsys, dir, 0o700); err != nil {
		return nil, err
	}

	return &Store{dir: dir, fs: fsys}, nil
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }

// Path is where the receipt for id lives.
func (s *Store) Path(id string) string { return s.path(id) }

// Record persists an issued receipt. Recording the identical receipt again
// is a no-op; a different receipt for the same actuator is refused (delete
// the old artifact to re-qualify).
func (s *Store) Record(r Receipt) error {
	if !r.issued {
		return ErrNotIssued
	}
	if err := check(r.w); err != nil {
		return err
	}
	data, err := canonical(r.w)
	if err != nil {
		return err
	}
	p := s.path(r.w.ActuatorID)
	if existing, err := s.fs.ReadFile(p); err == nil {
		if bytes.Equal(existing, data) {
			return nil
		}

		return fmt.Errorf("%w: %s", ErrConflictingReceipt, r.w.ActuatorID)
	} else if !fsseam.IsNotExist(err) {
		return err
	}

	return fsseam.Publish(s.fs, s.dir, p, "."+r.w.ActuatorID+".", data)
}

// Rejection is one artifact that did not qualify its actuator.
type Rejection struct {
	File   string
	Reason error
}

// Loaded is the result of reading the store under one binding.
type Loaded struct {
	Qualified map[string]Receipt
	Rejected  []Rejection
}

// QualifiedIDs lists the actuators with a valid receipt, sorted.
func (l Loaded) QualifiedIDs() []string {
	ids := make([]string, 0, len(l.Qualified))
	for id := range l.Qualified {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	return ids
}

var receiptName = regexp.MustCompile(`^(F-[A-Z0-9]+(?:-[A-Z0-9]+)*)\.json$`)

// Load reads every artifact and keeps a receipt only if it is canonical,
// is filed under its own actuator ID, re-validates against the current
// source and is bound to exactly expect. Everything else is reported as a
// rejection; nothing is qualified by a name alone.
func (s *Store) Load(expect Binding) (Loaded, error) {
	if err := expect.Validate(); err != nil {
		return Loaded{}, err
	}
	entries, err := s.fs.ReadDir(s.dir)
	if err != nil {
		return Loaded{}, err
	}
	out := Loaded{Qualified: map[string]Receipt{}}
	reject := func(name string, err error) { out.Rejected = append(out.Rejected, Rejection{File: name, Reason: err}) }
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") { // in-flight publish temps
			continue
		}
		m := receiptName.FindStringSubmatch(name)
		if m == nil || e.IsDir() {
			reject(name, fmt.Errorf("%w: unexpected artifact", ErrInvalidReceipt))

			continue
		}
		data, err := s.fs.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			reject(name, err)

			continue
		}
		r, err := ValidateReceipt(data, m[1], expect)
		if err != nil {
			reject(name, err)

			continue
		}
		out.Qualified[r.ActuatorID()] = r
	}

	return out, nil
}

// NewEpisodeRegistry builds the normal episode registry for a Gate B run
// under expect. It shares its validator and registry constructor with
// AdmitEpisodeReceipt: each F1-F6 actuator is QUALIFIED exactly when Load kept a
// receipt for it, and CONTRACT_VERIFIED otherwise; a provider actuator is
// QUALIFIED exactly when a provider-qualification receipt re-validated, and
// otherwise stays IMPLEMENTED_UNVERIFIED and unreachable from episode plans. Admission itself is the unchanged CP3 EPISODE_PLAN gate.
func NewEpisodeRegistry(s *Store, expect Binding, env actuator.Env) (*fault.Registry, Loaded, error) {
	loaded, err := s.Load(expect)
	if err != nil {
		return nil, Loaded{}, err
	}
	reg, err := episodeRegistry(loaded, env)
	return reg, loaded, err
}

// AdmitEpisodeReceipt performs ordinary EPISODE_PLAN admission without a
// filesystem write or an actuator call. Both it and NewEpisodeRegistry use
// the same canonical validator and registry construction.
func AdmitEpisodeReceipt(data []byte, id string, expect Binding) error {
	r, err := ValidateReceipt(data, id, expect)
	if err != nil {
		return err
	}
	reg, err := episodeRegistry(Loaded{Qualified: map[string]Receipt{id: r}}, actuator.Env{})
	if err != nil {
		return err
	}
	_, err = reg.SelectForEpisode(id)
	return err
}

func episodeRegistry(loaded Loaded, env actuator.Env) (*fault.Registry, error) {
	reg := fault.NewRegistry()
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		if _, ok := loaded.Qualified[d.ID]; ok {
			d.Qualification = fault.Qualified
		}
		if err := reg.Register(d, r.New(env)); err != nil {
			return nil, err
		}
	}
	// Provider actuators stay IMPLEMENTED_UNVERIFIED (reachable only from the
	// opt-in provider-qualification gate) unless a receipt from that gate
	// re-validated, which promotes them exactly like F1-F6.
	for _, r := range actuator.UnverifiedRegistrations() {
		d := r.Descriptor()
		if _, ok := loaded.Qualified[d.ID]; ok {
			d.Qualification = fault.Qualified
		}
		if err := reg.Register(d, r.New(env)); err != nil {
			return nil, err
		}
	}

	return reg, nil
}

// NewFactoryEpisodeRegistry builds the FACTORY episode registry: F1-F6 at
// their declared CONTRACT_VERIFIED state and the provider actuators at
// IMPLEMENTED_UNVERIFIED, under fault.NewFactoryRegistry (GateFactoryEpisode).
// It reads no receipt and promotes nothing: a FACTORY episode makes no
// qualification claim, and the caller (arena-gate factory-run) admits a fault
// only after its direct capability, parameter, target, binding and duration
// checks. Provider actuators stay unreachable from FACTORY episode plans
// unless the operator opted in to that exact ID (optIns).
func NewFactoryEpisodeRegistry(env actuator.Env, optIns ...fault.OperatorOptIn) (*fault.Registry, error) {
	reg := fault.NewFactoryRegistry(optIns...)
	for _, rs := range [][]actuator.Registration{actuator.Registrations(), actuator.UnverifiedRegistrations()} {
		for _, r := range rs {
			if err := reg.Register(r.Descriptor(), r.New(env)); err != nil {
				return nil, err
			}
		}
	}

	return reg, nil
}

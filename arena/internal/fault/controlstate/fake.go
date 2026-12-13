package controlstate

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"sync"
)

// Fake is an in-memory Store for contract tests. It keeps only the encoded
// bytes of each record, so a record read back carries nothing but its
// persisted fields: exactly what a restarted process would see. A fresh
// controller "restarts" by constructing a new environment over the same Fake.
type Fake struct {
	mu      sync.Mutex
	records map[Key]*fakeSlot
}

// fakeSlot gives every key its own lock, so writes to different faults never
// serialise on each other.
type fakeSlot struct {
	mu   sync.Mutex
	data []byte
}

func NewFake() *Fake {
	return &Fake{records: map[Key]*fakeSlot{}}
}

var _ Store = (*Fake)(nil)

func (f *Fake) slot(key Key) (*fakeSlot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	s, ok := f.records[key]

	return s, ok
}

func (f *Fake) Create(ctx context.Context, rec Record) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if err := CheckCreate(rec); err != nil {
		return Record{}, err
	}

	rec = cloneRecord(rec)
	rec.Version = 1
	data, err := encode(rec)
	if err != nil {
		return Record{}, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.records[rec.Key()]; ok {
		return Record{}, &Error{Kind: ErrorAlreadyExists, Key: rec.Key(), Detail: "record already journaled"}
	}
	f.records[rec.Key()] = &fakeSlot{data: data}

	return decode(data)
}

func (f *Fake) Get(ctx context.Context, key Key) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}

	s, ok := f.slot(key)
	if !ok {
		return Record{}, &Error{Kind: ErrorNotFound, Key: key, Detail: "no record"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return decode(s.data)
}

func (f *Fake) CompareAndSwap(ctx context.Context, next Record) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}

	s, ok := f.slot(next.Key())
	if !ok {
		return Record{}, &Error{Kind: ErrorNotFound, Key: next.Key(), Detail: "no record"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := decode(s.data)
	if err != nil {
		return Record{}, err
	}
	if err := CheckSwap(cur, next); err != nil {
		return Record{}, err
	}

	next = cloneRecord(next)
	next.Version = cur.Version + 1
	data, err := encode(next)
	if err != nil {
		return Record{}, err
	}
	s.data = data

	return decode(data)
}

func (f *Fake) List(ctx context.Context) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	f.mu.Lock()
	slots := make([]*fakeSlot, 0, len(f.records))
	for _, s := range f.records {
		slots = append(slots, s)
	}
	f.mu.Unlock()

	out := make([]Record, 0, len(slots))
	for _, s := range slots {
		s.mu.Lock()
		rec, err := decode(s.data)
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key().String() < out[j].Key().String() })

	return out, nil
}

// Raw returns the persisted bytes of one record, for inspecting exactly what
// a durable implementation would write.
func (f *Fake) Raw(key Key) ([]byte, bool) {
	s, ok := f.slot(key)
	if !ok {
		return nil, false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]byte(nil), s.data...), true
}

func encode(rec Record) ([]byte, error) {
	return json.Marshal(rec)
}

func decode(data []byte) (Record, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return Record{}, err
	}

	return rec, nil
}

package controlstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func prepared(episodeID, faultID string) Record {
	return Record{
		EpisodeID:        episodeID,
		FaultID:          faultID,
		IdempotencyKey:   episodeID + "/" + faultID,
		State:            episode.FaultPrepared,
		ProviderKind:     provider.KindRedis,
		ProviderRef:      "redis/cache-a",
		Params:           map[string]int64{"latency_ms": 200},
		RecoveryMode:     ControllerReconcile,
		RecoveryIntent:   IntentControllerRecover,
		Deadline:         epoch.Add(30 * time.Second),
		RecoveryDeadline: epoch.Add(time.Minute),
		LastProgressAt:   epoch,
	}
}

func ctx(t *testing.T) context.Context {
	t.Helper()

	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	return c
}

func mustCreate(t *testing.T, s Store, r Record) Record {
	t.Helper()

	out, err := s.Create(ctx(t), r)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	return out
}

func expectKind(t *testing.T, err error, kind ErrorKind, sentinel error) *Error {
	t.Helper()

	var e *Error
	if !errors.As(err, &e) || e.Kind != kind || !errors.Is(err, sentinel) {
		t.Fatalf("error %v, want typed %s", err, kind)
	}

	return e
}

// No persisted field can hold a timer, duration, function, channel, handle
// or other process-local value.
func TestRecordFieldsArePlainAbsoluteData(t *testing.T) {
	timeType := reflect.TypeOf(time.Time{})
	durationType := reflect.TypeOf(time.Duration(0))

	var check func(path string, typ reflect.Type)
	check = func(path string, typ reflect.Type) {
		if typ == timeType {
			return
		}
		if typ == durationType {
			t.Errorf("%s is a relative duration", path)

			return
		}
		switch typ.Kind() {
		case reflect.String, reflect.Uint64, reflect.Int64, reflect.Bool:
		case reflect.Map:
			check(path+"[key]", typ.Key())
			check(path+"[value]", typ.Elem())
		case reflect.Pointer:
			// An optional plain struct (omitempty when absent), e.g. a
			// remediation attribution.
			if typ.Elem().Kind() != reflect.Struct {
				t.Errorf("%s points to a non-struct %s", path, typ.Elem().Kind())

				return
			}
			check(path+"*", typ.Elem())
		case reflect.Struct:
			for i := 0; i < typ.NumField(); i++ {
				check(path+"."+typ.Field(i).Name, typ.Field(i).Type)
			}
		default:
			t.Errorf("%s has non-persistable kind %s", path, typ.Kind())
		}
	}
	check("Record", reflect.TypeOf(Record{}))

	// Every field is persisted under an explicit snake_case name.
	typ := reflect.TypeOf(Record{})
	for i := 0; i < typ.NumField(); i++ {
		tag := typ.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			t.Errorf("Record.%s has no explicit json name", typ.Field(i).Name)
		}
	}
}

func TestRequiredReconciliationFieldsPersisted(t *testing.T) {
	data, err := json.Marshal(prepared("ep-1", "F-REDIS-LATENCY"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"episode_id", "fault_id", "idempotency_key", "state", "provider_ref", "recovery_mode",
		"recovery_intent", "deadline", "recovery_deadline", "version", "last_progress_at",
	} {
		if _, ok := fields[name]; !ok {
			t.Errorf("record does not persist %s", name)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, fields["deadline"].(string)); err != nil {
		t.Errorf("deadline is not an absolute timestamp: %v", fields["deadline"])
	}
}

func TestRecordRejectsSecretsAndConnectionStrings(t *testing.T) {
	for _, ref := range []provider.Ref{
		"postgres://arena:hunter2@db:5432/orders",
		"redis://:pw@cache:6379/0",
		"cache:6379",
		"arena@db",
		"password=hunter2",
		"db/password",
		"redis/access-token",
		"secret/redis",
		"Redis/Cache",
		"host=db user=arena",
		"",
	} {
		r := prepared("ep-1", "F-REDIS-LATENCY")
		r.ProviderRef = ref
		expectKind(t, r.Validate(), ErrorInvalidRecord, ErrInvalidRecord)
	}

	for name, mutate := range map[string]func(*Record){
		"secret param":       func(r *Record) { r.Params = map[string]int64{"db_password": 1} },
		"token episode":      func(r *Record) { r.EpisodeID = "token-1" },
		"credential key":     func(r *Record) { r.IdempotencyKey = "ep-1/credential" },
		"connection episode": func(r *Record) { r.EpisodeID = "redis://x" },
	} {
		r := prepared("ep-1", "F-REDIS-LATENCY")
		mutate(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalidRecord) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRecordConsistencyRules(t *testing.T) {
	for name, mutate := range map[string]func(*Record){
		"undeclared mode":             func(r *Record) { r.RecoveryMode = "" },
		"unknown mode":                func(r *Record) { r.RecoveryMode = "SELF_HEAL" },
		"intent does not match mode":  func(r *Record) { r.RecoveryIntent = IntentAwaitTargetExpiry },
		"missing deadline":            func(r *Record) { r.Deadline = time.Time{} },
		"missing recovery deadline":   func(r *Record) { r.RecoveryDeadline = time.Time{} },
		"recovery before deadline":    func(r *Record) { r.RecoveryDeadline = r.Deadline.Add(-time.Second) },
		"missing progress timestamp":  func(r *Record) { r.LastProgressAt = time.Time{} },
		"unknown state":               func(r *Record) { r.State = "EXECUTING" },
		"invalid fault id":            func(r *Record) { r.FaultID = "redis latency" },
		"recovery outcome too early":  func(r *Record) { r.Recovery = episode.RecoveryRecovered },
		"unknown actuation":           func(r *Record) { r.Actuation = "MAYBE" },
		"verified without outcome":    func(r *Record) { r.State = episode.FaultRecoveryVerified; r.RemovedAt = epoch },
		"removed without instant":     func(r *Record) { r.State = episode.FaultRemoved },
		"invalid provider kind":       func(r *Record) { r.ProviderKind = "Redis" },
		"too many params":             func(r *Record) { r.Params = manyParams(provider.MaxParams + 1) },
		"verified with bad outcome":   func(r *Record) { r.State = episode.FaultRecoveryVerified; r.RemovedAt = epoch; r.Recovery = "FINE" },
		"idempotency key has a space": func(r *Record) { r.IdempotencyKey = "ep 1" },
	} {
		r := prepared("ep-1", "F-REDIS-LATENCY")
		mutate(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalidRecord) {
			t.Errorf("%s: %v, want ErrInvalidRecord", name, err)
		}
	}

	for _, mode := range RecoveryModes() {
		r := prepared("ep-1", "F-REDIS-LATENCY")
		r.RecoveryMode = mode
		r.RecoveryIntent, _ = IntentFor(mode)
		if err := r.Validate(); err != nil {
			t.Errorf("mode %s: %v", mode, err)
		}
	}
}

func manyParams(n int) map[string]int64 {
	out := map[string]int64{}
	for i := 0; i < n; i++ {
		out[fmt.Sprintf("p%d", i)] = int64(i)
	}

	return out
}

func TestRecoveryModesAreExactlyThreeWithOneIntentEach(t *testing.T) {
	want := map[RecoveryMode]RecoveryIntent{
		TargetNativeTTL:     IntentAwaitTargetExpiry,
		ExternalLeaseTTL:    IntentAwaitLeaseExpiry,
		ControllerReconcile: IntentControllerRecover,
	}
	if !reflect.DeepEqual(recoveryIntents, want) || len(RecoveryModes()) != 3 {
		t.Fatalf("recovery intents %v", recoveryIntents)
	}
	if RecoveryMode("").Valid() {
		t.Fatal("an undeclared mode is valid")
	}
}

func TestCreateOnlyBeforeAnyMutation(t *testing.T) {
	s := NewFake()

	active := prepared("ep-1", "F-A")
	active.State = episode.FaultActive
	_, err := s.Create(ctx(t), active)
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)

	versioned := prepared("ep-1", "F-A")
	versioned.Version = 7
	_, err = s.Create(ctx(t), versioned)
	expectKind(t, err, ErrorInvalidRecord, ErrInvalidRecord)

	planned := prepared("ep-1", "F-B")
	planned.State = episode.FaultPlanned
	if got := mustCreate(t, s, planned); got.Version != 1 {
		t.Fatalf("version %d, want 1", got.Version)
	}

	got := mustCreate(t, s, prepared("ep-1", "F-A"))
	if got.Version != 1 {
		t.Fatalf("version %d", got.Version)
	}
	_, err = s.Create(ctx(t), prepared("ep-1", "F-A"))
	expectKind(t, err, ErrorAlreadyExists, ErrAlreadyExists)

	_, err = s.Get(ctx(t), Key{EpisodeID: "ep-1", FaultID: "F-NONE"})
	expectKind(t, err, ErrorNotFound, ErrNotFound)
	_, err = s.CompareAndSwap(ctx(t), prepared("ep-1", "F-NONE"))
	expectKind(t, err, ErrorNotFound, ErrNotFound)
}

func TestCompareAndSwapVersionConflictIsTypedAndChangesNothing(t *testing.T) {
	s := NewFake()
	v1 := mustCreate(t, s, prepared("ep-1", "F-A"))

	next := v1
	next.State = episode.FaultActive
	next.Actuation = episode.ActuationApplied
	v2, err := s.CompareAndSwap(ctx(t), next)
	if err != nil || v2.Version != 2 {
		t.Fatalf("cas: v%d %v", v2.Version, err)
	}

	stale := v1
	stale.State = episode.FaultActuationFailed
	_, err = s.CompareAndSwap(ctx(t), stale)
	e := expectKind(t, err, ErrorVersionConflict, ErrVersionConflict)
	if e.Expected != 1 || e.Actual != 2 {
		t.Fatalf("conflict %+v", e)
	}

	got, err := s.Get(ctx(t), v1.Key())
	if err != nil || got.Version != 2 || got.State != episode.FaultActive {
		t.Fatalf("stale write changed the record: %+v %v", got, err)
	}

	// The caller cannot pick the new version.
	forged := got
	forged.Version = 99
	_, err = s.CompareAndSwap(ctx(t), forged)
	expectKind(t, err, ErrorVersionConflict, ErrVersionConflict)
}

func TestCompareAndSwapEnforcesJournalDiscipline(t *testing.T) {
	s := NewFake()
	rec := mustCreate(t, s, prepared("ep-1", "F-A"))

	skip := rec
	skip.State = episode.FaultRemoved
	skip.RemovedAt = epoch
	_, err := s.CompareAndSwap(ctx(t), skip)
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)

	for name, mutate := range map[string]func(*Record){
		"idempotency key":   func(r *Record) { r.IdempotencyKey = "ep-1/other" },
		"provider ref":      func(r *Record) { r.ProviderRef = "redis/cache-b" },
		"provider kind":     func(r *Record) { r.ProviderKind = provider.KindPostgreSQL },
		"recovery mode":     func(r *Record) { r.RecoveryMode = TargetNativeTTL; r.RecoveryIntent = IntentAwaitTargetExpiry },
		"deadline":          func(r *Record) { r.Deadline = r.Deadline.Add(time.Second) },
		"recovery deadline": func(r *Record) { r.RecoveryDeadline = r.RecoveryDeadline.Add(time.Second) },
		"params":            func(r *Record) { r.Params = map[string]int64{"latency_ms": 999} },
	} {
		next := rec
		next.Params = map[string]int64{"latency_ms": 200}
		mutate(&next)
		_, err := s.CompareAndSwap(ctx(t), next)
		if !errors.Is(err, ErrImmutableField) {
			t.Errorf("%s change: %v, want ErrImmutableField", name, err)
		}
	}

	backwards := rec
	backwards.LastProgressAt = epoch.Add(-time.Second)
	_, err = s.CompareAndSwap(ctx(t), backwards)
	expectKind(t, err, ErrorInvalidRecord, ErrInvalidRecord)

	// Drive to a terminal state; the record is then immutable.
	failed := rec
	failed.State = episode.FaultActuationFailed
	failed.Actuation = episode.ActuationNotApplied
	failed, err = s.CompareAndSwap(ctx(t), failed)
	if err != nil {
		t.Fatal(err)
	}
	again := failed
	again.LastProgressAt = epoch.Add(time.Hour)
	_, err = s.CompareAndSwap(ctx(t), again)
	expectKind(t, err, ErrorIllegalTransition, ErrIllegalTransition)
}

// Records are isolated per key: concurrent chains of writes to different
// faults all succeed and never observe each other.
func TestPerKeyIsolationUnderConcurrency(t *testing.T) {
	s := NewFake()
	const n = 32

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		rec := mustCreate(t, s, prepared(fmt.Sprintf("ep-%02d", i), "F-A"))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, st := range []episode.FaultState{episode.FaultActive, episode.FaultRecoveryRequested} {
				next := rec
				next.State = st
				var err error
				if rec, err = s.CompareAndSwap(context.Background(), next); err != nil {
					errs <- err

					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	recs, err := s.List(ctx(t))
	if err != nil || len(recs) != n {
		t.Fatalf("list: %d %v", len(recs), err)
	}
	for _, r := range recs {
		if r.Version != 3 || r.State != episode.FaultRecoveryRequested {
			t.Fatalf("record %s at v%d %s", r.Key(), r.Version, r.State)
		}
	}
}

// Many writers on one key: every version is won by exactly one writer.
func TestSameKeyCASHasOneWinnerPerVersion(t *testing.T) {
	s := NewFake()
	rec := mustCreate(t, s, prepared("ep-1", "F-A"))
	next := rec
	next.State = episode.FaultActive
	if rec, err := s.CompareAndSwap(ctx(t), next); err != nil || rec.Version != 2 {
		t.Fatal(err)
	}

	var wins, conflicts int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				cur, err := s.Get(context.Background(), rec.Key())
				if err != nil {
					return
				}
				cur.LastProgressAt = cur.LastProgressAt.Add(time.Millisecond)
				_, err = s.CompareAndSwap(context.Background(), cur)
				mu.Lock()
				if err == nil {
					wins++
				} else if errors.Is(err, ErrVersionConflict) {
					conflicts++
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	final, err := s.Get(ctx(t), rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if final.Version != uint64(2+wins) || wins+conflicts != 16*20 {
		t.Fatalf("final v%d after %d wins, %d conflicts", final.Version, wins, conflicts)
	}
}

// A fresh reader (a restarted process) sees exactly the persisted bytes.
func TestFakePersistsOnlyEncodedFields(t *testing.T) {
	s := NewFake()
	in := prepared("ep-1", "F-A")
	in.Deadline = time.Now().Add(time.Minute) // carries a monotonic reading
	in.RecoveryDeadline = in.Deadline.Add(time.Minute)
	out := mustCreate(t, s, in)

	if out.Deadline != out.Deadline.Round(0) {
		t.Fatal("a process-local monotonic clock reading survived persistence")
	}
	if !out.Deadline.Equal(in.Deadline) {
		t.Fatal("deadline instant changed")
	}

	raw, ok := s.Raw(out.Key())
	if !ok {
		t.Fatal("no raw record")
	}
	text := string(raw)
	if provider.ContainsSecretMarker(text) || strings.Contains(text, "://") {
		t.Fatalf("raw record %s", text)
	}

	in.Params["latency_ms"] = 1
	got, _ := s.Get(ctx(t), out.Key())
	if got.Params["latency_ms"] != 200 {
		t.Fatal("caller mutation reached the stored record")
	}
}

func TestStoreErrorClassesAreDistinct(t *testing.T) {
	sentinels := []error{ErrNotFound, ErrAlreadyExists, ErrVersionConflict, ErrInvalidRecord, ErrIllegalTransition, ErrImmutableField}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) = %v", a, b, errors.Is(a, b))
			}
		}
	}
}

func TestCancelledContextIsRespected(t *testing.T) {
	s := NewFake()
	c, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.Create(c, prepared("ep-1", "F-A")); !errors.Is(err, context.Canceled) {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.List(c); !errors.Is(err, context.Canceled) {
		t.Fatalf("list: %v", err)
	}
}

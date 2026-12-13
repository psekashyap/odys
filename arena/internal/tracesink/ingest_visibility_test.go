package tracesink

import (
	"context"
	"sync"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// T7: backpressure never silently loses truth. Every span the sink refuses
// is counted, the latest start among refused spans is recorded, and a
// window that refused spans could have started in is INCOMPLETE.
func TestD6RC05RejectedSpansMakeTheirWindowIncomplete(t *testing.T) {
	now := time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC)
	store, err := NewBoundedStore(Retention{MaxSpans: 10_000, MaxBytes: 64 << 20}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return now.Add(2 * time.Minute) }
	receiver := &Receiver{Store: store}

	inFlight := d6FloodRequest(10, now)
	refused := d6FloodRequest(7, now.Add(10*time.Second))

	// Saturate admission with in-flight exports, then refuse one more.
	store.mu.Lock()
	var wg sync.WaitGroup
	for i := 0; i < MaxConcurrentExports; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = receiver.Export(context.Background(), inFlight)
		}()
	}
	waitForAdmitted(t, receiver, MaxConcurrentExports)
	_, err = receiver.Export(context.Background(), refused)
	store.mu.Unlock()
	wg.Wait()

	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.ResourceExhausted {
		t.Fatalf("saturated export returned %v, want ResourceExhausted", err)
	}
	retry := false
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.RetryInfo); ok && info.GetRetryDelay().AsDuration() > 0 {
			retry = true
		}
	}
	if !retry {
		t.Fatalf("ResourceExhausted carries no RetryInfo; the collector would drop instead of retrying")
	}

	doc, err := store.QueryBounded(now.Add(-time.Minute), now.Add(time.Minute), MaxQuerySpans, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Rejected != 7 {
		t.Fatalf("document reports %d rejected spans, want 7", doc.Rejected)
	}
	lastRefused := now.Add(10*time.Second + 6*time.Millisecond)
	if !doc.RejectedThrough.Equal(lastRefused) {
		t.Fatalf("RejectedThrough=%v want %v", doc.RejectedThrough, lastRefused)
	}

	// The window containing the refused spans is not provably complete.
	a := Assess(doc, now.Add(-time.Minute), now.Add(30*time.Second), 0)
	if a.Complete || a.Reason != ReasonIngestRejected {
		t.Fatalf("window with refused spans assessed %+v, want INCOMPLETE %s", a, ReasonIngestRejected)
	}
	// A later window that starts after every refused span is unaffected.
	later := Assess(doc, lastRefused.Add(time.Nanosecond), lastRefused.Add(time.Second), 0)
	if later.Reason == ReasonIngestRejected {
		t.Fatalf("a window after every refused span was poisoned: %+v", later)
	}
	// A report with refusals but no watermark is self-contradictory.
	bad := doc
	bad.RejectedThrough = time.Time{}
	if got := Assess(bad, now.Add(-time.Minute), now.Add(30*time.Second), 0); got.Complete {
		t.Fatalf("rejections without a watermark assessed complete")
	}
}

func waitForAdmitted(t *testing.T, r *Receiver, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.admitted() >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("only %d of %d exports were admitted", r.admitted(), n)
}

// T7: a networked flood through the deployed server path. Admission is
// bounded, refusals are explicit and retryable, and every span sent is
// accounted for as either received or rejected.
func TestD6RC05NetworkFloodIsBoundedAndAccounted(t *testing.T) {
	server, err := Listen(Options{
		OTLPAddress:  "127.0.0.1:0",
		QueryAddress: "127.0.0.1:0",
		Retention:    Retention{MaxSpans: 200_000, MaxBytes: 128 << 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	conn, err := grpc.NewClient(server.OTLPAddr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := collectorpb.NewTraceServiceClient(conn)

	// Hold the store so admitted exports stay in flight while the flood
	// arrives.
	server.Store.mu.Lock()
	const callers, perCall = 24, 200
	codesSeen := make(chan codes.Code, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer callCancel()
			_, err := client.Export(callCtx, d6FloodRequest(perCall, time.Now().Add(time.Duration(i)*time.Second)))
			codesSeen <- status.Code(err)
		}(i)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(codesSeen) < callers-MaxConcurrentExports {
		time.Sleep(5 * time.Millisecond)
	}
	if peak := server.receiver.admitted(); peak > MaxConcurrentExports {
		t.Fatalf("%d exports admitted concurrently, bound is %d", peak, MaxConcurrentExports)
	}
	server.Store.mu.Unlock()
	wg.Wait()
	close(codesSeen)

	ok, exhausted := 0, 0
	for c := range codesSeen {
		switch c {
		case codes.OK:
			ok++
		case codes.ResourceExhausted:
			exhausted++
		default:
			t.Errorf("unexpected export status %v", c)
		}
	}
	if exhausted == 0 || ok == 0 {
		t.Fatalf("flood outcome ok=%d exhausted=%d; want bounded admission with explicit backpressure", ok, exhausted)
	}

	_, received, _ := server.Store.Stats()
	rejected := server.Store.RejectedSpans()
	if received != ok*perCall || rejected != exhausted*perCall {
		t.Fatalf("span accounting: received=%d (want %d) rejected=%d (want %d)",
			received, ok*perCall, rejected, exhausted*perCall)
	}
}

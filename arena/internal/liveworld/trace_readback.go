package liveworld

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// maxTraceReadbackBytes bounds one readback response (one slice). The sink
// bounds each response to tracesink.MaxQuerySpans, so this only stops an
// unexpected body from being read without limit; a body that reaches it is
// an error, never a silent truncation.
const maxTraceReadbackBytes = 64 << 20

// traceReadbackClient reads the episode's trace plane back out of the
// in-namespace sink.
//
// It adds no client stack: the port-forward is the same
// kubectlPortForwardStarter the readiness prober's service URL resolver
// uses, and the HTTP client is the shared one from Dependencies.
type traceReadbackClient struct {
	starter portForwardStarter
	client  *http.Client
}

// Collect returns the spans the sink retained whose start instant lies in
// [start, end], together with the sink's own retention report. A non-zero
// asOf is the delivery barrier every slice is read at, so the slices
// describe one logical window however many spans arrive while it is read
// (F1-02). The window is read in bounded slices over one port-forward; its
// completeness is assessed by the caller (tracesink.Assess), not here.
func (c traceReadbackClient) Collect(
	ctx context.Context,
	namespace string,
	start time.Time,
	end time.Time,
	asOf time.Time,
) (tracesink.Document, error) {
	var empty tracesink.Document

	if ctx == nil {
		return empty, fmt.Errorf(
			"trace readback context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return empty, fmt.Errorf(
			"trace readback canceled",
		)
	}

	if c.starter == nil {
		return empty, fmt.Errorf(
			"trace readback port-forward starter is required",
		)
	}

	if c.client == nil {
		return empty, fmt.Errorf(
			"trace readback HTTP client is required",
		)
	}

	if namespace == "" ||
		strings.TrimSpace(namespace) != namespace {

		return empty, fmt.Errorf(
			"trace readback namespace is invalid",
		)
	}

	if start.IsZero() || end.IsZero() {
		return empty, fmt.Errorf(
			"trace readback window is required",
		)
	}

	if end.Before(start) {
		return empty, fmt.Errorf(
			"trace readback window end precedes start",
		)
	}

	baseURL, release, err := c.starter.Start(
		ctx,
		namespace,
		worldgen.TraceSinkName,
		worldgen.TraceSinkQueryPort,
	)
	if err != nil {
		// Do not surface kubectl diagnostics.
		return empty, fmt.Errorf(
			"start trace sink port-forward failed",
		)
	}
	// The readback owns the forward it started and ends it on return.
	if release != nil {
		defer release()
	}

	return c.readSlices(ctx, baseURL, start, end, asOf)
}

// Readback slicing. One sink response is bounded (tracesink.MaxQuerySpans,
// and maxTraceReadbackBytes here), so a window is read as consecutive
// closed slices [from, from+slice-1ns] that tile it exactly, each halved
// when the sink refuses it as too large. A slice that cannot be narrowed
// further is an error, never a truncation.
const (
	traceReadbackSlice    = 20 * time.Second
	minTraceReadbackSlice = 250 * time.Millisecond
)

func (c traceReadbackClient) readSlices(
	ctx context.Context,
	baseURL string,
	start time.Time,
	end time.Time,
	asOf time.Time,
) (tracesink.Document, error) {
	var empty tracesink.Document

	merged := tracesink.Document{
		SchemaVersion: tracesink.SchemaVersion,
		Start:         start.UTC(),
		End:           end.UTC(),
		Spans:         []tracesink.Span{},
	}

	slice := traceReadbackSlice
	first := true
	for from := start; ; {
		to := from.Add(slice - time.Nanosecond)
		if !to.Before(end) {
			to = end
		}

		page, tooLarge, err := c.readOne(ctx, baseURL, from, to, asOf)
		if err != nil {
			return empty, err
		}
		if tooLarge {
			if slice/2 < minTraceReadbackSlice {
				return empty, fmt.Errorf(
					"trace readback slice of %s still exceeds the sink response bound",
					slice,
				)
			}
			slice /= 2

			continue
		}

		mergeTracePage(&merged, page, first)
		first = false
		if !to.Before(end) {
			return merged, nil
		}
		from = to.Add(time.Nanosecond)
		slice = traceReadbackSlice
	}
}

// mergeTracePage folds one slice into the window document. Spans of
// consecutive slices are disjoint and each slice is sorted, so the
// concatenation is the same deterministic order one query would give.
//
// The retention report is merged conservatively, so a report that changed
// between slices can only make the window look LESS complete: the latest
// capture start (a sink restart between slices surfaces as capture having
// begun late), the earliest horizon, the latest eviction and ingest-refusal
// watermarks and the largest counts. A slice with no capture start or horizon makes the merged
// one unknown. Every slice must have been answered at the same delivery
// barrier, or the merged window has none; late in-window deliveries of the
// disjoint slices add up.
func mergeTracePage(merged *tracesink.Document, page tracesink.Document, first bool) {
	merged.Spans = append(merged.Spans, page.Spans...)
	merged.LateInWindow += page.LateInWindow
	if page.ReportedAt.After(merged.ReportedAt) {
		merged.ReportedAt = page.ReportedAt
	}

	if first {
		merged.CaptureStart = page.CaptureStart
		merged.NewestStart = page.NewestStart
		merged.EvictedThrough = page.EvictedThrough
		merged.AsOf = page.AsOf
		merged.Received, merged.Dropped, merged.Oldest = page.Received, page.Dropped, page.Oldest
		merged.Rejected, merged.RejectedThrough = page.Rejected, page.RejectedThrough

		return
	}
	if !page.AsOf.Equal(merged.AsOf) {
		merged.AsOf = time.Time{}
	}

	if page.CaptureStart.IsZero() || merged.CaptureStart.IsZero() {
		merged.CaptureStart = time.Time{}
	} else if page.CaptureStart.After(merged.CaptureStart) {
		merged.CaptureStart = page.CaptureStart
	}
	if page.NewestStart.IsZero() || merged.NewestStart.IsZero() {
		merged.NewestStart = time.Time{}
	} else if page.NewestStart.Before(merged.NewestStart) {
		merged.NewestStart = page.NewestStart
	}
	if page.EvictedThrough.After(merged.EvictedThrough) {
		merged.EvictedThrough = page.EvictedThrough
	}
	if page.Received > merged.Received {
		merged.Received = page.Received
	}
	if page.Dropped > merged.Dropped {
		merged.Dropped = page.Dropped
	}
	if page.Rejected > merged.Rejected {
		merged.Rejected = page.Rejected
	}
	if page.RejectedThrough.After(merged.RejectedThrough) {
		merged.RejectedThrough = page.RejectedThrough
	}
	if page.Oldest.After(merged.Oldest) {
		merged.Oldest = page.Oldest
	}
}

// readOne reads one slice. tooLarge reports the sink refusing the slice as
// over its response bound, which the caller answers by narrowing it.
func (c traceReadbackClient) readOne(
	ctx context.Context,
	baseURL string,
	start time.Time,
	end time.Time,
	asOf time.Time,
) (tracesink.Document, bool, error) {
	var empty tracesink.Document

	endpoint, err := url.Parse(
		strings.TrimSuffix(baseURL, "/") + tracesink.QueryPath,
	)
	if err != nil {
		return empty, false, fmt.Errorf(
			"trace readback endpoint is invalid",
		)
	}

	query := url.Values{}
	query.Set("start", start.UTC().Format(time.RFC3339Nano))
	query.Set("end", end.UTC().Format(time.RFC3339Nano))
	if !asOf.IsZero() {
		query.Set("as_of", asOf.UTC().Format(time.RFC3339Nano))
	}
	endpoint.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		endpoint.String(),
		nil,
	)
	if err != nil {
		return empty, false, fmt.Errorf(
			"build trace readback request failed",
		)
	}

	response, err := c.client.Do(request)
	if err != nil {
		return empty, false, fmt.Errorf(
			"trace readback request failed",
		)
	}

	defer func() {
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}()

	if response.StatusCode == http.StatusRequestEntityTooLarge {
		return empty, true, nil
	}

	if response.StatusCode != http.StatusOK {
		return empty, false, fmt.Errorf(
			"trace readback returned status %d",
			response.StatusCode,
		)
	}

	limited := io.LimitReader(
		response.Body,
		maxTraceReadbackBytes+1,
	)

	body, err := io.ReadAll(limited)
	if err != nil {
		return empty, false, fmt.Errorf(
			"read trace readback response failed",
		)
	}

	if len(body) > maxTraceReadbackBytes {
		return empty, false, fmt.Errorf(
			"trace readback response exceeds %d bytes",
			maxTraceReadbackBytes,
		)
	}

	var document tracesink.Document

	decoder := json.NewDecoder(
		strings.NewReader(
			string(body),
		),
	)

	if err := decoder.Decode(&document); err != nil {
		return empty, false, fmt.Errorf(
			"decode trace readback response failed",
		)
	}

	if document.SchemaVersion != tracesink.SchemaVersion {
		return empty, false, fmt.Errorf(
			"trace readback schema %q is not %q",
			document.SchemaVersion,
			tracesink.SchemaVersion,
		)
	}

	return document, false, nil
}

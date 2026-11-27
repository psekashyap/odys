package tracesink

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// DB5-001 regressions. The world's OTel collector exports through the core
// `otlp` exporter, whose default compression is gzip. V6's sink registered
// no gzip decompressor, so every export was refused and the required trace
// plane was always empty. These tests drive the real gRPC server the sink
// process runs, not the Receiver method directly.
//
// This file deliberately does NOT import google.golang.org/grpc/encoding/gzip:
// grpc codecs register globally, so a test-side import would make the
// server accept gzip even if the sink itself registered nothing. gzip
// exports are therefore sent as raw gRPC frames over h2c, and the only
// registration in this test binary is the sink's own.

func startSink(t *testing.T) *Server {
	t.Helper()
	server, err := Listen(Options{OTLPAddress: "127.0.0.1:0", QueryAddress: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	return server
}

func dialSink(t *testing.T, server *Server, opts ...grpc.CallOption) collectorpb.TraceServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(
		server.OTLPAddr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(opts...),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return collectorpb.NewTraceServiceClient(conn)
}

func exportCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	return ctx
}

func validRequest(n int, first byte) *collectorpb.ExportTraceServiceRequest {
	var spans []*tracepb.Span
	for i := 0; i < n; i++ {
		id := first + byte(i)
		spans = append(spans, otlpSpan(
			[]byte{id, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
			[]byte{id, 2, 3, 4, 5, 6, 7, 8},
			nil,
			time.Duration(i)*time.Millisecond,
		))
	}

	return request(spans...)
}

func gzipExport(t *testing.T, server *Server, req *collectorpb.ExportTraceServiceRequest) codes.Code {
	t.Helper()
	body, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	return rawExport(t, server, "gzip", true, gzipBytes(t, body))
}

func TestSinkAcceptsGzipCompressedExportAsTheCollectorSendsIt(t *testing.T) {
	server := startSink(t)

	if code := gzipExport(t, server, validRequest(3, 0x10)); code != codes.OK {
		t.Fatalf("gzip export = %v, want OK", code)
	}
	retained, received, dropped := server.Store.Stats()
	if retained != 3 || received != 3 || dropped != 0 {
		t.Fatalf("stats = %d/%d/%d, want 3/3/0", retained, received, dropped)
	}
	doc := server.Store.Query(base.Add(-time.Second), base.Add(time.Second))
	if len(doc.Spans) != 3 || doc.Spans[0].TraceID != "100102030405060708090a0b0c0d0e0f" {
		t.Fatalf("trace identity not preserved: %+v", doc.Spans)
	}
	if doc.Spans[0].SpanID != "1002030405060708" {
		t.Fatalf("span identity not preserved: %q", doc.Spans[0].SpanID)
	}
}

func TestSinkStillAcceptsUncompressedExport(t *testing.T) {
	server := startSink(t)
	client := dialSink(t, server)

	if _, err := client.Export(exportCtx(t), validRequest(2, 0x20)); err != nil {
		t.Fatalf("identity export refused: %v", err)
	}
	if retained, _, _ := server.Store.Stats(); retained != 2 {
		t.Fatalf("retained = %d, want 2", retained)
	}
}

func TestSinkAccumulatesMultipleGzipBatches(t *testing.T) {
	server := startSink(t)
	plain := dialSink(t, server)

	for batch := 0; batch < 4; batch++ {
		req := validRequest(5, byte(0x30+batch*5))
		if batch%2 == 0 {
			if code := gzipExport(t, server, req); code != codes.OK {
				t.Fatalf("gzip batch %d: %v", batch, code)
			}

			continue
		}
		if _, err := plain.Export(exportCtx(t), req); err != nil {
			t.Fatalf("identity batch %d: %v", batch, err)
		}
	}
	if retained, received, _ := server.Store.Stats(); retained != 20 || received != 20 {
		t.Fatalf("stats = %d/%d, want 20/20", retained, received)
	}
}

func TestSinkAcknowledgesEmptyExportWithoutInventingSpans(t *testing.T) {
	server := startSink(t)

	if code := gzipExport(t, server, &collectorpb.ExportTraceServiceRequest{}); code != codes.OK {
		t.Fatalf("empty gzip export = %v, want OK", code)
	}
	if code := rawExport(t, server, "", false, nil); code != codes.OK {
		t.Fatalf("empty identity body = %v, want OK", code)
	}
	if retained, received, _ := server.Store.Stats(); retained != 0 || received != 0 {
		t.Fatalf("stats = %d/%d, want 0/0", retained, received)
	}
}

func TestSinkReportsDroppedInvalidSpansAsPartialSuccess(t *testing.T) {
	server := startSink(t)
	client := dialSink(t, server)

	req := validRequest(2, 0x40)
	req.ResourceSpans[0].ScopeSpans[0].Spans = append(
		req.ResourceSpans[0].ScopeSpans[0].Spans,
		otlpSpan(make([]byte, 16), []byte{1, 2, 3, 4, 5, 6, 7, 8}, nil, 0),
	)
	resp, err := client.Export(exportCtx(t), req)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if got := resp.GetPartialSuccess().GetRejectedSpans(); got != 1 {
		t.Fatalf("rejected = %d, want 1", got)
	}
	if retained, _, _ := server.Store.Stats(); retained != 2 {
		t.Fatalf("retained = %d, want 2", retained)
	}
}

func TestSinkRefusesCancelledExport(t *testing.T) {
	server := startSink(t)
	client := dialSink(t, server)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Export(ctx, validRequest(1, 0x50)); status.Code(err) != codes.Canceled {
		t.Fatalf("cancelled export err = %v, want Canceled", err)
	}
	if retained, _, _ := server.Store.Stats(); retained != 0 {
		t.Fatalf("cancelled export stored %d spans", retained)
	}
}

// rawExport posts one gRPC frame with the given grpc-encoding header over
// h2c, bypassing grpc-go's client so the payload can be deliberately wrong.
func rawExport(t *testing.T, server *Server, encoding string, compressed bool, payload []byte) codes.Code {
	t.Helper()
	// The sink admits MaxIngestConnections connections at a time
	// (D6-RC-05), so each raw export closes the connection it dialed:
	// CloseIdleConnections alone can leave a not-yet-idle one holding an
	// admission slot, and a later export then waits for its deadline.
	var dialed []net.Conn
	transport := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, network, addr)
			if err == nil {
				dialed = append(dialed, conn)
			}

			return conn, err
		},
	}
	defer func() {
		transport.CloseIdleConnections()
		for _, conn := range dialed {
			_ = conn.Close()
		}
	}()

	frame := make([]byte, 5, 5+len(payload))
	if compressed {
		frame[0] = 1
	}
	binary.BigEndian.PutUint32(frame[1:], uint32(len(payload)))
	frame = append(frame, payload...)

	req, err := http.NewRequestWithContext(exportCtx(t), http.MethodPost,
		"http://"+server.OTLPAddr().String()+"/opentelemetry.proto.collector.trace.v1.TraceService/Export",
		bytes.NewReader(frame))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	if encoding != "" {
		req.Header.Set("grpc-encoding", encoding)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	raw := resp.Trailer.Get("grpc-status")
	if raw == "" {
		raw = resp.Header.Get("grpc-status")
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("no grpc-status in response (headers %v trailers %v)", resp.Header, resp.Trailer)
	}

	return codes.Code(n)
}

func gzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func TestSinkRawFrameControlIsAccepted(t *testing.T) {
	// Control for the hostile raw-frame tests below: the same raw path with
	// a well-formed gzip body must succeed, or the refusals prove nothing.
	server := startSink(t)
	body, err := proto.Marshal(validRequest(1, 0x60))
	if err != nil {
		t.Fatal(err)
	}
	if code := rawExport(t, server, "gzip", true, gzipBytes(t, body)); code != codes.OK {
		t.Fatalf("well-formed raw gzip export = %v, want OK", code)
	}
	if retained, _, _ := server.Store.Stats(); retained != 1 {
		t.Fatalf("retained = %d, want 1", retained)
	}
}

func TestSinkRefusesMalformedGzip(t *testing.T) {
	server := startSink(t)
	body, err := proto.Marshal(validRequest(1, 0x61))
	if err != nil {
		t.Fatal(err)
	}
	corrupt := gzipBytes(t, body)
	corrupt = corrupt[:len(corrupt)/2] // truncated stream

	if code := rawExport(t, server, "gzip", true, corrupt); code == codes.OK {
		t.Fatal("malformed gzip acknowledged as a successful export")
	}
	if code := rawExport(t, server, "gzip", true, []byte("not gzip at all")); code == codes.OK {
		t.Fatal("non-gzip bytes under grpc-encoding gzip acknowledged")
	}
	if retained, received, _ := server.Store.Stats(); retained != 0 || received != 0 {
		t.Fatalf("malformed payload stored spans: %d/%d", retained, received)
	}
}

func TestSinkRefusesUnsupportedEncoding(t *testing.T) {
	server := startSink(t)
	body, err := proto.Marshal(validRequest(1, 0x62))
	if err != nil {
		t.Fatal(err)
	}
	for _, enc := range []string{"zstd", "snappy", "deflate", "br"} {
		if code := rawExport(t, server, enc, true, body); code != codes.Unimplemented {
			t.Fatalf("encoding %q = %v, want Unimplemented", enc, code)
		}
	}
	if retained, _, _ := server.Store.Stats(); retained != 0 {
		t.Fatalf("unsupported encoding stored %d spans", retained)
	}
}

func TestSinkRefusesGzipBombBeyondTheReceiveBound(t *testing.T) {
	server := startSink(t)
	// A valid protobuf is not needed: the bound is enforced while
	// decompressing, before the message is unmarshalled.
	bomb := gzipBytes(t, make([]byte, MaxRecvMessageBytes+1024))
	if len(bomb) > 64<<10 {
		t.Fatalf("bomb is not small on the wire: %d bytes", len(bomb))
	}
	if code := rawExport(t, server, "gzip", true, bomb); code != codes.ResourceExhausted {
		t.Fatalf("gzip bomb = %v, want ResourceExhausted", code)
	}
}

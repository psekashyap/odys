package tracesink

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"golang.org/x/net/netutil"
	"google.golang.org/grpc"
	// The gzip codec registers the "gzip" decompressor. The collector's
	// core `otlp` exporter compresses with gzip by default, so without it
	// every export is refused with "Decompressor is not installed" and the
	// required trace plane is always empty (DB5-001). An encoding other
	// than identity or gzip is still refused by grpc-go (Unimplemented),
	// and a malformed gzip body is refused (Internal): neither is ever
	// acknowledged as a successful export.
	_ "google.golang.org/grpc/encoding/gzip"
)

// MaxRecvMessageBytes bounds one OTLP export request AFTER decompression.
// grpc-go applies the receive limit to the decompressed message (it reads
// the decompressor through a limit+1 reader), so a gzip bomb is refused
// with ResourceExhausted instead of being inflated into memory. It is the
// grpc-go default, stated explicitly because the sink now decompresses.
const MaxRecvMessageBytes = 4 << 20

// Bounded ingest (D6-RC-05). The sink was OOM-killed under a span flood
// because any number of OTLP requests could be decoded and converted at
// once, outside its memory model. Ingest is now bounded at three layers:
//
//   - MaxIngestConnections: further collector connections wait in the
//     kernel accept queue (TCP-level backpressure);
//   - MaxConcurrentStreamsPerConnection: further RPCs on a connection wait
//     for an HTTP/2 stream before any byte is decoded;
//   - MaxConcurrentExports: at most this many decoded requests are
//     converted and stored; the rest are refused with ResourceExhausted
//     and RetryInfo (see Receiver.Export).
//
// So at most MaxIngestConnections*MaxConcurrentStreamsPerConnection
// requests are decoded and MaxConcurrentExports converted at a time, which
// is what IngestHeadroomBytes reserves.
const (
	MaxIngestConnections              = 2
	MaxConcurrentStreamsPerConnection = 4
	MaxConcurrentExports              = 2
)

// Options configure one sink process.
type Options struct {
	// OTLPAddress is the OTLP/gRPC listen address the collector exports to.
	OTLPAddress string
	// QueryAddress is the HTTP readback listen address.
	QueryAddress string
	// Retention bounds what the sink keeps. Zero is the in-process test
	// default (NewStore(0)); the deployed command always passes an explicit
	// contract it has checked against its memory limit.
	Retention Retention
}

// Server is a running sink.
type Server struct {
	Store *Store

	receiver *Receiver

	grpcServer *grpc.Server
	httpServer *http.Server
	otlp       net.Listener
	query      net.Listener
}

// OTLPAddr and QueryAddr report the bound addresses, which is how a test on
// port 0 finds them.
func (s *Server) OTLPAddr() net.Addr  { return s.otlp.Addr() }
func (s *Server) QueryAddr() net.Addr { return s.query.Addr() }

// Listen binds both listeners without serving yet.
func Listen(opts Options) (*Server, error) {
	listener, err := net.Listen("tcp", opts.OTLPAddress)
	if err != nil {
		return nil, err
	}
	otlp := netutil.LimitListener(listener, MaxIngestConnections)
	query, err := net.Listen("tcp", opts.QueryAddress)
	if err != nil {
		_ = otlp.Close()

		return nil, err
	}
	store := NewStore(0)
	if opts.Retention != (Retention{}) {
		store, err = NewBoundedStore(opts.Retention, time.Now())
		if err != nil {
			_ = otlp.Close()
			_ = query.Close()

			return nil, err
		}
	}
	g := grpc.NewServer(
		grpc.MaxRecvMsgSize(MaxRecvMessageBytes),
		grpc.MaxConcurrentStreams(MaxConcurrentStreamsPerConnection),
	)
	receiver := &Receiver{Store: store}
	collectorpb.RegisterTraceServiceServer(g, receiver)

	return &Server{
		Store:      store,
		receiver:   receiver,
		grpcServer: g,
		httpServer: &http.Server{Handler: Handler(store), ReadHeaderTimeout: 10 * time.Second},
		otlp:       otlp,
		query:      query,
	}, nil
}

// Serve runs both listeners until ctx is done, then stops them gracefully.
func (s *Server) Serve(ctx context.Context) error {
	errs := make(chan error, 2)
	go func() { errs <- s.grpcServer.Serve(s.otlp) }()
	go func() {
		err := s.httpServer.Serve(s.query)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errs <- err
	}()

	var first error
	select {
	case <-ctx.Done():
	case first = <-errs:
	}
	s.Close()
	<-errs
	<-errs

	return first
}

// Close stops both listeners. It is safe to call more than once.
func (s *Server) Close() {
	s.grpcServer.Stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.httpServer.Shutdown(shutdown)
}

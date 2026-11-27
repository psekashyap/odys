// Command arena-trace-sink is the episode-scoped trace plane sink.
//
// It runs inside the episode namespace, receives OTLP/gRPC traces from the
// world's OTel collector (the collector's second exporter; arena-node's
// tracer and endpoint are unchanged) and answers one HTTP range query for
// the episode's observation window. It is destroyed with the namespace.
//
// It ships in the same immutable Arena runtime image as arena-node and
// arena-traffic, so the B1 image preparation and build-provenance path
// covers it with no second image to pin.
//
//	ARENA_TRACE_SINK_OTLP_ADDR           OTLP/gRPC listen address (default :4317)
//	ARENA_TRACE_SINK_QUERY_ADDR          HTTP readback listen address (default :4318)
//	ARENA_TRACE_SINK_MAX_SPANS           retention span bound (required)
//	ARENA_TRACE_SINK_MAX_BYTES           retention estimated-byte bound (required)
//	ARENA_TRACE_SINK_REQUIRED_SPANS      required evidence, spans (required)
//	ARENA_TRACE_SINK_REQUIRED_BYTES      required evidence, estimated bytes (required)
//	ARENA_TRACE_SINK_MEMORY_LIMIT_BYTES  container memory limit (required;
//	                                     the Downward API limits.memory)
//	GOMEMLIMIT                           Go soft memory limit (required)
//
// There is no default retention: the world renders the contract explicitly,
// and the sink refuses to start when it cannot hold that contract inside its
// memory limit, or when its bounds do not cover the world's required trace
// evidence (LD-001, D6-TR-01).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/psekashyap/odys/arena/internal/tracesink"
)

func main() {
	opts := tracesink.Options{
		OTLPAddress:  env("ARENA_TRACE_SINK_OTLP_ADDR", ":4317"),
		QueryAddress: env("ARENA_TRACE_SINK_QUERY_ADDR", ":4318"),
	}
	retention, memoryLimit, err := tracesink.RetentionFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "arena-trace-sink: %v\n", err)
		os.Exit(2)
	}
	// SetMemoryLimit(-1) reads the limit without changing it.
	if err := tracesink.CheckMemoryFit(retention, memoryLimit, debug.SetMemoryLimit(-1)); err != nil {
		fmt.Fprintf(os.Stderr, "arena-trace-sink: %v\n", err)
		os.Exit(2)
	}
	opts.Retention = retention

	server, err := tracesink.Listen(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "arena-trace-sink: listen: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := server.Serve(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "arena-trace-sink: serve: %v\n", err)
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return fallback
}

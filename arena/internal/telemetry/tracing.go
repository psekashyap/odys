package telemetry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type RuntimeTracing struct {
	Provider   *sdktrace.TracerProvider
	Propagator propagation.TextMapPropagator
}

func InitTracing(
	ctx context.Context,
	cfg config.Config,
) (*RuntimeTracing, error) {
	otel.SetErrorHandler(
		newSanitizedOTelErrorHandler(
			os.Stderr,
			cfg,
		),
	)

	endpoint, enabled, err := resolveOTLPEndpoint(cfg)
	if err != nil {
		return nil, err
	}

	var exporter sdktrace.SpanExporter

	if enabled {
		otlpExporter, err := otlptracegrpc.New(
			ctx,
			otlptracegrpc.WithEndpointURL(endpoint),
		)
		if err != nil {
			return nil, fmt.Errorf(
				"create OTLP trace exporter: %w",
				err,
			)
		}

		exporter = otlpExporter
	}

	runtime, err := buildRuntimeTracing(
		cfg,
		exporter,
		true,
	)
	if err != nil {
		if exporter != nil {
			_ = exporter.Shutdown(ctx)
		}

		return nil, err
	}

	// Install globals only after all tracing construction succeeded.
	//
	// This is required because downstream otelhttp, datastore, publisher, and
	// consumer constructors intentionally use the process OTel provider.
	otel.SetTracerProvider(runtime.Provider)
	otel.SetTextMapPropagator(runtime.Propagator)

	return runtime, nil
}

func buildRuntimeTracing(
	cfg config.Config,
	exporter sdktrace.SpanExporter,
	batch bool,
) (*RuntimeTracing, error) {
	if strings.TrimSpace(cfg.Service.Name) == "" {
		return nil, fmt.Errorf(
			"tracing service name is required",
		)
	}

	if cfg.Telemetry.SampleRatio < 0 ||
		cfg.Telemetry.SampleRatio > 1 {
		return nil, fmt.Errorf(
			"tracing sample ratio must be between 0 and 1",
		)
	}

	res := resource.NewSchemaless(
		attribute.String(
			"service.name",
			cfg.Service.Name,
		),
		attribute.String(
			"service.version",
			cfg.Service.Version,
		),
		attribute.String(
			"service.deploy.sha",
			cfg.Service.DeploySHA,
		),
	)

	options := []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(
			sdktrace.ParentBased(
				sdktrace.TraceIDRatioBased(
					cfg.Telemetry.SampleRatio,
				),
			),
		),
		sdktrace.WithResource(res),
	}

	if exporter != nil {
		if batch {
			options = append(
				options,
				sdktrace.WithBatcher(exporter),
			)
		} else {
			options = append(
				options,
				sdktrace.WithSyncer(exporter),
			)
		}
	}

	provider := sdktrace.NewTracerProvider(
		options...,
	)

	return &RuntimeTracing{
		Provider:   provider,
		Propagator: propagation.TraceContext{},
	}, nil
}

func newSanitizedOTelErrorHandler(
	writer io.Writer,
	cfg config.Config,
) otel.ErrorHandler {
	logger := slog.New(
		slog.NewJSONHandler(
			writer,
			&slog.HandlerOptions{
				Level: slog.LevelError,
			},
		),
	)

	return otel.ErrorHandlerFunc(
		func(err error) {
			if err == nil {
				return
			}

			// Do not serialize err.Error(). Exporter errors may contain private
			// collector addresses, resource identities, or transport details.
			logger.LogAttrs(
				context.Background(),
				slog.LevelError,
				"otel_sdk_error",
				slog.String(
					"event",
					"otel_sdk_error",
				),
				slog.String(
					"service",
					cfg.Service.Name,
				),
				slog.String(
					"role",
					cfg.Service.Role,
				),
				slog.String(
					"version",
					cfg.Service.Version,
				),
				slog.String(
					"deploy_sha",
					cfg.Service.DeploySHA,
				),
				slog.String(
					"request_id",
					"",
				),
				slog.String(
					"trace_id",
					"",
				),
				slog.String(
					"span_id",
					"",
				),
				slog.String(
					"order_id",
					"",
				),
				slog.String(
					"event_id",
					"",
				),
				slog.String(
					"decision_id",
					"",
				),
				slog.String(
					"outcome",
					"error",
				),
				slog.String(
					"error_class",
					"otel_sdk_error",
				),
			)
		},
	)
}

func resolveOTLPEndpoint(
	cfg config.Config,
) (endpoint string, enabled bool, err error) {
	envName := strings.TrimSpace(
		cfg.Telemetry.OTelEndpointEnv,
	)

	if envName == "" {
		// Tracing remains structurally active for local/dev execution but no
		// exporter is installed. Production/demo configs provide the env name.
		return "", false, nil
	}

	endpoint = strings.TrimSpace(
		os.Getenv(envName),
	)

	if endpoint == "" {
		return "", false, fmt.Errorf(
			"OTLP endpoint environment variable %q is not set",
			envName,
		)
	}

	parsed, parseErr := url.Parse(endpoint)

	if parseErr != nil ||
		parsed.Host == "" ||
		(parsed.Scheme != "http" &&
			parsed.Scheme != "https") {
		return "", false, fmt.Errorf(
			"OTLP endpoint environment variable %q must contain a valid http(s) URL",
			envName,
		)
	}

	return endpoint, true, nil
}

func (r *RuntimeTracing) Shutdown(
	ctx context.Context,
) error {
	if r == nil || r.Provider == nil {
		return nil
	}

	if err := r.Provider.Shutdown(ctx); err != nil {
		return fmt.Errorf(
			"shutdown tracer provider: %w",
			err,
		)
	}

	return nil
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/kafkapause"
	arenaqueue "github.com/psekashyap/odys/arena/internal/queue"
	"github.com/psekashyap/odys/arena/internal/server"
	"github.com/psekashyap/odys/arena/internal/telemetry"
	"github.com/psekashyap/odys/arena/internal/work"
	"github.com/redis/go-redis/v9"
)

const (
	queueRedisAddrEnv     = "ARENA_REDIS_ADDR"
	queueRedisPoolSizeEnv = "ARENA_REDIS_POOL_SIZE"
	arenaServiceHTTPPort  = 8080
	shutdownTimeout       = 10 * time.Second
)

func productionDownstreamResolver() downstream.Resolver {
	return downstream.DNSResolver{
		Scheme: "http",
		Port:   arenaServiceHTTPPort,
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "control" {
		if err := runControl(
			context.Background(),
			os.Args[2:],
			os.Getenv,
			os.Stdout,
		); err != nil {
			fmt.Fprintln(os.Stderr, "control:", err)
			os.Exit(3)
		}

		return
	}

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	if err := run(
		ctx,
		os.Args[1:],
		os.Stdout,
	); err != nil {
		emitFatal(os.Stderr, err)
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
	logWriter io.Writer,
) error {
	if ctx == nil {
		return fmt.Errorf("runtime context is required")
	}

	if logWriter == nil {
		return fmt.Errorf("runtime log writer is required")
	}

	flags := flag.NewFlagSet(
		"arena-node",
		flag.ContinueOnError,
	)
	flags.SetOutput(io.Discard)

	configPath := flags.String(
		"config",
		"",
		"path to strict Arena YAML configuration",
	)

	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse runtime flags: %w", err)
	}

	if strings.TrimSpace(*configPath) == "" {
		return fmt.Errorf("-config is required")
	}

	// DEF-010: the image-baked deploy variant is resolved before anything
	// is read or opened, so an unknown variant refuses to start instead of
	// serving as either build.
	deployVariant, deployVariantSet, err := deployvariant.FromEnv(os.Getenv)
	if err != nil {
		return err
	}

	cfg, err := config.LoadFile(*configPath)
	if err != nil {
		return fmt.Errorf("load arena config: %w", err)
	}

	logger, err := telemetry.NewLogger(
		logWriter,
		cfg.Service.Name,
		cfg.Service.Role,
		cfg.Service.Version,
		cfg.Service.DeploySHA,
	)
	if err != nil {
		return fmt.Errorf("create structured logger: %w", err)
	}

	// Absent histogram_buckets_s (every world without a sealed
	// latency_buckets override): prometheus.DefBuckets, as before.
	metrics, err := telemetry.NewMetricsWithLatencyBuckets(
		cfg.Service.Name,
		cfg.Telemetry.HistogramBucketsS,
	)
	if err != nil {
		return fmt.Errorf("create metrics: %w", err)
	}

	tracing, err := telemetry.InitTracing(
		ctx,
		cfg,
	)
	if err != nil {
		return fmt.Errorf("initialize tracing: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(
			context.Background(),
			shutdownTimeout,
		)
		defer cancel()

		_ = tracing.Shutdown(shutdownCtx)
	}()

	sampler := config.NewSampler(
		time.Now().UnixNano(),
	)

	backends, err := openConfiguredBackendsWithStartupRetry(
		ctx,
		cfg,
	)
	if err != nil {
		return fmt.Errorf(
			"open configured datastores: %w",
			err,
		)
	}
	defer func() {
		_ = datastore.CloseBackends(backends)
	}()

	datastoreExecutor, err := datastore.NewExecutorWithTracer(
		cfg,
		backends,
		sampler,
		tracing.Provider.Tracer("arena/datastore"),
	)
	if err != nil {
		return fmt.Errorf(
			"create datastore executor: %w",
			err,
		)
	}

	datastoreExecutor.SetMetrics(metrics)
	datastoreExecutor.SetLogger(logger)

	// The Kafka fetch pause hub is served only through the explicitly enabled
	// loopback control listener; it holds no client of its own.
	kafkaPauses := kafkapause.NewHub()

	interventions, stopControl, err := startRuntimeControlWithKafka(os.Getenv, kafkaPauses)
	if err != nil {
		return fmt.Errorf("start runtime control: %w", err)
	}
	defer stopControl()

	if interventions != nil {
		datastoreExecutor.SetLatencyInjector(interventions)
		// Datastore slots first, so a node with no queue still refuses a
		// provider-specific fault aimed at the wrong datastore. A node that
		// runs a consumer re-declares them below with its queue transport.
		declareSlotProviders(interventions, cfg, config.AssignSlots(cfg), "")
	}

	var (
		queuePublisher server.QueuePublisher
		consumerRunner queueConsumerRunner
	)

	if requiresQueue(cfg) {
		transport, resolveErr :=
			resolveQueueTransport(os.Getenv)
		if resolveErr != nil {
			return fmt.Errorf(
				"resolve queue transport: %w",
				resolveErr,
			)
		}

		queueMetrics :=
			arenaqueue.FilterQueueDepthMetrics(
				metrics,
				cfg.Behaviour.QueueDepthMetric,
			)
		slots := config.AssignSlots(cfg)
		declareSlotProviders(interventions, cfg, slots, transport)

		switch transport {
		case queueTransportRedisStreams:
			queueClient, queueStore, openErr :=
				openQueueStoreWithStartupRetry(
					ctx,
					os.Getenv,
				)
			if openErr != nil {
				return fmt.Errorf(
					"open queue transport: %w",
					openErr,
				)
			}

			defer func() {
				_ = queueClient.Close()
			}()

			redisPublisher :=
				arenaqueue.NewPublisherWithTelemetry(
					queueStore,
					tracing.Provider.Tracer(
						"arena/queue",
					),
					tracing.Propagator,
				)

			redisPublisher.SetMetrics(
				queueMetrics,
			)
			redisPublisher.SetLogger(
				logger,
			)

			redisConsumer :=
				arenaqueue.NewConsumerRunnerWithTelemetry(
					queueStore,
					cfg.Service.Name,
					tracing.Provider.Tracer(
						"arena/queue",
					),
					tracing.Propagator,
				)

			redisConsumer.SetMetrics(
				queueMetrics,
				slots,
			)
			redisConsumer.SetLogger(
				logger,
				slots,
			)

			queuePublisher = redisPublisher
			consumerRunner = redisConsumer

		case queueTransportRabbitMQ:
			rabbitResources, openErr :=
				openRabbitQueueWithStartupRetry(
					ctx,
					os.Getenv,
				)
			if openErr != nil {
				return fmt.Errorf(
					"open queue transport: %w",
					openErr,
				)
			}

			defer func() {
				_ = rabbitResources.Close()
			}()

			rabbitTracer :=
				tracing.Provider.Tracer(
					"arena/queue/rabbitmq",
				)

			rabbitReconnectOwner :=
				newRabbitPublisherReconnectOwnerForRuntime(
					os.Getenv,
				)
			defer func() {
				_ = rabbitReconnectOwner.Close()
			}()

			rabbitPublishSession :=
				newRabbitRecoveringPublishSession(
					rabbitResources.publishSession,
					rabbitReconnectOwner.Open,
				)

			rabbitPublisher :=
				arenaqueue.NewRabbitPublisherWithTelemetry(
					rabbitPublishSession,
					rabbitTracer,
					tracing.Propagator,
				)
			rabbitPublisher.SetLogger(
				logger,
			)

			// D4-BLK-1: the consumer's DLQ publishes go through the same
			// recovering session (and reconnect owner) as the application
			// publisher. The consumer itself has no in-process reconnect:
			// a lost connection ends it with errRabbitConsumerConnectionLost
			// and the process exits for restart (see queue_transport.go).
			rabbitConsumer :=
				newRabbitRuntimeConsumer(
					rabbitResources.connection,
					rabbitPublishSession,
					cfg.Service.Name,
					rabbitTracer,
					tracing.Propagator,
					queueMetrics,
					logger,
					slots,
				)

			queuePublisher = rabbitPublisher
			consumerRunner = rabbitConsumer

			// RabbitMQ only, and only with runtime control enabled
			// (never by default): the bounded handler-path slowdown.
			// Kafka does not use it.
			if interventions != nil {
				consumerRunner = newSlowdownConsumerRunner(
					rabbitConsumer,
					interventions,
					slots,
				)
			}

		case queueTransportKafka:
			kafkaResources, openErr :=
				openKafkaQueueWithStartupRetry(
					ctx,
					os.Getenv,
				)
			if openErr != nil {
				return fmt.Errorf(
					"open queue transport: %w",
					openErr,
				)
			}

			defer func() {
				_ = kafkaResources.Close()
			}()

			kafkaTracer :=
				tracing.Provider.Tracer(
					"arena/queue/kafka",
				)

			kafkaPublisher :=
				arenaqueue.NewKafkaPublisherWithTelemetry(
					kafkaResources.publishSession,
					kafkaTracer,
					tracing.Propagator,
				)

			kafkaPublisher.SetLogger(
				logger,
			)

			kafkaConsumer :=
				newKafkaRuntimeConsumer(
					kafkaResources.brokers,
					kafkaResources.dlqPublishSession,
					cfg.Service.Name,
					kafkaTracer,
					tracing.Propagator,
					queueMetrics,
					logger,
					slots,
				)

			// Only with runtime control enabled (never by default).
			if interventions != nil {
				kafkaConsumer.SetPauseHub(kafkaPauses)
			}

			queuePublisher = kafkaPublisher
			consumerRunner = kafkaConsumer

		default:
			return fmt.Errorf(
				"queue transport %q reached runtime "+
					"without implementation",
				transport,
			)
		}
	}

	downstreamClient := downstream.New(
		sampler,
		productionDownstreamResolver(),
	)
	downstreamClient.Retries = metrics

	srv, err := server.New(
		cfg,
		sampler,
		server.Dependencies{
			Intervention:   withDeployVariant(businessIntervention(interventions), deployVariant, deployVariantSet),
			Downstream:     downstreamClient,
			Queue:          queuePublisher,
			Datastore:      datastoreExecutor,
			WorkContext:    work.ExecuteContext,
			Metrics:        metrics,
			MetricsHandler: metrics.Handler(),
			Logger:         logger,
			Tracer: tracing.Provider.Tracer(
				"arena/server",
			),
			Propagator: tracing.Propagator,
		},
	)
	if err != nil {
		return fmt.Errorf(
			"create arena HTTP server: %w",
			err,
		)
	}

	httpServer := &http.Server{
		Addr: fmt.Sprintf(
			":%d",
			cfg.Server.Port,
		),
		Handler: srv.Handler(),

		// Tie every request context to the process signal context. Without
		// this, http.Server.Shutdown waits for CPU-bound requests while the
		// request context remains live, defeating cancellable work.
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	consumerCtx, cancelConsumers := context.WithCancel(
		context.Background(),
	)
	defer cancelConsumers()

	var consumerWG sync.WaitGroup

	consumerErr := make(
		chan error,
		len(cfg.Consumers),
	)

	if consumerRunner != nil {
		for _, consumerCfg := range cfg.Consumers {
			consumerCfg := consumerCfg

			consumerWG.Add(1)

			go func() {
				defer consumerWG.Done()

				err := consumerRunner.Run(
					consumerCtx,
					consumerCfg,
					consumerRuntimeHandler(
						sampler,
						consumerCfg,
						srv,
					),
				)

				if err != nil {
					select {
					case consumerErr <- err:
					default:
					}
				}
			}()
		}
	}

	serveErr := make(chan error, 1)

	go func() {
		err := httpServer.ListenAndServe()

		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}

		serveErr <- err
	}()

	var (
		runErr         error
		serverReturned bool
	)

	select {
	case <-ctx.Done():

	case err := <-consumerErr:
		if err != nil {
			runErr = fmt.Errorf(
				"consumer runtime failed: %w",
				err,
			)
		}

	case err := <-serveErr:
		serverReturned = true

		if err != nil {
			runErr = fmt.Errorf(
				"HTTP runtime failed: %w",
				err,
			)
		}
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(
		context.Background(),
		shutdownTimeout,
	)

	shutdownErr := httpServer.Shutdown(
		shutdownCtx,
	)

	cancelShutdown()

	// Stop queue work only after HTTP admission has stopped.
	cancelConsumers()
	consumerWG.Wait()

	if !serverReturned {
		err := <-serveErr

		if runErr == nil && err != nil {
			runErr = fmt.Errorf(
				"HTTP runtime failed during shutdown: %w",
				err,
			)
		}
	}

	if runErr == nil && shutdownErr != nil {
		runErr = fmt.Errorf(
			"graceful HTTP shutdown failed: %w",
			shutdownErr,
		)
	}

	return runErr
}

func requiresQueue(
	cfg config.Config,
) bool {
	if len(cfg.Consumers) > 0 {
		return true
	}

	for _, endpoint := range cfg.Endpoints {
		for _, call := range endpoint.Calls {
			if call.Kind == "async_publish" {
				return true
			}
		}
	}

	return false
}

func resolveQueueRedisPoolSize(
	getenv func(string) string,
) (int, error) {
	if getenv == nil {
		return 0, fmt.Errorf(
			"environment reader is required",
		)
	}

	raw := strings.TrimSpace(
		getenv(queueRedisPoolSizeEnv),
	)

	if raw == "" {
		return config.DefaultQueueRedisPoolSize, nil
	}

	poolSize, err := strconv.Atoi(raw)
	if err != nil || poolSize <= 0 {
		return 0, fmt.Errorf(
			"%s must be a positive integer",
			queueRedisPoolSizeEnv,
		)
	}

	return poolSize, nil
}

func openQueueStore(
	ctx context.Context,
	getenv func(string) string,
) (*redis.Client, arenaqueue.Store, error) {
	if ctx == nil {
		return nil, nil, fmt.Errorf(
			"queue context is required",
		)
	}

	if getenv == nil {
		return nil, nil, fmt.Errorf(
			"environment reader is required",
		)
	}

	addr := strings.TrimSpace(
		getenv(queueRedisAddrEnv),
	)

	if addr == "" {
		return nil, nil, fmt.Errorf(
			"%s is required when Redis Streams are configured",
			queueRedisAddrEnv,
		)
	}

	poolSize, err := resolveQueueRedisPoolSize(
		getenv,
	)
	if err != nil {
		return nil, nil, err
	}

	client := redis.NewClient(
		&redis.Options{
			Addr:     addr,
			PoolSize: poolSize,
		},
	)

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()

		return nil, nil, fmt.Errorf(
			"queue Redis ping failed: %w",
			err,
		)
	}

	return client, arenaqueue.NewRedisStore(client), nil
}

type consumerContinuation interface {
	Continue(context.Context, string) error
}

func consumerRuntimeHandler(
	sampler *config.Sampler,
	cfg config.ConsumerConfig,
	continuation consumerContinuation,
) arenaqueue.Handler {
	workHandler := consumerWorkHandler(
		sampler,
		cfg,
	)

	return func(
		ctx context.Context,
		message arenaqueue.Message,
	) error {
		if err := workHandler(
			ctx,
			message,
		); err != nil {
			return err
		}

		if cfg.ContinuePath == "" {
			// Frozen Day 3 behavior: consumer work only.
			return nil
		}

		if continuation == nil {
			return fmt.Errorf(
				"consumer continuation is required for continue_path %q",
				cfg.ContinuePath,
			)
		}

		if err := continuation.Continue(
			ctx,
			cfg.ContinuePath,
		); err != nil {
			return fmt.Errorf(
				"consumer continuation failed: %w",
				err,
			)
		}

		return nil
	}
}

func consumerWorkHandler(
	sampler *config.Sampler,
	cfg config.ConsumerConfig,
) arenaqueue.Handler {
	return func(
		ctx context.Context,
		_ arenaqueue.Message,
	) error {
		result, err := work.ExecuteContext(
			ctx,
			sampler,
			cfg.Work,
		)
		if err != nil {
			return fmt.Errorf(
				"consumer work failed: %w",
				err,
			)
		}

		// Keep generated allocation reachable through the handler lifetime.
		if len(result.Allocation) > 0 {
			_ = result.Allocation[len(result.Allocation)-1]
		}

		return nil
	}
}

func emitFatal(
	writer io.Writer,
	err error,
) {
	if writer == nil {
		return
	}

	reason := "runtime_initialization_or_execution_failed"

	if isStartupDependencyError(err) {
		reason = "dependency_startup_failed"
	}

	// Never print raw initialization errors here. They may contain dependency
	// addresses, datastore DSNs, queue identities, or collector endpoints.
	_ = json.NewEncoder(writer).Encode(
		map[string]any{
			"event":       "process_exit",
			"service":     "arena-node",
			"role":        "runtime",
			"version":     "",
			"deploy_sha":  "",
			"request_id":  "",
			"trace_id":    "",
			"span_id":     "",
			"order_id":    "",
			"event_id":    "",
			"decision_id": "",
			"outcome":     "error",
			"reason":      reason,
		},
	)
}

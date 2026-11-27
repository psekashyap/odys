package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

const requestTimeout = 2 * time.Second

type requestSender interface {
	Send(
		context.Context,
		string,
	) error
}

type httpRequestSender struct {
	client *http.Client
}

func (s *httpRequestSender) Send(
	ctx context.Context,
	target string,
) error {
	if s == nil || s.client == nil {
		return fmt.Errorf(
			"HTTP sender is not configured",
		)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		target,
		nil,
	)
	if err != nil {
		return fmt.Errorf(
			"create traffic request: %w",
			err,
		)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf(
			"send traffic request: %w",
			err,
		)
	}
	defer resp.Body.Close()

	_, _ = io.Copy(
		io.Discard,
		io.LimitReader(resp.Body, 64*1024),
	)

	// HTTP failure responses are observations produced by the Arena.
	// They must not terminate the load generator.
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	if err := run(
		ctx,
		os.Args[1:],
	); err != nil {
		// Do not print target URLs or raw transport errors here.
		fmt.Fprintln(
			os.Stderr,
			"arena-traffic terminated",
		)
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"runtime context is required",
		)
	}

	flags := flag.NewFlagSet(
		"arena-traffic",
		flag.ContinueOnError,
	)
	flags.SetOutput(io.Discard)

	configPath := flags.String(
		"config",
		"",
		"path to strict traffic JSON configuration",
	)

	if err := flags.Parse(args); err != nil {
		return fmt.Errorf(
			"parse traffic flags: %w",
			err,
		)
	}

	if strings.TrimSpace(*configPath) == "" {
		return fmt.Errorf(
			"-config is required",
		)
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}

	sender := &httpRequestSender{
		client: &http.Client{
			Timeout: requestTimeout,
		},
	}

	return runTraffic(
		ctx,
		cfg,
		sender,
	)
}

func loadConfig(
	path string,
) (traffic.Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return traffic.Config{}, fmt.Errorf(
			"open traffic config: %w",
			err,
		)
	}
	defer file.Close()

	var cfg traffic.Config

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&cfg); err != nil {
		return traffic.Config{}, fmt.Errorf(
			"decode traffic config: %w",
			err,
		)
	}

	var trailing any

	err = decoder.Decode(&trailing)
	if !errors.Is(err, io.EOF) {
		if err == nil {
			return traffic.Config{}, fmt.Errorf(
				"traffic config contains trailing JSON value",
			)
		}

		return traffic.Config{}, fmt.Errorf(
			"decode trailing traffic config data: %w",
			err,
		)
	}

	if err := cfg.Validate(); err != nil {
		return traffic.Config{}, fmt.Errorf(
			"validate traffic config: %w",
			err,
		)
	}

	return cfg, nil
}

func runOneRequest(
	ctx context.Context,
	cfg traffic.Config,
	sender requestSender,
	sequence uint64,
) error {
	if sender == nil {
		return fmt.Errorf(
			"traffic sender is required",
		)
	}

	targets := cfg.TargetURLs()
	target := traffic.SelectTarget(
		targets,
		sequence,
	)

	if target == "" {
		return fmt.Errorf(
			"traffic target is unavailable",
		)
	}

	return sender.Send(
		ctx,
		target,
	)
}

// maxInFlight bounds how many requests the generator may have outstanding
// at once. A request is bounded by requestTimeout, and the configured rate
// is bounded by traffic.MaxRequestsPerSecond, so a world that answers
// nothing at all still cannot exceed this; it exists so that an unforeseen
// stall cannot turn the generator into an unbounded source of goroutines
// and connections inside the episode's own node.
const maxInFlight = int(requestTimeout/time.Second+1) * traffic.MaxRequestsPerSecond

// runTraffic drives the configured profile as an OPEN-LOOP arrival process:
// request N is dispatched at its scheduled instant, started + N intervals,
// whatever earlier requests are still in flight.
//
// The DAY4_FINAL loop was closed-loop and single-flight: it slept one
// interval and then sent one request synchronously, so the realized rate was
// 1/(interval + service time) and every slowdown of the world silently
// reduced the offered load -- classic coordinated omission. A fault that
// added latency therefore showed up as less traffic rather than as slower
// traffic, and the baseline the incident is compared against was never the
// rate the plan asked for (DB5-009).
//
// Arrival instants are absolute, so a late dispatch does not push the whole
// schedule out; the generator catches up instead of drifting.
func runTraffic(
	ctx context.Context,
	cfg traffic.Config,
	sender requestSender,
) error {
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf(
			"invalid traffic runtime config: %w",
			err,
		)
	}

	if sender == nil {
		return fmt.Errorf(
			"traffic sender is required",
		)
	}

	// inFlight is the concurrency bound; a slot is held for the whole life
	// of one request.
	inFlight := make(chan struct{}, maxInFlight)

	var wg sync.WaitGroup
	defer wg.Wait()

	// nextOffset is the offset of the next arrival from the start. A
	// fractional configuration follows its exact arrival schedule
	// (internal/arrival): arrival k is the first nanosecond its plan has
	// offered k requests, so a rate below one request per second is
	// honoured exactly and no rate is overdriven by timer rounding. An
	// integer configuration keeps the DAY4_FINAL 1/rate interval.
	var nextOffset func(time.Duration) time.Duration
	if cfg.Fractional() {
		plan, err := cfg.ArrivalPlan()
		if err != nil {
			return fmt.Errorf("invalid traffic runtime config: %w", err)
		}
		schedule := plan.Schedule()
		nextOffset = func(time.Duration) time.Duration { return schedule.Next() }
	} else {
		nextOffset = func(previous time.Duration) time.Duration {
			return previous + time.Second/time.Duration(cfg.RateAt(previous))
		}
	}

	started := time.Now()

	// V2 targeted streams (traffic.Config.TargetedStreams): each is its
	// own open-loop steady schedule to one service's /work, sharing the
	// in-flight bound. With none configured nothing here runs and the
	// generator is the unchanged entry-traffic loop below.
	for _, stream := range cfg.TargetedStreams {
		schedule := stream.ArrivalPlan().Schedule()
		url := stream.TargetedURL()
		wg.Add(1)
		go func() {
			defer wg.Done()
			driveTargetedStream(ctx, started, schedule.Next, inFlight, &wg, func() { _ = sender.Send(ctx, url) })
		}()
	}

	var offset time.Duration

	var sequence uint64

	for {
		if err := ctx.Err(); err != nil {
			return nil
		}

		// Every offset is strictly later than the previous one, so the
		// loop always waits on a timer; it never spins.
		offset = nextOffset(offset)

		timer := time.NewTimer(
			time.Until(started.Add(offset)),
		)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return nil

		case <-timer.C:
		}

		select {
		case inFlight <- struct{}{}:
		default:
			// The bound is reached: skip this arrival rather than grow
			// without limit. The schedule is absolute, so the generator
			// resumes on it as soon as requests complete.
			sequence++

			continue
		}

		wg.Add(1)

		go func(sequence uint64) {
			defer wg.Done()
			defer func() { <-inFlight }()

			// Transport failures and application failures are signals
			// produced by the Arena. The load generator stays alive and
			// continues the profile.
			_ = runOneRequest(
				ctx,
				cfg,
				sender,
				sequence,
			)
		}(sequence)

		sequence++
	}
}

// driveTargetedStream dispatches one targeted stream's arrivals at their
// absolute scheduled offsets from started, open-loop, skipping an arrival
// when the shared in-flight bound is reached (the entry loop's rule).
func driveTargetedStream(
	ctx context.Context,
	started time.Time,
	next func() time.Duration,
	inFlight chan struct{},
	wg *sync.WaitGroup,
	send func(),
) {
	for {
		offset := next()
		timer := time.NewTimer(time.Until(started.Add(offset)))
		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-timer.C:
		}
		select {
		case inFlight <- struct{}{}:
		default:
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-inFlight }()
			send()
		}()
	}
}

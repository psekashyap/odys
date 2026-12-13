package work

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

// cpuSink makes the CPU work observable outside burnCPU so the compiler cannot
// prove the calculation is dead. atomic.Uint64 also keeps concurrent request
// execution race-safe.
var cpuSink atomic.Uint64

type Result struct {
	CPUDuration time.Duration
	Allocation  []byte
}

// Execute preserves the original API for callers that intentionally have no
// cancellation context.
func Execute(
	sampler *config.Sampler,
	cfg config.WorkConfig,
) (Result, error) {
	return ExecuteContext(
		context.Background(),
		sampler,
		cfg,
	)
}

// ExecuteContext performs configured work while honoring request/consumer
// cancellation.
func ExecuteContext(
	ctx context.Context,
	sampler *config.Sampler,
	cfg config.WorkConfig,
) (Result, error) {
	if ctx == nil {
		return Result{}, fmt.Errorf("work context is required")
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	cpuMs, err := sampler.Sample(cfg.CPUMs)
	if err != nil {
		return Result{}, fmt.Errorf("sample cpu_ms: %w", err)
	}

	allocKB, err := sampler.Sample(cfg.AllocKB)
	if err != nil {
		return Result{}, fmt.Errorf("sample alloc_kb: %w", err)
	}

	cpuDuration, err := millisecondsDuration(cpuMs)
	if err != nil {
		return Result{}, fmt.Errorf("cpu_ms: %w", err)
	}

	allocationBytes, err := kibibytesToBytes(allocKB)
	if err != nil {
		return Result{}, fmt.Errorf("alloc_kb: %w", err)
	}

	if err := burnCPUContext(
		ctx,
		cpuDuration,
	); err != nil {
		return Result{}, fmt.Errorf("cpu work: %w", err)
	}

	allocation, err := allocateAndTouchContext(
		ctx,
		allocationBytes,
	)
	if err != nil {
		return Result{}, fmt.Errorf("allocation work: %w", err)
	}

	return Result{
		CPUDuration: cpuDuration,
		Allocation:  allocation,
	}, nil
}

// burnCPU is retained for existing deterministic duration tests.
func burnCPU(duration time.Duration) {
	_ = burnCPUContext(
		context.Background(),
		duration,
	)
}

func burnCPUContext(
	ctx context.Context,
	duration time.Duration,
) error {
	if ctx == nil {
		return fmt.Errorf("work context is required")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if duration <= 0 {
		return nil
	}

	deadline := time.Now().Add(duration)
	x := cpuSink.Load() | 1

	var iterations uint64

	for time.Now().Before(deadline) {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		x += 0x9e3779b97f4a7c15

		iterations++

		// Avoid a context lookup on every arithmetic iteration while still
		// providing prompt cancellation for CPU-bound work.
		if iterations&1023 == 0 {
			if err := ctx.Err(); err != nil {
				cpuSink.Store(x)
				return err
			}
		}
	}

	cpuSink.Store(x)
	return ctx.Err()
}

// allocateAndTouch is retained for existing direct unit tests.
func allocateAndTouch(size int) []byte {
	allocation, _ := allocateAndTouchContext(
		context.Background(),
		size,
	)

	return allocation
}

func allocateAndTouchContext(
	ctx context.Context,
	size int,
) ([]byte, error) {
	if ctx == nil {
		return nil, fmt.Errorf("work context is required")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if size <= 0 {
		return nil, nil
	}

	b := make([]byte, size)

	const page = 4096

	for i := 0; i < len(b); i += page {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		b[i] = byte(i)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	b[len(b)-1] = byte(len(b))

	return b, nil
}

func millisecondsDuration(
	ms float64,
) (time.Duration, error) {
	if math.IsNaN(ms) ||
		math.IsInf(ms, 0) ||
		ms < 0 {
		return 0, fmt.Errorf(
			"must be finite and non-negative",
		)
	}

	nanos := ms * float64(time.Millisecond)

	// float64(math.MaxInt64) rounds to 2^63, so comparing against
	// float64(MaxInt64) is unsafe. Reject the exclusive signed boundary.
	if math.IsInf(nanos, 0) ||
		nanos >= math.Ldexp(1, 63) {
		return 0, fmt.Errorf(
			"value exceeds time.Duration capacity",
		)
	}

	return time.Duration(nanos), nil
}

func kibibytesToBytes(
	kb float64,
) (int, error) {
	if math.IsNaN(kb) ||
		math.IsInf(kb, 0) ||
		kb < 0 {
		return 0, fmt.Errorf(
			"must be finite and non-negative",
		)
	}

	bytes := math.Round(kb * 1024)
	intLimit := math.Ldexp(
		1,
		strconv.IntSize-1,
	)

	if math.IsNaN(bytes) ||
		math.IsInf(bytes, 0) ||
		bytes >= intLimit {
		return 0, fmt.Errorf(
			"value exceeds addressable allocation size",
		)
	}

	return int(bytes), nil
}

// SinkValue is intentionally small and primarily useful to prove the work
// calculation remains externally observable in tests.
func SinkValue() uint64 {
	return cpuSink.Load()
}

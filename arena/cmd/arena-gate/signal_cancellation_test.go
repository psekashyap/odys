package main

import (
	"context"
	"testing"
	"time"
)

func TestV7RunContextUsesSignalCancellationAndStopsHandler(t *testing.T) {
	var signalCancel context.CancelFunc
	stopped := false
	d := deps{signals: func(parent context.Context) (context.Context, func()) {
		ctx, cancel := context.WithCancel(parent)
		signalCancel = cancel
		return ctx, func() { stopped = true; cancel() }
	}}
	ctx, stop := runContext(context.Background(), d, time.Minute)
	if signalCancel == nil {
		t.Fatal("signal handler was not installed")
	}
	signalCancel() // first SIGINT/SIGTERM reaches the gate as cancellation
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("gate did not receive signal cancellation")
	}
	stop()
	if !stopped {
		t.Fatal("signal handler was not restored after the gate")
	}
}

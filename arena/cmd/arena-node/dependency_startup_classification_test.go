package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestD4BLK6StartupDependencyFailureGetsSafeFatalClassification(
	t *testing.T,
) {
	secretErr := errors.New(
		"dial tcp 10.0.0.9:5432: connection refused secret=do-not-print",
	)

	startupErr := retryStartupDependency(
		context.Background(),
		startupRetryPolicy{
			MaxAttempts:    1,
			AttemptTimeout: time.Second,
			Backoff:        0,
		},
		func(context.Context) error {
			return secretErr
		},
	)
	if startupErr == nil {
		t.Fatal("startup dependency failure unexpectedly succeeded")
	}

	wrappedStartupErr := fmt.Errorf(
		"open configured dependency: %w",
		startupErr,
	)

	if !isStartupDependencyError(wrappedStartupErr) {
		t.Fatal("wrapped startup failure lost dependency classification")
	}

	var output bytes.Buffer

	emitFatal(&output, wrappedStartupErr)

	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatalf("decode fatal record: %v", err)
	}

	if got := record["reason"]; got != "dependency_startup_failed" {
		t.Fatalf(
			"fatal reason=%v want dependency_startup_failed",
			got,
		)
	}

	rendered := output.String()

	for _, forbidden := range []string{
		"10.0.0.9",
		"5432",
		"connection refused",
		"secret=do-not-print",
		"dial tcp",
	} {
		if strings.Contains(rendered, forbidden) {
			t.Fatalf(
				"fatal record leaked dependency detail %q: %s",
				forbidden,
				rendered,
			)
		}
	}
}

func TestD4BLK6GenericRuntimeFailureKeepsGenericFatalClassification(
	t *testing.T,
) {
	var output bytes.Buffer

	emitFatal(
		&output,
		errors.New("synthetic generic runtime failure"),
	)

	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatalf("decode fatal record: %v", err)
	}

	if got := record["reason"]; got !=
		"runtime_initialization_or_execution_failed" {
		t.Fatalf(
			"fatal reason=%v want generic runtime classification",
			got,
		)
	}
}

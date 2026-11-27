package main

import "testing"

func TestProductionDownstreamResolverUsesArenaServicePort(
	t *testing.T,
) {
	resolver := productionDownstreamResolver()

	got, err := resolver.Resolve("svc-014")
	if err != nil {
		t.Fatalf(
			"resolve production downstream: %v",
			err,
		)
	}

	const want = "http://svc-014:8080"

	if got != want {
		t.Fatalf(
			"production downstream address=%q want %q",
			got,
			want,
		)
	}
}

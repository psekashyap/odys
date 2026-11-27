package downstream

import (
	"testing"
)

func TestDay4AProductionDNSResolverIncludesExplicitServicePort(
	t *testing.T,
) {
	resolver := DNSResolver{
		Scheme: "http",
		Port:   8080,
	}

	got, err := resolver.Resolve("svc-014")
	if err != nil {
		t.Fatalf(
			"Resolve: %v",
			err,
		)
	}

	const want = "http://svc-014:8080"

	if got != want {
		t.Fatalf(
			"resolved address=%q want %q",
			got,
			want,
		)
	}
}

func TestDay4AProductionDNSResolverRejectsMissingServicePort(
	t *testing.T,
) {
	resolver := DNSResolver{
		Scheme: "http",
	}

	if _, err := resolver.Resolve("svc-014"); err == nil {
		t.Fatal(
			"resolver without explicit service port unexpectedly accepted",
		)
	}
}

func TestDay4AProductionDNSResolverRejectsInvalidServicePort(
	t *testing.T,
) {
	for _, port := range []int{
		-1,
		0,
		65536,
	} {
		resolver := DNSResolver{
			Scheme: "http",
			Port:   port,
		}

		if _, err := resolver.Resolve("svc-014"); err == nil {
			t.Fatalf(
				"invalid port %d unexpectedly accepted",
				port,
			)
		}
	}
}

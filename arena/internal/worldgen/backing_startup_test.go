package worldgen

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startupProbeOf parses the startupProbe block of one rendered container.
func startupProbeOf(t *testing.T, manifest string) (StartupProbeBudget, bool) {
	t.Helper()
	i := strings.Index(manifest, "startupProbe:")
	if i < 0 {
		return StartupProbeBudget{}, false
	}
	block := manifest[i:]
	if j := strings.Index(block, "readinessProbe:"); j > 0 {
		block = block[:j]
	}
	field := func(name string) int {
		m := regexp.MustCompile(name + `: (\d+)`).FindStringSubmatch(block)
		if m == nil {
			return 0
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return StartupProbeBudget{
		InitialDelaySeconds: field("initialDelaySeconds"),
		PeriodSeconds:       field("periodSeconds"),
		FailureThreshold:    field("failureThreshold"),
	}, true
}

func TestBackingStartupProbesMatchRender(t *testing.T) {
	rendered := map[string]string{
		"rabbitmq": renderRabbitMQDeployment("mq-rabbit-001"),
		"kafka":    renderKafkaDeployment("mq-kafka-001"),
		"minio":    renderMinIODeployment("obj-minio-001"),
	}
	for provider, manifest := range rendered {
		got, ok := startupProbeOf(t, manifest)
		if !ok {
			t.Fatalf("%s renders no startupProbe", provider)
		}
		if want := BackingStartupProbes[provider]; got != want {
			t.Fatalf("%s startupProbe rendered %+v, BackingStartupProbes says %+v", provider, got, want)
		}
	}
	for provider, manifest := range map[string]string{
		"redis_streams": renderRedisDeployment("mq-redis-001", ProviderCapacitySpec{}),
		"postgres":      renderPostgresDeployment("ds-001", ProviderCapacitySpec{}),
	} {
		if _, ok := startupProbeOf(t, manifest); ok {
			t.Fatalf("%s renders a startupProbe: add it to BackingStartupProbes", provider)
		}
		if BackingStartupAllowance(provider) != 0 {
			t.Fatalf("%s has a startup allowance without a rendered probe", provider)
		}
	}
	if a := BackingStartupAllowance("rabbitmq"); a != 60*time.Second {
		t.Fatalf("rabbitmq startup allowance %s, want 60s (30 x 2 s)", a)
	}
	if a := BackingStartupAllowance("kafka"); a != 90*time.Second {
		t.Fatalf("kafka startup allowance %s, want 90s (45 x 2 s)", a)
	}
}

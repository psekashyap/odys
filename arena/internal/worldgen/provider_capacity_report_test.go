package worldgen

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

type providerCapacityReportFile struct {
	Resources []ProviderCapacityReport `json:"resources"`
}

func TestA08dGeneratedWorldEmitsDeterministicPrivateProviderCapacityReport(
	t *testing.T,
) {
	first, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate first world: %v", err)
	}

	second, err := Generate(
		baseGenerationInput(
			46001,
			"medium_mixed",
		),
	)
	if err != nil {
		t.Fatalf("generate second world: %v", err)
	}

	const path = "private/provider_capacity.json"

	firstRaw, ok := first.Files[path]
	if !ok {
		t.Fatalf(
			"deterministic bundle missing %q",
			path,
		)
	}

	secondRaw, ok := second.Files[path]
	if !ok {
		t.Fatalf(
			"second deterministic bundle missing %q",
			path,
		)
	}

	if !bytes.Equal(firstRaw, secondRaw) {
		t.Fatal(
			"same-seed provider capacity report is not deterministic",
		)
	}

	var file providerCapacityReportFile

	if err := json.Unmarshal(
		firstRaw,
		&file,
	); err != nil {
		t.Fatalf(
			"decode provider capacity report: %v",
			err,
		)
	}

	expectedReports := 0

	for _, resource := range first.World.Datastores {
		switch resource.Kind {
		case "postgres", "redis":
			expectedReports++

		case "minio":
			// Scheduling resources are authoritative for MinIO.
			// Do not fabricate a provider connection/client ceiling.

		default:
			t.Fatalf(
				"unsupported physical resource %q kind=%q",
				resource.Name,
				resource.Kind,
			)
		}
	}

	if len(file.Resources) != expectedReports {
		t.Fatalf(
			"capacity reports=%d ceiling-bearing resources=%d physical resources=%d",
			len(file.Resources),
			expectedReports,
			len(first.World.Datastores),
		)
	}

	resourceByName := make(
		map[string]DatastoreResourceSpec,
		len(first.World.Datastores),
	)

	for _, resource := range first.World.Datastores {
		resourceByName[resource.Name] = resource
	}

	names := make(
		[]string,
		0,
		len(file.Resources),
	)

	for _, report := range file.Resources {
		names = append(
			names,
			report.Resource,
		)

		resource, ok := resourceByName[report.Resource]
		if !ok {
			t.Fatalf(
				"capacity report references unknown resource %q",
				report.Resource,
			)
		}

		if report.Kind != resource.Kind {
			t.Fatalf(
				"resource %q report kind=%q world kind=%q",
				report.Resource,
				report.Kind,
				resource.Kind,
			)
		}

		if report.ReservedHeadroom != resource.Capacity.Headroom {
			t.Fatalf(
				"resource %q report headroom=%v world headroom=%v",
				report.Resource,
				report.ReservedHeadroom,
				resource.Capacity.Headroom,
			)
		}

		configuredCapacity := 0

		switch resource.Kind {
		case "postgres":
			configuredCapacity =
				resource.Capacity.MaxConnections

		case "redis":
			configuredCapacity =
				resource.Capacity.MaxClients

		default:
			t.Fatalf(
				"unsupported resource %q kind=%q",
				resource.Name,
				resource.Kind,
			)
		}

		if report.ConfiguredCapacity != configuredCapacity {
			t.Fatalf(
				"resource %q configured=%d want %d",
				report.Resource,
				report.ConfiguredCapacity,
				configuredCapacity,
			)
		}

		wantSafe := int(
			math.Floor(
				float64(configuredCapacity) *
					(1 - resource.Capacity.Headroom),
			),
		)

		if report.SafeCapacity != wantSafe {
			t.Fatalf(
				"resource %q safe_capacity=%d want %d",
				report.Resource,
				report.SafeCapacity,
				wantSafe,
			)
		}

		wantDemand := generatedResourceDemand(
			t,
			first.World,
			resource,
		)

		if report.Demand != wantDemand {
			t.Fatalf(
				"resource %q demand=%d want %d",
				report.Resource,
				report.Demand,
				wantDemand,
			)
		}

		if !report.Passed {
			t.Fatalf(
				"generated healthy resource %q failed capacity",
				report.Resource,
			)
		}
	}

	sorted := append(
		[]string(nil),
		names...,
	)
	sort.Strings(sorted)

	for i := range names {
		if names[i] != sorted[i] {
			t.Fatalf(
				"capacity reports not deterministically ordered: %v",
				names,
			)
		}
	}
}

func generatedResourceDemand(
	t *testing.T,
	world WorldSpec,
	resource DatastoreResourceSpec,
) int {
	t.Helper()

	switch resource.Kind {
	case "postgres":
		return len(resource.Services) *
			config.DefaultDatastorePoolSize

	case "redis":
		demand := len(resource.Services) *
			config.DefaultDatastorePoolSize

		queueActors := make(map[string]struct{})

		for _, queue := range world.Queues {
			if queue.BackingResource != resource.Name {
				continue
			}

			queueActors[queue.Producer] = struct{}{}
			queueActors[queue.Consumer] = struct{}{}
		}

		demand += len(queueActors) *
			config.DefaultQueueRedisPoolSize

		return demand

	default:
		t.Fatalf(
			"unsupported resource %q kind=%q",
			resource.Name,
			resource.Kind,
		)
		return 0
	}
}

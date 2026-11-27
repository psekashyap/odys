// Package factory holds the Factory-v4 evaluator-side data contracts: the
// provenance of an episode (schema v2), the requested-vs-achieved healthy
// load qualification, telemetry completeness (schema v2), the topology
// diversity sidecar and the post-episode data-quality (DQ) sidecar.
//
// Everything here is EVALUATOR-class: none of it is Brain-visible, and no
// brainview artifact may import this package. The conceptual order is
//
//	world generation -> execution -> scientific admission (dataset.Decide)
//	-> DQ sidecar -> cumulative DQ review -> dataset fitness
//
// and the DQ layer reads the scientific verdict but never rewrites it.
package factory

import "github.com/psekashyap/odys/arena/internal/worldgen"

// Explicit Factory-v4 contract versions. A sidecar always names the
// contract that produced it; a reader refuses any other.
const (
	// GenerationConfigVersion is the generation semantics Factory-v4
	// worlds are produced with.
	GenerationConfigVersion = worldgen.GenerationConfigVersion
	// DatasetQualityContract versions the DQ fitness rules and the load
	// qualification criteria. v2 (Repair4): world-workload CPU and memory
	// (kubelet readings) are required, classified evidence, and a sidecar
	// carries their resource_usage record; v1 had no CPU/memory collector.
	DatasetQualityContract = "v2"
	// TelemetryCompletenessSchema versions the per-signal completeness
	// record (five explicit states, never zero-filled).
	TelemetryCompletenessSchema = "v2"
	// ProvenanceSchema versions the episode provenance record.
	ProvenanceSchema = "v2"
	// TopologyFingerprintVersion versions the topology fingerprint and
	// novelty definition.
	TopologyFingerprintVersion = "v1"
)

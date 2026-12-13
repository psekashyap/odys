package live

import (
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// Provider-specific mapping for F-MINIO-LATENCY. MinIO is an ordinary
// datastore slot (dN) behind the existing datastore executor, so the actuator
// reuses the DATASTORE_LATENCY runtime intervention F5 already drives: delay
// is added at the arena-node datastore-operation boundary. Objects, buckets,
// the MinIO server and its credentials/TLS configuration are never touched,
// and no second MinIO client exists here. D4-BLK-4 (MinIO image digest not
// anonymously pullable) is not repaired: an unpullable image is recorded as
// BLOCKED_BY_DAY4.

func init() {
	// UNVERIFIED(F-MINIO-LATENCY): provider plumbing implemented but never
	// executed against a real provider. Registry-disabled until post-DAY4_FINAL qualification.
	controlOps["minio.latency"] = controlOp{
		op: intervention.DatastoreLatency, slot: true, provider: "minio", param: "latency_ms",
	}
}

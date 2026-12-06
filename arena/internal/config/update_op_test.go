package config

import "testing"

// TestUpdateOperationIsPostgresOnly: the contention-row "update" is part of
// the PostgreSQL datastore grammar only.
func TestUpdateOperationIsPostgresOnly(t *testing.T) {
	c := Config{Datastores: map[string]DatastoreConfig{
		"pg": {Kind: "postgres"}, "cache": {Kind: "redis"}, "blob": {Kind: "minio"},
	}}
	op := func(ref string) DatastoreOp {
		return DatastoreOp{Ref: ref, Op: "update", HitRatio: 1, Rows: Dist{Kind: "fixed", Value: 1}, CostMs: Dist{Kind: "fixed", Value: 0}}
	}
	if err := c.validateDatastoreOp(op("pg"), "op"); err != nil {
		t.Fatalf("postgres update refused: %v", err)
	}
	for _, ref := range []string{"cache", "blob"} {
		if err := c.validateDatastoreOp(op(ref), "op"); err == nil {
			t.Errorf("%s accepted an update", ref)
		}
	}
}

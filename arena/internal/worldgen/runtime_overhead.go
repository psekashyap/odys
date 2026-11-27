package worldgen

// Runtime overhead constants (D6-RC-03).
//
// The v2 model charged a consumer record only its generated cpu_ms and
// fixed datastore constants. Live, run 04 of D6_ROOTCAUSE_01 (seed
// 335556, medium_mixed, legacy Redis Streams, healthy, entry 1.04 RPS, no
// shedding/retries/DLQ) measured all 27 consumers' median service time at
// a median 1.5x (max 10.3x) of that budget. Regressing the excess on the
// executed operation counts of each continuation showed:
//
//   - each execution touching MinIO costs up to ~54 ms more than the
//     modelled SET+GET 2 ms (single-MinIO continuations: +10..+56 ms);
//   - each publish ~2-5 ms; each HTTP hop and Postgres/Redis op ~0-2 ms
//     at healthy load.
//
// The constants below are the smallest round values that make the model
// an upper bound of every one of the 27 measured medians (checked by
// TestD6RC03Golden335556BudgetsBoundLiveServiceTime):
//
//	HTTP hop 2 ms, publish 5 ms, consumed record 2 ms, MinIO +54 ms.
//
// Uncertainty. The calibration is one healthy world on one provider. No
// healthy Kafka or RabbitMQ world was observed (every such diagnostic world
// collapsed under amplification), so the broker values are a conservative
// prior, not a measurement: a synchronous Kafka ProduceSync (acks=all) plus
// a synchronous per-record CommitRecords, or a RabbitMQ publish plus ack,
// is charged twice the Redis-calibrated publish and 2.5x the record cost.
// Post-repair qualification must re-measure these; they may only be
// lowered on measured evidence. Constants only ever add time, so they can
// lower, never raise, any capacity (TestD6RC03OverheadIsMonotonic).
const (
	overheadHTTPHopMs        = 2
	overheadRedisPublishMs   = 5
	overheadRedisConsumeMs   = 2
	overheadBrokerPublishMs  = 10
	overheadBrokerConsumeMs  = 5
	overheadMinIOExecutionMs = 54
)

// RuntimeOverheadForProvider returns the documented overhead for a world
// whose queues are realized by provider ("" for a queue-free world). An
// unrecognized provider gets the conservative broker values.
func RuntimeOverheadForProvider(provider string) RuntimeOverhead {
	o := RuntimeOverhead{
		HTTPHopMs:       overheadHTTPHopMs,
		PublishMs:       overheadBrokerPublishMs,
		ConsumeRecordMs: overheadBrokerConsumeMs,
		DatastoreExtraMs: map[string]float64{
			"minio": overheadMinIOExecutionMs,
		},
	}

	switch provider {
	case "", "redis_streams", "legacy_redis_streams":
		o.PublishMs = overheadRedisPublishMs
		o.ConsumeRecordMs = overheadRedisConsumeMs
	}

	return o
}

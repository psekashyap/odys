package main

import (
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

func TestV7DeclareSlotProvidersUsesNodeConfiguration(t *testing.T) {
	cfg := config.Config{
		Datastores: map[string]config.DatastoreConfig{
			"cache": {Kind: "redis"}, "objects": {Kind: "minio"},
		},
		Consumers: []config.ConsumerConfig{{Queue: "orders", Concurrency: 1}},
	}
	slots := config.AssignSlots(cfg)
	redisSlot, _ := slots.DatastoreSlot("cache")
	minioSlot, _ := slots.DatastoreSlot("objects")
	queueSlot, _ := slots.QueueSlot("orders")
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	for _, transport := range []string{"kafka", "rabbitmq"} {
		t.Run(transport, func(t *testing.T) {
			r := intervention.NewRegistry(func() time.Time { return now })
			declareSlotProviders(r, cfg, slots, transport)
			cases := []struct {
				name                  string
				op                    intervention.Operation
				slot, provider, param string
				accept                bool
			}{
				{"redis on redis", intervention.DatastoreLatency, redisSlot, "redis", "latency_ms", true},
				{"redis on minio", intervention.DatastoreLatency, minioSlot, "redis", "latency_ms", false},
				{"minio on minio", intervention.DatastoreLatency, minioSlot, "minio", "latency_ms", true},
				{"minio on redis", intervention.DatastoreLatency, redisSlot, "minio", "latency_ms", false},
				{"matching queue", intervention.ConsumerSlowdown, queueSlot, transport, "delay_ms", true},
				{"wrong queue provider", intervention.ConsumerSlowdown, queueSlot, map[string]string{"kafka": "rabbitmq", "rabbitmq": "kafka"}[transport], "delay_ms", false},
				{"missing provider", intervention.ConsumerSlowdown, queueSlot, "", "delay_ms", false},
				{"unknown slot", intervention.ConsumerSlowdown, "q99", transport, "delay_ms", false},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					spec := intervention.Spec{Key: "v7/" + strings.ReplaceAll(tc.name, " ", "-"), Operation: tc.op, Slot: tc.slot, ProviderKind: tc.provider,
						Params: map[string]int64{tc.param: 100}, ExpiresAt: now.Add(time.Minute)}
					_, created, err := r.Apply(spec)
					if (err == nil && created) != tc.accept {
						t.Fatalf("created=%v err=%v, want accept=%v", created, err, tc.accept)
					}
					if !tc.accept && r.Inspect(spec.Key, time.Time{}, time.Time{}).Found {
						t.Fatal("refused mutation was recorded")
					}
				})
			}
		})
	}
}

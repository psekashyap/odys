package main

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestA08cQueueRedisPoolSizeIsDeterministicAndValidated(
	t *testing.T,
) {
	tests := []struct {
		name    string
		value   string
		want    int
		wantErr bool
	}{
		{
			name: "default",
			want: config.DefaultQueueRedisPoolSize,
		},
		{
			name:  "explicit",
			value: "11",
			want:  11,
		},
		{
			name:    "zero",
			value:   "0",
			wantErr: true,
		},
		{
			name:    "invalid",
			value:   "nope",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveQueueRedisPoolSize(
				func(name string) string {
					if name == queueRedisPoolSizeEnv {
						return tc.value
					}
					return ""
				},
			)

			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}

			if err != nil {
				t.Fatalf("resolve pool size: %v", err)
			}

			if got != tc.want {
				t.Fatalf(
					"pool size=%d want %d",
					got,
					tc.want,
				)
			}
		})
	}
}

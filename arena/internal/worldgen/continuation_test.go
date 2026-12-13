package worldgen

import (
	"bytes"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestGeneratedConsumersContinueServiceWorkEndpoint(t *testing.T) {
	bundle, err := Generate(
		baseGenerationInput(
			9920,
			"small_sparse",
		),
	)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	consumerCount := 0

	for path, raw := range bundle.Files {
		if !strings.HasPrefix(path, "configs/") ||
			!strings.HasSuffix(path, ".yaml") {
			continue
		}

		cfg, err := config.Load(
			bytes.NewReader(raw),
		)
		if err != nil {
			t.Fatalf(
				"load %s: %v",
				path,
				err,
			)
		}

		for _, consumer := range cfg.Consumers {
			consumerCount++

			if consumer.ContinuePath != serviceEndpointPath {
				t.Fatalf(
					"%s consumer queue=%s continue_path=%q want=%q",
					cfg.Service.Name,
					consumer.Queue,
					consumer.ContinuePath,
					serviceEndpointPath,
				)
			}
		}
	}

	if consumerCount == 0 {
		t.Fatal(
			"generated small_sparse world unexpectedly has no consumers",
		)
	}
}

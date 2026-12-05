package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Integration 46a74ce defect regression: a sealed V1 world (D9 pilot slot
// LR-D4 p14 P000002, the cmd/factory-target golden) generates and materializes to
// exactly its sealed bundle and materialized sha with no V2 option or
// override (default-off byte identity), through the production world judge.
func TestDefaultV1WorldBundleAndMaterializedIdentity(t *testing.T) {
	const (
		authority    = "../factory-target/testdata/bad-deploy-authority.json"
		targets      = "../factory-target/testdata/bad-deploy-targets.json"
		episode      = "ep-5e0000a25e5e5e5e5e5e"
		bundle       = "07eccd0068b07834b49c6477a662087803e3a5a1fd6b2dc54bcf0665843170fd"
		materialized = "bcea4c30b0d66e0434b16cd99a8e8e75bdfbf8b27fbd3244d19118ac4fab4966"
	)
	t.Setenv(liveworld.EnvMinIOImageContract, "arena.minio-image.v2")
	raw, err := os.ReadFile(authority)
	if err != nil {
		t.Fatal(err)
	}
	var a production.PilotAuthority
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		t.Fatal(err)
	}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(targets)
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Episode struct {
			World struct {
				ArenaImageDigest     string `json:"arena_image_digest"`
				ArenaImageRepository string `json:"arena_image_repository"`
				GeneratorSHA         string `json:"generator_sha"`
				LoadProfile          string `json:"load_profile"`
				Regime               string `json:"regime"`
				Seed                 int64  `json:"seed"`
			} `json:"world"`
		} `json:"episode"`
	}
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatal(err)
	}
	w := tf.Episode.World
	judge := a.WorldJudge(production.Runtime{GeneratorSHA: w.GeneratorSHA, ArenaImageRepository: w.ArenaImageRepository, ArenaImageDigest: w.ArenaImageDigest})
	j, err := judge.Judge(w.Regime, w.Seed, w.LoadProfile, episode)
	if err != nil {
		t.Fatal(err)
	}
	if j.WorldBundleSHA256 != bundle || j.MaterializedBundleSHA256 != materialized {
		t.Fatalf("default V1 world bundle %s materialized %s, sealed %s / %s (%s)", j.WorldBundleSHA256, j.MaterializedBundleSHA256, bundle, materialized, j.Detail)
	}
}

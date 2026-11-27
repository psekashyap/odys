package materialize

import (
	"strings"
	"testing"
)

func TestD4Found018DeploymentProfileRejectsMalformedRepositoryGrammar(
	t *testing.T,
) {
	digest :=
		strings.Repeat(
			"a",
			64,
		)

	invalid := []struct {
		name  string
		image string
	}{
		{
			name: "uppercase_repository",
			image: "UPPER/repo@sha256:" +
				digest,
		},
		{
			name: "uppercase_registry",
			image: "Registry.example/repo@sha256:" +
				digest,
		},
		{
			name: "empty_path_component",
			image: "registry.example.com//repo@sha256:" +
				digest,
		},
		{
			name: "leading_slash",
			image: "/repo@sha256:" +
				digest,
		},
		{
			name: "trailing_slash",
			image: "registry.example.com/repo/@sha256:" +
				digest,
		},
		{
			name: "nonnumeric_registry_port",
			image: "registry.example.com:abc/repo@sha256:" +
				digest,
		},
		{
			name: "invalid_repository_character",
			image: "registry.example.com/repo$bad@sha256:" +
				digest,
		},
	}

	for _, tc := range invalid {
		tc := tc

		t.Run(
			"invalid_"+tc.name,
			func(t *testing.T) {
				profile := gate02Profile()
				profile.RedisImage =
					tc.image

				if err := profile.Validate(); err == nil {
					t.Errorf(
						"D4FOUND018_ACCEPTED_INVALID name=%s image=%q",
						tc.name,
						tc.image,
					)
				}
			},
		)
	}

	valid := []struct {
		name  string
		image string
	}{
		{
			name: "tag_plus_digest",
			image: "redis:7@sha256:" +
				digest,
		},
		{
			name: "registry_path",
			image: "docker.io/library/redis@sha256:" +
				digest,
		},
		{
			name: "registry_numeric_port",
			image: "registry.example.com:5000/team/repo@sha256:" +
				digest,
		},
		{
			name: "localhost_numeric_port",
			image: "localhost:5000/repo@sha256:" +
				digest,
		},
	}

	for _, tc := range valid {
		tc := tc

		t.Run(
			"valid_"+tc.name,
			func(t *testing.T) {
				profile := gate02Profile()
				profile.RedisImage =
					tc.image

				if err := profile.Validate(); err != nil {
					t.Errorf(
						"D4FOUND018_REJECTED_VALID name=%s image=%q err=%v",
						tc.name,
						tc.image,
						err,
					)
				}
			},
		)
	}
}

package materialize

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

var d4Found010SHA256Pattern = regexp.MustCompile(
	`^[0-9a-f]{64}$`,
)

func TestD4Found010MaterializationAssignsIndependentServiceDeploySHA(
	t *testing.T,
) {
	source :=
		gate02Bundle(t)

	profile :=
		gate02Profile()

	result, err :=
		Materialize(
			source,
			"d4found010-service-identity",
			profile,
		)
	if err != nil {
		t.Fatal(err)
	}

	if len(result.ServiceDeploySHA) !=
		len(source.World.Services) {
		t.Fatalf(
			"service deploy identities=%d want=%d",
			len(result.ServiceDeploySHA),
			len(source.World.Services),
		)
	}

	seen :=
		map[string]string{}

	for _, service := range source.World.Services {
		deploySHA, ok :=
			result.ServiceDeploySHA[service.Name]
		if !ok {
			t.Fatalf(
				"service %q has no deploy identity",
				service.Name,
			)
		}

		if !d4Found010SHA256Pattern.MatchString(
			deploySHA,
		) {
			t.Fatalf(
				"service %q deploy_sha=%q is not lowercase SHA-256",
				service.Name,
				deploySHA,
			)
		}

		if deploySHA ==
			source.World.GeneratorSHA {
			t.Fatalf(
				"service %q deploy_sha still aliases generator_sha",
				service.Name,
			)
		}

		if prior, duplicate :=
			seen[deploySHA]; duplicate {
			t.Fatalf(
				"services %q and %q share deploy_sha=%s",
				prior,
				service.Name,
				deploySHA,
			)
		}

		seen[deploySHA] =
			service.Name

		for _, path := range []string{
			"configs/" +
				service.Name +
				".yaml",

			"manifests/services/" +
				service.Name +
				"/configmap.yaml",
		} {
			raw, ok :=
				result.Files[path]
			if !ok {
				t.Fatalf(
					"materialized path %q missing",
					path,
				)
			}

			if !bytes.Contains(
				raw,
				[]byte(
					"deploy_sha: "+
						deploySHA,
				),
			) {
				t.Fatalf(
					"%q does not carry service deploy identity",
					path,
				)
			}

			if bytes.Contains(
				raw,
				[]byte(
					"deploy_sha: "+
						source.World.GeneratorSHA,
				),
			) {
				t.Fatalf(
					"%q still deploys generator_sha as deploy_sha",
					path,
				)
			}
		}
	}
}

func TestD4Found010DeployIdentityIgnoresGeneratorDeploySeed(
	t *testing.T,
) {
	source :=
		gate02Bundle(t)

	if len(source.World.Services) == 0 {
		t.Fatal(
			"fixture has no services",
		)
	}

	service :=
		source.World.Services[0]

	path :=
		"configs/" +
			service.Name +
			".yaml"

	raw :=
		source.Files[path]

	first, err :=
		DeriveServiceDeploySHA(
			service.Name,
			gate02Profile().ArenaNodeImage,
			raw,
		)
	if err != nil {
		t.Fatal(err)
	}

	oldToken :=
		[]byte(
			"deploy_sha: " +
				source.World.GeneratorSHA,
		)

	if bytes.Count(
		raw,
		oldToken,
	) != 1 {
		t.Fatalf(
			"generator deploy seed occurrences=%d want=1",
			bytes.Count(
				raw,
				oldToken,
			),
		)
	}

	changed :=
		bytes.Replace(
			raw,
			oldToken,
			[]byte(
				"deploy_sha: totally-different-generator-seed",
			),
			1,
		)

	second, err :=
		DeriveServiceDeploySHA(
			service.Name,
			gate02Profile().ArenaNodeImage,
			changed,
		)
	if err != nil {
		t.Fatal(err)
	}

	if first != second {
		t.Fatalf(
			"generator deploy seed changed effective service deploy identity: %s != %s",
			first,
			second,
		)
	}
}

func TestD4Found010DeployIdentityChangesWithEffectiveServiceConfig(
	t *testing.T,
) {
	source :=
		gate02Bundle(t)

	if len(source.World.Services) == 0 {
		t.Fatal(
			"fixture has no services",
		)
	}

	service :=
		source.World.Services[0]

	path :=
		"configs/" +
			service.Name +
			".yaml"

	raw :=
		source.Files[path]

	first, err :=
		DeriveServiceDeploySHA(
			service.Name,
			gate02Profile().ArenaNodeImage,
			raw,
		)
	if err != nil {
		t.Fatal(err)
	}

	oldVersion :=
		[]byte(
			"version: " +
				source.World.WorldSchemaVersion,
		)

	if bytes.Count(
		raw,
		oldVersion,
	) != 1 {
		t.Fatalf(
			"service version occurrences=%d want=1",
			bytes.Count(
				raw,
				oldVersion,
			),
		)
	}

	changed :=
		bytes.Replace(
			raw,
			oldVersion,
			[]byte(
				"version: "+
					source.World.WorldSchemaVersion+
					"-canary",
			),
			1,
		)

	second, err :=
		DeriveServiceDeploySHA(
			service.Name,
			gate02Profile().ArenaNodeImage,
			changed,
		)
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatal(
			"effective service config mutation did not change deploy identity",
		)
	}
}

func TestD4Found010DeployIdentityChangesWithRuntimeImage(
	t *testing.T,
) {
	source :=
		gate02Bundle(t)

	if len(source.World.Services) == 0 {
		t.Fatal(
			"fixture has no services",
		)
	}

	service :=
		source.World.Services[0]

	raw :=
		source.Files["configs/"+service.Name+".yaml"]

	profile :=
		gate02Profile()

	first, err :=
		DeriveServiceDeploySHA(
			service.Name,
			profile.ArenaNodeImage,
			raw,
		)
	if err != nil {
		t.Fatal(err)
	}

	separator :=
		"@sha256:"

	index :=
		strings.LastIndex(
			profile.ArenaNodeImage,
			separator,
		)
	if index < 0 {
		t.Fatal(
			"fixture arena image is not digest pinned",
		)
	}

	changedImage :=
		profile.ArenaNodeImage[:index+len(separator)] +
			strings.Repeat(
				"f",
				64,
			)

	second, err :=
		DeriveServiceDeploySHA(
			service.Name,
			changedImage,
			raw,
		)
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatal(
			"runtime image mutation did not change service deploy identity",
		)
	}
}

func TestD4Found010MaterializedBundleBindsServiceDeployIdentity(
	t *testing.T,
) {
	source :=
		gate02Bundle(t)

	profileA :=
		gate02Profile()

	first, err :=
		Materialize(
			source,
			"d4found010-bundle-a",
			profileA,
		)
	if err != nil {
		t.Fatal(err)
	}

	profileB :=
		profileA

	separator :=
		"@sha256:"

	index :=
		strings.LastIndex(
			profileB.ArenaNodeImage,
			separator,
		)
	if index < 0 {
		t.Fatal(
			"fixture arena image is not digest pinned",
		)
	}

	profileB.ArenaNodeImage =
		profileB.ArenaNodeImage[:index+len(separator)] +
			strings.Repeat(
				"e",
				64,
			)

	second, err :=
		Materialize(
			source,
			"d4found010-bundle-a",
			profileB,
		)
	if err != nil {
		t.Fatal(err)
	}

	if first.MaterializedBundleSHA256 ==
		second.MaterializedBundleSHA256 {
		t.Fatal(
			"runtime release change did not change materialized bundle identity",
		)
	}

	privateRaw, ok :=
		first.Files["private/service_deploy_identity.json"]
	if !ok {
		t.Fatal(
			"private service deployment identity manifest missing",
		)
	}

	if !bytes.Contains(
		privateRaw,
		[]byte(
			serviceDeployHashDomain,
		),
	) {
		t.Fatal(
			"private service deployment identity manifest lacks hash domain",
		)
	}
}

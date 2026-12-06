package materialize

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Gate A reproduces live ConfigMap bytes as
// RewriteServiceDeploySHA(namespace-substituted generated config,
// DeriveServiceDeploySHA(name, image, generated config)). This must be
// byte-for-byte what Materialize emits, in both the config file and the
// ConfigMap manifest that is applied to the cluster.
func TestD7AGateADeployIdentityReproducesMaterializedConfigBytes(t *testing.T) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	result, err := Materialize(source, "d7a-gatea-deploy-identity", profile)
	if err != nil {
		t.Fatal(err)
	}

	for _, service := range source.World.Services {
		raw := source.Files["configs/"+service.Name+".yaml"]

		deploySHA, err := DeriveServiceDeploySHA(service.Name, profile.ArenaNodeImage, raw)
		if err != nil {
			t.Fatal(err)
		}
		if result.ServiceDeploySHA[service.Name] != deploySHA {
			t.Fatalf("%s: materialized identity differs from derivation", service.Name)
		}

		want, err := RewriteServiceDeploySHA(
			bytes.ReplaceAll(raw, []byte(namespacePlaceholder), []byte(result.Namespace)),
			deploySHA,
		)
		if err != nil {
			t.Fatal(err)
		}

		var manifest struct {
			Data map[string]string `yaml:"data"`
		}
		if err := yaml.Unmarshal(result.Files["manifests/services/"+service.Name+"/configmap.yaml"], &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Data["config.yaml"] != string(want) {
			t.Fatalf("%s: applied ConfigMap bytes differ from Gate A reproduction", service.Name)
		}
		if !bytes.Equal(bytes.ReplaceAll(result.Files["configs/"+service.Name+".yaml"], []byte(namespacePlaceholder), []byte(result.Namespace)), want) {
			t.Fatalf("%s: materialized config file differs from Gate A reproduction", service.Name)
		}
	}
}

func TestD7ARewriteServiceDeploySHARefusesInvalidRewrites(t *testing.T) {
	source := gate02Bundle(t)
	raw := source.Files["configs/"+source.World.Services[0].Name+".yaml"]
	valid := strings.Repeat("a", 64)

	for name, input := range map[string]struct {
		raw []byte
		sha string
	}{
		"generator sha as identity": {raw, source.World.GeneratorSHA},
		"uppercase identity":        {raw, strings.Repeat("A", 64)},
		"no deploy_sha line":        {bytes.ReplaceAll(raw, []byte("deploy_sha:"), []byte("deploy_shx:")), valid},
		"two deploy_sha lines":      {append(append([]byte{}, raw...), []byte("deploy_sha: x\n")...), valid},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := RewriteServiceDeploySHA(input.raw, input.sha); err == nil {
				t.Fatal("invalid rewrite accepted")
			}
		})
	}
}

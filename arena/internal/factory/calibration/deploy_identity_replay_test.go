package calibration

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Replays the deploy identity checks over a recorded live world (world
// artifact + `kubectl get configmaps -o json`). Skipped unless both paths
// are provided; used to prove the fix against real cluster evidence.
func TestD7AReplayDeployIdentityOverRecordedLiveWorld(t *testing.T) {
	artifactPath, configMapsPath := os.Getenv("ARENA_D7A_WORLD_ARTIFACT"), os.Getenv("ARENA_D7A_LIVE_CONFIGMAPS")
	if artifactPath == "" || configMapsPath == "" {
		t.Skip("recorded live evidence not provided")
	}
	var artifact struct {
		GenerationInput   worldgen.GenerationInput `json:"GenerationInput"`
		WorldBundleSHA256 string                   `json:"WorldBundleSHA256"`
		Namespace         string                   `json:"Namespace"`
		DeploymentProfile struct {
			ArenaNodeImage string `json:"arena_node_image"`
		} `json:"DeploymentProfile"`
		ServiceDeploySHA map[string]string    `json:"service_deploy_sha"`
		BuildProvenance  WorldBuildProvenance `json:"build_provenance"`
	}
	var cms struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	for path, v := range map[string]any{artifactPath: &artifact, configMapsPath: &cms} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	// TraceSink is control-plane input (json:"-"); production worlds always set it.
	input := artifact.GenerationInput
	input.TraceSink = true
	bundle, err := worldgen.Generate(input)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.WorldBundleSHA256 != artifact.WorldBundleSHA256 {
		t.Fatal("regenerated world differs from recorded world")
	}
	identity := TargetIdentity{Build: Build{GeneratorSHA: artifact.GenerationInput.GeneratorSHA}, RuntimeImage: artifact.DeploymentProfile.ArenaNodeImage}
	if err := artifact.BuildProvenance.check(identity); err != nil {
		t.Fatal(err)
	}
	identities, err := expectedServiceDeployIdentities(bundle, identity.RuntimeImage, identity.Build.GeneratorSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRecordedDeployIdentities(identities, artifact.ServiceDeploySHA); err != nil {
		t.Fatal(err)
	}
	live := map[string]map[string]string{}
	for _, cm := range cms.Items {
		live[cm.Metadata.Name] = cm.Data
	}
	if err := checkLiveServiceConfigs(identities, artifact.ServiceDeploySHA, artifact.Namespace, live); err != nil {
		t.Fatalf("recorded live world rejected: %v", err)
	}
	// The pre-fix comparison (digest including deploy_sha) refuses every service.
	historicalRefusals := 0
	for name, id := range identities {
		want, _ := config.Load(strings.NewReader(string(id.template)))
		got, _ := config.Load(strings.NewReader(live[name+"-config"]["config.yaml"]))
		if digest(got) != digest(want) {
			historicalRefusals++
		}
	}
	t.Logf("services=%d accepted=%d historical_comparison_refusals=%d", len(identities), len(identities), historicalRefusals)
	if historicalRefusals != len(identities) {
		t.Fatal("historical defect not reproduced on recorded evidence")
	}
	for name, id := range identities {
		t.Logf("%s expected=%s live=%s", name, id.deploySHA, artifact.ServiceDeploySHA[name])
	}
}

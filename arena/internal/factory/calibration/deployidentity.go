package calibration

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	namespacePlaceholder = "__ARENA_NAMESPACE__"
	buildProvenanceV1    = "arena.build.provenance.v1"
)

var serviceConfigMapName = regexp.MustCompile(`^svc-[0-9]+-config$`)

// WorldBuildProvenance is the deploy-time verified build provenance copied
// from the world artifact (liveworld build_provenance, schema v1). Gate A
// requires the world, the image and its own executable to share one source
// revision; an unverified or mixed lineage is refused.
type WorldBuildProvenance struct {
	SchemaVersion         string `json:"schema_version"`
	GeneratorRevision     string `json:"generator_revision"`
	RuntimeRevision       string `json:"runtime_revision"`
	RuntimeImageReference string `json:"runtime_image_reference"`
	RuntimeImageDigest    string `json:"runtime_image_digest"`
	RuntimeImageSource    string `json:"runtime_image_source,omitempty"`
	VerificationStatus    string `json:"verification_status"`
}

func (p WorldBuildProvenance) check(i TargetIdentity) error {
	if p.SchemaVersion != buildProvenanceV1 || p.VerificationStatus != "verified" ||
		p.GeneratorRevision != i.Build.GeneratorSHA || p.RuntimeRevision != i.Build.GeneratorSHA ||
		p.RuntimeImageReference != i.RuntimeImage || p.RuntimeImageDigest == "" || !strings.HasSuffix(i.RuntimeImage, "@"+p.RuntimeImageDigest) {
		return fmt.Errorf("%w: world build provenance is unverified or not bound to the target source/image lineage", ErrGateA)
	}
	return nil
}

// serviceDeployIdentity is one generated service config and the live
// identity the materializer must have given it (D4-FOUND-010).
type serviceDeployIdentity struct {
	template  []byte
	generated config.Config
	deploySHA string
}

// expectedServiceDeployIdentities derives every service's live deploy_sha
// from the regenerated world with the production derivation. The generated
// deploy_sha is the generator lineage placeholder, never a live identity.
func expectedServiceDeployIdentities(bundle worldgen.Bundle, runtimeImage, generatorSHA string) (map[string]serviceDeployIdentity, error) {
	out := map[string]serviceDeployIdentity{}
	seen := map[string]string{}
	for path, raw := range bundle.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(path, "configs/"), ".yaml")
		generated, err := config.Load(bytes.NewReader(raw))
		if err != nil || generated.Service.Name != name {
			return nil, fmt.Errorf("%w: generated config %q identity", ErrGateA, path)
		}
		if generated.Service.DeploySHA != generatorSHA {
			return nil, fmt.Errorf("%w: generated deploy_sha of %q is not the generator lineage", ErrGateA, name)
		}
		deploySHA, err := materialize.DeriveServiceDeploySHA(name, runtimeImage, raw)
		if err != nil {
			return nil, fmt.Errorf("%w: derive deploy identity of %q: %v", ErrGateA, name, err)
		}
		if prior, dup := seen[deploySHA]; dup || deploySHA == generatorSHA {
			return nil, fmt.Errorf("%w: deploy identity of %q collides with %q", ErrGateA, name, prior)
		}
		seen[deploySHA] = name
		out[name] = serviceDeployIdentity{template: raw, generated: generated, deploySHA: deploySHA}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: generated world has no services", ErrGateA)
	}
	return out, nil
}

// checkRecordedDeployIdentities binds the world artifact's service_deploy_sha
// map to the derivation: same services, same values, nothing extra.
func checkRecordedDeployIdentities(expected map[string]serviceDeployIdentity, recorded map[string]string) error {
	if len(recorded) != len(expected) {
		return fmt.Errorf("%w: world artifact service_deploy_sha has %d services, generated world has %d", ErrGateA, len(recorded), len(expected))
	}
	for name, want := range expected {
		if recorded[name] != want.deploySHA {
			return fmt.Errorf("%w: world artifact service_deploy_sha of %q differs from derivation", ErrGateA, name)
		}
	}
	return nil
}

// checkLiveServiceConfigs proves, for every service, that the live ConfigMap
// is exactly the generated config under the deploy identity transform:
// live deploy_sha == derived identity, every other field equal, and the live
// bytes equal the materializer's one-line rewrite. Nothing is ignored.
func checkLiveServiceConfigs(expected map[string]serviceDeployIdentity, recorded map[string]string, namespace string, live map[string]map[string]string) error {
	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sort.Strings(names)
	for cm, data := range live {
		raw, isConfig := data["config.yaml"]
		claimed := ""
		if isConfig {
			if c, err := config.Load(strings.NewReader(raw)); err == nil {
				claimed = c.Service.Name
			}
		}
		if serviceConfigMapName.MatchString(cm) || claimed != "" {
			if _, ok := expected[strings.TrimSuffix(cm, "-config")]; !ok || claimed != strings.TrimSuffix(cm, "-config") {
				return fmt.Errorf("%w: live service ConfigMap %q is not a generated service", ErrGateA, cm)
			}
		}
	}
	for _, name := range names {
		want := expected[name]
		data, ok := live[name+"-config"]
		if !ok {
			return fmt.Errorf("%w: live ConfigMap for %q missing", ErrGateA, name)
		}
		if len(data) != 1 {
			return fmt.Errorf("%w: live ConfigMap for %q carries unexpected data keys", ErrGateA, name)
		}
		raw, ok := data["config.yaml"]
		if !ok {
			return fmt.Errorf("%w: live ConfigMap for %q has no config.yaml", ErrGateA, name)
		}
		got, err := config.Load(strings.NewReader(raw))
		if err != nil || got.Service.Name != name {
			return fmt.Errorf("%w: live config of %q does not load as that service", ErrGateA, name)
		}
		if got.Service.DeploySHA != want.deploySHA || recorded[name] != want.deploySHA {
			return fmt.Errorf("%w: live deploy_sha of %q is not its derived deploy identity", ErrGateA, name)
		}
		instantiated := bytes.ReplaceAll(want.template, []byte(namespacePlaceholder), []byte(namespace))
		wantCfg, err := config.Load(bytes.NewReader(instantiated))
		if err != nil {
			return err
		}
		normalized := got
		normalized.Service.DeploySHA = wantCfg.Service.DeploySHA
		if digest(normalized) != digest(wantCfg) {
			return fmt.Errorf("%w: observed service config differs from generated target world", ErrGateA)
		}
		wantRaw, err := materialize.RewriteServiceDeploySHA(instantiated, want.deploySHA)
		if err != nil {
			return fmt.Errorf("%w: materialize %q: %v", ErrGateA, name, err)
		}
		if raw != string(wantRaw) {
			return fmt.Errorf("%w: live config bytes of %q differ from the materialized generated config", ErrGateA, name)
		}
	}
	return nil
}

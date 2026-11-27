package science

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// worldBundleHashDomain is worldgen.worldBundleHashDomain.
const worldBundleHashDomain = "arena.world.bundle.v1"

// WorldBundleSHA256 mirrors worldgen.canonicalFramedSHA256 under the world
// bundle domain: domain bytes, u64BE(file count), then for each path in
// sorted order u64BE(len(path)), path, u64BE(len(bytes)), bytes.
func WorldBundleSHA256(files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	h.Write([]byte(worldBundleHashDomain))
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(paths)))
	h.Write(n[:])
	for _, p := range paths {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
		binary.BigEndian.PutUint64(n[:], uint64(len(files[p])))
		h.Write(n[:])
		h.Write(files[p])
	}

	return hex.EncodeToString(h.Sum(nil))
}

// WorldRef mirrors worldgen.TargetRef.
type WorldRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// WorldBinding mirrors worldgen.BindingSpec.
type WorldBinding struct {
	Kind   string   `json:"kind"`
	Source WorldRef `json:"source"`
	Target WorldRef `json:"target"`
}

// SlotBinding mirrors worldgen.SlotBinding / RouteSlotBinding.
type SlotBinding struct {
	Slot    string   `json:"slot"`
	Target  string   `json:"target,omitempty"`
	Targets []string `json:"targets,omitempty"`
}

// ServiceSlots mirrors worldgen.ServiceSlotMap.
type ServiceSlots struct {
	Calls      []SlotBinding `json:"calls"`
	Routes     []SlotBinding `json:"routes"`
	Queues     []SlotBinding `json:"queues"`
	Datastores []SlotBinding `json:"datastores"`
}

// WorldService is the subset of worldgen.ServiceSpec ODYS displays.
type WorldService struct {
	Name       string       `json:"name"`
	Role       string       `json:"role"`
	Component  string       `json:"component"`
	Domain     string       `json:"domain"`
	Layer      int          `json:"layer"`
	Datastores []string     `json:"datastores"`
	Slots      ServiceSlots `json:"slots"`
}

// WorldSpec is the part of world.json (worldgen.WorldSpec) ODYS reads. The
// document is decoded leniently below the top level, but its top-level key
// set is closed and the whole artifact is bound by the world bundle digest.
type WorldSpec struct {
	Seed               int64          `json:"seed"`
	Regime             string         `json:"regime"`
	GeneratorSHA       string         `json:"generator_sha"`
	WorldSchemaVersion string         `json:"world_schema_version"`
	ServiceCount       int            `json:"service_count"`
	EntryServices      []string       `json:"entry_services"`
	Services           []WorldService `json:"services"`
	Edges              []struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Kind     string `json:"kind"`
		Queue    string `json:"queue,omitempty"`
		Required bool   `json:"required"`
	} `json:"edges"`
	Queues []struct {
		Name            string `json:"name"`
		Producer        string `json:"producer"`
		Consumer        string `json:"consumer"`
		BackingResource string `json:"backing_resource"`
	} `json:"queues"`
	Datastores []struct {
		Name     string   `json:"name"`
		Kind     string   `json:"kind"`
		Services []string `json:"services"`
	} `json:"datastores"`
	Bindings []WorldBinding `json:"bindings"`
}

var worldSpecKeys = []string{"seed", "regime", "generator_sha", "world_schema_version", "generation_config_version",
	"provider_policy_catalogue_version", "provider_policy_sha256", "fault_schema_version", "service_count", "service_domains",
	"components", "entry_services", "services", "edges", "queues", "datastores", "bindings", "motif_instances", "traffic"}

var bindingKinds = map[string]bool{"calls": true, "balances_to": true, "reads": true, "writes": true, "produces": true, "consumes": true, "routes_to": true}

// DecodeWorldSpec parses a world.json (worldgen.WorldSpec).
func DecodeWorldSpec(raw []byte) (WorldSpec, error) {
	if err := keys("world", raw, worldSpecKeys, []string{"async_transport", "load_profile"}); err != nil {
		return WorldSpec{}, err
	}
	var w WorldSpec
	if err := loose("world", raw, &w); err != nil {
		return WorldSpec{}, err
	}
	if len(w.Services) == 0 || w.ServiceCount != len(w.Services) || w.GeneratorSHA == "" {
		return WorldSpec{}, refuse("world", EInvalidRecord, "service count / generator")
	}
	names := map[string]bool{}
	for _, s := range w.Services {
		if !serviceNamePattern.MatchString(s.Name) || names[s.Name] {
			return WorldSpec{}, refuse("world", EInvalidRecord, "service %q", s.Name)
		}
		names[s.Name] = true
	}
	for _, b := range w.Bindings {
		if !bindingKinds[b.Kind] {
			return WorldSpec{}, refuse("world", EInvalidRecord, "binding kind %q", b.Kind)
		}
	}
	for _, e := range w.EntryServices {
		if !names[e] {
			return WorldSpec{}, refuse("world", EInvalidRecord, "entry service %q is not declared", e)
		}
	}

	return w, nil
}

// SlotMap mirrors private/slot_map.json (worldgen.PrivateSlotMap).
type SlotMap struct {
	Services []struct {
		Service string       `json:"service"`
		Slots   ServiceSlots `json:"slots"`
	} `json:"services"`
}

// MaterializedWorld is a verified run/world-artifacts/worlds/
// materialized-<sha>.json for one episode.
type MaterializedWorld struct {
	EpisodeID                string
	Namespace                string
	WorldBundleSHA256        string
	MaterializedBundleSHA256 string
	Spec                     WorldSpec
	SlotMap                  SlotMap
	ArtifactSHA256           string
}

var materializedKeys = []string{"GenerationInput", "WorldBundleSHA256", "WorldSeal", "WorldFiles", "EpisodeID", "Namespace",
	"DeploymentProfile", "DeploymentProfileSHA256", "MaterializedBundleSHA256"}
var materializedOptional = []string{"world_generator_revision", "execution_source_sha", "service_deploy_sha", "ExecutionBundleSHA256",
	"build_provenance", "QualificationTrafficDecision", "MinIOCredentialRequirements", "MinIOCredentialContractSHA256",
	"kubectl_context", "kubernetes_cluster", "kube_system_uid"}

// DecodeMaterializedWorld parses a materialized world artifact, recomputes
// the world bundle digest over its WorldFiles (refusing a mismatch), and
// binds it to episodeID and its file name digest.
func DecodeMaterializedWorld(raw []byte, episodeID, fileDigest string) (MaterializedWorld, error) {
	if err := keys("materialized-world", raw, materializedKeys, materializedOptional); err != nil {
		return MaterializedWorld{}, err
	}
	var a struct {
		WorldBundleSHA256        string            `json:"WorldBundleSHA256"`
		WorldFiles               map[string][]byte `json:"WorldFiles"`
		EpisodeID                string            `json:"EpisodeID"`
		Namespace                string            `json:"Namespace"`
		MaterializedBundleSHA256 string            `json:"MaterializedBundleSHA256"`
		WorldSeal                struct {
			WorldBundleSHA256 string `json:"world_bundle_sha256"`
			GeneratorSHA      string `json:"generator_sha"`
		} `json:"WorldSeal"`
	}
	if err := loose("materialized-world", raw, &a); err != nil {
		return MaterializedWorld{}, err
	}
	if a.EpisodeID != episodeID || a.Namespace != "arena-"+episodeID {
		return MaterializedWorld{}, refuse("materialized-world", EIdentityMismatch, "artifact belongs to %s/%s", a.EpisodeID, a.Namespace)
	}
	if !sha256Pattern.MatchString(a.MaterializedBundleSHA256) || (fileDigest != "" && a.MaterializedBundleSHA256 != fileDigest) {
		return MaterializedWorld{}, refuse("materialized-world", EIdentityMismatch, "file name digest differs from MaterializedBundleSHA256")
	}
	if got := WorldBundleSHA256(a.WorldFiles); got != a.WorldBundleSHA256 || a.WorldSeal.WorldBundleSHA256 != a.WorldBundleSHA256 {
		return MaterializedWorld{}, refuse("materialized-world", EDigestMismatch, "WorldFiles digest %s, recorded %s", got, a.WorldBundleSHA256)
	}
	spec, err := DecodeWorldSpec(a.WorldFiles["world.json"])
	if err != nil {
		return MaterializedWorld{}, err
	}
	var sm SlotMap
	if raw, ok := a.WorldFiles["private/slot_map.json"]; ok {
		if err := loose("slot-map", raw, &sm); err != nil {
			return MaterializedWorld{}, err
		}
	}

	return MaterializedWorld{EpisodeID: a.EpisodeID, Namespace: a.Namespace, WorldBundleSHA256: a.WorldBundleSHA256,
		MaterializedBundleSHA256: a.MaterializedBundleSHA256, Spec: spec, SlotMap: sm, ArtifactSHA256: SHA256Hex(raw)}, nil
}

// MarshalMaterializedWorld writes a synthetic artifact in the producer's
// form (Go field names, compact json.Marshal); for labelled synthetic
// fixtures only.
func MarshalMaterializedWorld(episodeID string, files map[string][]byte) ([]byte, string, error) {
	sum := WorldBundleSHA256(files)
	var spec WorldSpec
	if err := json.Unmarshal(files["world.json"], &spec); err != nil {
		return nil, "", err
	}
	a := map[string]any{
		"GenerationInput":          map[string]any{"seed": spec.Seed, "regime": spec.Regime, "generator_sha": spec.GeneratorSHA, "world_schema_version": spec.WorldSchemaVersion, "generation_config_version": "", "load_profile": ""},
		"WorldBundleSHA256":        sum,
		"WorldSeal":                map[string]any{"world_bundle_sha256": sum, "generator_sha": spec.GeneratorSHA, "world_schema_version": spec.WorldSchemaVersion, "provider_policy_sha256": ""},
		"WorldFiles":               files,
		"EpisodeID":                episodeID,
		"Namespace":                "arena-" + episodeID,
		"DeploymentProfile":        map[string]any{"name": "odys-synthetic"},
		"DeploymentProfileSHA256":  SHA256Hex([]byte("odys-synthetic")),
		"MaterializedBundleSHA256": SHA256Hex([]byte("odys-synthetic-materialized-" + episodeID)),
	}
	b, err := json.Marshal(a)

	return b, a["MaterializedBundleSHA256"].(string), err
}

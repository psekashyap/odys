package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"gopkg.in/yaml.v3"
)

type b10MinIOQualificationArtifact struct {
	QualificationOnly bool   `json:"qualification_only"`
	ExcludeFromML     bool   `json:"exclude_from_ml"`
	Provider          string `json:"provider"`
	Resource          string `json:"resource"`
	Actor             string `json:"actor"`
	Bundle            Bundle `json:"bundle"`
}

const b10I3BHistoricalPolicySHA256 = "d65c2d854f5b18d1fd4f83341989604ba95d74d2167a00b711a9f2c2c6419770"

func b10I3BQualificationBundle(
	t *testing.T,
) (
	Bundle,
	string,
	string,
) {
	t.Helper()

	input := baseGenerationInput(
		46000,
		"medium_mixed",
	)

	// The subject is the qualification transform, not one seed: the
	// structural source is the first executable world from seed 46000
	// (d6FirstGenerated; the v4 label changes hashed provider selection).
	_, source := d6FirstGenerated(t, input, nil)

	// B10 predates ordinary MinIO admission.
	//
	// Generate() now performs the post-promotion physical-provider
	// realization step. Restore only those MinIO realizations to the
	// Postgres-shaped structural resources they originated from before
	// applying B10's single qualification-only transform.
	//
	// Resource names, ownership, service topology, motifs, queues and
	// Redis semantics remain untouched.
	postgresCapacity, err :=
		defaultProviderCapacity(
			"postgres",
		)
	if err != nil {
		t.Fatal(err)
	}

	for i := range source.World.Datastores {
		if source.World.Datastores[i].Kind != "minio" {
			continue
		}

		source.World.Datastores[i].Kind =
			"postgres"

		source.World.Datastores[i].Capacity =
			postgresCapacity
	}

	// Deep-copy the generated world. The ordinary generated
	// source itself must remain untouched.
	rawWorld, err := json.Marshal(
		source.World,
	)
	if err != nil {
		t.Fatal(err)
	}

	var world WorldSpec

	if err := json.Unmarshal(
		rawWorld,
		&world,
	); err != nil {
		t.Fatal(err)
	}

	resourceIndex := -1
	actorIndex := -1

	// Select an already-owned Postgres datastore. Postgres is
	// never the Redis Streams queue backing, so converting it
	// cannot alter queue realization.
	for ri := range world.Datastores {
		resource := world.Datastores[ri]

		if resource.Kind != "postgres" ||
			len(resource.Services) == 0 {
			continue
		}

		for si := range world.Services {
			service := world.Services[si]

			if len(service.Datastores) == 0 ||
				service.Datastores[0] !=
					resource.Name {
				continue
			}

			resourceIndex = ri
			actorIndex = si
			break
		}

		if resourceIndex >= 0 {
			break
		}
	}

	if resourceIndex < 0 ||
		actorIndex < 0 {
		t.Fatal(
			"no deterministic Postgres actor available for MinIO qualification",
		)
	}

	resourceName :=
		world.Datastores[resourceIndex].Name

	actorName :=
		world.Services[actorIndex].Name

	// Qualification-only provider transform.
	//
	// Keep logical resource identity and ownership fixed; change
	// only the physical datastore provider. MinIO carries no
	// invented provider-level connection/client capacity.
	world.Datastores[resourceIndex].Kind =
		"minio"

	world.Datastores[resourceIndex].Capacity =
		ProviderCapacitySpec{}

	// Start from non-runtime deterministic artifacts only.
	// All configs and Kubernetes manifests are rebuilt from the
	// transformed world so stale provider material cannot survive.
	files := make(
		map[string][]byte,
		len(source.Files),
	)

	for path, raw := range source.Files {
		if strings.HasPrefix(
			path,
			"manifests/",
		) ||
			strings.HasPrefix(
				path,
				"configs/",
			) {
			continue
		}

		files[path] =
			bytes.Clone(raw)
	}

	datastoreByName := make(
		map[string]DatastoreResourceSpec,
		len(world.Datastores),
	)

	for _, datastore := range world.Datastores {
		datastoreByName[datastore.Name] =
			datastore
	}

	for i := range world.Services {
		cfg := buildServiceConfig(
			input,
			world,
			i,
			datastoreByName,
		)

		raw, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatalf(
				"marshal config for %s: %v",
				world.Services[i].Name,
				err,
			)
		}

		validated, err :=
			config.Load(
				bytes.NewReader(raw),
			)
		if err != nil {
			t.Fatalf(
				"strict config validation for %s: %v",
				world.Services[i].Name,
				err,
			)
		}

		world.Services[i].Slots =
			slotMapFromConfig(validated)

		files["configs/"+world.Services[i].Name+".yaml"] = raw
	}

	worldBytes, err :=
		canonicalJSON(world)
	if err != nil {
		t.Fatal(err)
	}

	files["world.json"] =
		worldBytes

	worldTruth := WorldTruth{
		Seed:                    world.Seed,
		Regime:                  world.Regime,
		GeneratorSHA:            world.GeneratorSHA,
		WorldSchemaVersion:      world.WorldSchemaVersion,
		GenerationConfigVersion: world.GenerationConfigVersion,
		FaultSchemaVersion:      world.FaultSchemaVersion,
		Topology:                world,
	}

	worldTruthBytes, err :=
		canonicalJSON(worldTruth)
	if err != nil {
		t.Fatal(err)
	}

	files["world_truth.json"] =
		worldTruthBytes

	topology := PrivateTopology{
		ServiceDomains: world.ServiceDomains,
		Components:     world.Components,
		EntryServices:  world.EntryServices,
		Services:       world.Services,
		Edges:          world.Edges,
		Queues:         world.Queues,
		AsyncTransport: world.AsyncTransport,
		Datastores:     world.Datastores,
	}

	topologyBytes, err :=
		canonicalJSON(topology)
	if err != nil {
		t.Fatal(err)
	}

	files["private/topology.json"] =
		topologyBytes

	slotTruth := PrivateSlotMap{
		Services: make(
			[]ServiceSlotTruth,
			0,
			len(world.Services),
		),
	}

	for _, service := range world.Services {
		slotTruth.Services = append(
			slotTruth.Services,
			ServiceSlotTruth{
				Service: service.Name,
				Slots:   service.Slots,
			},
		)
	}

	slotBytes, err :=
		canonicalJSON(slotTruth)
	if err != nil {
		t.Fatal(err)
	}

	files["private/slot_map.json"] =
		slotBytes

	providerCapacity, err :=
		evaluateWorldProviderCapacities(
			world,
		)
	if err != nil {
		t.Fatalf(
			"evaluate provider capacity: %v",
			err,
		)
	}

	providerCapacityBytes, err :=
		canonicalJSON(
			providerCapacity,
		)
	if err != nil {
		t.Fatal(err)
	}

	files["private/provider_capacity.json"] =
		providerCapacityBytes

	trafficBytes, err :=
		canonicalJSON(
			world.Traffic,
		)
	if err != nil {
		t.Fatal(err)
	}

	files["traffic.json"] =
		trafficBytes

	if err := addKubernetesTemplates(
		files,
		world,
		false,
	); err != nil {
		t.Fatalf(
			"render qualification Kubernetes bundle: %v",
			err,
		)
	}

	worldBundleSHA256 :=
		canonicalBundleSHA256(
			files,
		)

	result := Bundle{
		World:             world,
		Files:             files,
		WorldBundleSHA256: worldBundleSHA256,
		WorldSeal: WorldSeal{
			WorldBundleSHA256:    worldBundleSHA256,
			GeneratorSHA:         world.GeneratorSHA,
			WorldSchemaVersion:   world.WorldSchemaVersion,
			ProviderPolicySHA256: world.ProviderPolicySHA256,
		},
	}

	return result,
		resourceName,
		actorName
}

func TestB10I3BQualificationBundleDeterministic(
	t *testing.T,
) {
	first, firstResource, firstActor :=
		b10I3BQualificationBundle(t)

	second, secondResource, secondActor :=
		b10I3BQualificationBundle(t)

	if firstResource != secondResource ||
		firstActor != secondActor {
		t.Fatal(
			"qualification transform selected unstable resource/actor",
		)
	}

	if !reflect.DeepEqual(
		first,
		second,
	) {
		t.Fatal(
			"same qualification transform is not datum/byte deterministic",
		)
	}

	if first.WorldBundleSHA256 !=
		canonicalBundleSHA256(
			first.Files,
		) {
		t.Fatal(
			"qualification bundle hash does not match canonical files",
		)
	}
}

func TestB10I3BQualificationBundleCarriesExactlyOneMinIO(
	t *testing.T,
) {
	bundle, resourceName, actorName :=
		b10I3BQualificationBundle(t)

	minioCount := 0

	for _, resource := range bundle.World.Datastores {
		if resource.Kind != "minio" {
			continue
		}

		minioCount++

		if resource.Name != resourceName {
			t.Fatalf(
				"unexpected MinIO resource %q",
				resource.Name,
			)
		}

		if resource.Capacity !=
			(ProviderCapacitySpec{}) {
			t.Fatalf(
				"MinIO acquired fake provider capacity: %#v",
				resource.Capacity,
			)
		}
	}

	if minioCount != 1 {
		t.Fatalf(
			"MinIO resources=%d want=1",
			minioCount,
		)
	}

	configPath :=
		"configs/" +
			actorName +
			".yaml"

	cfg, err :=
		config.Load(
			bytes.NewReader(
				bundle.Files[configPath],
			),
		)
	if err != nil {
		t.Fatal(err)
	}

	ds, ok :=
		cfg.Datastores[resourceName]

	if !ok {
		t.Fatalf(
			"actor %s lacks MinIO datastore %s",
			actorName,
			resourceName,
		)
	}

	if ds.Kind != "minio" ||
		ds.AddrEnv == "" ||
		ds.AccessKeyEnv == "" ||
		ds.SecretKeyEnv == "" ||
		ds.Bucket == "" {
		t.Fatalf(
			"incomplete MinIO config: %#v",
			ds,
		)
	}

	ops := map[string]bool{}

	for _, op := range cfg.Endpoints[0].Datastore {
		if op.Ref == resourceName {
			ops[op.Op] = true
		}
	}

	if !ops["set"] ||
		!ops["get"] {
		t.Fatalf(
			"MinIO actor ops=%v want set+get",
			ops,
		)
	}
}

func TestB10I3BQualificationBundleIsSecretSafe(
	t *testing.T,
) {
	bundle, resourceName, actorName :=
		b10I3BQualificationBundle(t)

	minioDeployment :=
		string(
			bundle.Files["manifests/infra/"+resourceName+"-deployment.yaml"],
		)

	actorDeployment :=
		string(
			bundle.Files["manifests/services/"+actorName+"/deployment.yaml"],
		)

	for _, rendered := range []string{
		minioDeployment,
		actorDeployment,
	} {
		if !strings.Contains(
			rendered,
			resourceName+
				"-credentials",
		) ||
			!strings.Contains(
				rendered,
				"secretKeyRef:",
			) {
			t.Fatal(
				"MinIO credential SecretKeyRef missing",
			)
		}
	}

	for path, raw := range bundle.Files {
		text := string(raw)

		for _, forbidden := range []string{
			"arenaadmin",
			"arena-minio-i1b2-secret",
		} {
			if strings.Contains(
				text,
				forbidden,
			) {
				t.Fatalf(
					"%s leaked credential literal",
					path,
				)
			}
		}

		if strings.Contains(
			text,
			"kind: Secret",
		) {
			t.Fatalf(
				"%s embedded runtime credential Secret",
				path,
			)
		}
	}
}

func TestB10I3BPrivateAndPublicTruthAgree(
	t *testing.T,
) {
	bundle, resourceName, _ :=
		b10I3BQualificationBundle(t)

	for _, path := range []string{
		"world.json",
		"world_truth.json",
		"private/topology.json",
	} {
		raw := bundle.Files[path]

		if !bytes.Contains(
			raw,
			[]byte(`"kind": "minio"`),
		) {
			t.Fatalf(
				"%s lacks MinIO provider truth",
				path,
			)
		}

		if !bytes.Contains(
			raw,
			[]byte(resourceName),
		) {
			t.Fatalf(
				"%s lacks MinIO resource identity",
				path,
			)
		}
	}

	capacityRaw :=
		bundle.Files["private/provider_capacity.json"]

	if bytes.Contains(
		capacityRaw,
		[]byte(resourceName),
	) ||
		bytes.Contains(
			capacityRaw,
			[]byte(`"kind": "minio"`),
		) {
		t.Fatal(
			"MinIO acquired fabricated provider-capacity report",
		)
	}
}

func TestB11P4CanonicalPolicyAdmitsQualifiedMinIO(
	t *testing.T,
) {
	policy, err :=
		currentProviderPolicy()

	if err != nil {
		t.Fatal(err)
	}

	record :=
		policy.QualificationSnapshot["minio"]

	if record.Status !=
		providerStatusQualified {
		t.Fatalf(
			"MinIO status=%q want qualified",
			record.Status,
		)
	}

	wantGates := []string{
		"connectivity",
		"healthy_baseline",
		"operations",
		"telemetry",
	}

	if !reflect.DeepEqual(
		record.RequiredQualification,
		wantGates,
	) {
		t.Fatalf(
			"MinIO required gates=%v want=%v",
			record.RequiredQualification,
			wantGates,
		)
	}

	for _, gate := range record.RequiredQualification {

		if record.Qualification[gate] !=
			"green" {
			t.Fatalf(
				"MinIO gate %s=%q want green",
				gate,
				record.Qualification[gate],
			)
		}
	}

	if err :=
		ProviderAllowedForCapability(
			"object_store",
			"minio",
		); err != nil {

		t.Fatalf(
			"qualified MinIO rejected from ordinary generation: %v",
			err,
		)
	}
}

func TestB10I3BEmitQualificationOnlyMinIOBundle(
	t *testing.T,
) {
	if ProviderPolicySHA256() !=
		b10I3BHistoricalPolicySHA256 {

		t.Skip(
			"B10 qualification artifact is frozen historical evidence and must not be regenerated under a promoted provider policy",
		)
	}

	outDir :=
		os.Getenv(
			"ARENA_MINIO_B10_BUNDLE_DIR",
		)

	if outDir == "" {
		t.Skip(
			"ARENA_MINIO_B10_BUNDLE_DIR not set",
		)
	}

	bundle, resource, actor :=
		b10I3BQualificationBundle(t)

	artifact :=
		b10MinIOQualificationArtifact{
			QualificationOnly: true,
			ExcludeFromML:     true,
			Provider:          "minio",
			Resource:          resource,
			Actor:             actor,
			Bundle:            bundle,
		}

	raw, err :=
		json.MarshalIndent(
			artifact,
			"",
			"  ",
		)
	if err != nil {
		t.Fatal(err)
	}

	raw = append(raw, '\n')

	if err := os.MkdirAll(
		outDir,
		0o755,
	); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(
		outDir,
		"minio_qualification_bundle.json",
	)

	if err := os.WriteFile(
		path,
		raw,
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(raw)

	t.Logf(
		"B10_MINIO_QUALIFICATION_BUNDLE=PASS resource=%s actor=%s world_bundle_sha256=%s artifact_sha256=%x output=%s",
		resource,
		actor,
		bundle.WorldBundleSHA256,
		sum,
		path,
	)
}

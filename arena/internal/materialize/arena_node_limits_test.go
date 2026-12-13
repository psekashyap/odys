package materialize

import (
	"strings"
	"testing"
)

func TestArenaNodeLimitMustCoverTheRequest(t *testing.T) {
	p := gate02Profile()
	p.Resources.ArenaNodeLimit = &PodResourceRequest{CPUMilli: 1000, MemoryMiB: 256}
	if err := p.Validate(); err != nil {
		t.Fatalf("a limit above the request is valid: %v", err)
	}
	for _, bad := range []PodResourceRequest{{CPUMilli: 50, MemoryMiB: 256}, {CPUMilli: 1000, MemoryMiB: 64}, {CPUMilli: 0, MemoryMiB: 256}} {
		p.Resources.ArenaNodeLimit = &bad
		if err := p.Validate(); err == nil {
			t.Fatalf("limit %+v below the request %+v was accepted", bad, p.Resources.ArenaNode)
		}
	}
}

func TestArenaNodeLimitsRenderOnlyIntoServiceDeployments(t *testing.T) {
	source := gate02Bundle(t)
	p := gate02Profile()
	p.Resources.ArenaNodeLimit = &PodResourceRequest{CPUMilli: 1000, MemoryMiB: 256}
	got, err := Materialize(source, "limits-1", p)
	if err != nil {
		t.Fatal(err)
	}
	block := "          limits:\n            cpu: \"1000m\"\n            memory: \"256Mi\"\n"
	for path, body := range got.Files {
		service := strings.HasPrefix(path, "manifests/services/") && strings.HasSuffix(path, "/deployment.yaml")
		if has := strings.Count(string(body), block); (service && has != 1) || (!service && has != 0) {
			t.Fatalf("%s carries the arena-node limits %d times", path, has)
		}
	}
	// no limit configured: the manifests are exactly today's
	p.Resources.ArenaNodeLimit = nil
	plain, err := Materialize(source, "limits-1", p)
	if err != nil {
		t.Fatal(err)
	}
	for path, body := range plain.Files {
		if strings.Contains(string(body), "cpu: \"1000m\"") {
			t.Fatalf("%s has a CPU limit without one configured", path)
		}
	}
}

func TestArenaNodeLimitsRefuseADeploymentThatAlreadyDeclaresLimits(t *testing.T) {
	text := "        resources:\n          requests:\n            cpu: \"50m\"\n            memory: \"64Mi\"\n          limits:\n            memory: \"1Gi\"\n"
	if _, err := withArenaNodeLimits(text, "memory: \"64Mi\"\n", PodResourceRequest{CPUMilli: 1000, MemoryMiB: 256}); err == nil {
		t.Fatal("a deployment with limits got a second limits block")
	}
	text = "        resources:\n          requests:\n            cpu: \"50m\"\n            memory: \"64Mi\"\n"
	got, err := withArenaNodeLimits(text, "memory: \"64Mi\"\n", PodResourceRequest{CPUMilli: 1000, MemoryMiB: 256})
	if err != nil || got != text+"          limits:\n            cpu: \"1000m\"\n            memory: \"256Mi\"\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

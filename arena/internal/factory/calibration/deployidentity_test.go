package calibration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func regenerate(i TargetIdentity) (worldgen.Bundle, error) {
	s, _ := production.Load()
	return worldgen.Generate(production.GenerationInput(s.Authority, production.Runtime{GeneratorSHA: i.Build.GeneratorSHA}, i.Regime, i.Seed, "HEALTHY_NORMAL"))
}

func configName(path string) (string, bool) {
	if !strings.HasPrefix(path, "configs/") {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(path, "configs/"), ".yaml"), true
}

// worldArtifactIdentity is what the deployer records in the world artifact
// (materialize service_deploy_sha + verified build provenance).
func worldArtifactIdentity(b worldgen.Bundle, image, revision string) (map[string]string, WorldBuildProvenance) {
	out := map[string]string{}
	for path, raw := range b.Files {
		name, ok := configName(path)
		if !ok {
			continue
		}
		sha, err := materialize.DeriveServiceDeploySHA(name, image, raw)
		if err != nil {
			panic(err)
		}
		out[name] = sha
	}
	digest := image[strings.LastIndex(image, "@")+1:]
	return out, WorldBuildProvenance{SchemaVersion: buildProvenanceV1, GeneratorRevision: revision, RuntimeRevision: revision, RuntimeImageReference: image, RuntimeImageDigest: digest, RuntimeImageSource: "https://github.com/psekashyap/odys", VerificationStatus: "verified"}
}

// materializedLive is the live ConfigMap set the deployer creates, including
// the infrastructure ConfigMaps Gate A must tolerate.
func materializedLive(b worldgen.Bundle, image, namespace string) (map[string]map[string]string, error) {
	live := map[string]map[string]string{
		"kube-root-ca.crt":      {"ca.crt": "-----BEGIN CERTIFICATE-----\n"},
		"arena-traffic-config":  {"traffic.json": "{}"},
		"otel-collector-config": {"config.yaml": "receivers:\n  otlp: {}\n"},
	}
	for path, raw := range b.Files {
		name, ok := configName(path)
		if !ok {
			continue
		}
		cfg, err := materializeOne(name, image, namespace, raw)
		if err != nil {
			return nil, err
		}
		live[name+"-config"] = map[string]string{"config.yaml": cfg}
	}
	return live, nil
}

func materializeOne(name, image, namespace string, raw []byte) (string, error) {
	sha, err := materialize.DeriveServiceDeploySHA(name, image, raw)
	if err != nil {
		return "", err
	}
	out, err := materialize.RewriteServiceDeploySHA(bytes.ReplaceAll(raw, []byte(namespacePlaceholder), []byte(namespace)), sha)
	return string(out), err
}

func liveDeploySHA(t *testing.T, live map[string]map[string]string, svc string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\s*deploy_sha: ([0-9a-f]+)$`).FindStringSubmatch(live[svc+"-config"]["config.yaml"])
	if m == nil {
		t.Fatalf("%s has no deploy_sha", svc)
	}
	return m[1]
}

func setLiveDeploySHA(live map[string]map[string]string, svc, value string) {
	cfg := live[svc+"-config"]["config.yaml"]
	live[svc+"-config"] = map[string]string{"config.yaml": regexp.MustCompile(`(?m)^(\s*deploy_sha:) .*$`).ReplaceAllString(cfg, "${1} "+value)}
}

func cloneTarget(q QualificationTarget) QualificationTarget {
	m := make(map[string]string, len(q.Identity.ServiceDeploySHA))
	for k, v := range q.Identity.ServiceDeploySHA {
		m[k] = v
	}
	q.Identity.ServiceDeploySHA = m
	return q
}

type deployIdentityCase struct {
	p    Plan
	b    worldgen.Bundle
	live map[string]map[string]string
	svc  string // the target service
	peer string // another generated service
}

func newDeployIdentityCase(t *testing.T) deployIdentityCase {
	t.Helper()
	p := planFixture(t, "SERVICE_ERROR")
	p.Target = cloneTarget(p.Target)
	b, err := regenerate(p.Target.Identity)
	if err != nil {
		t.Fatal(err)
	}
	live, err := materializedLive(b, p.Target.Identity.RuntimeImage, p.Target.Target.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	c := deployIdentityCase{p: p, b: b, live: live, svc: p.Target.Identity.Fact.Service}
	for name := range p.Target.Identity.ServiceDeploySHA {
		if name != c.svc {
			c.peer = name
			break
		}
	}
	if c.peer == "" {
		t.Fatal("fixture world has one service")
	}
	return c
}

func (c deployIdentityCase) identify() error {
	_, _, err := Observer{Kube: &observationRunner{p: c.p, live: c.live}}.identify(context.Background(), c.p)
	return err
}

// rewriteGenerated mutates the generated template of svc, then materializes
// it CONSISTENTLY (deploy_sha recomputed over the mutated config), i.e. an
// attacker who knows the derivation.
func (c deployIdentityCase) rewriteGenerated(t *testing.T, svc string, mutate func(string) string) {
	t.Helper()
	raw := string(c.b.Files["configs/"+svc+".yaml"])
	changed := mutate(raw)
	if changed == raw {
		t.Fatal("mutation did not change the config")
	}
	cfg, err := materializeOne(svc, c.p.Target.Identity.RuntimeImage, c.p.Target.Target.Namespace, []byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	c.live[svc+"-config"] = map[string]string{"config.yaml": cfg}
}

func TestGateAAcceptsMaterializedDeployIdentity(t *testing.T) {
	c := newDeployIdentityCase(t)
	if err := c.identify(); err != nil {
		t.Fatalf("materialized world rejected: %v", err)
	}
	for svc, want := range c.p.Target.Identity.ServiceDeploySHA {
		got := liveDeploySHA(t, c.live, svc)
		if got != want || got == build.GeneratorSHA || len(got) != 64 {
			t.Fatalf("%s live deploy_sha=%s want derived %s", svc, got, want)
		}
	}
}

func TestGateARejectsDeployIdentityViolations(t *testing.T) {
	otherImage := "example/arena@sha256:" + strings.Repeat("e", 64)
	for name, mutate := range map[string]func(*testing.T, *deployIdentityCase){
		"random deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			setLiveDeploySHA(c.live, c.svc, fmt.Sprintf("%x", sha256.Sum256([]byte("random"))))
		},
		"another service's valid deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			setLiveDeploySHA(c.live, c.svc, liveDeploySHA(t, c.live, c.peer))
		},
		"swapped pair of valid deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			a, b := liveDeploySHA(t, c.live, c.svc), liveDeploySHA(t, c.live, c.peer)
			setLiveDeploySHA(c.live, c.svc, b)
			setLiveDeploySHA(c.live, c.peer, a)
		},
		"generator SHA used directly as live deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			setLiveDeploySHA(c.live, c.svc, build.GeneratorSHA)
		},
		"unmaterialized generated configs (historical defect shape)": func(t *testing.T, c *deployIdentityCase) {
			for svc := range c.p.Target.Identity.ServiceDeploySHA {
				c.live[svc+"-config"] = map[string]string{"config.yaml": string(bytes.ReplaceAll(c.b.Files["configs/"+svc+".yaml"], []byte(namespacePlaceholder), []byte(c.p.Target.Target.Namespace)))}
			}
		},
		"wrong runtime image": func(t *testing.T, c *deployIdentityCase) {
			live, err := materializedLive(c.b, otherImage, c.p.Target.Target.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			c.live = live
		},
		"wrong service name (another service's config under this name)": func(t *testing.T, c *deployIdentityCase) {
			c.live[c.svc+"-config"] = c.live[c.peer+"-config"]
		},
		"wrong service name inside config with recomputed deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			raw := string(c.b.Files["configs/"+c.svc+".yaml"])
			changed := strings.Replace(raw, "name: "+c.svc+"\n", "name: "+c.peer+"\n", 1)
			cfg, err := materializeOne(c.peer, c.p.Target.Identity.RuntimeImage, c.p.Target.Target.Namespace, []byte(changed))
			if err != nil {
				t.Fatal(err)
			}
			c.live[c.svc+"-config"] = map[string]string{"config.yaml": cfg}
		},
		"wrong effective configuration": func(t *testing.T, c *deployIdentityCase) {
			cfg := c.live[c.svc+"-config"]["config.yaml"]
			c.live[c.svc+"-config"] = map[string]string{"config.yaml": regexp.MustCompile(`max_concurrent: [0-9]+`).ReplaceAllString(cfg, "max_concurrent: 9999")}
		},
		"changed scientific field with recomputed deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			c.rewriteGenerated(t, c.svc, func(s string) string {
				return regexp.MustCompile(`max_concurrent: [0-9]+`).ReplaceAllString(s, "max_concurrent: 7777")
			})
		},
		"changed metadata field with recomputed deploy_sha": func(t *testing.T, c *deployIdentityCase) {
			c.rewriteGenerated(t, c.svc, func(s string) string { return strings.Replace(s, "    version: v1\n", "    version: v2\n", 1) })
		},
		"injected metadata field": func(t *testing.T, c *deployIdentityCase) {
			cfg := c.live[c.svc+"-config"]["config.yaml"]
			c.live[c.svc+"-config"] = map[string]string{"config.yaml": strings.Replace(cfg, "    version: v1\n", "    version: v1\n    build_id: x\n", 1)}
		},
		"non-semantic byte mutation": func(t *testing.T, c *deployIdentityCase) {
			c.live[c.svc+"-config"] = map[string]string{"config.yaml": c.live[c.svc+"-config"]["config.yaml"] + "# injected\n"}
		},
		"extra ConfigMap data key": func(t *testing.T, c *deployIdentityCase) {
			c.live[c.svc+"-config"]["extra"] = "x"
		},
		"identity claims another generator lineage": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.Build.GeneratorSHA = strings.Repeat("c", 40)
		},
		"wrong world seal": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.WorldBundleSHA256 = strings.Repeat("f", 64)
		},
		"missing service": func(t *testing.T, c *deployIdentityCase) {
			delete(c.live, c.peer+"-config")
		},
		"extra service": func(t *testing.T, c *deployIdentityCase) {
			c.live["svc-999-config"] = c.live[c.peer+"-config"]
		},
		"extra service under a non-service name": func(t *testing.T, c *deployIdentityCase) {
			c.live["shadow-config"] = c.live[c.peer+"-config"]
		},
		"wrong world-artifact service_deploy_sha value": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.ServiceDeploySHA[c.svc] = strings.Repeat("0", 64)
		},
		"world-artifact service_deploy_sha missing a service": func(t *testing.T, c *deployIdentityCase) {
			delete(c.p.Target.Identity.ServiceDeploySHA, c.peer)
		},
		"world-artifact service_deploy_sha extra service": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.ServiceDeploySHA["svc-999"] = strings.Repeat("1", 64)
		},
		"world-artifact service_deploy_sha from another image": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.ServiceDeploySHA, _ = worldArtifactIdentity(c.b, otherImage, build.GeneratorSHA)
		},
		"unverified build provenance": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.BuildProvenance.VerificationStatus = "unverified"
		},
		"build provenance runtime revision differs (mixed lineage)": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.BuildProvenance.RuntimeRevision = strings.Repeat("d", 40)
		},
		"build provenance executable revision differs": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.BuildProvenance.GeneratorRevision = strings.Repeat("d", 40)
		},
		"build provenance image differs": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.BuildProvenance.RuntimeImageReference = otherImage
		},
		"build provenance missing": func(t *testing.T, c *deployIdentityCase) {
			c.p.Target.Identity.BuildProvenance = WorldBuildProvenance{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newDeployIdentityCase(t)
			mutate(t, &c)
			err := c.identify()
			if err == nil {
				t.Fatal("Gate A accepted a deploy identity violation")
			}
			t.Logf("rejected: %v", err)
		})
	}
}

// Identity-level violations must already be refused when the plan is built,
// before any live observation.
func TestGateAPlanRejectsDeployIdentityAndProvenanceViolations(t *testing.T) {
	s, _ := production.Load()
	otherImage := "example/arena@sha256:" + strings.Repeat("e", 64)
	for name, mutate := range map[string]func(*QualificationTarget, worldgen.Bundle){
		"tampered service_deploy_sha": func(q *QualificationTarget, _ worldgen.Bundle) {
			for k := range q.Identity.ServiceDeploySHA {
				q.Identity.ServiceDeploySHA[k] = strings.Repeat("0", 64)
				break
			}
		},
		"missing service_deploy_sha": func(q *QualificationTarget, _ worldgen.Bundle) { q.Identity.ServiceDeploySHA = nil },
		"extra service_deploy_sha": func(q *QualificationTarget, _ worldgen.Bundle) {
			q.Identity.ServiceDeploySHA["svc-999"] = strings.Repeat("1", 64)
		},
		"service_deploy_sha of another image": func(q *QualificationTarget, b worldgen.Bundle) {
			q.Identity.ServiceDeploySHA, _ = worldArtifactIdentity(b, otherImage, build.GeneratorSHA)
		},
		"generator sha used as service_deploy_sha": func(q *QualificationTarget, _ worldgen.Bundle) {
			for k := range q.Identity.ServiceDeploySHA {
				q.Identity.ServiceDeploySHA[k] = build.GeneratorSHA
			}
		},
		"unverified provenance": func(q *QualificationTarget, _ worldgen.Bundle) { q.Identity.BuildProvenance.VerificationStatus = "" },
		"provenance schema":     func(q *QualificationTarget, _ worldgen.Bundle) { q.Identity.BuildProvenance.SchemaVersion = "v0" },
		"provenance runtime revision": func(q *QualificationTarget, _ worldgen.Bundle) {
			q.Identity.BuildProvenance.RuntimeRevision = strings.Repeat("d", 40)
		},
		"provenance digest": func(q *QualificationTarget, _ worldgen.Bundle) {
			q.Identity.BuildProvenance.RuntimeImageDigest = "sha256:" + strings.Repeat("e", 64)
		},
		"runtime image differs from recorded world": func(q *QualificationTarget, _ worldgen.Bundle) {
			q.Identity.RuntimeImage = otherImage
		},
	} {
		for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
			t.Run(family+"/"+name, func(t *testing.T) {
				p := planFixture(t, family)
				q := cloneTarget(p.Target)
				b, err := regenerate(q.Identity)
				if err != nil {
					t.Fatal(err)
				}
				mutate(&q, b)
				_, err = BuildPlan(s, family, q, "/other")
				if err == nil {
					t.Fatal("invalid deploy identity/provenance accepted at plan time")
				}
				t.Logf("rejected: %v", err)
			})
		}
	}
}

// The live deploy identity zeroes the generator deploy_sha placeholder, and
// for some seeds (this fixture) two generator revisions produce identical
// service configs; provider selection can differ for others. Live ConfigMaps
// therefore cannot be relied on to reveal lineage. Lineage is bound through
// the identity: world seal and verified build provenance must name the same
// revision as Build.
func TestGateALineageBindsThroughWorldSealAndProvenanceNotLiveConfigs(t *testing.T) {
	c := newDeployIdentityCase(t)
	i := c.p.Target.Identity
	i.Build.GeneratorSHA = strings.Repeat("c", 40)
	other, err := regenerate(i)
	if err != nil {
		t.Fatal(err)
	}
	otherLive, err := materializedLive(other, c.p.Target.Identity.RuntimeImage, c.p.Target.Target.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range c.live {
		if otherLive[name]["config.yaml"] != data["config.yaml"] {
			t.Fatalf("%s: live config unexpectedly lineage-dependent", name)
		}
	}
	if other.WorldBundleSHA256 == c.b.WorldBundleSHA256 {
		t.Fatal("world seal does not bind generator lineage")
	}
	for name, mutate := range map[string]func(*TargetIdentity){
		"world seal of other lineage": func(x *TargetIdentity) { x.WorldBundleSHA256 = other.WorldBundleSHA256 },
		"provenance of other lineage": func(x *TargetIdentity) {
			x.BuildProvenance.GeneratorRevision, x.BuildProvenance.RuntimeRevision = i.Build.GeneratorSHA, i.Build.GeneratorSHA
		},
		"build claims other lineage": func(x *TargetIdentity) { x.Build.GeneratorSHA = i.Build.GeneratorSHA },
		"seal and provenance of other lineage": func(x *TargetIdentity) {
			x.WorldBundleSHA256 = other.WorldBundleSHA256
			x.BuildProvenance.GeneratorRevision, x.BuildProvenance.RuntimeRevision = i.Build.GeneratorSHA, i.Build.GeneratorSHA
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDeployIdentityCase(t)
			mutate(&d.p.Target.Identity)
			err := d.identify()
			if err == nil {
				t.Fatal("wrong source/generator lineage accepted")
			}
			t.Logf("rejected: %v", err)
		})
	}
}

package main

// TestFactoryHandoffGeneratedInputs is the suite-to-executor handoff check of the ODYS Factory V2 control plane: REAL
// control-plane-generated episode inputs (targets.json and the prepared plan's exact experiment argv and env, exported
// by factory/handoff_check.py) run through this executable's own code:
//
//   - live.LoadConfigFromEnv: the strict decode and full Config.Validate (target and episode-binding validation:
//     service, slot, provider kind, Kafka topic, episode scope) exactly as the live resolver loads it;
//   - runFactoryEpisode: every pre-cluster FACTORY admission check (capability and provider opt-in, actuator
//     parameter bounds, target provider kind and world service, provider presence, compound relationship, world
//     bundle identity, maximum run) and the read-only cluster identity observation.
//
// The recording kubectl answers only the read-only identity lookup, with a DIFFERENT cluster UID, so an admitted run
// stops at the environment binding ("nothing was deployed") before any registry, journal, world or fault exists. What
// this cannot validate (marked UNVERIFIED in the report): the release binary's own build identity (faked here; the
// preflight verifies the real one), the cluster-side deploy, the resolver's late binding to the deployed namespace and
// pods, and every actuator's provider handle at runtime.
//
// Fixtures: $FACTORY_HANDOFF_FIXTURES (a handoff_check.py export) or testdata/factory-handoff. Each <name>/ holds
// targets.json and launch.json {argv, env, expect: ADMITTED | REFUSED_LIVE_CONFIG | REFUSED_FACTORY_RUN, expect_error}.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// The public release replaces campaign seeds derived from the private cluster identity, so fixtures recorded from
// the original seeds cannot match here. tools/check/manifest.json lists the same tests as unavailable in the export profile.
const publicSeedSkip = "the recorded world was generated from a campaign seed derived from the private cluster identity; the public release replaces that seed, so this fixture cannot match (tools/check/manifest.json, arena-go)"

type handoffLaunch struct {
	Argv        []string          `json:"argv"`
	Env         map[string]string `json:"env"`
	Expect      string            `json:"expect"`
	ExpectError string            `json:"expect_error"`
	Actuators   []string          `json:"actuators"`
}

// handoffDropEnv are run-root / host-path keys: the test's own temp roots (gateBDeps) replace them.
var handoffDropEnv = map[string]bool{"PATH": true}

func handoffFixtureDirs(t *testing.T) []string {
	t.Helper()
	root := os.Getenv("FACTORY_HANDOFF_FIXTURES")
	if root == "" {
		root = filepath.Join("testdata", "factory-handoff")
	}
	dirs, err := filepath.Glob(filepath.Join(root, "*", "launch.json"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no handoff fixtures under %s", root)
	}
	for i := range dirs {
		dirs[i] = filepath.Dir(dirs[i])
	}

	return dirs
}

// publicSeedFixtures are the handoff fixtures whose recorded world came from a seed the public release replaces.
var publicSeedFixtures = map[string]bool{
	"dc-2-prelaunch":              true,
	"f07-fixed-same-world":        true,
	"f08-prelaunch":               true,
	"f09-prelaunch":               true,
	"neg-dc2-effect-not-a-callee": true,
}

func TestFactoryHandoffGeneratedInputs(t *testing.T) {
	for _, dir := range handoffFixtureDirs(t) {
		dir := dir
		t.Run(filepath.Base(dir), func(t *testing.T) {
			if publicSeedFixtures[filepath.Base(dir)] {
				t.Skip(publicSeedSkip)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "launch.json"))
			if err != nil {
				t.Fatal(err)
			}
			var L handoffLaunch
			if err := json.Unmarshal(raw, &L); err != nil {
				t.Fatal(err)
			}
			targets, err := filepath.Abs(filepath.Join(dir, "targets.json"))
			if err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for k, v := range L.Env {
				if handoffDropEnv[k] || strings.HasSuffix(k, "_ROOT") || strings.HasSuffix(k, "_DIR") {
					continue
				}
				env[k] = v
			}
			env[live.EnvTargets] = targets
			lookup := func(k string) string { return env[k] }

			// the production load path: the file named by ARENA_QUALIFY_TARGETS, strictly decoded and validated
			cfg, err := live.LoadConfigFromEnv(lookup)
			if L.Expect == "REFUSED_LIVE_CONFIG" {
				if err == nil || !strings.Contains(err.Error(), L.ExpectError) {
					t.Fatalf("want the executor to refuse the live configuration with %q, got %v", L.ExpectError, err)
				}

				return
			}
			if err != nil {
				t.Fatalf("the executor's live configuration refuses the generated inputs: %v", err)
			}
			if L.Expect != "ADMITTED" && L.Expect != "REFUSED_FACTORY_RUN" {
				t.Fatalf("unknown expectation %q", L.Expect)
			}
			d, k, _ := factoryRunDeps(t, cfg, env)
			k.uid = "5e5e0007-ffff-4fff-8fff-ffffffffffff" // stop at the environment binding: nothing can be deployed
			d.build = func() (qualification.BuildIdentity, error) {
				return qualification.BuildIdentity{ExecutableSHA256: env[EnvFactoryExpectExecutable], GoVersion: "go1.22.12",
					VCSRevision: env[EnvFactoryExpectRevision]}, nil
			}
			d.resolver = func(getenv func(string) string) (*live.Resolver, error) {
				c, err := live.LoadConfigFromEnv(lookup)
				if err != nil {
					return nil, err
				}

				return live.NewResolver(c, live.Deps{Kubectl: k, Now: time.Now, Getenv: getenv,
					Sleep: func(context.Context, time.Duration) error { return nil }})
			}
			if len(L.Argv) < 2 || L.Argv[0] != "factory-run" {
				t.Fatalf("argv %v is not a factory-run invocation", L.Argv)
			}
			code, out, errOut := invoke(t, d, L.Argv...)
			if L.Expect == "REFUSED_FACTORY_RUN" {
				if code == exitOK || !strings.Contains(errOut, L.ExpectError) || strings.Contains(errOut, "nothing was deployed") {
					t.Fatalf("want factory-run to refuse with %q before the cluster binding: exit=%d stderr=%q", L.ExpectError, code, errOut)
				}
				if len(k.calls) > 1 {
					t.Fatalf("kubectl calls %v after a refusal", k.calls)
				}

				return
			}
			if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
				t.Fatalf("not admitted up to the cluster binding: exit=%d stderr=%q stdout=%q", code, errOut, out)
			}
			if !strings.Contains(out, "factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED") {
				t.Fatalf("no FACTORY admission line: %q", out)
			}
			for _, a := range L.Actuators {
				if !strings.Contains(out, "factory\tFAULT\t"+a) {
					t.Fatalf("actuator %s was not admitted: %q", a, out)
				}
			}
			if len(k.calls) != 1 || strings.Join(k.calls[0], " ") != "get namespace kube-system -o jsonpath={.metadata.uid}" {
				t.Fatalf("kubectl calls %v: only the read-only identity lookup is allowed", k.calls)
			}
		})
	}
}

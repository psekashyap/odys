package main

// Path A pre-injection gate handoff report (release candidate af2ad14). NOT part of the arena source tree and never
// committed under arena/: the offline check ops/factory/v2/tests/patha_handoff_offline.py copies this file into the throw-away copy of arena/ inside the
// pinned toolchain container (--network none, repository mounted read-only) next to factory_handoff_test.go. It asserts
// nothing (TestFactoryHandoffGeneratedInputs asserts); it replays the same invocation with the same deps and the same
// cluster-binding stop, and logs the executor's own stdout lines, exit code, stderr and kubectl calls per fixture.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

func TestPathAGateHandoffReport(t *testing.T) {
	for _, dir := range handoffFixtureDirs(t) {
		dir := dir
		t.Run(filepath.Base(dir), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, "launch.json"))
			if err != nil {
				t.Fatal(err)
			}
			var L handoffLaunch
			if err := json.Unmarshal(raw, &L); err != nil {
				t.Fatal(err)
			}
			targets, _ := filepath.Abs(filepath.Join(dir, "targets.json"))
			env := map[string]string{}
			for k, v := range L.Env {
				if handoffDropEnv[k] || strings.HasSuffix(k, "_ROOT") || strings.HasSuffix(k, "_DIR") {
					continue
				}
				env[k] = v
			}
			env[live.EnvTargets] = targets
			lookup := func(k string) string { return env[k] }
			cfg, err := live.LoadConfigFromEnv(lookup)
			if err != nil {
				t.Logf("LIVE_CONFIG_REFUSED\t%v", err)
				return
			}
			d, k, _ := factoryRunDeps(t, cfg, env)
			k.uid = "5e5e0007-ffff-4fff-8fff-ffffffffffff" // stop at the environment binding: nothing can be deployed
			d.build = func() (qualification.BuildIdentity, error) {
				return qualification.BuildIdentity{ExecutableSHA256: env[EnvFactoryExpectExecutable], GoVersion: "go1.22.12",
					VCSRevision: env[EnvFactoryExpectRevision]}, nil
			}
			code, out, errOut := invoke(t, d, L.Argv...)
			t.Logf("GATE_ENV\t%s=%q\t%s=%q", EnvFactoryPreInjectionGate, env[EnvFactoryPreInjectionGate], EnvFactoryPreInjectionGateSHA256, env[EnvFactoryPreInjectionGateSHA256])
			for _, ln := range strings.Split(out, "\n") {
				if strings.HasPrefix(ln, "factory") {
					t.Logf("STDOUT\t%s", ln)
				}
			}
			t.Logf("EXIT\t%d\tSTDERR\t%s\tKUBECTL\t%v", code, strings.TrimSpace(errOut), k.calls)
		})
	}
}

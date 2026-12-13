// qualification-tool: helper for a recorded live qualification attempt. It contains NO contract logic of its own: every
// answer comes from the unchanged candidate packages (calibration.Plan.Binding, production.TargetFacts,
// live.LoadConfig). DIAGNOSTIC/UNQUALIFIED.
//
//	qualification-tool replay-day7 PLAN.json RUNG          -> attempt id the real code derives for a frozen historical plan
//	qualification-tool attempt-id TARGET.json AUTHORITY_SHA256 FAMILY ACTUATOR PARAMS_JSON -> {attempt_id, actuator_instance, binding}
//	qualification-tool fact LIVE_TARGETS.json SERVICE FAMILY -> production.TargetFact of SERVICE in the episode world
//	qualification-tool validate CONFIG.json                -> live.LoadConfig (strict decode + Validate)
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/factory/calibration"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "qualification-tool: "+format+"\n", a...)
	os.Exit(1)
}

func strict(path string, v any) {
	raw, err := os.ReadFile(path)
	if err != nil {
		die("%v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		die("decode %s: %v", path, err)
	}
}

func out(v any) {
	raw, _ := json.Marshal(v)
	fmt.Println(string(raw))
}

func main() {
	if len(os.Args) < 2 {
		die("usage: replay-day7|attempt-id|fact|validate ...")
	}
	a := os.Args[2:]
	switch os.Args[1] {
	case "replay-day7":
		var p calibration.Plan
		strict(a[0], &p)
		i, _ := strconv.Atoi(a[1])
		b := p.Binding(i)
		out(map[string]any{"attempt_id": b.AttemptID, "actuator_instance": b.ActuatorInstance})
	case "attempt-id":
		var t calibration.QualificationTarget
		strict(a[0], &t)
		var params map[string]int64
		if err := json.Unmarshal([]byte(a[4]), &params); err != nil {
			die("params: %v", err)
		}
		p := calibration.Plan{AuthoritySHA256: a[1], Family: a[2], ActuatorID: a[3], Target: t, Rungs: []calibration.Rung{{Index: 0, Params: params}}}
		b := p.Binding(0)
		out(map[string]any{"attempt_id": b.AttemptID, "actuator_instance": b.ActuatorInstance, "binding": b})
	case "fact":
		f, err := os.Open(a[0])
		if err != nil {
			die("%v", err)
		}
		cfg, err := live.LoadConfig(f)
		if err != nil {
			die("targets: %v", err)
		}
		bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
		if err != nil {
			die("generate: %v", err)
		}
		facts, err := production.TargetFacts(bundle)
		if err != nil {
			die("facts: %v", err)
		}
		for _, x := range facts {
			if x.Service == a[1] && x.Family == a[2] {
				out(map[string]any{"fact": x, "world_bundle_sha256": bundle.WorldBundleSHA256})
				return
			}
		}
		die("no %s fact for %s", a[2], a[1])
	case "validate":
		f, err := os.Open(a[0])
		if err != nil {
			die("%v", err)
		}
		if _, err := live.LoadConfig(f); err != nil {
			fmt.Fprintf(os.Stderr, "arena-gate: live configuration: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("LIVE_CONFIG_VALID")
	default:
		die("unknown subcommand %q", os.Args[1])
	}
}

// Command lr-inspect is an offline, read-only ops tool (LOCAL-RESEARCH-V1,
// not part of the C11 release): it replays one Day 9 root with the C11
// qualsup.StatusInspector and classifies its consumed slots with the C11
// qualsup.LocalResearchEligibility (custody from the controller's own
// uploads), re-verifies each closed slot's sealed trees against their
// ledgered custody manifests (custody.Reverify), and prints the result with
// the root's per-slot directories.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/qualsup"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: lr-inspect <day9-root>")
		os.Exit(2)
	}
	root := os.Args[1]
	cs, err := qualsup.StatusInspector{}.Inspect(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	l := production.Layout{Root: root}
	dirs := map[string]map[string]string{}
	reverify := map[string]map[string]any{}
	for _, s := range cs.Slots {
		id := production.ProductionID(s.Sequence)
		dirs[id] = map[string]string{"episode_dir": l.EpisodeDir(s.Sequence), "private_dir": l.PrivateDir(s.Sequence)}
		for tree, p := range map[string][2]string{"episode": {l.EpisodeDir(s.Sequence), s.EpisodeSeal}, "private": {l.PrivateDir(s.Sequence), s.PrivateSeal}} {
			if p[1] == "" {
				continue
			}
			v := custody.Reverify(p[0], p[1])
			if reverify[id] == nil {
				reverify[id] = map[string]any{}
			}
			reverify[id][tree] = map[string]any{"manifest_sha256": p[1], "ok": v.OK(), "rule_id": v.RuleID, "reasons": v.Reasons}
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"schema": "lr-inspect.v1", "case_state": cs,
		"local_research_eligibility": qualsup.LocalResearchEligibility(cs, map[string]bool{}), "slot_dirs": dirs, "reverify": reverify}); err != nil {
		os.Exit(1)
	}
}

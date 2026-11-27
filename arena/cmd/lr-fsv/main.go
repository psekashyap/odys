// Command lr-fsv is an offline, read-only ops tool (LOCAL-RESEARCH-V1, not
// part of the C11 release): it decodes a sealed Day 9 run configuration
// (d9live.Load, pinned by its sha256), resolves its DQ authority exactly as d9live.Build
// does (ResolveDQAuthority) and applies the frozen d9live.FirstStageValidation
// to a first-stage report with the same expectation Build passes in pilot
// scope. It prints ACCEPTED or the refusal and writes nothing.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: lr-fsv <run-config.json> <first-stage-report.json> <report-sha256>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Println("REFUSED: config:", err)
		os.Exit(4)
	}
	sum := sha256.Sum256(raw)
	cfg, _, err := d9live.Load(os.Args[1], hex.EncodeToString(sum[:]))
	if err != nil {
		fmt.Println("REFUSED: config:", err)
		os.Exit(4)
	}
	dq, _, err := d9live.ResolveDQAuthority(cfg.DQ.Authority, cfg.DQ.Adoption, cfg.DQ.ToolDir)
	if err != nil {
		fmt.Println("REFUSED: dq authority:", err)
		os.Exit(4)
	}
	expect := externaldq.Expectation{SourceRevision: cfg.Runtime.GeneratorSHA, GateSHA256: cfg.Binaries.ArenaGate.SHA256,
		ImageDigest: cfg.Runtime.ArenaImageDigest, ClusterUID: cfg.Environment.ClusterUID}
	if err := d9live.FirstStageValidation(&d9live.FileRef{Path: os.Args[2], SHA256: os.Args[3]}, dq, expect); err != nil {
		fmt.Println("REFUSED:", err)
		os.Exit(4)
	}
	fmt.Println("ACCEPTED: d9live.FirstStageValidation (frozen C11) accepts", os.Args[2])
}

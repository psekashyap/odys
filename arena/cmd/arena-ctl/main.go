// Command arena-ctl is the operator CLI over the live-world control plane.
//
//	arena-ctl deploy           ...
//	arena-ctl destroy          ...
//	arena-ctl episode-finalize ...
//
// Every behaviour lives in internal/liveworld, which the Gate-B live episode
// Environment drives through the same entry points. This file holds only
// process plumbing, so arena-ctl and the Environment cannot drift.
package main

import (
	"context"
	"os"

	"github.com/psekashyap/odys/arena/internal/liveworld"
)

func main() {
	os.Exit(liveworld.Run(
		context.Background(),
		os.Args[1:],
		liveworld.ProductionDependencies(),
		os.Stdout,
		os.Stderr,
	))
}

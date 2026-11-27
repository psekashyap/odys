// Command v2-stage-seal seals one finished V2 smoke stage directory exactly
// as the D9 controller seals a stage (custody.SealSlot: a write-once
// SHA256SUMS inside the stage, then custody.Reverify) and writes the
// stage's external seal pin beside it (d9live.SealPinPath: <dir>.SEAL.sha256,
// the external DQ's --seal-file). It adds no rule and touches nothing else.
//
//	v2-stage-seal <absolute-stage-dir>
//
// Exit 0: sealed and re-verified, the manifest sha256 printed; 1: refused.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: v2-stage-seal <absolute-stage-dir>")

		return 2
	}
	dir := args[0]
	pin := d9live.SealPinPath(dir)
	if _, err := os.Lstat(pin); err == nil {
		fmt.Fprintf(stderr, "v2-stage-seal: %s already exists (write-once)\n", pin)

		return 1
	}
	_, sum, err := custody.SealSlot(dir)
	if err != nil {
		fmt.Fprintf(stderr, "v2-stage-seal: %v\n", err)

		return 1
	}
	if v := custody.Reverify(dir, sum); !v.OK() {
		fmt.Fprintf(stderr, "v2-stage-seal: re-verify: %v\n", v.Reasons)

		return 1
	}
	f, err := os.OpenFile(pin, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		fmt.Fprintf(stderr, "v2-stage-seal: %v\n", err)

		return 1
	}
	_, werr := f.Write([]byte(sum + "\n"))
	if cerr := f.Close(); werr != nil || cerr != nil {
		fmt.Fprintf(stderr, "v2-stage-seal: write pin: %v %v\n", werr, cerr)

		return 1
	}
	fmt.Fprintln(stdout, sum)

	return 0
}

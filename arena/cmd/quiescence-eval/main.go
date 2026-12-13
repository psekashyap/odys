// Command quiescence-eval runs the unchanged Q01 quiescence evaluation
// (internal/factory/q01.Evaluate) over one episode stage directory and
// prints the verdict JSON. It is the V2 smoke driver for runs made outside
// the production supervisor: it builds exactly the quiescence.Input the
// controller builds (productionrun/d9_q01.go) from flags, and changes no
// threshold or logic. It reads only; it writes nothing but stdout.
//
//	quiescence-eval -stage-dir DIR -gate-a-end RFC3339 -episode-id ID -seed N \
//	  -actuator ID -target-service SVC [-target-slot SLOT] [-queues-declared] \
//	  -campaign-id ID -cluster-uid UID (-tolerances FILE | -contract FILE -contract-sha256 HEX [-tolerances FILE])
//
// -contract FILE is the Factory V2 mode: the governing tolerances record is
// the one the frozen experiment contract (odys.factory.v2.experiment-contract.v2,
// acceptance.tolerances {path, sha256, derivation_sha256, policy_sha256})
// names and pins. The record must be a contract v4 record whose derivation
// block carries the contract's derivation and policy hashes: a v1-v3
// (V1-science) record is refused in this mode, so no V1 record can govern a
// V2 experiment through it. A relative path is resolved against the
// contract's directory. The contract's stamp and scientific_sha256 are
// verified over its canonical bytes; -contract-sha256 (required with
// -contract) pins the scientific_sha256 (the contract_sha256 every interface
// records). The
// record's derivation.frozen_at must be the contract's freeze_at, and each
// v4 criterion's check must be the contract's acceptance check of that id
// (metric, H0/H1, direction, criterion, alpha_allocated, n_required).
//
// Exit 0: a verdict was printed (whatever its outcome); 2: usage or an
// unreadable / invalid tolerances record or contract.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("quiescence-eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		in                quiescence.Input
		gateAEnd, tolPath string
		contractPath      string
		contractSHA       string
	)
	fs.StringVar(&in.StageDir, "stage-dir", "", "episode stage directory (run/, prometheus-export/, gate-a/)")
	fs.StringVar(&gateAEnd, "gate-a-end", "", "authoritative Gate-A end, RFC 3339")
	fs.StringVar(&in.EpisodeID, "episode-id", "", "episode ID")
	fs.Int64Var(&in.Seed, "seed", 0, "episode seed")
	fs.StringVar(&in.ActuatorID, "actuator", "", "fault actuator ID")
	fs.StringVar(&in.TargetService, "target-service", "", "sealed fault target service")
	fs.StringVar(&in.TargetSlot, "target-slot", "", "sealed fault target slot")
	fs.BoolVar(&in.QueuesDeclared, "queues-declared", false, "the world declares queues")
	fs.StringVar(&in.CampaignID, "campaign-id", "", "campaign ID")
	fs.StringVar(&in.ClusterUID, "cluster-uid", "", "kube-system namespace UID")
	fs.StringVar(&tolPath, "tolerances", "", "pre-registered Q01 tolerances record (its sha256 is computed)")
	fs.StringVar(&contractPath, "contract", "", "frozen experiment contract (odys.factory.v2.experiment-contract.v2) naming the governing v4 tolerances record")
	fs.StringVar(&contractSHA, "contract-sha256", "", "required with -contract: the pin of the contract's scientific_sha256 (its contract_sha256 identity)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "quiescence-eval: unexpected arguments %q\n", fs.Args())

		return 2
	}
	if tolPath == "" && contractPath == "" {
		fmt.Fprintln(stderr, "quiescence-eval: -tolerances or -contract is required")

		return 2
	}
	if (contractSHA != "") != (contractPath != "") {
		fmt.Fprintln(stderr, "quiescence-eval: -contract and -contract-sha256 (its scientific_sha256 pin) go together: without the pin any self-consistent contract would govern")

		return 2
	}
	for name, v := range map[string]string{"stage-dir": in.StageDir, "gate-a-end": gateAEnd, "episode-id": in.EpisodeID, "actuator": in.ActuatorID,
		"target-service": in.TargetService, "campaign-id": in.CampaignID, "cluster-uid": in.ClusterUID} {
		if v == "" {
			fmt.Fprintf(stderr, "quiescence-eval: -%s is required\n", name)

			return 2
		}
	}
	end, err := time.Parse(time.RFC3339Nano, gateAEnd)
	if err != nil {
		fmt.Fprintf(stderr, "quiescence-eval: -gate-a-end: %v\n", err)

		return 2
	}
	in.GateAEnd = end
	var binding *contractBinding
	if contractPath != "" {
		if binding, err = readContract(contractPath, contractSHA); err != nil {
			fmt.Fprintf(stderr, "quiescence-eval: -contract: %v\n", err)

			return 2
		}
		// The contract binds its record by sha (the path is outside the
		// scientific view): -tolerances may name the file; it is still
		// verified against the contract's pinned sha256.
		if tolPath == "" {
			if binding.TolerancesPath() == "" {
				fmt.Fprintln(stderr, "quiescence-eval: -contract: the contract names no tolerances path; pass -tolerances FILE (verified by its pinned sha256)")

				return 2
			}
			tolPath = binding.TolerancesPath()
		}
	}
	raw, err := os.ReadFile(tolPath)
	if err != nil {
		fmt.Fprintf(stderr, "quiescence-eval: %v\n", err)

		return 2
	}
	sum := sha256.Sum256(raw)
	in.TolerancesSHA256 = hex.EncodeToString(sum[:])
	pin := in.TolerancesSHA256
	if binding != nil {
		pin = binding.TolerancesSHA256()
	}
	load := quiescence.LoadTolerances // -tolerances: the V1-science record path (v1-v3)
	if binding != nil {
		load = quiescence.LoadTolerancesV4 // -contract: the governing v4 record
	}
	if in.Tolerances, err = load(tolPath, pin); err != nil {
		fmt.Fprintf(stderr, "quiescence-eval: %v\n", err)

		return 2
	}
	if binding != nil {
		if err := binding.Check(in.Tolerances); err != nil {
			fmt.Fprintf(stderr, "quiescence-eval: -contract: %v\n", err)

			return 2
		}
	}
	out, err := json.MarshalIndent(quiescence.Evaluate(in), "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "quiescence-eval: %v\n", err)

		return 2
	}
	_, _ = stdout.Write(append(out, '\n'))

	return 0
}

// ContractSchema is the frozen experiment contract's schema (I4); the
// binding lives in q01 (contract_binding.go) so q01c can reuse it.
const ContractSchema = quiescence.ContractSchemaV2

type contractBinding = quiescence.ContractBinding

func readContract(path, pin string) (*contractBinding, error) {
	return quiescence.ReadContractV4(path, pin)
}

func scientificSHA256(raw []byte) (string, error) { return quiescence.ContractScientificSHA256(raw) }

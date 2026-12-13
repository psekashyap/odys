#!/usr/bin/env bash
# Build the release-candidate BrainView oracle (rc-view-check) for the
# Mission Control parity tests of the candidate 5 s view shape (RC-1..RC-4).
# The arena tree of the candidate revision is exported with `git archive`
# into a private scratch directory OUTSIDE the repository, a tiny command is
# added there, and it is built there; nothing in the checkout is touched.
#
#   rc-view-check verify <view.json>...   one JSON line per file: sha256 and
#                                         the candidate's verdict (strict
#                                         decode, Validate, byte equality
#                                         with brainview.Marshal)
#   rc-view-check canon <in> <out>        strict decode, then brainview.Marshal
#
# usage: scripts/build-shape-oracle.sh   prints the binary path on stdout
# env:   ODYS_RC_REV (default eb3f29d7, branch release-candidate-5s-72427b7),
#        ODYS_RC_ORACLE_DIR (default: a fresh private scratch directory)
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(git -C "$here" rev-parse --show-toplevel)"
rev="$(git -C "$repo" rev-parse --verify "${ODYS_RC_REV:-eb3f29d7}^{commit}")"
# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$repo" . "$here/scripts/lib/privdir.sh"
out="${ODYS_RC_ORACLE_DIR:-}"
private_dir out "odys-rc-oracle-${rev:0:12}" >&2 || exit 2
src="$out/src"
mkdir -m 0700 "$src"
git -C "$repo" archive --format=tar "$rev" arena | tar -x -C "$src"
mkdir -p "$src/arena/cmd/rc-view-check"
cat >"$src/arena/cmd/rc-view-check/main.go" <<'GO'
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

func decode(raw []byte) (brainview.BrainView, error) {
	var v brainview.BrainView
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, fmt.Errorf("strict: %v", err)
	}
	if dec.More() {
		return v, fmt.Errorf("strict: trailing data")
	}

	return v, nil
}

func verdict(raw []byte) (string, string) {
	v, err := decode(raw)
	if err != nil {
		return "INVALID", err.Error()
	}
	if v.SchemaVersion != brainview.SchemaVersion {
		return "SCHEMA", v.SchemaVersion
	}
	if err := v.Validate(); err != nil {
		return "INVALID", err.Error()
	}
	again, err := brainview.Marshal(v)
	if err != nil {
		return "INVALID", err.Error()
	}
	if !bytes.Equal(again, raw) {
		return "INVALID", "not canonical"
	}

	return "VALID", ""
}

func main() {
	if len(os.Args) == 4 && os.Args[1] == "canon" {
		raw, err := os.ReadFile(os.Args[2])
		if err == nil {
			var v brainview.BrainView
			if v, err = decode(raw); err == nil {
				var b []byte
				if b, err = brainview.Marshal(v); err == nil {
					err = os.WriteFile(os.Args[3], b, 0o644)
				}
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) < 3 || os.Args[1] != "verify" {
		fmt.Fprintln(os.Stderr, "usage: rc-view-check verify <file>... | canon <in> <out>")
		os.Exit(2)
	}
	enc := json.NewEncoder(os.Stdout)
	for _, f := range os.Args[2:] {
		raw, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		h := sha256.Sum256(raw)
		v, detail := verdict(raw)
		_ = enc.Encode(map[string]string{"file": f, "sha256": hex.EncodeToString(h[:]), "verdict": v, "error": detail})
	}
}
GO
(cd "$src/arena" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "$out/rc-view-check" ./cmd/rc-view-check)
echo "{\"arena_revision\": \"$rev\", \"arena_tree\": \"$(git -C "$repo" rev-parse "$rev:arena")\", \"binary_sha256\": \"$(sha256sum "$out/rc-view-check" | cut -d' ' -f1)\"}" >"$out/RC-ORACLE.json"
echo "$out/rc-view-check"

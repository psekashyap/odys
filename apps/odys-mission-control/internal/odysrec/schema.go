package odysrec

import (
	"bytes"
	"embed"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// The shared ODYS contracts. schemas/ holds byte-identical copies of
// contracts/schemas/*.schema.json (go:embed cannot reach outside the
// module; TestSchemasPinnedToContracts pins the copies to the originals).
const (
	ContractFeatures = "odys.model.features.v1"
	ContractScore    = "odys.model.score.v1"
	ContractDecision = "odys.decision.v2"
	ContractTrace    = "odys.investigation.trace.v1"
	// ContractSequence (contract revision 2) indexes an incident's sealed decisions.
	ContractSequence = "odys.decision.sequence.v1"
	// BrainViewSchema is the sealed Factory Brain-safe view.
	BrainViewSchema = "arena.brainview.v1"
)

// Contracts lists the contracts this reader accepts.
var Contracts = []string{ContractFeatures, ContractScore, ContractDecision, ContractTrace, ContractSequence}

//go:embed schemas/*.schema.json
var schemaFS embed.FS

var (
	compileOnce sync.Once
	compiled    map[string]*jsonschema.Schema
	compileErr  error
)

func schemas() (map[string]*jsonschema.Schema, error) {
	compileOnce.Do(func() {
		c := jsonschema.NewCompiler()
		c.DefaultDraft(jsonschema.Draft2020)
		out := map[string]*jsonschema.Schema{}
		for _, name := range Contracts {
			raw, err := schemaFS.ReadFile("schemas/" + name + ".schema.json")
			if err != nil {
				compileErr = err
				return
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				compileErr = err
				return
			}
			id := "urn:odys:schema:" + name
			if err := c.AddResource(id, doc); err != nil {
				compileErr = err
				return
			}
			s, err := c.Compile(id)
			if err != nil {
				compileErr = err
				return
			}
			out[name] = s
		}
		compiled = out
	})

	return compiled, compileErr
}

// SchemaProblems validates raw against the named contract's JSON Schema and
// returns every violation (empty when valid).
func SchemaProblems(contract string, raw []byte) ([]string, error) {
	all, err := schemas()
	if err != nil {
		return nil, fmt.Errorf("odysrec: compile contract schemas: %w", err)
	}
	s, ok := all[contract]
	if !ok {
		return nil, fmt.Errorf("odysrec: unknown contract %q", contract)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return []string{"not JSON: " + err.Error()}, nil
	}
	verr := s.Validate(inst)
	if verr == nil {
		return nil, nil
	}
	ve, ok := verr.(*jsonschema.ValidationError)
	if !ok {
		return []string{verr.Error()}, nil
	}
	var out []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			// location and keyword only: a refused record's values are
			// never repeated (it may not be Brain-safe)
			out = append(out, "/"+strings.Join(e.InstanceLocation, "/")+": "+strings.Join(e.ErrorKind.KeywordPath(), "/"))
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	sort.Strings(out)
	if len(out) > maxProblems {
		out = append(out[:maxProblems], fmt.Sprintf("... %d more", len(out)-maxProblems))
	}

	return out, nil
}

// maxProblems bounds the problems listed for one refused record.
const maxProblems = 20

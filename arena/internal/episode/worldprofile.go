package episode

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
)

// The provisional world profile is repository data (worldprofile.json), not
// code. It is a test-environment restriction, not a capability restriction;
// no provider interface is designed here.

//go:embed worldprofile.json
var worldProfileJSON []byte

var ErrInvalidWorldProfile = errors.New("invalid world profile")

type WorldProfile struct {
	SchemaVersion     int      `json:"schema_version"`
	Status            string   `json:"status"`
	RestrictionKind   string   `json:"restriction_kind"`
	Providers         []string `json:"providers"`
	ExcludedPending   []string `json:"excluded_pending_day4_final"`
	Motifs            []string `json:"motifs"`
	ForbiddenActions  []string `json:"forbidden_fault_actions"`
	AllowedRedisFault []string `json:"allowed_redis_faults"`
}

// LoadWorldProfile decodes and validates the embedded repository data.
func LoadWorldProfile() (WorldProfile, error) {
	return ParseWorldProfile(worldProfileJSON)
}

func ParseWorldProfile(data []byte) (WorldProfile, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var w WorldProfile
	if err := dec.Decode(&w); err != nil {
		return WorldProfile{}, fmt.Errorf("%w: %v", ErrInvalidWorldProfile, err)
	}
	if err := w.Validate(); err != nil {
		return WorldProfile{}, err
	}

	return w, nil
}

func (w WorldProfile) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrInvalidWorldProfile}, args...)...)
	}

	if w.SchemaVersion != 1 {
		return bad("schema_version %d", w.SchemaVersion)
	}

	lists := map[string][]string{
		"providers":                   w.Providers,
		"excluded_pending_day4_final": w.ExcludedPending,
		"motifs":                      w.Motifs,
		"forbidden_fault_actions":     w.ForbiddenActions,
		"allowed_redis_faults":        w.AllowedRedisFault,
	}
	for name, l := range lists {
		if len(l) == 0 {
			return bad("%s is empty", name)
		}
		seen := map[string]bool{}
		for _, v := range l {
			if v == "" || seen[v] {
				return bad("%s has empty or duplicate entry %q", name, v)
			}
			seen[v] = true
		}
	}

	for _, p := range w.Providers {
		for _, x := range w.ExcludedPending {
			if p == x {
				return bad("provider %q is both included and excluded", p)
			}
		}
	}

	return nil
}

package calibration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// D9-010: the Gate-A attempt registry root is an explicit, sealed input.
//
// There is no compiled-in registry root and no default. The historical Day 7
// root (~/arena-day7-state/factory-v4-gate-a-attempt-registry-v1) is
// protected historical evidence: it is never opened, never written and never
// a fallback. A Day 9 live Gate-A run must carry its registry root in its
// sealed authority or sealed Gate-A run configuration (RegistrySpec), so a
// different root is a different sealed input, never an operator flag.

var (
	// ErrRegistryRootUnset: no registry root was supplied. Gate-A refuses to
	// run rather than default to any directory.
	ErrRegistryRootUnset = errors.New("gatea: Gate-A attempt registry root is unset (no default; it must be a sealed input)")
	// ErrRegistryRootRefused: the supplied root is malformed or resolves into
	// protected historical state.
	ErrRegistryRootRefused = errors.New("gatea: Gate-A attempt registry root refused")
)

// protectedComponents are directory names that mark protected historical
// state wherever they occur in a path (before or after symlink resolution),
// independently of the user's home directory.
var protectedComponents = []string{"arena-day6-state", "arena-day7-state", "arena-day8-state"}

// protectedComponentPrefixes refuse any component starting with them: every
// factory-v4 production-v1 state directory, and the historical Day 7 attempt
// registry name.
var protectedComponentPrefixes = []string{"factory-v4-production-v1", "factory-v4-gate-a-attempt-registry-v1"}

// RootGuard is what a registry root is checked against.
type RootGuard struct {
	// Home is the user's home directory. $Home/arena-day{6,7,8}-state are
	// protected (also after resolving symlinks). Required.
	Home string
	// Protected lists additional protected roots (absolute).
	Protected []string
	// Within, when set, requires the resolved root to lie strictly inside
	// this directory (for example the Day 9 state root).
	Within string
}

// DefaultRootGuard protects the current user's historical state roots.
func DefaultRootGuard() (RootGuard, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(home) {
		return RootGuard{}, fmt.Errorf("%w: cannot determine the home directory to protect: %v", ErrRegistryRootRefused, err)
	}

	return RootGuard{Home: home}, nil
}

func (g RootGuard) protectedRoots() []string {
	out := make([]string, 0, len(protectedComponents)+len(g.Protected))
	for _, c := range protectedComponents {
		out = append(out, filepath.Join(g.Home, c))
	}

	return append(out, g.Protected...)
}

// ResolveRegistryRoot validates root and returns its symlink-resolved form.
// root must be a clean absolute path; it is refused when it (as given or
// resolved) lies inside, equals or contains a protected root, or names a
// protected component. A root that does not exist yet is resolved through
// its deepest existing ancestor.
func ResolveRegistryRoot(root string, g RootGuard) (string, error) {
	refuse := func(format string, a ...any) (string, error) {
		return "", fmt.Errorf("%w: %q: %s", ErrRegistryRootRefused, root, fmt.Sprintf(format, a...))
	}
	if root == "" {
		return "", ErrRegistryRootUnset
	}
	if g.Home == "" || !filepath.IsAbs(g.Home) {
		return refuse("no absolute home directory to protect")
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return refuse("must be a clean absolute path")
	}
	if root == string(filepath.Separator) {
		return refuse("the filesystem root is never a registry root")
	}
	resolved, err := resolveExisting(root)
	if err != nil {
		return refuse("cannot resolve: %v", err)
	}
	for _, p := range []string{root, resolved} {
		for _, c := range strings.Split(p, string(filepath.Separator)) {
			for _, bad := range protectedComponents {
				if c == bad {
					return refuse("path component %q is protected historical state", c)
				}
			}
			for _, bad := range protectedComponentPrefixes {
				if strings.HasPrefix(c, bad) {
					return refuse("path component %q is protected historical state", c)
				}
			}
		}
	}
	for _, prot := range g.protectedRoots() {
		if !filepath.IsAbs(prot) {
			return refuse("protected root %q is not absolute", prot)
		}
		cands := []string{filepath.Clean(prot)}
		if r, err := filepath.EvalSymlinks(prot); err == nil {
			cands = append(cands, r)
		}
		for _, c := range cands {
			for _, p := range []string{root, resolved} {
				if within(p, c) || within(c, p) {
					return refuse("overlaps protected root %s", c)
				}
			}
		}
	}
	if g.Within != "" {
		base, err := resolveExisting(filepath.Clean(g.Within))
		if err != nil || !filepath.IsAbs(g.Within) {
			return refuse("containment root %q unusable: %v", g.Within, err)
		}
		if resolved == base || !within(resolved, base) {
			return refuse("not strictly inside %s", base)
		}
	}

	return resolved, nil
}

// within reports whether p equals or lies under dir.
func within(p, dir string) bool {
	if p == dir {
		return true
	}
	rel, err := filepath.Rel(dir, p)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// resolveExisting evaluates symlinks of the deepest existing ancestor of p
// and re-appends the missing tail (which, not existing, has no symlinks).
func resolveExisting(p string) (string, error) {
	tail := []string{}
	cur := p
	for {
		r, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}

			return r, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// RegistrySpec is the sealed registry input of one Gate-A run. It must come
// from the sealed D9 authority or sealed Gate-A run configuration, never from
// an operator flag.
type RegistrySpec struct {
	// Root is the attempt-registry root (absolute, outside protected state).
	Root string `json:"gate_a_registry_root"`
	// AuthoritySHA256 is the sealed production authority the spec belongs
	// to; it must equal the plan's authority.
	AuthoritySHA256 string `json:"production_authority_sha256"`
	// ExpectHead, when set, is the registry head the caller's own durable
	// ledger last witnessed for this authority/family (external witness).
	// The registry refuses to open unless it replays to exactly that head;
	// a zero Head means "no attempt recorded yet". This is what detects a
	// whole-directory deletion (H02 / O3D B07), which no local file can.
	ExpectHead *Head `json:"expect_head,omitempty"`
}

// OpenRegistryAt is the guarded registry entry point for a sealed spec.
func OpenRegistryAt(spec RegistrySpec, g RootGuard, p Plan, b Build) (*Registry, error) {
	if spec.Root == "" {
		return nil, ErrRegistryRootUnset
	}
	if spec.AuthoritySHA256 == "" || spec.AuthoritySHA256 != p.AuthoritySHA256 {
		return nil, fmt.Errorf("%w: registry spec authority %q is not the plan authority %q", ErrRegistryRootRefused, spec.AuthoritySHA256, p.AuthoritySHA256)
	}
	resolved, err := ResolveRegistryRoot(spec.Root, g)
	if err != nil {
		return nil, err
	}

	return openRegistry(resolved, p, b, spec.ExpectHead)
}

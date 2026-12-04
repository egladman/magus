package filesystem

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ModeRule maps a sandbox.allow mode (ro, rw, rx or rwx; empty is ro) to its grants.
// Anything else is an error, so a typo such as RW cannot grant more or less than meant.
func ModeRule(mode string) (Rule, error) {
	switch mode {
	case "", "ro":
		return Rule{Read: true}, nil
	case "rw":
		return Rule{Read: true, Write: true}, nil
	case "rx":
		return Rule{Read: true, Exec: true}, nil
	case "rwx":
		return Rule{Read: true, Write: true, Exec: true}, nil
	}
	return Rule{}, fmt.Errorf("filesystem: unknown mode %q (want ro, rw, rx or rwx)", mode)
}

// ErrUnsetVariable is wrapped by ExpandUserRule for an unset or empty variable.
var ErrUnsetVariable = errors.New("variable is unset or empty")

// ExpandUserRule resolves a magus.yaml sandbox.allow entry to a Rule granting what
// mode spells (see ModeRule). rawPath may start with ~ and reference $VAR or ${VAR},
// looked up with lookupEnv.
//
// An unset or empty variable is an error, or "$UNSET/" would grant "/". So is a
// relative result, which would resolve against wherever magus happens to run.
func ExpandUserRule(rawPath, mode, home string, lookupEnv func(string) (string, bool)) (Rule, error) {
	rule, err := ModeRule(mode)
	if err != nil {
		return Rule{}, err
	}
	var unset []string
	expanded := os.Expand(rawPath, func(name string) string {
		v, ok := lookupEnv(name)
		if !ok || v == "" {
			unset = append(unset, name)
		}
		return v
	})
	if len(unset) > 0 {
		return Rule{}, fmt.Errorf("filesystem: %q: %s: %w", rawPath, strings.Join(unset, ", "), ErrUnsetVariable)
	}
	if expanded == "~" || strings.HasPrefix(expanded, "~/") {
		if home == "" {
			return Rule{}, fmt.Errorf("filesystem: %q: ~ needs a home directory and none is known", rawPath)
		}
		expanded = filepath.Join(home, expanded[1:])
	}
	if !filepath.IsAbs(expanded) {
		return Rule{}, fmt.Errorf("filesystem: %q: path must be absolute", rawPath)
	}
	rule.Path = ResolveRulePath(expanded)
	return rule, nil
}

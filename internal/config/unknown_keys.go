package config

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// IgnoreUnknownKeysEnv is the variable that skips unknown keys for a process that gets no
// flags, such as a guard hook.
const IgnoreUnknownKeysEnv = "MAGUS_IGNORE_UNKNOWN_KEYS"

// IgnoreUnknownKeysFromEnv reports whether getenv sets [IgnoreUnknownKeysEnv] true. A value
// that does not parse reads as unset, so the load it would have forgiven still refuses.
func IgnoreUnknownKeysFromEnv(getenv func(string) string) bool {
	b, _ := strconv.ParseBool(getenv(IgnoreUnknownKeysEnv))
	return b
}

// SkipUnknownKeys forgives a load whose only error is unknown keys, when skip is set. It
// returns cfg, built from the known keys, and one warning per skipped key. Any other error
// returns unchanged with a zero Config. Loaders stay strict; the choice is made here.
func SkipUnknownKeys(cfg Config, err error, skip bool) (Config, []string, error) {
	if err == nil {
		return cfg, nil, nil
	}
	var unknown *UnknownKeysError
	if !skip || !errors.As(err, &unknown) {
		return Config{}, nil, err
	}
	return cfg, unknown.Warnings(), nil
}

// warned holds every warning [UnwarnedSkips] has returned in this process. Startup and
// each guard rule load the same file, and the person needs each skipped key once.
var warned sync.Map

// UnwarnedSkips returns the warnings no earlier call in this process returned, and records
// them as named. Safe for concurrent use.
func UnwarnedSkips(warnings []string) []string {
	var out []string
	for _, warning := range warnings {
		if _, dup := warned.LoadOrStore(warning, true); !dup {
			out = append(out, warning)
		}
	}
	return out
}

// WarnSkippedKeys writes each warning [UnwarnedSkips] keeps to w as a "magus: warning:"
// line. Safe for concurrent use.
func WarnSkippedKeys(w io.Writer, warnings []string) {
	for _, warning := range UnwarnedSkips(warnings) {
		fmt.Fprintf(w, "magus: warning: %s\n", warning)
	}
}

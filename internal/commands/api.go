package commands

//go:generate go run ../../cmd/magus-utils api -out testdata/api.lock

import (
	_ "embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/clikit/generate"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vouch"
)

// storeFormats are the shared store shapes this build reads.
// Another checkout's binary may have written the rows.
var storeFormats = []types.APIVersion{
	types.APIVersion(job.APIVersion), job.ResultAPIVersion,
	types.EventAPIVersion, types.StoredOutputAPIVersion,
	vouch.APIVersion, jobs.JudgeAPIVersion,
}

// API is the contract testdata/api.lock holds, as sorted lines.
// It joins generate.Lock's command lines, "config <key>" per config key,
// "guard-rule <name>" per compiled guard rule, "store <api_version>" per
// store format and "spell <name>" per shipped spell. configKeys comes from
// config.KnownKeys, which this package does not import.
func API(configKeys []string) ([]string, error) {
	out, err := generate.Lock(Root.Spec.Command)
	if err != nil {
		return nil, fmt.Errorf("list the command tree: %w", err)
	}
	for _, k := range configKeys {
		out = append(out, "config "+k)
	}
	for name := range builtin.Defaults() {
		out = append(out, "guard-rule "+name)
	}
	for _, f := range storeFormats {
		out = append(out, "store "+f.String())
	}
	shipped, err := shippedSpells(spell.Shipped())
	if err != nil {
		return nil, err
	}
	out = append(out, shipped...)
	slices.Sort(out)
	return out, nil
}

// shippedSpells is "spell <name>" per spell tree carries, named by
// its directory. A tree that adds or drops one changes the contract.
func shippedSpells(tree fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if dir, ok := spell.EntryDir(p); ok && !d.IsDir() {
			out = append(out, "spell "+dir)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the shipped spells: %w", err)
	}
	return out, nil
}

//go:embed testdata/api.lock
var lock []byte

// Lock is testdata/api.lock as this binary was built with it.
// It can differ from API: the drift test keeps the two equal, not the build.
func Lock() []byte { return slices.Clone(lock) }

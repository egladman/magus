package spell

import (
	"testing"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/spells"
	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestExplainCharms(t *testing.T) {
	base := []string{"tool", "golangci-lint", "run", "./..."}
	charms := map[string]spells.Charm{
		"rw":    {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--fix"}}},
		"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
	}

	t.Run("one step per active charm, cumulative, sorted", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, []string{"debug", "rw"})
		require.NoError(t, err)
		// Sorted name order: debug before rw.
		assert.Equal(t, []spells.CharmTraceStep{
			{Charm: "debug", Command: []string{"tool", "golangci-lint", "run", "./...", "-v"}},
			{Charm: "rw", Command: []string{"tool", "golangci-lint", "run", "--fix", "./...", "-v"}},
		}, steps)
	})

	t.Run("undeclared or inactive charm contributes no step", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, []string{"rw", "nope"})
		require.NoError(t, err)
		require.Len(t, steps, 1)
		assert.Equal(t, "rw", steps[0].Charm)
	})

	t.Run("no active charms yields no steps", func(t *testing.T) {
		steps, err := ExplainCharms(base, charms, nil)
		require.NoError(t, err)
		assert.Empty(t, steps)
	})

	t.Run("a charm that does not apply is an error naming it", func(t *testing.T) {
		bad := map[string]spells.Charm{"oob": {Ops: []spells.PatchOp{{Op: "add", Path: "/99", Value: "x"}}}}
		_, err := ExplainCharms(base, bad, []string{"oob"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "oob")
	})
}

func TestApplyPatch(t *testing.T) {
	// applies asserts a patch produces the expected argv.
	applies := func(t *testing.T, argv []string, ops []spells.PatchOp, want []string) {
		t.Helper()
		got, err := ApplyPatch(argv, ops)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	// fails asserts a patch is rejected.
	fails := func(t *testing.T, argv []string, ops []spells.PatchOp) {
		t.Helper()
		_, err := ApplyPatch(argv, ops)
		assert.Error(t, err)
	}

	t.Run("no ops", func(t *testing.T) {
		applies(t, []string{"a", "b"}, nil, []string{"a", "b"})
	})
	t.Run("append end", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}, []string{"run", "./...", "-v"})
	})
	t.Run("prepend", func(t *testing.T) {
		applies(t, []string{"build"}, []spells.PatchOp{{Op: "add", Path: "/0", Value: "-x"}}, []string{"-x", "build"})
	})
	t.Run("insert middle", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}}, []string{"run", "--fix", "./..."})
	})
	t.Run("replace element", func(t *testing.T) {
		applies(t, []string{"-l", "."}, []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}, []string{"-w", "."})
	})
	t.Run("remove element", func(t *testing.T) {
		applies(t, []string{"mod", "tidy", "--diff"}, []spells.PatchOp{{Op: "remove", Path: "/2"}}, []string{"mod", "tidy"})
	})
	t.Run("two removes (rust fmt)", func(t *testing.T) {
		applies(t, []string{"fmt", "--", "--check"}, []spells.PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}, []string{"fmt"})
	})
	t.Run("compose: insert then append", func(t *testing.T) {
		applies(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}, {Op: "add", Path: "/-", Value: "-v"}}, []string{"run", "--fix", "./...", "-v"})
	})
	t.Run("move", func(t *testing.T) {
		applies(t, []string{"a", "b", "c"}, []spells.PatchOp{{Op: "move", Path: "/0", From: "/2"}}, []string{"c", "a", "b"})
	})
	t.Run("copy", func(t *testing.T) {
		applies(t, []string{"a", "b"}, []spells.PatchOp{{Op: "copy", Path: "/-", From: "/0"}}, []string{"a", "b", "a"})
	})
	t.Run("test pass", func(t *testing.T) {
		applies(t, []string{"go", "test"}, []spells.PatchOp{{Op: "test", Path: "/0", Value: "go"}}, []string{"go", "test"})
	})
	t.Run("test fail", func(t *testing.T) {
		fails(t, []string{"go", "test"}, []spells.PatchOp{{Op: "test", Path: "/0", Value: "rustc"}})
	})
	t.Run("index out of range", func(t *testing.T) {
		fails(t, []string{"a"}, []spells.PatchOp{{Op: "remove", Path: "/3"}})
	})
	t.Run("replace past end", func(t *testing.T) {
		fails(t, []string{"a"}, []spells.PatchOp{{Op: "replace", Path: "/1", Value: "x"}})
	})
	t.Run("add past end", func(t *testing.T) {
		fails(t, []string{"a"}, []spells.PatchOp{{Op: "add", Path: "/5", Value: "x"}})
	})
	t.Run("dash on remove invalid", func(t *testing.T) {
		fails(t, []string{"a"}, []spells.PatchOp{{Op: "remove", Path: "/-"}})
	})
	t.Run("leading zero invalid", func(t *testing.T) {
		fails(t, []string{"a", "b"}, []spells.PatchOp{{Op: "remove", Path: "/01"}})
	})

	// Input must never be mutated.
	base := []string{"a", "b"}
	_, err := ApplyPatch(base, []spells.PatchOp{{Op: "add", Path: "/-", Value: "c"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, base, "base mutated")
}

// TestApplyPatchConformance proves our flat-array applier agrees with the
// canonical RFC 6902 implementation (evanphx/json-patch) on the argv subset we
// use, so "follow the RFC" is verified, not just asserted.
func TestApplyPatchConformance(t *testing.T) {
	// agrees asserts our flat-array applier matches the reference impl.
	agrees := func(t *testing.T, argv []string, ops []spells.PatchOp) {
		t.Helper()
		got, err := ApplyPatch(argv, ops)
		require.NoError(t, err)
		ref, err := applyWithEvanphx(argv, ops)
		require.NoError(t, err)
		assert.Equal(t, ref, got)
	}

	agrees(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}})
	agrees(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}})
	agrees(t, []string{"-l", "."}, []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}})
	agrees(t, []string{"mod", "tidy", "--diff"}, []spells.PatchOp{{Op: "remove", Path: "/2"}})
	agrees(t, []string{"fmt", "--", "--check"}, []spells.PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}})
	agrees(t, []string{"a", "b", "c"}, []spells.PatchOp{{Op: "move", Path: "/0", From: "/2"}})
	agrees(t, []string{"a", "b"}, []spells.PatchOp{{Op: "copy", Path: "/-", From: "/0"}})
	agrees(t, []string{"run", "./..."}, []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}, {Op: "add", Path: "/-", Value: "-v"}})
}

// applyWithEvanphx runs ops over argv via the reference RFC 6902 library by
// marshalling argv to a JSON array document and the ops to a JSON Patch.
func applyWithEvanphx(argv []string, ops []spells.PatchOp) ([]string, error) {
	doc, err := codecjson.Marshal(argv)
	if err != nil {
		return nil, err
	}
	patchJSON, err := codecjson.Marshal(ops)
	if err != nil {
		return nil, err
	}
	patch, err := jsonpatch.DecodePatch(patchJSON)
	if err != nil {
		return nil, err
	}
	out, err := patch.Apply(doc)
	if err != nil {
		return nil, err
	}
	var res []string
	if err := codecjson.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// goldenBuiltins is the original hand-maintained built-in table, frozen here as
// a golden, keyed by runtime spell name (e.g. "go", not source dir "golang"). The
// built-in registry is produced by compiling each spells/<dir>/spell.buzz to bytecode
// and running it (see loadBuiltins); TestBuiltinsMatchGolden asserts that pipeline
// reproduces these exact values, so an accidental change in a built-in's .buzz — or in
// the Buzz toolchain — is caught. Update this table in lockstep with an intentional
// built-in change.
// Failure-advice tables, mirroring the shared lists the built-in .buzz sources declare.
// Named here for the same reason they are named there: the list is shared by several ops,
// so a golden that inlined it per op would drift one entry at a time.
var (
	goldenGoModHints = []spells.Hint{
		{Contains: "missing go.sum entry", Advise: "go.sum is out of date with go.mod; run the covering target with the update charm (`magus run <target>:update`; `magus describe targets` lists them) or `go mod tidy`, and commit the result"},
		{Contains: "updates to go.mod needed", Advise: "go.mod does not cover the imports in the tree; run the covering target with the update charm (`magus run <target>:update`; `magus describe targets` lists them) or `go mod tidy`, and commit the result"},
	}
	// goldenGoPlatformEnv mirrors GO_PLATFORM_ENV in spells/golang/spell.buzz: the ops
	// whose result depends on the target platform (build, vet, test, golangci-lint's
	// go compile) key on it.
	goldenGoPlatformEnv = []string{"GOOS", "GOARCH", "GOARM", "GOAMD64", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED"}

	goldenDevServerCommand = spells.Command{Bin: "pnpm", Args: []string{"exec"},
		NeedsArgs: `dev-server runs the command you name; pass it as args: typescript["dev-server"](ctx, {"args": ["vite"]})`}

	goldenBiomeEdits = []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts,json,jsonc,css,graphql}", "!**/node_modules/**"}

	goldenPackageManagerHints = []spells.Hint{
		{Contains: "ERR_PNPM_OUTDATED_LOCKFILE", Advise: "pnpm-lock.yaml disagrees with package.json - usually a merge that changed one of them; run `pnpm install` and commit the lockfile"},
		{Contains: "ERR_PNPM_NO_SCRIPT", Advise: "package.json declares no such script; check the name, or the target may be pointed at the wrong project"},
		{Contains: "can only install packages when your package.json and package-lock.json", Advise: "package-lock.json disagrees with package.json - usually a merge that changed one of them; run `npm install` and commit the lockfile"},
		{Contains: "Missing script:", Advise: "package.json declares no such script; check the name, or the target may be pointed at the wrong project"},
		{Contains: "Your lockfile needs to be updated", Advise: "yarn.lock disagrees with package.json; run `yarn install` and commit the lockfile"},
		{Contains: "The lockfile would have been modified by this install", Advise: "yarn.lock disagrees with package.json; run `yarn install` and commit the lockfile"},
		{Contains: "lockfile had changes, but lockfile is frozen", Advise: "the bun lockfile disagrees with package.json; run `bun install` and commit the lockfile"},
		{Contains: "Cannot find module", Advise: "a dependency is missing from node_modules, usually a stale install; run your package manager's install"},
		{Contains: "command not found", Advise: "the tool is not in node_modules/.bin, usually a stale or missing install; run your package manager's install"},
	}
	goldenBuildxHints = []spells.Hint{
		{Contains: "denied: requested access to the resource is denied", Advise: "the registry accepted you but not this repository; check the image name and that the token may push to it"},
		{Contains: "authentication required", Advise: "not authenticated to the registry; run `docker login <registry>` and re-run (everything before the push replays from cache)"},
		{Contains: "unauthorized", Advise: "the registry rejected these credentials; run `docker login <registry>` and re-run, or check the token's scopes (a push needs write)"},
		{Contains: "Cannot connect to the Docker daemon", Advise: "the docker daemon is not running; start Docker Desktop or `systemctl start docker`"},
		{Contains: "Cannot connect to Podman", Advise: "the podman service is not running; `podman machine start` on macOS or Windows, or start the podman.socket unit on Linux"},
		{Contains: "authenticating creds for", Advise: "podman could not authenticate to the registry; run `podman login <registry>` and re-run"},
	}
	goldenRustupHints = []spells.Hint{
		{Contains: "no such command", Advise: "cargo subcommands like clippy and rustfmt are rustup components; install with `rustup component add clippy` (or rustfmt)"},
	}
	goldenPodmanHints = []spells.Hint{
		{Contains: "denied: requested access to the resource is denied", Advise: "the registry accepted you but not this repository; check the image name and that the token may push to it"},
		{Contains: "authenticating creds for", Advise: "podman could not authenticate to the registry; run `podman login <registry>` and re-run"},
		{Contains: "authentication required", Advise: "not authenticated to the registry; run `podman login <registry>` and re-run (everything before the push replays from cache)"},
		{Contains: "unauthorized", Advise: "the registry rejected these credentials; run `podman login <registry>` and re-run, or check the token's scopes (a push needs write)"},
		{Contains: "Cannot connect to Podman", Advise: "the podman service is not running; `podman machine start` on macOS or Windows, or start the podman.socket unit on Linux"},
		{Contains: "short-name resolution enforced but cannot prompt", Advise: "podman refuses ambiguous short names in non-interactive use; write the fully qualified image (docker.io/library/alpine, not alpine)"},
	}
)

var goldenBuiltins = map[string]spells.Descriptor{
	"bash": {
		Name:               "bash",
		Needs:              []string{"**/*.sh", "**/*.bash", ".shellcheckrc"},
		Language:           "shell",
		LanguageExtensions: []string{".sh", ".bash"},
		IgnoreDirs:         []string{"node_modules", "worktrees"},
		Ops: map[string]spells.Op{
			"shellcheck": {Command: spells.Command{Bin: "shellcheck", Sources: []string{"**/*.sh", "**/*.bash"}}},
			// The in-process shell indexer runs no command, so its synthesized op carries none.
			"shell-index": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Capture: true, Quiet: true}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatShellScript, Op: "shell-index"},
	},
	"buf": {
		Name:               "buf",
		Needs:              []string{"**/*.proto", "buf.yaml", "buf.gen.yaml", "buf.work.yaml", "buf.lock"},
		Language:           "protobuf",
		LanguageExtensions: []string{".proto"},
		Syntax: &spells.Syntax{Comments: &spells.CommentSyntax{
			LineComments:  []string{"//"},
			BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
			Quotes:        []spells.Quote{{Open: `"`, Close: `"`}, {Open: "'", Close: "'"}},
		}},
		Tools: map[string]spells.Tool{"buf": {Probe: spells.Command{Bin: "buf", Args: []string{"--version"}}}},
		Ops: map[string]spells.Op{
			"buf-build":    {Command: spells.Command{Bin: "buf", Args: []string{"build"}, SlotsEnv: []string{"GOMAXPROCS"}}},
			"buf-generate": {Command: spells.Command{Bin: "buf", Args: []string{"generate"}, SlotsEnv: []string{"GOMAXPROCS"}}},
			"buf-lint": {Command: spells.Command{Bin: "buf", Args: []string{"lint"}, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "--error-format=github-actions"}}},
			}}},
			"buf-format": {Command: spells.Command{Bin: "buf", Args: []string{"format", "--exit-code"}, Edits: []string{"**/*.proto"}, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/1", Value: "-w"}}},
			}}},
			"buf-breaking": {Command: spells.Command{Bin: "buf", Args: []string{"breaking"}, Capture: true, SlotsEnv: []string{"GOMAXPROCS"}}},
		},
	},
	"buzz": {
		Name:               "buzz",
		Needs:              []string{"**/*.buzz"},
		Language:           "buzz",
		LanguageExtensions: []string{".buzz"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`", IgnoreEscape: true},
					{Open: `"`, Close: `"`},
				},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: spells.StubBodyBrace,
				Body: "{\n    std\\panic(\"unimplemented: {{&Name}} lands in {{&Branch}}\");\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "??", "->", "!>", "=>", "...", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "while", "for", "foreach", "and", "or", "catch"},
				Operators: []string{"??", "->"},
			},
		},
		// The indexer sits beside a project's Go index under its own scip-buzz.
		Ops: map[string]spells.Op{
			"scip-buzz": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Capture: true, Quiet: true}},
			"magus-buzz-test": {Command: spells.Command{Bin: "$MAGUS", Args: []string{"buzz", "-t", "--embedded"},
				TestScope: []string{"{file}", "{dir}/{stem}_test.buzz"}}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatBuzzModule, Op: "scip-buzz"},
		Coverage:      &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage/buzz/lcov.info"},
	},
	"cosign": {
		Name:  "cosign",
		Tools: map[string]spells.Tool{"cosign": {Probe: spells.Command{Bin: "cosign", Args: []string{"version"}}}},
		Ops: map[string]spells.Op{
			"cosign-sign":   {Command: spells.Command{Bin: "cosign", Args: []string{"sign", "--yes"}, External: spells.ExternalMutates}},
			"cosign-verify": {Command: spells.Command{Bin: "cosign", Args: []string{"verify"}, External: spells.ExternalReads}},
			"cosign-attest": {Command: spells.Command{Bin: "cosign", Args: []string{"attest", "--yes"}, External: spells.ExternalMutates}},
		},
	},
	"docker": {
		Name:  "docker",
		Needs: []string{"Dockerfile", ".dockerignore", "**/*"},
		Tools: map[string]spells.Tool{
			// `docker --version` is client-only; `docker info` detects a stopped daemon.
			"docker": {
				Probe: spells.Command{Bin: "docker", Args: []string{"--version"}},
				Key:   spells.VersionKey{UpTo: spells.VersionPatch},
				Ready: spells.Command{Bin: "docker", Args: []string{"info"}},
			},
			// hadolint is a second binary the spell drives, pinned by no manifest, so it
			// needs its own probe: upgrading it changes lint verdicts with nothing in any
			// cache key to notice. It gets no readiness probe: a lint talks to no daemon.
			"hadolint": {
				Probe: spells.Command{Bin: "hadolint", Args: []string{"--version"}},
			},
			// Both probes, because a release and a vulnerability database move on
			// different clocks: the version keys which build of the scanner ran, the
			// observation keys which database it read.
			"trivy": {
				Probe:   spells.Command{Bin: "trivy", Args: []string{"version"}},
				Key:     spells.VersionKey{UpTo: spells.VersionPatch},
				Observe: spells.Command{Bin: "trivy", Args: []string{"version", "--format", "json"}},
			},
		},
		Ops: map[string]spells.Op{
			"docker-build": {Command: spells.Command{Bin: "docker", Args: []string{"build"}}},
			"trivy-image": {Command: spells.Command{Bin: "trivy", Args: []string{"image", "--skip-db-update"}, External: spells.ExternalReads, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"update": {Ops: []spells.PatchOp{{Op: "remove", Path: "/1"}}},
			}}},
			"docker-run":         {Command: spells.Command{Bin: "docker", Args: []string{"run", "--rm"}}},
			"docker-buildx":      {Command: spells.Command{Bin: "docker", Args: []string{"buildx", "build"}, Hints: goldenBuildxHints}},
			"docker-build-check": {Command: spells.Command{Bin: "docker", Args: []string{"build", "--check"}}},
			"docker-load":        {Command: spells.Command{Bin: "docker", Args: []string{"load"}}},
			"hadolint":           {Command: spells.Command{Bin: "hadolint", Args: []string{"-f", "gnu", "Dockerfile"}}},
		},
	},
	"go": {
		Name:        "go",
		Needs:       []string{"**/*.go", "**/*.txtar", "**/*.s", "**/*.S", "**/*.c", "**/*.h", "go.mod", "go.sum", "go.work", "go.work.sum"},
		SuppliedEnv: map[string]spells.Command{"GOROOT": {Bin: "go", Args: []string{"env", "GOROOT"}}},
		Tools: map[string]spells.Tool{
			"go": {Probe: spells.Command{Bin: "go", Args: []string{"version"}}, Key: spells.VersionKey{UpTo: spells.VersionPatch},
				Supported: spells.VersionBounds{Min: "1.26"}, Lifecycle: "go"},
			// Observe only, no Probe: a version probe keys every target in the project,
			// so the database date `-version` prints, or a linter upgrade, reached targets
			// that never run the tool. See spells/golang/spell.buzz.
			"golangci-lint": {Observe: spells.Command{Bin: "golangci-lint", Args: []string{"version", "--debug"}}},
			"govulncheck":   {Observe: spells.Command{Bin: "govulncheck", Args: []string{"-version"}}},
		},
		Language:           "go",
		LanguageExtensions: []string{".go"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`", IgnoreEscape: true},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"go:", "nolint", "export", "line ", "+build", "sys", "extern"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n\tpanic(\"unimplemented: {{&Name}} lands in {{&Branch}}\")\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "&&", "||", "++", "--", "<-", ":=", "...", "<<", ">>", "&^", "+=", "-=", "*=", "/=", "%="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "for", "case"},
				Operators: []string{"&&", "||"},
			},
		},
		IgnoreDirs: []string{"vendor"},
		Manifests:  goldenGoManifests,
		Ops: map[string]spells.Op{
			"go-mod-download": installOp("go", goldenGoInstallManifests, goldenGoInstall),
			"go-build":        {Command: spells.Command{Bin: "go", Args: []string{"build", "-trimpath", "-p=$MAGUS_SLOTS"}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}}},
			"go-clean":        {Command: spells.Command{Bin: "go", Args: []string{"clean"}, TrailingArgs: []string{"./..."}}},
			"go-generate":     {Command: spells.Command{Bin: "go", Args: []string{"generate", "./..."}}},
			"go-mod-edit": {Command: spells.Command{Bin: "go", Args: []string{"mod", "edit", "-print"}, Capture: true, Edits: []string{"go.mod"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}}},
			}}},
			"go-mod-json": {Command: spells.Command{Bin: "go", Args: []string{"mod", "edit", "-json"}, Capture: true, Quiet: true}},
			"go-run":      {Command: spells.Command{Bin: "go", Args: []string{"run"}, Hints: goldenGoModHints}},
			"go-fmt": {Command: spells.Command{Bin: "gofmt", Args: []string{"-d"}, Sources: []string{"**/*.go", "!**/.*/**"}, Edits: []string{"**/*.go", "!**/.*/**"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*.go", "!**/.*/**"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}},
				}}},
			// Runs from PATH, not `go tool`: the module tool block never carried it, so
			// `go tool golangci-lint` reported "no such tool" and the op could not run.
			// Dropping the two-element prefix moves rw's insertion point from /3 to /1.
			"golangci-lint": {Command: spells.Command{Bin: "golangci-lint", Args: []string{"run", "--concurrency=$MAGUS_SLOTS", "./..."}, EnvKeys: []string{"GOOS", "GOARCH", "GOARM", "GOAMD64", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED", "GOTOOLCHAIN"}, Edits: []string{"**/*.go"}, Charms: map[string]spells.Charm{
				"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"rw":    {Ops: []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}}},
			}}},
			"go-fuzz": {Command: spells.Command{Bin: "go", Args: []string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-run", "^$"}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}, External: spells.ExternalReads}},
			"go-test": {Command: spells.Command{TestSelection: "go", TestScope: []string{"./{dir}"}, Bin: "go", Args: []string{"test", "-trimpath", "-p=$MAGUS_SLOTS"}, DefaultArgs: []string{"./..."}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}, Joins: map[string]string{"-tags": ","}, Charms: map[string]spells.Charm{
				"debug":       {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"integration": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "integration"}}},
				"e2e":         {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "e2e"}}},
				"cd": {Ops: []spells.PatchOp{
					{Op: "add", Path: "/-", Value: "-covermode=atomic"},
					{Op: "add", Path: "/-", Value: "-coverprofile=coverage.out"},
				}},
			}}},
			// tidy checks by default (--diff exits non-zero if go.mod/go.sum need
			// changes — safe for CI gating); update applies the changes. update rather
			// than rw because tidy re-resolves against the proxy.
			"go-mod-tidy": {Command: spells.Command{Bin: "go", Args: []string{"mod", "tidy", "--diff"}, Edits: []string{"go.mod", "go.sum"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*", "!**/*"}, Charms: map[string]spells.Charm{
					"update": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}}},
				}}},
			"go-vet": {Command: spells.Command{Bin: "go", Args: []string{"vet", "-trimpath", "-p=$MAGUS_SLOTS"}, TrailingArgs: []string{"./..."}, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"},
				PathScope:      []string{"./{dir}"},
				PathScopeFiles: []string{"**/*.go", "!**/testdata/**", "!**/vendor/**", "!**/_*/**", "!**/.*/**", "!**/_*", "!**/.*"}}},
			"govulncheck": {Command: spells.Command{Bin: "govulncheck", DefaultArgs: []string{"./..."}, Capture: true, External: spells.ExternalReads}},
			// Synthesized from mgs_getSymbolIndexer, not authored in mgs_listTargets, which
			// is why it carries a kind no spell can write.
			"scip": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Bin: "go", Args: []string{"./..."}, Capture: true, Quiet: true}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatGoPackages,
			Command: spells.Command{Bin: "go", Args: []string{"./..."}}, Uses: []string{"go"},
			Envs: []map[string]string{{"GOOS": "linux"}, {"GOOS": "darwin"}, {"GOOS": "windows"}, {"GOOS": "js", "GOARCH": "wasm"}}},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatGoProfile, Profile: ".magus/coverage.out"},
	},
	"json": {
		Name:               "json",
		Language:           "json",
		LanguageExtensions: []string{".json"},
	},
	"latex": {
		Name: "latex",
		Needs: []string{"**/*.tex", "**/*.sty", "**/*.cls", "**/*.bib", "**/Tectonic.toml", ".chktexrc",
			"latexindent.yaml", ".latexindent.yaml", "localSettings.yaml", ".localSettings.yaml"},
		Provides:           []string{"build/**"},
		IgnoreDirs:         []string{"build", "node_modules", "worktrees"},
		Language:           "latex",
		LanguageExtensions: []string{".tex", ".sty", ".cls"},
		Syntax:             &spells.Syntax{Comments: &spells.CommentSyntax{LineComments: []string{"%"}}},
		Tools: map[string]spells.Tool{
			"tectonic":    {Probe: spells.Command{Bin: "tectonic", Args: []string{"--version"}}},
			"chktex":      {Probe: spells.Command{Bin: "chktex", Args: []string{"--version"}}},
			"latexindent": {Probe: spells.Command{Bin: "latexindent", Args: []string{"--version"}}},
		},
		Ops: map[string]spells.Op{
			"tectonic": {Command: spells.Command{Bin: "tectonic", Args: []string{"-X", "build"}}},
			"chktex":   {Command: spells.Command{Bin: "chktex", Args: []string{"-q"}, Sources: []string{"**/*.tex"}}},
			"latexindent": {Command: spells.Command{Bin: "latexindent", Args: []string{"-k", "-s", "-g=/dev/null", "-c=build/latexindent"},
				Sources: []string{"**/*.tex", "**/*.sty", "**/*.cls"}, SourcesEach: true, Edits: []string{"**/*.tex", "**/*.sty", "**/*.cls"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-wd"}}},
				}}},
		},
	},
	"markdown": {
		Name:               "markdown",
		Language:           "markdown",
		LanguageExtensions: []string{".md", ".markdown"},
		Syntax:             &spells.Syntax{Comments: &spells.CommentSyntax{BlockComments: []spells.CommentBlock{{Open: "<!--", Close: "-->"}}}},
		Needs:              []string{"**/*.md", "**/*.MD", "**/*.markdown", ".markdownlint.json", ".markdownlint.yaml", "dprint.json"},
		Ops: map[string]spells.Op{
			"dprint": {Command: spells.Command{Bin: "dprint", Args: []string{"check", "--config-discovery=ignore-descendants"}, SlotsEnv: []string{"DPRINT_MAX_THREADS"}, Edits: []string{"**/*.md", "**/*.MD", "**/*.markdown", "**/*.mdx"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*", "!**/*"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "fmt"}}},
				}}},
			"markdownlint": {Command: spells.Command{Bin: "markdownlint", Args: []string{"**/*.md", "**/*.mdx"}}},
			// "fix", not "rw": this op takes no paths, so under the workspace default
			// charm every caller rewrote its whole tree. See the spell source.
			"typos": {Command: spells.Command{Bin: "typos", Args: []string{"--format", "brief", "--threads", "$MAGUS_SLOTS"}, Edits: []string{"**/*"}, Charms: map[string]spells.Charm{
				"fix": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-w"}}},
			}}},
		},
	},
	"podman": {
		Name:  "podman",
		Needs: []string{"Containerfile", "Dockerfile", ".containerignore", ".dockerignore", "**/*"},
		Tools: map[string]spells.Tool{
			// Daemonless on Linux but VM-backed on macOS/Windows, so --version answers
			// whether the CLI exists and `info` whether it can do anything.
			"podman": {
				Probe: spells.Command{Bin: "podman", Args: []string{"--version"}},
				Key:   spells.VersionKey{UpTo: spells.VersionPatch},
				Ready: spells.Command{Bin: "podman", Args: []string{"info"}},
			},
		},
		Ops: map[string]spells.Op{
			"podman-build":    {Command: spells.Command{Bin: "podman", Args: []string{"build"}, Hints: goldenPodmanHints}},
			"podman-push":     {Command: spells.Command{Bin: "podman", Args: []string{"push"}, External: spells.ExternalMutates, Hints: goldenPodmanHints}},
			"podman-manifest": {Command: spells.Command{Bin: "podman", Args: []string{"manifest"}, Hints: goldenPodmanHints}},
			"podman-run":      {Command: spells.Command{Bin: "podman", Args: []string{"run", "--rm"}, Capture: true, Hints: goldenPodmanHints}},
			"machine": {Kind: "service", Command: spells.Command{Bin: "podman", Args: []string{"machine", "start"}}, Service: &spells.Service{
				Start:     spells.Command{Bin: "podman", Args: []string{"machine", "start"}},
				Readiness: spells.Command{Bin: "podman", Args: []string{"info"}},
				Stop:      spells.Command{Bin: "podman", Args: []string{"machine", "stop"}},
				Idle:      "30m",
			}},
		},
	},
	"python": {
		Name:  "python",
		Needs: []string{"**/*.py", "pyproject.toml", "requirements.txt", "requirements-*.txt", "Pipfile", "Pipfile.lock", "setup.py", "setup.cfg", "uv.lock", "poetry.lock"},
		Tools: map[string]spells.Tool{
			"python3":     {Probe: spells.Command{Bin: "python3", Args: []string{"--version"}}, Lifecycle: "python"},
			"scip-python": {Observe: spells.Command{Bin: "scip-python", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenScipPython},
		Language:           "python",
		LanguageExtensions: []string{".py"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments: []string{"#"},
				Quotes: []spells.Quote{
					{Open: `"""`, Close: `"""`},
					{Open: "'''", Close: "'''"},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"type:", "noqa"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "indent",
				Body: "raise NotImplementedError(\"{{&Name}} lands in {{&Branch}}\")",
			},
			Operators: []string{"==", "!=", "<=", ">=", "**", "//", "->", ":=", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords: []string{"if", "elif", "for", "while", "except", "and", "or", "case"},
			},
		},
		IgnoreDirs: []string{"__pycache__"},
		Manifests:  goldenPythonManifests,
		Ops: map[string]spells.Op{
			"uv-sync":  installOp("python", goldenPythonInstallManifests, goldenUVSync),
			"uv-build": {Command: spells.Command{Bin: "uv", Args: []string{"build"}}},
			"uv-clean": {Command: spells.Command{Bin: "uv", Args: []string{"clean"}}},
			"pytest": {Command: spells.Command{Bin: "uv", Args: []string{"run", "pytest", "-m", "not integration", "-m", "not e2e"},
				Joins: map[string]string{"-m": " and "}, Groups: []string{"-m"}, Charms: map[string]spells.Charm{
					"debug":       {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
					"integration": {Ops: []spells.PatchOp{{Op: "remove", Path: "/3"}, {Op: "remove", Path: "/2"}}},
					"e2e":         {Ops: []spells.PatchOp{{Op: "remove", Path: "/5"}, {Op: "remove", Path: "/4"}}},
				}}},
			"ruff-check": {Command: spells.Command{Bin: "uv", Args: []string{"run", "ruff", "check", "."}, Edits: []string{"**/*.py", "**/*.pyi"}, SlotsEnv: []string{"RAYON_NUM_THREADS"}, Charms: map[string]spells.Charm{
				"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"rw":    {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--fix"}}},
				"gha":   {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--output-format=github"}}},
			}}},
			"ruff-format": {Command: spells.Command{Bin: "uv", Args: []string{"run", "ruff", "format", "--check", "."}, Edits: []string{"**/*.py", "**/*.pyi"}, SlotsEnv: []string{"RAYON_NUM_THREADS"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/3"}}},
			}}},
			"scip": {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenScipPython)},
		},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage.lcov"},
		ScriptRunners: []spells.Command{
			{Bin: "poe"},
			{Bin: "hatch", Args: []string{"run"}},
			{Bin: "pdm", Args: []string{"run"}},
			{Bin: "pipenv", Args: []string{"run"}},
		},
	},
	"rust": {
		Name:  "rust",
		Needs: []string{"**/*.rs", "Cargo.toml", "Cargo.lock"},
		Tools: map[string]spells.Tool{
			"rustc":         {Probe: spells.Command{Bin: "rustc", Args: []string{"--version"}}, Key: spells.VersionKey{UpTo: spells.VersionPatch}, Lifecycle: "rust"},
			"rust-analyzer": {Observe: spells.Command{Bin: "rust-analyzer", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenRustAnalyzer},
		Coverage:           &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "lcov.info"},
		Language:           "rust",
		LanguageExtensions: []string{".rs"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Nested:        true,
				Quotes: []spells.Quote{
					{Open: `r#"`, Close: `"#`, IgnoreEscape: true},
					{Open: `r"`, Close: `"`, IgnoreEscape: true},
					{Open: `"`, Close: `"`},
				},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n    todo!(\"{{&Name}} lands in {{&Branch}}\")\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "&&", "||", "=>", "->", "::", "..", "..=", "+=", "-=", "<<=", ">>="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "while", "for"},
				Operators: []string{"&&", "||", "=>"},
			},
		},
		IgnoreDirs: []string{"target"},
		Manifests:  goldenRustManifests,
		Ops: map[string]spells.Op{
			"cargo-fetch":  installOp("rust", goldenRustManifests, goldenCargoFetch),
			"cargo-build":  {Command: spells.Command{Bin: "cargo", Args: []string{"build", "--release", "--jobs", "$MAGUS_SLOTS"}}},
			"cargo-clean":  {Command: spells.Command{Bin: "cargo", Args: []string{"clean"}}},
			"cargo-clippy": {Command: spells.Command{Bin: "cargo", Args: []string{"clippy", "--jobs", "$MAGUS_SLOTS", "--", "-D", "warnings"}, Hints: goldenRustupHints}},
			"cargo-fmt": {Command: spells.Command{Bin: "cargo", Args: []string{"fmt", "--", "--check"}, Edits: []string{"**/*.rs"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}},
			}}},
			"cargo-test": {Command: spells.Command{Bin: "cargo", Args: []string{"test", "--jobs", "$MAGUS_SLOTS", "--", "--test-threads", "$MAGUS_SLOTS"}}},
			"scip":       {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenRustAnalyzer)},
		},
	},
	"toml": {
		Name:               "toml",
		Language:           "toml",
		LanguageExtensions: []string{".toml"},
	},
	"yaml": {
		Name:               "yaml",
		Language:           "yaml",
		LanguageExtensions: []string{".yaml", ".yml"},
	},
	"typescript": {
		Name:  "typescript",
		Needs: []string{"**/*.ts", "**/*.tsx", "**/*.mts", "**/*.cts", "**/*.js", "**/*.jsx", "**/*.mjs", "**/*.cjs", "**/*.json", "tsconfig*.json", "package.json", ".npmrc", "pnpm-workspace.yaml", "pnpm-lock.yaml", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb"},
		// No Provides: tsc's output location is the project's tsconfig outDir, which the spell
		// cannot read, so it claims nothing rather than guessing "dist/**" (see MGS1018).
		Opaque: true,
		Tools: map[string]spells.Tool{
			"node": {Probe: spells.Command{Bin: "node", Args: []string{"--version"}}, Lifecycle: "nodejs"},
			"pnpm": {Probe: spells.Command{Bin: "pnpm", Args: []string{"--version"}},
				Key: spells.VersionKey{UpTo: spells.VersionPatch}},
			"tsc": {Probe: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--version"}},
				Key: spells.VersionKey{UpTo: spells.VersionPatch}},
			"scip-typescript": {Observe: spells.Command{Bin: "scip-typescript", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenScipTypescript},
		Language:           "typescript",
		LanguageExtensions: []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`"},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"@ts-", "eslint-", "<reference"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n\tthrow new Error(\"unimplemented: {{&Name}} lands in {{&Branch}}\");\n}",
			},
			Operators: []string{"===", "!==", "==", "!=", "<=", ">=", "&&", "||", "??", "??=", "?.", "=>", "++", "--", "**", "...", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "for", "while", "case", "catch"},
				Operators: []string{"&&", "||", "??", "??=", "?"},
			},
		},
		IgnoreDirs: []string{"node_modules", ".testcache", ".turbo", ".pnpm-store"},
		Manifests:  goldenTypescriptManifests,
		Ops: map[string]spells.Op{
			"pnpm-install": installOp("typescript", goldenPnpmInstallManifests, goldenPnpmInstall),
			"npm-ci":       installOp("typescript", goldenNpmCiManifests, goldenNpmInstall),
			"biome-check": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "biome", "check", "."}, Hints: goldenPackageManagerHints, Edits: goldenBiomeEdits, Charms: map[string]spells.Charm{
				"rw":  {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--reporter=github"}}},
			}}},
			"biome-format": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "biome", "format", "."}, Hints: goldenPackageManagerHints, Edits: goldenBiomeEdits, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
			}}},
			"eslint": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "eslint", "."}, Hints: goldenPackageManagerHints, Edits: []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts}", "!**/node_modules/**"}, Charms: map[string]spells.Charm{
				"rw":  {Ops: []spells.PatchOp{{Op: "add", Path: "/2", Value: "--fix"}}},
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/2", Value: "--format=unix"}}},
			}}},
			"prettier": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "prettier", "--check", "."}, Hints: goldenPackageManagerHints, Edits: []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts,json,jsonc,json5,css,scss,less,html,vue,graphql,md,mdx,yaml,yml}", "!**/node_modules/**"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/2", Value: "--write"}}},
			}}},
			"tsc":       {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc"}, Hints: goldenPackageManagerHints}},
			"tsc-build": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--build"}}},
			"tsc-clean": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--build", "--clean"}}},
			"vitest": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "vitest", "run", "--maxWorkers=$MAGUS_SLOTS"}, Charms: map[string]spells.Charm{
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "--reporter=github-actions"}}},
			}}},
			"esbuild": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "esbuild"}, Hints: goldenPackageManagerHints, SlotsEnv: []string{"GOMAXPROCS"}}},
			"node-test": {Command: spells.Command{Bin: "node",
				Args: []string{"--test-concurrency=$MAGUS_SLOTS", "--enable-source-maps", "--experimental-test-coverage",
					"--test-reporter=spec", "--test-reporter-destination=stdout",
					"--test-reporter=lcov", "--test"},
				DefaultArgs: []string{"--test-reporter-destination=coverage.lcov"},
				Hints:       goldenPackageManagerHints},
				ModeArgs: []string{"--test"}},
			"dev-server": {Kind: "service", Command: goldenDevServerCommand, Service: &spells.Service{
				Command: goldenDevServerCommand,
			}},
			"scip": {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenScipTypescript)},
		},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage.lcov"},
		ScriptRunners: []spells.Command{
			{Bin: "npm", Args: []string{"run"}}, {Bin: "npm", Args: []string{"run-script"}},
			{Bin: "npm", Args: []string{"test"}}, {Bin: "npm", Args: []string{"t"}},
			{Bin: "npm", Args: []string{"start"}},
			{Bin: "pnpm", Args: []string{"run"}}, {Bin: "pnpm", Args: []string{"test"}},
			{Bin: "pnpm", Args: []string{"start"}},
			{Bin: "yarn", Args: []string{"run"}}, {Bin: "yarn", Args: []string{"test"}},
			{Bin: "yarn", Args: []string{"start"}},
			{Bin: "bun", Args: []string{"run"}},
		},
	},
}

// The opt-in external SCIP indexers, each as its spell declares it and as the op magus
// synthesizes from it.
var (
	goldenScipPython     = spells.Command{Bin: "scip-python", Args: []string{"index", ".", "--output", "$MAGUS_SYMBOL_INDEX"}}
	goldenRustAnalyzer   = spells.Command{Bin: "rust-analyzer", Args: []string{"scip", ".", "--output", "$MAGUS_SYMBOL_INDEX"}}
	goldenScipTypescript = spells.Command{Bin: "scip-typescript", Args: []string{"index", "--infer-tsconfig", "--output", "$MAGUS_SYMBOL_INDEX"}}
)

func quiet(c spells.Command) spells.Command {
	c.Capture, c.Quiet = true, true
	return c
}

// installOp is the op Decode synthesizes from a spell's manifest installs: the first
// declared install's command, carrying every manifest so the runner can pick by lock.
func installOp(spell string, manifests []spells.Manifest, first spells.Install) spells.Op {
	return spells.Op{Kind: spells.OpKindInstall, Command: first.Command,
		Install: &spells.InstallSpec{Spell: spell, Manifests: manifests}}
}

var (
	goldenGoInstall = spells.Install{Name: "go-mod-download", Command: spells.Command{Bin: "go", Args: []string{"mod", "download"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "get"}, {Op: "replace", Path: "/1", Value: "-u"}, {Op: "add", Path: "/2", Value: "./..."}}},
	}}}
	goldenGoManifests = []spells.Manifest{{Value: "go.mod", LockCandidates: []string{"go.sum"},
		Installs: map[string]spells.Install{"go.sum": goldenGoInstall}}}
	// goldenGoInstallManifests is the op-scoped manifest synthesizeInstall builds: just
	// the one Name's own lock candidate, not every candidate the spell declares.
	goldenGoInstallManifests = []spells.Manifest{{Value: "go.mod", LockCandidates: []string{"go.sum"},
		Installs: map[string]spells.Install{"go.sum": goldenGoInstall}}}

	goldenUVSync = spells.Install{Name: "uv-sync", Command: spells.Command{Bin: "uv", Args: []string{"sync", "--locked"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/1", Value: "--upgrade"}}},
	}}, Dir: ".venv"}
	goldenPythonManifests = []spells.Manifest{
		{Value: "pyproject.toml", LockCandidates: []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"},
			Installs: map[string]spells.Install{"uv.lock": goldenUVSync}},
		{Value: "setup.py"},
		{Value: "setup.cfg"},
	}
	goldenPythonInstallManifests = []spells.Manifest{{Value: "pyproject.toml", LockCandidates: []string{"uv.lock"},
		Installs: map[string]spells.Install{"uv.lock": goldenUVSync}}}

	goldenCargoFetch = spells.Install{Name: "cargo-fetch", Command: spells.Command{Bin: "cargo", Args: []string{"fetch", "--locked"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/1"}}},
	}}}
	goldenRustManifests = []spells.Manifest{{Value: "Cargo.toml", LockCandidates: []string{"Cargo.lock"},
		Installs: map[string]spells.Install{"Cargo.lock": goldenCargoFetch}}}

	goldenPnpmInstall = spells.Install{
		Name: "pnpm-install",
		Command: spells.Command{Bin: "pnpm", Args: []string{"install", "--frozen-lockfile", "--prefer-offline"}, Hints: goldenPackageManagerHints, Charms: map[string]spells.Charm{
			"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}},
		}},
		Dir:         "node_modules",
		Relocatable: true,
		Stamps:      []string{"node_modules/.pnpm/lock.yaml", "node_modules/.modules.yaml"},
		Inputs:      []string{".npmrc", "pnpm-workspace.yaml"},
		Tools:       []string{"node", "pnpm"},
	}
	goldenNpmInstall = spells.Install{
		Name: "npm-ci",
		Command: spells.Command{Bin: "npm", Args: []string{"ci", "--prefer-offline"}, Hints: goldenPackageManagerHints, Charms: map[string]spells.Charm{
			"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/1"}}},
		}},
		Dir:    "node_modules",
		Stamps: []string{"node_modules/.package-lock.json"},
		Inputs: []string{".npmrc"},
		Tools:  []string{"node"},
	}
	goldenTypescriptManifests = []spells.Manifest{{
		Value:          "package.json",
		LockCandidates: []string{"pnpm-lock.yaml", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb"},
		Installs: map[string]spells.Install{
			"pnpm-lock.yaml":      goldenPnpmInstall,
			"package-lock.json":   goldenNpmInstall,
			"npm-shrinkwrap.json": goldenNpmInstall,
		},
	}}
	// goldenPnpmInstallManifests / goldenNpmCiManifests are the op-scoped manifests
	// synthesizeInstall builds: pnpm-install and npm-ci each see only their own lock
	// candidates, not the other's or the lockless yarn/bun ones.
	goldenPnpmInstallManifests = []spells.Manifest{{Value: "package.json", LockCandidates: []string{"pnpm-lock.yaml"},
		Installs: map[string]spells.Install{"pnpm-lock.yaml": goldenPnpmInstall}}}
	goldenNpmCiManifests = []spells.Manifest{{Value: "package.json", LockCandidates: []string{"package-lock.json", "npm-shrinkwrap.json"},
		Installs: map[string]spells.Install{"package-lock.json": goldenNpmInstall, "npm-shrinkwrap.json": goldenNpmInstall}}}
)

func TestBuiltinsMatchGolden(t *testing.T) {
	got := Builtins()
	require.Len(t, got, len(goldenBuiltins), "registry/golden size mismatch")
	for name, want := range goldenBuiltins {
		g, ok := got[name]
		if !assert.Truef(t, ok, "registry missing built-in %q", name) {
			continue
		}
		// DocOps and each op's Doc are resolution-path metadata (which targets are
		// function handlers, and their doc comments), not part of a spell's semantic
		// identity — and the Doc is not even stable across compiler versions (whether
		// bytecode serializes doc comments varies). Clear both before comparing the
		// semantic fields (bin/args/charms).
		//
		// Into a COPY of Ops. Builtins is a sync.OnceValue, so g.Ops aliases the one
		// registry map for the whole test binary, and clearing in place emptied every
		// built-in op's Doc for whatever ran next.
		// A spell with no ops keeps its nil map: testify tells nil from empty, and the
		// golden writes nil.
		g.DocOps = nil
		// Sandbox is out of BuiltinsHash too, and the grants are pinned by behavior in
		// TestGoSpellDeclaresTheToolchainsGrants rather than copied here.
		g.Sandbox = nil
		// Scopes is out of BuiltinsHash as well; spells/golang/spell_test.buzz
		// pins the go spell's.
		g.Scopes = nil
		// SlotPolicy is out of BuiltinsHash; TestEveryBuiltinPolicyLoads and each
		// spell_test.buzz pin the policies.
		g.SlotPolicy = nil
		// Encodings each spell's spell_test.buzz pins; a Syntax holding only them compares as none.
		if g.Syntax != nil {
			syn := *g.Syntax
			syn.Encodings = nil
			g.Syntax = &syn
			if syn.Comments == nil && syn.Stubs == nil && syn.Operators == nil && syn.Decisions == nil {
				g.Syntax = nil
			}
		}
		if len(g.Ops) > 0 {
			ops := make(map[string]spells.Op, len(g.Ops))
			for opName, op := range g.Ops {
				op.Doc = ""
				ops[opName] = op
			}
			g.Ops = ops
		}
		assert.Equalf(t, want, g, "built-in %q", name)
	}
}

// TestConflicts covers the overridden-charm detector: a destructive overlap on the
// same argv position is a conflict (the alphabetically-later charm wins), while
// disjoint edits, a lone charm, and an inert charm are not.
func TestConflicts(t *testing.T) {
	base := []string{"lint", "."}
	charms := map[string]spells.Charm{
		// two charms fight over /0; "rw" sorts after "fmt", so rw wins and fmt is lost.
		"fmt": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "format"}}},
		"rw":  {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "fix"}}},
		// disjoint appends: both survive regardless of order.
		"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
		"trace": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-x"}}},
		// inert: declares no ops.
		"noop": {},
	}

	t.Run("destructive overlap is a conflict", func(t *testing.T) {
		got, err := Conflicts(base, charms, []string{"rw", "fmt"})
		require.NoError(t, err)
		// The losing charm is reported, and the winner is named.
		assert.Equal(t, []spells.CharmConflict{{Name: "fmt", OverriddenBy: "rw"}}, got)
	})

	t.Run("disjoint appends do not conflict", func(t *testing.T) {
		got, err := Conflicts(base, charms, []string{"debug", "trace"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("disjoint positions do not conflict", func(t *testing.T) {
		got, err := Conflicts(base, charms, []string{"rw", "debug"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a single charm cannot conflict", func(t *testing.T) {
		got, err := Conflicts(base, charms, []string{"rw"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("an inert charm is not a conflict", func(t *testing.T) {
		got, err := Conflicts(base, charms, []string{"noop", "rw"})
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

type joinFlagsSuite struct{ suite.Suite }

func TestJoinFlags(t *testing.T) { suite.Run(t, new(joinFlagsSuite)) }

var tagsJoin = map[string]string{"-tags": ","}

func (s *joinFlagsSuite) TestOneOccurrenceIsLeftAsIs() {
	for _, argv := range [][]string{
		{"test", "./..."},
		{"test", "-tags", "e2e", "./..."},
		{"test", "-tags=e2e", "./..."},
	} {
		s.Equal(argv, JoinFlags(argv, tagsJoin, nil))
	}
}

func (s *joinFlagsSuite) TestOccurrencesFoldIntoTheFirst() {
	got := JoinFlags([]string{"test", "-tags", "e2e", "-v", "-tags", "integration", "./..."}, tagsJoin, nil)
	s.Equal([]string{"test", "-tags", "e2e,integration", "-v", "./..."}, got)
}

func (s *joinFlagsSuite) TestTheFirstSpellingWins() {
	s.Equal([]string{"test", "-tags=a,b"}, JoinFlags([]string{"test", "-tags=a", "-tags", "b"}, tagsJoin, nil))
	s.Equal([]string{"test", "-tags", "a,b"}, JoinFlags([]string{"test", "-tags", "a", "-tags=b"}, tagsJoin, nil))
}

func (s *joinFlagsSuite) TestARepeatedValueIsDropped() {
	got := JoinFlags([]string{"-tags", "e2e", "-tags", "x", "-tags", "e2e"}, tagsJoin, nil)
	s.Equal([]string{"-tags", "e2e,x"}, got)
}

func (s *joinFlagsSuite) TestAGroupedFlagParenthesizesEachValue() {
	m := map[string]string{"-m": " and "}
	s.Equal([]string{"-m", "(not integration) and (a or b)"}, JoinFlags([]string{"-m", "not integration", "-m", "a or b"}, m, []string{"-m"}))
	s.Equal([]string{"-m", "a or b"}, JoinFlags([]string{"-m", "a or b"}, m, []string{"-m"}))
}

func (s *joinFlagsSuite) TestABareFlagAtTheEndIsLeftForTheTool() {
	argv := []string{"test", "-tags", "a", "-tags"}
	s.Equal(argv, JoinFlags(argv, tagsJoin, nil))
}

func (s *joinFlagsSuite) TestScanningStopsAtAPassThrough() {
	for _, sep := range []string{"--", "-args", "--args"} {
		argv := []string{"test", "-tags", "a", sep, "-tags", "b"}
		s.Equal(argv, JoinFlags(argv, tagsJoin, nil), "%s hands the rest to another program", sep)
		got := JoinFlags([]string{"test", "-tags", "a", "-tags", "b", sep, "-tags", "c"}, tagsJoin, nil)
		s.Equal([]string{"test", "-tags", "a,b", sep, "-tags", "c"}, got, "%s and what follows stay in place", sep)
	}
	argv := []string{"test", "-tags", "a", "-tags", "--", "x"}
	s.Equal(argv, JoinFlags(argv, tagsJoin, nil), "a bare flag before -- takes no value from past it")
}

func (s *joinFlagsSuite) TestADoubleDashSpellingJoins() {
	s.Equal([]string{"test", "--tags=a,b"}, JoinFlags([]string{"test", "--tags=a", "-tags", "b"}, tagsJoin, nil))
	s.Equal([]string{"test", "-tags=a,b"}, JoinFlags([]string{"test", "-tags=a", "--tags=b"}, tagsJoin, nil))
	s.Equal([]string{"test", "--tags", "a,b"}, JoinFlags([]string{"test", "--tags", "a", "--tags", "b"}, tagsJoin, nil))
	m := map[string]string{"-m": " and "}
	argv := []string{"-m", "a", "--m", "b"}
	s.Equal(argv, JoinFlags(argv, m, []string{"-m"}), "a one-letter flag has no double-dash form")
}

func (s *joinFlagsSuite) TestArgvIsNotMutated() {
	argv := []string{"-tags", "a", "-tags", "b"}
	JoinFlags(argv, tagsJoin, nil)
	s.Equal([]string{"-tags", "a", "-tags", "b"}, argv)
}

// testKindSuite assembles a built-in test op's argv in the runner's order: charm
// patches, the defaults unless the caller passes args, the caller's args, then joins.
type testKindSuite struct{ suite.Suite }

func TestTestKinds(t *testing.T) { suite.Run(t, new(testKindSuite)) }

func (s *testKindSuite) argv(spell, op string, charms []string, callerArgs ...string) []string {
	o, ok := Builtins()[spell].Ops[op]
	s.Require().Truef(ok, "%s declares %s", spell, op)
	args, err := ApplyCharms(o.Args, o.Charms, charms)
	s.Require().NoError(err)
	if len(callerArgs) == 0 {
		args = append(args, o.DefaultArgs...)
	}
	return JoinFlags(append(args, callerArgs...), o.Joins, o.Groups)
}

func (s *testKindSuite) TestGoWithNeitherKindIsUnchanged() {
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "./..."}, s.argv("go", "go-test", nil))
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-v", "./..."}, s.argv("go", "go-test", []string{"debug"}))
}

func (s *testKindSuite) TestGoOneKind() {
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "integration", "./..."}, s.argv("go", "go-test", []string{"integration"}))
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "e2e", "./..."}, s.argv("go", "go-test", []string{"e2e"}))
}

func (s *testKindSuite) TestGoBothKindsGiveOneTagsList() {
	want := []string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "e2e,integration", "./..."}
	s.Equal(want, s.argv("go", "go-test", []string{"integration", "e2e"}))
	s.Equal(want, s.argv("go", "go-test", []string{"e2e", "integration"}), "activation order does not matter")
}

func (s *testKindSuite) TestGoKeepsTheCallersTags() {
	got := s.argv("go", "go-test", []string{"integration"}, "-race", "-tags", "liblzma,libzstd", "./internal/compress/")
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "integration,liblzma,libzstd", "-race", "./internal/compress/"}, got)
	got = s.argv("go", "go-test", nil, "-tags=liblzma", "./x/")
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags=liblzma", "./x/"}, got, "a caller's tags alone pass as given")
}

func (s *testKindSuite) TestPytestDeselectsBothKindsByDefault() {
	s.Equal([]string{"run", "pytest", "-m", "(not integration) and (not e2e)"}, s.argv("python", "pytest", nil))
}

func (s *testKindSuite) TestPytestIncludesEachActiveKind() {
	s.Equal([]string{"run", "pytest", "-m", "not e2e"}, s.argv("python", "pytest", []string{"integration"}))
	s.Equal([]string{"run", "pytest", "-m", "not integration"}, s.argv("python", "pytest", []string{"e2e"}))
	s.Equal([]string{"run", "pytest"}, s.argv("python", "pytest", []string{"integration", "e2e"}))
	s.Equal([]string{"run", "pytest", "-v"}, s.argv("python", "pytest", []string{"debug", "e2e", "integration"}))
}

func (s *testKindSuite) TestPytestKeepsACallersExpression() {
	s.Equal([]string{"run", "pytest", "-m", "(not integration) and (not e2e) and (a or b)"},
		s.argv("python", "pytest", nil, "-m", "a or b"))
	s.Equal([]string{"run", "pytest", "-m", "(not e2e) and (a or b)"},
		s.argv("python", "pytest", []string{"integration"}, "-m", "a or b"))
}

func (s *testKindSuite) TestKindsRaiseNoConflict() {
	for _, op := range []struct{ spell, name string }{{"go", "go-test"}, {"python", "pytest"}} {
		o := Builtins()[op.spell].Ops[op.name]
		got, err := Conflicts(o.Args, o.Charms, []string{"debug", "integration", "e2e"})
		s.Require().NoError(err)
		s.Emptyf(got, "%s", op.name)
	}
}

package spells

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/egladman/magus/libs/codec/json/patch"
)

// External is an op's declared relation to the world outside this tree: it names
// what the op does that no source glob can see. Empty (ExternalNone) is the default
// and the honest answer for the overwhelming majority of ops, which read this tree
// and write into it.
//
// The line is narrower than "touches the network". `go mod tidy` reaches a module
// proxy and is still ExternalNone, because go.sum pins what comes back: with the tree
// unchanged the answer is unchanged, and a new import is a tree change. An op is
// External only when its answer or its effect can differ with the tree byte-identical.
type External string

const (
	// ExternalNone is the zero value: the op's inputs and effects are all in the tree.
	ExternalNone External = ""
	// ExternalReads is an op whose VERDICT comes from a live feed magus cannot hash:
	// a vulnerability database, an advisory index, a registry lookup. A cached pass
	// goes stale silently, which is the whole hazard: the target stays green while the
	// answer it replays stopped being true.
	ExternalReads External = "reads-external"
	// ExternalMutates is an op with an effect OUTSIDE this tree: a push, a signature,
	// a publish, a deploy. Replaying one is not a stale answer but a side effect that
	// never happened, reported as success.
	ExternalMutates External = "mutates-external"
)

// The spell value types (PatchOp, Charm, Command, Service, and the resolved Op)
// live HERE, in package spells, beside the Descriptor that carries them. They used
// to sit in types, referenced as types.* throughout, on the theory that magus-utils
// types needed a neutral package to reflect from without an embed/codegen cycle;
// the generator reads spells.* directly instead, and the cycle never materialized.
// (Run is the old name for Command, and has not existed since ops
// collapsed to one kind.)
//
// See doc.go for why the move happened and why the dependency runs one way.

// ValidatePatch checks a charm's ops are well-formed: a known op name, a
// non-root single-rooted JSON Pointer path, and a 'from' pointer for move/copy.
// Rejecting the root path ("") is what enforces the element-level boundary —
// a charm rewrites individual args, never swaps the whole argv (let alone cmd).
func ValidatePatch(ops []PatchOp) error {
	for i, op := range ops {
		if !op.Op.Valid() {
			return fmt.Errorf("magus/spell: op %d: unknown JSON Patch op %q", i, op.Op)
		}
		if op.Path == "" {
			return fmt.Errorf("magus/spell: op %d (%s): empty path targets the whole argv, charms edit elements, not the whole argv", i, op.Op)
		}
		if op.Path[0] != '/' {
			return fmt.Errorf("magus/spell: op %d (%s): path %q must begin with %q", i, op.Op, op.Path, "/")
		}
		if op.Op == patch.OpMove || op.Op == patch.OpCopy {
			if op.From == "" || op.From[0] != '/' {
				return fmt.Errorf("magus/spell: op %d (%s): requires a 'from' pointer beginning with %q", i, op.Op, "/")
			}
		}
	}
	return nil
}

// Manifest is one manifest an ecosystem declares: the file a project's dependencies
// are declared in (go.mod, package.json, Cargo.toml, pyproject.toml), plus the
// lockfiles that ecosystem resolves them into.
//
// Value keeps the field name Path uses so the two decode identically. mgs_listManifests
// returned [Path] before this type existed, and the decoder reads keys structurally, so
// a spell still returning Path values loads as a Manifest declaring no lockfile rather
// than failing. That is the whole compat story; there is no second decode path.
type Manifest struct {
	Value string `json:"value"`
	// LockCandidates names the lockfiles this ecosystem MIGHT resolve Value into, of
	// which exactly one will exist, not the lockfiles a project has. package.json
	// resolves into any of pnpm-lock.yaml, package-lock.json, npm-shrinkwrap.json,
	// yarn.lock or a bun lockfile depending on which package manager is in use, and
	// pyproject.toml into any of poetry.lock, pdm.lock, uv.lock or Pipfile.lock. Go and
	// Rust have exactly one each, which is what makes the plural easy to misread: a
	// consumer that takes the first element is right for go.sum and wrong for npm.
	//
	// Bare filenames rather than Paths, because a lockfile's DIRECTORY is not knowable
	// here. mgs_ functions run during spell discovery, before a project exists, and a
	// workspace hoists one lockfile to its root to serve many manifests. Which
	// directory holds the live one is resolved by walking up from the project, not
	// declared. (Locks are also relative to nothing, so Path's base, the reason Path
	// beats a string elsewhere, has nothing to carry.)
	LockCandidates []string `json:"lock_candidates,omitempty" buzz:"lockCandidates"`
	// Installs is how each lockfile is materialized, keyed by the lock candidate it
	// reads. Keyed by lock rather than declared once because the lock is what says which
	// package manager a project uses: pnpm-lock.yaml and package-lock.json both serve
	// package.json and install with different tools. A candidate with no entry has no
	// install, and the synthesized install op fails on it rather than guessing.
	Installs map[string]Install `json:"installs,omitempty"`
}

// Install declares how one lockfile's dependencies are materialized. magus synthesizes
// an op from these declarations, named Name; see [OpKindInstall].
type Install struct {
	// Name is the op magus registers this install under (binary + capability, e.g.
	// "pnpm-install", "go-mod-download"): one op per binary, never the bare capability
	// alone, so two ecosystems' installs never collide under one name. Two lock
	// candidates that install with the same binary (typescript's package-lock.json and
	// npm-shrinkwrap.json both run "npm ci") share a Name and register as ONE op,
	// scoped to just their own lock candidates.
	Name string `json:"name"`
	// Command materializes the dependencies WITHOUT changing the lockfile (pnpm install
	// --frozen-lockfile, uv sync --locked). Its update charm re-resolves and rewrites the
	// lockfile instead, the same split go-mod-tidy draws.
	Command Command `json:"command"`
	// Dir is the dependency directory the command populates, relative to the project.
	// Empty for an ecosystem whose dependencies live in a global store (Go, cargo).
	Dir string `json:"dir,omitempty"`
	// Relocatable reports that Dir may be seeded by cloning another checkout's copy
	// before the command runs. True only where the tree holds no absolute path to its
	// own location: node_modules links relatively, a venv's scripts name their
	// interpreter absolutely.
	Relocatable bool `json:"relocatable,omitempty"`
	// Stamps are files the tool writes when an install COMPLETES, relative to the
	// project. A recorded install replays only while every stamp still reads as it did
	// when that install finished, so a deleted or interrupted tree runs the tool again.
	// Empty means the tool keeps no such record, and the install always runs.
	Stamps []string `json:"stamps,omitempty"`
	// Inputs are the tool's settings files beside the manifest and lock, relative to the
	// project (.npmrc, pnpm-workspace.yaml): they change what an install does, so they
	// key it.
	Inputs []string `json:"inputs,omitempty"`
	// Tools names which of the spell's tools key the install. Only these: a tool that
	// runs from the dependency tree (tsc) reads differently before and after the install
	// it would be keying.
	Tools []string `json:"tools,omitempty"`
}

// Sandbox is a sandbox declaration: the locations outside the workspace a child may
// use, and the environment variables it keeps. The same shape is declared at three
// layers, each merged over the one before and none narrowing another: magus.yaml's
// sandbox for the workspace, mgs_getSandbox for a spell's tools, and a target's
// `sandbox` policy key for that target alone.
//
// Toolchain knowledge lives in the spell layer because the spell is what knows its
// tools. The sandbox itself grants only the operating system, the workspace, magus's
// cache, a private temp dir and the checkout's git directories; what a toolchain keeps
// under the user's home (a module cache, a registry, an installed toolchain) arrives
// through the spells a project binds.
type Sandbox struct {
	Allow []SandboxAllow `json:"allow,omitempty" yaml:"allow,omitempty"`
	Env   SandboxEnv     `json:"env,omitzero" yaml:"env,omitempty"`
	// Caches says which of Allow's writable locations are caches. Only a spell declares
	// them: a bundle of one is keyed by the spell's tools and lockfiles.
	Caches []SandboxCache `json:"caches,omitempty" yaml:"caches,omitempty"`
}

// SandboxCache marks a writable location of a spell's sandbox declaration as a cache:
// what its tools keep there only saves them work. magus carries it between machines as
// a signed bundle, and a box relocates it through Env.
type SandboxCache struct {
	// Env is the variable of a writable Allow entry in the same declaration, the one
	// that locates the cache and so the one a box points elsewhere.
	Env string `json:"env" yaml:"env"`
	// StampsUse says the tool re-dates an entry it uses, so a save leaves out an entry
	// no run has dated since the bundle it came from was restored.
	StampsUse bool `json:"stamps_use,omitempty" yaml:"stamps_use,omitempty" buzz:"stampsUse"`
	// Skip are slash globs, relative to the cache, of files a warm run never reads.
	// They stay out of a bundle.
	Skip []string `json:"skip,omitempty" yaml:"skip,omitempty"`
	// TrimMB is the size in MiB a reclaim trims the cache back to, oldest
	// files first and never one inside its fence. Zero leaves it alone.
	TrimMB int `json:"trim_mb,omitempty" yaml:"trim_mb,omitempty" buzz:"trimMb"`
}

// SandboxEnv is the environment half of a Sandbox declaration.
type SandboxEnv struct {
	// Passthrough names the variables a child keeps from magus's environment beyond the
	// sandbox's own list: exact names, or a prefix of at least three characters ending
	// in "_*" (MISE_*).
	Passthrough []string `json:"passthrough,omitempty" yaml:"passthrough,omitempty"`
}

// SandboxAllow is one location a child may use, and how.
//
// The location is the value of Env when that variable is set, unless Base is workspace.
// Otherwise it is Path:
// relative to Base when Base is given, else absolute or starting with ~. A spell and a
// target always name a Base, so neither spells out a home directory; magus.yaml may
// also write $VAR into an absolute Path, where an unset variable is an error.
type SandboxAllow struct {
	// Name is a free-form label. The sandbox ignores it; `magus config set
	// sandbox.allow.<name>.path=...` addresses a magus.yaml entry by it.
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Env is the variable that relocates the location (GOCACHE, CARGO_HOME, MISE_DATA_DIR).
	Env string `json:"env,omitempty" yaml:"env,omitempty"`
	// Base is the directory Path is relative to, resolved per host. The values are home,
	// userCache and userConfig (Go's os.UserCacheDir and os.UserConfigDir), and xdgCache,
	// xdgData and xdgState (the XDG layout on every OS). A $VAR is that variable's value,
	// the first entry of a path list; unset, the entry grants nothing. binRoot is the
	// install root of Bin found on PATH, the directory above the bin/ its symlinks resolve into.
	// workspace is the checkout's root. Env never relocates it (the host's value would undo
	// the scoping); the sandbox sets Env in the child to the located path instead.
	Base string `json:"base,omitempty" yaml:"base,omitempty"`
	// Bin is the binary a binRoot base is found from.
	Bin string `json:"bin,omitempty" yaml:"bin,omitempty"`
	// Path is the location, under Base when one is given.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	// Requires is a path under Base that must exist for the entry to grant anything. It
	// tells a toolchain's own install root from a shim that shares the binary's name.
	Requires string `json:"requires,omitempty" yaml:"requires,omitempty"`
	// Mode is what the entry permits: r read, w write, x exec. Empty is ro. Exec is
	// never implied, so a toolchain directory that must run needs rx.
	Mode SandboxAccess `json:"mode,omitempty" yaml:"mode,omitempty" validate:"omitempty,oneof=ro rw rx rwx"`
}

// SandboxAccess is what a SandboxAllow entry permits.
type SandboxAccess string

const (
	// SandboxAccessNone is the zero value, read as ro.
	SandboxAccessNone SandboxAccess = ""
	SandboxAccessRO   SandboxAccess = "ro"
	SandboxAccessRX   SandboxAccess = "rx"
	SandboxAccessRW   SandboxAccess = "rw"
	SandboxAccessRWX  SandboxAccess = "rwx"
)

// Symbolic bases a SandboxAllow may name; see SandboxAllow.Base.
const (
	SandboxBaseHome       = "home"
	SandboxBaseUserCache  = "userCache"
	SandboxBaseUserConfig = "userConfig"
	SandboxBaseXDGCache   = "xdgCache"
	SandboxBaseXDGData    = "xdgData"
	SandboxBaseXDGState   = "xdgState"
	SandboxBaseBinRoot    = "binRoot"
	SandboxBaseWorkspace  = "workspace"
)

// Sandboxes returns each spell's declared Sandbox keyed by spell name, leaving out the
// spells that declare none.
func Sandboxes(ss []*Spell) map[string]Sandbox {
	out := make(map[string]Sandbox, len(ss))
	for _, s := range ss {
		if sb := s.Sandbox(); sb != nil {
			out[s.Name()] = *sb
		}
	}
	return out
}

// InstallChoice is the Install one project resolved to: which manifest it has, which
// lock candidate is live, and how that lock installs.
type InstallChoice struct {
	// Manifest is the manifest file, absolute.
	Manifest string
	// Lock is the live lockfile, absolute. It may sit above the project: a workspace
	// hoists one lock to its root.
	Lock    string
	Install Install
}

// Descriptor is a spell's static description. For built-ins it is produced by
// compiling each embedded spells/<name>/spell.buzz (Shipped) at load time and
// resolving its mgs_ functions.
type Descriptor struct {
	Name     string   `json:"name"`
	Needs    []string `json:"needs,omitempty"`
	Provides []string `json:"provides,omitempty"`
	// IgnoreDirs names non-source directories this spell's ecosystem generates
	// (vendor, node_modules, target, __pycache__) so the input-hashing walk prunes
	// them per-project instead of the engine hardcoding language-specific names.
	// Dot-directories are already skipped structurally, so only non-dot names belong
	// here. Declared by mgs_listIgnoreDirs.
	IgnoreDirs []string `json:"ignore_dirs,omitempty"`
	// Manifests is the ordered list of candidate manifests this spell's ecosystem
	// declares. Ordered because some ecosystems have genuine alternatives: the first
	// one present in a project directory is its manifest. Declared by
	// mgs_listManifests. Distinct from Needs (cache/affected input globs), from a
	// spell's DeclarationFiles (project discovery, not exposed on Descriptor), and
	// from VersionCmd (the toolchain's own version, not the project's).
	Manifests   []Manifest          `json:"manifests,omitempty"`
	Opaque      bool                `json:"opaque,omitempty"`
	TargetNeeds map[string][]string `json:"target_needs,omitempty"`
	Ops         map[string]Op       `json:"targets,omitempty"`
	// Tools is every binary this spell drives, keyed by the bin name an op names in
	// its Command, so no op restates which tool it runs, and everything magus knows
	// about that binary sits in one place.
	//
	// It replaces five separate declarations (a primary probe, named probes, a primary
	// key, named keys, readiness) split across two axes that were never orthogonal.
	// The split also hid its own subtleties: govulncheck declaring no cache key is a
	// deliberate choice, and in two parallel maps that reads as an absence nobody
	// notices rather than a decision someone made.
	//
	// There is no privileged "primary" tool. `go` had one only for historical cache-key
	// reasons, and nothing principled distinguished it from golangci-lint: both are
	// binaries the spell drives, so both key the cache as spell:tool:version.
	Tools map[string]Tool `json:"tools,omitempty"`

	// Language is the canonical source language this spell adapts (e.g. "go",
	// "typescript"), declared by mgs_getLanguage. It tags the spell node so a
	// `language:` query groups the adapter with the files and symbols of that language;
	// empty for a spell that adapts no single source language (docker, cosign).
	Language string `json:"language,omitempty"`
	// LanguageExtensions are the file extensions that ARE the language, from
	// the Language record's extensions field. See spells.Language.
	LanguageExtensions []string `json:"language_extensions,omitempty"`
	// Syntax is the language's comment and stub syntax, from the Language
	// record; nil for a spell that declares neither. The risk classifier's
	// comment-only check reads Comments; the branch splitter reads Stubs
	// through magus\describe\spell.
	Syntax *Syntax `json:"syntax,omitempty"`
	// SymbolIndexer is the spell's declared symbol-indexing capability, from
	// mgs_getSymbolIndexer; nil for a spell that declares none. Its presence is the
	// whole capability test, replacing a string match against the op list.
	//
	// The indexer also appears in Ops under the reserved index op name, synthesized at
	// decode so the run, cache and freshness machinery reach it the way they reach any
	// other command op. Both views come from this one declaration.
	SymbolIndexer *SymbolIndexer `json:"symbol_indexer,omitempty"`
	// Coverage is where the spell's projects leave a coverage profile, from
	// mgs_getCoverage; nil when it declares none. It synthesizes no op.
	Coverage *Coverage `json:"coverage,omitempty"`
	// DocOps names the ops authored as function handlers (sorted) — as opposed to
	// plain {cmd,args} record ops. `magus doctor` requires a doc comment on each of
	// these for a workspace-local Buzz spell. Not serialized: it is a resolution-path
	// fact (which authoring form an op used), not part of the spell's cache identity,
	// so it stays out of BuiltinsHash.
	DocOps []string `json:"-"`
	// Sandbox is what the spell's tools need from the host under the sandbox, from
	// mgs_getSandbox; nil for a spell that needs nothing beyond the sandbox's own
	// grants. Not serialized, so it stays out of BuiltinsHash: a grant changes what a
	// child may touch, never what a build produces, and keying on it would invalidate
	// every cached entry each time a spell's grants were corrected.
	Sandbox *Sandbox `json:"-"`
	// ScriptRunners are the argv prefixes that hand control to a script a manifest
	// defines, from mgs_listScriptRunners. Not serialized: doctor reads them, no build
	// does, so correcting one must not invalidate the cache.
	ScriptRunners []Command `json:"-"`
	// Scopes prints what a relinked build reads, from mgs_getScopes; nil for a
	// spell that declares none. Not serialized: no build reads it.
	Scopes *Command `json:"-"`
	// SuppliedEnv is each variable magus sets for this spell's ops, keyed by name,
	// with the command whose output is the value. Serialized, so BuiltinsHash covers
	// it: the command decides what an op sees.
	SuppliedEnv map[string]Command `json:"supplied_env,omitempty"`
	// SlotPolicy locates the policy mgs_getSlotPolicy returns; nil when the spell
	// declares none.
	SlotPolicy *SlotPolicySource `json:"-"`
}

// SlotPolicySource locates a spell's slot policy: the named top-level fun its
// mgs_getSlotPolicy returns, and the module that defines it. Core loads that module in a
// session with no host modules, so the whole module must import none (MGS1082).
type SlotPolicySource struct {
	// Func is the policy's name in its module.
	Func string
	// Module is the spell-relative import path of the defining module, such as
	// "./slots". It is "" when the spell's own source defines the policy.
	Module string
	// Source is the spell's own source when it defines the policy. It is "" when Module
	// names the module, read beside the spell (Spell.ReadAsset).
	Source string
}

// ValidateScriptRunners rejects a runner that is not a plain argv prefix: a bin is
// required, no arg may be blank, and only Bin and Args may be set, since a runner
// is matched against a traced argv and never run.
func ValidateScriptRunners(runners []Command) error {
	for i, r := range runners {
		if r.Bin == "" || strings.ContainsFunc(r.Bin, unicode.IsSpace) {
			return fmt.Errorf("mgs_listScriptRunners[%d]: bin %q must name one executable", i, r.Bin)
		}
		if slices.Contains(r.Args, "") {
			return fmt.Errorf("mgs_listScriptRunners[%d] (%s): args %q holds a blank token", i, r.Bin, r.Args)
		}
		if len(r.DefaultArgs)+len(r.TrailingArgs)+len(r.Charms)+len(r.Sources)+len(r.Secrets)+len(r.EnvKeys)+len(r.Edits)+len(r.Hints) > 0 || r.NeedsArgs != "" ||
			r.External != ExternalNone || r.SourcesEach || r.Capture {
			return fmt.Errorf("mgs_listScriptRunners[%d] (%s): a runner is an argv prefix, set only bin and args", i, r.Bin)
		}
	}
	return nil
}

// MatchScriptRunner reports the first runner argv starts with, and the script it
// names: the first token after the prefix that is not a flag, "" when there is none.
// argv[0] matches a runner's Bin by base name, so "/usr/bin/npm" is npm.
func MatchScriptRunner(runners []Command, argv []string) (runner Command, script string, ok bool) {
	if len(argv) == 0 {
		return Command{}, "", false
	}
	bin := path.Base(filepath.ToSlash(argv[0]))
	for _, r := range runners {
		if r.Bin != bin || len(argv)-1 < len(r.Args) || !slices.Equal(argv[1:1+len(r.Args)], r.Args) {
			continue
		}
		for _, tok := range argv[1+len(r.Args):] {
			if !strings.HasPrefix(tok, "-") {
				return r, tok, true
			}
		}
		return r, "", true
	}
	return Command{}, "", false
}

// OpNames returns the spell's op names in sorted order.
func (d Descriptor) OpNames() []string {
	names := make([]string, 0, len(d.Ops))
	for name := range d.Ops {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ServiceOpNames returns the names of the spell's service ops (sorted). A service
// op runs a long-running process, so its target is never cached.
func (d Descriptor) ServiceOpNames() []string {
	var names []string
	for name, op := range d.Ops {
		if op.IsService() {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

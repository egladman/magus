package magus

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/describe"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/spell"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// checkFootprintModes is MGS1053: target declares a path both produced and as an edited
// source. Refs are compared once resolved to their owning project.
func checkFootprintModes(p *types.Project, target string, outputs []types.OutputRef, updates []types.UpdateRef) error {
	for _, out := range outputs {
		for _, up := range updates {
			if out.Project != up.Project || !describe.GlobsMayOverlap(types.Glob{Pattern: out.Glob, Except: out.Except}, types.Glob{Pattern: up.Glob, Except: up.Except}) {
				continue
			}
			const modes = "a path has one mode: a produced file is replayed and cleaned, an edited source is hashed and never replayed"
			name := types.ProjectDisplayName(p.Path, p.Name, p.Dir)
			if out.Glob == up.Glob {
				return types.DiagnosticErrorf(types.FootprintDeclaredBothWays,
					"%s: target %q: ctx.writesFiles declares %q both as produced and with editsExistingSource: true, and %s",
					name, target, out.Glob, modes)
			}
			return types.DiagnosticErrorf(types.FootprintDeclaredBothWays,
				"%s: target %q: ctx.writesFiles declares %q as produced and %q with editsExistingSource: true, which overlap, and %s",
				name, target, out.Glob, up.Glob, modes)
		}
	}
	return nil
}

// describeCancelled reports a Describe walk cut short by ctx, naming how far it got.
// Returning it (rather than the truncated value alone) is the entire reason these
// methods take a ctx: a partial inventory reporting Count: 3 is indistinguishable
// from a workspace that genuinely has three projects, so the cancellation has to
// travel as an error or it is a silent wrong answer. Wraps ctx.Err(), so
// errors.Is(err, context.Canceled) and errors.Is(err, context.DeadlineExceeded)
// both hold for the caller.
func describeCancelled(ctx context.Context, walk string, done, total int) error {
	return fmt.Errorf("describe %s: cancelled after %d of %d: %w", walk, done, total, ctx.Err())
}

// ListSpells returns the catalog of registered spells, sorted by name. A
// package-level function, not a *Magus method: it reads only the global spell
// registry (project.DefaultSpellRegistry), never the receiver, so it is not on
// the Inspector interface: a workspace method that ignores its workspace is a
// global query wearing a domain method's clothes.
func ListSpells(ctx context.Context) ([]types.Spell, error) {
	all := project.DefaultSpellRegistry().All()
	entries := make([]types.Spell, 0, len(all))
	for i, p := range all {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "spells", i, len(all))
		}
		// Dispatch plumbing is not a spell a user can bind, and listing it here
		// contradicted the reference: docs/concepts/spells.md's built-in table has
		// never included magusfile. See spells.WithInternal.
		if p.Internal() {
			continue
		}
		var docs map[string]string
		var opCommands map[string][]string
		for _, t := range p.Targets() {
			if d := p.TargetDoc(t); d != "" {
				if docs == nil {
					docs = map[string]string{}
				}
				docs[t] = d
			}
			// Render the op's base command (empty charms). ok is false for a function-op
			// (no static renderer), which simply contributes no entry: exactly the ops
			// whose argv is not statically knowable.
			if cmd, ok := p.Command(t); ok && cmd.Bin != "" {
				args, err := cmd.PreviewArgs(nil)
				if err == nil {
					if opCommands == nil {
						opCommands = map[string][]string{}
					}
					opCommands[t] = append([]string{cmd.Bin}, args...)
				}
			}
		}
		_, builtIn := spell.Builtins()[p.Name()]
		entries = append(entries, types.Spell{
			Name:         p.Name(),
			BuiltIn:      builtIn,
			BuzzImport:   spells.ModulePath(p.Name()),
			Sources:      p.Sources(),
			Outputs:      p.Outputs(),
			Targets:      p.Targets(),
			Opaque:       p.Opaque(),
			Language:     p.Language(),
			Extensions:   p.LanguageExtensions(),
			Syntax:       p.Syntax(),
			VersionProbe: p.HasVersionProbe(),
			SymbolFormat: symbolFormat(p),
			TargetDocs:   docs,
			OpCommands:   opCommands,
			Toolchains:   spellToolchains(opCommands),
		})
	}
	slices.SortFunc(entries, func(a, b types.Spell) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return entries, nil
}

// symbolFormat returns the index format the spell's declared symbol indexer emits,
// or "" when it declares none. The one place the descriptor's declaration becomes the
// describe record's field, so the two views cannot disagree about which spells index.
func symbolFormat(p *spells.Spell) string {
	si := p.SymbolIndexer()
	if si == nil {
		return ""
	}
	return string(si.Format)
}

func spellToolchains(opCommands map[string][]string) []types.SpellToolchain {
	byCommand := make(map[string][]string)
	for target, argv := range opCommands {
		if len(argv) == 0 || argv[0] == "" {
			continue
		}
		byCommand[argv[0]] = append(byCommand[argv[0]], target)
	}
	if len(byCommand) == 0 {
		return nil
	}
	commands := slices.Sorted(maps.Keys(byCommand))
	out := make([]types.SpellToolchain, 0, len(commands))
	for _, command := range commands {
		operations := byCommand[command]
		slices.Sort(operations)
		out = append(out, types.SpellToolchain{Command: command, Operations: operations})
	}
	return out
}

// ListCharms builds the inverse charm index: every charm name a target declares, plus
// the reserved built-ins and the workspace's default_charms, and for each the
// project/target/spell declarations that give it a patch. The transpose of
// EvaluateTarget.
//
// It reads m.cfg directly rather than taking a defaults parameter because a caller
// reaching this through the Inspector interface has no other way to see the workspace's
// config, and passing nil made every charm report Default: false over MCP.
//
// ctx bounds the walk: this is the most expensive Inspector method (ExplainCommand per
// charm, per target, per spell, across every project).
func (m *Magus) ListCharms(ctx context.Context) ([]types.CharmEntry, error) {
	defaultSet := map[string]struct{}{}
	for _, c := range m.cfg.DefaultCharms {
		defaultSet[types.Normalize(c)] = struct{}{}
	}

	byName := map[string]*types.CharmEntry{}
	ensure := func(name string) *types.CharmEntry {
		e, ok := byName[name]
		if !ok {
			_, isDefault := defaultSet[name]
			e = &types.CharmEntry{
				Name:    name,
				Builtin: types.IsReservedCharm(name),
				Default: isDefault,
				Doc:     types.ReservedCharmDoc(name),
			}
			byName[name] = e
		}
		return e
	}

	// The reserved built-ins are vocabulary even where no target declares a patch for
	// them; a workspace default that isn't reserved is real vocabulary too.
	for _, name := range types.ReservedCharms() {
		ensure(name)
	}
	for name := range defaultSet {
		ensure(name)
	}

	projects := m.ws.All()
	for i, p := range projects {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "charms", i, len(projects))
		}
		for _, s := range p.ResolvedSpells {
			for _, target := range s.Targets() {
				for _, c := range s.Charms(target) {
					name := types.Normalize(c)
					decl := types.CharmDeclaration{Project: p.Path, Target: target, Spell: s.Name()}
					// Render base -> +charm so the report shows the patch's effect on this
					// target legibly rather than raw RFC 6902 ops. A charm that changes
					// nothing leaves Before == After (a no-op declaration).
					if cmd, ok := s.Command(target); ok {
						if steps, err := cmd.Explain([]string{name}); err == nil && len(steps) > 0 {
							decl.Before = steps[0].Command
							decl.After = steps[len(steps)-1].Command
						}
					}
					e := ensure(name)
					e.Declarations = append(e.Declarations, decl)
				}
			}
		}
	}

	entries := make([]types.CharmEntry, 0, len(byName))
	for _, e := range byName {
		slices.SortFunc(e.Declarations, func(a, b types.CharmDeclaration) int {
			if c := cmp.Compare(a.Project, b.Project); c != 0 {
				return c
			}
			if c := cmp.Compare(a.Target, b.Target); c != 0 {
				return c
			}
			return cmp.Compare(a.Spell, b.Spell)
		})
		entries = append(entries, *e)
	}
	slices.SortFunc(entries, func(a, b types.CharmEntry) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return entries, nil
}

// ListTargets enumerates targets known in the workspace. ctx bounds each of
// its three walks so a large workspace's introspection stays cancellable.
func (m *Magus) ListTargets(ctx context.Context) ([]types.TargetEntry, error) {
	type targetInfo struct {
		spells   []string
		projects []string
		kind     string
	}
	byName := map[string]*targetInfo{}

	byName[types.TargetCI] = &targetInfo{kind: "canonical"}

	spellInUse := map[string]bool{}
	usageProjects := m.ws.All()
	for i, p := range usageProjects {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "targets (spell usage)", i, len(usageProjects))
		}
		for _, bp := range p.Spells {
			spellInUse[bp] = true
		}
		if p.Spell != "" {
			spellInUse[p.Spell] = true
		}
	}
	registrySpells := project.DefaultSpellRegistry().All()
	for i, spell := range registrySpells {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "targets (spell registry)", i, len(registrySpells))
		}
		if !spellInUse[spell.Name()] {
			continue
		}
		for _, target := range spell.Targets() {
			if _, ok := byName[target]; !ok {
				byName[target] = &targetInfo{kind: "spell"}
			}
			byName[target].spells = appendUniq(byName[target].spells, spell.Name())
		}
	}

	policyProjects := m.ws.All()
	for i, p := range policyProjects {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "targets (target policies)", i, len(policyProjects))
		}
		for target := range p.TargetPolicies {
			if _, ok := byName[target]; !ok {
				byName[target] = &targetInfo{kind: "custom"}
			}
			byName[target].projects = appendUniq(byName[target].projects, p.Path)
		}
	}

	entries := make([]types.TargetEntry, 0, len(byName))
	for name, info := range byName {
		e := types.TargetEntry{
			Name:     name,
			Kind:     info.kind,
			Spells:   info.spells,
			Projects: info.projects,
		}
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b types.TargetEntry) int {
		if a.Kind == "canonical" && b.Kind != "canonical" {
			return -1
		}
		if b.Kind == "canonical" && a.Kind != "canonical" {
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return entries, nil
}

// gitRoot returns the nearest ancestor of dir (inclusive) holding a `.git` entry,
// or "" if none. A lightweight walk rather than a `git` exec: TargetGraph has no
// reason to shell out, and all it needs is the directory to render a project's path
// relative to. The `.git` entry is a directory in a normal clone
// and a file in a worktree or submodule, so a bare existence check covers both.
func gitRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// applyTargetDepsAndFootprint folds the two things magus recovers statically from a
// target body into the workspace's projects: cross-project dependencies and the
// per-target cache footprint (ctx.readsFiles / ctx.writesFiles).
//
// Cross-project deps union into DependsOn, so affected treats them like a
// project-level depends_on. One no depends_on declares goes in foldedEdges:
// it orders only the target its ctx.needs names, never a same-name one.
// Per-target
// reads populate TargetInputs (resolved to the owning project's workspace-relative
// path); writes populate TargetOutputs (project-root relative). Both union onto the
// project-wide globs, never replacing them. A cross-project input's owning project also
// unions into DependsOn; a same-project one is skipped.
//
// Mutates projects in place, honoring ctx between them. A project whose source cannot
// be read contributes nothing, matching the static extractor's never-error contract.
// ONE exception: a ctx.readsFiles/writesFiles call with a
// non-literal argument is a hard load error, because a computed footprint is invisible
// to this static read and under-declaring it risks a stale cache hit. So is a call the
// static read refused (TargetGraphNode.FootprintErr).
func (m *Magus) applyTargetDepsAndFootprint(ctx context.Context) error {
	// Cross-project OUTPUT declarations, collected across the whole walk and applied
	// after it. Deferred because the owner may not be walked yet when the writer declares
	// it. Named rather than a positional pair because the direction is counterintuitive
	// and reads backwards at a glance: the OWNER (whose tree is written) gains the
	// dependency on the WRITER, so the writer runs first and the owner's cache key is
	// computed against the finished bytes.
	var crossOut []crossOutput
	binaryAnswerTargets := map[types.TargetRef]bool{}
	driftGateTargets := map[types.TargetRef]bool{}
	charmReads := map[types.TargetRef][]string{}
	foldedEdges := map[string][]string{}
	defer func() {
		m.binaryAnswerTargets, m.driftGateTargets, m.charmReads = binaryAnswerTargets, driftGateTargets, charmReads
		m.ws.ImpactOnly = foldedEdges
	}()
	for _, p := range m.ws.All() {
		if err := ctx.Err(); err != nil {
			return err
		}
		srcs, err := interp.FindAll(p.Dir)
		if err != nil {
			continue
		}
		var extra []string
		branchesOnRW := map[string]bool{}
		for _, src := range srcs {
			if src.Engine != "buzz" {
				continue
			}
			source := concatSource(src)
			if removed := describe.RemovedContextMethods(source); len(removed) > 0 {
				first := removed[0]
				return fmt.Errorf("%s: ctx.%s was removed in v0.4, use ctx.%s instead (line %d)",
					types.ProjectDisplayName(p.Path, p.Name, p.Dir), first.Name, first.Replacement, first.Line)
			}
			nodes := describe.Extract(source)
			for name := range interp.BinaryAnswerTargets(source, []string{p.Dir, m.ws.Root}, confinedReader(m.ws.Root)) {
				binaryAnswerTargets[types.TargetRef{Project: p.Path, Target: name}] = true
			}
			for _, n := range nodes {
				for _, ref := range n.CrossDependencies {
					r, rerr := file.ResolveImport(ref.Project, p.Path)
					if rerr != nil {
						// A LOAD ERROR, matching the output side below rather than the
						// input side's best-effort drop. A dropped dependency edge takes
						// this project out of the changed project's affected set, so an
						// edit upstream stops marking this project dirty and the next run
						// replays a stale cache hit. That is the output-side consequence,
						// not the input-side one, so it gets the output-side treatment.
						return types.DiagnosticErrorf(types.CrossDepOwnerUnknown,
							"%s: target %q: ctx.needs names a target in %q, which does not resolve to a path in this workspace",
							types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, ref.Project)
					}
					// Skip a self-resolving import (r == p.Path): a self-edge is both
					// unnecessary and rejected by the depgraph as a self-loop, same guard
					// the input loop below applies.
					if r == p.Path {
						continue
					}
					// The root is exempt because MGS1061 refuses naming it.
					if r != types.RootProject && !slices.Contains(p.DependsOn, r) {
						return types.DiagnosticErrorf(types.CrossNeedsUndeclared,
							"%s: target %q: ctx.needs names a target in %q, which depends_on does not name; add %q to depends_on",
							types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, r, ref.Project)
					}
					extra = append(extra, r)
				}
				// Unconditional: the footprint half of the ctx API is a no-op at run
				// time, so a computed argument is unreadable rather than merely unread and
				// the target would cache against a footprint narrower than what it touches.
				// Scoping this on p.TargetPolicies[...].SkipCache looks equivalent and is
				// not: policies are only populated when the interpreter evaluates
				// magus.project(), so on a bare library caller's magus.Open every target
				// reads as cacheable and a magusfile the CLI loads fine is rejected. The
				// expressiveness this used to cost (release-build derives GOOS, GOARCH and a
				// cgo toolchain from its arguments and the environment) is bought back in
				// describe.flagDynamic, which splits those execution overrides off as
				// DynamicExec instead.
				if n.DynamicIO {
					return fmt.Errorf("%s: target %q: ctx.readsFiles/writesFiles take a literal list (and a literal editsExistingSource), and envInputs/observes take literal arguments, on the target's OWN ctx: a computed value, or one reached through an alias (final c = ctx, then c.readsFiles(..)), is invisible to the static read and would risk a stale hit", types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name)
				}
				if n.FootprintErr != nil {
					return fmt.Errorf("%s: target %q: %w", types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, n.FootprintErr)
				}
				// Every input, same-project or cross, flows through one loop. Resolve each
				// to its owning project's workspace-relative path (a bare-literal glob's
				// owner is this project; a <alias>.file cross ref's owner is file.ResolveImport
				// of the raw import path), then store the resolved InputRef. buildStep folds it
				// to the cache key via InputRef.Rooted. A cross
				// input's owner is also unioned into DependsOn so a change to it marks this
				// project affected (project.Affected is a DependsOn-reverse-closure); a
				// same-project owner is this project itself and is skipped: a self-edge is
				// both unnecessary (it seeds by directory containment) and rejected by the
				// depgraph as a self-loop.
				for _, ref := range n.ReadsFiles {
					owner := ref.Project
					if owner == "" {
						owner = p.Path // same-project input: owned by this project
					} else if r, rerr := file.ResolveImport(ref.Project, p.Path); rerr == nil {
						owner = r
					} else {
						continue // unresolvable cross ref: drop (best-effort)
					}
					if p.TargetInputs == nil {
						p.TargetInputs = map[string][]types.InputRef{}
					}
					ref.Project = owner
					p.TargetInputs[n.Name] = types.AppendRef(p.TargetInputs[n.Name], ref)
					if owner != p.Path {
						extra = append(extra, owner)
					}
				}
				for _, ref := range n.WritesFiles {
					owner := ref.Project
					if owner == "" {
						owner = p.Path // same-project output: owned by this project
					} else if r, rerr := file.ResolveImport(ref.Project, p.Path); rerr == nil {
						owner = r
					} else {
						// A LOAD ERROR, not a best-effort drop as on the input side. The
						// consequences invert: dropping an unresolvable input only
						// under-declares the cache key, but dropping an output takes the
						// glob out of the snapshot set, so the file is never recorded and
						// every later cache hit replays a build that leaves it missing:
						// the exact stale-hit failure this footprint exists to prevent.
						return types.DiagnosticErrorf(types.CrossOutputOwnerUnknown,
							"%s: target %q: ctx.writesFiles declares an output into %q, which does not resolve to a path in this workspace",
							types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, ref.Project)
					}
					if p.TargetOutputs == nil {
						p.TargetOutputs = map[string][]types.OutputRef{}
					}
					ref.Project = owner
					p.TargetOutputs[n.Name] = types.AppendRef(p.TargetOutputs[n.Name], ref)
					// The edge runs the OTHER WAY from an input's. Writing another
					// project's tree means that project must run AFTER this one, so the
					// OWNER gains the dependency, not this project. Recorded here and
					// applied once every project is known, because the owner may not have
					// been walked yet.
					if owner != p.Path {
						// The glob half needs the same hygiene the project half just got.
						// Nothing checked it before: ctx.writesFiles([site.file("../../etc/x")])
						// survived extraction and resolution and surfaced only once the target
						// had already run, or, worse, made `magus clean` abort the WHOLE
						// workspace, since clean expands globs for every project in one loop
						// and doublestar rejects the pattern. The rule is the cache's own
						// (internal/cache/snapshot.go): owner-relative, no "..".
						if bad, ok := escapingPattern(ref.Glob, ref.Except); ok {
							return types.DiagnosticErrorf(types.CrossOutputGlobEscapes,
								"%s: target %q: ctx.writesFiles glob %q must be relative to %q and must not contain ..",
								types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, bad, owner)
						}
						crossOut = append(crossOut, crossOutput{owner: owner, writer: p.Path,
							glob: types.Glob{Pattern: ref.Glob, Except: ref.Except}})
					}
				}
				if slices.Contains(n.Charms, types.CharmReadWrite) {
					branchesOnRW[n.Name] = true
				}
				for _, c := range n.Charms {
					ref := types.TargetRef{Project: p.Path, Target: n.Name}
					if c = types.NormalizeCharm(c); !slices.Contains(charmReads[ref], c) {
						charmReads[ref] = append(charmReads[ref], c)
					}
				}
				if !slices.Contains(p.MagusfileTargets, n.Name) {
					p.MagusfileTargets = append(p.MagusfileTargets, n.Name)
				}
				if n.DispatchOnly && !slices.Contains(p.DispatchOnlyTargets, n.Name) {
					p.DispatchOnlyTargets = append(p.DispatchOnlyTargets, n.Name)
				}
				if n.DynamicSpell && !slices.Contains(p.DynamicSpellTargets, n.Name) {
					p.DynamicSpellTargets = append(p.DynamicSpellTargets, n.Name)
				}
				if n.ForwardsArgs && !slices.Contains(p.ForwardingTargets, n.Name) {
					p.ForwardingTargets = append(p.ForwardingTargets, n.Name)
				}
				if len(n.CrossDependencies) > 0 {
					if p.TargetCrossDeps == nil {
						p.TargetCrossDeps = map[string][]types.CrossTargetRef{}
					}
					for _, ref := range n.CrossDependencies {
						if !slices.Contains(p.TargetCrossDeps[n.Name], ref) {
							p.TargetCrossDeps[n.Name] = append(p.TargetCrossDeps[n.Name], ref)
						}
					}
				}
				if len(n.Chain) > 0 {
					if p.TargetChains == nil {
						p.TargetChains = map[string][]types.ChainStep{}
					}
					p.TargetChains[n.Name] = resolveChain(n.Chain, p.Path)
				}
				if len(n.EnvAllow) > 0 {
					if p.TargetEnvAllow == nil {
						p.TargetEnvAllow = map[string][]string{}
					}
					for _, e := range n.EnvAllow {
						if !slices.Contains(p.TargetEnvAllow[n.Name], e) {
							p.TargetEnvAllow[n.Name] = append(p.TargetEnvAllow[n.Name], e)
						}
					}
				}
				if len(n.Observations) > 0 {
					if p.TargetObservations == nil {
						p.TargetObservations = map[string][]string{}
					}
					for _, o := range n.Observations {
						if !slices.Contains(p.TargetObservations[n.Name], o) {
							p.TargetObservations[n.Name] = append(p.TargetObservations[n.Name], o)
						}
					}
				}
				if len(n.Spells) > 0 {
					if p.TargetSpellOps == nil {
						p.TargetSpellOps = map[string][]types.TargetSpellUse{}
					}
					p.TargetSpellOps[n.Name] = mergeSpellUses(p.TargetSpellOps[n.Name], n.Spells)
				}
				if len(n.ExecOverrides) > 0 {
					if p.TargetExecOverrides == nil {
						p.TargetExecOverrides = map[string][]string{}
					}
					// Append-with-dedup like the three sibling loops, not assign. A project
					// can load several sources (magusfile.buzz plus magusfiles/*.buzz), and
					// assigning meant the last source's overrides silently replaced an
					// earlier source's, dropping them from the key rather than merging.
					for _, o := range n.ExecOverrides {
						if !slices.Contains(p.TargetExecOverrides[n.Name], o) {
							p.TargetExecOverrides[n.Name] = append(p.TargetExecOverrides[n.Name], o)
						}
					}
				}
				for _, ref := range n.ModifiesExistingFiles {
					owner := ref.Project
					if owner == "" {
						owner = p.Path // same-project update: owned by this project
					} else if r, rerr := file.ResolveImport(ref.Project, p.Path); rerr == nil {
						owner = r
					} else {
						continue // unresolvable cross ref: drop, as on the input side
					}
					if p.TargetUpdates == nil {
						p.TargetUpdates = map[string][]types.UpdateRef{}
					}
					// Same hygiene the outputs loop applies, and for a live reason: an
					// update folds into step.Sources, which is glob-expanded exactly as
					// outputs are, and an escaping pattern there once made magus clean
					// abort the WHOLE workspace (doublestar rejects it mid-loop).
					if bad, ok := escapingPattern(ref.Glob, ref.Except); ok {
						return types.DiagnosticErrorf(types.CrossOutputGlobEscapes,
							"%s: target %q: ctx.writesFiles glob %q with editsExistingSource: true must be relative to %q and must not contain ..",
							types.ProjectDisplayName(p.Path, p.Name, p.Dir), n.Name, bad, owner)
					}
					ref.Project = owner
					p.TargetUpdates[n.Name] = types.AppendRef(p.TargetUpdates[n.Name], ref)
					// No ordering edge either way, unlike inputs and outputs. Both of those
					// infer one from ownership ("I read you, so I run after" and "I write
					// your tree, so you run after me"), and neither inference holds for a
					// file magus does not own: the target rewrites one region of a file
					// whose other regions someone else authored, which says nothing about
					// build order. A target that needs ordering declares ctx.needs, where a
					// reader can see it.
				}
			}
		}
		// After every source, since calls accumulate across them.
		for _, target := range slices.Sorted(maps.Keys(p.TargetUpdates)) {
			if err := checkFootprintModes(p, target, p.TargetOutputs[target], p.TargetUpdates[target]); err != nil {
				return err
			}
		}
		// Run without rw, a target that declares outputs and branches on the rw charm is a
		// drift gate: it compares its outputs instead of writing them. Decided once every
		// source is read, so the outputs and the charm count wherever each was declared.
		for name := range branchesOnRW {
			if len(p.TargetOutputs[name]) > 0 {
				driftGateTargets[types.TargetRef{Project: p.Path, Target: name}] = true
			}
		}
		if len(extra) > 0 {
			for _, dep := range extra {
				if !slices.Contains(p.DependsOn, dep) && !slices.Contains(foldedEdges[p.Path], dep) {
					foldedEdges[p.Path] = append(foldedEdges[p.Path], dep)
				}
			}
			p.DependsOn = append(p.DependsOn, extra...)
			slices.Sort(p.DependsOn)
			p.DependsOn = slices.Compact(p.DependsOn)
		}
	}
	for _, co := range crossOut {
		op := m.ws.Get(co.owner)
		if op == nil {
			// Also a load error, and for the same reason the unresolvable case above is:
			// file.ResolveImport is path hygiene, not a registration check, so an import
			// naming a directory with no project marker resolves cleanly and lands here. The ref
			// still reaches step.Outputs and is still snapshotted, but it gains no
			// ordering edge and no owner records it, so nothing cleans it and the merge
			// driver cannot regenerate it. The cross-INPUT side already fails loudly on
			// the same typo (an unregistered dependency); outputs must not be quieter.
			return types.DiagnosticErrorf(types.CrossOutputOwnerUnknown,
				"%s: ctx.writesFiles declares an output into %q, which magus did not discover as a project; it needs a project marker and must not sit under an ignored directory",
				co.writer, co.owner)
		}
		// The two cross-project edges run opposite ways, so declaring both against one
		// project closes a 2-cycle: reading b.file(...) makes this project depend on b,
		// writing b.file(...) makes b depend on this project. That is the most natural
		// shape to reach for (read a project's sources, write its generated file back),
		// so it has to fail here, naming both halves, while both are still in hand.
		//
		// Left to the depgraph it surfaces as a bare "graph: dependency cycle" that names
		// no project and no file, takes down `magus graph` and the whole affected
		// pipeline rather than the two projects involved, and is scope-dependent: a run
		// selecting only the writer never builds the full graph, so the same workspace
		// passes or fails depending on what was asked for.
		if wp := m.ws.Get(co.writer); wp != nil && slices.Contains(wp.DependsOn, co.owner) {
			return types.DiagnosticErrorf(types.CrossOutputCycle,
				"%s: ctx.writesFiles writes %q into %q, so %s must run after %s, but %s already depends on %s; a target cannot both read from and write into the same project",
				co.writer, co.glob, co.owner, co.owner, co.writer, co.writer, co.owner)
		}
		if !slices.Contains(op.DependsOn, co.writer) {
			op.DependsOn = append(op.DependsOn, co.writer)
			slices.Sort(op.DependsOn)
			op.DependsOn = slices.Compact(op.DependsOn)
		}
		// The owner must run after the writer, so this edge orders.
		foldedEdges[co.owner] = slices.DeleteFunc(foldedEdges[co.owner], func(d string) bool { return d == co.writer })
		// File the glob on the OWNER, keyed by the writer. This is what makes the file
		// visible to everything that asks a project what lands in its tree (clean,
		// watch's rebuild-loop guard, ownership lookup, the merge driver), none of which
		// can see the writer's declaration, and all of which resolve globs against the
		// project's own root, which is exactly what this glob is relative to.
		if op.InboundOutputs == nil {
			op.InboundOutputs = map[string][]types.Glob{}
		}
		// Two projects writing one path is not a conflict magus can order its way out of.
		// Both snapshot the file, so whichever loses the race still records the winner's
		// bytes as its own output, and a later cache hit for the loser replays content it
		// never produced: cross-project cache poisoning, silent and durable.
		//
		// Checked here rather than left to the run-scoped MGS4002 advisory, which only
		// fires when both writers land in ONE dispatch and only for the first stage per
		// project, so two separate invocations never see it at all. Exact-path collisions
		// only, the same comparison MGS4002 makes: glob-vs-glob overlap is not decidable
		// in general.
		if prior := existingWriter(op, co); prior != "" {
			first, second := min(prior, co.writer), max(prior, co.writer)
			return types.DiagnosticErrorf(types.OutputOverlapDetected,
				"%s: %q is declared as an output by two projects (%s and %s); they cannot be ordered against each other, and each would cache the other's bytes as its own output",
				co.owner, co.glob, first, second)
		}
		op.InboundOutputs[co.writer] = append(op.InboundOutputs[co.writer], co.glob)
	}
	return nil
}

// confinedReader reads a file under root and refuses any other, as the interpreter's
// import confinement does (MGS1047), so a static read never opens what a load would not.
// It does not reuse that confinement, which reports each refusal as a load error.
func confinedReader(root string) func(path string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if rel, err := filepath.Rel(root, path); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fs.ErrNotExist
		}
		return os.ReadFile(path)
	}
}

// crossOutput is one target's declaration that it writes into ANOTHER project's tree:
// the owner whose tree receives the file, the writer producing it, and the glob relative
// to the OWNER's root. Collected during the walk and applied once every project is known.
type crossOutput struct {
	owner, writer string
	glob          types.Glob
}

// existingWriter returns the project already declaring co.glob's pattern as an output in
// the owner's tree, or "" when none does. That is either another writer holding the same
// inbound path or the owner declaring it for itself; the second matters just as much, since
// the owner's own build would then produce and clean a file the writer also owns. The writer
// re-declaring its own glob does not count; that is idempotent. Patterns are compared
// without their exclusions: two declarations carving out the same file claim no file
// together.
func existingWriter(owner *types.Project, co crossOutput) string {
	same := func(g types.Glob) bool { return g.Pattern == co.glob.Pattern }
	for _, writer := range slices.Sorted(maps.Keys(owner.InboundOutputs)) {
		if writer != co.writer && slices.ContainsFunc(owner.InboundOutputs[writer], same) {
			return writer
		}
	}
	if slices.ContainsFunc(owner.Outputs, same) {
		return owner.Path
	}
	for _, refs := range owner.TargetOutputs {
		for _, ref := range refs {
			if (ref.Project == "" || ref.Project == owner.Path) && ref.Glob == co.glob.Pattern {
				return owner.Path
			}
		}
	}
	return ""
}

// escapingPattern returns the first of a glob's pattern and exclusions that is absolute or
// contains "..", the cache's own rule (internal/cache/snapshot.go) for a glob relative to
// its owner.
func escapingPattern(pattern string, except []string) (string, bool) {
	for _, p := range append([]string{pattern}, except...) {
		if filepath.IsAbs(p) || strings.Contains(p, "..") {
			return p, true
		}
	}
	return "", false
}

// concatSource reads a project source's files in load order into one string for the
// static extractor, skipping any file that can't be read (best-effort).
func concatSource(src *interp.Source) string {
	var sb strings.Builder
	for _, f := range src.Files {
		if b, err := os.ReadFile(f); err == nil {
			sb.Write(b)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// ProjectTargets names the targets one project declares, in the order [Magus.TargetGraph]
// reports them. Empty for a project this workspace does not know.
//
// It is a projection of that graph rather than a second source: the graph is already the answer
// to "what does this project declare", and a membership test computed any other way would be a
// second definition free to drift from the one MAGUS.md and `magus ls targets` are generated
// from.
//
// It exists as its own method because it is the ALLOWLIST a run triggered from outside a terminal
// is checked against, and that check has two call sites: the console's run route and the server's
// job dispatch. The dispatch admits only argvs the jobs registry recognises, deliberately, "so the
// fire-and-forget job RPC can never be used to run an arbitrary command"; a console button able to
// name any command would hand a browser-reachable route exactly that. Both sites asking THIS is
// what keeps the capability strictly smaller than a terminal's `magus run`.
func (m *Magus) ProjectTargets(ctx context.Context, project string) []string {
	graph, err := m.TargetGraph(ctx)
	if err != nil {
		return nil
	}
	for _, p := range graph.Projects {
		if p.Path != project {
			continue
		}
		out := make([]string, 0, len(p.Nodes))
		for _, n := range p.Nodes {
			out = append(out, n.Name)
		}
		return out
	}
	return nil
}

// TargetGraph returns the target dependency graph of each project, read statically
// from the magusfile source (describe.Extract), deterministic and side-effect free, so
// introspection never runs a target body. Buzz magusfiles are supported; a project on
// any other engine yields an engine-tagged entry with no nodes until that extractor
// lands. ctx bounds the walk so a large workspace's introspection stays cancellable.
func (m *Magus) TargetGraph(ctx context.Context) (types.TargetGraphOutput, error) {
	out := types.TargetGraphOutput{Definition: types.TargetGraphDefinition}
	repoRoot := gitRoot(m.ws.Root) // "" outside a repo; drives the repo-relative MAGUS.md heading
	projects := m.ws.All()
	for i, p := range projects {
		if ctx.Err() != nil {
			return types.TargetGraphOutput{}, describeCancelled(ctx, "graph", i, len(projects))
		}
		srcs, err := interp.FindAll(p.Dir)
		if err != nil {
			continue // best-effort introspection: a project we can't read just omits its graph
		}
		for _, src := range srcs {
			entry := types.TargetGraphProject{Path: p.Path, Name: types.ProjectDisplayName(p.Path, p.Name, p.Dir), Engine: src.Engine, DependsOn: p.DependsOn, Layers: p.Layers}
			if repoRoot != "" {
				if rel, err := filepath.Rel(repoRoot, p.Dir); err == nil {
					entry.RelPath = filepath.ToSlash(rel)
				}
			}
			// The workspace-root project's path is ".", which would render as the
			// ambiguous "## Project: ." heading. A DECLARED name wins outright: it is
			// the only label that survives being checked out under a different
			// directory name (a worktree, a renamed clone, a CI checkout), each of
			// which otherwise renamed the root project and rewrote every generated
			// index naming it. Without one, fall back to the directory-derived label.
			// A non-root RelPath is kept as-is.
			entry.RelPath = types.ProjectDisplayName(entry.RelPath, p.Name, p.Dir)
			entry.Name = entry.RelPath
			if src.Engine == "buzz" {
				nodes := describe.Extract(concatSource(src))
				resolveNodeRefs(nodes, p.Path)
				entry.Nodes = nodes
				entry.Cycle = describe.Cycle(nodes)
			}
			out.Projects = append(out.Projects, entry)
		}
	}
	return out, nil
}

// resolveChain rewrites each step's import path into the workspace-relative form,
// shared by the two places a chain is built: the project extractor and resolveNodeRefs.
//
// A same-project step keeps its empty Project (unlike an input, whose owner is filled
// in): the chain is read, not joined onto a path, and leaving it empty is what makes a
// local step render as a bare name.
//
// A step whose import path does not resolve KEEPS the raw path rather than being
// dropped. The chain is the target's shape (what it invokes, in what order), so a
// silently shortened one misreports that shape, while a raw import path at least names
// what the magusfile wrote. It is close to unreachable anyway: the cross-dependency
// resolution ahead of it already fails the load on an unresolvable import.
func resolveChain(chain []types.ChainStep, projectPath string) []types.ChainStep {
	out := make([]types.ChainStep, 0, len(chain))
	for _, step := range chain {
		if step.Project != "" {
			if r, err := file.ResolveImport(step.Project, projectPath); err == nil {
				step.Project = r
			}
		}
		out = append(out, step)
	}
	return out
}

// resolveNodeRefs rewrites each node's cross-project dependency and input owning-project
// paths into the workspace-relative form the graph keys projects by.
//
// NOT the same resolution WithDependsOn does: a hand-written depends_on entry may be
// repo-relative OR dot-relative, while an import path is ALWAYS dot-relative to the
// importing magusfile. Reading a bare import as repo-relative mis-anchored every
// descendant import, so the two must stay split.
//
// For inputs, a same-project entry takes this project's path and a cross-project one
// resolves its raw import path, which lets assembleIO link every consumes edge by
// path.Join(Project, Rel) without re-anchoring. An unresolvable path is dropped.
func resolveNodeRefs(nodes []types.TargetGraphNode, projectPath string) {
	for i := range nodes {
		n := &nodes[i]
		if len(n.CrossDependencies) > 0 {
			resolved := make([]types.CrossTargetRef, 0, len(n.CrossDependencies))
			for _, ref := range n.CrossDependencies {
				r, err := file.ResolveImport(ref.Project, projectPath)
				if err != nil {
					continue
				}
				resolved = append(resolved, types.CrossTargetRef{Project: r, Target: ref.Target})
			}
			n.CrossDependencies = resolved
		}
		if len(n.Chain) > 0 {
			n.Chain = resolveChain(n.Chain, projectPath)
		}
		if len(n.ReadsFiles) > 0 {
			resolved := make([]types.InputRef, 0, len(n.ReadsFiles))
			for _, ref := range n.ReadsFiles {
				if ref.Project == "" {
					ref.Project = projectPath
					resolved = append(resolved, ref)
					continue
				}
				r, err := file.ResolveImport(ref.Project, projectPath)
				if err != nil {
					continue
				}
				ref.Project = r
				resolved = append(resolved, ref)
			}
			n.ReadsFiles = resolved
		}
	}
}

// projectEntry builds the declared-facts view of p, shared by ListProjects and
// EvaluateProjects (whose embedded ProjectEntry carries every field this builds,
// Sources/Outputs excepted; see the field comment on ProjectEntry.Sources).
func projectEntry(p *types.Project, root string) types.ProjectEntry {
	manifests := projectManifestSpecs(p)
	return types.ProjectEntry{
		Path:      p.Path,
		Name:      p.Name,
		Origin:    string(p.Origin),
		Dir:       p.Dir,
		Spell:     p.Spell,
		Spells:    p.Spells,
		Sources:   types.GlobStrings(p.Sources),
		Outputs:   types.GlobStrings(p.Outputs),
		DependsOn: p.DependsOn,
		Manifests: manifestNames(manifests),
		Lockfiles: projectLockfiles(manifests, p.Dir, root),
	}
}

// projectManifests resolves p's spells' declared manifest candidates
// (spells.Spell.Manifests) down to the ones that actually exist in p.Dir, in
// declared order: a magusfile reading ProjectEntry.Manifests gets the file that
// carries this project's version without walking the filesystem itself: the spell
// already knows the candidate names for its ecosystem, only existence is a
// per-project fact only the workspace can check. A project bound to more than one
// manifest-declaring spell concatenates each spell's filtered list in spell order;
// ordinary workspaces bind at most one language spell per project, so this is
// almost always zero or one entry.
func projectManifestSpecs(p *types.Project) []spells.Manifest {
	var out []spells.Manifest
	for _, name := range p.Spells {
		sp, ok := project.DefaultSpellRegistry().Lookup(name)
		if !ok {
			continue
		}
		for _, m := range sp.Manifests() {
			if _, err := os.Stat(filepath.Join(p.Dir, m.Value)); err == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

// manifestNames reduces resolved manifests to the bare filenames ProjectEntry.Manifests
// has always carried.
func manifestNames(manifests []spells.Manifest) []string {
	if len(manifests) == 0 {
		return nil
	}
	out := make([]string, 0, len(manifests))
	for _, m := range manifests {
		out = append(out, m.Value)
	}
	return out
}

// projectLockfiles finds the lockfile each of a project's manifests actually resolves
// into, by walking from dir up to the workspace root and taking the first candidate
// that exists. Results are workspace-relative, deduplicated, in the order found.
//
// The WALK is the point, and it is why a lockfile cannot be declared the way a manifest
// is. pnpm, npm, yarn and cargo workspaces hoist ONE lockfile to the workspace root to
// serve many manifests, so a member project has a package.json or Cargo.toml and no
// lock beside it. Looking only in dir would report nothing for exactly the monorepo
// layouts magus exists to run, and report it silently.
//
// Which is also why the sibling case proves nothing on its own: this repo happens to
// keep a lockfile next to every package.json (console/, docs/, evals/,
// libs/textsearch/), so a dir-only implementation passes here and fails in the field.
// The test fixture covers a hoisted workspace for that reason.
//
// Unlike Manifests, these are workspace-relative rather than bare names: a bare
// "pnpm-lock.yaml" cannot say WHICH directory won the walk, and that is the only
// interesting thing this function determines.
func projectLockfiles(manifests []spells.Manifest, dir, root string) []string {
	if dir == "" || root == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range manifests {
		found, ok := findNearestLock(m.LockCandidates, dir, root)
		if !ok || seen[found] {
			continue
		}
		seen[found] = true
		out = append(out, found)
	}
	return out
}

// findNearestLock walks dir and each ancestor up to and including root, returning the
// first candidate found, as a root-relative slash path. A dir outside root yields no
// hit rather than walking to the filesystem root.
//
// The walk is the OUTER loop and the candidates the inner one, which is the whole
// subtlety: proximity outranks declared order. A project holding its own yarn.lock
// inside a workspace whose root holds a pnpm-lock.yaml resolves to ITS yarn.lock, even
// though pnpm-lock.yaml is declared first, because the candidate list is an
// alternation over package managers, not a preference between them, and the nearer file
// is the one the project's own package manager wrote. Candidate order only breaks ties
// within a single directory, which is a layout that should not exist anyway (two
// package managers, one project).
func findNearestLock(candidates []string, dir, root string) (string, bool) {
	if len(candidates) == 0 {
		return "", false
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	for cur := dir; ; cur = filepath.Dir(cur) {
		for _, name := range candidates {
			if _, err := os.Stat(filepath.Join(cur, name)); err != nil {
				continue
			}
			hit, err := filepath.Rel(root, filepath.Join(cur, name))
			if err != nil {
				return "", false
			}
			return filepath.ToSlash(hit), true
		}
		if cur == root {
			return "", false
		}
		if parent := filepath.Dir(cur); parent == cur {
			return "", false
		}
	}
}

// ListProjects returns the project inventory of the workspace.
func (m *Magus) ListProjects(ctx context.Context) (types.ProjectsOutput, error) {
	all := m.ws.All()
	entries := make([]types.ProjectEntry, 0, len(all))
	for i, p := range all {
		if ctx.Err() != nil {
			return types.ProjectsOutput{}, describeCancelled(ctx, "projects", i, len(all))
		}
		entries = append(entries, projectEntry(p, m.ws.Root))
	}
	return types.ProjectsOutput{
		Definition: types.ProjectDefinition,
		Workspace:  m.ws.Root,
		Count:      len(entries),
		Projects:   entries,
	}, nil
}

// Workspace returns the single-entry view of m's workspace. A *Magus is always
// exactly one workspace; the CLI's `describe workspaces` merges these across the
// server's declared roots when server.workspaces is set.
func (m *Magus) Workspace(ctx context.Context, cfg types.WorkspaceConfig) (types.WorkspaceEntry, error) {
	// No per-project walk here (only a length read), so there is nothing to name a
	// done/total against; describeCancelled reads awkwardly with both pinned at 0,
	// so this wraps ctx.Err() directly instead of going through the helper.
	if err := ctx.Err(); err != nil {
		return types.WorkspaceEntry{}, fmt.Errorf("describe workspaces: %w", err)
	}
	return types.WorkspaceEntry{
		Root:         m.ws.Root,
		VCSBaseRef:   m.ws.VCSOptions.BaseRef,
		CacheDir:     cfg.CacheDir,
		Concurrency:  cfg.Concurrency,
		ProjectCount: len(m.ws.All()),
		Workspaces:   append([]types.ListedWorkspace(nil), m.ws.Workspaces...),
	}, nil
}

// EvaluateTarget returns the fully-evaluated dispatch plan for t. Like every other
// Inspector method, a cancelled ctx is reported as an error rather than truncating
// the plan silently: a partial dispatch plan is exactly the misleading result
// describeCancelled exists to prevent.
func (m *Magus) EvaluateTarget(ctx context.Context, t types.Target) ([]types.EvaluatedTarget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	expanded, err := m.ExpandPath(t)
	if err != nil {
		return nil, err
	}

	entries := make([]types.EvaluatedTarget, 0, len(expanded))
	for i, et := range expanded {
		if err := ctx.Err(); err != nil {
			return nil, describeCancelled(ctx, "target", i, len(expanded))
		}
		p := m.Get(et.Path)
		if p == nil {
			continue
		}
		// buildStep, not baseStep: this entry describes ONE target, and baseStep
		// carries only the project-wide globs. A target's own ctx.writesFiles (and
		// ctx.readsFiles) were therefore missing from its own description (`magus
		// describe target index-generate` reported no outputs while the target
		// declares MAGUS.md), so the described plan disagreed with the plan the
		// cache actually keys and snapshots.
		step := m.buildStep(p, et.Name)
		m.applyArgs(&step, p, et.Name, project.ExtraArgs(ctx))

		spellEntries := make([]types.EvaluatedSpell, 0, len(p.ResolvedSpells))
		charmSet := map[string]struct{}{}
		for _, s := range p.ResolvedSpells {
			se := types.EvaluatedSpell{
				Name:          s.Name(),
				TargetSources: s.TargetSources()[et.Name],
			}
			for _, c := range s.Charms(et.Name) {
				charmSet[c] = struct{}{}
			}
			// Render the fork command with the requested charms applied, so
			// `magus describe target lint:rw` previews exactly what would run. A
			// well-formed charm patch that does not apply to this op's argv is a
			// silent no-op at render time, so surface it (MGS6001) rather than
			// omitting the command line without explanation.
			cmd, static := s.Command(et.Name)
			if static {
				args, err := cmd.PreviewArgs(t.Charms)
				if err != nil {
					return nil, types.DiagnosticErrorf(types.CharmPatchInvalid,
						"target %q in project %q: charm(s) %v do not apply to spell %q's command (%v)",
						et.Name, et.Path, t.Charms, s.Name(), err)
				}
				se.Command = append([]string{cmd.Bin}, args...)
			}
			// A service target is described, not just rendered: surface its readiness
			// probe, stop command, idle window, and fingerprint so the supervision plan
			// is visible before the service ever starts.
			if view, sok := s.ServiceView(et.Name); sok {
				se.Service = view
			}
			// Attach the per-charm application trace (base -> +charm -> +charm) when
			// charms are active and actually reshape the command, so `--explain` can
			// render the RFC 6902 patch as a legible before/after. A trace with only
			// the base step (no active charm touched this spell) is left off.
			if static && len(t.Charms) > 0 {
				if steps, err := cmd.Explain(t.Charms); err == nil && len(steps) > 1 {
					se.CharmTrace = steps
				}
				// Two active charms that edit the same argument silently override one
				// another; surface the loser here so a preview catches the mistake
				// before a run does.
				if conflicts, err := cmd.Conflicts(t.Charms); err == nil && len(conflicts) > 0 {
					se.Conflicts = conflicts
				}
			}
			spellEntries = append(spellEntries, se)
		}
		var charms []string
		for c := range charmSet {
			charms = append(charms, c)
		}
		slices.Sort(charms)

		entry := types.EvaluatedTarget{
			Project:   et.Path,
			Target:    et.Name,
			Dir:       p.Dir,
			Sources:   types.GlobStrings(step.Sources),
			Outputs:   types.GlobStrings(step.Outputs),
			Chain:     invokedChain(p.TargetChains[et.Name], project.ExtraArgs(ctx)),
			BeforeKey: step.BeforeKey,
			DependsOn: p.DependsOn,
			Charms:    charms,
			Spells:    spellEntries,
		}
		if pol, ok := p.TargetPolicies[et.Name]; ok {
			entry.Policy = &pol
		}
		entries = append(entries, entry)
	}

	return entries, nil
}

// applyArgs keys step on the args after `--` and runs before its key only the skip_cache
// members the body reaches with them. buildStep takes the chain a run without args runs.
// The members keep their own keys: args never reach a ctx.needs member.
func (m *Magus) applyArgs(step *cache.Step, p *types.Project, target string, args []string) {
	step.ExtraArgs = args
	if len(args) > 0 && !step.NoCache && len(findInstallOps(p, target)) == 0 {
		step.BeforeKey = types.BeforeKey(p, target, m.Get, args...)
	}
}

// invokedChain is the steps of chain a run with args reaches.
func invokedChain(chain []types.ChainStep, args []string) []types.ChainStep {
	return slices.DeleteFunc(slices.Clone(chain), func(s types.ChainStep) bool { return !s.Runs(args) })
}

// EvaluateProjects returns the fully-evaluated project inventory. ctx bounds the
// walk so a large workspace's introspection stays cancellable.
func (m *Magus) EvaluateProjects(ctx context.Context) (types.EvaluatedProjectsOutput, error) {
	all := m.ws.All()
	entries := make([]types.EvaluatedProject, 0, len(all))
	for i, p := range all {
		if ctx.Err() != nil {
			return types.EvaluatedProjectsOutput{}, describeCancelled(ctx, "evaluated projects", i, len(all))
		}
		step := m.baseStep(p)

		spellEntries := make([]types.EvaluatedSpell, 0, len(p.ResolvedSpells))
		for _, s := range p.ResolvedSpells {
			spellEntries = append(spellEntries, types.EvaluatedSpell{Name: s.Name()})
		}

		// The embedded ProjectEntry carries the same declared facts ListProjects
		// builds (Name and Spell included, the bug this fixes) except Sources and
		// Outputs, which are overwritten with the RESOLVED, workspace-rooted globs
		// baseStep computes (see the field comment on ProjectEntry.Sources).
		pe := projectEntry(p, m.ws.Root)
		pe.Sources = types.GlobStrings(step.Sources)
		pe.Outputs = types.GlobStrings(step.Outputs)

		entry := types.EvaluatedProject{ProjectEntry: pe, ResolvedSpells: spellEntries}
		if len(p.TargetPolicies) > 0 {
			entry.TargetPolicies = p.TargetPolicies
		}
		entries = append(entries, entry)
	}
	return types.EvaluatedProjectsOutput{
		Definition: types.ProjectDefinition,
		Workspace:  m.ws.Root,
		Count:      len(entries),
		Projects:   entries,
	}, nil
}

func appendUniq(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// ClassifyFiles classifies workspace-relative paths against every project's
// declared source and output globs (the same workspace-rooted globs baseStep
// feeds the cache), plus directory containment for ownership, and reports each
// matching declaration individually (FileEntry.Claims) with the target that made
// it. The classification is pure declaration lookup (no target evaluation, no
// VCS except for the paths magus itself maintains), so it is cheap enough to run over a
// whole dirty tree; the one filesystem call per path is the Lstat behind
// FileEntry.Exists, which is what separates a declared-but-absent path from a
// declared-and-present one. An absolute path is
// re-rooted onto the workspace; a path that resolves outside it is classified
// against nothing, because every glob here is rooted at this workspace.
// ctx bounds the walk so classifying a large path list stays cancellable.
func (m *Magus) ClassifyFiles(ctx context.Context, paths []string) ([]types.FileEntry, error) {
	all := m.ws.All()
	// Longest project path first, so nested projects claim ownership before ".".
	owners := slices.Clone(all)
	slices.SortFunc(owners, func(a, b *types.Project) int {
		if c := cmp.Compare(len(b.Path), len(a.Path)); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})

	// Rooted once here: rooting cleans and formats each glob, too costly per file.
	decls := make([]projectDecls, len(all))
	for i, p := range all {
		decls[i] = rootDecls(p, m.baseStep(p).Sources)
	}

	entries := make([]types.FileEntry, 0, len(paths))
	for i, raw := range paths {
		if ctx.Err() != nil {
			return nil, describeCancelled(ctx, "files", i, len(paths))
		}
		entries = append(entries, m.describeFile(ctx, raw, decls, owners))
	}
	return entries, nil
}

func (m *Magus) describeFile(ctx context.Context, raw string, decls []projectDecls, owners []*types.Project) types.FileEntry {
	path, _ := file.NormalizeWorkspacePath(raw, m.ws.Root)
	path = filepath.ToSlash(path)
	// NormalizeWorkspacePath hands its input back unchanged when it cannot place the
	// path inside root, so a still-absolute or still-escaping result names a file in
	// some other tree. It gets no classification: every glob here is rooted at this
	// workspace, and "**/*.go" happily matches another checkout's path, which is how
	// a fabricated absolute path came back owned by "." and declared a Go source.
	if filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") {
		return types.FileEntry{
			Path:   path,
			Role:   "unclaimed",
			Exists: fileExists(filepath.FromSlash(path)),
			Hint:   fmt.Sprintf("resolves outside this workspace (%s): no project here can declare it, so none of magus's answers about this workspace apply to it", m.ws.Root),
		}
	}

	entry := types.FileEntry{
		Path:   path,
		Role:   "unclaimed",
		Exists: fileExists(filepath.Join(m.ws.Root, filepath.FromSlash(path))),
	}
	for _, p := range owners {
		if p.Path == "." || path == p.Path || strings.HasPrefix(path, p.Path+"/") {
			entry.Project = p.Path
			entry.DependsOn = slices.Clone(p.DependsOn)
			break
		}
	}
	for _, d := range decls {
		claims := matchedClaims(d, path)
		entry.Claims = append(entry.Claims, claims...)
		if types.MatchGlobs(d.outputs, path) {
			entry.OutputOf = append(entry.OutputOf, d.project)
		}
		// A source claim covers per-target ctx.readsFiles too, for the same reason
		// outputs fold in per-target ctx.writesFiles: baseStep is the project-wide
		// baseline, so a file a target declares only in its own body was invisible here.
		//
		// Not cosmetic: `magus vcs ls-files` asks by PROJECT identity whether a drifted
		// output has a dirty declared input behind it. A source declared only through
		// a cross-project read reported source_of=["."] alone, so its regenerated
		// output was called MGS4005 environmental drift: a staging check telling you
		// not to commit your own change is one people learn to override.
		//
		// Cross-project refs are KEPT here, unlike AllOutputs which drops them: the
		// ownership rule inverts, because writing into another tree makes that project
		// the owner, while READING one is a fact about THIS project's footprint.
		if slices.ContainsFunc(claims, func(c types.FileClaim) bool { return c.Role == "source" }) {
			entry.SourceOf = append(entry.SourceOf, d.project)
		}
	}

	// A path that is not on disk and is claimed as a source only by wildcard globs is a guess at
	// a name, not a declared file: calling it a source sent a worker to edit the real file one
	// directory over (a lease on docs/site/x.lock matched only **/*.lock). An exact declaration
	// names the path, so it stays a source whether or not it exists yet.
	absentByGlob := !entry.Exists && len(entry.SourceOf) > 0 && len(entry.OutputOf) == 0 &&
		!slices.ContainsFunc(entry.Claims, func(c types.FileClaim) bool { return !strings.ContainsAny(c.Glob, "*?[{") })
	if absentByGlob {
		entry.SourceOf = nil
	}

	// Only the path magus writes pays for a VCS read, and any failure to compare (no VCS,
	// not tracked yet, a torn section) leaves the declared answer standing.
	magusSectionOnly := false
	if types.IsMagusMaintained(path) {
		if res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions); err == nil && res.VCS != nil && res.Source != types.VCSSourceDisabled {
			committed, rerr := res.VCS.ReadRevisionFile(ctx, m.ws.Root, "", path)
			current, cerr := os.ReadFile(filepath.Join(m.ws.Root, filepath.FromSlash(path)))
			if rerr == nil && cerr == nil {
				magusSectionOnly, _ = vcs.ConfinedToGeneratedSection(committed, string(current))
			}
		}
	}
	const maintainedHint = "magus maintains this outside any target's globs: it invalidates no cache key, but magus wrote it and expects it committed - regenerate it rather than hand-editing, and never ignore it"
	switch {
	// First, unlike the unclaimed fallback below: a project may declare .gitattributes,
	// and then every change to it reads as a hand edit of a source. A change confined
	// to the section magus writes is not one.
	case magusSectionOnly:
		entry.Role = "maintained"
		entry.Hint = maintainedHint
	case len(entry.OutputOf) > 0:
		entry.Role = "output"
		entry.Hint = "generated: never hand-edit or read its diff; change the source of truth, regenerate (magus run generate), and commit it with the source change"
	case absentByGlob:
		entry.Hint = "absent: this path is not on disk and only wildcard globs match it, no declaration names it, so it is no source; check the spelling and the directory (a real file of that name may sit elsewhere), or declare it exactly"
	case len(entry.SourceOf) > 0:
		entry.Role = "source"
		entry.Hint = "declared source: edits invalidate the owning project's cache keys and pull it into the affected set"
	// After the declared cases, never before them: a project declaring the path is the
	// stronger claim, and maintained only refines the unclaimed default.
	case types.IsMagusMaintained(path):
		entry.Role = "maintained"
		entry.Hint = maintainedHint
	// Only an in-place edit reaches here with a claim: ctx.writesFiles([...], editsExistingSource: true) is
	// deliberately neither an output nor a project-wide source, so the role stays
	// unclaimed, but the default hint below says no project declares the path, and
	// that sentence would send someone to ignore a file a target rewrites.
	case len(entry.Claims) > 0:
		entry.Hint = "no declared glob matches, but a target edits it in place (ctx.writesFiles with editsExistingSource: true): magus neither replays nor cleans it, and the claims below name the target that rewrites it"
	default:
		entry.Hint = "no project declares this path: it invalidates no cache key, but directory containment still seeds its owning project into the affected set, so touching it reruns work; declare it, or ignore it deliberately"
	}
	return entry
}

// fileExists reports whether p names an entry on disk. Lstat, not Stat: a broken
// symlink is a file the tree has, and reporting it absent would send the caller
// looking for a typo instead of at the link.
func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// projectDecls is one project's declarations rooted at the workspace.
type projectDecls struct {
	project string
	// claims is in the order they are reported. Repeats are kept: copies of one
	// pattern can differ in exclusions, so only a path says which of them matches.
	claims []declaredGlob
	// outputs is what lands in this tree, whoever declared it.
	outputs []types.Glob
}

type declaredGlob struct {
	target, role string
	glob         types.Glob
}

// rootDecls collects p's claimable declarations: the project-wide output globs and
// the source globs the cache step already rooted (magusfiles included), plus the
// per-target ctx.writesFiles, ctx.readsFiles, and editsExistingSource refs, each
// rooted at the project its glob is relative to and attributed to the target that
// declared it.
//
// The claims deliberately do NOT read p.InboundOutputs. An inbound glob is another
// project's ctx.writesFiles ref re-filed on the tree it lands in, and the caller
// walks every project, so reading it here would report one declaration twice: the
// second time without the target name that makes it actionable.
func rootDecls(p *types.Project, sources []types.Glob) projectDecls {
	d := projectDecls{project: p.Path}
	add := func(target, role string, glob types.Glob) {
		d.claims = append(d.claims, declaredGlob{target: target, role: role, glob: glob})
	}
	for _, glob := range p.Outputs {
		add("", "output", glob.Root(p.Path))
	}
	for _, t := range slices.Sorted(maps.Keys(p.TargetOutputs)) {
		for _, ref := range p.TargetOutputs[t] {
			add(t, "output", ref.Rooted(p.Path))
		}
	}
	for _, glob := range sources {
		add("", "source", glob)
	}
	for _, t := range slices.Sorted(maps.Keys(p.TargetInputs)) {
		for _, ref := range p.TargetInputs[t] {
			add(t, "source", ref.Rooted(p.Path))
		}
	}
	for _, t := range slices.Sorted(maps.Keys(p.TargetUpdates)) {
		for _, ref := range p.TargetUpdates[t] {
			add(t, "update", ref.Rooted(p.Path))
		}
	}
	// AllOutputs, not the cache step's outputs: the cache view is scoped to one
	// target's project-wide globs, so a file declared only by a per-target
	// ctx.writesFiles (the root MAGUS.md) or written in by another project would
	// report as a hand-editable source. This is the "what lands in this tree"
	// question, the same one clean and the merge driver ask.
	for _, glob := range p.AllOutputs() {
		d.outputs = append(d.outputs, glob.Root(p.Path))
	}
	return d
}

// matchedClaims returns every declaration in d that names path, one per target, role
// and pattern.
func matchedClaims(d projectDecls, path string) []types.FileClaim {
	var out []types.FileClaim
	for _, c := range d.claims {
		// A glob claims the path only when its own exclusions leave it in.
		if !c.glob.Match(path) {
			continue
		}
		repeat := slices.ContainsFunc(out, func(have types.FileClaim) bool {
			return have.Target == c.target && have.Role == c.role && have.Glob == c.glob.Pattern
		})
		if !repeat {
			out = append(out, types.FileClaim{Project: d.project, Target: c.target, Role: c.role, Glob: c.glob.Pattern})
		}
	}
	return out
}

// mergeSpellUses folds add into have by spell. A project can load several magusfile
// sources, so one target's ops can arrive split across them.
func mergeSpellUses(have, add []types.TargetSpellUse) []types.TargetSpellUse {
	for _, u := range add {
		i := slices.IndexFunc(have, func(e types.TargetSpellUse) bool { return e.Spell == u.Spell })
		if i < 0 {
			have = append(have, u)
			continue
		}
		for _, op := range u.Ops {
			if !slices.Contains(have[i].Ops, op) {
				have[i].Ops = append(have[i].Ops, op)
			}
		}
	}
	return have
}

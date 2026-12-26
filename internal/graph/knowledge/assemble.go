package knowledge

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/readlog"
	"github.com/egladman/magus/types"
)

// Assembly is composition, not analysis: it maps machinery magus already owns
// (the static magusfile extraction behind TargetGraph, the spell/module/
// diagnostic registries) onto knowledge nodes and edges. No execution, no LLM.
// Every Phase 1 edge is EXTRACTED with score 1.0.

// registryShardName is the logical name of the singleton shard holding
// workspace-independent, compiled-in entities (spells, ops, modules, methods,
// diagnostics). The leading "@" keeps it from colliding with any project path.
const registryShardName = "@registry"

// Inputs are the already-gathered describe outputs the assembler composes. The
// caller (the CLI/composition root) fetches these from the workspace so that
// internal/graph/knowledge depends only on types; it never reaches into the registry,
// host, or spell packages itself.
type Inputs struct {
	Graph       types.TargetGraphOutput // TargetGraph(): projects, targets, deps, charms, spell ops
	Spells      []types.Spell           // ListSpells(): spell + op nodes
	Modules     []types.ModuleEntry     // host modules, each with Methods populated
	Diagnostics []types.DiagnosticCode  // AllDiagnosticCodes(), then the workspace's own
	// DiagnosticDocs resolves each code's url attr, the workspace's codes included.
	DiagnosticDocs types.DiagnosticDocs
	// Layers is every project's magus.project "layers", joined by unionLayers; Build fills it.
	Layers map[string]string
	// Root is the absolute workspace root, used by the docs and buzz-source
	// extractors to scan the filesystem. Empty disables those extractors (the
	// store tests build from synthetic Inputs with no tree to scan).
	Root string
	// Runtime carries diagnostics fired during prior runs, read from the local
	// runtime records. It is the ONLY non-deterministic input: derived from run
	// history, not workspace sources, so it lands in an isolated @runtime shard
	// that is excluded from remote export and skippable at load.
	Runtime []types.DiagnosticEvent
	// Timings carries observed per-target run cost (p75 duration, cache hit rate)
	// from the local timing history. Like Runtime it is non-deterministic and lands
	// in the @runtime shard; it annotates existing target nodes rather than adding
	// edges.
	Timings []types.KnowledgeTiming
	// OutputRefs carries each target's most recent captured-output reference from the
	// local output store. Like Timings it is non-deterministic and lands in the @runtime
	// shard, folding last_output_ref / last_run_ok attrs onto existing target nodes rather
	// than adding edges: the query -> target -> last output two-hop.
	OutputRefs []types.KnowledgeOutputRef
	// Symbols maps a project path to the code symbols ingested from its SCIP index
	// (empty unless the project declares one in config). Each becomes a per-project
	// @symbols shard: deterministic, so remote-shareable like the other extracted
	// shards, and destined for lazy loading (it can dwarf the domain graph).
	Symbols map[string][]types.KnowledgeSymbol
	// Indexes are the symbol indexes the workspace declares, as resolved from its evaluated
	// projects and spells. They are recorded on the manifest (see manifest.Indexes), not
	// assembled into any shard: a read answered by the fast stamps has no evaluated
	// workspace to resolve them from, and reads them back from there instead. nil leaves
	// the manifest's record as it was.
	Indexes []SymbolIndexDeclaration
	// Reads is what the evaluation these inputs come from read beyond the tree (see
	// manifest.Reads), recorded with the shards so the next read's fast domain stamp folds
	// the same inputs. nil leaves the manifest's record as it was.
	Reads *readlog.Reads
	// TargetPolicies is what the evaluated workspace declares as target policy, recorded on the
	// manifest (see manifest.TargetPolicies) the way Indexes is and assembled into no shard. An
	// index that lists no project leaves the manifest's record as it was: it is what a
	// gather with no evaluated workspace to resolve one from leaves it as.
	TargetPolicies types.TargetPolicyIndex
	// Packages maps a project path to the third-party dependencies its manifest
	// declares, at the versions that manifest resolves to. They merge into the single
	// @packages shard rather than one per project, because a package node is shared
	// between the projects that require it; see packagesShardName. Deterministic, so
	// remote-shareable like the other extracted shards.
	Packages map[string][]types.KnowledgePackage
	// ManifestFiles are the workspace-relative manifests and lock files
	// ManifestFiles names, each a file node.
	ManifestFiles []string
	// VCS carries per-file git history metadata (empty unless knowledge.vcs.enabled and
	// the workspace is a git repo). It folds onto existing file nodes in the @vcs shard
	// as attrs: deterministic per commit, so remote-shareable.
	VCS []types.KnowledgeVCS
	// CoChanges are file pairs that changed in the same commits, from the same scan as VCS.
	// They become `co_changes` edges in the @vcs shard.
	CoChanges []types.KnowledgeCoChange
	// DeclaredSpells is the set of spell names some project declares in its magusfile
	// `spells:` list (the union over projects). It lets the orphan lens tell a genuinely
	// dead spell (declared here, nothing runs it) from a compiled-in builtin that is
	// merely available and unused; only declared spells are orphan candidates.
	DeclaredSpells map[string]bool
	// VCSAuthorship includes the author nodes + authored edges in the @vcs shard
	// (knowledge.vcs.authorship, default on). False keeps only the per-file vcs_* attrs.
	VCSAuthorship bool
	// NotesPath is the workspace-relative directory holding human-authored notes
	// (knowledge.notes.path), empty when the workspace declares none. It is not a source
	// of nodes here; it EXCLUDES one: the docs walk indexes every .md in the tree, so
	// without this a notes store becomes kind:doc nodes and stops being distinguishable
	// from documentation.
	NotesPath string
	// Commands is the CLI's root command. A doc's `magus <cmd>` is judged against its
	// children and global flags; left zero, the docs shard judges no command and
	// records one unjudged ref instead.
	Commands types.CommandTree
	// Notes carries the workspace's human-authored notes with their anchors already
	// resolved to node IDs (empty unless knowledge.notes.path is declared). Committed to
	// the repo, so deterministic and remote-shareable.
	Notes []types.KnowledgeNote
	// PrivateNotes are the reader's own notes (knowledge.notes.personal), which may live
	// outside any repository. Same shape and same anchors as Notes; different trust, and a
	// shard that is never remote-exported.
	PrivateNotes []types.KnowledgeNote
	// Coverage carries per-file statement coverage parsed from the local Go coverage
	// profile (empty unless a profile is present). Like Runtime/Timings it is observed,
	// not extracted, so it lands in the isolated @coverage shard, folding a coverage
	// ratio onto the file (and, via SCIP def lines, symbol) nodes rather than churning
	// the deterministic @symbols shards it annotates.
	Coverage []FileCoverage
	// CoverageGaps lists directories whose functions Coverage omits. With a
	// profile present, any entry fails the build.
	CoverageGaps []string
	// AgentContacts carries the agent-session events `magus session load` folded into the
	// per-repo session store, reduced to the path contacts the @session overlay counts.
	// Observed and machine-local like Coverage, and lazily loaded for the same reason:
	// the file nodes it annotates are the symbol shards'. Empty on a workspace that has
	// never loaded a transcript, which is the default.
	AgentContacts []AgentContact
	// Tree is the walk of Root the stamps were computed from, reused by every tree scan the
	// domain build runs. Nil walks Root afresh.
	Tree *TreeWalk
	// Extra is, per class, the workspace files the gatherer read for that class outside the
	// tree walk, such as a source file a SCIP index points into an unwalked directory. The
	// store records them so the caller can fold them into the class's next stamp.
	Extra map[ShardClass][]string

	// storedPathIDs are the file and dir node IDs of the stored shards a partial build
	// leaves in place, which the @session overlay must still resolve against.
	storedPathIDs map[string]bool
}

// Shard is a named, independently-fingerprinted slice of the graph: one per
// project (its magusfile-derived nodes) plus the singleton registry shard.
// Shards are authoritative on disk; the merged graph is assembled in memory.
type Shard struct {
	Name  string
	Nodes []types.KnowledgeNode
	Edges []types.KnowledgeEdge

	// Dropped counts inputs the assembler could not attach to any node, so an overlay
	// that resolved nothing is legible instead of silently empty. It is DIAGNOSTIC, not
	// content: fingerprintShardContent never reads it, so it cannot make an unchanged
	// shard look dirty. Sync logs it; only @session sets it today.
	Dropped int

	// Err is a declaration the assembler refuses to index, such as an unknown marker
	// family. Build fails on it; like Dropped it is never fingerprinted.
	Err error

	// Text maps a node id to the prose the lexical index reads for it, such as a doc
	// section's body. It never rides on a node, so explain, export and loading the graph
	// never pay for it; the store keeps it in the shard's lexical sidecar. Like Dropped it
	// is never fingerprinted, so the sidecar carries its own digest.
	Text map[string]string `json:"-"`

	// canonical marks Nodes and Edges as already deduplicated and sorted the way a merge
	// into a fresh Graph leaves them, so fingerprinting and writing can skip that merge.
	canonical bool
}

// canonicalContent returns the shard's nodes and edges deduplicated and in canonical
// order, merging them through a scratch graph unless the shard already holds them so.
func (sh Shard) canonicalContent() ([]types.KnowledgeNode, []types.KnowledgeEdge) {
	if sh.canonical {
		return sh.Nodes, sh.Edges
	}
	g := NewGraph()
	g.Merge(sh.Nodes, sh.Edges)
	return g.Nodes(), g.Edges()
}

// AssembleShards builds every shard from the gathered inputs: the registry shard
// plus one per project in the graph. Order is registry first, then projects in
// their TargetGraph order.
func AssembleShards(in Inputs) []Shard {
	return AssembleClasses(in, AllClasses)
}

// AssembleClasses builds the shards of the given classes only, reading only the inputs
// those classes read: a domain build never touches Symbols, and a symbols build never
// walks the tree. The @session overlay resolves against every class's nodes, so a build
// that reassembles it without the others takes their node IDs from in.storedPathIDs.
func AssembleClasses(in Inputs, classes []ShardClass) []Shard {
	var shards []Shard
	if slices.Contains(classes, ClassDomain) {
		shards = append(shards, assembleDomain(in)...)
	}
	// The runtime shard carries both non-deterministic inputs: emits edges from
	// prior diagnostics and timing attrs on existing targets. Timings are filtered
	// to targets that actually exist so stale history never conjures a phantom node.
	if slices.Contains(classes, ClassRuntime) {
		if r := assembleRuntime(in.Runtime, in.Timings, in.OutputRefs, knownTargetIDs(in.Graph)); len(r.Edges) > 0 || len(r.Nodes) > 0 {
			shards = append(shards, r)
		}
	}
	if slices.Contains(classes, ClassSymbols) {
		shards = append(shards, assembleSymbolClass(in)...)
	}
	// The observed coverage overlay: a single isolated shard folding a coverage ratio
	// onto the file/symbol nodes above. Lazily loaded (its targets are), so an empty
	// shard is dropped rather than persisted.
	if slices.Contains(classes, ClassCoverage) {
		if len(in.Coverage) > 0 && len(in.CoverageGaps) > 0 {
			shards = append(shards, Shard{Name: coverageShardName, Err: coverageGapError(in.CoverageGaps)})
		} else if c := assembleCoverage(in.Coverage, in.Symbols); len(c.Nodes) > 0 {
			shards = append(shards, c)
		}
	}
	// The agent-contact overlay runs last because it resolves against nodes rather than
	// paths: a file node minted by a symbols shard and a dir node minted by that shard's
	// own roll-up are both targets it must be able to see, or it would drop them as
	// unresolved. Computing the known set is gated on there being contacts at all, so a
	// workspace that never loaded a transcript pays nothing.
	if slices.Contains(classes, ClassSession) && len(in.AgentContacts) > 0 {
		known := knownNodeIDs(shards, in.Graph)
		for id := range in.storedPathIDs {
			known[id] = true
		}
		if sess := assembleSession(in.AgentContacts, known); len(sess.Nodes) > 0 || sess.Dropped > 0 {
			shards = append(shards, sess)
		}
	}
	return shards
}

// assembleSymbolClass builds the @symbols shards of every project that declared an index,
// in sorted project order, each project carrying its own dir roll-up and I/O edges. Those
// come from the project's own file nodes alone, never from the domain shards, so a symbols
// build needs nothing the domain build produced. Each project's shard is then split by
// defining directory (splitSymbolShard).
func assembleSymbolClass(in Inputs) []Shard {
	shards := assembleSymbolShards(in.Symbols, in.Graph.Projects)
	if len(shards) == 0 {
		return nil
	}
	churnByPath := make(map[string]int, len(in.VCS))
	for _, e := range in.VCS {
		churnByPath[e.Path] = e.Commits
	}
	for i, sh := range shards {
		own := map[string]string{}
		for _, n := range sh.Nodes {
			if n.Kind == types.KindFile {
				own[n.Source] = n.ID
			}
		}
		if a := assembleDirs(in.Graph.Projects, slices.Sorted(maps.Keys(own)), churnByPath); len(a.Nodes) > 0 {
			shards[i].Nodes = append(shards[i].Nodes, a.Nodes...)
		}
		if io := assembleIO(in.Graph.Projects, own); len(io.Edges) > 0 {
			shards[i].Edges = append(shards[i].Edges, io.Edges...)
		}
		shards[i].Edges = append(shards[i].Edges, splitEdges(sh.Nodes, sh.Edges)...)
	}
	var out []Shard
	for _, sh := range shards {
		out = append(out, splitSymbolShard(symbolsShardProject(sh.Name), sh)...)
	}
	return out
}

// assembleDomain builds the domain class: the registry, one shard per project, and every
// shard read off the working tree, its history and its manifests.
func assembleDomain(in Inputs) []Shard {
	shards := make([]Shard, 0, len(in.Graph.Projects)+3)
	shards = append(shards, assembleRegistry(in))
	for _, p := range in.Graph.Projects {
		shards = append(shards, assembleProject(p))
	}
	// The path-bearing nodes CODEOWNERS is matched against: every project, plus buzz
	// files once that shard is built below. Projects are known up front from the graph.
	owned := make([]ownedNode, 0, len(in.Graph.Projects))
	for _, p := range in.Graph.Projects {
		owned = append(owned, ownedNode{ID: projectID(p.Path), Path: p.Path})
	}
	// Docs and buzz-source extraction scan the filesystem, so they run only when a
	// workspace root is set (synthetic-Inputs tests leave it empty). Empty shards
	// are dropped so no empty files are persisted.
	// pathToNode maps a workspace-relative path to the file/doc node sitting at it, so the
	// I/O pass can resolve each target's output/input globs to the nodes they produce or
	// consume. Populated as the path-bearing shards (docs, buzz) are built. A SCIP index
	// contributes nothing here: it is CACHE state, not source, living under the gitignored
	// cache dir on machines that ran the scip op, so anything it added would make a
	// committed, drift-gated artifact vary with whether a developer had built one.
	pathToNode := map[string]string{}
	// The doc shard's nodes double as the citation resolver's index (a URL is one of this
	// workspace's own pages only when the graph holds that page), so they outlive the
	// block below.
	var docNodes []types.KnowledgeNode
	var docCites docCitations
	if in.Root != "" {
		tree := in.Tree
		if tree == nil {
			tree = WalkTree(in.Root)
		}
		if d, cites := assembleDocsIn(tree, in.Spells, in.Graph.Projects, in.NotesPath, in.Commands); len(d.Nodes) > 0 {
			for _, n := range d.Nodes {
				pathToNode[n.Source] = n.ID
			}
			docNodes, docCites = d.Nodes, cites
			shards = append(shards, d)
		}
		fileNodePaths := map[string]bool{}
		shards = append(shards, assembleTracked(tree))
		if b := assembleBuzzIn(tree); len(b.Nodes) > 0 {
			for _, n := range b.Nodes {
				if n.Kind != types.KindFile {
					continue
				}
				owned = append(owned, ownedNode{ID: n.ID, Path: n.Source})
				fileNodePaths[n.Source] = true
				pathToNode[n.Source] = n.ID
				// Link each source file to the project that owns it. Without this a file
				// (and any symbol defined in it) reaches only its functions and imports,
				// never up to its project or the workspace. Edges added before the shard
				// is appended, since a Shard is stored by value.
				if owner, ok := owningProjectPath(n.Source, in.Graph.Projects); ok {
					dn, de := containsChain(owner, n.Source, n.ID)
					b.Nodes = append(b.Nodes, dn...)
					b.Edges = append(b.Edges, de...)
				}
			}
			shards = append(shards, b)
		}
		if m := assembleManifestFiles(in.Root, in.ManifestFiles, in.Graph.Projects); len(m.Nodes) > 0 {
			for _, n := range m.Nodes {
				if n.Kind == types.KindFile {
					owned = append(owned, ownedNode{ID: n.ID, Path: n.Source})
					fileNodePaths[n.Source] = true
					pathToNode[n.Source] = n.ID
				}
			}
			shards = append(shards, m)
		}
		// Citations run after both prose and buzz sources are known: the resolver needs the
		// doc and section nodes to cross-link against, and it mints its own file and dir
		// nodes for the paths neither shard covers (Go sources have none in the default
		// graph), so its edges never outlive their endpoints.
		if l := assembleLinksIn(tree, in.Graph.Projects, newDocIndex(docNodes), docCites); len(l.Edges) > 0 {
			shards = append(shards, l)
		}
		// Markers resolve a diagram id against the doc shard's pages and sections, so they
		// run once those are known.
		var docPages []string
		for _, n := range docNodes {
			if n.Kind == types.KindDoc {
				docPages = append(docPages, n.Source)
			}
		}
		if m := assembleMarkers(tree, in.Graph.Projects, docPages, newDocIndex(docNodes)); len(m.Nodes) > 0 || m.Err != nil {
			shards = append(shards, m)
		}
		if pd := packageDirs(tree.packageSources(), in.Graph.Projects, in.Layers); len(pd.Nodes) > 0 {
			owned = append(owned, ownedDirs(pd.Nodes)...)
			shards = append(shards, pd)
		}
		if o := assembleOwners(in.Root, owned); len(o.Edges) > 0 {
			shards = append(shards, o)
		}
		// Git history folds onto the file nodes just built; a path with no file node
		// (VCS metadata for a file the graph does not model) is dropped, no phantom.
		if v := assembleVCS(in.VCS, in.CoChanges, fileNodePaths, in.VCSAuthorship); len(v.Nodes) > 0 || len(v.Edges) > 0 {
			shards = append(shards, v)
		}
		// Notes last among the path-bearing shards: their file nodes are already present,
		// so @vcs can attribute them, and their anchors point at nodes the earlier passes
		// minted.
		known := knownNodeIDs(shards, in.Graph)
		if n := assembleNotes(in.Notes, known, sharedNotesShardName, ScopeShared); len(n.Nodes) > 0 {
			shards = append(shards, n)
		}
		// Personal notes anchor into the same workspace entities but land in their own,
		// never-exported shard; see privateNotesShardName.
		if n := assembleNotes(in.PrivateNotes, known, privateNotesShardName, ScopePrivate); len(n.Nodes) > 0 {
			shards = append(shards, n)
		}
	}
	// Third-party dependencies, read from the manifests the project shards already
	// named. One singleton shard rather than one per project, because a package node is
	// shared by every project requiring it; see packagesShardName.
	if pk := assemblePackages(in.Packages); len(pk.Nodes) > 0 {
		shards = append(shards, pk)
	}
	// The build I/O layer: produces/consumes edges from each target's declared outputs and
	// inputs to the file and doc nodes they match. Runs after the path-bearing shards so
	// every node is known; it links only existing nodes, never a phantom.
	//
	// Symbol paths never reach it: @io IS merged into the default graph while symbol file
	// nodes are not, so a declared input matching a .go file would produce an edge in the
	// default graph pointing at a node only the lazy shard holds. Measured on this
	// workspace: 138 dangling produces/consumes edges. Each symbols shard carries its own
	// (assembleSymbolClass), so the edge and its endpoint appear together or not at all.
	if io := assembleIO(in.Graph.Projects, pathToNode); len(io.Edges) > 0 {
		shards = append(shards, io)
	}
	// Directory aggregates: roll up file count, summed churn, and languages onto each
	// dir node from every path-bearing leaf. Runs last so it sees every file/doc path
	// across the shards above; its dir attrs fold onto the structural dir nodes
	// containsChain emitted in those shards.
	//
	// Symbol paths are held OUT of @dirs and aggregated into their project's @symbols
	// shard. @dirs merges into the default graph and emits a node per directory, so
	// folding symbol paths in MINTED dir nodes purely because a local SCIP index existed,
	// making the committed graph differ between a developer who had run `magus graph build`
	// and CI, which never does. A shard's contents must be visible exactly when its own
	// layer is loaded.
	if len(pathToNode) > 0 {
		churnByPath := make(map[string]int, len(in.VCS))
		for _, e := range in.VCS {
			churnByPath[e.Path] = e.Commits
		}
		if d := assembleDirs(in.Graph.Projects, slices.Sorted(maps.Keys(pathToNode)), churnByPath); len(d.Nodes) > 0 {
			shards = append(shards, d)
		}
	}
	// Prose staleness runs LAST, over the finished domain shards: it needs a doc or note
	// from one shard, its subject from another, and the git dates from the VCS input.
	// Every subject a doc or note can name is a domain node (links mints a file node for
	// each source path it cites), so the lazy shards have nothing to add. No-op when VCS
	// history is unavailable, which is the default.
	annotateProseStaleness(shards, vcsByPath(in.VCS))

	return shards
}

const manifestsShardName = "@manifests"

// ManifestFiles is every project's manifests and lock files, workspace-relative
// and sorted. The spells name them, so no language is known here.
func ManifestFiles(projects types.ProjectsOutput) []string {
	seen := map[string]bool{}
	for _, p := range projects.Projects {
		for _, m := range p.Manifests {
			seen[path.Join(p.Path, m)] = true
		}
		for _, l := range p.Lockfiles {
			seen[path.Clean(l)] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// assembleManifestFiles makes a file node for each path, contained by its
// owning project. A path that cannot be read gets none.
func assembleManifestFiles(root string, files []string, projects []types.TargetGraphProject) Shard {
	s := Shard{Name: manifestsShardName}
	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		id := fileID(rel)
		attrs := fileSizeAttrs(nil, types.CountLines(src), len(src))
		s.Nodes = append(s.Nodes, types.KnowledgeNode{ID: id, Kind: types.KindFile, Label: rel, Source: rel, Attrs: attrs})
		if owner, ok := owningProjectPath(rel, projects); ok {
			dirs, edges := containsChain(owner, rel, id)
			s.Nodes = append(s.Nodes, dirs...)
			s.Edges = append(s.Edges, edges...)
		}
	}
	return s
}

// containsChain builds the directory containment tree from a project down to a
// path-bearing leaf, returning a KindDir node per intervening directory plus the chain
// project -> topdir -> ... -> leaf. It replaces a flat project -> leaf edge so a directory
// is a first-class node, the granularity agent memory anchors to and dir-level
// coupling/churn reads against.
//
// Dir nodes and edges dedup across shards on merge. A leaf directly in the project root
// yields just project -> leaf. Paths are workspace-relative and slash-separated, so path
// (not filepath) is the right splitter regardless of host OS.
func containsChain(projectPath, leafPath, leafID string) ([]types.KnowledgeNode, []types.KnowledgeEdge) {
	// A loop precondition, not a second line of defense: every caller already gates on
	// ownership, which refuses an escaping path. It stays because the loop below is
	// unbounded upward and mints a node per iteration, so the one thing it must never be
	// handed is a path that climbs.
	if !workspaceContainsPath(leafPath) {
		return nil, nil
	}
	var dirs []string // deepest-first: the directories strictly between the project and the leaf
	for d := path.Dir(leafPath); d != "." && d != "/" && d != "" && d != projectPath; d = path.Dir(d) {
		dirs = append(dirs, d)
	}
	slices.Reverse(dirs) // chain shallow -> deep

	parent := projectID(projectPath)
	nodes := make([]types.KnowledgeNode, 0, len(dirs))
	edges := make([]types.KnowledgeEdge, 0, len(dirs)+1)
	for _, d := range dirs {
		dID := dirID(d)
		nodes = append(nodes, types.KnowledgeNode{ID: dID, Kind: types.KindDir, Label: d, Source: d})
		edges = append(edges, extractedEdge(parent, dID, types.RelationContains, d))
		parent = dID
	}
	edges = append(edges, extractedEdge(parent, leafID, types.RelationContains, leafPath))
	return nodes, edges
}

// owningProjectPath returns the path of the project that contains file: the longest
// project path that is a path-prefix of the file, or ok=false when no project claims
// it. The workspace-root project (".") owns any file not under a more specific nested
// project, so the longest-match rule keeps a file with the closest project.
func owningProjectPath(file string, projects []types.TargetGraphProject) (string, bool) {
	best, found := "", false
	for _, p := range projects {
		if !projectContainsFile(p.Path, file) {
			continue
		}
		if !found || len(p.Path) > len(best) {
			best, found = p.Path, true
		}
	}
	return best, found
}

// projectContainsFile reports whether the project at projectPath owns file. The root
// project (".") owns everything INSIDE the workspace; any other project owns a file equal
// to its path or beneath it. The trailing "/" guard stops "foo" from claiming "foobar/x".
func projectContainsFile(projectPath, file string) bool {
	if !workspaceContainsPath(file) {
		return false
	}
	return projectPath == "." || file == projectPath || strings.HasPrefix(file, projectPath+"/")
}

// workspaceContainsPath reports whether a path names something inside the workspace. It
// mirrors projectContainsFile one level up: the workspace owns a relative path that stays
// inside it, and nothing else.
//
// Every path in the graph is workspace-relative and slash-separated, so anything absolute
// or holding ".." names a location the workspace does not own. The graph is committed,
// published and shared through the remote cache, so a node reaching outside leaks a local
// machine's layout into all three.
//
// Reachable rather than theoretical: when the root project owned everything
// unconditionally, a leaf climbing upward was adopted by "." and the walk minted a node
// for every level on the way out.
func workspaceContainsPath(p string) bool {
	// Slash-only, deliberately: the graph's paths are documented slash-separated, so
	// reaching for filepath here would make an explicitly deterministic, remote-shared
	// artifact differ by host OS.
	if p == "" || p == "." || path.IsAbs(p) {
		return false
	}
	return !slices.Contains(strings.Split(p, "/"), "..")
}

// knownTargetIDs collects every target node ID the project shards will define, so
// the runtime shard can drop timings for targets no longer in any magusfile.
func knownTargetIDs(g types.TargetGraphOutput) map[string]bool {
	ids := map[string]bool{}
	for _, p := range g.Projects {
		for _, n := range p.Nodes {
			ids[targetID(p.Path, n.Name)] = true
		}
	}
	return ids
}

// assembleRegistry builds the workspace-independent shard: spell/op nodes with
// their contains edges, module/method nodes with theirs, and diagnostic nodes
// carrying their doc URL.
func assembleRegistry(in Inputs) Shard {
	var s Shard
	s.Name = registryShardName

	toolSeen := map[string]bool{}      // tool nodes minted once per registry shard
	spellToolSeen := map[string]bool{} // spell->tool edges deduped per (spell, tool)
	for _, sp := range in.Spells {
		sID := spellID(sp.Name)
		spellAttrs := map[string]string{}
		if sp.Language != "" {
			// Tag the adapter with the language it builds, so `language:go` reaches the
			// go spell alongside the Go files and symbols it governs, the same attr
			// key the file/symbol nodes carry.
			spellAttrs["language"] = sp.Language
		}
		if in.DeclaredSpells[sp.Name] {
			// A workspace project declares this spell, so an unused one is genuinely dead
			// (the orphan lens flags it); a compiled-in builtin no project declares is
			// merely available and never flagged.
			spellAttrs[attrDeclared] = "true"
		}
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:    sID,
			Kind:  types.KindSpell,
			Label: sp.Name,
			Attrs: nilIfEmpty(spellAttrs),
		})
		for _, op := range sp.Targets {
			oID := fmt.Sprintf("%s:%s:%s", types.KindOp, sp.Name, op)
			// The base argv this op runs (empty charms), when statically knowable. A
			// function-op contributes no entry, so it carries no argv and links to no
			// tool, the "not statically knowable" boundary the command kind used to draw.
			argv := sp.OpCommands[op]
			var opAttrs map[string]string
			var toolName string
			if len(argv) > 0 {
				toolName = filepath.Base(argv[0])
				opAttrs = map[string]string{
					attrArgv: strings.Join(argv, " "),
					attrTool: toolName,
				}
			}
			s.Nodes = append(s.Nodes, types.KnowledgeNode{
				ID:    oID,
				Kind:  types.KindOp,
				Label: op,
				Doc:   sp.TargetDocs[op],
				Attrs: opAttrs,
			})
			s.Edges = append(s.Edges, extractedEdge(sID, oID, types.RelationContains, ""))
			if toolName == "" {
				continue
			}
			// The tool the op runs: one node per distinct argv[0] basename, its own `tool`
			// kind (a program is an entity, not an operation). op->tool makes `explain
			// tool:go` reach every op that runs go; a target reaches its tool via target->op.
			tID := toolID(toolName)
			if !toolSeen[tID] {
				toolSeen[tID] = true
				s.Nodes = append(s.Nodes, types.KnowledgeNode{
					ID:    tID,
					Kind:  types.KindTool,
					Label: toolName,
					Attrs: map[string]string{attrTool: toolName},
				})
			}
			s.Edges = append(s.Edges, extractedEdge(oID, tID, types.RelationUses, ""))
			// The spell runs the tool too: conveys the spell<->tool relationship directly
			// (spell:go uses tool:go), so `explain tool:go` shows its ops and its spell.
			// Deduped per (spell, tool).
			if key := fmt.Sprintf("%s\x00%s", sp.Name, toolName); !spellToolSeen[key] {
				spellToolSeen[key] = true
				s.Edges = append(s.Edges, extractedEdge(sID, tID, types.RelationUses, ""))
			}
		}
	}

	for _, m := range in.Modules {
		mID := moduleID(m.Name)
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:    mID,
			Kind:  types.KindModule,
			Label: m.Name,
			Doc:   m.Doc,
		})
		for _, meth := range m.Methods {
			methID := methodID(m.Name, meth.Name)
			attrs := map[string]string{}
			if meth.Buzz != "" {
				attrs["buzz"] = meth.Buzz
			}
			s.Nodes = append(s.Nodes, types.KnowledgeNode{
				ID:    methID,
				Kind:  types.KindMethod,
				Label: fmt.Sprintf("%s.%s", m.Name, meth.Name),
				Doc:   meth.Doc,
				Attrs: nilIfEmpty(attrs),
			})
			s.Edges = append(s.Edges, extractedEdge(mID, methID, types.RelationContains, ""))
		}
	}

	for _, code := range in.Diagnostics {
		attrs := map[string]string{"url": in.DiagnosticDocs.URL(code)}
		if types.CodeOrigin(code) == types.DiagnosticOriginWorkspace {
			attrs["origin"] = string(types.DiagnosticOriginWorkspace)
		}
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:    diagnosticID(string(code)),
			Kind:  types.KindDiagnostic,
			Label: string(code),
			Attrs: attrs,
		})
	}

	return s
}

// assembleProject builds one project's shard: the project node, its targets and
// contains edges, target->target dependencies (intra- and cross-project),
// target->spell/op uses edges, charm->target references, and project->project deps.
// A target's resolved dispatch names both the spell and its operation, so explain and
// orphan analysis do not have to infer the spell through the registry containment edge.
func assembleProject(p types.TargetGraphProject) Shard {
	s := Shard{Name: p.Path}
	pID := projectID(p.Path)
	// target_count is always present, so projAttrs is never empty and needs no
	// nilIfEmpty guard (unlike the per-target attrs below, which are engine-only).
	projAttrs := map[string]string{AttrTargetCount: strconv.Itoa(len(p.Nodes))}
	if p.Engine != "" {
		projAttrs[AttrEngine] = p.Engine
	}
	// Display the resolved name, not the raw path: the workspace-root project's Path
	// is ".", which reads as a bare dot in the graph. RelPath carries the normalized
	// label (types.ProjectLabel collapses "." to the workspace name, e.g. "magus");
	// fall back to Path when it is unset (outside a repo). The ID and Source stay keyed
	// on Path so edges and source links are unaffected.
	label := p.Path
	if p.RelPath != "" {
		label = p.RelPath
	}
	s.Nodes = append(s.Nodes, types.KnowledgeNode{
		ID:     pID,
		Kind:   types.KindProject,
		Label:  label,
		Source: p.Path,
		Attrs:  projAttrs,
	})
	for _, dep := range p.DependsOn {
		s.Edges = append(s.Edges, extractedEdge(pID, projectID(dep), types.RelationDependsOn, p.Path))
	}

	for _, n := range p.Nodes {
		tID := targetID(p.Path, n.Name)
		var tAttrs map[string]string
		if p.Engine != "" {
			tAttrs = map[string]string{AttrEngine: p.Engine}
		}
		if n.Declared != "" {
			if tAttrs == nil {
				tAttrs = map[string]string{}
			}
			tAttrs[attrDeclaredAs] = n.Declared
		}
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:     tID,
			Kind:   types.KindTarget,
			Label:  n.Name,
			Doc:    n.Doc,
			Source: p.Path,
			Attrs:  tAttrs,
		})
		s.Edges = append(s.Edges, extractedEdge(pID, tID, types.RelationContains, p.Path))

		for _, dep := range n.Dependencies {
			s.Edges = append(s.Edges, extractedEdge(tID, targetID(p.Path, dep), types.RelationDependsOn, p.Path))
		}
		for _, cd := range n.CrossDependencies {
			s.Edges = append(s.Edges, extractedEdge(tID, targetID(cd.Project, cd.Target), types.RelationDependsOn, p.Path))
		}
		for _, su := range n.Spells {
			sID := spellID(su.Spell)
			// As with ops below, retain a minimal spell node for a workspace spell
			// absent from the registry shard. The registry enriches it when present.
			s.Nodes = append(s.Nodes, types.KnowledgeNode{ID: sID, Kind: types.KindSpell, Label: su.Spell})
			s.Edges = append(s.Edges, extractedEdge(tID, sID, types.RelationUses, p.Path))
			for _, op := range su.Ops {
				oID := fmt.Sprintf("%s:%s:%s", types.KindOp, su.Spell, op)
				// Emit a minimal op node too, so a target using an op the registry
				// shard did not declare (alias handle, workspace spell) never leaves
				// a dangling edge; it dedups against the registry's richer node.
				s.Nodes = append(s.Nodes, types.KnowledgeNode{ID: oID, Kind: types.KindOp, Label: op})
				s.Edges = append(s.Edges, extractedEdge(tID, oID, types.RelationUses, p.Path))
			}
		}
		for _, c := range n.Charms {
			cID := charmID(c)
			s.Nodes = append(s.Nodes, types.KnowledgeNode{ID: cID, Kind: types.KindCharm, Label: c})
			// Direction per plan: a charm references the targets that declare it, so
			// its out-degree is its fan-out (the charm-fan-out metric, later phase).
			s.Edges = append(s.Edges, extractedEdge(cID, tID, types.RelationReferences, p.Path))
		}
	}
	return s
}

// extractedEdge builds a directly-observed edge (confidence extracted, score 1.0).
func extractedEdge(source, target string, relation types.RelationID, provenance string) types.KnowledgeEdge {
	return types.KnowledgeEdge{
		Source:     source,
		Target:     target,
		Relation:   relation,
		Confidence: types.ConfidenceExtracted,
		Score:      1.0,
		Provenance: provenance,
	}
}

// inferredEdge builds a rubric-inferred edge (confidence inferred, sub-1.0 score)
// for fuzzy evidence such as an in-body doc mention or an unresolved buzz import.
func inferredEdge(source, target string, relation types.RelationID, provenance string, score float64) types.KnowledgeEdge {
	return types.KnowledgeEdge{
		Source:     source,
		Target:     target,
		Relation:   relation,
		Confidence: types.ConfidenceInferred,
		Score:      score,
		Provenance: provenance,
	}
}

// nilIfEmpty returns m, or nil when m has no entries, so an empty Attrs map
// serializes as absent (omitempty) rather than {}.
func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// The runtime shard carries the graph's non-deterministic inputs, all derived from
// local run records (see the persistence half in store.go), not workspace sources,
// so they are isolated in a dedicated @runtime shard and excluded from remote
// export: "emits" edges from a unit to each MGS code it tripped in actual runs
// ("what has this target tripped": history the static "documents" edge cannot),
// observed performance attrs (p75 duration, cache hit rate) on target nodes, and the
// last captured-output ref plus its outcome (last_output_ref / last_run_ok) so an agent
// can hop from a target to its last output.

// runtimeShardName is the isolated shard holding runtime "emits" edges; the leading
// "@" keeps it clear of any project path and is the remote-export exclusion key.
const runtimeShardName = "@runtime"

// ProvenanceRuntime marks an edge the runtime shard contributed, so consumers that must
// not depend on local run history can drop it after the shard boundary is gone. It keeps
// the "@" because provenance otherwise holds a source path, often a bare top-level
// directory name: plain "runtime" would collide with a runtime/ directory.
const ProvenanceRuntime = runtimeShardName

// assembleRuntime builds the isolated shard from the non-deterministic inputs:
// one "emits" edge per (unit, code) from the target/project node to the diagnostic
// node, a partial target node per timing carrying observed performance attrs, and a
// partial target node per output ref carrying the last-output attrs. Timings and refs
// for a target no longer in known are dropped, so stale history never adds a phantom
// node. The emits edges are NOT gated on known, so a stale unit yields a dangling edge;
// that is safe only because AddEdge never materializes an endpoint.
func assembleRuntime(events []types.DiagnosticEvent, timings []types.KnowledgeTiming, refs []types.KnowledgeOutputRef, known map[string]bool) Shard {
	s := Shard{Name: runtimeShardName}
	seen := map[string]bool{}
	for _, ev := range events {
		unit := runtimeUnitID(ev.Unit)
		if unit == "" || ev.Code == "" {
			continue
		}
		diag := diagnosticID(string(ev.Code))
		key := fmt.Sprintf("%s\x00%s", unit, diag)
		if seen[key] {
			continue
		}
		seen[key] = true
		s.Edges = append(s.Edges, extractedEdge(unit, diag, types.RelationEmits, ProvenanceRuntime))
	}
	for _, t := range timings {
		tID := targetID(t.Project, t.Target)
		if !known[tID] {
			continue
		}
		attrs := timingAttrs(t)
		if len(attrs) == 0 {
			continue
		}
		// A typed partial node so the merge is order-independent: whichever shard
		// loads first, the project shard fills Doc/Source and these attrs merge in.
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:    tID,
			Kind:  types.KindTarget,
			Label: t.Target,
			Attrs: attrs,
		})
	}
	for _, r := range refs {
		if r.Ref == "" {
			continue // no ref minted -> no attr; never an empty last_output_ref
		}
		tID := targetID(r.Project, r.Target)
		if !known[tID] {
			continue
		}
		// Same typed-partial-node merge as timings: a target with both timing and a ref
		// yields two partial nodes whose attrs fold together onto the project shard's node.
		s.Nodes = append(s.Nodes, types.KnowledgeNode{
			ID:    tID,
			Kind:  types.KindTarget,
			Label: r.Target,
			Attrs: map[string]string{
				AttrLastOutputRef: r.Ref,
				AttrLastRunOK:     strconv.FormatBool(r.OK),
			},
		})
	}
	return s
}

// timingAttrs renders the observed attrs that a timing actually backs: the p75
// duration only when a settled sample count supports it, the hit rate only when
// any hit/miss was observed. An empty map means "no signal", so no node is emitted.
func timingAttrs(t types.KnowledgeTiming) map[string]string {
	attrs := map[string]string{}
	if t.P75Ms > 0 && t.Samples > 0 {
		attrs[AttrDurationP75Ms] = strconv.FormatInt(t.P75Ms, 10)
		attrs[attrRunSamples] = strconv.Itoa(t.Samples)
	}
	if t.HitRateSamples > 0 {
		attrs[attrCacheHitRate] = strconv.FormatFloat(t.HitRate, 'f', 2, 64)
	}
	return attrs
}

// runtimeUnitID maps a DiagnosticEvent.Unit to a node ID: "<project>:<target>" for
// a target-scoped diagnostic or "<project>" for a project-scoped one. Project paths
// carry no colon, so a single colon marks the target boundary.
func runtimeUnitID(unit string) string {
	if unit == "" {
		return ""
	}
	if i := strings.IndexByte(unit, ':'); i > 0 {
		return targetID(unit[:i], unit[i+1:])
	}
	return projectID(unit)
}

// isRuntimeShard reports whether name is the isolated runtime shard, excluded from
// remote export (local run history, not shareable derived data).
func isRuntimeShard(name string) bool { return name == runtimeShardName }

// The splits edge attr keys, and the classes attrSplitClass takes.
const (
	attrSplitSuffix  = "suffix"
	attrSplitClass   = "class"
	attrSplitCoupled = "coupled"

	splitConcept   = "concept"
	splitPlatform  = "platform"
	splitGenerated = "generated"
	splitTest      = "test"
)

// splitEdges links each file of nodes to the root splitRoot finds, with the suffix, the
// splitClass and whether the two share a symbol: one references a declaration the other
// defines.
func splitEdges(nodes []types.KnowledgeNode, edges []types.KnowledgeEdge) []types.KnowledgeEdge {
	files := map[string]types.KnowledgeNode{}
	for _, n := range nodes {
		if n.Kind == types.KindFile && n.Source != "" {
			files[n.Source] = n
		}
	}
	defined, referenced := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, e := range edges {
		var into map[string]map[string]bool
		switch e.Relation {
		case types.RelationDefines:
			into = defined
		case types.RelationReferences:
			into = referenced
		case types.RelationAnnotates, types.RelationAuthored, types.RelationCalls, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationImports, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationSplits, types.RelationUses:
			continue
		}
		if p, ok := parseDescriptors(e.Target); !ok || len(afterNamespace(p)) == 0 {
			continue
		}
		if into[e.Source] == nil {
			into[e.Source] = map[string]bool{}
		}
		into[e.Source][e.Target] = true
	}
	shares := func(a, b string) bool {
		for sym := range referenced[a] {
			if defined[b][sym] {
				return true
			}
		}
		return false
	}

	var out []types.KnowledgeEdge
	for _, file := range slices.Sorted(maps.Keys(files)) {
		root, suffix, ok := splitRoot(file, files)
		if !ok {
			continue
		}
		from, to := fileID(file), fileID(root)
		e := extractedEdge(from, to, types.RelationSplits, "")
		e.Attrs = map[string]string{
			attrSplitSuffix:  suffix,
			attrSplitClass:   splitClass(files[file]),
			attrSplitCoupled: strconv.FormatBool(shares(from, to) || shares(to, from)),
		}
		out = append(out, e)
	}
	return out
}

// splitRoot finds the non-test file in file's directory, with its extension, that
// file's stem extends at an underscore. Of those it takes the longest stem, and it
// returns the rest of file's stem after it.
func splitRoot(file string, files map[string]types.KnowledgeNode) (root, suffix string, ok bool) {
	dir, ext := path.Dir(file), path.Ext(file)
	stem := strings.TrimSuffix(path.Base(file), ext)
	for i := strings.LastIndexByte(stem, '_'); i > 0; i = strings.LastIndexByte(stem[:i], '_') {
		candidate := path.Join(dir, stem[:i]+ext)
		if _, exists := files[candidate]; exists && !types.IsTestPath(candidate) {
			return candidate, stem[i+1:], true
		}
	}
	return "", "", false
}

// splitClass is why a sibling exists apart from its root: a test, generated output, a
// platform build, or else a concept split by hand.
func splitClass(n types.KnowledgeNode) string {
	switch {
	case types.IsTestPath(n.Source):
		return splitTest
	case n.Attrs[attrGenerated] == "true" || generatedPath(n.Source):
		return splitGenerated
	}
	if _, platform := platformStem(n.Source); platform {
		return splitPlatform
	}
	return splitConcept
}

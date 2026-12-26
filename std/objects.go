//go:build !wasm

package std

// magusObjects are the records the magus root constructors return, each
// method a generated forward to its Impl. Every method raises.
var magusObjects = []Object{
	{
		Name: "Workspace",
		Doc:  "The workspace a script reads and the checkout its job facts are about: magus\\workspace(dir).",
		Methods: []Method{
			{
				Name: "jobs",
				Doc: "Every row of the job store as one typed report: {jobs, overlaps}. jobs are in the order " +
					"they were declared; overlaps are derived on this read - every pair of live (non-terminal) " +
					"jobs whose declared paths.write intersect, the derivation the console's JobService.ListJobs " +
					"uses too. Read straight off the workspace already open on the context - no subprocess. " +
					"Inside a magus\\guard.spawn, command, write or stop rule it answers from the rows the guard " +
					"read for that call, and every other job member raises there: the store is read-only to a rule.",
				Returns: []Ret{{Object: "JobList"}},
				Raises:  true,
				Impl:    MagusWorkspaceJobs,
			},
			{
				Name: "putJob",
				Doc: "Record or advance one row, merging only the fields opts names: parent, criteria, checkpoint, " +
					"paths (an object of write, deny and read), depends_on, model, check (`<target> <project> [-- args]`), " +
					"state (declared, running, exited, pass, fail, no_return), read_only, max_attempts. A key opts " +
					"omits is left untouched, so a later put advances a row without erasing what an earlier put " +
					"declared; a key present with an empty value is an explicit clear. id is the row's identity to " +
					"upsert on, the value an orchestrator also puts in the worker's prompt. Store-stamped fields " +
					"cannot be set here. A put is validated whole before anything is stored, and raises every " +
					"problem at once (MGS3037 through MGS3046), each with its field and the fix. The record's " +
					"schema is what `magus job fork --schema` prints. A put that CREATES a row raises when its " +
					"paths.write cover a file the workspace has to load while another live job with write paths is " +
					"bound to this checkout. Returns the stored row.",
				Args: []Arg{
					{Name: "id"},
					{Name: "opts", Optional: true},
				},
				Returns: []Ret{{Object: "Job"}},
				Raises:  true,
				Impl:    MagusWorkspacePutJob,
			},
			{
				Name: "clearJobs",
				Doc: "Drop every row, which is how a fresh plan starts. Returns how many rows it dropped; an " +
					"empty store clears 0, which is not an error. Clearing is also how one orchestrator can " +
					"silently erase another's plan, so a caller unsure whether it owns the whole store reads " +
					"jobs() first.",
				Returns: []Ret{{}},
				Raises:  true,
				Impl:    MagusWorkspaceClearJobs,
			},
			{
				Name: "forkObservations",
				Doc: "What a fork at this Workspace's dir leaves waiting: finishedBranches, branchesUnknown, " +
					"integrateRecord, commitsSinceTest, lastTestRef, lastTestRevision and testUnknown. Facts only: " +
					"repo policy decides what they stop. It reads the version control per finished row, so call " +
					"it for a fork line, not on every tool call.",
				Returns: []Ret{{Object: "JobForkObservations"}},
				Raises:  true,
				Impl:    MagusWorkspaceForkObservations,
			},
			{
				Name: "unmerged",
				Doc: "What the branch checked out at this Workspace's dir does not hold, for the job trees forked " +
					"from it: filed or ended work off the branch, uncommitted paths in a filed row's checkout, and " +
					"follow_ups no row carries and no reason dismisses. risks lists unanswered unresolved.risks " +
					"apart. Facts only: repo policy decides what they stop. An unknown branch fills unknown and an " +
					"unreadable head is a row, so neither reads as merged. It reads the version control per row, " +
					"so call it from a stop rule, not on every tool call.",
				Returns: []Ret{{Object: "JobUnmergedReport"}},
				Raises:  true,
				Impl:    MagusWorkspaceUnmerged,
			},
			{
				Name: "unverified",
				Doc: "The files revision changed since its merge base with the base ref, and those no passing run " +
					"recorded in the checkout holding this Workspace's dir read as revision holds them: {revision, base, " +
					"changed, unverified, runs, unknown}. A run counts for a file when it passed and the file held, as it ran, " +
					"what revision holds, whatever else in the tree was uncommitted. It read the files its target's declared " +
					"inputs claim, held to the paths its command names when it names any, and the declared outputs it wrote; " +
					"a target that declares no inputs read only the paths its command names. An unverified file with no " +
					"commands is one no target declares. A cache hit records a new attempt and counts as a run. Evidence is " +
					"per checkout: a push from a second worktree sees no runs until the targets rerun there, which are cache " +
					"hits. A clean attempt can be evicted by five later attempts of the same key. unknown says why the read " +
					"did not finish, and then changed and unverified are not an answer. Facts only: repo policy decides what " +
					"they stop. Inside a magus\\guard rule it is bounded by half the hook's budget and answered once per " +
					"judgment, and a checkout no workspace holds reads as one that declares no target. A relative dir is " +
					"the process's. Raises on an empty revision, outside a workspace, and for a dir outside the workspace.",
				Args:    []Arg{{Name: "revision"}},
				Returns: []Ret{{Object: "UnverifiedReport"}},
				Raises:  true,
				Impl:    MagusWorkspaceUnverified,
			},
			{
				Name:    "tierOutcomes",
				Doc:     "Recorded outcomes per (model tier, job kind): {definition, rows}. Annotate `> ModelTiers`. Workspace-wide; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "ModelTiers"}},
				Raises:  true,
				Impl:    MagusWorkspaceTierOutcomes,
			},
			{
				Name:    "grouping",
				Doc:     "How jobs partitioned work: {definition, rows}. Annotate `> Grouping`. Workspace-wide; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Grouping"}},
				Raises:  true,
				Impl:    MagusWorkspaceGrouping,
			},
			{
				Name:    "volatility",
				Doc:     "Run-outcome flakiness: {definition, threshold, targets}. Annotate `> Volatility`. Workspace-wide; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Volatility"}},
				Raises:  true,
				Impl:    MagusWorkspaceVolatility,
			},
			{
				Name:    "risk",
				Doc:     "The change risk of every function in the workspace: {definition, base, functions, gaps}, base empty, shaped as magus\\change().risk. Annotate `> ChangeRisk`. Workspace-wide; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "ChangeRisk"}},
				Raises:  true,
				Impl:    MagusWorkspaceRisk,
			},
			{
				Name:    "skills",
				Doc:     "Every skill this workspace offers an agent, sorted by name. Each entry has {name, description, source, body, current}. source is `shipped` for the catalog or `local` for a skill authored in a wired harness directory. body is the SKILL.md text without frontmatter, including the generated footer. A shipped skill is current if installed and every copy of its SKILL.md and any reference.md matches what magus would install. Local skills are always current. opts.name selects one skill and raises with near matches for an unknown name. An unknown option raises. Pair it with magus\\workspace().putJob and magus\\cmd(\"describe\", [\"job\", id]) to hand a worker its brief and its skills from magus itself rather than from pasted files. Read from the workspace on the context; raises MGS1022 in a script run outside one.",
				Args:    []Arg{{Name: "opts", Optional: true, Object: "SkillsOptions"}},
				Returns: []Ret{{Object: "[Skill]"}},
				Raises:  true,
				Impl:    MagusWorkspaceSkills,
			},
			{
				Name:    "attention",
				Doc:     "List the OPEN attention requests of this repository's session store: {requests, store}, each request {id, outcome, source, where, lease, message, ...} as `magus session attention -o json` reports them. Read-only by design: a magusfile may refuse to proceed while a request is open, but disposing one is a human act (see docs/design/judgment/manual-on-purpose.md), so no method here closes anything - the person runs `magus session dispose <id> -reason <text>`. Runs a nested magus, so it works from a `magus buzz` script as well as a magusfile; opts.root and opts.dir as on doctor. Raises only when the subprocess cannot run or its output cannot decode.",
				Args:    []Arg{{Name: "args"}, {Name: "opts", Optional: true, Object: "CommandOptions"}},
				Returns: []Ret{{Object: "AttentionList"}},
				Raises:  true,
				Impl:    MagusWorkspaceAttention,
			},
			{
				Name:   "fileDiskAttention",
				Doc:    "Open the attention request a disk reclaim files for a person, with message as its text. It keeps one id, so a request still open is not filed again. Disposing it stays a person's act. Raises MGS1022 outside a workspace.",
				Args:   []Arg{{Name: "message"}},
				Raises: true,
				Impl:   MagusWorkspaceFileDiskAttention,
			},
			{
				Name:    "diskReclaim",
				Doc:     "What a disk reclaim reads off this workspace: {caches, listCommand}, caches each {spell, env, dir, trimMb} for a cache a resolved spell gives a trim budget, and listCommand the script serving event:disk-low, empty when none does. Annotate the result `> DiskReclaim`. Read in-process from the workspace on the context; raises MGS1022 outside one, and raises when a budgeted cache locates no directory.",
				Returns: []Ret{{Object: "DiskReclaim"}},
				Raises:  true,
				Impl:    MagusWorkspaceDiskReclaim,
			},
			{
				Name:   "bustCache",
				Doc:    "Invalidate the build cache. Escape hatch - prefer modeling missing inputs as Sources. No arg clears all; a project path clears one project.",
				Args:   []Arg{{Name: "projectPath", Optional: true}},
				Raises: true,
				Impl:   MagusWorkspaceBustCache,
			},
			{
				Name:    "diagnoseDrift",
				Doc:     "Diagnose why a generate gate's declared outputs drifted and RETURN the verdict {drifted, code, message, url, files} so the caller decides whether to fail or warn. Pass the target's output globs and (optional) input globs, project-relative. code is MGS4006 when a declared input changed (real drift, commit it), MGS4005 when the inputs are unchanged but a dev build produced differing output (version/tool skew, not your change), or MGS4003 when a release build's identical inputs still differ (a reproducibility bug). files are the drifted outputs as Paths based at the repository root. drifted is false with every field zero when the outputs are clean. It lives here rather than on vcs because choosing between those codes is magus policy; vcs only supplies the probe. Composes vcs\\status; does not replace it.",
				Args:    []Arg{{Name: "outputs"}, {Name: "inputs", Optional: true}},
				Returns: []Ret{{Object: "DriftResult"}},
				Raises:  true,
				Impl:    MagusWorkspaceDiagnoseDrift,
			},
		},
	},
	{
		Name: "Graph",
		Doc:  "The symbol index the knowledge graph answers from: magus\\graph(). Each method raises once the index moved since the Graph was built, naming the projects whose index came or went. scope lists the projects a scoped Graph loads, empty for the whole workspace.",

		Methods: []Method{
			{
				Name:    "query",
				Doc:     "Search by typed fields. Text is free text. Expression accepts the CLI grammar alone. Options limit the page and neighborhood. Inspect answer.verdict for incomplete coverage.",
				Args:    []Arg{{Name: "query", Object: "Query"}, {Name: "opts", Optional: true, Object: "QueryOptions"}},
				Returns: []Ret{{Object: "QueryResult"}},
				Raises:  true,
				Impl:    MagusGraphQuery,
			},
			{
				Name:    "explain",
				Doc:     "One knowledge-graph node's context card: {definition, schemaVersion, node, blastRadius, out, in, docsURL, resolution}. Annotate the result `> ExplainResult`. node is a node ID (target:pkg/foo:build), a workspace path (internal/httpx), or a name that resolves to one. A path resolves to its dir or file node exactly before any ranked match; resolution says which happened (id, path or fuzzy), and a caller anchoring by path refuses fuzzy. A path between two nodes is magus\\graph().path. Raises when node resolves to nothing, naming magus\\graph().refs when the name could be a code symbol this graph does not load. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "node"}},
				Returns: []Ret{{Object: "ExplainResult"}},
				Raises:  true,
				Impl:    MagusGraphExplain,
			},
			{
				Name:    "path",
				Doc:     "The shortest chain of edges between two knowledge-graph nodes: {definition, schemaVersion, from, to, found, steps}. Annotate the result `> PathResult`. Edges are walked in both directions. opts.relations limits the hops to those relations, so found false under it means no path of those relations. A resolved pair with no connection returns found false; an endpoint that resolves to nothing, an unknown option, and an unknown relation raise. The endpoints are `node` and `to` rather than from and to because `from` is a reserved Buzz word. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "node"}, {Name: "to"}, {Name: "opts", Optional: true, Object: "PathOptions"}},
				Returns: []Ret{{Object: "PathResult"}},
				Raises:  true,
				Impl:    MagusGraphPath,
			},
			{
				Name:    "refs",
				Doc:     "Where a code symbol is defined and every file that references it: {definition, schemaVersion, symbol, label, fileCount, refCount, defs, refs, answer}. Annotate the result `> RefsResult`. symbol is a symbol node ID or a name that resolves to one, drawn from the workspace's declared SCIP indexes. A symbol nothing defines is an answer, not a raise: answer.verdict says whether that is a verified absence or a blind spot. opts.limit and opts.offset window refs while fileCount and refCount stay the totals. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "symbol"}, {Name: "opts", Optional: true, Object: "RefsOptions"}},
				Returns: []Ret{{Object: "RefsResult"}},
				Raises:  true,
				Impl:    MagusGraphRefs,
			},
			{
				Name:    "related",
				Doc:     "Rank neighbors within two hops. Supply exactly one node ID or workspace path. A zero limit adapts up to ten. Repeat with nextLimit for more.",
				Args:    []Arg{{Name: "focus", Object: "Focus"}, {Name: "opts", Optional: true, Object: "RelatedOptions"}},
				Returns: []Ret{{Object: "KnowledgeRelated"}},
				Raises:  true,
				Impl:    MagusGraphRelated,
			},
			{
				Name:    "routing",
				Doc:     "The workspace routing tables behind MAGUS.md. Follow a project path with query or a key target with explain on this graph. Returns the live index without reading Markdown.",
				Returns: []Ret{{Object: "KnowledgeRouting"}},
				Raises:  true,
				Impl:    MagusGraphRouting,
			},
			{
				Name:    "stats",
				Doc:     "The knowledge graph's shape: {definition, nodeCount, edgeCount, gods, orphans, coverage, isolatedCount, componentCount, largestComponentSize}. Annotate the result `> KnowledgeStats`. gods are the most connected nodes, where structural risk concentrates; orphans are docs that document nothing and spells no target uses. kind scopes every section to one node kind (spell, target, doc, ...); omit it for the whole graph. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "kind", Optional: true}},
				Returns: []Ret{{Object: "KnowledgeStats"}},
				Raises:  true,
				Impl:    MagusGraphStats,
			},
			{
				Name:    "neighborhood",
				Doc:     "The knowledge subgraph around one focus node: {definition, schemaVersion, focus, resolution, options, nodes, links, folds, answer}. Annotate the result `> NeighborhoodResult`. focus is a node ID, a workspace path, or a name; resolution says how it was reached. opts is a NeighborhoodOptions: depth is the most hops (0 means 1); relations are the only relations walked; direction is out, in, or empty for both; collapse folds every source node under each workspace path prefix into that prefix's dir node, longest prefix winning, and folds lists what each absorbed. Read answer.verdict before trusting a thin result: an imports walk with no symbol index is unknown, not absent. An unknown option, relation or direction raises, as does a focus that resolves to nothing. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "focus"}, {Name: "opts", Optional: true, Object: "NeighborhoodOptions"}},
				Returns: []Ret{{Object: "NeighborhoodResult"}},
				Raises:  true,
				Impl:    MagusGraphNeighborhood,
			},
			{
				Name:    "dir",
				Doc:     "One workspace directory as the knowledge graph holds it: {path, id, layer, language, imports, importedBy, importsIndexed, calls, calledBy, children, files}. Annotate the result `> Dir`. path is workspace-relative (internal/httpx). imports and importedBy are the package directories it imports and that import it; importsIndexed false means no symbol index read this directory, so empty lists there say nothing. calls and calledBy are DirCall records, one per `magus:calls` marker, with the transport it declares. layer is what magus\\project's \"layers\" declares for it. Raises MGS7005 when the graph holds no dir node for path, naming the nearest one when a typo is likely, so a figure never draws a box for a directory that is not there. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "path"}},
				Returns: []Ret{{Object: "Dir"}},
				Raises:  true,
				Impl:    MagusGraphDir,
			},
			{
				Name:    "dirs",
				Doc:     "Every directory whose workspace path matches glob, as Dir records sorted by path. Annotate the result `> [Dir]`. glob is a doublestar pattern (internal/**). opts is a DirsOptions: layer keeps one declared layer, and a layer nothing declares raises MGS7006 rather than matching nothing; language keeps one package language; depth bounds how many segments below the glob's literal prefix a match may sit (0 is unbounded). An unknown option raises. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "glob"}, {Name: "opts", Optional: true, Object: "DirsOptions"}},
				Returns: []Ret{{Object: "[Dir]"}},
				Raises:  true,
				Impl:    MagusGraphDirs,
			},
			{
				Name:    "layer",
				Doc:     "One layer magus\\project's \"layers\" key declares: {name, declared, dirs}. Annotate the result `> Layer`. declared are the directories and globs declared for it; dirs are the Dir records it covers. Raises MGS7006 on a name no declaration uses, listing the declared ones. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Args:    []Arg{{Name: "name"}},
				Returns: []Ret{{Object: "Layer"}},
				Raises:  true,
				Impl:    MagusGraphLayer,
			},
			{
				Name:    "projectGraph",
				Doc:     "The project dependency DAG as {nodes, dependsOn, blastRadius}. nodes is in TOPOLOGICAL order, so iterating it is already a valid build order; dependsOn gives each node's direct predecessors and blastRadius how many projects it can transitively affect. Served in-process from the workspace on the context - no subprocess.",
				Returns: []Ret{{Object: "ProjectGraph"}},
				Raises:  true,
				Impl:    MagusGraphProjectGraph,
			},
			{
				Name:    "imports",
				Doc:     "The workspace's package import graph: {indexed, packages}, packages mapping each package directory (\".\" for the root) to the sorted package directories it imports, read off the workspace's declared SCIP indexes. Annotate the result `> ImportGraph`. Test files, packages outside the workspace, and self-imports are left out. indexed is false when no symbol index was ingested, and packages is then empty because nobody looked, not because nothing imports anything: a caller checking drift refuses on it rather than reporting none. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "ImportGraph"}},
				Raises:  true,
				Impl:    MagusGraphImports,
			},
			{
				Name:    "symbols",
				Doc:     "Every non-test, non-generated symbol's declaration and doc comment in the workspace's merged symbol indexes, whatever language indexed them, as data: {symbols, indexes}, keyed as JSON is, with no Buzz object mirroring it. Each symbol is {node, source, language, name, kind, owner, doc}: source is the declaration's path and line, since an index records no position inside a doc; kind is function, method, type, interface, struct or value, or empty when the naming index read no shape; owner is the enclosing type of a member; doc is the whole comment with its lines kept. Nothing here judges the text: a magusfile rule reads it and decides. indexes is each declared symbol index as `magus server status` judges it, judged just before the graph is read, as magus\\graph().precedents reports it: an index not `up-to-date` gave the symbols nothing or something old, so a gate on them checks indexes first. Test files and declared outputs are never listed. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Symbols"}},
				Raises:  true,
				Impl:    MagusGraphSymbols,
			},
			{
				Name:    "precedents",
				Doc:     "The precedents the workspace's merged symbol indexes establish, the rows `Graph.Precedents` mines: {precedents, indexes}, keyed as JSON is, with no Buzz object mirroring it. Each precedent is {family, scope, key, follow, cohort, share, established, cited, departures}: follow of cohort cases share one shape, established when the cohort and share clear the conformance gate, and departures are the cases that do not. indexes is each declared symbol index as `magus server status` judges it ({project, op, language, freshness, detail}), judged just before the graph is read: an index not `up-to-date` gave the rows nothing or something old, so a gate on the rows checks indexes first and fails rather than reading silence as agreement. Declared outputs are never counted. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Holds"}},
				Raises:  true,
				Impl:    MagusGraphPrecedents,
			},
			{
				Name:    "unreferenced",
				Doc:     "Symbols nothing in the workspace names: {definition, symbols, answer}. Annotate `> Unreferenced`. Workspace-wide SCIP read; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Unreferenced"}},
				Raises:  true,
				Impl:    MagusGraphUnreferenced,
			},
			{
				Name:    "duplication",
				Doc:     "Functions that call the same workspace symbols in the same proportions: {definition, groups, answer}. Annotate `> Duplication`. Workspace-wide SCIP read; takes no options. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Duplication"}},
				Raises:  true,
				Impl:    MagusGraphDuplication,
			},
		},
	},
	{
		Name: "Change",
		Doc:  "A change against a base and the tree it was built on: magus\\change(base, opts). Each method raises once the tree moved since the Change was built, naming the paths that moved.",
		Methods: []Method{
			{
				Name: "tier",
				Doc: "Tier the change against target's gate: {base, target, tier, affected, evidence, gate}, tier one " +
					"of trivial, mechanical, scoped or full, and anything magus cannot prove is full. The base is " +
					"the Change's; opts.paths replaces the version-control diff, and opts.checkout assesses another " +
					"checkout of the repository, such as a job's, loaded for the one call. Read-only: nothing runs " +
					"but `go list` in the Go modules the change touches. A change that cannot be read raises.",
				Args: []Arg{
					{Name: "target"},
					{Name: "opts", Optional: true, Object: "TierOptions"},
				},
				Returns: []Ret{{Object: "TierReport"}},
				Raises:  true,
				Impl:    MagusChangeTier,
			},
			{
				Name:    "diff",
				Doc:     "Read the working tree's uncommitted changes, annotated and ordered by what they can break: for each file the owning project, whether it is a declared `output` (generated - the source edit is the review), how widely its changed symbols are referenced (`reach`), whether another project can see them (`visibility`), observed `coverage`, how often it has been changing (`churn`), and which agent sessions wrote it (`touches`). Files come back in the order magus recommends READING them - generated last whatever its reach, then widest reach first - so a caller renders the list as given rather than sorting it again. Each file also lists its `hunks`, and `order` is every hunk arranged for reading: `groups` of `steps`, a definition before its uses, an interface before its implementations, code before its tests, each hunk carrying the `why` that placed it, and `count` proving every hunk is placed once. `files` orders whole files and `order` orders their hunks; the two are independent, and `order` can reach one file's hunks in separate steps. `order` is absent, with a `notes` entry naming the rebuild, when the symbol index is not current, a touched project has no index built, or the patch could not be read. Returns a typed Diff envelope; branch on `role` and `visibility` rather than grepping text. opts.rev reviews a committed range written base...head instead of the working tree, which is what a caller running where the tree is clean (a CI checkout) has to pass to see anything at all. opts.patch reviews a unified diff given as text instead, the way `magus diff --patch -` reads one: a pull request's patch, for files that may not match the tree. opts.baseline is a `magus graph export --symbols -o json` of the base: with it every changed symbol carries what the change did to it (`change` is added, removed, signature, or body) and `api` carries the semver bump that proves, a floor and never a ceiling. Each symbol the change adds, renames or re-signs carries `checks`: what the conformance checks found against how the rest of the workspace declares the same kind of thing, with opts.minCohort and opts.minShare as their silence gates (default 5 and 0.8). opts.from reads a review an earlier `magus diff -o json` saved instead of computing it again, so several readers of one change pay for one diff. Runs a nested magus, so it needs no workspace on the context and works from a `magus buzz` script.",
				Args:    []Arg{{Name: "opts", Optional: true, Object: "DiffOptions"}},
				Returns: []Ret{{Object: "Diff"}},
				Raises:  true,
				Impl:    MagusChangeDiff,
			},
			{
				Name:    "impact",
				Doc:     "The blast radius of a changeset: {base, changedFileCount, changedFiles, seedProjects, affectedProjects, notes}. Each affected project carries whether it was a seed and, for a seed, the changed files in it. Annotate the result `> Impact`. This is `magus affected --impact`: the report, with no target run. opts is a CommandOptions: root and dir as on doctor.",
				Args:    []Arg{{Name: "opts", Optional: true, Object: "CommandOptions"}},
				Returns: []Ret{{Object: "Impact"}},
				Raises:  true,
				Impl:    MagusChangeImpact,
			},
			{
				Name:    "affected",
				Doc:     "Compute the VCS-affected project set against base (empty uses the configured base ref): {base, changed, seed, filesBySeed, affected}. Served in-process from the workspace on the context - no subprocess. Raises when the diff cannot be computed, rather than reporting an empty set, since an empty set and an uncomputable one mean opposite things to a caller deciding what to build.",
				Returns: []Ret{{Object: "Affected"}},
				Raises:  true,
				Impl:    MagusChangeAffected,
			},
			{
				Name:    "conformance",
				Doc:     "The conformance lens of the working tree as data: {definition, rows, excluded, answer, indexes}, keyed as JSON is. Each row is {key, n, p50, p90, p95, p99, live, value, propose, violations}: key names a metric (file-lines, func-lines, type-methods, file-symbols, imported-packages, clone-tokens, export-scope, call-sequence, shared-body, shared-reach, caller-spread, mode-knobs, alias-share, name-clash), a population (source, main, test) and a scope; value is the anchor knowledge.conformance configures; live is the configured percentile today; violations are the files, symbols, packages or clone groups past value, each {id, source, measure}. propose is zero, or a tighter anchor a person may configure; it is never looser than value, and nothing enforces live. It judges nothing: comparing it with conformanceBase() is the caller's. excluded counts the files knowledge.conformance.exclude hides. answer is unknown, never a pass, when a symbol index is missing. indexes is each declared symbol index as `magus server status` judges it, judged just before the graph is read, as magus\\graph().precedents reports it: an index not `up-to-date` gave the rows something old, so a gate on them checks indexes first. Declared outputs are never counted. Read in-process from the workspace on the context; raises MGS1022 outside one, and raises on a policy it cannot honor.",
				Returns: []Ret{{Object: "ConformanceReport"}},
				Raises:  true,
				Impl:    MagusChangeConformance,
			},
			{
				Name:    "conformanceBase",
				Doc:     "The measure a change is judged against: {commit, distributions, packages, touched, unmeasured}, keyed as JSON is. commit is the merge base of base and HEAD; distributions are its conformance rows under this workspace's policy, shaped as conformance() rows, each violation carrying its digest so a moved declaration keeps its identity; packages are its package directories with their imports and top-level digests. touched are the files changed since the merge base that it was measured for, and unmeasured each changed file it was not, {file, language, reason}: a language only an external indexer reads, or a project new at head. It carries no verdict. No measure is stored in the workspace: it reads the one magus\\change().mergeBase kept in the user cache, and raises when none is kept. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "ConformanceBase"}},
				Raises:  true,
				Impl:    MagusChangeConformanceBase,
			},
			{
				Name:    "mergeBase",
				Doc:     "Measures the merge base of base and HEAD for magus\\change().conformanceBase and returns the commit. It exports the base and runs magus's in-process Go, Buzz and shell indexers over it with this workspace's configuration, as a library call that opens no workspace and starts no run, then keeps the conformance lens in the user cache per commit, policy and indexer versions, which every checkout on the machine shares; a kept measure is reused. A language only an external indexer reads gets no base measure. Raises MGS1022 outside a workspace, and raises when the base cannot be resolved or an in-process indexer cannot read one of its sources.",
				Returns: []Ret{{}},
				Raises:  true,
				Impl:    MagusChangeMergeBase,
			},
			{
				Name:    "risk",
				Doc:     "The change risk of each function touched since the Change's base, what HEAD added since it forked from the base and the working tree's edits on top: {definition, base, functions, gaps}. Annotate `> ChangeRisk`. Each function is {symbol, label, path, language, digest, line, endLine, complexity, covered, coverable, score}, score being complexity^2 * (1 - coverage)^3 + complexity; definition names the formula. A function magus cannot score is a gap {symbol, label, path, language, line, complexity, reason}, never a pass and never a score of 0. Coverage is the profile each owning spell declares (mgs_getCoverage): at head the project target declaring it as an output is freshened through the cache, and at base it is the cache entry main's CI wrote for that target at the merge base, replayed and never run; no entry raises an error naming the base commit and the command. Tests and generated files are not scored. Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "ChangeRisk"}},
				Raises:  true,
				Impl:    MagusChangeRisk,
			},
			{
				Name: "base",
				Doc: "The base the Change measures from: {ref, commit, source}. ref is the base as resolved: the one " +
					"magus\\change(base) named, else the left side of opts.rev, else the configured one in vcs\\base's " +
					"order (vcs.base_ref, MAGUS_VCS_BASE_REF, MAGUS_VCS_<NAME>_BASE_REF, the backend's default), and " +
					"last-passed is read from the run history as `--base last-passed` reads it. commit is the merge " +
					"base of ref and the Change's head: the right side of opts.rev, else the revision the tree was " +
					"built on. source names where ref came from: change, rev, vcs.base_ref, MAGUS_VCS_BASE_REF, " +
					"MAGUS_VCS_<NAME>_BASE_REF, default or last-passed. With no base the error names the ref it tried " +
					"and why: version control is off, the ref names no revision, or it shares no single merge base " +
					"with the head. It is never an empty commit, and it never reads as everything new or nothing new. " +
					"A backend that finds no merge base (only git does) declines by name.",
				Returns: []Ret{{Object: `result\Result::<ChangeBase>`}},
				Impl:    MagusChangeBase,
			},
			{
				Name: "files",
				Doc: "The paths changed since base().commit: {renames, files}, each file {path, old, status}, sorted by " +
					"path. status is added, modified, deleted or renamed; old is the path before a rename and null " +
					"otherwise. renames is false when renames were not detected, and then a rename is a delete of " +
					"its old path and an add of its new one; no backend reports renames through its capabilities " +
					"yet, so it is false on every backend. The working tree, untracked files included, is read when " +
					"the Change names neither rev nor patch; opts.rev reads the committed range up to its head. A " +
					"Change carrying a patch names no head, and is refused. A backend that cannot list the change or " +
					"read a revision declines by name.",
				Returns: []Ret{{Object: `result\Result::<ChangedFiles>`}},
				Impl:    MagusChangeFiles,
			},
			{
				Name: "patch",
				Doc: "The unified diff with no context lines (git's -U0) since base().commit, of each path files() " +
					"lists that one of paths matches: repository-relative globs, `**` crossing directories. An " +
					"empty paths diffs every changed path. An added file diffs against /dev/null and a deleted one " +
					"to it; a binary file is one `Binary files ... differ` line. The bytes are the same on every " +
					"backend: magus renders them from the two versions of each file, so no backend's diff flags " +
					"change them. \"\" when nothing matched changed. Refused for a patch Change, as files() is.",
				Args:    []Arg{{Name: "paths"}},
				Returns: []Ret{{Object: `result\Result::<str>`}},
				Impl:    MagusChangePatch,
			},
			{
				Name: "read",
				Doc: "path's text at base().commit, exactly as the commit holds it; null when the commit lacks " +
					"path. path is repository-relative with forward slashes. An error when the backend cannot read " +
					"a revision, so null always means absent.",
				Args:    []Arg{{Name: "path"}},
				Returns: []Ret{{Object: `result\Result::<str?>`}},
				Impl:    MagusChangeRead,
			},
		},
	},
	{
		Name: "ChangeRiskFunction",
		Doc:  "One touched function's change risk score and its measure at base, as magus\\change().risk reports it.",
		Methods: []Method{
			{
				Name: "charged",
				Doc: "True when the function scores above threshold and worse than at base. With no base measure " +
					"(baseReason set) threshold alone judges, so a function only shrunk is never charged. magus " +
					"holds no threshold: the caller's rule passes its own.",
				Args:    []Arg{{Name: "threshold"}},
				Returns: []Ret{{}},
				Impl:    MagusChangeRiskFunctionCharged,
			},
		},
	},
	{
		Name: "FunctionGap",
		Doc:  "A touched function magus could not score, and why, as magus\\change().risk reports it.",
		Methods: []Method{
			{
				Name: "decided",
				Doc: "True when the verdict against threshold holds at any coverage: the worst case, zero coverage, " +
					"scores complexity^2 + complexity, so one within threshold passes without a coverage number. " +
					"An unknown complexity (0) decides nothing. magus holds no threshold: the caller's rule passes " +
					"its own.",
				Args:    []Arg{{Name: "threshold"}},
				Returns: []Ret{{}},
				Impl:    MagusFunctionGapDecided,
			},
		},
	},
	{
		Name: "History",
		Doc:  "The window of version-control history the metrics read: magus\\history(opts).",
		Methods: []Method{
			{
				Name:    "hotspots",
				Doc:     "Churn × complexity ranking: {definition, commits, since, nodes, files}. Annotate `> Hotspots`. Project nodes by default; files always included (edit frequency weighted by complexity). Takes HistoryMetricsOptions (commits, default 500; since; dir). Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Hotspots"}},
				Raises:  true,
				Impl:    MagusHistoryHotspots,
			},
			{
				Name:    "affinity",
				Doc:     "Projects that change together (temporal coupling): {definition, commits, since, pairs}. Annotate `> Affinity`. Hidden pairs co-change with no declared dependency. Takes HistoryMetricsOptions (commits, default 500; since; dir). Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Affinity"}},
				Raises:  true,
				Impl:    MagusHistoryAffinity,
			},
			{
				Name:    "ownership",
				Doc:     "Author concentration per project: {definition, commits, since, projects}. Annotate `> Ownership`. Primary author share, bus-factor-1, and stale (quiet in the recent half). Takes HistoryMetricsOptions (commits, default 500; since; dir). Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Ownership"}},
				Raises:  true,
				Impl:    MagusHistoryOwnership,
			},
			{
				Name:    "trend",
				Doc:     "Rising vs cooling projects across the window's halves: {definition, commits, since, projects}. Annotate `> Trend`. Takes HistoryMetricsOptions (commits, default 500; since; dir). Read in-process from the workspace on the context; raises MGS1022 outside one.",
				Returns: []Ret{{Object: "Trend"}},
				Raises:  true,
				Impl:    MagusHistoryTrend,
			},
		},
	},
	{
		Name: "Job",
		Doc:  "One row of the job store: magus\\job(id). Its methods act on the row by id.",
		Methods: []Method{
			{
				Name: "exit",
				Doc: "File a worker's result and the recorded attempt behind its output_ref, then move the job to " +
					"exited. With no result it records no_return instead: the worker returned no evidence, which " +
					"is distinct from a result that fails verification. A result is decoded with the strict, " +
					"versioned contract `magus job exit --stdin` uses, keys in its JSON spelling (api_version, " +
					"changed_paths, output_ref). The output ref is resolved from this checkout before it is filed. " +
					"Returns the stored row.",
				Args:    []Arg{{Name: "result", Optional: true}},
				Returns: []Ret{{Object: "Job"}},
				Raises:  true,
				Impl:    MagusJobExit,
			},
			{
				Name: "wait",
				Doc: "Verify a returned result against the job's current terms and record pass only when every " +
					"check holds. A rejected result returns JobStatus with every violation and leaves the row's " +
					"state unchanged; it does not raise. With no result it uses the result and attempt exit filed. " +
					"A holder cannot wait on its own job.",
				Args:    []Arg{{Name: "result", Optional: true}},
				Returns: []Ret{{Object: "JobStatus"}},
				Raises:  true,
				Impl:    MagusJobWait,
			},
			{
				Name: "register",
				Doc: "Take this job in this checkout: record the base it is on, read from the checkout's version " +
					"control as `magus vcs checkpoint -o name` prints it, and learn how it compares with the " +
					"checkpoint the job was handed. Returns {job, advice}: the stored row, which carries " +
					"reported_base, registered and base_verdict (match, revision-match, diverged or unknown), and " +
					"a sentence naming both revisions and what to do next. The verdict is a fact, never a refusal. " +
					"A checkout that reports no revision raises.",
				Returns: []Ret{{Object: "JobRegistration"}},
				Raises:  true,
				Impl:    MagusJobRegister,
			},
		},
	},
	{
		Name: "Session",
		Doc:  "Which session guard record a read covers, and inside which window: magus\\session(opts).",
		Methods: []Method{
			{
				Name: "trail",
				Doc: "The session's guard record inside its window: {session, host, since, until, checkouts, " +
					"observations, spawns}. An empty session is the one with the newest observation in the window. " +
					"Reads the activity log of every checkout of this repository that changed inside the window, because a " +
					"session's hooks record into the checkout they ran from. An unreadable time raises.",
				Returns: []Ret{{Object: `magus\feedback\Report`}},
				Raises:  true,
				Impl:    MagusSessionTrail,
			},
			{
				Name: "marks",
				Doc: "Every verdict a person recorded on a feedback row in this repository, oldest first; a later mark " +
					"on an id supersedes an earlier one. Kept per repository identity, so every checkout and every " +
					"session reads the same marks. Raises on a store line that does not decode.",
				Returns: []Ret{{Object: `[magus\feedback\Mark]`}},
				Raises:  true,
				Impl:    MagusSessionMarks,
			},
			{
				Name: "mark",
				Doc: "Record a person's verdict on one feedback row and return it as stored, its time stamped. id is the " +
					"row's stable id (fb and 12 hex digits), section one of refused, advised, unguarded, " +
					"next-not-taken, verdict one of should-deny, should-advise, wrong-deny, fine; key names the rule " +
					"or shape the row groups by. Appends to the per-repository store and rewrites nothing. Raises on " +
					"a malformed mark or an unwritable store.",
				Args:    []Arg{{Name: "mark", Object: `magus\feedback\Mark`}},
				Returns: []Ret{{Object: `magus\feedback\Mark`}},
				Raises:  true,
				Impl:    MagusSessionMark,
			},
		},
	},
}

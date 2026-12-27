package types

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/scanner"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Knowledge-graph schema: the deterministic, derived graph of the magus domain
// (projects, targets, spells, ops, charms, modules, methods, diagnostics, and,
// later, docs and buzz source nodes). Every node and edge is EXTRACTED or
// rubric-INFERRED from parseable workspace sources; nothing here is LLM-authored
// or otherwise unverifiable. These are pure domain types (stdlib-only leaf); the
// builder lives in internal/graph/knowledge and the CLI in cmd/magus.

// KnowledgeAPIVersion is stamped into every exported graph, shard and
// manifest. Bump it when the shape or ID scheme changes. Bump it too
// when an extractor widens what it produces: shards on disk predate the
// change, and only a version mismatch forces the rebuild.
const KnowledgeAPIVersion APIVersion = "magus.knowledge/v1alpha1"

// MarkdownSection mirrors one element of markdown.sections' result. It
// holds a heading's anchor and level, its 1-based file lines counting the
// frontmatter, and a digest of its extent. EndLine closes the section with
// its sub-sections; BodyEndLine closes its own text.
type MarkdownSection struct {
	Anchor      string
	Level       int
	StartLine   int `buzz:"start_line"`
	EndLine     int `buzz:"end_line"`
	BodyEndLine int `buzz:"body_end_line"`
	Digest      string
}

// knowledgeStampRe matches the knowledge version every renderer writes
// into generated output, in whatever line it sits.
var knowledgeStampRe = regexp.MustCompile(`magus\.knowledge/v[1-9][0-9]*(?:(?:alpha|beta)[1-9][0-9]*)?`)

// StampedKnowledgeVersion reports the knowledge version stamped into
// generated output, and whether one was found. The first stamp wins, so
// prose quoting a version later cannot move the answer. A caller asks
// what BUILT these bytes: regenerating output stamped newer than
// KnowledgeAPIVersion downgrades it, a silent loss where no drift gate
// runs.
func StampedKnowledgeVersion(b []byte) (APIVersion, bool) {
	m := knowledgeStampRe.Find(b)
	if m == nil {
		return "", false
	}
	return APIVersion(m), true
}

// KnowledgeGraphDefinition is the human-readable description printed by
// "magus graph export".
const KnowledgeGraphDefinition = "The knowledge graph is a deterministic, " +
	"cache-backed graph of the magus domain: projects, targets, spells, ops, charms, " +
	"modules, methods, and diagnostics, connected by verified relations (depends_on, " +
	"contains, uses, references, documents). Every node and edge is extracted or " +
	"rubric-inferred from workspace sources - no LLM pass - so it is safe to rebuild " +
	"implicitly and query instead of grepping."

// Knowledge node kinds. The universe is the magus domain, not general source code.
// Values are stable wire strings and the <kind> segment of a node ID.
const (
	KindProject = "project"
	KindTarget  = "target"
	KindSpell   = "spell"
	KindOp      = "op"
	KindTool    = "tool" // the program an op runs (argv[0]); ops and spells `use` it
	KindCharm   = "charm"
	KindModule  = "module"
	// method, function, and symbol are all "a callable definition", kept distinct by
	// PROVENANCE (which layer produced them), not by an accident of naming: a method is
	// bound to a host module, a function is authored in Buzz, a symbol comes from SCIP.
	// They never overlap (SCIP does not index .buzz), so a definition lands in exactly one.

	KindMethod     = "method" // a callable bound to a host module (fs.stat): magus's built-in API
	KindDiagnostic = "diagnostic"
	KindDoc        = "doc"        // markdown doc page (phase 4)
	KindDocSection = "docsection" // a heading within a doc page; the graph's retrieval unit for prose
	KindFile       = "file"       // a .buzz source file (phase 4)
	KindDir        = "dir"        // a directory between a project and its files; the containment tree layer
	KindFunction   = "function"   // a callable defined in a .buzz source file (Buzz-authored)
	KindImport     = "import"     // an unresolvable buzz import literal (phase 4)
	KindRationale  = "rationale"  // a NOTE/WHY/HACK/TODO comment (phase 4)
	KindOwner      = "owner"      // a CODEOWNERS owner (@user, @org/team, email)
	KindSymbol     = "symbol"     // a definition ingested from a SCIP index (compiled-language source, e.g. Go)
	KindAuthor     = "author"     // a git contributor; `authored` the files they touched (emergent, vs the declared owner)
	// KindNote is the one kind that is INJECTED rather than extracted. Every other kind is a
	// projection of workspace content (a doc from markdown, a rationale from a comment, a
	// symbol from an index, an author from git), so deleting the graph and rebuilding
	// recovers all of them. A note's content originates with a person and no rebuild
	// recovers it, which is also why nothing but a person may write one.
	KindNote = "note" // a human-authored note from the declared notes store

	// KindPackage is a THIRD-PARTY dependency a project declares in its manifest, at
	// the version that manifest resolves to. It is the one node kind whose subject
	// lives outside the workspace, which is the point: a workspace that knows it is on
	// connect v1.20.0 can answer a question about connect against v1.20.0, instead of
	// against whatever the open web happens to rank first.
	//
	// Distinct from KindModule (a magus host module a magusfile calls, e.g. fs) and
	// from KindSymbol (a definition, which for an external package comes from a SCIP
	// index rather than a manifest). A package and the symbols it defines are the same
	// dependency seen from two sides: the manifest says what is INSTALLED, the SCIP
	// monikers say what is actually IMPORTED, and neither answers the other's question.
	KindPackage = "package"

	// KindLink is an external http(s) document a comment or a markdown page cites,
	// keyed by its normalized URL. It exists only for a citation that resolves to
	// nothing in the workspace: a URL naming a page or a source file this workspace
	// holds becomes an edge to THAT node instead, so a citation of our own prose and
	// a citation of an upstream vendor's are not the same kind of thing.
	//
	// It is the second kind whose subject lives outside the workspace (KindPackage is
	// the first), and the graph never fetches it. A link node asserts that something
	// here points there, never that anything is at the other end.
	KindLink = "link"

	// KindMarker is one `magus:<family>[:<verb>] <args>` token written into a source or
	// doc line, keyed "marker:<rel path>:<line>". It is a declaration, so its edges carry
	// ConfidenceDeclared. A begin/end pair folds into one node with a line range.
	KindMarker = "marker"

	// KindDiagram is a diagram a Buzz diagram\of call builds, keyed "diagram:<id>" by its
	// literal id. It is read from source, never rendered, so the graph build stays
	// independent of the diagram engine.
	KindDiagram = "diagram"
)

// RelationID is a stable directed predicate in the knowledge graph. It is string-backed
// for JSON/YAML/protobuf compatibility, but distinct from arbitrary prose so builders
// and consumers cannot accidentally supply an unchecked label as a relation.
type RelationID string

// Knowledge edge relations. Values are stable wire strings.
const (
	RelationDependsOn    RelationID = "depends_on"    // project->project/package; target->target
	RelationContains     RelationID = "contains"      // structural containment; see KnowledgeRelationDefinitions
	RelationUses         RelationID = "uses"          // target->spell/op; spell/op->tool
	RelationReferences   RelationID = "references"    // charm->target; file->symbol; doc->doc; marker->dir/doc
	RelationDocuments    RelationID = "documents"     // doc->spell/diagnostic/module; doc/docsection->target
	RelationCalls        RelationID = "calls"         // function->function; symbol->symbol; dir->dir, declared
	RelationImplements   RelationID = "implements"    // symbol->symbol; implementer->interface, from SCIP relationships
	RelationImports      RelationID = "imports"       // file->file/import; dir->dir, folded from package imports
	RelationRationaleFor RelationID = "rationale_for" // rationale->function/file
	RelationEmits        RelationID = "emits"         // project/target->diagnostic, runtime
	RelationOwns         RelationID = "owns"          // owner->project/dir/file, from CODEOWNERS
	RelationDefines      RelationID = "defines"       // file->symbol, from a SCIP index
	RelationProduces     RelationID = "produces"      // target->file/doc, from magus.outputs
	RelationConsumes     RelationID = "consumes"      // target->file/doc, from magus.inputs
	RelationAuthored     RelationID = "authored"      // author->file, from git history
	// RelationAnnotates completes the trio for the three ways knowledge attaches to code, kept
	// distinct because their provenance differs: documents is doc->entity, rationale_for is
	// an in-code marker->function, and annotates is a human note->entity. A note attaches to
	// an ENTITY and never to a position inside one, which is what lets its breakage be
	// reported rather than silently drifting.
	RelationAnnotates RelationID = "annotates" // note->any known entity, from the notes store
)

// RelationDepicts links a diagram to each directory or project it draws.
// It reads the literal magus\graph().dir calls in the function that builds it.
const RelationDepicts RelationID = "depicts"

// RelationCoChanges links two files changed in the same commits, from git history. It is
// symmetric and stored once, with the lesser path as the source.
const RelationCoChanges RelationID = "co_changes"

// RelationSplits links a file to the root it was split from: R_<suffix>.go to R.go in one
// directory, the longest such root. Its attrs say why the split exists: a class of concept,
// platform, generated or test, and whether the two share a symbol.
const RelationSplits RelationID = "splits"

// KnowledgeEndpointShape is one permitted subject/object-kind pair for a relation.
// These are validation shapes in the closed-world sense: unlike OWL domain/range
// axioms, they do not infer a node's kind; they reject an edge whose already-known
// endpoint kinds are not explicitly listed.
type KnowledgeEndpointShape struct {
	SourceKind string `json:"source_kind" yaml:"source_kind"`
	TargetKind string `json:"target_kind" yaml:"target_kind"`
}

// KnowledgeRelationDefinition is the canonical meaning and presentation of one
// directed relation. InverseOf names another real predicate only when both directions
// are independently assertable; ReverseLabel is presentation for walking this edge
// backward and does not invent an inverse edge. Symmetric is true only when the same
// asserted predicate has identical meaning in either direction.
type KnowledgeRelationDefinition struct {
	ID           RelationID               `json:"id" yaml:"id"`
	Description  string                   `json:"description" yaml:"description"`
	ForwardLabel string                   `json:"forward_label" yaml:"forward_label"`
	ReverseLabel string                   `json:"reverse_label" yaml:"reverse_label"`
	Shapes       []KnowledgeEndpointShape `json:"shapes" yaml:"shapes"`
	InverseOf    RelationID               `json:"inverse_of,omitempty" yaml:"inverse_of,omitempty"`
	Symmetric    bool                     `json:"symmetric,omitempty" yaml:"symmetric,omitempty"`
}

// Label returns the canonical readable predicate in the direction an edge is walked.
func (d KnowledgeRelationDefinition) Label(forward bool) string {
	if forward {
		return d.ForwardLabel
	}
	return d.ReverseLabel
}

// Arrow returns the presentation arrow for an asserted edge in the direction it is
// walked. The text label remains required; this glyph is a visual cue, not semantics.
func (d KnowledgeRelationDefinition) Arrow(forward bool) string {
	if d.Symmetric {
		return "↔"
	}
	if forward {
		return "→"
	}
	return "←"
}

func endpointShapes(source string, targets ...string) []KnowledgeEndpointShape {
	out := make([]KnowledgeEndpointShape, len(targets))
	for i, target := range targets {
		out[i] = KnowledgeEndpointShape{SourceKind: source, TargetKind: target}
	}
	return out
}

func joinEndpointShapes(groups ...[]KnowledgeEndpointShape) []KnowledgeEndpointShape {
	var out []KnowledgeEndpointShape
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

// knowledgeRelationDefinitions is the closed relation vocabulary. It is intentionally
// data rather than parallel switches: validation, structured output, fingerprints, and
// human rendering all read this same registry.
var knowledgeRelationDefinitions = []KnowledgeRelationDefinition{
	{ID: RelationDependsOn, Description: "declares a build or package dependency", ForwardLabel: "depends on", ReverseLabel: "required by", Shapes: joinEndpointShapes(
		endpointShapes(KindProject, KindProject, KindPackage), endpointShapes(KindTarget, KindTarget))},
	{ID: RelationContains, Description: "structurally contains an entity", ForwardLabel: "contains", ReverseLabel: "part of", Shapes: joinEndpointShapes(
		endpointShapes(KindProject, KindTarget, KindDir, KindFile, KindDoc),
		endpointShapes(KindDir, KindDir, KindFile, KindDoc),
		endpointShapes(KindSpell, KindOp), endpointShapes(KindModule, KindMethod),
		endpointShapes(KindFile, KindFunction, KindMarker, KindDiagram), endpointShapes(KindDoc, KindDocSection, KindMarker),
		endpointShapes(KindDocSection, KindDocSection))},
	{ID: RelationUses, Description: "invokes or executes an operation, spell, or program", ForwardLabel: "uses", ReverseLabel: "used by", Shapes: joinEndpointShapes(
		endpointShapes(KindTarget, KindSpell, KindOp), endpointShapes(KindSpell, KindTool), endpointShapes(KindOp, KindTool))},
	{ID: RelationReferences, Description: "names another entity without invoking or containing it", ForwardLabel: "references", ReverseLabel: "referenced by", Shapes: joinEndpointShapes(
		endpointShapes(KindCharm, KindTarget), endpointShapes(KindFile, KindSymbol),
		// A citation written in CODE: a URL in a comment, pointing at an upstream page
		// (link), at this workspace's own prose (doc, docsection), or at another path in
		// the tree (file, dir). Code references what it cites; it never documents it.
		endpointShapes(KindFile, KindLink, KindDoc, KindDocSection, KindFile, KindDir),
		endpointShapes(KindDoc, KindDoc, KindLink, KindDocSection),
		// A marker's first argument resolved: a diagram page or section for diagram, the
		// destination package's directory for calls.
		endpointShapes(KindMarker, KindDir, KindDoc, KindDocSection))},
	// A page that cites a source path is claiming to describe it, which is what
	// `documents` already means, so the docs-to-source direction reuses it rather than
	// minting a near-synonym. The subject kind is what separates the two: a doc
	// documents source, a comment in that source only references what it cites.
	//
	// A fenced `magus run <target>` in prose documents that target, so a drift check can
	// hold the page to a target that exists.
	{ID: RelationDocuments, Description: "provides documentation for a domain entity", ForwardLabel: "documents", ReverseLabel: "documented by", Shapes: joinEndpointShapes(
		endpointShapes(KindDoc, KindSpell, KindDiagnostic, KindModule, KindFile, KindDir, KindDoc, KindTarget, KindSymbol),
		endpointShapes(KindDocSection, KindTarget, KindFile, KindDir, KindSymbol))},
	// dir->dir is a `magus:calls` marker's claim about the package holding it, so it is
	// the one calls shape whose edges are ConfidenceDeclared and carry AttrTransport.
	{ID: RelationCalls, Description: "invokes another callable, or declares a call into another package", ForwardLabel: "calls", ReverseLabel: "called by", Shapes: joinEndpointShapes(
		endpointShapes(KindFunction, KindFunction), endpointShapes(KindSymbol, KindSymbol), endpointShapes(KindDir, KindDir))},
	// implementer -> interface, like calls: the edge points at what the source depends on,
	// so an ordering that reads dependencies first puts the interface before its
	// implementations.
	{ID: RelationImplements, Description: "implements an interface or overrides an interface method", ForwardLabel: "implements", ReverseLabel: "implemented by", Shapes: endpointShapes(KindSymbol, KindSymbol)},
	// dir->dir folds every language's package imports once at ingest, so a reader walks
	// stored edges instead of refolding the symbol shard.
	{ID: RelationImports, Description: "imports another source file, package, or unresolved import", ForwardLabel: "imports", ReverseLabel: "imported by", Shapes: joinEndpointShapes(
		endpointShapes(KindFile, KindFile, KindImport), endpointShapes(KindDir, KindDir))},
	{ID: RelationRationaleFor, Description: "records source-local rationale for code", ForwardLabel: "explains", ReverseLabel: "explained by", Shapes: endpointShapes(KindRationale, KindFunction, KindFile, KindSymbol)},
	{ID: RelationEmits, Description: "has emitted a diagnostic in an observed run", ForwardLabel: "emits", ReverseLabel: "emitted by", Shapes: joinEndpointShapes(
		endpointShapes(KindProject, KindDiagnostic), endpointShapes(KindTarget, KindDiagnostic))},
	{ID: RelationOwns, Description: "declares ownership through CODEOWNERS", ForwardLabel: "owns", ReverseLabel: "owned by", Shapes: endpointShapes(KindOwner, KindProject, KindDir, KindFile)},
	{ID: RelationDefines, Description: "defines an indexed code symbol", ForwardLabel: "defines", ReverseLabel: "defined by", Shapes: endpointShapes(KindFile, KindSymbol)},
	{ID: RelationProduces, Description: "declares a generated file or document output", ForwardLabel: "produces", ReverseLabel: "produced by", Shapes: endpointShapes(KindTarget, KindFile, KindDoc)},
	{ID: RelationConsumes, Description: "declares a file or document input", ForwardLabel: "consumes", ReverseLabel: "consumed by", Shapes: endpointShapes(KindTarget, KindFile, KindDoc)},
	{ID: RelationAuthored, Description: "attributes a file to a git contributor", ForwardLabel: "authored", ReverseLabel: "authored by", Shapes: endpointShapes(KindAuthor, KindFile)},
	{ID: RelationDepicts, Description: "draws a directory or project in a diagram", ForwardLabel: "depicts", ReverseLabel: "depicted by", Shapes: endpointShapes(KindDiagram, KindDir, KindProject)},
	{ID: RelationCoChanges, Description: "changed in the same commits, from git history", ForwardLabel: "changes with", ReverseLabel: "changes with", Symmetric: true, Shapes: endpointShapes(KindFile, KindFile)},
	{ID: RelationSplits, Description: "was split out of a root file it shares a name stem with", ForwardLabel: "splits", ReverseLabel: "split into", Shapes: endpointShapes(KindFile, KindFile)},
	{ID: RelationAnnotates, Description: "attaches a human-authored note to an existing entity", ForwardLabel: "is about", ReverseLabel: "NOTE", Shapes: endpointShapes(KindNote,
		KindProject, KindTarget, KindSpell, KindOp, KindTool, KindCharm, KindModule,
		KindMethod, KindDiagnostic, KindDoc, KindDocSection, KindFile, KindDir,
		KindFunction, KindImport, KindRationale, KindOwner, KindSymbol, KindAuthor,
		KindNote, KindPackage, KindLink, KindMarker, KindDiagram)},
}

// KnowledgeRelationDefinitions returns a deep copy of the canonical relation
// vocabulary in stable ID order. Callers may safely sort or mutate the result.
func KnowledgeRelationDefinitions() []KnowledgeRelationDefinition {
	out := make([]KnowledgeRelationDefinition, len(knowledgeRelationDefinitions))
	copy(out, knowledgeRelationDefinitions)
	for i := range out {
		out[i].Shapes = slices.Clone(out[i].Shapes)
	}
	slices.SortFunc(out, func(a, b KnowledgeRelationDefinition) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out
}

// KnowledgeRelation resolves one canonical relation definition.
func KnowledgeRelation(id RelationID) (KnowledgeRelationDefinition, bool) {
	for _, definition := range knowledgeRelationDefinitions {
		if definition.ID == id {
			definition.Shapes = slices.Clone(definition.Shapes)
			return definition, true
		}
	}
	return KnowledgeRelationDefinition{}, false
}

// KnowledgeRelationAllows reports whether an edge of this relation may run between
// these two node kinds.
//
// An UNDECLARED relation answers false: the set is closed, so a predicate nothing
// declares has no permitted shape rather than every shape.
func KnowledgeRelationAllows(id RelationID, sourceKind, targetKind string) bool {
	for _, definition := range knowledgeRelationDefinitions {
		if definition.ID != id {
			continue
		}
		return slices.ContainsFunc(definition.Shapes, func(s KnowledgeEndpointShape) bool {
			return s.SourceKind == sourceKind && s.TargetKind == targetKind
		})
	}
	return false
}

// KnowledgeRelationFingerprint identifies the exact relation vocabulary independently
// of graph content. It changes when a label, endpoint shape, or characteristic changes.
func KnowledgeRelationFingerprint() string {
	h := sha256.New()
	for _, definition := range KnowledgeRelationDefinitions() {
		_, _ = h.Write([]byte(definition.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(definition.Description))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(definition.ForwardLabel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(definition.ReverseLabel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(definition.InverseOf))
		if definition.Symmetric {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
		for _, shape := range definition.Shapes {
			_, _ = h.Write([]byte(shape.SourceKind))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(shape.TargetKind))
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// Edge confidence. Extracted edges are read directly off a parsed source (score
// 1.0); inferred edges come from a documented rubric (fuzzy doc mentions, etc.)
// and carry a sub-1.0 score. Declared edges come from a marker (score 1.0): the fact is
// the author's claim, and nothing in the code verifies it.
const (
	ConfidenceExtracted = "extracted"
	ConfidenceInferred  = "inferred"
	ConfidenceDeclared  = "declared"
)

// MarkerFamily is the <family> segment of a `magus:<family>[:<verb>]` marker. The set is
// closed: a scanner meeting any other family raises UnknownMarkerFamily rather than
// skipping the line.
type MarkerFamily string

const (
	MarkerDiagram  MarkerFamily = "diagram"  // a backref to a diagram id
	MarkerCalls    MarkerFamily = "calls"    // a declared network call: <dst dir> <transport>
	MarkerSkills   MarkerFamily = "skills"   // the AGENTS.md skills block; stamp pairs only
	MarkerObserved MarkerFamily = "observed" // a generated diagram block; stamp pairs only
	MarkerHarness  MarkerFamily = "harness"  // a host hook command a harness spell wrote; see HarnessOwnedMarker
)

// MarkerVerb is a marker node's shape after folding: a point marker is one line, and a
// `:begin`/`:end` pair folds into one block node spanning AttrLine through AttrEndLine.
type MarkerVerb string

const (
	MarkerPoint MarkerVerb = "point"
	MarkerBlock MarkerVerb = "block"
)

// Attribute keys the marker, import and layer facts write. Values are strings, as every
// node attr is. A marker's `k=v;` stamp pairs ride as one attr per pair under their own
// keys, so no key here may be used as a stamp key.
const (
	AttrMarkerFamily = "family" // marker: a MarkerFamily
	AttrMarkerVerb   = "verb"   // marker: a MarkerVerb
	AttrMarkerArgs   = "args"   // marker: the raw argument text after the token
	AttrLine         = "line"   // marker: the 1-based line of the token, or of :begin; defines edge: of the definition
	AttrEndLine      = "end_line"
	AttrTransport    = "transport" // dir->dir calls edge: how the call travels (http, grpc, exec, ...)
	AttrLayer        = "layer"     // dir: the layer magus.project's "layers" key declares for it
	// AttrLanguage is single-valued: on a dir, the language of the package the directory
	// holds (the one its imports were folded from); on an imports edge, the language that
	// import was read in. dir_languages is the separate multi-valued roll-up.
	AttrLanguage = "language"
	// AttrBuildTags is the comma-joined build constraint a symbol fact was indexed under
	// ("js,wasm"). Absent on a fact from the default pass.
	AttrBuildTags = "build_tags"
)

// KnowledgeTiming is one target's observed run cost, gathered from the local
// timing history and folded onto the target node in the isolated @runtime shard
// (observed, non-deterministic, never remote-shared). It is an assembly input, not
// a wire type: Project and Target name the node, the rest annotate it. Samples is
// the duration-percentile sample count; HitRateSamples is the hit-rate denominator
// (hits + misses), so a consumer can tell a cold rate from a settled one.
type KnowledgeTiming struct {
	Project        string
	Target         string
	P75Ms          int64
	Samples        int
	HitRate        float64
	HitRateSamples int
}

// KnowledgeOutputRef is one target's most recent captured-output reference, gathered
// from the local output store (see internal/cache OutputStore) and folded onto the target
// node as observed attrs in the @runtime shard (non-deterministic, never remote-shared).
// Like KnowledgeTiming it is an assembly input, not a wire type: Project and Target name
// the node, Ref is the output reference id (the "ref1a2b3c" token) minted for that run,
// and OK is whether that run succeeded. It lets an agent go query -> target node -> the
// last captured output in two hops. The forecast history the timing attrs ride does not
// (and by its cache-safety lock must not) record refs, so the output store is the source.
type KnowledgeOutputRef struct {
	Project string
	Target  string
	Ref     string
	OK      bool
}

// KnowledgeVCS is one file's git history metadata (an assembly input, not part of the
// exported graph), folded onto the file node as attrs in the @vcs shard. It is EXTRACTED
// from git, not inferred, and deterministic per commit: the same HEAD yields the same
// values, so the shard is remote-shareable (unlike @runtime). Path is workspace-relative
// and matches a file node's Source. Commits is the number of commits touching the file
// within the scanned window; LastCommit/LastModified/LastAuthor are the most recent such
// commit's short SHA, author time, and author name; the last is the EMERGENT maintainer,
// comparable against a file's DECLARED CODEOWNERS owner.
//
// The json tags are this type's CACHE format: the scan is expensive enough to persist
// between builds, so the names on disk are pinned here rather than left to follow Go
// identifiers.
type KnowledgeVCS struct {
	Path         string    `json:"path"`
	LastCommit   string    `json:"last_commit"`
	LastModified time.Time `json:"last_modified"`
	LastAuthor   string    `json:"last_author"`
	// Authors is the distinct set of authors who touched the file within the scanned
	// window (sorted), the source for the `author --authored--> file` edges. LastAuthor
	// is one of them (the most recent).
	Authors []string `json:"authors"`
	Commits int      `json:"commits"`
}

// KnowledgeCoChange is a pair of files changed in the same commits, an assembly input for
// the `co_changes` edges. A < B. Support is the commits touching both; Confidence is
// Support over the commit count of the less-changed file. It is not CoChange: that one
// pairs projects, counts and carries no confidence, and the semantics differ, so the copy
// stays.
type KnowledgeCoChange struct {
	A          string  `json:"a"`
	B          string  `json:"b"`
	Support    int     `json:"support"`
	Confidence float64 `json:"confidence"`
}

// KnowledgeNote is one human-authored note from the declared notes store (an assembly
// input, not a wire type). Path is workspace-relative and is what the @vcs shard joins on
// to attribute the note to whoever wrote it: the reason notes live in the checkout at all.
//
// Anchors are the entities the note attaches to, already resolved to node IDs by the
// caller: assembly emits an edge only for an anchor that resolves, because an edge to a
// node that does not exist is dangling in the graph and `magus notes verify` is the right
// place to report that instead.
type KnowledgeNote struct {
	Name    string
	Title   string
	Path    string
	Tags    []string
	Anchors []string
}

// KnowledgeSymbol is one code symbol ingested from a SCIP index (an assembly input,
// not a wire type). magus never parses source; a per-language indexer emits the
// index file and this is the language-agnostic shape the reader distills it to. Key
// is the version-stripped, stable moniker key (it becomes the node ID via symbolID);
// Moniker is the original. SymbolKind is the SCIP classifier (function/type/...),
// distinct from the node's own kind (always "symbol"). Defs are the files that define
// the symbol (usually one); Refs are the files that use it, one entry per file (never
// per occurrence, the scale decision) with a count and a capped line list.
type KnowledgeSymbol struct {
	Key        string
	Moniker    string
	Label      string
	Language   string
	SymbolKind string
	// Source is "<path>:<line>" of the definition, or empty when only references
	// were seen (the definition lives in another index).
	Source string
	// DefEndLine is the 1-based last line of the definition's BODY, from the SCIP
	// occurrence's enclosing range, or 0 when the indexer emits none (which is the honest
	// answer rather than a guess; see Calls, which makes the same trade).
	//
	// Source alone gives a start with no end, which is enough to point a reader at a
	// definition but not enough to fingerprint one. Pairing them bounds the exact lines a
	// symbol occupies, so a consumer can tell "this symbol still exists" from "this symbol
	// still exists and says the same thing".
	DefEndLine int
	// Namespace is the key of the innermost namespace the moniker declares this symbol in
	// (its own key for a namespace symbol), or empty when the moniker names none. It is what
	// joins a symbol to its package without reading paths, which differ per language.
	Namespace string
	// Signature is the declaration as the indexer rendered it, or empty when it rendered
	// none. It is compared byte for byte and never parsed: magus models no language, so two
	// renderings are one signature only when the same indexer produced both.
	Signature string
	// Doc is the doc comment the indexer recorded, without any signature it rendered as a
	// code block, or empty when it recorded none.
	Doc string
	// BodyDigest fingerprints the definition's source lines, Source through DefEndLine (the
	// definition line alone when the indexer emits no extent), read from the tree the index
	// was built over. Two sides with equal digests defined the symbol identically. Empty when
	// the lines could not be read.
	BodyDigest string
	// BodyShape and BodyTokens are BodyShape's digest and token count over the same lines:
	// equal shapes are copies that differ only in names and literal values. Empty and zero
	// when the lines could not be read or the language has no lexer.
	BodyShape  string
	BodyTokens int
	// BranchIdents are BranchIdents' identifiers over the same lines: what the body switches
	// on or tests bare. Nil for a decision table, and when the lines could not be read or the
	// language has no lexer.
	BranchIdents []string
	// PackageName is the package clause a namespace symbol's defining file declares, which
	// is what an importer calls it unless it writes an alias. Empty for any other symbol and
	// for a language with no package clause (only Go is read).
	PackageName string
	// SourceLines and SourceBytes size the file Source names, counted from the same read
	// that computes BodyDigest. Zero when that read did not happen.
	SourceLines int
	SourceBytes int
	// SourceGenerated reports that the file Source names opens with the generated-code
	// header [GeneratedSource] reads, from the same read. Its shape is its generator's, so
	// no conformance check measures it.
	SourceGenerated bool
	// Complexity is one plus the decision points an AST-reading
	// indexer counted, or 0 when it did not count.
	Complexity int
	Defs       []string
	// Definitions holds each defining file's first definition with that file's own doc, in
	// Defs order, when Defs names more than one file: a function written once per GOOS has
	// one key and a doc per file. It lists the file Source names too, so a reader walks one
	// list. Empty for a symbol defined in one file, where Source and Doc already say it.
	Definitions []KnowledgeSymbolDefinition
	Refs        []KnowledgeSymbolRef
	// Calls are the workspace-defined symbols referenced from inside this symbol's own
	// definition body, attributed by the SCIP occurrence's enclosing range. Collapsed per
	// (caller, callee), the same scale decision Refs makes per (file, symbol), so a hot
	// callee yields one entry per caller, never one per call site. Empty when the indexer
	// emits no enclosing ranges, which is the honest answer rather than a guess.
	Calls []KnowledgeSymbolCall
	// Implements are the keys of the workspace-defined interfaces, or interface methods,
	// this symbol implements, as the indexer's implementation relationships say. Sorted and
	// deduplicated; an interface outside the workspace has no definition to navigate to, so
	// it is dropped, the same trade Calls makes. Empty when the indexer emits no
	// implementation relationships.
	Implements []string
}

// KnowledgeSymbolDefinition is one file's definition of a symbol. SCIP records a symbol's
// doc once per document, so a file is the finest grain a doc has.
type KnowledgeSymbolDefinition struct {
	// Source is "<path>:<line>" of the file's first definition of the symbol.
	Source string
	// Doc is the doc comment the indexer recorded in that file, as KnowledgeSymbol.Doc.
	Doc string
}

// CountLines reports how many lines b holds, the number an editor or `sed -n 'N,Mp'`
// addresses: a final line without a trailing newline still counts, and an empty file has
// none.
func CountLines(b []byte) int {
	n := bytes.Count(b, []byte{'\n'})
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// SplitSourceLines splits file content into its lines, the indexing BodyDigest uses:
// element i is line i+1.
func SplitSourceLines(b []byte) [][]byte { return bytes.Split(b, []byte("\n")) }

// generatedHeader is the line Go's convention marks generated source with
// (https://go.dev/s/generatedcode); generators for other languages write it too.
var generatedHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// GeneratedSource reports whether a file split by SplitSourceLines carries the
// generated-code header: `// Code generated ... DO NOT EDIT.` on a line of its own before
// the first line that is neither blank nor a `//` comment.
func GeneratedSource(lines [][]byte) bool {
	for _, line := range lines {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if generatedHeader.Match(line) {
			return true
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 && !bytes.HasPrefix(trimmed, []byte("//")) {
			return false
		}
	}
	return false
}

// BodyDigest fingerprints lines start through end (1-based, inclusive) of a file split by
// SplitSourceLines, the value KnowledgeSymbol.BodyDigest records. ok is false when the
// range does not fit the file.
func BodyDigest(lines [][]byte, start, end int) (digest string, ok bool) {
	if start < 1 || end < start || end > len(lines) {
		return "", false
	}
	sum := sha256.Sum256(bytes.Join(lines[start-1:end], []byte("\n")))
	return hex.EncodeToString(sum[:8]), true
}

// BodyShape fingerprints the lexical shape of lines start through end, indexed as
// BodyDigest indexes them: comments are dropped, each identifier that is not a keyword
// becomes the index of its first occurrence, and each string or number literal becomes
// its kind. Two bodies with equal digests differ at most in names and literal values.
// tokens counts the tokens hashed. ok is false when the range does not fit the file or
// language has no lexer here; only "go" has one.
func BodyShape(lines [][]byte, start, end int, language string) (digest string, tokens int, ok bool) {
	if start < 1 || end < start || end > len(lines) || language != "go" {
		return "", 0, false
	}
	src := bytes.Join(lines[start-1:end], []byte("\n"))
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, 0)

	var shape []byte
	first := map[string]int{}
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		switch {
		case tok == token.IDENT:
			n, seen := first[lit]
			if !seen {
				n = len(first)
				first[lit] = n
			}
			shape = append(shape, '$')
			shape = strconv.AppendInt(shape, int64(n), 10)
		case tok.IsLiteral(), tok.IsOperator(), tok.IsKeyword():
			// A literal hashes as its kind, and a semicolon the scanner inserted at a line
			// end as a typed one.
			shape = append(shape, tok.String()...)
		default:
			shape = append(shape, lit...)
		}
		shape = append(shape, 0)
		tokens++
	}
	sum := sha256.Sum256(shape)
	return hex.EncodeToString(sum[:8]), tokens, true
}

// BranchIdents returns the identifiers lines start through end, indexed as BodyDigest
// indexes them, use bare as a switch subject or an if or else-if condition, optionally
// negated (`switch mode {`, `if !strict {`), sorted and distinct. A selector subject
// (`switch r.Level`) and a condition with an operator never count. It returns nil for a
// decision table, a body whose one top-level statement is that switch or if chain, since
// branching is then the function's whole job; for a range that does not fit the file; and
// for a language with no lexer here (only "go" has one).
func BranchIdents(lines [][]byte, start, end int, language string) []string {
	if start < 1 || end < start || end > len(lines) || language != "go" {
		return nil
	}
	src := bytes.Join(lines[start-1:end], []byte("\n"))
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, 0)
	type scanned struct {
		tok token.Token
		lit string
	}
	var toks []scanned
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		toks = append(toks, scanned{tok, lit})
	}

	// The body opens at the first brace outside the signature's parentheses and brackets;
	// a statement starts at depth 1 after that brace or a semicolon.
	var idents []string
	depth, nest, statements := 0, 0, 0
	first := token.ILLEGAL
	startsStatement := false
	for i, t := range toks {
		switch t.tok {
		case token.LPAREN, token.LBRACK:
			nest++
		case token.RPAREN, token.RBRACK:
			nest--
		case token.LBRACE:
			if depth > 0 || nest == 0 {
				depth++
				startsStatement = depth == 1
				continue
			}
		case token.RBRACE:
			if depth > 0 {
				depth--
			}
		case token.SEMICOLON:
			startsStatement = depth == 1
			continue
		}
		if startsStatement && depth == 1 && t.tok != token.RBRACE {
			statements++
			if statements == 1 {
				first = t.tok
			}
		}
		startsStatement = false
		if t.tok != token.IF && t.tok != token.SWITCH {
			continue
		}
		j := i + 1
		if j < len(toks) && toks[j].tok == token.NOT {
			j++
		}
		if j+1 < len(toks) && toks[j].tok == token.IDENT && toks[j+1].tok == token.LBRACE {
			idents = append(idents, toks[j].lit)
		}
	}
	if statements == 1 && (first == token.IF || first == token.SWITCH) || len(idents) == 0 {
		return nil
	}
	slices.Sort(idents)
	return slices.Compact(idents)
}

// importSpec is one Go import spec on its own line, `a "p"` or `import a "p"`, with an
// optional trailing comment; the first group is the name written before the path.
var importSpec = regexp.MustCompile("^(?:import\\s+)?([\\p{L}_][\\p{L}\\p{N}_]*)\\s+(?:\"[^\"]*\"|`[^`]*`)\\s*(?://.*)?$")

// ImportAlias returns the alias written on the 1-based import spec line of a file split by
// SplitSourceLines, `a "p"` or `import a "p"`. It returns "" for a spec with no alias, a
// blank or dot import, any line that is not an import spec, a line outside the file, and
// any language but "go".
func ImportAlias(lines [][]byte, line int, language string) string {
	if language != "go" || line < 1 || line > len(lines) {
		return ""
	}
	m := importSpec.FindSubmatch(bytes.TrimSpace(lines[line-1]))
	// `import "p"` matches with the keyword as the name, and the keyword is never an alias.
	if len(m) < 2 || string(m[1]) == "_" || string(m[1]) == "import" {
		return ""
	}
	return string(m[1])
}

// KnowledgePackage is one third-party dependency read out of a project's manifest:
// which package manager governs it, its name in that manager's namespace, and the
// version the manifest resolves to.
//
// Manager is not decoration and not derivable from Name. It is what keeps the npm
// package `foo` and the Go module `foo` from colliding on one node: the same
// collision internal/symbols/scip.go's parseMoniker already folds the manager into
// its key to avoid, and for the same reason.
//
// Version is what the manifest RESOLVES to, never a range. Go states exact versions
// in go.mod, so the manifest is the resolved list; ecosystems whose manifest holds a
// range (npm's ^4.2.0) must read their lockfile instead, which is what
// spells.Manifest.LockCandidates leads to. A record here always carries a pin: an
// unresolvable dependency is omitted rather than recorded with a range, because a
// range presented as a version is exactly the version skew this exists to end.
type KnowledgePackage struct {
	Manager string
	Name    string
	Version string
	// Indirect marks a transitive dependency (go.mod's `// indirect`). Kept because
	// "do we depend on this directly" changes the answer to whether a version is ours
	// to bump, and because a direct dependency is the one worth reading docs about.
	Indirect bool
	// Replaced marks a dependency a replace directive redirects. Its Version is the
	// replacement's, which is what actually builds (so the node stays truthful about
	// what is on disk), and this flag is what stops a reader concluding the manifest's
	// original requirement is what shipped.
	Replaced bool
}

// SymbolIndexFreshness is the state of a project's cached SCIP index relative to its
// current sources, reported by `magus server status` and the dashboard.
type SymbolIndexFreshness string

const (
	SymbolIndexFresh    SymbolIndexFreshness = "up-to-date"  // index reflects current sources
	SymbolIndexStale    SymbolIndexFreshness = "out-of-date" // sources changed since the index was built
	SymbolIndexNotBuilt SymbolIndexFreshness = "not-indexed" // no index has been produced yet
	// SymbolIndexUnvouched is an index no cache key can vouch for: a tool the index step
	// keys on runs but cannot be probed (MGS3035). Detail carries why.
	SymbolIndexUnvouched SymbolIndexFreshness = "unvouched"
)

// SymbolIndexStatus is one symbol-capable project's index freshness, for status output.
// Project carries both the machine path and the human name so the workspace-root project
// renders as its repo name, not the bare ".".
//
// Project and Op identify the index: a project bound to two indexing spells has an entry
// per indexer op.
type SymbolIndexStatus struct {
	Project   ProjectRef           `json:"project"`
	Op        string               `json:"op,omitempty"`
	Language  string               `json:"language,omitempty"`
	Freshness SymbolIndexFreshness `json:"freshness"`
	// Detail says why, for a freshness that needs it; empty otherwise.
	Detail string `json:"detail,omitempty"`
	// Changed lists, for a stale index, the workspace-relative sources modified since it
	// was built, sorted, and ChangedCount how many there are. Changed may stop short of
	// ChangedCount, so a long list stays bounded. A deleted source leaves nothing to stat,
	// so it is never listed.
	Changed      []string `json:"changed,omitempty"`
	ChangedCount int      `json:"changed_count,omitzero"`
}

// KnowledgeSymbolRef is one referencing file: its path, how many times the symbol
// appears, and a capped list of the first occurrence lines (bounded so a hot symbol
// cannot blow up the edge's provenance).
type KnowledgeSymbolRef struct {
	Path  string
	Count int
	Lines []int
	// Alias is the name the file imports a namespace symbol under, as ImportAlias reads its
	// import line, or empty when it writes none.
	Alias string
}

// KnowledgeSymbolCall is one callee reached from inside a symbol's definition body: the
// callee's version-stripped key (the same key that becomes its node ID) and how many
// occurrences were attributed. It carries no line list on purpose: the call sites are
// already recorded on the caller file's `references` edge, and duplicating them per pair
// would be pure shard weight at this edge count.
type KnowledgeSymbolCall struct {
	Key   string
	Count int
}

// KnowledgeVerdict distinguishes a verified absence from an incomplete lookup.
// Callers can rely on VerdictAbsent only when the search covered every source.
type KnowledgeVerdict string

const (
	VerdictFound   KnowledgeVerdict = "found"   // the lookup returned something
	VerdictAbsent  KnowledgeVerdict = "absent"  // nothing matched, and everything that could match was searched
	VerdictUnknown KnowledgeVerdict = "unknown" // nothing matched, but part of the workspace was not searchable
)

// KnowledgeUnknownReason says WHY an answer is unknown, because the causes have
// different fixes: one needs an index built, one needs a different query, and one means
// magus could not even establish what it had searched.
type KnowledgeUnknownReason string

const (
	// ReasonSymbolIndexMissing: a project declares a SCIP index magus could not read.
	// Fix: build it.
	ReasonSymbolIndexMissing KnowledgeUnknownReason = "symbol-index-missing"
	// ReasonSymbolsNotLoaded: this lookup never merged the symbol shards, so no code
	// symbol could have matched whatever the index holds. Fix: ask a question that seeds
	// symbols, or use the verb that always does.
	ReasonSymbolsNotLoaded KnowledgeUnknownReason = "symbols-not-loaded"
	// ReasonCoverageUnknown: the coverage probe itself failed, so magus cannot say what it
	// searched. Reporting this as `absent` would assert exactly the fact it failed to
	// establish, which is the one outcome this whole verdict exists to prevent.
	ReasonCoverageUnknown KnowledgeUnknownReason = "coverage-unknown"
	// ReasonIndexStale: the symbol index was read, but the sources it covers have changed
	// since, so a definition added or moved since the build is not in it. Fix: rebuild the
	// index. Every miss against one reports this, and no hit does: the sites a lookup did
	// return are still facts, and the ones it did not are unverifiable.
	ReasonIndexStale KnowledgeUnknownReason = "index-stale"
)

// KnowledgeSymbolGap is one project whose declared symbol index magus could not read.
// State reuses SymbolIndexFreshness so reporting staleness here later is additive rather
// than a second enum; today only SymbolIndexNotBuilt is emitted, because a gap is an index
// magus could not READ and staleness reaches the answer by its own route, as StaleIndexes.
//
// Language names which of the project's indexes is missing, empty when the declaration
// does not say. Hint is the fix when the reason is an indexer that is not installed.
// Unindexable marks a project whose language nothing indexes: no build closes that gap.
type KnowledgeSymbolGap struct {
	Project     ProjectRef           `json:"project"               yaml:"project"`
	Language    string               `json:"language,omitempty"    yaml:"language,omitempty"`
	State       SymbolIndexFreshness `json:"state"                 yaml:"state"`
	Detail      string               `json:"detail,omitempty"      yaml:"detail,omitempty"`
	Hint        string               `json:"hint,omitempty"        yaml:"hint,omitempty"`
	Unindexable bool                 `json:"unindexable,omitzero"  yaml:"unindexable,omitempty"`
}

// Buildable reports whether `magus graph build` closes g: an index of a language something
// indexes, whose indexer is installed.
func (g KnowledgeSymbolGap) Buildable() bool {
	return !g.Unindexable && g.Hint == ""
}

// Describe renders one gap as "libs/api (not-indexed)", or "libs/api (buzz index
// not-indexed; <hint>)" when it names a language and a fix. It lives here so the CLI, the
// explain text, and the insight report cannot drift into three spellings of one fact.
func (g KnowledgeSymbolGap) Describe() string {
	detail := g.Detail
	if detail == "" {
		detail = string(g.State)
	}
	if g.Language != "" {
		detail = fmt.Sprintf("%s index %s", g.Language, detail)
	}
	if g.Hint != "" {
		detail += "; " + g.Hint
	}
	return fmt.Sprintf("%s (%s)", g.Project.Display(), detail)
}

// DescribeGaps renders a gap list as "libs/api (not-indexed), docs (not-indexed)".
func DescribeGaps(gaps []KnowledgeSymbolGap) string {
	parts := make([]string, len(gaps))
	for i, g := range gaps {
		parts[i] = g.Describe()
	}
	return strings.Join(parts, ", ")
}

// CouldHold reports whether this gap's index could hold a symbol of language. Either side
// unknown (empty) could, so an undeclared language never hides a gap.
func (g KnowledgeSymbolGap) CouldHold(language string) bool {
	return languageCouldMatch(g.Language, language)
}

// KnowledgeStaleIndex is one built symbol index older than the sources it covers. A project
// bound to two indexing spells has one index per indexer op, judged apart, so the language
// says which of them is behind.
type KnowledgeStaleIndex struct {
	// Project is the workspace-relative path, "." for the root.
	Project  string `json:"project"            yaml:"project"`
	Language string `json:"language,omitempty" yaml:"language,omitempty"`
	Op       string `json:"op,omitempty"       yaml:"op,omitempty"`
	// Changed and ChangedCount are SymbolIndexStatus's: the sources modified since the
	// index was built, deletions never among them.
	Changed      []string `json:"changed,omitempty"       yaml:"changed,omitempty"`
	ChangedCount int      `json:"changed_count,omitzero"  yaml:"changed_count,omitempty"`
}

// Describe renders the index as "libs/api (go index)", or the bare project when the
// language is unknown.
func (s KnowledgeStaleIndex) Describe() string {
	if s.Language == "" {
		return s.Project
	}
	return fmt.Sprintf("%s (%s index)", s.Project, s.Language)
}

// CouldHold reports whether this index could hold a symbol of language, on the same terms
// as KnowledgeSymbolGap.CouldHold.
func (s KnowledgeStaleIndex) CouldHold(language string) bool {
	return languageCouldMatch(s.Language, language)
}

func languageCouldMatch(index, symbol string) bool {
	return index == "" || symbol == "" || strings.EqualFold(index, symbol)
}

// CompareStaleIndexes orders stale indexes by project, then language, then op.
func CompareStaleIndexes(a, b KnowledgeStaleIndex) int {
	return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Language, b.Language), cmp.Compare(a.Op, b.Op))
}

// StaleIndexProjects lists the projects stale holds, sorted and once each.
func StaleIndexProjects(stale []KnowledgeStaleIndex) []string {
	out := make([]string, 0, len(stale))
	for _, s := range stale {
		out = append(out, s.Project)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// DescribeStaleIndexes renders a stale list as "libs/api (go index), docs (buzz index)".
func DescribeStaleIndexes(stale []KnowledgeStaleIndex) string {
	parts := make([]string, len(stale))
	for i, s := range stale {
		parts[i] = s.Describe()
	}
	return strings.Join(parts, ", ")
}

// KnowledgeAnswer rides every graph lookup's structured output so a consumer can branch
// on the verdict instead of inferring it from an empty list. Verdict has no omitempty:
// `absent` must be positively asserted, or a reader cannot tell a verified absence from
// an older magus that had no verdict at all.
//
// StaleIndexes is the caveat the text arm has always printed under an answer and the
// structured arms silently dropped: workspace-relative paths of the projects whose built
// symbol index predates the sources it covers. It rides the answer rather than the console
// so `-o json` and MCP cannot lose it: a machine consumer reading only stdout got an
// unqualified `absent` where a human reading the same lookup was told the index was behind.
// StaleIndexDetails is the same caveat one index at a time, naming the language of each, so
// a reader of a project with a Go and a Buzz index can tell which one is behind; StaleIndexes
// names each of those projects once.
//
// Text rides the answer for the same reason and corrects a sharper misreading. A symbol
// lookup that finds nothing reports `absent`, which is TRUE of symbols and false of the
// tree: MAGUS_MCP_TOKEN is a string literal in twelve files and no symbol anywhere, so
// the honest answer is "not a symbol, and here is how many times it appears as text".
// Deliberately NOT a fourth verdict: a verdict classifies an answer that came back
// empty, and this is a non-empty answer to a different question from a different
// evidence base.
//
// A POINTER, not two ints: this package's JSON encoder keeps numeric values exact and
// therefore does not drop a zero int under omitempty, so plain counters would put
// `"text_hits": 0` on every answer magus has ever rendered. Nil means the text half was
// not consulted, which is a different fact from consulting it and finding nothing.
type KnowledgeAnswer struct {
	Verdict      KnowledgeVerdict       `json:"verdict"                 yaml:"verdict"`
	Reason       KnowledgeUnknownReason `json:"reason,omitempty"        yaml:"reason,omitempty"`
	Gaps         []KnowledgeSymbolGap   `json:"gaps,omitempty"          yaml:"gaps,omitempty"`
	StaleIndexes []string               `json:"stale_indexes,omitempty" yaml:"stale_indexes,omitempty"`
	// Off the Buzz boundary until KnowledgeStaleIndex is declared a boundary object in
	// cmd/magus-utils; a script reads StaleIndexes.
	StaleIndexDetails []KnowledgeStaleIndex  `json:"stale_index_details,omitempty" yaml:"stale_index_details,omitempty" buzz:"-"`
	Text              *KnowledgeTextPresence `json:"text,omitempty"          yaml:"text,omitempty"`
	// IndexCause is why Gaps or StaleIndexes exist, as far as magus can observe, and what
	// clears it. Nil when the answer has neither, or when the lookup did not diagnose them.
	IndexCause *KnowledgeIndexCause `json:"index_cause,omitempty" yaml:"index_cause,omitempty"`
}

// IndexBehind reports whether a run could bring the answer's index current,
// the condition IndexCause explains: it is older than its sources, or a gap
// a build closes.
func (a KnowledgeAnswer) IndexBehind() bool {
	return len(a.StaleIndexes) > 0 || slices.ContainsFunc(a.Gaps, KnowledgeSymbolGap.Buildable)
}

// DescribeStale renders the answer's stale indexes as "libs/api (go index), docs", or ""
// when none is stale.
func (a KnowledgeAnswer) DescribeStale() string {
	if len(a.StaleIndexDetails) == 0 {
		// compat(until: no server older than stale_index_details answers a
		// newer CLI, seen as status reporting no version skew): such a server
		// sends only the project paths.
		return strings.Join(a.StaleIndexes, ", ")
	}
	return DescribeStaleIndexes(a.StaleIndexDetails)
}

// KnowledgeIndexCause is the observed reason a checkout's symbol index is missing or
// behind (no server running, a refresh hook that cannot start its binary, a build running
// now) and the command that clears it. Both are sentences; commands in them are
// backquoted.
type KnowledgeIndexCause struct {
	Why  string `json:"why" yaml:"why"`
	Hint string `json:"hint" yaml:"hint"`
}

// KnowledgeTextPresence is what a raw-text search found for a name no symbol index
// holds: how many occurrences, across how many files.
//
// It answers the question `absent` cannot, and it is reported beside the verdict rather
// than replacing it, because "no symbol by that name" stays true either way.
//
// Sites are the first [TextPresenceSiteCap] matches as "path:line", so a reader whose
// index is stale can open the file instead of searching again; More counts the matches
// past the cap.
type KnowledgeTextPresence struct {
	Hits  int      `json:"hits"            yaml:"hits"`
	Files int      `json:"files"           yaml:"files"`
	Sites []string `json:"sites,omitempty" yaml:"sites,omitempty"`
	More  int      `json:"more,omitempty"  yaml:"more,omitempty"`
}

// TextPresenceSiteCap bounds KnowledgeTextPresence.Sites, so a name present thousands of
// times prints a screenful, not the tree.
const TextPresenceSiteCap = 10

// TextHit is one text match: a file and the line in it.
type TextHit struct {
	Path string
	Line int
}

// CountTextPresence counts hits and the files they fall in, keeping the first
// [TextPresenceSiteCap] as "path:line" relative to root.
func CountTextPresence(root string, hits []TextHit) KnowledgeTextPresence {
	files := map[string]bool{}
	var sites []string
	for _, h := range hits {
		files[h.Path] = true
		if len(sites) < TextPresenceSiteCap {
			rel, err := filepath.Rel(root, h.Path)
			if err != nil {
				rel = h.Path
			}
			sites = append(sites, fmt.Sprintf("%s:%d", filepath.ToSlash(rel), h.Line))
		}
	}
	return KnowledgeTextPresence{Hits: len(hits), Files: len(files), Sites: sites, More: len(hits) - len(sites)}
}

// ClassifyAnswer classifies a lookup's result against what magus was actually able to search.
//
// matched reports whether the lookup returned anything. reason is empty when the symbol
// layer was searched (or was irrelevant to the question); set it when the lookup could not
// consult it, or when the coverage probe itself failed. gaps are the projects whose
// declared index could not be read.
//
// A stated reason or any gap makes the answer unknown WHETHER OR NOT the lookup matched.
// That is deliberate and it is the difference from a plain emptiness check: a populated
// list drawn from a half-indexed workspace is as misleading as an empty one, because the
// projects it omits are invisible either way.
func ClassifyAnswer(matched bool, reason KnowledgeUnknownReason, gaps []KnowledgeSymbolGap) KnowledgeAnswer {
	switch {
	case reason != "":
		return KnowledgeAnswer{Verdict: VerdictUnknown, Reason: reason, Gaps: gaps}
	case len(gaps) > 0:
		return KnowledgeAnswer{Verdict: VerdictUnknown, Reason: ReasonSymbolIndexMissing, Gaps: gaps}
	case matched:
		return KnowledgeAnswer{Verdict: VerdictFound}
	default:
		return KnowledgeAnswer{Verdict: VerdictAbsent}
	}
}

// KnowledgeNode is one vertex: a magus-domain entity with stable identity and
// provenance. ID is "<kind>:<qualified-name>" (e.g. "target:pkg/foo:build"),
// stable across builds so external consumers and agent memory can key on it.
type KnowledgeNode struct {
	ID     string            `json:"id"               yaml:"id"`
	Kind   string            `json:"kind"             yaml:"kind"`
	Label  string            `json:"label"            yaml:"label"`
	Doc    string            `json:"doc,omitempty"    yaml:"doc,omitempty"`
	Source string            `json:"source,omitempty" yaml:"source,omitempty"` // path or path:line provenance
	Attrs  map[string]string `json:"attrs,omitempty"  yaml:"attrs,omitempty"`  // kind-specific (charm pointer, MGS URL, ...)
	// Diagnostics are the codes the graph build found on this node, sorted, such as an
	// import that resolves to no file. The build still succeeds.
	Diagnostics []DiagnosticCode `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
	// Cut names each value a size cap cut short, sorted: CutLabel, CutDoc, CutSource, or
	// CutAttr(key) for an attribute. A value named here holds only a prefix of what the
	// workspace holds.
	Cut []string `json:"cut,omitempty" yaml:"cut,omitempty"`
}

// The names a [KnowledgeNode] or [KnowledgeEdge] Cut holds for its fields.
const (
	CutLabel      = "label"
	CutDoc        = "doc"
	CutSource     = "source"
	CutProvenance = "provenance"
)

// CutAttr is the Cut name of attribute key. The prefix keeps an attribute named "doc"
// apart from the Doc field.
func CutAttr(key string) string { return cutAttrPrefix + key }

// CutAttrKey is the attribute key a Cut name holds, and whether it names an attribute.
func CutAttrKey(name string) (string, bool) { return strings.CutPrefix(name, cutAttrPrefix) }

const cutAttrPrefix = "attrs."

// KnowledgeEdge is one directed relation with provenance. Source and Target are
// node IDs. The JSON keys (source/target) match the node-link convention that
// external graph tools consume, so an exported graph opens in Gephi/yEd/etc.
type KnowledgeEdge struct {
	Source     string     `json:"source"               yaml:"source"`
	Target     string     `json:"target"               yaml:"target"`
	Relation   RelationID `json:"relation"             yaml:"relation"`
	Confidence string     `json:"confidence"           yaml:"confidence"`
	Score      float64    `json:"score"                yaml:"score"`
	Provenance string     `json:"provenance,omitempty" yaml:"provenance,omitempty"`
	// Attrs are relation-specific facts about the edge itself (AttrTransport on a declared
	// call, AttrLanguage on a folded import). Not part of the edge's identity: two edges
	// with one (source, target, relation) are one edge.
	Attrs map[string]string `json:"attrs,omitempty" yaml:"attrs,omitempty"`
	// Diagnostics are the codes the graph build found on this edge, sorted, as on a
	// [KnowledgeNode].
	Diagnostics []DiagnosticCode `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
	// Cut names each value a size cap cut short, as [KnowledgeNode] Cut does, with
	// CutProvenance for Provenance.
	Cut []string `json:"cut,omitempty" yaml:"cut,omitempty"`
}

// Retrieval-subcommand definitions (query/explain/path). These complement describe
// ("what is declared"): explain answers "how is it connected".
const (
	KnowledgeQueryDefinition = "query resolves search terms to knowledge-graph " +
		"nodes and returns the ranked matches plus the surrounding neighborhood " +
		"(the induced subgraph, collected up to a node budget)."
	KnowledgeExplainDefinition = "explain shows one node's context: its data, its " +
		"incoming and outgoing edges with provenance, and how many nodes reach it."
	KnowledgePathDefinition = "explain --to connects two nodes: the shortest chain of edges " +
		"between them (edges walked in either direction), with each hop's relation."
)

// KnowledgeMatch is one ranked node from a query.
type KnowledgeMatch struct {
	ID    string `json:"id"    yaml:"id"`
	Kind  string `json:"kind"  yaml:"kind"`
	Label string `json:"label" yaml:"label"`
	// Score is the fused ranking score scaled by 10000 and rounded. Only the order of
	// matches means anything; the magnitude changes with the weight file.
	Score int `json:"score" yaml:"score"`
	// Why says how the match ranked: which query terms it held, in which fields, and its
	// rank in each fused list.
	Why *KnowledgeMatchWhy `json:"why,omitempty" yaml:"why,omitempty"`
	// Staleness and OutrunDays travel with a prose match that ranked DOWN because the
	// thing it describes moved on without it. They are the evidence for the weight, and
	// they exist so the weight is never silent: a reader can see "ranked down: 400 days
	// behind its subject" instead of wondering why a doc sank. Empty on anything that was
	// not penalized, including prose with no history to measure.
	Staleness  string `json:"staleness,omitempty"   yaml:"staleness,omitempty"`
	OutrunDays int    `json:"outrun_days,omitempty" yaml:"outrun_days,omitempty"`
}

// KnowledgeMatchWhy explains one match's rank. Matched of Of is how many distinct query
// words the match holds; a match holding fewer than Of is a partial match. A term holding
// a path separator must appear whole, so its words are not counted. Terms are the
// BM25F contributions by term and field, largest first. Lists is the match's 1-based rank
// in each list the ranking fused. Seeds are the graph seeds that lifted it most. Prior is
// the multiplicative kind and citation prior its lexical score was scaled by.
type KnowledgeMatchWhy struct {
	Matched int                  `json:"matched"         yaml:"matched"`
	Of      int                  `json:"of"              yaml:"of"`
	Terms   []KnowledgeTermScore `json:"terms,omitempty" yaml:"terms,omitempty"`
	Lists   []KnowledgeListRank  `json:"lists,omitempty" yaml:"lists,omitempty"`
	Seeds   []string             `json:"seeds,omitempty" yaml:"seeds,omitempty"`
	Prior   float64              `json:"prior"           yaml:"prior"`
}

// KnowledgeTermScore is one query term's BM25F contribution from one field.
type KnowledgeTermScore struct {
	Term  string  `json:"term"  yaml:"term"`
	Field string  `json:"field" yaml:"field"`
	Score float64 `json:"score" yaml:"score"`
}

// KnowledgeListRank is a match's 1-based rank in one fused list.
type KnowledgeListRank struct {
	List string `json:"list" yaml:"list"`
	Rank int    `json:"rank" yaml:"rank"`
}

// KnowledgeRanking names everything a ranked answer is a function of besides the graph
// and the query: the weight file's digest, the reader context paths, the lists that could
// not run and why, and a note when the ranking fell back to something less than the
// stored lexical index.
type KnowledgeRanking struct {
	Weights string   `json:"weights"           yaml:"weights"`
	Reader  []string `json:"reader,omitempty"  yaml:"reader,omitempty"`
	Skipped []string `json:"skipped,omitempty" yaml:"skipped,omitempty"`
	Note    string   `json:"note,omitempty"    yaml:"note,omitempty"`
}

// KnowledgeGraphDiffDefinition is the human-readable description of `magus graph diff`.
const KnowledgeGraphDiffDefinition = "graph diff reports how the knowledge graph " +
	"changed between a base revision and the working tree: the nodes and edges added, " +
	"removed, or (for nodes) changed. It is the PR-review blast-radius artifact - what " +
	"a change did to the domain's shape - emitted as json or markdown, never rendered. " +
	"What git history derives (author nodes, authored and co_changes edges, churn and " +
	"staleness attrs) moves with every commit, so it is reported apart under history " +
	"and left out of the structural deltas. " +
	"Edge diffs are structural: an edge is identified by (source, target, relation), so " +
	"a re-scored or re-provenanced edge that keeps those three is not reported as changed."

// KnowledgeGraphDiff is the result of `magus graph diff`: the node/edge deltas between
// a base graph and the current one. Slices are sorted (by node ID, then edge key) so
// the diff is deterministic and reviewable.
type KnowledgeGraphDiff struct {
	Definition   string                `json:"definition"     yaml:"definition"`
	APIVersion   APIVersion            `json:"api_version" yaml:"api_version"`
	Base         string                `json:"base"           yaml:"base"` // the base revision or baseline label
	NodesAdded   []KnowledgeNode       `json:"nodes_added,omitempty"    yaml:"nodes_added,omitempty"`
	NodesRemoved []KnowledgeNode       `json:"nodes_removed,omitempty"  yaml:"nodes_removed,omitempty"`
	NodesChanged []KnowledgeNodeChange `json:"nodes_changed,omitempty"  yaml:"nodes_changed,omitempty"`
	EdgesAdded   []KnowledgeEdge       `json:"edges_added,omitempty"    yaml:"edges_added,omitempty"`
	EdgesRemoved []KnowledgeEdge       `json:"edges_removed,omitempty"  yaml:"edges_removed,omitempty"`
	// History is what changed in the git-derived part, which the fields above leave
	// out. Nil when that part agrees on both sides.
	History *KnowledgeGraphHistoryDiff `json:"history,omitempty" yaml:"history,omitempty"`
}

// KnowledgeGraphHistoryDiff is the git-derived part of a graph diff: author nodes,
// authored and co_changes edges, and churn and staleness attrs. A commit moves them
// without changing the tree. A NodesChanged before/after carries only those attrs.
type KnowledgeGraphHistoryDiff struct {
	// Note is set when one side has no history at all. The lists are then empty: they
	// would only restate the other side's history.
	Note         string                `json:"note,omitempty"          yaml:"note,omitempty"`
	NodesAdded   []KnowledgeNode       `json:"nodes_added,omitempty"   yaml:"nodes_added,omitempty"`
	NodesRemoved []KnowledgeNode       `json:"nodes_removed,omitempty" yaml:"nodes_removed,omitempty"`
	NodesChanged []KnowledgeNodeChange `json:"nodes_changed,omitempty" yaml:"nodes_changed,omitempty"`
	EdgesAdded   []KnowledgeEdge       `json:"edges_added,omitempty"   yaml:"edges_added,omitempty"`
	EdgesRemoved []KnowledgeEdge       `json:"edges_removed,omitempty" yaml:"edges_removed,omitempty"`
}

// KnowledgeNodeChange is one node present in both graphs whose data differs: the
// before/after nodes plus the names of the fields that changed.
type KnowledgeNodeChange struct {
	ID     string        `json:"id"     yaml:"id"`
	Fields []string      `json:"fields" yaml:"fields"` // kind|label|doc|source|attrs
	Before KnowledgeNode `json:"before" yaml:"before"`
	After  KnowledgeNode `json:"after"  yaml:"after"`
}

// KnowledgeRefsDefinition is the human-readable description of `magus refs`.
const KnowledgeRefsDefinition = "refs lists where an ingested code symbol is " +
	"defined and every file that references it, as file:line rows drawn from the " +
	"SCIP index. It is the occurrence-shaped view (a flat list) that a symbol's fan-in " +
	"needs, which query's node-link neighborhood renders poorly."

// KnowledgeRefsOutput is the result of `magus refs <symbol>`: the resolved symbol,
// its definition site(s), and every referencing file with the per-file occurrence
// count and (capped) line list. Occurrence-shaped, not node-link.
type KnowledgeRefsOutput struct {
	Definition string             `json:"definition"     yaml:"definition"`
	APIVersion APIVersion         `json:"api_version" yaml:"api_version"`
	Symbol     string             `json:"symbol"         yaml:"symbol"`
	Label      string             `json:"label"          yaml:"label"`
	FileCount  int                `json:"file_count"     yaml:"file_count"`
	RefCount   int                `json:"ref_count"      yaml:"ref_count"`
	Defs       []KnowledgeRefSite `json:"defs,omitempty" yaml:"defs,omitempty"`
	Refs       []KnowledgeRefSite `json:"refs,omitempty" yaml:"refs,omitempty"`
	// Signature is the definition's signature as its indexer rendered it, the attribute
	// `magus diff` classifies a signature change by. Nil is unknown: the symbol did not
	// resolve, or its indexer renders no signature.
	Signature *string `json:"signature,omitempty" yaml:"signature,omitempty"`
	// Answer says whether an empty Refs list is a verified absence or a blind spot. A
	// named field rather than an embedded struct: the template renderer skips anonymous
	// fields, so `-o template` with no body would not list it, and yaml would nest what
	// json flattens.
	Answer KnowledgeAnswer `json:"answer" yaml:"answer"`
}

// KnowledgeRefSite is one file that defines or references a symbol, with the
// occurrence count and the (capped) lines where it appears.
type KnowledgeRefSite struct {
	File  string `json:"file"            yaml:"file"`
	Count int    `json:"count,omitempty" yaml:"count,omitempty"`
	Lines []int  `json:"lines,omitempty" yaml:"lines,omitempty"`
}

// KnowledgeDefinitionsDefinition is the human-readable description of
// `magus refs <symbol> --definition`.
const KnowledgeDefinitionsDefinition = "refs --definition prints where an ingested code " +
	"symbol is defined as path:start-end, the exact lines its body occupies, from the SCIP " +
	"index's enclosing range. Each range is checked against the file on disk: verified when " +
	"the file predates its index, changed when the symbol's name has left the start line, " +
	"unverified when the name is there but the file was edited since. " +
	"With --source it prints those lines."

// KnowledgeDefinitionsOutput is the result of `magus refs <symbol> --definition`.
type KnowledgeDefinitionsOutput struct {
	Definition  string                    `json:"definition"     yaml:"definition"`
	APIVersion  APIVersion                `json:"api_version" yaml:"api_version"`
	Symbol      string                    `json:"symbol"         yaml:"symbol"`
	Label       string                    `json:"label"          yaml:"label"`
	Definitions []KnowledgeDefinitionSite `json:"definitions"    yaml:"definitions"`
	Answer      KnowledgeAnswer           `json:"answer"         yaml:"answer"`
}

// KnowledgeDefinitionSite is one file that defines a symbol and, when the index recorded
// them, the 1-based inclusive lines the definition spans.
type KnowledgeDefinitionSite struct {
	File string `json:"file" yaml:"file"`
	// StartLine is 0 when the index recorded no line in this file (a symbol defined in
	// several files carries one position).
	StartLine int `json:"start_line,omitempty" yaml:"start_line,omitempty"`
	// EndLine is 0 when the indexer emitted no enclosing range. The extent is then
	// unknown: magus prints the declaration line alone rather than guess where the
	// body ends.
	EndLine int                       `json:"end_line,omitempty" yaml:"end_line,omitempty"`
	Status  KnowledgeDefinitionStatus `json:"status"             yaml:"status"`
	// Source is the text of the lines, filled only on request (--source).
	Source string `json:"source,omitempty" yaml:"source,omitempty"`
	// SourceStartLine is Source's first line, 0 when it holds none.
	SourceStartLine int `json:"source_start_line,omitempty" yaml:"source_start_line,omitempty"`
	// SourceTotalLines is the whole window's length when a page cut it.
	SourceTotalLines int `json:"source_total_lines,omitempty" yaml:"source_total_lines,omitempty"`
	// SourceNote says what --source cut, or why it printed no lines.
	SourceNote string `json:"source_note,omitempty" yaml:"source_note,omitempty"`
}

// KnowledgeDefinitionStatus says whether a definition's recorded range still bounds the
// symbol in the file on disk.
type KnowledgeDefinitionStatus string

const (
	// DefinitionVerified means the file has not changed since its index was written, so
	// the range is exactly the one indexed.
	DefinitionVerified KnowledgeDefinitionStatus = "verified"
	// DefinitionChanged means the symbol's name is no longer on the start line: the file
	// was edited after it was indexed and the range points at other code. `magus graph
	// build` refreshes it.
	DefinitionChanged KnowledgeDefinitionStatus = "changed"
	// DefinitionUnverified means the name is still on the start line but magus cannot
	// vouch for the end: the file changed after its index was written, or no index time
	// was found.
	DefinitionUnverified KnowledgeDefinitionStatus = "unverified"
	// DefinitionUnreadable means the file could not be read or is shorter than the range.
	DefinitionUnreadable KnowledgeDefinitionStatus = "unreadable"
)

// SymbolOccurrenceStatus says whether one occurrence's recorded range still describes
// the file on disk. It exists because a SCIP range is only meaningful against the exact
// bytes that were indexed: an index built before an edit points at text that has since
// moved, and applying a rewrite to it would corrupt the file at a plausible-looking
// offset. Every occurrence carries one, and only SymbolOccurrenceVerified is safe to edit.
type SymbolOccurrenceStatus string

const (
	// SymbolOccurrenceVerified means magus read the range out of the current file and
	// found exactly the symbol's name there. This is the only status a mechanical
	// rewrite may act on.
	SymbolOccurrenceVerified SymbolOccurrenceStatus = "verified"
	// SymbolOccurrenceMismatch means the range resolved but holds something other than
	// the symbol's name: a stale index, or a position encoding that is not the byte
	// offsets magus assumed. Either way the range is not editable, and saying so is the
	// whole point: the alternative is a confident wrong edit.
	SymbolOccurrenceMismatch SymbolOccurrenceStatus = "mismatch"
	// SymbolOccurrenceUnreadable means the file could not be read, or the range falls
	// outside it. Distinct from mismatch because the fix differs: a deleted or moved
	// file needs a re-index, not a closer look at the line.
	SymbolOccurrenceUnreadable SymbolOccurrenceStatus = "unreadable"
)

// SymbolOccurrence is one exact source range where a symbol appears, precise enough to
// drive a mechanical edit. This is deliberately NOT KnowledgeRefSite: that type carries a
// per-file count and a list of lines capped at MaxRefLines, which is right for describing
// fan-in and wrong for rewriting, because a hot symbol's list is silently truncated and a
// line number alone does not say WHICH occurrence on the line to replace. Occurrences are
// complete and column-precise.
//
// Line and Column are 1-based, matching the file:line:col convention magus already prints
// and every editor understands. The end is EXCLUSIVE: the text to replace is the half-open
// span [Column, EndColumn), so a three-character name at column 6 has EndColumn 9.
type SymbolOccurrence struct {
	Line      int `json:"line"       yaml:"line"`
	Column    int `json:"column"     yaml:"column"`
	EndLine   int `json:"end_line"   yaml:"end_line"`
	EndColumn int `json:"end_column" yaml:"end_column"`
	// Definition marks the site that declares the symbol rather than referencing it. A
	// rename treats the two identically, but a caller that only wants call sites (or only
	// the declaration) needs them told apart, and the index already knows.
	Definition bool `json:"definition,omitempty" yaml:"definition,omitempty"`
	// Text is what magus actually read at this range. It is the evidence behind Status,
	// not decoration: on a mismatch it shows what is really there, which is what tells a
	// reader whether the index is stale or the encoding assumption was wrong.
	Text   string                 `json:"text,omitempty" yaml:"text,omitempty"`
	Status SymbolOccurrenceStatus `json:"status"         yaml:"status"`
	// Source is the site's lines and context, set only under --source.
	Source string `json:"source,omitempty" yaml:"source,omitempty"`
	// SourceStartLine is Source's first line, 0 when it holds none.
	SourceStartLine int `json:"source_start_line,omitempty" yaml:"source_start_line,omitempty"`
	// SourceTotalLines is the whole window's length when a page cut it.
	SourceTotalLines int `json:"source_total_lines,omitempty" yaml:"source_total_lines,omitempty"`
	// SourceNote says what --source cut, or why it printed no lines.
	SourceNote string `json:"source_note,omitempty" yaml:"source_note,omitempty"`
}

// SymbolOccurrenceRead groups verified sites and the indexes that could not be read.
// A missing index makes a negative answer inconclusive.
type SymbolOccurrenceRead struct {
	Files []SymbolOccurrenceFile
	// The first spelling is the identifier a rename targets.
	Names      []string
	Unreadable []KnowledgeSymbolGap
}

// SymbolOccurrenceFile groups one file's occurrences. Occurrences are sorted by position,
// which is also the order a caller must NOT apply them in; see KnowledgeOccurrencesOutput.
type SymbolOccurrenceFile struct {
	File        string             `json:"file"        yaml:"file"`
	Occurrences []SymbolOccurrence `json:"occurrences" yaml:"occurrences"`
	// Stale means at least one of this file's occurrences did not verify, which proves
	// the file changed after it was indexed. That matters beyond the individual bad site:
	// an index whose view of a file is out of date may also be MISSING occurrences added
	// since, and no per-site check can see a site that is not in the list. So this marks
	// the file as one where a rewrite cannot be assumed complete, even for the sites that
	// did verify. Re-index before trusting it.
	//
	// The converse does not hold, and the gap is worth stating plainly: an edit that
	// disturbed no existing range (appending a new use at the end of the file) leaves
	// every occurrence verifying while still adding a site the index never saw. Nothing
	// magus can compute from the index alone detects that. Completeness rests on the
	// index being current; `magus server status` reports which indexes are.
	Stale bool `json:"stale,omitempty" yaml:"stale,omitempty"`
	// Generated marks a declared output: regenerate it, never hand-edit a site.
	Generated bool `json:"generated,omitempty" yaml:"generated,omitempty"`
	// Test marks a test file, by the path rule of IsTestPath.
	Test bool `json:"test,omitempty" yaml:"test,omitempty"`
}

// KnowledgeOccurrencesOutput is the result of `magus refs <symbol> --occurrences`: every
// site the symbol appears, with ranges verified against the working tree.
//
// It is an ANSWER, not an action. magus reports where the symbol is and whether each site
// is safe to touch; applying the edit is the caller's job, the same division `magus
// affected` keeps between naming what a change reaches and doing anything about it.
//
// Applying edits within a file requires walking occurrences BACK TO FRONT: replacing a
// name with one of a different length shifts every later column on the same line, so
// front-to-back application corrupts each subsequent site. Files are independent.
type KnowledgeOccurrencesOutput struct {
	Definition string     `json:"definition"     yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	Symbol     string     `json:"symbol"         yaml:"symbol"`
	Label      string     `json:"label"          yaml:"label"`
	// Name is the identifier a rename would replace: the first of Names. It is derived from
	// the symbol's own descriptor, not from the index's display name: for a package those
	// differ, and the descriptor's last segment is what call sites write.
	Name string `json:"name" yaml:"name"`
	// Names is every spelling an occurrence was allowed to hold, in the order they were
	// tried. A symbol can legitimately be written more than one way (a package's import
	// statement holds its full path while its call sites hold the bare identifier), so a
	// site is checked against this whole set, not against Name alone. It is surfaced so a
	// consumer can reproduce the verdict instead of having to trust it.
	Names           []string `json:"names,omitempty"  yaml:"names,omitempty"`
	FileCount       int      `json:"file_count"       yaml:"file_count"`
	OccurrenceCount int      `json:"occurrence_count" yaml:"occurrence_count"`
	// VerifiedCount is how many of OccurrenceCount are safe to edit. A caller comparing
	// the two learns, in one subtraction, whether a rewrite would be complete, which is
	// the question that decides whether to proceed at all.
	VerifiedCount int `json:"verified_count"   yaml:"verified_count"`
	// StaleFiles is how many of Files carry a stale marker. Non-zero means a rewrite would
	// be acting on an index that no longer matches the tree, and the honest move is to
	// re-index rather than to edit around the bad sites.
	StaleFiles int                    `json:"stale_files,omitempty" yaml:"stale_files,omitempty"`
	Files      []SymbolOccurrenceFile `json:"files,omitempty"       yaml:"files,omitempty"`
	Answer     KnowledgeAnswer        `json:"answer"                yaml:"answer"`
}

// KnowledgeOccurrencesDefinition is the human-readable description of the occurrence view.
const KnowledgeOccurrencesDefinition = "refs --occurrences lists every exact source range " +
	"where a symbol appears, complete and column-precise, with each range verified against " +
	"the file on disk. It is the view a mechanical rewrite needs; the default file:line " +
	"view caps its line list and cannot say which occurrence on a line to replace."

// KnowledgeQueryOutput is the result of `magus query`: the ranked seed matches
// plus the induced subgraph (neighborhood) collected up to the node budget. The
// Nodes/Links carry the node-link keys so the subgraph is itself a valid export.
// MatchCount is the TOTAL matches; when a page is requested (Offset > 0 or a
// smaller Matches slice than MatchCount) the caller pages via Offset + len(Matches).
type KnowledgeQueryOutput struct {
	Definition string     `json:"definition"     yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	Query      string     `json:"query"          yaml:"query"`
	Budget     int        `json:"budget"         yaml:"budget"`
	MatchCount int        `json:"match_count"    yaml:"match_count"`
	// Offset is the index of the first returned match within the full ranked list;
	// 0 (omitted) for an unpaged query or the first page. Offset alone does not
	// signal paging: page 0 of a paged query and an unpaged query look the same
	// here; the MCP layer's next_cursor is what signals more pages remain.
	Offset  int              `json:"offset,omitempty" yaml:"offset,omitempty"`
	Matches []KnowledgeMatch `json:"matches"        yaml:"matches"`
	Nodes   []KnowledgeNode  `json:"nodes"          yaml:"nodes"`
	Links   []KnowledgeEdge  `json:"links"          yaml:"links"`
	// Answer says whether MatchCount 0 is a verified absence or a blind spot. Most
	// queries never seed the symbol shards, so a bare term matching nothing says nothing
	// about whether a code symbol by that name exists; this is where that is stated.
	Answer KnowledgeAnswer `json:"answer" yaml:"answer"`
	// Ranking is what the match order depends on beyond the graph and the query. Nil for
	// an answer that was not ranked.
	Ranking *KnowledgeRanking `json:"ranking,omitempty" yaml:"ranking,omitempty"`
	// Context is the source of the page's symbol matches under a position query, in match
	// order and at most Budget of them: each one's doc comment and declaration line, kept
	// only when its range verified. Empty for a query with no position.
	Context []KnowledgeDefinitionSite `json:"context,omitempty" yaml:"context,omitempty"`
}

// EdgeDirection says which end of an edge the focus node sits on. Distinct from
// types.Direction, the iota used for graph RENDERING order: this one is serialized,
// so it is string-backed and its values are what a reader sees.
type EdgeDirection string

const (
	// EdgeOut is the focus node as the edge's source; EdgeIn as its target.
	EdgeOut EdgeDirection = "out"
	EdgeIn  EdgeDirection = "in"
)

// KnowledgeEdgeRef is one edge seen from a focus node: the relation, the node on
// the other end (with kind + label for readability), the direction relative to
// the focus, and the edge's provenance.
type KnowledgeEdgeRef struct {
	Relation   RelationID    `json:"relation"             yaml:"relation"`
	Direction  EdgeDirection `json:"direction"            yaml:"direction"`
	Other      string        `json:"other"                yaml:"other"`
	OtherKind  string        `json:"other_kind"           yaml:"other_kind"`
	OtherLabel string        `json:"other_label"          yaml:"other_label"`
	Provenance string        `json:"provenance,omitempty" yaml:"provenance,omitempty"`
	// Attrs is the edge's own Attrs, carried so a card shows a call's transport.
	Attrs map[string]string `json:"attrs,omitempty" yaml:"attrs,omitempty"`
	// Diagnostics are the edge's own codes, carried so a card shows an edge's cut value.
	Diagnostics []DiagnosticCode `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
}

// KnowledgeExplainOutput is a single node's context card: its data, grouped
// out/in edges with provenance, and a blast-radius count (how many nodes can
// transitively reach it).
type KnowledgeExplainOutput struct {
	Definition  string             `json:"definition"     yaml:"definition"`
	APIVersion  APIVersion         `json:"api_version" yaml:"api_version"`
	Node        KnowledgeNode      `json:"node"           yaml:"node"`
	BlastRadius int                `json:"blast_radius"   yaml:"blast_radius"`
	Out         []KnowledgeEdgeRef `json:"out,omitempty"  yaml:"out,omitempty"`
	In          []KnowledgeEdgeRef `json:"in,omitempty"   yaml:"in,omitempty"`
	// DocsURL is a package node's documentation page for the version its version attr
	// names, derived from manager, name and version when the card is built, never
	// stored or fetched. Empty for other kinds, a replaced package, and a manager with
	// no known docs site.
	DocsURL string `json:"docs_url,omitempty" yaml:"docs_url,omitempty"`
	// Resolution says how the name asked about became Node. A fuzzy card may describe
	// something other than what was named, so a caller anchoring by path refuses one.
	Resolution KnowledgeResolution `json:"resolution,omitempty" yaml:"resolution,omitempty"`
	// PublicAPI is a dir node's symbols that a non-test file outside the dir references,
	// most used first. Empty for other kinds.
	PublicAPI []PublicSymbol `json:"public_api,omitempty" yaml:"public_api,omitempty"`
	// PublicAPIGap says the graph holds no symbols of the dir's language for the dir, so an
	// empty PublicAPI is not read as a dir that offers nothing.
	PublicAPIGap string `json:"public_api_gap,omitempty" yaml:"public_api_gap,omitempty"`
	// Placement is a dir node's audience, owner and reach, as Dir carries them. Nil for
	// other kinds.
	Placement *DirPlacement `json:"placement,omitempty" yaml:"placement,omitempty"`
}

// KnowledgeResolution is how a lookup turned the name it was given into one node.
type KnowledgeResolution string

const (
	// ResolvedID means the name was a node ID.
	ResolvedID KnowledgeResolution = "id"
	// ResolvedPath means the name parsed as a workspace path and matched a dir or file
	// node exactly. A path-shaped name tries this before any ranked match.
	ResolvedPath KnowledgeResolution = "path"
	// ResolvedFuzzy means no node matched exactly and the best ranked match was taken.
	ResolvedFuzzy KnowledgeResolution = "fuzzy"
)

// KnowledgeCiteVerdict is what the graph can say about a name a doc cites.
type KnowledgeCiteVerdict string

const (
	// CitePresent means the name picks exactly one node.
	CitePresent KnowledgeCiteVerdict = "present"
	// CiteAbsent means the graph covers where the name would be and holds nothing there.
	CiteAbsent KnowledgeCiteVerdict = "absent"
	// CiteUnknown means the graph cannot judge the name: no index covers it, or the
	// name picks more than one node. It is neither a pass nor a failure.
	CiteUnknown KnowledgeCiteVerdict = "unknown"
)

// KnowledgeCiteDefinition is the one-line description of a cite verdict.
const KnowledgeCiteDefinition = "cite judges one name a doc cites, a workspace path or a path " +
	"followed by a symbol defined under it, as present, absent or unknown, with what decided it."

// KnowledgeCiteOutput is the verdict on one cited name, with what decided it.
type KnowledgeCiteOutput struct {
	Definition string     `json:"definition"  yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	// Name is the citation as written: a workspace path, or a path followed by the
	// dotted name of a symbol defined under it.
	Name    string               `json:"name"    yaml:"name"`
	Verdict KnowledgeCiteVerdict `json:"verdict" yaml:"verdict"`
	// Node is the one node a present name picks.
	Node string `json:"node,omitempty" yaml:"node,omitempty"`
	// Candidates are the nodes an unknown name could mean, when it picks several.
	Candidates []string `json:"candidates,omitempty" yaml:"candidates,omitempty"`
	// Reason says why the verdict is absent or unknown.
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// KnowledgePathStep is one hop along a path, oriented as walked (From -> To).
// Forward reports whether the underlying edge's own direction is From -> To
// (false means the path traversed the edge against its direction).
type KnowledgePathStep struct {
	From     string     `json:"from"     yaml:"from"`
	To       string     `json:"to"       yaml:"to"`
	Relation RelationID `json:"relation" yaml:"relation"`
	Forward  bool       `json:"forward"  yaml:"forward"`
}

// KnowledgePathOutput is `magus explain a --to b`: the resolved endpoints
// and the shortest connecting path (edges treated as bidirectional), if any.
type KnowledgePathOutput struct {
	Definition string              `json:"definition"     yaml:"definition"`
	APIVersion APIVersion          `json:"api_version" yaml:"api_version"`
	From       string              `json:"from"           yaml:"from"`
	To         string              `json:"to"             yaml:"to"`
	Found      bool                `json:"found"          yaml:"found"`
	Steps      []KnowledgePathStep `json:"steps,omitempty" yaml:"steps,omitempty"`
}

// KnowledgePathOptions narrows `magus explain --to` and magus\graph().path.
type KnowledgePathOptions struct {
	// Relations are the only relations a hop may walk. Empty walks every relation, so
	// Found false under a filter means no path of those relations, not no path at all.
	Relations []RelationID `json:"relations,omitempty" yaml:"relations,omitempty"`
}

// KnowledgeNeighborhoodDefinition describes magus\graph().neighborhood.
const KnowledgeNeighborhoodDefinition = "neighborhood walks outward from one focus node " +
	"up to a depth, along the chosen relations only, and optionally folds every node under " +
	"a path prefix into that prefix's directory, so a diagram or a reader sees a subsystem at " +
	"the grain they asked for."

// KnowledgeNeighborhoodOptions bounds magus\graph().neighborhood.
type KnowledgeNeighborhoodOptions struct {
	// Depth is the most hops from the focus; 0 means 1.
	Depth int `json:"depth,omitempty" yaml:"depth,omitempty"`
	// Relations are the only relations walked. Empty walks every relation.
	Relations []RelationID `json:"relations,omitempty" yaml:"relations,omitempty"`
	// Direction limits the walk to edges leaving (EdgeOut) or entering (EdgeIn) each
	// node reached. Empty walks both.
	Direction EdgeDirection `json:"direction,omitempty" yaml:"direction,omitempty"`
	// Collapse are workspace-relative path prefixes. Every node whose path lies under
	// one folds into that prefix's dir node: edges are re-pointed at it, duplicates
	// merge, and an edge folded onto itself is dropped. The longest prefix wins.
	Collapse []string `json:"collapse,omitempty" yaml:"collapse,omitempty"`
}

// KnowledgeNeighborhoodOutput is magus\graph().neighborhood's result.
// It is the subgraph within Depth hops of Focus, shaped as a query output.
// So it is itself a valid export.
type KnowledgeNeighborhoodOutput struct {
	Definition string     `json:"definition"     yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	// Focus is the resolved node ID, and Resolution how the requested name reached it.
	Focus      string                       `json:"focus"      yaml:"focus"`
	Resolution KnowledgeResolution          `json:"resolution" yaml:"resolution"`
	Options    KnowledgeNeighborhoodOptions `json:"options"    yaml:"options"`
	Nodes      []KnowledgeNode              `json:"nodes"      yaml:"nodes"`
	Links      []KnowledgeEdge              `json:"links"      yaml:"links"`
	// Folds lists each Collapse prefix that absorbed at least one node.
	Folds []KnowledgeFold `json:"folds,omitempty" yaml:"folds,omitempty"`
	// Answer says whether a thin neighborhood is the whole truth or a blind spot: an
	// imports walk with no symbol index loaded is unknown, not absent.
	Answer KnowledgeAnswer `json:"answer" yaml:"answer"`
}

// KnowledgeFold is one collapse prefix and what it absorbed.
type KnowledgeFold struct {
	Prefix string `json:"prefix" yaml:"prefix"`
	// Node is the dir node standing in for the fold, "dir:<prefix>".
	Node string `json:"node" yaml:"node"`
	// Folded counts the nodes merged into Node, Node itself excluded.
	Folded int `json:"folded" yaml:"folded"`
}

// Dir is one workspace directory as the graph holds it.
// magus\graph()'s dir, dirs and layer return it.
// It carries every fact a diagram needs for a box and its edges.
//
// Every path in it is workspace-relative with forward slashes, "." for the root. Lists
// are sorted and never nil.
type Dir struct {
	Path string `json:"path" yaml:"path"`
	// ID is the dir node's ID, "dir:<path>".
	ID string `json:"id" yaml:"id"`
	// Layer is the layer magus.project's "layers" key declares for this directory, or
	// empty when no declaration covers it.
	Layer string `json:"layer" yaml:"layer"`
	// Language is AttrLanguage: the language of the package this directory holds, or
	// empty when it holds no indexed package.
	Language string `json:"language" yaml:"language"`
	// Imports and ImportedBy are the dir->dir imports edges out of and into this
	// directory. ImportsIndexed false means no symbol index covered it, so both lists
	// being empty says nothing.
	Imports        []string `json:"imports"         yaml:"imports"`
	ImportedBy     []string `json:"imported_by"     yaml:"imported_by"`
	ImportsIndexed bool     `json:"imports_indexed" yaml:"imports_indexed"`
	// Calls and CalledBy are the declared dir->dir calls edges out of and into this
	// directory, one per `magus:calls` marker.
	Calls    []DirCall `json:"calls"     yaml:"calls"`
	CalledBy []DirCall `json:"called_by" yaml:"called_by"`
	// Children are the immediate child directories the graph holds.
	Children []string `json:"children" yaml:"children"`
	// Files counts the file nodes this directory contains directly, the ones a diagram
	// can anchor to here.
	Files int `json:"files" yaml:"files"`
	// Placement is where this directory's importers say it belongs. It is a measure; a
	// workspace's policy judges it.
	Placement DirPlacement `json:"placement" yaml:"placement"`
}

// DirPlacement is a directory's audience, the unit owning all of it, and its reach, read
// off the graph's imports edges. Test files and generated directories add no edge to it.
// Readers the graph cannot see, such as another repository, are absent.
type DirPlacement struct {
	// Audience is every hand-written directory outside this one's subtree that imports
	// it, sorted and never nil. Empty means no importer, or no symbol index read: see
	// Dir.ImportsIndexed.
	Audience []string `json:"audience" yaml:"audience"`
	// Owner is the member of Audience that every other member is, sits under, or imports
	// directly, the outermost when several do. Empty means the directory is shared, or
	// has no audience.
	Owner string `json:"owner" yaml:"owner"`
	// Reach is the directory whose subtree this one's path lets import it, "." for any
	// importer. It comes from the path segments the spells declare as narrowing.
	Reach string `json:"reach" yaml:"reach"`
	// ReachDeclared is false when no spell declares those segments. Reach is then empty
	// and says nothing.
	ReachDeclared bool `json:"reach_declared" yaml:"reach_declared"`
}

// DirCall is one declared call seen from a Dir.
type DirCall struct {
	// Dir is the directory at the other end: the callee on Dir.Calls, the caller on
	// Dir.CalledBy.
	Dir string `json:"dir" yaml:"dir"`
	// Transport is AttrTransport as the marker wrote it.
	Transport string `json:"transport" yaml:"transport"`
	// Marker is the declaring marker's node ID and Source its "<path>:<line>".
	Marker string `json:"marker" yaml:"marker"`
	Source string `json:"source" yaml:"source"`
}

// DirsOptions narrows magus\graph().dirs.
type DirsOptions struct {
	// Layer keeps only directories declared in this layer. An undeclared name raises
	// LayerNotDeclared rather than matching nothing.
	Layer string `json:"layer,omitempty" yaml:"layer,omitempty"`
	// Language keeps only directories whose Language equals it.
	Language string `json:"language,omitempty" yaml:"language,omitempty"`
	// Depth is the most path segments a match may sit below the glob's literal prefix;
	// 0 is unbounded.
	Depth int `json:"depth,omitempty" yaml:"depth,omitempty"`
}

// Layer is one layer a "layers" key declares and every dir it covers.
// magus\graph().layer returns it. An undeclared name raises LayerNotDeclared.
type Layer struct {
	Name string `json:"name" yaml:"name"`
	// Declared are the directories and globs the declarations name for this layer,
	// sorted.
	Declared []string `json:"declared" yaml:"declared"`
	// Dirs are the directories the declarations cover, sorted by path.
	Dirs []Dir `json:"dirs" yaml:"dirs"`
}

// SymbolIndexDigest identifies the symbol index a graph read loaded, so a target whose
// answer depends on the index can key its cache on this instead of skipping the cache.
type SymbolIndexDigest struct {
	// Digest is a hex SHA-256 over every loaded project's index fingerprint in project
	// path order, or empty when Indexed is false.
	Digest  string `json:"digest"  yaml:"digest"`
	Indexed bool   `json:"indexed" yaml:"indexed"`
	// Projects are the workspace-relative project paths whose index went into Digest.
	Projects []string `json:"projects" yaml:"projects"`
	// Gaps are the projects that declare an index magus could not read. A digest with
	// gaps is stable but partial.
	Gaps []KnowledgeSymbolGap `json:"gaps,omitempty" yaml:"gaps,omitempty"`
	// Languages limits the freshen to those indexes; empty is all.
	Languages []string `json:"languages,omitempty" yaml:"languages,omitempty"`
	// Scope are the project paths whose symbols the Graph's members load; empty is every
	// project. A member that can need another project's symbols raises on a scoped Graph.
	Scope []string `json:"scope,omitempty" yaml:"scope,omitempty"`
}

// KnowledgeStats is the knowledge-graph analytics behind `magus graph stats`:
// where the workspace concentrates (god nodes), where it neglects (orphans),
// and where docs are missing (coverage). It is the structural analogue of
// insight's git-history lenses (insight report embeds it), derived purely from
// the graph (degree and reachability), so it is deterministic and LLM-free.
type KnowledgeStats struct {
	Definition string `json:"definition"          yaml:"definition"`
	NodeCount  int    `json:"node_count"          yaml:"node_count"`
	EdgeCount  int    `json:"edge_count"          yaml:"edge_count"`
	// Gods is the headline finding and so the primary collection -o jsonl streams.
	Gods     []KnowledgeGodNode     `json:"gods"                yaml:"gods" jsonl:"primary"`
	Orphans  []KnowledgeOrphan      `json:"orphans,omitempty"   yaml:"orphans,omitempty"`
	Coverage []KnowledgeDocCoverage `json:"coverage,omitempty"  yaml:"coverage,omitempty"`
	// Connectivity is the data-quality lens: how fragmented the graph is. A high isolated count or many
	// weakly-connected components means the builder has not linked everything it could, which hurts
	// discoverability. IsolatedCount is every node with no edge at all (Orphans lists a capped sample by
	// kind); ComponentCount is the number of weakly-connected components (1 = fully reachable);
	// LargestComponentSize is the biggest component's node count (the "main" graph most nodes should
	// belong to).
	IsolatedCount        int `json:"isolated_count"         yaml:"isolated_count"`
	ComponentCount       int `json:"component_count"        yaml:"component_count"`
	LargestComponentSize int `json:"largest_component_size" yaml:"largest_component_size"`
}

// KnowledgeGodNode is a highly-connected node: where structural risk concentrates.
type KnowledgeGodNode struct {
	ID     string `json:"id"     yaml:"id"`
	Kind   string `json:"kind"   yaml:"kind"`
	Label  string `json:"label"  yaml:"label"`
	Degree int    `json:"degree" yaml:"degree"` // in + out
	In     int    `json:"in"     yaml:"in"`
	Out    int    `json:"out"    yaml:"out"`
}

// KnowledgeOrphan is a node missing the connection its kind implies (a doc that
// documents nothing, a spell no target uses), with a plain-English reason.
type KnowledgeOrphan struct {
	ID     string `json:"id"     yaml:"id"`
	Kind   string `json:"kind"   yaml:"kind"`
	Label  string `json:"label"  yaml:"label"`
	Reason string `json:"reason" yaml:"reason"`
}

// KnowledgeDocCoverage is doc coverage for one documentable kind: how many of its
// nodes have a doc pointing at them.
type KnowledgeDocCoverage struct {
	Kind         string   `json:"kind"                   yaml:"kind"`
	Total        int      `json:"total"                  yaml:"total"`
	Documented   int      `json:"documented"             yaml:"documented"`
	Percent      int      `json:"percent"                yaml:"percent"`
	Undocumented []string `json:"undocumented,omitempty" yaml:"undocumented,omitempty"`
}

// KnowledgeStatsDefinition is the human-readable description of `magus graph stats`.
const KnowledgeStatsDefinition = "Graph stats reads the knowledge graph to show " +
	"where the workspace concentrates and where it is neglected: god nodes (the most " +
	"connected spells, modules, and targets - the structural risk), connectivity (how " +
	"fragmented the graph is - components and isolated nodes the builder never linked), " +
	"orphans (isolated nodes and spells nothing uses), and doc coverage (the share of " +
	"diagnostics, spells, and modules that have a doc). It is the structural companion to insight's " +
	"git-history lenses."

// KnowledgeRouting is the compact "query first" summary rendered into MAGUS.md's
// header: per-kind and per-project entry points so a reader's (human or agent)
// next action is a magus query, not a grep. It routes (counts, the field to
// query, and a few high-degree anchor nodes) and never dumps graph data, so it
// stays diff-stable across routine edits.
type KnowledgeRouting struct {
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	// CatalogFingerprint identifies the binary that rendered this index; see the field of
	// the same name on KnowledgeGraphOutput. Carried here so MAGUS.md can show it without
	// the renderer taking another parameter. Empty when no graph was available.
	CatalogFingerprint string `json:"catalog_fingerprint,omitempty" yaml:"catalog_fingerprint,omitempty"`
	NodeCount          int    `json:"node_count"     yaml:"node_count"`
	// EdgeCount counts the edges this summary ranked on, so it excludes runtime edges and
	// is NOT KnowledgeGraphOutput's or KnowledgeStats' count. Unrendered (writeRouting
	// drops totals), kept so a renderer that adds one cannot reintroduce the dependence.
	EdgeCount int                       `json:"edge_count"     yaml:"edge_count"`
	Kinds     []KnowledgeRoutingKind    `json:"kinds"          yaml:"kinds"`
	Projects  []KnowledgeRoutingProject `json:"projects"       yaml:"projects"`
}

// KnowledgeRoutingKind is one row of the domain routing table: a node kind, how
// many exist, and up to a few highest-degree "anchor" nodes to start from.
type KnowledgeRoutingKind struct {
	Kind    string   `json:"kind"              yaml:"kind"`
	Count   int      `json:"count"             yaml:"count"`
	Anchors []string `json:"anchors,omitempty" yaml:"anchors,omitempty"`
	// FromBinary marks a kind the binary CONTRIBUTES to, so Count describes the tool as
	// well as the workspace and moves when the tool does. A dev build carries diagnostic
	// codes and std methods a release does not, and a magus release embeds its own
	// built-in spells, whose ops and tools land in the same count as a workspace's own.
	//
	// It exists because the routing table is COMMITTED and drift-gated. A committed
	// count that tracks the binary makes every index disagree with every other one
	// generated by a different magus, and leaves a regenerating contributor holding a
	// diff MGS4005 tells them not to commit. Renderers of a committed file drop the
	// diagram; a live query is welcome to it.
	FromBinary bool `json:"from_binary,omitempty" yaml:"from_binary,omitempty"`
}

// KnowledgeRoutingProject is one per-project routing row: its path, target count,
// and a few key (highest-degree) targets.
type KnowledgeRoutingProject struct {
	Path        string   `json:"path"                  yaml:"path"`
	TargetCount int      `json:"target_count"          yaml:"target_count"`
	KeyTargets  []string `json:"key_targets,omitempty" yaml:"key_targets,omitempty"`
}

// KnowledgeGraphOutput is the merged node-link export produced by
// "magus graph export -o json". It is node-link compatible (nodes have an
// "id"; links have "source"/"target"), so external graph UIs read it directly;
// the extra magus fields (definition, schema_version, counts) are additive and
// ignored by strict node-link readers. Directed and non-multigraph by construction.
type KnowledgeGraphOutput struct {
	Definition string     `json:"definition"    yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	Directed   bool       `json:"directed"      yaml:"directed"`
	Multigraph bool       `json:"multigraph"    yaml:"multigraph"`
	NodeCount  int        `json:"node_count"    yaml:"node_count"`
	EdgeCount  int        `json:"edge_count"    yaml:"edge_count"`
	// Relations is the closed edge vocabulary this graph was built against, and
	// RelationFingerprint identifies that vocabulary independently of graph content.
	// A consumer reading an unfamiliar relation can look it up here rather than
	// guessing from the predicate, and two exports with different fingerprints were
	// built against different vocabularies even where the edges look alike.
	Relations           []KnowledgeRelationDefinition `json:"relations"           yaml:"relations"`
	RelationFingerprint string                        `json:"relation_fingerprint" yaml:"relation_fingerprint"`
	// SourceBaseURL is the workspace's repo blob base (e.g.
	// "https://github.com/owner/repo/blob/main"), derived from the VCS remote, so a
	// viewer can turn a node's relative `source` path into a link to the RIGHT repo.
	// Empty when there is no remote or the forge is unrecognized. Additive; omitted
	// when empty, so it never bumps the schema version.
	SourceBaseURL string `json:"source_base,omitempty" yaml:"source_base,omitempty"`
	// CatalogFingerprint identifies the binary that produced this export. Generated output
	// depends on the binary's catalogs as well as the tree, but only the tree shows in a
	// diff, so regenerating with a foreign build reads as ordinary drift (MGS4005).
	// Additive and omitted when empty, so it never bumps the schema version.
	CatalogFingerprint string `json:"catalog_fingerprint,omitempty" yaml:"catalog_fingerprint,omitempty"`
	// Nodes is the export's primary collection: what -o jsonl streams, one node per line.
	Nodes []KnowledgeNode `json:"nodes"         yaml:"nodes" jsonl:"primary"`
	Links []KnowledgeEdge `json:"links"         yaml:"links"`
}

// PrecedentFamily names the shape a [Precedent] counts. Each slug names a rule, its reference
// page and its opt-out alike.
type PrecedentFamily string

const (
	// PrecedentDepDirection is which way package imports run between two top-level
	// directories.
	PrecedentDepDirection PrecedentFamily = "dep-direction"
	// PrecedentImportedPackages counts the distinct packages under one
	// top-level directory that a package imports.
	PrecedentImportedPackages PrecedentFamily = "imported-packages"
	// PrecedentErrSentinelName is whether a package-level error value's name leads with err.
	PrecedentErrSentinelName PrecedentFamily = "err-sentinel-name"
	// PrecedentTestPackageName is whether a test file declares the package its directory's
	// sources declare.
	PrecedentTestPackageName PrecedentFamily = "test-package-name"
	// PrecedentParamNameByType is the name functions give a parameter of one type. In a
	// language whose call sites label arguments, the name is the API.
	PrecedentParamNameByType PrecedentFamily = "param-name-by-type"
	// PrecedentParamOrder is which of two parameter names functions taking both take first.
	PrecedentParamOrder PrecedentFamily = "param-order"
	// PrecedentCtxFirst is whether a function taking a context takes it first.
	PrecedentCtxFirst PrecedentFamily = "ctx-first"
	// PrecedentErrorLast is whether a function returning an error returns it last.
	PrecedentErrorLast PrecedentFamily = "error-last"
	// PrecedentNeedsDirection is whether, in a project defining two
	// targets of those names, the first's needs reach the second.
	PrecedentNeedsDirection PrecedentFamily = "needs-direction"
)

// Precedent is what a body of cases in the graph establishes: Follow of Cohort cases share one
// shape. It is established only when Cohort and Share clear the conformance gate (a imported-packages
// row, whose share is at least 0.95 by construction, is gated on Cohort alone); the zero value,
// and any row below the gate, is no precedent, a count and never a rule. Departures are the
// cases that do not follow it, so a reader can check each one against the count.
type Precedent struct {
	Family PrecedentFamily `json:"family"`
	Scope  PrecedentScope  `json:"scope"`
	Key    PrecedentKey    `json:"key"`
	Follow int             `json:"follow"`
	Cohort int             `json:"cohort"`
	// Share is Follow over Cohort, in [0, 1].
	Share       float64 `json:"share"`
	Established bool    `json:"established"`
	// Cited is up to three cases that follow the precedent.
	Cited      []Case `json:"cited,omitempty"`
	Departures []Case `json:"departures,omitempty"`
}

// PrecedentScope is where a precedent's cases were drawn from. Which fields are set depends on
// the family: Layers for the dep families, Language for the rest.
// A needs-direction row sets none: its cases are the workspace's projects.
type PrecedentScope struct {
	// Layers are top-level directories, "." for the workspace root: the sorted pair a
	// dep-direction row compares, or the one layer a imported-packages row counts imports into.
	Layers   []string `json:"layers,omitempty"`
	Language string   `json:"language,omitempty"`
}

// PrecedentKey is the shape a precedent's following cases share. Which fields are set depends
// on the family; a test-package-name, ctx-first or error-last key sets none, since the family
// names its one shape.
type PrecedentKey struct {
	// From and To are the layers a dep-direction precedent says imports run from and to.
	// For needs-direction they are target names: From's needs reach To.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// MaxImports is the most packages under the layer a imported-packages precedent lets one package
	// import: the imported-packages value knowledge.conformance enforces for the layer, the committed
	// one else the anchor, and never the cohort's own percentile.
	MaxImports int `json:"max_imports,omitempty"`
	// Prefix is the word an err-sentinel-name precedent says a name starts with, folded to
	// lower case.
	Prefix string `json:"prefix,omitempty"`
	// Type is the parameter type a param-name-by-type precedent names, as the language's
	// reader classes it (ctx for a context, the package qualifier dropped), and Name the name
	// it says that parameter takes.
	Type string `json:"type,omitempty"`
	Name string `json:"name,omitempty"`
	// Order is the two parameter names of a param-order precedent, in the order it says they
	// are taken.
	Order []string `json:"order,omitempty"`
}

// Case is one instance in the graph a precedent counts.
type Case struct {
	// Node is the graph node the case was read from: a symbol, a file, or for a dep family the
	// importing package's namespace.
	// For needs-direction it is the project's From target.
	Node string `json:"node"`
	// Source is a workspace-relative path, with a line when the index recorded one. For a dep
	// family it is the importing package's directory.
	// For needs-direction it is the project's path.
	Source string `json:"source"`
	// Imports are the directories a dep family case imports that the row counted, sorted.
	Imports []string `json:"imports,omitempty"`
}

// Holds is magus\graph().precedents' answer, and later magus\holds'.
// It is the majority shapes the indexes establish, and each one's freshness.
// A stale index contributed nothing or something old, so check Indexes first.
// A needs-direction row is read off the targets and reads no index.
// ADR 0022: domain noun, not PrecedentReport.
type Holds struct {
	Holds   []Precedent         `json:"holds"`
	Indexes []SymbolIndexStatus `json:"indexes"`
}

// SymbolDecl is one declaration a symbol index holds, with its doc comment as written. It is
// data: nothing in magus judges the doc, so a magusfile rule reads it and decides.
type SymbolDecl struct {
	// Node is the symbol node the declaration was read from.
	Node string `json:"node"`
	// Source is the declaration's workspace-relative path and line. An index records no
	// position inside a doc, so the declaration locates it.
	Source   string `json:"source"`
	Language string `json:"language"`
	Name     string `json:"name"`
	// Kind is the shape the naming index read: function, method, type, interface, struct or
	// value. It is empty when the index read none.
	Kind string `json:"kind"`
	// Owner is the enclosing type of a member, empty for a top-level declaration.
	Owner string `json:"owner"`
	// Doc is the whole doc comment, its lines kept.
	Doc string `json:"doc"`
}

// Symbols is magus\graph().symbols' answer: every declaration indexed.
// It carries each index's freshness, judged just before the read.
// A stale index contributed nothing or something old, so check Indexes first.
// ADR 0022: domain noun, not SymbolReport.
type Symbols struct {
	Symbols []SymbolDecl        `json:"symbols"`
	Indexes []SymbolIndexStatus `json:"indexes"`
}

// KnowledgeRelated ranks a bounded set around Focus. Truncated flags a candidate
// cap, independently of the shorter display window named by NextLimit.
type KnowledgeRelated struct {
	Focus     string        `json:"focus" yaml:"focus"`
	Walked    int           `json:"walked" yaml:"walked"`
	Truncated bool          `json:"truncated" yaml:"truncated"`
	Matches   []RelatedNode `json:"matches" yaml:"matches"`
	NextLimit int           `json:"next_limit,omitempty" yaml:"next_limit,omitempty"`
	Next      string        `json:"next,omitempty" yaml:"next,omitempty"`
}

// RelatedNode is a followable graph identity with its personalized PageRank.
type RelatedNode struct {
	ID    string  `json:"id" yaml:"id"`
	Score float64 `json:"score" yaml:"score"`
	Hops  int     `json:"hops" yaml:"hops"`
}

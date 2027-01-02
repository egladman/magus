package types

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/libs/safetyscissors/job"
)

// magus's diagnostic codes are the MGS#### family. The MECHANISM (the Code/Error types, the rendering, the
// errors.Is matching, the run-time sink) lives in the shared github.com/egladman/magus/libs/diagnostics framework; this file
// is magus's INSTANTIATION of it: the MGS docs-URL layout, the MGS catalog, and thin re-exports so the
// ~20 in-tree consumers keep using types.DiagnosticCode / DiagnosticError / DiagnosticErrorf unchanged.
// gopherbuzz instantiates the same framework separately for its own BZZ#### codes; the two namespaces
// never share a code.

// Diagnostic codes (MGS####): 1000=magusfile authoring, 2000=sandbox, 3000=workspace-scope, 4000=race detection, 5000=services, 6000=charms, 7000=knowledge-graph extraction, 8000=output references, 9000=auth/connector.

// Base URLs for diagnostic documentation, keyed by code-prefix subdir.
//
// These point at the rendered docs SITE, not at the Markdown source on the repo host.
// A code in a terminal is something a reader clicks while stuck, so it should land on a
// styled page with its navigation, search, and cross-links intact, not on a raw file
// view. It also means the URL survives the source moving, since the site keeps a
// redirect for a page that relocates and the blob URL would 404.
//
// No ".md": the site serves each code as a directory URL.
const (
	diagnosticSandboxBase   = "https://eli.gladman.cc/magus/reference/codes/sandbox/"
	diagnosticRaceBase      = "https://eli.gladman.cc/magus/reference/codes/race/"
	diagnosticMagusfileBase = "https://eli.gladman.cc/magus/reference/codes/magusfile/"
	diagnosticServicesBase  = "https://eli.gladman.cc/magus/reference/codes/services/"
	diagnosticCharmsBase    = "https://eli.gladman.cc/magus/reference/codes/charms/"
	diagnosticKnowledgeBase = "https://eli.gladman.cc/magus/reference/codes/knowledge/"
	diagnosticOutputRefBase = "https://eli.gladman.cc/magus/reference/codes/outputref/"
	diagnosticAuthBase      = "https://eli.gladman.cc/magus/reference/codes/auth/"
	// Capability gaps. MGS11## because every leading digit 1-9 is already a family, so a tenth
	// needs two digits, and 11 rather than 10 because MGS1010 is a magusfile code and an
	// "MGS10" prefix would silently steal it.
	diagnosticCapabilityBase = "https://eli.gladman.cc/magus/reference/codes/capability/"
)

// DiagnosticCode identifies a stable diagnostic (MGS#### code). It aliases the framework's Code type, so
// every consumer keeps referring to types.DiagnosticCode while the machinery is shared.
type DiagnosticCode = diagnostics.Code

// DiagnosticError is a typed error carrying an MGS code and message (the framework's Error). It implements
// error, and a DiagnosticCode is itself an errors.Is sentinel, so a caller matches one idiomatically:
// errors.Is(err, types.ExecDenied).
type DiagnosticError = diagnostics.Error

// DiagnosticEvent is one diagnostic fired during a run (the framework's Event).
type DiagnosticEvent = diagnostics.Event

// DiagnosticSink records diagnostics fired during a run (the framework's Sink).
type DiagnosticSink = diagnostics.Sink

// ErrDiag is a sentinel for use with errors.Is on DiagnosticError values.
var ErrDiag = diagnostics.ErrSentinel

// mgs is the magus diagnostic domain: it maps an MGS code to its docs page by prefix range. Every magus
// coded error is minted through it so the docs URL is captured for rendering.
var mgs = diagnostics.New(func(c DiagnosticCode) string {
	switch {
	// BEFORE the single-digit cases: MGS11## starts with "MGS1" too, so the magusfile family
	// would otherwise swallow it. `magus doctor`'s diagnostic-docs check keeps this honest:
	// it resolves every code's URL back to a file on disk, so a mis-routed code has no page and
	// fails rather than shipping a dead link.
	case strings.HasPrefix(string(c), "MGS11"):
		return fmt.Sprintf("%s%s/", diagnosticCapabilityBase, string(c))
	case strings.HasPrefix(string(c), "MGS9"):
		return fmt.Sprintf("%s%s/", diagnosticAuthBase, string(c))
	case strings.HasPrefix(string(c), "MGS8"):
		return fmt.Sprintf("%s%s/", diagnosticOutputRefBase, string(c))
	case strings.HasPrefix(string(c), "MGS7"):
		return fmt.Sprintf("%s%s/", diagnosticKnowledgeBase, string(c))
	case strings.HasPrefix(string(c), "MGS6"):
		return fmt.Sprintf("%s%s/", diagnosticCharmsBase, string(c))
	case strings.HasPrefix(string(c), "MGS5"):
		return fmt.Sprintf("%s%s/", diagnosticServicesBase, string(c))
	case strings.HasPrefix(string(c), "MGS4"):
		return fmt.Sprintf("%s%s/", diagnosticRaceBase, string(c))
	case strings.HasPrefix(string(c), "MGS1"):
		return fmt.Sprintf("%s%s/", diagnosticMagusfileBase, string(c))
	// The sandbox family holds the workspace-scope codes too: MGS3### pages live beside MGS2###.
	case strings.HasPrefix(string(c), "MGS2"), strings.HasPrefix(string(c), "MGS3"):
		return fmt.Sprintf("%s%s/", diagnosticSandboxBase, string(c))
	default:
		return ""
	}
})

// The owners a prefix is registered under: magus's own catalog, and whichever workspace
// declares a diagnostics.prefix.
const (
	DiagnosticOwnerMagus     = "magus"
	DiagnosticOwnerWorkspace = "workspace"
)

// mgsPrefix is the MGS catalog's prefix, read off a code in it.
var mgsPrefix = diagnostics.Prefix(NoCITarget)

// DiagnosticOrigin says who minted a diagnostic code: a catalog compiled into magus, or the
// workspace, under the prefix its magus.yaml declares.
type DiagnosticOrigin string

const (
	// DiagnosticOriginUnknown is a code under a prefix nobody registered: a program that
	// never ran magus's startup, or a code that is neither magus's nor its workspace's.
	DiagnosticOriginUnknown   DiagnosticOrigin = ""
	DiagnosticOriginBuiltin   DiagnosticOrigin = "builtin"
	DiagnosticOriginWorkspace DiagnosticOrigin = "workspace"
)

// CodeOrigin derives c's origin from its prefix. MGS is builtin whatever the registry holds,
// since this package owns that catalog; any other prefix is builtin or the workspace's by
// who registered it, and unknown when nobody did. Nothing stores an origin beside a code,
// so a workspace cannot claim builtin by saying so.
func CodeOrigin(c DiagnosticCode) DiagnosticOrigin {
	if diagnostics.Prefix(c) == mgsPrefix {
		return DiagnosticOriginBuiltin
	}
	owner, ok := diagnostics.Owner(c)
	switch {
	case !ok:
		return DiagnosticOriginUnknown
	case owner == DiagnosticOwnerWorkspace:
		return DiagnosticOriginWorkspace
	default:
		return DiagnosticOriginBuiltin
	}
}

// DiagnosticDocs is the one docs resolver for a diagnostic code, keyed by prefix: MGS
// resolves through magus's own pages, the workspace's declared Prefix through its Docs
// template, and any other prefix to "". The zero value resolves MGS codes only.
type DiagnosticDocs struct {
	// Prefix is the workspace's declared code prefix (magus.yaml diagnostics.prefix).
	Prefix string
	// Docs is the page template for a workspace code, with {code} standing for the code
	// (magus.yaml diagnostics.docs). Empty means the workspace documents no codes.
	Docs string
}

// URL is c's docs page, or "" when neither magus nor the workspace documents c.
func (d DiagnosticDocs) URL(c DiagnosticCode) string {
	switch p := diagnostics.Prefix(c); {
	case p == mgsPrefix:
		return mgs.URL(c)
	case p != "" && p == d.Prefix && d.Docs != "":
		return strings.ReplaceAll(d.Docs, "{code}", string(c))
	}
	return ""
}

// CodeURL returns the documentation URL for an MGS code, and "" for any other: a workspace
// code's page is DiagnosticDocs.URL's to resolve.
func CodeURL(c DiagnosticCode) string { return DiagnosticDocs{}.URL(c) }

// RegisterDiagnosticPrefix reserves a workspace's declared prefix, refusing one that is
// malformed or collides with a prefix a registered catalog holds. It registers the MGS
// catalog first, so a program that never ran magus's startup still refuses MGS.
func RegisterDiagnosticPrefix(prefix string) error {
	if err := diagnostics.RegisterCatalog(DiagnosticOwnerMagus, allDiagnosticCodes); err != nil {
		return fmt.Errorf("register the MGS catalog: %w", err)
	}
	if err := diagnostics.Register(prefix, DiagnosticOwnerWorkspace); err != nil {
		return fmt.Errorf("diagnostics.prefix: %w", err)
	}
	return nil
}

// WorkspaceDiagnosticCode validates text as a code under the workspace's declared prefix:
// the prefix followed by four digits. It refuses every code when prefix is empty, naming
// the magus.yaml key that declares one, and refuses a built-in or foreign prefix. The
// prefix is registered on the way, so the code it returns reads as the workspace's.
func WorkspaceDiagnosticCode(prefix, text string) (DiagnosticCode, error) {
	c := DiagnosticCode(text)
	if prefix == "" {
		return "", fmt.Errorf("%q: this workspace declares no diagnostic prefix, which diagnostics.prefix in magus.yaml sets", text)
	}
	if err := RegisterDiagnosticPrefix(prefix); err != nil {
		return "", err
	}
	got := diagnostics.Prefix(c)
	if CodeOrigin(c) == DiagnosticOriginBuiltin {
		return "", fmt.Errorf("%q is in the %s catalog magus ships, which only magus mints, so use this workspace's prefix %s", text, got, prefix)
	}
	if got != prefix {
		return "", fmt.Errorf("%q is not under this workspace's prefix %s (diagnostics.prefix in magus.yaml)", text, prefix)
	}
	digits := text[len(got):]
	if len(digits) != 4 || strings.Trim(digits, "0123456789") != "" {
		return "", fmt.Errorf("%q is not %s followed by four digits", text, prefix)
	}
	return c, nil
}

// IsDiagnosticCode reports whether text is shaped as a code, capitals then four digits,
// under a prefix this process knows: MGS, or one a catalog or the workspace registered.
// A pattern routes as a code only when its prefix is declared, so ACME1001 in a workspace
// that never declared ACME stays text.
func IsDiagnosticCode(text string) bool {
	p := diagnostics.Prefix(DiagnosticCode(text))
	digits := text[len(p):]
	if len(p) < 2 || len(digits) != 4 || strings.Trim(digits, "0123456789") != "" {
		return false
	}
	return CodeOrigin(DiagnosticCode(text)) != DiagnosticOriginUnknown
}

// DiagnosticCodeRef is a code as it crosses into Buzz: the magus\DiagnosticCode object that
// magus\diagnosticCode mints and magus\raise takes, so a typo is a type error rather than a
// string that renders like a real code.
type DiagnosticCodeRef struct {
	Code   string           `json:"code" yaml:"code"`
	Origin DiagnosticOrigin `json:"origin" yaml:"origin"`
}

const NoCITarget DiagnosticCode = "MGS1001"
const SpellShadowed DiagnosticCode = "MGS1002"
const BespokePhaseFragmentName DiagnosticCode = "MGS1003"
const UnreachedFootprintDecl DiagnosticCode = "MGS1004"
const RedundantFootprintGlob DiagnosticCode = "MGS1005"
const UnknownTarget DiagnosticCode = "MGS1006"
const TargetDependencyCycle DiagnosticCode = "MGS1007"
const TargetMissingContext DiagnosticCode = "MGS1008"
const TargetNeverReplays DiagnosticCode = "MGS1009"
const AffectedSetUncomputable DiagnosticCode = "MGS1010"
const CrossOutputOwnerUnknown DiagnosticCode = "MGS1011"
const CrossOutputCycle DiagnosticCode = "MGS1012"
const CrossOutputGlobEscapes DiagnosticCode = "MGS1013"
const CrossOutputNotProduced DiagnosticCode = "MGS1014"
const CrossDepOwnerUnknown DiagnosticCode = "MGS1015"
const GoModReplaceDrift DiagnosticCode = "MGS1016"
const MagusfileIsNotASpell DiagnosticCode = "MGS1017"
const DeadOutputGlob DiagnosticCode = "MGS1018"
const SelfStalingOutput DiagnosticCode = "MGS1019"
const OutputOwnedByTwoTargets DiagnosticCode = "MGS1020"
const WorkspaceNeedsNewerMagus DiagnosticCode = "MGS1021"
const MagusfileOnlyMember DiagnosticCode = "MGS1022"
const ProviderPathRejected DiagnosticCode = "MGS1023"
const ProviderProjectShadowed DiagnosticCode = "MGS1024"
const MagusfileAPIRemoved DiagnosticCode = "MGS1025"
const CacheableSecretRead DiagnosticCode = "MGS1026"

// SecretGrantInvalid covers every way a secret grant is unusable: a missing field, a
// wildcard or non-ASCII host, a header that is not a legal field name. ONE code
// rather than one per rule, because the resolution is the same in every case (fix
// the declaration the error names), and a caller branching on it wants "this grant
// is malformed", not which clause caught it. The message carries the specifics.
const SecretGrantInvalid DiagnosticCode = "MGS1027"

// UndeclaredSeedingFile is a changed file no project declares that still pulled a
// project into the affected set through directory containment. It reruns targets
// while moving no cache key, so the work is real and its result was already
// correct: the expensive half of an under-declaration, with the silent half
// (nothing reruns when the file DOES matter) waiting behind it.
const UndeclaredSeedingFile DiagnosticCode = "MGS1028"

// UnmatchableSourceGlob is a source or read declaration whose static directory
// prefix lands inside a pruned tree (project.IgnoreDirs: gen, vendor, node_modules,
// target). The expansion walk skips those directories wholesale, so the pattern
// matches nothing and silently contributes no cache key: the target replays while
// the files it named change underneath it.
//
// The mirror of MGS1014, which catches a declared OUTPUT that no run produces. Both
// are a declaration disconnected from reality, and both are invisible without a
// check: `describe target` lists the glob under sources either way.
//
// An EXACT path is not reported: a wildcard-free declaration names one file, so it
// is resolved by stat rather than the walk and reaches the key normally. Only a
// pattern is unmatchable, and only because letting one reach into a pruned tree is
// what pruning exists to prevent (a bare **/*.js would hash all of node_modules).
const UnmatchableSourceGlob DiagnosticCode = "MGS1029"

// OutputIsAnotherProjectsSource is a file one project declares as an OUTPUT that
// another project's source glob also claims. Nothing is wrong until the file's
// content changes: then the generating project rewrites it, the claiming project
// sees a declared source move underneath a target it is running, and reports the
// write as an undeclared mutation (MGS4007) against a file that is generated by
// definition.
//
// Static, from the declarations alone: no run required, and it holds whether or not
// the content happens to be drifting today. That is the point: this repository
// carried the conflict on every project's MAGUS.md for as long as the markdown
// spell has claimed **/*.md, and only the one whose bytes went stale ever surfaced.
//
// EXACT output paths only, against the other project's globs. The same decidability
// line MGS4002 draws: glob-vs-glob overlap is not decidable in general, but asking
// whether a pattern matches one literal path is.
const OutputIsAnotherProjectsSource DiagnosticCode = "MGS1031"

// MemoryDeclarationDrift is a target whose memory_mb disagrees with the peak
// resident memory magus has actually measured for it, in either direction, or
// that declares nothing while measurably taking a material share of the machine.
//
// This is what keeps memory_mb honest. A declared figure is only as good as its
// declarations, and declarations rot silently: a target written at 2GB grows to
// 9GB over a year and the gate quietly stops protecting anything, while a target
// declared far above what it uses refuses peers that would have fit. magus already
// records a peak per target, so the disagreement is a fact it holds rather than a
// question for the author.
//
// Advice, never a failure. The measurement is a maximum over recent runs on
// whatever machines happened to run them, and the author is entitled to declare a
// figure that differs deliberately: a ceiling for a target whose peak varies with
// its input, say. magus reports what it measured; the number in the magusfile
// stays a human's to write.
const MemoryDeclarationDrift DiagnosticCode = "MGS1030"

// TimeoutDeclarationDrift is a target whose declared timeout no longer describes
// how long it takes: recorded runs reach it (so the ceiling is about to fail a
// legitimate build) or fall so far below it that it would not end a hang inside
// any useful window.
//
// The sibling of MGS1030, and honest for the same reason: magus already records a
// duration per target, so the disagreement is a fact rather than a question. Advice
// rather than a failure: a guard is deliberately a multiple of the worst run, and
// how large a multiple is the author's call.
//
// There is no undeclared arm, which is where it parts from MGS1030. An undeclared
// memory figure is measurably harmful (machine-wide admission is blind to the
// target), while an undeclared ceiling is the documented default and harms only the
// runaway case, and a target that never terminates records no duration to argue
// from, so the evidence for that finding does not exist.
const TimeoutDeclarationDrift DiagnosticCode = "MGS1032"

// SlotsDeclarationDrift is a target whose `slots` cap and measured width disagree. Its
// runs use half the cap or less, saturate it, or exceed it; or it declares none and
// runs wider than its grant. Advice, never a failure: the cap is the author's, and one
// machine's measurement is no figure to commit.
const SlotsDeclarationDrift DiagnosticCode = "MGS1085"

// GeneratedOutsideGen is a committed file a program writes outside a gen folder, at a path
// generated.allow does not name. Advice, never a failure: where generated
// files live is the workspace's convention.
const GeneratedOutsideGen DiagnosticCode = "MGS1086"

// CacheableExternalOp is a cacheable target composing a spell op that declares a
// relation to the world outside the tree (spells.External) the cache key cannot
// see: a scanner reading a vulnerability feed, or a push, signature or deploy.
//
// The sibling of MGS1026, and for the same reason: what makes it worth a check is
// that the failure is GREEN. A replayed scan reports the CVEs of whenever it last
// ran, and a replayed push reports a delivery that never happened. Neither surfaces
// where it was caused.
//
// A reads-external op has two answers, not one: declare skip_cache, or let the
// spell probe the external data's identity (Tool.observe) so it keys like any other
// input. A mutates-external op has only the first: a side effect cannot be hashed.
const CacheableExternalOp DiagnosticCode = "MGS1033"

// ObservationKeyedAsVersion is a spell declaring one command as BOTH a tool's version
// probe and its observation probe, with no VersionKey narrowing the version half.
//
// The two probes have deliberately different reach: an observation is scoped to the
// targets whose ops drive the binary, while a version probe keys EVERY target in
// every project that binds the spell. Declaring one command as both, and narrowing
// neither, routes the observation-class half of its output through the unscoped
// channel. Whatever moves on the feed's clock then invalidates targets that never
// run the tool.
//
// MEASURED once, which is why it is a code rather than a comment: the go spell
// declared `govulncheck -version` as both, and that output ends with the
// vulnerability database's publication date, so every database release invalidated
// every build, test and lint entry in every Go project.
//
// Two answers. Drop the version probe and keep the observation, which is right when
// the command cannot report the tool's own version separately from the feed's. Or
// declare a VersionKey that extracts the version alone, which keeps a genuine tool
// upgrade keying everything while the feed keys only its drivers.
const ObservationKeyedAsVersion DiagnosticCode = "MGS1037"

// RemovedOption is a magus.project key that an older magus accepted and this one
// removed. It is fatal where an unrecognized key is only ignored: an unrecognized key
// may come from a NEWER magus, so ignoring it with upgrade advice is right, but a
// removed key comes from an older one, and that advice sends someone already on the
// newest binary in a circle while the value they declared goes unhonored.
const RemovedOption DiagnosticCode = "MGS1038"

// MagusNotImported is a magusfile, spell or script calling magus\ without importing
// it. magus was bound into every program implicitly until v0.5.0 made it an ordinary
// host module, so a file written for an older magus fails with a bare
// `undefined: magus` that says nothing about the one-line fix.
const MagusNotImported DiagnosticCode = "MGS1039"

// UnknownConfigKey is a magus.yaml key this magus does not recognize. Until v0.5.0 the
// load only warned and carried on, so a file that loaded then can stop the load now,
// and the code is what links that failure to the page saying why it changed.
const UnknownConfigKey DiagnosticCode = "MGS1040"

// RemoteSpellUndeclared is an import of a registry path that magus.yaml does not
// declare. The declaration names the tag the lock pins, so without one there is no
// digest to verify and nothing to load.
const RemoteSpellUndeclared DiagnosticCode = "MGS1041"

// RemoteSpellDigestMismatch is a pinned spell whose bytes do not hash to the pin:
// served that way by a registry, or found that way in the cache while MAGUS_OFFLINE
// forbids a fresh pull. Nothing loads.
const RemoteSpellDigestMismatch DiagnosticCode = "MGS1042"

// RemoteSpellLockStale is a declared remote spell magus.lock does not pin, or pins for
// a different tag than magus.yaml now tracks. Only the update charm resolves a tag, so
// an ordinary run refuses rather than resolving it itself.
const RemoteSpellLockStale DiagnosticCode = "MGS1043"

// SpellOverrideInvalid is a magus.yaml spell override that replaces nothing usable: its
// path holds no spell, the spell there has another name than the embedded one it
// replaces, or it names an embedded spell this magus does not ship.
const SpellOverrideInvalid DiagnosticCode = "MGS1044"

// GuardRuleMisdeclared is a magus\guard.spawn, command or write registration the
// workspace cannot use: one that is not a function, a second one in the same load, or
// one outside the root magusfile. The load stops, because a rule that silently did not
// register is a guard that looks enforced and is not.
const GuardRuleMisdeclared DiagnosticCode = "MGS1045"

// MisconfiguredEnvVar is a MAGUS_* environment variable that is provably wrong: a name
// magus retired, or a near miss of one it reads. Every command stops before doing any
// work and `magus shell` denies, because a value exported for magus and silently not
// honored is a configuration that looks applied and is not.
const MisconfiguredEnvVar DiagnosticCode = "MGS1046"

// SpellImportEscapesWorkspace is a relative import every candidate of which resolves
// outside the workspace root. A load that followed it would read another checkout's
// files, so the same magusfile would load differently in a worktree than in main.
const SpellImportEscapesWorkspace DiagnosticCode = "MGS1047"

// LayerDeclarationInvalid is a magus.project "layers" entry magus cannot honor: a
// directory that does not exist, a glob matching no directory, a path escaping the
// workspace, or a blank or malformed layer name. The load stops rather than let a
// layer silently cover nothing.
const LayerDeclarationInvalid DiagnosticCode = "MGS1048"

// ManifestScriptDelegation is a target whose body runs a script a manifest defines
// (`pnpm run build`, `poe lint`). The script's steps, inputs and outputs live in the
// manifest, where the cache key and the affected set cannot see them. Which argv
// shapes delegate is declared by each spell's mgs_listScriptRunners.
const ManifestScriptDelegation DiagnosticCode = "MGS1049"

// CarryApprovalsInvalid is a magus.yaml queue.carry_approvals entry that names no
// tier, or names code. The load stops: a misspelled tier read as absent would dismiss
// approvals the workspace meant to keep, and code carried would let the merge queue
// count an approval nobody gave to that code.
const CarryApprovalsInvalid DiagnosticCode = "MGS1050"

// SpellContractViolated is a spell whose exported mgs_ functions do not match the spell
// contract: one declares a return type other than the contract's (`> any` included) or
// none, takes parameters, or is not a contract function at all. The spell does not
// load, because magus would otherwise read a value whose shape nothing checked, and an
// mgs_ function it does not know is a declaration it would silently ignore.
const SpellContractViolated DiagnosticCode = "MGS1051"

// ModelTierDeclarationUnusable is a magus\modelTiers or magus\modelTier call
// the load cannot use: a bad enum, default, host key or mapping function.
// A second call and a call outside the root magusfile land here too.
// The load stops: a declaration that silently failed would read as tiered.
const ModelTierDeclarationUnusable DiagnosticCode = "MGS1052"

// FootprintDeclaredBothWays is one target declaring a path, or two overlapping globs,
// both as produced and with editsExistingSource: true. The two modes contradict: a
// produced file is snapshotted, replayed and cleaned, an edited source is hashed and
// never replayed or cleaned. The load stops rather than pick one.
const FootprintDeclaredBothWays DiagnosticCode = "MGS1053"

// WorkspaceMissing is a knowledge.workspaces entry whose path does not exist,
// is not a directory, or holds no magus workspace. Every listed workspace's
// load stops until the entry is deleted or the checkout returns.
const WorkspaceMissing DiagnosticCode = "MGS1054"

// WorkspacesCommitted is knowledge.workspaces set in a repository's magus.yaml.
// The list is personal: it lives in the user config, so connecting two
// workspaces commits nothing.
const WorkspacesCommitted DiagnosticCode = "MGS1055"

// WorkspaceEntryShape is a knowledge.workspaces entry the load cannot read: a
// bare string, an unknown key, a bad or repeated name, or a relative path.
const WorkspaceEntryShape DiagnosticCode = "MGS1056"

// WorkspacesTracked is a connected workspace whose VCS does not ignore
// .magus/workspaces, so the links the load makes could be committed.
const WorkspacesTracked DiagnosticCode = "MGS1057"

// WorkspacesNotALink is a regular file or directory where the load would put
// a symlink under .magus/workspaces. The load deletes nothing it did not make.
const WorkspacesNotALink DiagnosticCode = "MGS1058"

// WorkspaceNotConnected is a read pattern under .magus/workspaces/<name> when
// no such workspace is connected here, as in CI or a fresh clone.
const WorkspaceNotConnected DiagnosticCode = "MGS1059"

// SourceGlobInAnotherProject is a project source glob whose static prefix
// lies in another project's directory: outside its own tree, or in a project
// nested in it. The edge to that project is a depends_on or a ctx.readsFiles.
const SourceGlobInAnotherProject DiagnosticCode = "MGS1060"

// DependsOnRoot is a nested project's depends_on naming the root project,
// whose directory is the whole workspace.
const DependsOnRoot DiagnosticCode = "MGS1061"

// CrossNeedsUndeclared is a ctx.needs on another project's target that the
// project's depends_on does not name. A ctx.needs on the root needs none,
// since MGS1061 refuses naming the root.
const CrossNeedsUndeclared DiagnosticCode = "MGS1062"

// EditPlanRefused reports a refused plan or stale digest from splice\apply.
const EditPlanRefused DiagnosticCode = "MGS1063"

// EditDirNotEmpty is a splice\remove of a directory that would still hold an entry
// once the plan is applied. The same plan must remove or move away every entry
// under it, and remove each nested directory by name.
const EditDirNotEmpty DiagnosticCode = "MGS1083"

// EditPathMissing is a splice\remove of a path that does not exist. A caller for
// whom absence is the goal passes allow_missing, and the plan reports the removal
// as already held.
const EditPathMissing DiagnosticCode = "MGS1084"

// SlotClaimInvalid is a slot policy's claim with a floor or ceiling of zero or less, or
// a floor above its ceiling. No clamp to the budget can make it mean one thing.
const SlotClaimInvalid DiagnosticCode = "MGS1081"

// SlotPolicyImportsHostModule is a slot policy that imports a host module. A policy runs
// in a pure session, so its claim depends on its measures and nothing it could read.
const SlotPolicyImportsHostModule DiagnosticCode = "MGS1082"

// SourceIsAlsoOutput is one target naming a path in both ctx.readsFiles and
// ctx.writesFiles. The cache restores an output before the target runs, so the bytes
// keying the target are the bytes the cache wrote: an edit to that file can neither
// miss the cache nor be read by the target that declared it.
const SourceIsAlsoOutput DiagnosticCode = "MGS1034"

// WriteWithoutRWCharm is a target with an rw branch that writes a file outside it, so
// the run that was given no rw charm edits the tree anyway and then reports its own edit.
const WriteWithoutRWCharm DiagnosticCode = "MGS1035"

// FootprintDropsOpGlobs is a target that declares its own footprint and then composes a
// spell op reading file kinds that footprint never names.
//
// A ctx.readsFiles call REPLACES the project baseline (buildStep), and a spell
// contributes its globs project-wide unless it declares them per target, so narrowing a
// target's footprint silently drops the very files the ops in its body run on. The
// target then replays on an edit to them.
//
// The failure is GREEN, which is what earns it a code over a comment: the op is skipped,
// not failed, and a sibling target that kept the baseline still re-runs, so the gate
// stays green while the formatter or the suite never saw the change. Measured in this
// workspace four times before anyone wrote the rule down.
//
// It fires only on total omission. A footprint naming one *.go path is a narrowing its
// author meant; a footprint naming no Go file at all under a target that calls go-fmt is
// the mistake, and the two are distinguishable without knowing what the op reads.
const FootprintDropsOpGlobs DiagnosticCode = "MGS1036"
const PathReadDenied DiagnosticCode = "MGS2001"
const PathWriteDenied DiagnosticCode = "MGS2002"
const EnvStripped DiagnosticCode = "MGS2003"
const AllowlistUnresolved DiagnosticCode = "MGS2004"
const SandboxUnsupported DiagnosticCode = "MGS2005"
const PathShimSuspected DiagnosticCode = "MGS2006"
const ExecDenied DiagnosticCode = "MGS2007"
const ProcSocketWithheld DiagnosticCode = "MGS2008"

// SandboxWeakened is a nested or forwarded run asking for a weaker sandbox mode than
// the run that started it. A mode only strengthens on the way down.
const SandboxWeakened DiagnosticCode = "MGS2010"
const SecretTooShortToMask DiagnosticCode = "MGS2011"

// SandboxRequired is sandbox mode required where the kernel cannot confine a child:
// MGS2005's fallback to binding checks, refused. Code the caller does not trust must
// not run behind checks it can step around.
const SandboxRequired DiagnosticCode = "MGS2012"

// EnvReadWithheld is code running under a sandbox reading a variable that is set but
// that the policy withholds. The read answers "unset" so the code gets nothing it was
// not granted; this names the variable and the target, never the value, for whoever
// reads the run.
const EnvReadWithheld DiagnosticCode = "MGS2013"

// ToolCacheUnscoped marks a tool cache that resolves outside the checkout, where another
// checkout's results answer for this one's. The guard names it on a direct lint run and
// doctor on the effective cache.
const ToolCacheUnscoped DiagnosticCode = "MGS2014"
const DescendantBoundaryCrossed DiagnosticCode = "MGS3001"
const VCSUnavailable DiagnosticCode = "MGS3002"
const ToolNotOnPath DiagnosticCode = "MGS3003"

// ToolNotReady is ToolNotOnPath one level deeper: the binary IS present, but the
// service it talks to is not reachable. Same category (the environment, not the
// code), so it sits beside it rather than in a family of its own.
const ToolNotReady DiagnosticCode = "MGS3004"

// CapabilityAbsent reports a code that says this host lacks what a target
// needs: its tool, or the service the tool talks to. The target could not run
// here, so its code was never tried.
func CapabilityAbsent(c DiagnosticCode) bool {
	return c == ToolNotOnPath || c == ToolNotReady
}

// ToolTooOld is the fourth question about a tool: it exists, it reports a version,
// it is usable, and that version is below the declared minimum.
const ToolTooOld DiagnosticCode = "MGS3005"

// ToolTooNew is ToolTooOld's other side: the version is at or above a ceiling the
// spell or the workspace excludes. A separate code rather than a shared "version
// rejected" because the remediation is the opposite one, and because folding both
// into MGS3005 is exactly the defect this pair replaced: a too-new binary being
// told it was too old.
const ToolTooNew DiagnosticCode = "MGS3006"

// ProjectLockHeldByAncestor is a magus run that cannot proceed because a project it
// must lock is already locked by one of its OWN ancestor invocations, which cannot
// release it until this run exits. It sits in the environment family beside the tool
// codes: nothing in the workspace is wrong, the process context the run was started in
// makes it impossible. Named for the condition it detects, not for a "re-entrant lock"
// magus does not offer.
const ProjectLockHeldByAncestor DiagnosticCode = "MGS3007"

// NoWorkspaceRoot is the most common first-run failure: no ancestor directory
// declares a workspace (magus.yaml) or a contiguous run of projects (magusfile.buzz,
// magusfiles/, go.mod) reaching one. `magus init` is the fix in both cases, so the
// message names it directly rather than leaving the reader to find the command.
const NoWorkspaceRoot DiagnosticCode = "MGS3008"

// MachineBudgetExhausted is a step magus did not start because its slots and memory
// did not fit beside what every other magus on this machine holds. The workspace is
// fine; the machine cannot seat the work.
//
// The step waits budget_wait first, then exits 75 (EX_TEMPFAIL): it succeeds once the
// holder finishes. A declaration larger than the whole budget exits 78 (EX_CONFIG).
const MachineBudgetExhausted DiagnosticCode = "MGS3009"

// RedundantGateDeferred is a ci gate magus did not start because an
// identical-or-equivalent gate already passed for this branch on this
// machine. It joins MGS3007/MGS3009 in the environment family: the workspace
// is fine, what already happened on this machine is what changes the answer.
//
// Machine load used to be required too, and that made this unreachable where
// it mattered: the load reading comes from the server, ordinary commands run
// without a persistent one, so an idle machine always advised and ran the
// duplicate anyway. Redundancy alone defers now; a nested run still only
// advises, because it counts its own ancestors' claims as load.
//
// Exits 75 (EX_TEMPFAIL) like MGS3009: the same invocation is valid and runs
// once the branch has a real delta, or immediately with the override flag.
const RedundantGateDeferred DiagnosticCode = "MGS3010"

// TargetCeilingExceeded is a target magus cancelled because it outran the timeout
// its magusfile declared. It joins MGS3007/MGS3009/MGS3010 in the environment
// family: nothing in the workspace is wrong to read, the run took longer than the
// author said it may.
//
// A FAILURE, never a skip and never a pass. A ceiling that lets the invocation
// continue is a log line, and the incident this exists for was an invocation that
// held three project locks for over an hour with nothing running: the shape a
// build tool must not report as success.
const TargetCeilingExceeded DiagnosticCode = "MGS3011"

// InvocationStalled is a run magus aborted because nothing moved: no target started,
// finished, or wrote a line of output for the stall window, while every selected
// project's lock stayed held. It joins MGS3007/MGS3009/MGS3010 in the environment
// family: the workspace is fine, the process is what stopped making progress.
//
// The other half of MGS3011, not a duplicate of it. A ceiling bounds a target that
// runs LONG, and only one whose author declared a bound; this bounds an invocation
// making no progress AT ALL, in any of its work. The shape it exists for is a
// post-batch pass wedged on a network read while every observer reported an idle
// machine, which no target's ceiling covers because no target was running.
const InvocationStalled DiagnosticCode = "MGS3012"

// BuildSlotsDeadlocked is a run magus refused because every one of its concurrency
// slots is held by a step that is itself waiting, so no slot can free and the steps
// queued for one would wait forever. It joins MGS3007/MGS3009/MGS3010 in the
// environment family: nothing about the workspace is wrong, the process has arranged
// itself into a wait nothing in it can end.
//
// The half of MGS3012 that can be answered rather than merely reported. The watchdog
// says a run stopped moving, after the window it takes to be sure; this says why
// within seconds, and names every holder and what each is blocked on, because the
// admission path knows both.
const BuildSlotsDeadlocked DiagnosticCode = "MGS3013"

// GateSuperseded is an earlier gate magus stopped because a LATER gate started on the
// same tree and asked for the project locks it holds. It joins MGS3007/MGS3010/MGS3012
// in the environment family: nothing in the workspace is wrong and nothing failed, the
// tree the verdict was about moved on.
//
// The ordering is decided by the tree and never by the caller: one workspace root, both
// invocations the whole ci target, later start wins. There is no priority to set,
// because a verdict about a tree that has since changed is worthless whoever asked for
// it, and the compute spent producing it is waste either way.
//
// Exits 75 (EX_TEMPFAIL) like MGS3009/MGS3010: nothing here is broken, and the same
// command is valid again the moment the later gate finishes.
const GateSuperseded DiagnosticCode = "MGS3014"

// WorkspaceLoadFailed is a server call against a workspace whose magusfiles failed to
// load. The proximate cause of the refusal; the BZZ or MGS code the load stopped on
// rides beside it as the underlying one. Retrying cannot help until a source changes.
const WorkspaceLoadFailed DiagnosticCode = "MGS3016"

// WorkspaceStillLoading is a server call against a workspace still being loaded. The
// transient twin of MGS3016: the same call succeeds once the load finishes.
const WorkspaceStillLoading DiagnosticCode = "MGS3017"

// WritePathIsDirectory is a job fork whose write paths name an existing directory, a
// project root or the workspace root included. A directory claims every file under it,
// so the job overlaps every other job that edits anything there, and the overlap report
// fills with pairs that share no file. Only a directory the job creates stays declarable.
const WritePathIsDirectory DiagnosticCode = "MGS3018"

// QueueCredentialMismatch is a merge queue whose base requires the queue's commit
// status from one integration while apply holds another's credential. The provider
// counts none of the statuses the queue posts, so every change would wait forever;
// apply refuses at its start instead.
const QueueCredentialMismatch DiagnosticCode = "MGS3019"

// BrokerUnavailable is a step magus did not start under `broker: required` because no
// broker answered: nothing could arbitrate this host's capacity. Exits 69
// (EX_UNAVAILABLE), apart from MGS3009's 75, so a wrapper can tell "no arbiter" from
// "the host is busy".
const BrokerUnavailable DiagnosticCode = "MGS3022"

// PipeCycle is a run whose standard input is written, through a chain of processes
// holding at least one other magus, by itself. Each would wait for the one before it to settle its locks,
// so none ever would; the run is refused before it takes any lock.
const PipeCycle DiagnosticCode = "MGS3023"

// HookHostUnnamed is a call from installed hook glue that names no agent host. The
// configuration `magus describe harness` prints passes the host explicitly, so a
// call without one comes from a hand-written or stale config, and it is refused
// rather than defaulted to one host.
const HookHostUnnamed DiagnosticCode = "MGS3024"

// ServerProtocolOutdated is a client that reached a magus server, or a per-process pool,
// still speaking the socket protocol from before it carried HTTP: a process started by an
// older magus. Restarting it is the fix.
const ServerProtocolOutdated DiagnosticCode = "MGS3025"

// QueueHookNotACommand is a merge queue hook flag whose value is not a command and
// its arguments: it holds shell syntax (a variable, a substitution, an operator, a
// redirection, a glob, an assignment prefix) that nothing would act on, since the
// queue runs a hook with no shell. Refused before anything runs.
const QueueHookNotACommand DiagnosticCode = "MGS3026"

// QueueRunUntrusted is a merge queue apply asked to follow a validation run that
// something other than the base branch's own queue workflow started: a pull request's
// event, a fork, another branch or another workflow. What such a run uploads is its
// author's claim, so apply reads none of it.
const QueueRunUntrusted DiagnosticCode = "MGS3027"

// QueuePlanUnverified is a merge queue plan that disagrees with what apply reads
// itself: another base or remote, a base commit the base does not carry, or a stack
// base that is not the reviewed head of the change beneath. Apply stops before it
// merges anything that rests on it.
const QueuePlanUnverified DiagnosticCode = "MGS3028"

// SavedPlanRefused is a `magus run --stdin` plan that cannot be run as asked: the
// document is not a shard plan, or the invocation names a shard, target or shard
// count the plan does not have. Refused before anything runs, because running part of
// a plan, or a plan for another target, gates less than the caller asked for and
// still exits 0.
const SavedPlanRefused DiagnosticCode = "MGS3029"

// PipeUpstreamFailed is a magus stage upstream of a run in a shell pipe that exited
// non-zero. A run that sees it before taking its locks starts nothing; the last stage
// of a pipeline that succeeded exits with it, so the pipeline fails without pipefail.
const PipeUpstreamFailed DiagnosticCode = "MGS3030"

// WritePathClaimUngradable is a job fork whose write path claims a declaration
// (`<path>#<declaration>`) that no footprint could grade: a glob or an empty
// declaration, a checkout whose version control does not place changed lines, or a
// file with no diff driver to name its declarations. Refused rather than recorded,
// because a claim nothing can check reads as a boundary and is none.
const WritePathClaimUngradable DiagnosticCode = "MGS3031"

// WritePathFileShared is a job fork whose write path and another live job's
// name the same single literal file, in any checkout, that has a diff driver.
// Neither job is ordered against the other by parent, child, or depends_on.
// Refused rather than recorded: the file has one owner unless a claim, a
// dependency, or a fold says otherwise, and none of the three costs the fork
// anything a whole-file lease does not already pay.
const WritePathFileShared DiagnosticCode = "MGS3032"

// MCPBuzzFailed is a rejected or failed buzz tool transform. The message
// names the input to fix or the script failure; the CLI remains available
// when the script needs workspace effects.
const MCPBuzzFailed DiagnosticCode = "MGS3033"

// MCPClientFailed is a rejected or failed client tool program. The message
// names the import the tool refuses or the script failure. Workspace work
// goes through magus\; the CLI remains available for the full set of host modules.
const MCPClientFailed DiagnosticCode = "MGS3034"

// ToolUnprobeable is a tool that is installed and runs but cannot say which build
// it is: its version probe fails. A key on a placeholder would replay a result
// across an upgrade of that tool, so the run stops instead. An ABSENT tool is not
// this: nothing that drives it can pass, so a placeholder there keys nothing false.
const ToolUnprobeable DiagnosticCode = "MGS3035"

// WritePathConfigWholeFile is a job write path that names a project's magusfile or
// magus.yaml whole, with no glob and no claim, when its declarations and keys can be
// placed. Every job that touches the workspace's configuration edits that file, so one
// holding it whole blocks all of them for one line; the refusal lists the claims to hold
// instead.
const WritePathConfigWholeFile DiagnosticCode = "MGS3036"

// JobRecordInvalid is a job record field that fails its own shape: an id, parent or
// depends_on that is not a lease id, an unknown state, a timeout that is not a positive
// duration, a negative max_attempts, a relative checkout, or a path outside the workspace.
// So is a blank breaks entry, a field spelled both ways, enter mixed with a declaration, an
// unknown member, or a deviation on a code that cannot be permitted or with no reason.
const JobRecordInvalid DiagnosticCode = "MGS3037"

// JobPostconditionInvalid is a postcondition no evidence could ever grade: a malformed shape, a duplicate
// id, a depends_on naming no postcondition, a dependency cycle, two signatures for one symbol, or
// a symbol the index resolves to more than one declaration.
const JobPostconditionInvalid DiagnosticCode = "MGS3038"

// JobUngraded is a job nothing would grade: it writes and declares no check or postcondition, or
// it declares no write paths and is not read-only.
const JobUngraded DiagnosticCode = "MGS3039"

// JobCheckUnrunnable is a check the worker cannot run to a passing record: its project or
// target is unknown, the guard denies it, a person must run it, or it narrows away the
// tests of the packages it writes.
const JobCheckUnrunnable DiagnosticCode = "MGS3040"

// JobCheckpointUnplaceable is a checkpoint this checkout cannot start the job from: it is
// neither HEAD nor an ancestor of it, or its digest does not match the working state.
const JobCheckpointUnplaceable DiagnosticCode = "MGS3041"

// JobForkLimitExceeded is a fork past the workspace's jobs.max_depth or jobs.max_live.
const JobForkLimitExceeded DiagnosticCode = "MGS3042"

// WritePathTooBroad is a write path that claims more than the workspace's breadth
// thresholds allow: more projects, more files, or a leading `**`. Permissible, because a
// sweep is sometimes the job.
const WritePathTooBroad DiagnosticCode = "MGS3043"

// OutputOutsideWritePaths is a regenerated output, built from sources inside the write
// paths, that the write paths do not cover. Permissible when the root regenerates it.
const OutputOutsideWritePaths DiagnosticCode = "MGS3044"

// GateNotRun is a ci target over the write paths that neither the check nor a postcondition runs.
// Permissible when the root runs it.
const GateNotRun DiagnosticCode = "MGS3045"

// CheckoutConfigHeld is a job whose write paths cover a file the workspace loads (a
// magusfile, magus.yaml or spell source), forked into a checkout another live job is
// working in: a half-saved load file stops `magus run` for every job there.
const CheckoutConfigHeld DiagnosticCode = "MGS3046"

// StoreRecordsNewer is a magus record a newer magus wrote with a requirement or
// schema version this build lacks: a job record, a stored output, or the run
// history. The record is kept on disk unchanged. A job record stays listed and
// graded but is not written. A stored output is not read. A run sizes its
// claims from declarations and records no history.
const StoreRecordsNewer DiagnosticCode = "MGS3047"

// PeerFromAnotherBuild is a magus process that answered from another build: a broker
// that speaks another protocol, or a server, pool parent or MCP server started by another
// magus. The command goes on without what that peer serves, or under `broker: required`
// stops. The old socket protocol (ServerProtocolOutdated) is one cause of it.
const PeerFromAnotherBuild DiagnosticCode = "MGS3048"

// LegacyStorePresent is a store's file from an older magus left beside the file that
// replaced it. Neither is touched: two files would be two accounts of the same records
// while an older magus still writes the old one.
const LegacyStorePresent DiagnosticCode = "MGS3049"

// StoreLineUndecodable is a line in a magus store that is not a record at all: not JSON,
// cut short, or of the wrong shape. The store is not read, and the error names its path
// and line: skipping the line could drop a lease. A record a newer magus wrote decodes and
// is StoreRecordsNewer instead.
const StoreLineUndecodable DiagnosticCode = "MGS3050"

// JobStoreWriterOlder is a job store whose header requires a schema feature this magus
// lacks: nothing is read or written until a magus that implements it runs.
const JobStoreWriterOlder DiagnosticCode = "MGS3051"

// DiskFull is a failure saying the disk is out of space while the filesystem
// it ran on is below the critical floor, or a fork refused for that. Text alone
// cannot tell a fixture printing it from a full disk.
const DiskFull DiagnosticCode = "MGS3052"

// MemoryPressureHigh is a step magus did not start because the kernel says
// memory is in a bad state right now. It exits 75 like MGS3009, but no seat
// clears it: the cause may be nothing magus holds.
const MemoryPressureHigh DiagnosticCode = "MGS3053"

// ShardCrossesProjects is a stage-one plan shard computing one project's
// prerequisite beside a unit of another project that needs it. Stage zero
// computes each such prerequisite, so one left in stage one is a planner bug.
const ShardCrossesProjects DiagnosticCode = "MGS3054"

// ModelTierAboveParent is a spawn or fork at a model tier ranked above its
// parent's, which the workspace's spawn rule refuses. A person forks the
// higher-tier work as a job of its own.
const ModelTierAboveParent DiagnosticCode = "MGS3055"

// ModelTiersIncomparable is a spawn or fork whose tier and its parent's come
// from two model-tier declarations. The spawn rule cannot order them.
const ModelTiersIncomparable DiagnosticCode = "MGS3056"

// UncommittedRepair is a ci run under rw whose repairs changed files in the
// working tree: a declared writer it ran under rw, or a stale output a
// verify pass regenerated. The verdict belongs to the committed bytes. The
// run fails, and the next one refuses, until the person commits the change.
const UncommittedRepair DiagnosticCode = "MGS3057"

// JobStoreRecordForeign is a job store line in an API group or version this magus does
// not read and no migration of its own reaches. Nothing is read or written: the store
// holds rows no command here can act on, and the remedy is to fork the job again or
// start a fresh session.
const JobStoreRecordForeign DiagnosticCode = "MGS3058"

// LeaseHolderQuiet is a path another job holds whose row nobody has touched within
// jobs.stale_after. The path stays out of reach: quiet is not proof the holder left. The
// message names the `job prune --dry-run` line the root or a person checks it with.
const LeaseHolderQuiet DiagnosticCode = "MGS3059"

// BytecodeStoreUnavailable is a process with no sealed bytecode store, or one that
// cannot keep what it compiles. Every magusfile load then compiles from source.
const BytecodeStoreUnavailable DiagnosticCode = "MGS3061"

// SessionNotRecorded is an invocation the session store could not record, so
// `magus session` and every other reader of the store miss it.
const SessionNotRecorded DiagnosticCode = "MGS3062"

// PolicySnapshotUnavailable is a guard judgment that could not use its policy
// snapshot: there is no store, or the snapshot was not read or not written. The
// judgment loads the workspace's policy instead.
const PolicySnapshotUnavailable DiagnosticCode = "MGS3063"

// CapacityNotArbitrated is a run under `broker: best-effort` that no broker answered,
// so its steps start without a seat. Under `broker: required` the same answer is
// [BrokerUnavailable], an error.
const CapacityNotArbitrated DiagnosticCode = "MGS3064"

// AuthoringArgvComputed is an agent's Buzz program starting a command whose argv is
// built at run time, so the guard cannot read what it runs.
const AuthoringArgvComputed DiagnosticCode = "MGS3065"

// AuthoringPathComputed is an fs writer in an agent's Buzz program whose destination is
// built at run time, so the guard cannot place it.
const AuthoringPathComputed DiagnosticCode = "MGS3066"

// AuthoringSpawnUnclassified is a command an agent runs, typed or started from Buzz,
// whose workspace writes the guard cannot classify before it runs.
const AuthoringSpawnUnclassified DiagnosticCode = "MGS3067"

// AuthoringWriteUnspliced is an agent writing a workspace file outside splice, where no
// lease grades the planned contents.
const AuthoringWriteUnspliced DiagnosticCode = "MGS3068"

// AuthoringPathUnexpanded is a write whose destination names a shell variable, such as
// $TMPDIR, that only the shell expands, so the guard cannot place it.
const AuthoringPathUnexpanded DiagnosticCode = "MGS3069"

// SuppliedEnvFailed is a command a spell declares for a variable's value that failed or
// printed nothing. The op does not run: an unset or inherited value is what the
// declaration exists to rule out.
const SuppliedEnvFailed DiagnosticCode = "MGS3073"

// BinaryUnvouched is a pin refused because no permitted caller recorded the checkout's
// ./magus for its tree's inputs, or recorded other bytes for them.
const BinaryUnvouched DiagnosticCode = "MGS3074"

const RaceDetected DiagnosticCode = "MGS4001"
const OutputOverlapDetected DiagnosticCode = "MGS4002"
const NondeterministicOutput DiagnosticCode = "MGS4003"
const MissingDependencyDetected DiagnosticCode = "MGS4004"
const EnvironmentalDrift DiagnosticCode = "MGS4005"
const StaleGeneratedOutput DiagnosticCode = "MGS4006"

// UndeclaredSourceModified is a target that rewrote a file it declared as a SOURCE
// and did not declare as an update. The key that identified the result no longer
// describes the inputs that produced it, so the entry is unreproducible by
// construction.
//
// Deliberately charm-agnostic. Keying on the charm was considered and rejected: a
// charm patches args, so it cannot say whether the tool writes, and a rule keyed on
// whether the caller TYPED the charm exempts a mutating custom charm merely because
// someone spelled it out. ctx.writesFiles(..., editsExistingSource: true) is the declaration that answers
// this, which is why a formatter names its edits rather than earning an exemption.
const UndeclaredSourceModified DiagnosticCode = "MGS4007"

// UnorderedSameStepWrite is one target reading, inside a single step, what another
// target of that same step writes, with no ctx.needs path between them. Both sides
// are explicit declarations, so the overlap is the magusfile's own claim rather than
// an over-approximated baseline.
//
// Refused at PLAN time, before any goroutine launches, because both failures it
// produces are worse than a refusal: the reader may run first and read stale bytes,
// or it may wait for the writer while holding the seat the writer needs, wedging the
// run until the stall watchdog (MGS3012) kills it.
//
// The same-step case is the one magus must not schedule around. Across steps the
// engine derives writer-before-reader ordering itself; within one step the sequencing
// is the composing body's own, and only ctx.needs can express it.
const UnorderedSameStepWrite DiagnosticCode = "MGS4008"

// SelfInvalidatingKey is a target whose key reads a file its own run generates after the
// key is taken, so every run succeeds and none is cached. A moved input no target
// declares as an output is a concurrent writer instead, and stays an uncoded notice.
const SelfInvalidatingKey DiagnosticCode = "MGS4010"

// UndeclaredOutputWritten is a target that wrote a file in its project that no
// target declares. Without it, a target declaring no outputs is either a check
// or a generator that forgot to say so, and only the run can tell which.
const UndeclaredOutputWritten DiagnosticCode = "MGS4011"
const NearDuplicateServices DiagnosticCode = "MGS5001"
const ServiceOpDetached DiagnosticCode = "MGS5002"
const CommandOpNeverExits DiagnosticCode = "MGS5003"
const CharmPatchInvalid DiagnosticCode = "MGS6001"

// CharmRenamed is a run activating a charm under a name magus has retired, with no
// selected target declaring that name for itself. The old name matches nothing, so
// without this the run would go ahead without the grant it asked for.
const CharmRenamed DiagnosticCode = "MGS6002"
const UnresolvableBuzzImport DiagnosticCode = "MGS7001"
const DanglingDocReference DiagnosticCode = "MGS7002"

// SymbolIndexNotCurrent is a review whose symbol index could not be brought up to date
// for the projects the change touched, so the conformance checks did not run: the
// indexer is missing or failed, or the cache recorded nothing to vouch for the result.
const SymbolIndexNotCurrent DiagnosticCode = "MGS7003"

// UnknownMarkerFamily is a `magus:<family>` token whose family is not a MarkerFamily.
// The graph build fails naming the file, the line and the known families.
const UnknownMarkerFamily DiagnosticCode = "MGS7004"

// DirNotInGraph is magus\graph().dir asked for a path with no dir node.
// A typo and a directory outside every project land here, never an empty Dir.
const DirNotInGraph DiagnosticCode = "MGS7005"

// LayerNotDeclared is a layer name no magus.project "layers" key declares.
// It is asked for through magus\graph().layer or a DirsOptions filter.
const LayerNotDeclared DiagnosticCode = "MGS7006"

// KindNotInGraph is a query filtering on a node kind that is neither built in nor held by
// the loaded graph.
const KindNotInGraph DiagnosticCode = "MGS7007"

// AttrValueCut is a graph node or edge attribute value past the 64 KiB cap, cut to it. A
// value that encodes a list or JSON is then a fragment that a reader must not parse.
const AttrValueCut DiagnosticCode = "MGS7008"
const OutputRefMissing DiagnosticCode = "MGS8001"
const OutputRefAmbiguous DiagnosticCode = "MGS8002"
const OutputRefMalformed DiagnosticCode = "MGS8003"
const OutputRefForeignMachine DiagnosticCode = "MGS8004"

// OutputReplayedFromAnotherCheckout is a cache hit that replayed a log another checkout
// recorded: a notice, or an error when the log names paths outside this checkout.
const OutputReplayedFromAnotherCheckout DiagnosticCode = "MGS8005"
const BearerRejected DiagnosticCode = "MGS9001"
const InsecureTokenPermissions DiagnosticCode = "MGS9002"
const TokenStoreTooNew DiagnosticCode = "MGS9003"
const NoAuthToken DiagnosticCode = "MGS9004"
const TokenNameExists DiagnosticCode = "MGS9005"
const TokenNotFound DiagnosticCode = "MGS9006"

// HostNotAllowed is a request whose Host or Origin names a host the server does not
// serve: the DNS-rebinding guard, answered 403.
const HostNotAllowed DiagnosticCode = "MGS9007"

// LoopbackPeerRequired is a request to a local-only route from a peer that is not on
// this machine's loopback interface, answered 403.
const LoopbackPeerRequired DiagnosticCode = "MGS9008"

// ShareBoundToAnotherDevice is a valid share token replayed from a device other than
// the one that first used it, answered 403.
const ShareBoundToAnotherDevice DiagnosticCode = "MGS9009"

// ConsoleFileWithheld is a console path outside the tokenless app shell, answered 404.
const ConsoleFileWithheld DiagnosticCode = "MGS9010"

// BearerMissing is a request to a guarded route that carried no bearer token at all,
// answered 401. A token that was sent and refused is BearerRejected instead: the two
// need different fixes (attach one, or mint a new one).
const BearerMissing DiagnosticCode = "MGS9011"

// MethodNotAllowed is a server route asked with a method it does not serve, answered 405.
const MethodNotAllowed DiagnosticCode = "MGS9012"

// ConsoleNotBuilt is a share started while the server found no built console to serve.
const ConsoleNotBuilt DiagnosticCode = "MGS9013"

// ShareUnavailable is a share whose LAN listener could not start: no private-range
// interface is up, or the listener could not bind.
const ShareUnavailable DiagnosticCode = "MGS9014"

// GrantInsufficient is a valid credential presented to a route that needs more than its
// grant holds, answered 403. The body names the need.
const GrantInsufficient DiagnosticCode = "MGS9015"

// OperatorTokenFormat is an operator token file that does not hold an mgo_ token: it
// predates the class prefix, or was edited by hand.
const OperatorTokenFormat DiagnosticCode = "MGS9016"

// TokenStoreTooOld is a stored token written before grants existed, which this magus
// refuses rather than guess a grant for.
const TokenStoreTooOld DiagnosticCode = "MGS9017"

// TokenLifetimeOutOfRange is a stored token or a share link asked to live outside its
// bound, never included: refused rather than shortened.
const TokenLifetimeOutOfRange DiagnosticCode = "MGS9018"

// TokenRecordInvalid is a file in the token store that no mint could have written: a
// grant a stored token may not hold, an expiry past the bound, a name that is not its
// filename, a malformed hash. It is skipped, and the rest of the store still loads.
const TokenRecordInvalid DiagnosticCode = "MGS9019"

// ShareRequestMalformed is a share request whose body is not the JSON it takes.
const ShareRequestMalformed DiagnosticCode = "MGS9020"

// TokenRequestInvalid is a mint or revoke that asks for something no token can be: an
// invalid or empty grant, or a name that is not a valid name or looks like an id.
const TokenRequestInvalid DiagnosticCode = "MGS9021"

// SocketPeerNotOwner is a connection to the server's MCP unix socket from a process whose
// uid is not the server's, or whose uid the kernel did not report, answered 403.
const SocketPeerNotOwner DiagnosticCode = "MGS9022"

// RequestInvalid is a request to an /api/ route that the route cannot act on: a body that
// does not parse, a missing or malformed parameter, a name it does not know, a file it
// will not serve. Answered 400, or 413 and 422 where those name the refusal better.
const RequestInvalid DiagnosticCode = "MGS9023"

// ResourceNotFound is a request naming a thing the server holds no record of: an
// attention request, a figure, a path outside the reviewed patch. Answered 404.
const ResourceNotFound DiagnosticCode = "MGS9024"

// StateConflict is a well-formed request that contradicts the state it addresses: a
// request already closed, a snapshot gone stale, a session not yet attached. Re-reading
// the state is the fix, not retrying. Answered 409.
const StateConflict DiagnosticCode = "MGS9025"

// WorkspaceNotWired is a route that needs a workspace, served by a process started
// without one. It never resolves by waiting; WorkspaceStillLoading is the transient one.
// Answered 503.
const WorkspaceNotWired DiagnosticCode = "MGS9026"

// InternalFailure is the server failing to read its own state or build an answer. The
// body names what failed and never the cause; the server log carries that. Answered 500.
const InternalFailure DiagnosticCode = "MGS9027"

// StreamingUnsupported is an event stream asked of a response writer that cannot flush,
// such as one wrapped by middleware that buffers. Answered 500.
const StreamingUnsupported DiagnosticCode = "MGS9028"

// ReviewHostFailed is a publish or reply the code-review host refused or could not
// receive, so nothing reached the reviewer. Answered 502.
const ReviewHostFailed DiagnosticCode = "MGS9029"

// AuthFailuresThrottled is a caller of a guarded route that has spent its allowance of
// failed authentications, answered 429 with Retry-After. Only refusals are counted; a
// request whose token verifies is admitted regardless.
const AuthFailuresThrottled DiagnosticCode = "MGS9030"

// VCSCapabilityMissing fires when the configured version-control backend does not implement
// a lookup a feature needs, so the answer is reported as unavailable rather than as empty.
//
// It heads the CAPABILITY family: a magus feature exists, and the backend or provider wired
// here has not implemented the piece it needs. These are not errors in the ordinary sense and
// mostly do not fail a command: the reader did nothing wrong, and the feature still works
// without the missing piece. They exist because the alternative is silence, and silence is
// indistinguishable from the good news. "No other branch touches these files" and "this
// backend cannot tell you about other branches" lead a reader to opposite decisions, and only
// one of them is reassurance.
//
// A subset is legitimate by design (the review contract says so outright, and a VCS backend
// answers what its host can answer), so a gap is a fact to report, never a spell to fix.
const VCSCapabilityMissing DiagnosticCode = "MGS1101"

// ReviewOpMissing fires when the wired review spell does not export one of the four reserved
// ops. On a READ that is a silence worth naming; on a WRITE it is an error, because a
// tolerated no-op would mark every draft published and lose the remarks permanently.
const ReviewOpMissing DiagnosticCode = "MGS1102"

// ReviewAuthorshipUnknown fires when a provider names neither the review's author nor the
// credential holder, so magus cannot tell a self-review from a colleague's and will not
// approve on the reader's behalf. Not knowing is not permission.
const ReviewAuthorshipUnknown DiagnosticCode = "MGS1103"

// EngineNotLinked fires when a program evaluates a magusfile without linking the Buzz engine.
// Loading the workspace anyway would read as one with no custom targets, so the load fails and
// names the package that links the engine.
const EngineNotLinked DiagnosticCode = "MGS1104"

// MGS3015 is retired and deliberately absent above; docs/decisions/0001 says why. The
// number is not reused: a retired code that comes back means two different things in one
// search of a log archive. MGS5004 is retired the same way: it refused --detach with no
// server to hand the run to, and --detach no longer hands a run to anything. MGS3020 and
// MGS3021 are retired with --preflight, whose failed pass and out-of-closure target they
// reported: a pipe of magus stages gates what runs after a check.

// allDiagnosticCodes lists every registered code in ascending MGS order, one per line.
// A new code's const above needs a line here; it is the enumeration source for tooling
// (the knowledge graph turns each into a diagnostic node) since Go consts are not
// reflectable. TestAllDiagnosticCodesEnumerated fails on a const left off it.
var allDiagnosticCodes = []DiagnosticCode{
	NoCITarget,
	SpellShadowed,
	BespokePhaseFragmentName,
	UnreachedFootprintDecl,
	RedundantFootprintGlob,
	UnknownTarget,
	TargetDependencyCycle,
	TargetMissingContext,
	TargetNeverReplays,
	AffectedSetUncomputable,
	CrossOutputOwnerUnknown,
	CrossOutputCycle,
	CrossOutputGlobEscapes,
	CrossOutputNotProduced,
	CrossDepOwnerUnknown,
	GoModReplaceDrift,
	MagusfileIsNotASpell,
	DeadOutputGlob,
	SelfStalingOutput,
	OutputOwnedByTwoTargets,
	WorkspaceNeedsNewerMagus,
	MagusfileOnlyMember,
	ProviderPathRejected,
	ProviderProjectShadowed,
	MagusfileAPIRemoved,
	CacheableSecretRead,
	SecretGrantInvalid,
	UndeclaredSeedingFile,
	UnmatchableSourceGlob,
	MemoryDeclarationDrift,
	OutputIsAnotherProjectsSource,
	TimeoutDeclarationDrift,
	CacheableExternalOp,
	SourceIsAlsoOutput,
	WriteWithoutRWCharm,
	FootprintDropsOpGlobs,
	ObservationKeyedAsVersion,
	RemovedOption,
	MagusNotImported,
	UnknownConfigKey,
	RemoteSpellUndeclared,
	RemoteSpellDigestMismatch,
	RemoteSpellLockStale,
	SpellOverrideInvalid,
	GuardRuleMisdeclared,
	MisconfiguredEnvVar,
	SpellImportEscapesWorkspace,
	LayerDeclarationInvalid,
	ManifestScriptDelegation,
	CarryApprovalsInvalid,
	SpellContractViolated,
	ModelTierDeclarationUnusable,
	FootprintDeclaredBothWays,
	WorkspaceMissing,
	WorkspacesCommitted,
	WorkspaceEntryShape,
	WorkspacesTracked,
	WorkspacesNotALink,
	WorkspaceNotConnected,
	SourceGlobInAnotherProject,
	DependsOnRoot,
	CrossNeedsUndeclared,
	EditPlanRefused,
	EmitBadHeader,
	EmitBadBraces,
	EmitBadInterpolation,
	EmitBadBytes,
	EmitMissingValue,
	EmitUnusedValue,
	EmitNullValue,
	EmitNoEncoding,
	EmitUnknownEncoding,
	EmitWrongKind,
	EmitRefusedValue,
	EmitConversion,
	EmitBlockShape,
	EmitBadShape,
	EmitDuplicatePath,
	EmitNoFinalNewline,
	SlotClaimInvalid,
	SlotPolicyImportsHostModule,
	EditDirNotEmpty,
	EditPathMissing,
	SlotsDeclarationDrift,
	GeneratedOutsideGen,
	PathReadDenied,
	PathWriteDenied,
	EnvStripped,
	AllowlistUnresolved,
	SandboxUnsupported,
	PathShimSuspected,
	ExecDenied,
	ProcSocketWithheld,
	SandboxWeakened,
	SecretTooShortToMask,
	SandboxRequired,
	EnvReadWithheld,
	ToolCacheUnscoped,
	DescendantBoundaryCrossed,
	VCSUnavailable,
	ToolNotOnPath,
	ToolNotReady,
	ToolTooOld,
	ToolTooNew,
	ProjectLockHeldByAncestor,
	NoWorkspaceRoot,
	MachineBudgetExhausted,
	RedundantGateDeferred,
	TargetCeilingExceeded,
	InvocationStalled,
	BuildSlotsDeadlocked,
	GateSuperseded,
	WorkspaceLoadFailed,
	WorkspaceStillLoading,
	WritePathIsDirectory,
	QueueCredentialMismatch,
	BrokerUnavailable,
	PipeCycle,
	HookHostUnnamed,
	ServerProtocolOutdated,
	QueueHookNotACommand,
	QueueRunUntrusted,
	QueuePlanUnverified,
	SavedPlanRefused,
	PipeUpstreamFailed,
	WritePathClaimUngradable,
	WritePathFileShared,
	MCPBuzzFailed,
	MCPClientFailed,
	ToolUnprobeable,
	WritePathConfigWholeFile,
	JobRecordInvalid,
	JobPostconditionInvalid,
	JobUngraded,
	JobCheckUnrunnable,
	JobCheckpointUnplaceable,
	JobForkLimitExceeded,
	WritePathTooBroad,
	OutputOutsideWritePaths,
	GateNotRun,
	CheckoutConfigHeld,
	StoreRecordsNewer,
	PeerFromAnotherBuild,
	LegacyStorePresent,
	StoreLineUndecodable,
	JobStoreWriterOlder,
	DiskFull,
	MemoryPressureHigh,
	ShardCrossesProjects,
	ModelTierAboveParent,
	ModelTiersIncomparable,
	UncommittedRepair,
	JobStoreRecordForeign,
	LeaseHolderQuiet,
	BytecodeStoreUnavailable,
	SessionNotRecorded,
	PolicySnapshotUnavailable,
	CapacityNotArbitrated,
	AuthoringArgvComputed,
	AuthoringPathComputed,
	AuthoringSpawnUnclassified,
	AuthoringWriteUnspliced,
	AuthoringPathUnexpanded,
	SuppliedEnvFailed,
	BinaryUnvouched,
	RaceDetected,
	OutputOverlapDetected,
	NondeterministicOutput,
	MissingDependencyDetected,
	EnvironmentalDrift,
	StaleGeneratedOutput,
	UndeclaredSourceModified,
	UnorderedSameStepWrite,
	SelfInvalidatingKey,
	UndeclaredOutputWritten,
	NearDuplicateServices,
	ServiceOpDetached,
	CommandOpNeverExits,
	CharmPatchInvalid,
	CharmRenamed,
	UnresolvableBuzzImport,
	DanglingDocReference,
	SymbolIndexNotCurrent,
	UnknownMarkerFamily,
	DirNotInGraph,
	LayerNotDeclared,
	KindNotInGraph,
	AttrValueCut,
	OutputRefMissing,
	OutputRefAmbiguous,
	OutputRefMalformed,
	OutputRefForeignMachine,
	OutputReplayedFromAnotherCheckout,
	BearerRejected,
	InsecureTokenPermissions,
	TokenStoreTooNew,
	NoAuthToken,
	TokenNameExists,
	TokenNotFound,
	HostNotAllowed,
	LoopbackPeerRequired,
	ShareBoundToAnotherDevice,
	ConsoleFileWithheld,
	BearerMissing,
	MethodNotAllowed,
	ConsoleNotBuilt,
	ShareUnavailable,
	GrantInsufficient,
	OperatorTokenFormat,
	TokenStoreTooOld,
	TokenLifetimeOutOfRange,
	TokenRecordInvalid,
	ShareRequestMalformed,
	TokenRequestInvalid,
	SocketPeerNotOwner,
	RequestInvalid,
	ResourceNotFound,
	StateConflict,
	WorkspaceNotWired,
	InternalFailure,
	StreamingUnsupported,
	ReviewHostFailed,
	AuthFailuresThrottled,
	VCSCapabilityMissing,
	ReviewOpMissing,
	ReviewAuthorshipUnknown,
	EngineNotLinked,
}

// retryTable is where a code declares itself not retryable, once, with what must change
// first; ClassifyRetry reads it and no call site wraps. A code left out is retryable:
// MGS3009 and MGS3017 clear on their own (exit 75, RetryInfo).
var retryTable = map[DiagnosticCode]job.RetryChange{
	TargetDependencyCycle:    job.RetryAfterConfig,
	WorkspaceNeedsNewerMagus: job.RetryAfterUpgrade,
	UnknownConfigKey:         job.RetryAfterConfig,
	MisconfiguredEnvVar:      job.RetryAfterConfig,
	PathWriteDenied:          job.RetryAfterWidening,
	ToolTooOld:               job.RetryAfterUpgrade,
	ToolTooNew:               job.RetryAfterUpgrade,
	BuildSlotsDeadlocked:     job.RetryAfterConfig,
	WritePathIsDirectory:     job.RetryAfterWidening,
	PipeCycle:                job.RetryAfterConfig,
	JobRecordInvalid:         job.RetryAfterConfig,
	JobPostconditionInvalid:  job.RetryAfterConfig,
	JobUngraded:              job.RetryAfterConfig,
	JobCheckUnrunnable:       job.RetryAfterConfig,
	JobCheckpointUnplaceable: job.RetryAfterConfig,
	WritePathTooBroad:        job.RetryAfterConfig,
	OutputOutsideWritePaths:  job.RetryAfterConfig,
	GateNotRun:               job.RetryAfterConfig,
	CheckoutConfigHeld:       job.RetryAfterConfig,
	StoreRecordsNewer:        job.RetryAfterUpgrade,
	JobStoreWriterOlder:      job.RetryAfterUpgrade,
	JobStoreRecordForeign:    job.RetryAfterPerson,
	BearerRejected:           job.RetryAfterPerson,
	NoAuthToken:              job.RetryAfterPerson,
}

// DegradedCause is a capability a run normally has and can lose while its results stay
// correct. Each is a warning, never an error. The pull request advice lists every cause a
// stage met, so a new cause is one row in degradedCauses with its code and page.
type DegradedCause struct {
	Code DiagnosticCode
	// Lost names the capability the run went without, as the advice section lists it.
	Lost string
	// Fix is the step that gives the run the capability back.
	Fix string
}

var degradedCauses = []DegradedCause{
	{
		Code: BytecodeStoreUnavailable,
		Lost: "no sealed bytecode store: every magusfile load compiled from source",
		Fix:  "give magus a writable user cache and state directory (XDG_CACHE_HOME, XDG_STATE_HOME); the warning's error names the one missing",
	},
	{
		Code: SessionNotRecorded,
		Lost: "no session record: `magus session` does not list the run",
		Fix:  "make the session store under the state directory (XDG_STATE_HOME) writable, with space",
	},
	{
		Code: PolicySnapshotUnavailable,
		Lost: "no guard policy snapshot: every guard judgment loaded the policy",
		Fix:  "give the guard a writable user cache and state directory (XDG_CACHE_HOME, XDG_STATE_HOME); the warning's error names what is missing",
	},
	{
		Code: CapacityNotArbitrated,
		Lost: "no broker: host capacity was not arbitrated",
		Fix:  "run `magus server broker status` to see why none answered, or set `broker: off` where a host runs without one",
	},
}

// DegradedCauses returns every degraded cause in ascending code order. The slice is a
// copy.
func DegradedCauses() []DegradedCause { return slices.Clone(degradedCauses) }

func lookupDegradedCause(c DiagnosticCode) (DegradedCause, bool) {
	i := slices.IndexFunc(degradedCauses, func(d DegradedCause) bool { return d.Code == c })
	if i < 0 {
		return DegradedCause{}, false
	}
	return degradedCauses[i], true
}

// DegradedFix is the fix line of the degraded cause c names. A code that names none gets
// a line saying so.
func DegradedFix(c DiagnosticCode) string {
	if cause, ok := lookupDegradedCause(c); ok {
		return cause.Fix
	}
	return fmt.Sprintf("%s names no degraded cause, so there is no fix line", c)
}

// DegradedWarning is the line a site warns with when it loses c's capability: msg, the
// cause's fix line and its docs page.
func DegradedWarning(c DiagnosticCode, msg string) string {
	return mgs.Format(c, fmt.Sprintf("%s; %s", msg, DegradedFix(c)))
}

// DegradedRecordAPIVersion stamps every line of a degraded record.
const DegradedRecordAPIVersion APIVersion = "magus.degraded/v1alpha1"

// DegradedRecord is one line of a run's degraded record. A line with no Code is the
// run's own: it says the run recorded, whether or not it met a cause. Lost and Fix travel
// on the line, so a reader shows a cause this build does not know.
type DegradedRecord struct {
	Run     string         `json:"run"`
	At      time.Time      `json:"at"`
	Code    DiagnosticCode `json:"code,omitempty"`
	Lost    string         `json:"lost,omitempty"`
	Fix     string         `json:"fix,omitempty"`
	Message string         `json:"message,omitempty"`
	URL     string         `json:"url,omitempty"`
}

type degradedRecordWire struct {
	APIVersion APIVersion     `json:"api_version"`
	Run        string         `json:"run"`
	At         time.Time      `json:"at"`
	Code       DiagnosticCode `json:"code,omitempty"`
	Lost       string         `json:"lost,omitempty"`
	Fix        string         `json:"fix,omitempty"`
	Message    string         `json:"message,omitempty"`
	URL        string         `json:"url,omitempty"`
}

// MarshalJSON writes r as one degraded record line.
func (r DegradedRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(degradedRecordWire{
		APIVersion: DegradedRecordAPIVersion, Run: r.Run, At: r.At, Code: r.Code,
		Lost: r.Lost, Fix: r.Fix, Message: r.Message, URL: r.URL,
	})
}

// UnmarshalJSON reads one degraded record line, refusing another api_version.
func (r *DegradedRecord) UnmarshalJSON(b []byte) error {
	var w degradedRecordWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.APIVersion != DegradedRecordAPIVersion {
		return fmt.Errorf("degraded record line is %q, not %s", w.APIVersion, DegradedRecordAPIVersion)
	}
	*r = DegradedRecord{Run: w.Run, At: w.At, Code: w.Code, Lost: w.Lost, Fix: w.Fix, Message: w.Message, URL: w.URL}
	return nil
}

// degradedMet is the degraded causes met in one scope, each with its first message.
type degradedMet struct {
	mu  sync.Mutex
	met map[DiagnosticCode]DegradedRecord
}

func (d *degradedMet) note(rec DegradedRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, seen := d.met[rec.Code]; !seen {
		d.met[rec.Code] = rec
	}
}

func (d *degradedMet) records() []DegradedRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Values(d.met))
}

// processDegraded holds what a process met outside any run, such as a workspace load
// that found no bytecode store. Every run in the process reports it, since the process
// still goes without.
var processDegraded = &degradedMet{met: map[DiagnosticCode]DegradedRecord{}}

type degradedRunKey struct{}

// DegradedRun is what one run met, for the run to write into its degraded record.
type DegradedRun struct{ own *degradedMet }

// WithDegradedRun returns ctx carrying a fresh [DegradedRun], so a cause noted under ctx
// is the run's own and not every later run's.
func WithDegradedRun(ctx context.Context) (context.Context, *DegradedRun) {
	run := &DegradedRun{own: &degradedMet{met: map[DiagnosticCode]DegradedRecord{}}}
	return context.WithValue(ctx, degradedRunKey{}, run), run
}

// DegradedMet returns the causes noted under ctx's run and the causes the process met
// outside any run, one per code in code order. With no run on ctx it is the process's.
func DegradedMet(ctx context.Context) []DegradedRecord {
	byCode := map[DiagnosticCode]DegradedRecord{}
	for _, rec := range processDegraded.records() {
		byCode[rec.Code] = rec
	}
	if run, _ := ctx.Value(degradedRunKey{}).(*DegradedRun); run != nil {
		for _, rec := range run.own.records() {
			if _, seen := byCode[rec.Code]; !seen {
				byCode[rec.Code] = rec
			}
		}
	}
	out := slices.Collect(maps.Values(byCode))
	slices.SortFunc(out, func(a, b DegradedRecord) int { return strings.Compare(string(a.Code), string(b.Code)) })
	return out
}

// NoteDegraded is the one call a site makes when it loses code's capability. It warns on
// log with [DegradedWarning] and emits the diagnostic to ctx's sink. It then notes the
// cause once per code, under ctx's run or else the process. The warning repeats per call,
// so a site that warns once keeps its own guard.
func NoteDegraded(ctx context.Context, log *slog.Logger, code DiagnosticCode, msg string, attrs ...any) {
	log.WarnContext(ctx, DegradedWarning(code, msg), attrs...)
	EmitDiagnostic(ctx, DiagnosticEvent{Code: code, Message: msg, URL: mgs.URL(code)})
	cause, ok := lookupDegradedCause(code)
	rec := DegradedRecord{Code: code, Message: msg, URL: mgs.URL(code), Lost: cause.Lost, Fix: DegradedFix(code)}
	if !ok {
		rec.Lost = string(code)
	}
	if run, _ := ctx.Value(degradedRunKey{}).(*DegradedRun); run != nil {
		run.own.note(rec)
		return
	}
	processDegraded.note(rec)
}

// AllDiagnosticCodes returns every registered diagnostic code in ascending MGS
// order. The returned slice is a copy; callers may mutate it freely.
func AllDiagnosticCodes() []DiagnosticCode {
	out := make([]DiagnosticCode, len(allDiagnosticCodes))
	copy(out, allDiagnosticCodes)
	return out
}

// DiagnosticErrorf builds a DiagnosticError with an MGS code and formatted message, capturing the code's
// docs URL for rendering.
func DiagnosticErrorf(c DiagnosticCode, format string, args ...any) *DiagnosticError {
	return mgs.Errorf(c, format, args...)
}

// RepairedFile is one file a ci repair left in the working tree: its path
// relative to the checkout root, and the hex SHA-256 of the bytes it held.
type RepairedFile struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
}

// UncommittedRepairError is a ci run whose repairs changed files that are
// not committed. Writers are the targets that wrote them. Files hold each
// path with its digest, so a record reads them without parsing a message.
// It unwraps to its [UncommittedRepair] diagnostic.
type UncommittedRepairError struct {
	Writers    []TargetRef
	Files      []RepairedFile
	Diagnostic *DiagnosticError
}

func (e *UncommittedRepairError) Error() string { return e.Diagnostic.Error() }
func (e *UncommittedRepairError) Unwrap() error { return e.Diagnostic }

// FormatDiagnostic formats a diagnostic message with code and doc URL for slog logging.
func FormatDiagnostic(c DiagnosticCode, msg string) string {
	return mgs.Format(c, msg)
}

// WrapDiagnostic builds a DiagnosticError that carries an MGS code AND wraps cause, so errors.Is(err,
// cause) keeps matching while the error gains a lookupable code. Use it when a sentinel already drives
// control flow (e.g. ErrUnknownTarget) and must keep matching.
func WrapDiagnostic(c DiagnosticCode, cause error, format string, args ...any) *DiagnosticError {
	return mgs.Wrapf(c, cause, format, args...)
}

// InlineDiagnostic renders err for splicing into another message: each MGS code in its chain
// reads "msg (MGS####)" with no see: line, so the message it joins keeps the only link.
func InlineDiagnostic(err error) string {
	return diagnostics.Inline(err)
}

// DiagnosticRationale returns the reasoning set by WithWhy on the outermost MGS error in
// err's chain that has one, or "" when none does. It is never part of err's text.
func DiagnosticRationale(err error) string {
	return diagnostics.Rationale(err)
}

// WithDiagnosticSink returns ctx carrying s, so a deep emission site can reach the
// sink without threading it through every signature.
func WithDiagnosticSink(ctx context.Context, s DiagnosticSink) context.Context {
	return diagnostics.WithSink(ctx, s)
}

// ErrorDiagnosticEvent is the event err's outermost coded error fires from unit, its docs page
// included, and false when err carries no code.
func ErrorDiagnosticEvent(err error, unit string) (DiagnosticEvent, bool) {
	return diagnostics.ErrorEvent(err, unit)
}

// EmitDiagnostic records ev to the sink in ctx, or is a no-op when none is
// installed (the common CLI path).
func EmitDiagnostic(ctx context.Context, ev DiagnosticEvent) {
	diagnostics.Emit(ctx, ev)
}

// Diagnostic is the shape a coded failure takes when it crosses into Buzz: the fields
// diagnostics.Error.BuzzError already produces, declared as a type rather than left as an
// undeclared map convention.
//
// It exists because `catch` hands back an untyped value (Buzz has no union types, and a
// throw can carry a str, an int, or this), so the caller narrows it at the boundary the
// way errors.As does in Go:
//
//	catch (e) {
//	    final d: Diagnostic = e;
//	    if (d.code == "MGS2001") { ... }
//	}
//
// Url is omitted when the domain captured none, so a caller testing it is asking "did this
// code come with docs", not reading an empty string that might mean either.
type Diagnostic struct {
	Code    string `json:"code" yaml:"code"`
	Message string `json:"message" yaml:"message"`
	// The buzz tag pins the Buzz name explicitly. LowerFirstWord would derive `url` from
	// URL anyway, but the tag is what a reader and a rename both see: the mirror name is
	// part of this type's contract, not a side effect of a casing rule.
	URL string `json:"url,omitempty" yaml:"url,omitempty" buzz:"url"`
	// Why is the diagnostic's rationale ([DiagnosticRationale]), for a JSON or YAML reader
	// that chooses what to show. Not mirrored into Buzz: a caught error's map carries no
	// why, and this type mirrors that map.
	Why string `json:"why,omitempty" yaml:"why,omitempty" buzz:"-"`
	// Hint is the action that clears the diagnostic ([diagnostics.Error.Hint]),
	// omitted when the error named none.
	Hint string `json:"hint,omitempty" yaml:"hint,omitempty" buzz:"hint"`
}

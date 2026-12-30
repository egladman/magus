package types

import (
	"slices"

	"github.com/egladman/magus/libs/reagent/enum"
)

// The case lists of this package's closed string types, excluding each zero value.
// buzzgen derives the Buzz mirror's cases from the constants, and
// TestBoundaryEnumsMatchTheirSets holds each set equal to them.

var diagnosticOrigins = enum.Set[DiagnosticOrigin]{"builtin", "workspace"}

func (v DiagnosticOrigin) Values() []string { return diagnosticOrigins.Strings() }
func (v DiagnosticOrigin) Valid() bool      { return diagnosticOrigins.Valid(v) }
func (v DiagnosticOrigin) String() string   { return enum.String(v) }

var signAlgorithms = enum.Set[SignAlgorithm]{"ed25519"}

func (v SignAlgorithm) Values() []string { return signAlgorithms.Strings() }
func (v SignAlgorithm) Valid() bool      { return signAlgorithms.Valid(v) }
func (v SignAlgorithm) String() string   { return enum.String(v) }

var termStyles = enum.Set[TermStyle]{"1", "2", "31", "32", "33", "2;32", "2;37", "1;32"}

func (v TermStyle) Values() []string { return termStyles.Strings() }
func (v TermStyle) Valid() bool      { return termStyles.Valid(v) }
func (v TermStyle) String() string   { return enum.String(v) }

var timeLayouts = enum.Set[TimeLayout]{
	"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05.999999999Z07:00", "2006-01-02",
	"15:04:05", "2006-01-02 15:04:05", "Mon, 02 Jan 2006 15:04:05 MST", "3:04PM",
}

func (v TimeLayout) Values() []string { return timeLayouts.Strings() }
func (v TimeLayout) Valid() bool      { return timeLayouts.Valid(v) }
func (v TimeLayout) String() string   { return enum.String(v) }

var logLevels = enum.Set[LogLevel]{"trace", "debug", "info", "warn", "error"}

func (v LogLevel) Values() []string { return logLevels.Strings() }
func (v LogLevel) Valid() bool      { return logLevels.Valid(v) }
func (v LogLevel) String() string   { return enum.String(v) }

var platformStyles = enum.Set[PlatformStyle]{"go", "uname"}

func (v PlatformStyle) Values() []string { return platformStyles.Strings() }
func (v PlatformStyle) Valid() bool      { return platformStyles.Valid(v) }
func (v PlatformStyle) String() string   { return enum.String(v) }

var eventOutcomes = enum.Set[EventOutcome]{"waiting", "permission", "failed", "finished", "diagnostic", "update", "other"}

func (v EventOutcome) Values() []string { return eventOutcomes.Strings() }
func (v EventOutcome) Valid() bool      { return eventOutcomes.Valid(v) }
func (v EventOutcome) String() string   { return enum.String(v) }

var eventSeverities = enum.Set[EventSeverity]{"info", "notice", "warning", "critical"}

func (v EventSeverity) Values() []string { return eventSeverities.Strings() }
func (v EventSeverity) Valid() bool      { return eventSeverities.Valid(v) }
func (v EventSeverity) String() string   { return enum.String(v) }

var patternTypes = enum.Set[PatternType]{"glob", "regex", "literal"}

func (v PatternType) Values() []string { return patternTypes.Strings() }
func (v PatternType) Valid() bool      { return patternTypes.Valid(v) }
func (v PatternType) String() string   { return enum.String(v) }

var symbolIndexFreshnesses = enum.Set[SymbolIndexFreshness]{"up-to-date", "out-of-date", "not-indexed", "unvouched"}

func (v SymbolIndexFreshness) Values() []string { return symbolIndexFreshnesses.Strings() }
func (v SymbolIndexFreshness) Valid() bool      { return symbolIndexFreshnesses.Valid(v) }
func (v SymbolIndexFreshness) String() string   { return enum.String(v) }

var vcsSources = enum.Set[VCSSource]{"explicit", "auto", "default", "disabled"}

func (v VCSSource) Values() []string { return vcsSources.Strings() }
func (v VCSSource) Valid() bool      { return vcsSources.Valid(v) }
func (v VCSSource) String() string   { return enum.String(v) }

var conflictKinds = enum.Set[ConflictKind]{"content", "deleted", "both-deleted"}

func (v ConflictKind) Values() []string { return conflictKinds.Strings() }
func (v ConflictKind) Valid() bool      { return conflictKinds.Valid(v) }
func (v ConflictKind) String() string   { return enum.String(v) }

var precedentFamilies = enum.Set[PrecedentFamily]{
	PrecedentDepDirection, PrecedentImportedPackages, PrecedentErrSentinelName, PrecedentTestPackageName,
	PrecedentParamNameByType, PrecedentParamOrder, PrecedentCtxFirst, PrecedentErrorLast, PrecedentNeedsDirection,
}

func (v PrecedentFamily) Values() []string { return precedentFamilies.Strings() }
func (v PrecedentFamily) Valid() bool      { return precedentFamilies.Valid(v) }
func (v PrecedentFamily) String() string   { return enum.String(v) }

var markerFamilies = enum.Set[MarkerFamily]{MarkerDiagram, MarkerCalls, MarkerSkills, MarkerObserved, MarkerHarness}

func (v MarkerFamily) Values() []string { return markerFamilies.Strings() }
func (v MarkerFamily) Valid() bool      { return markerFamilies.Valid(v) }
func (v MarkerFamily) String() string   { return enum.String(v) }

var markerVerbs = enum.Set[MarkerVerb]{MarkerPoint, MarkerBlock}

func (v MarkerVerb) Values() []string { return markerVerbs.Strings() }
func (v MarkerVerb) Valid() bool      { return markerVerbs.Valid(v) }
func (v MarkerVerb) String() string   { return enum.String(v) }

var knowledgeResolutions = enum.Set[KnowledgeResolution]{ResolvedID, ResolvedPath, ResolvedFuzzy}

func (v KnowledgeResolution) Values() []string { return knowledgeResolutions.Strings() }
func (v KnowledgeResolution) Valid() bool      { return knowledgeResolutions.Valid(v) }
func (v KnowledgeResolution) String() string   { return enum.String(v) }

var knowledgeCiteVerdicts = enum.Set[KnowledgeCiteVerdict]{CitePresent, CiteAbsent, CiteUnknown}

func (v KnowledgeCiteVerdict) Values() []string { return knowledgeCiteVerdicts.Strings() }
func (v KnowledgeCiteVerdict) Valid() bool      { return knowledgeCiteVerdicts.Valid(v) }
func (v KnowledgeCiteVerdict) String() string   { return enum.String(v) }

// SandboxMode's String names the zero value as off rather than unset (see sandbox.go).
var sandboxModes = enum.Set[SandboxMode]{SandboxModeOff, SandboxModeBestEffort, SandboxModeRequired}

func (v SandboxMode) Values() []string { return sandboxModes.Strings() }
func (v SandboxMode) Valid() bool      { return sandboxModes.Valid(v) }

// toolCapabilities orders the files of a tool rows directory, one per capability.
var toolCapabilities = enum.Set[ToolCapability]{ToolRuns, ToolReads, ToolWrites, ToolSpawns, ToolContinues, ToolNetwork, ToolInert}

func (v ToolCapability) Values() []string { return toolCapabilities.Strings() }
func (v ToolCapability) Valid() bool      { return toolCapabilities.Valid(v) }
func (v ToolCapability) String() string   { return enum.String(v) }

// ToolCapabilities is every capability, each the name of one file in a tool rows directory.
func ToolCapabilities() []ToolCapability { return slices.Clone(toolCapabilities) }

var hookPoints = enum.Set[HookPoint]{
	HookPointShell, HookPointEdit, HookPointStop, HookPointSubagentStop, HookPointSpawn,
	HookPointSessionStart, HookPointCompact, HookPointMCP, HookPointAttach,
}

func (v HookPoint) Values() []string { return hookPoints.Strings() }
func (v HookPoint) Valid() bool      { return hookPoints.Valid(v) }
func (v HookPoint) String() string   { return enum.String(v) }

var bindingStatuses = enum.Set[BindingStatus]{Bound, Unsupported}

func (v BindingStatus) Values() []string { return bindingStatuses.Strings() }
func (v BindingStatus) Valid() bool      { return bindingStatuses.Valid(v) }
func (v BindingStatus) String() string   { return enum.String(v) }

var mcpTransports = enum.Set[McpTransport]{McpStdio, McpHTTP}

func (v McpTransport) Values() []string { return mcpTransports.Strings() }
func (v McpTransport) Valid() bool      { return mcpTransports.Valid(v) }
func (v McpTransport) String() string   { return enum.String(v) }

var jobEvidences = enum.Set[JobEvidence]{JobEvidenceCheck, JobEvidenceSymbol, JobEvidencePaths, JobEvidenceScript, JobEvidenceFindings}

func (v JobEvidence) Values() []string { return jobEvidences.Strings() }
func (v JobEvidence) Valid() bool      { return jobEvidences.Valid(v) }
func (v JobEvidence) String() string   { return enum.String(v) }

var groupingShapes = enum.Set[GroupingShape]{GroupingChained, GroupingSplit, GroupingSolo}

func (v GroupingShape) Values() []string { return groupingShapes.Strings() }
func (v GroupingShape) Valid() bool      { return groupingShapes.Valid(v) }
func (v GroupingShape) String() string   { return enum.String(v) }

var groupingVerdicts = enum.Set[GroupingVerdict]{GroupingMeasured, GroupingUnknown}

func (v GroupingVerdict) Values() []string { return groupingVerdicts.Strings() }
func (v GroupingVerdict) Valid() bool      { return groupingVerdicts.Valid(v) }
func (v GroupingVerdict) String() string   { return enum.String(v) }

var briefRefKinds = enum.Set[BriefRefKind]{
	BriefRefOutput, BriefRefVerdict, BriefRefInvocation, BriefRefFile, BriefRefPlan, BriefRefCommit,
}

func (v BriefRefKind) Values() []string { return briefRefKinds.Strings() }
func (v BriefRefKind) Valid() bool      { return briefRefKinds.Valid(v) }
func (v BriefRefKind) String() string   { return enum.String(v) }

var conformanceMetrics = enum.Set[ConformanceMetric]{
	ConformanceFileLines, ConformanceFuncLines, ConformanceTypeMethods, ConformanceFileSymbols, ConformanceImportedPackages,
	ConformanceCloneTokens, ConformanceExportScope, ConformanceCallSequence, ConformanceSharedBody, ConformanceSharedReach,
	ConformanceCallerSpread, ConformanceModeKnobs, ConformanceAliasShare, ConformanceNameClash,
	ConformanceMainLogic, ConformanceStorePathExport, ConformanceFileSplit,
}

func (v ConformanceMetric) Values() []string { return conformanceMetrics.Strings() }
func (v ConformanceMetric) Valid() bool      { return conformanceMetrics.Valid(v) }
func (v ConformanceMetric) String() string   { return enum.String(v) }

var changeKinds = enum.Set[ChangeKind]{ChangeCreate, ChangeReplace, ChangeRemove, ChangeMove, ChangeRename, ChangePatch, ChangeFix, ChangeJSONPatch}

func (v ChangeKind) Values() []string { return changeKinds.Strings() }
func (v ChangeKind) Valid() bool      { return changeKinds.Valid(v) }
func (v ChangeKind) String() string   { return enum.String(v) }

var replaceCounts = enum.Set[ReplaceCount]{ReplaceOnce, ReplaceEvery}

func (v ReplaceCount) Values() []string { return replaceCounts.Strings() }
func (v ReplaceCount) Valid() bool      { return replaceCounts.Valid(v) }
func (v ReplaceCount) String() string   { return enum.String(v) }

var matchSyntaxes = enum.Set[MatchSyntax]{MatchLiteral, MatchRegex}

func (v MatchSyntax) Values() []string { return matchSyntaxes.Strings() }
func (v MatchSyntax) Valid() bool      { return matchSyntaxes.Valid(v) }
func (v MatchSyntax) String() string   { return enum.String(v) }

var fileModes = enum.Set[FileMode]{FileRegular, FileExecutable}

func (v FileMode) Values() []string { return fileModes.Strings() }
func (v FileMode) Valid() bool      { return fileModes.Valid(v) }
func (v FileMode) String() string   { return enum.String(v) }

var conformancePopulations = enum.Set[ConformancePopulation]{ConformancePopSource, ConformancePopMain, ConformancePopTest}

func (v ConformancePopulation) Values() []string { return conformancePopulations.Strings() }
func (v ConformancePopulation) Valid() bool      { return conformancePopulations.Valid(v) }
func (v ConformancePopulation) String() string   { return enum.String(v) }

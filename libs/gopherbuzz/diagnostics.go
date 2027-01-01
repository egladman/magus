package buzz

import (
	"fmt"
	"github.com/egladman/magus/libs/diagnostics"
)

// This file is gopherbuzz's own diagnostic-code namespace: the BZZ#### family. It uses the SAME shared
// mechanism as magus (github.com/egladman/magus/libs/diagnostics) but declares an ENTIRELY SEPARATE catalog: no
// code is shared with magus's MGS codes, and the docs live in gopherbuzz's own tree, not magus's. The
// codes give a buzz author the same lookupable, documented errors magus targets get. gopherbuzz's error
// TEXT already differs from upstream buzz (only interpreter BEHAVIOR must match), so the codes render
// INLINE in the error string.
//
// Ranges: 1000 = type-check errors, 2000 = session errors,
// 3000 = warnings, 4000 = syntax.

// bzzDocsBase is where BZZ code docs live: inside gopherbuzz's OWN source tree, kept separate from
// magus's docs/codes.
const bzzDocsBase = "https://github.com/egladman/magus/blob/main/libs/gopherbuzz/docs/codes/"

// bzz is gopherbuzz's diagnostic domain: every BZZ code maps to a doc page under bzzDocsBase.
var bzz = diagnostics.New(func(c diagnostics.Code) string { return fmt.Sprintf("%s%s.md", bzzDocsBase, string(c)) })

// BZZ diagnostic codes. Each names a distinct, documented buzz error kind. There is deliberately NO
// catch-all code: a type error the checker has not classified carries NO code at all (just its message),
// matching Rust and TypeScript, where an error either earns a specific code or has none. A code is a
// lookup handle for a documented failure, not a completeness checkbox.
const (
	// Type-check errors (checker.go).
	UndefinedName        diagnostics.Code = "BZZ1001" // reference to a variable or function that is not in scope
	UndefinedType        diagnostics.Code = "BZZ1002" // reference to a type name that is not defined
	NonBoolCondition     diagnostics.Code = "BZZ1003" // an if/while/for condition whose type is not bool
	ArgumentError        diagnostics.Code = "BZZ1004" // a call with the wrong count, an unknown/duplicate name, or a missing argument
	TypeMismatch         diagnostics.Code = "BZZ1005" // an assignment, return, yield, or operand whose type does not match what is expected
	UnhandledRaise       diagnostics.Code = "BZZ1006" // a call to a !> function from a caller that neither declares !> nor catches it
	UnknownMember        diagnostics.Code = "BZZ1007" // access to a member an imported module does not export
	RedundantImportAlias diagnostics.Code = "BZZ1008" // an import alias equal to the name the import would bind anyway
	UnimportedNamespace  diagnostics.Code = "BZZ1009" // a qualified name whose namespace no import in this module binds
	ImmutableWrite       diagnostics.Code = "BZZ1010" // a field or key written through a map or object bound without mut

	// Session / runtime errors (session.go).
	UnresolvedImport diagnostics.Code = "BZZ2001" // an import that cannot be resolved to a module or file
	FiberMisuse      diagnostics.Code = "BZZ2002" // resume/resolve called wrong: not a fiber, missing argument, or a running fiber
	FFIDisabled      diagnostics.Code = "BZZ2003" // zdef was called in a session whose host disabled native FFI

	// Warnings (parser.go). Unlike every code above, a warning never fails Exec/Compile;
	// see Severity.
	UnusedImport diagnostics.Code = "BZZ3001" // an import whose namespace binding is never referenced

	// Warnings (checker.go).
	LoopAccumulation diagnostics.Code = "BZZ3002" // a list, map or prefixed str rebuilt from itself in a loop
	RedundantUnwrap  diagnostics.Code = "BZZ3003" // a force-unwrap ! on an operand that is not optional
	DiscardedValue   diagnostics.Code = "BZZ3004" // an expression statement whose non-void value is unused

	// Syntax rules (parser.go).
	UnlabeledArgument diagnostics.Code = "BZZ4001" // a call argument after the first written without its parameter name
	ReservedName      diagnostics.Code = "BZZ4002" // a reserved word used as the name of a binding
	TopLevelStatement diagnostics.Code = "BZZ4003" // a control-flow statement outside any function
)

// allBZZCodes enumerates every BZZ code, in ascending order. Kept in sync with the const block above by
// TestAllBZZCodesEnumerated; it is the source of truth for the doc-coverage drift test.
var allBZZCodes = []diagnostics.Code{
	UndefinedName, UndefinedType, NonBoolCondition, ArgumentError, TypeMismatch, UnhandledRaise, UnknownMember,
	RedundantImportAlias, UnimportedNamespace, ImmutableWrite,
	UnresolvedImport, FiberMisuse, FFIDisabled,
	UnusedImport, LoopAccumulation, RedundantUnwrap, DiscardedValue,
	UnlabeledArgument, ReservedName, TopLevelStatement,
}

// Codes returns every BZZ code in ascending order, for a host registering the catalog's
// prefix with diagnostics.RegisterCatalog. The slice is a copy.
func Codes() []diagnostics.Code {
	return append([]diagnostics.Code(nil), allBZZCodes...)
}

// Severity classifies a BZZ diagnostic. The zero value is SeverityError, so a
// diagnostic that never sets it fails Exec/Compile. Only a diagnostic that opts
// in, as UnusedImport and LoopAccumulation do, is a warning, which Exec and
// Compile never fail on.
type Severity int

const (
	SeverityError Severity = iota
	SeverityWarning
)

// String renders the severity the way a diagnostic message prefixes it ("warning: ");
// SeverityError renders as "" since an error carries no prefix today (see typeError.Error).
func (sv Severity) String() string {
	if sv == SeverityWarning {
		return "warning"
	}
	return "error"
}

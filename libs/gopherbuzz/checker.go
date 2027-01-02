package buzz

import (
	"fmt"
	"math/big"

	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// checker type-checks one program. It records on the tree what the compiler
// cannot work out again, such as the enum a bare case names.
type checker struct {
	checkInput
	errors []typeError
	// warnings never fail a compile.
	warnings []typeError

	scopes []map[string]scopeEntry
	loops  []loopEntry
	fun    funContext
	// catchDepth counts the enclosing bodies and operands whose raise is caught.
	catchDepth int
	// expected is the stack of types wanted at the position being inferred.
	expected []expectation

	// types holds the objects and enums this program declares or is handed.
	types map[string]types.Type
	// required names the fields a literal of each object type must set.
	required map[*types.ObjectType][]string
	// foreignStructs names the zdef structs, which are writable without `mut`.
	foreignStructs map[string]bool

	// building is the module namespace under construction.
	building namespaceBuild
	// typeRefs, when non-nil, records each type name a cached namespace depends on.
	typeRefs map[string]bool
	// enumNS maps an enum's bare name to the namespace its value lives behind.
	enumNS map[string]string

	// optExprs names each expression that reads a declared optional.
	optExprs map[ast.Node]string
	// sizedConsts holds each sized constant's value, or nil once it overflowed.
	sizedConsts map[ast.Node]*big.Int
	// intConsts memoizes untypedIntConst.
	intConsts map[ast.Node]bool
	// anonMaps holds the map types of `.{ ... }` literals, whose members are fields.
	anonMaps map[*types.MapType]bool
	// builtinRecv is the receiver of each builtin method member.
	builtinRecv map[*ast.MemberExpr]types.Type
	// inferCalls lets a test bound the work by the size of the program.
	inferCalls int
}

// newChecker returns a checker for one program.
func newChecker(in checkInput) *checker {
	if in.base == nil {
		in.base = newCheckPrelude()
	}
	return &checker{
		checkInput: in,
		fun:        funContext{sig: &types.FuncType{}},
		types:      map[string]types.Type{},
		required:   map[*types.ObjectType][]string{},
	}
}

// checkProgram reports every type error and warning in prog. Call it once.
func (c *checker) checkProgram(prog *ast.Program) (errs, warnings []typeError) {
	if c.own == nil {
		c.own = programHome(prog, "")
	}
	// Sized for the globals and top-level declarations defined here up front.
	c.scopes = append(c.scopes, make(map[string]scopeEntry, len(c.globals)+len(prog.Stmts)))
	c.registerTypeExports(prog)
	prog.Checked = true
	for _, name := range c.globals {
		if _, known := c.lookup(name); !known {
			c.define(name, c.namespaceOrUnknown(name), false)
		}
	}
	c.collectTopLevel(prog)
	// A conformance list may name a namespace imported below the declaration.
	c.resolveConformance(prog.Stmts, c.types)
	c.inferUnannotatedReturns(prog)
	c.checkTypeNames(prog)
	c.checkStmts(prog.Stmts)
	return c.errors, c.warnings
}

// errorf records a type error that has no code.
func (c *checker) errorf(p ast.Pos, format string, args ...any) {
	c.errorfc(p, "", format, args...)
}

// errorfc records a type error under a BZZ code.
func (c *checker) errorfc(p ast.Pos, code diagnostics.Code, format string, args ...any) {
	c.errors = append(c.errors, typeError{
		Line: p.Line, Col: p.Col, Code: code,
		Msg: fmt.Sprintf(format, args...),
	})
}

// warnfc records a warning under a BZZ code.
func (c *checker) warnfc(p ast.Pos, code diagnostics.Code, format string, args ...any) {
	c.warnings = append(c.warnings, typeError{
		Line: p.Line, Col: p.Col, Code: code, Severity: SeverityWarning,
		Msg: fmt.Sprintf(format, args...),
	})
}

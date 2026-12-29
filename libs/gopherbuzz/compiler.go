package buzz

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
)

// CompileOptions controls how a program's top-level scope is compiled.
type CompileOptions struct {
	// SharedGlobals compiles top-level declarations as runtime Env bindings
	// (OpDefName/OpLoadName) rather than stack slots. Set it when several chunks
	// execute against one shared Env and must observe each other's top-level
	// definitions — the magus multi-magusfile model and the REPL both rely on
	// this. When false (the default), top-level variables are slot-based locals:
	// faster (no per-access map hashing), but private to a single Run. Function
	// bodies always use slots regardless of this flag.
	SharedGlobals bool

	// DebugLines records a source line for every emitted instruction (Chunk.lines)
	// so the debugger can report a paused frame's current line and drive
	// line-level step hooks. Off by default — the one-shot fast path pays nothing;
	// the session path (Session.Compile) turns it on so magus.pry() works.
	DebugLines bool

	// PromoteTopLevel, only meaningful together with SharedGlobals, slot-promotes
	// a top-level var/const that is provably chunk-private: not exported and never
	// referenced from inside any function/fiber body (where it would either need to
	// outlive the top-level frame or change from a live-Env read to a by-value
	// upvalue snapshot). Promoted vars become stack slots — the same fast path
	// block-locals and function bodies already use — while exported and
	// closure-captured top-level names stay Env bindings, so cross-chunk visibility
	// is unchanged for them. Leave it false for the REPL/incremental path, where a
	// later chunk may reference any earlier top-level name by name.
	PromoteTopLevel bool

	// ImportedTypes are the exported object/enum declarations of flat-imported
	// modules (the same set handed to the checker). They are seeded into the
	// compiler's typeDecls so an object literal of an imported type
	// (`config\Config{...}`) applies that type's field defaults, exactly as a
	// local-type literal does. Without this, an imported-type literal only carries
	// the fields it sets and leaves the rest null — upstream Buzz applies the
	// defaults, so this is a parity fix, not an extension.
	ImportedTypes []ast.Node

	// ImportedNames are the names flat imports bound bare in the shared Env:
	// their exports, of every kind. A namespace-less program's own non-exported
	// top-level declaration of one of them takes a per-module key instead of
	// replacing the export the exporting module's code reaches by that name.
	ImportedNames map[string]bool

	// EntryQualified are the names earlier namespace-less chunks of the session
	// gave per-module keys, so a later chunk reaches the same binding they did.
	EntryQualified map[string]bool

	// EntryTypes are object types earlier namespace-less chunks declared under a
	// per-module key, by name. A literal resolves to one after its own
	// compile's declarations and before ImportedTypes; a qualified one never does.
	EntryTypes map[string]*ast.ObjectDecl

	// TypeBound reports whether the shared Env binds an object definition under
	// key. A literal of an imported type nothing defines (a host declared it for
	// the checker only) is then a compile error naming the type, not a run-time
	// one. Nil skips the check.
	TypeBound func(key string) bool

	// ModuleTypes are the types each import exports, by the name it is bound under. A
	// qualified `ns\Name{...}` builds from ns's own declaration where the Env binds it
	// under QualifiedTypeKey, so two modules exporting one name do not collide.
	ModuleTypes map[string][]ast.Node

	// ModuleScope tells an imported module apart from every other; the entry
	// leaves it empty. The module's code reaches its own declarations under a
	// key built from it. Another module declaring the same name, exported or
	// not, then cannot take their place.
	ModuleScope string

	// SourceFile stamps Chunk.SourceFile on every chunk this compile emits
	// (top-level and nested). Empty leaves SourceFile unset. Session.Compile
	// passes the entry file under test so line coverage and DebugFrame.Source
	// attribute hits to a path rather than a function name.
	SourceFile string

	// home is the compiled program's declHome and homes the one of each imported
	// declaration, which a Session sets. Unset, the program is its own module,
	// qualified by the namespace it declares.
	home  *declHome
	homes map[*ast.ObjectDecl]*declHome
	// skipSibling counts statements already emitted in the production chunk.
	skipSibling int
}

// CompileWith compiles prog under opts. See CompileOptions. Pass the zero
// CompileOptions{} for a self-contained program whose top-level variables are
// slot-based locals (the one-shot fast path); set SharedGlobals for the
// session model. (This is the standalone counterpart to Session.Compile, which
// compiles source against a session's shared scope.)
func CompileWith(prog *ast.Program, opts CompileOptions) (*vmpackage.Chunk, error) {
	if !prog.Checked && importsInts(prog) {
		// The sized types exist only in the checker's marks; unchecked, an
		// annotation would compile to the wrong opcodes.
		return nil, fmt.Errorf("buzz: a program that imports ints must be type-checked before it compiles")
	}
	c := newCompiler(nil, "<main>", nil)
	c.chunk.SourceFile = opts.SourceFile
	c.useSlots = !opts.SharedGlobals
	c.debugLines = opts.DebugLines
	// Top-level slots can be captured too (a closure defined at top level closing over
	// a top-level `var`), and every upvalue must be a cell, so the same pre-pass runs
	// here. topLevelKeepEnv IS this scan; it is reused rather than duplicated.
	c.capturedLocals = topLevelKeepEnv(prog)
	if opts.SharedGlobals {
		c.initModuleScope(prog, opts) // per-module Env keys for private globals
	}
	if opts.SharedGlobals && opts.PromoteTopLevel {
		c.promoteTopLevel = true
		c.keepEnv = topLevelKeepEnv(prog)
	}
	if opts.DebugLines {
		c.chunk.Lines = []int32{} // non-nil: emit now records a line per instruction
	}
	// Imported object types first, keyed by bare name (the last segment, which is
	// how a `ns\Name{...}` literal resolves -- see the parser). Local declarations
	// below overwrite on a name clash, so a local type always shadows an import.
	c.importedTypes = opts.ImportedTypes
	c.typeBound = opts.TypeBound
	c.moduleTypes = opts.ModuleTypes
	c.entryTypes = opts.EntryTypes
	c.home, c.homes = opts.home, opts.homes
	if c.home == nil {
		c.home = programHome(prog, "")
	}
	for _, s := range prog.Stmts {
		if od, ok := s.(*ast.ObjectDecl); ok {
			c.declareType(od)
		}
	}
	for _, s := range prog.Stmts[opts.skipSibling:] {
		if err := c.compileStmt(s); err != nil {
			return nil, err
		}
	}
	c.chunk.Emit(vmpackage.OpReturnNull, 0, 0)
	// localCount is the register-window size for VM.Run pre-allocation.
	// Even in SharedGlobals mode, block-local variables (depth > 0) use slots,
	// so nextSlot may be > 0 and the window must be pre-allocated.
	c.chunk.LocalCount = int(c.nextSlot)
	vmpackage.FoldConsts(c.chunk)
	vmpackage.FusePeephole(c.chunk)
	vmpackage.PromoteRawLocals(c.chunk)
	return c.chunk, nil
}

// sizedOps maps a binary operator to the SizedOp its typed opcode applies.
var sizedOps = map[string]vmpackage.SizedOp{
	"+": vmpackage.SizedAdd, "-": vmpackage.SizedSub, "*": vmpackage.SizedMul,
	"/": vmpackage.SizedDiv, "%": vmpackage.SizedMod,
	"&": vmpackage.SizedAnd, "|": vmpackage.SizedOr, "^": vmpackage.SizedXor,
	"<<": vmpackage.SizedShl, ">>": vmpackage.SizedShr,
	"==": vmpackage.SizedEqual, "!=": vmpackage.SizedNotEqual,
	"<": vmpackage.SizedLess, "<=": vmpackage.SizedLessEqual,
	">": vmpackage.SizedGreater, ">=": vmpackage.SizedGreaterEqual,
}

// importsInts reports whether prog imports the ints module.
func importsInts(prog *ast.Program) bool {
	for _, s := range prog.Stmts {
		if imp, ok := s.(*ast.ImportStmt); ok && imp.Path == "ints" {
			return true
		}
	}
	return false
}

func boolOperand(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// provenKind is the sized kind the checker proved n's value has, or 0.
func provenKind(n ast.Node) ast.SizedKind {
	switch v := n.(type) {
	case *ast.IntLit:
		return v.Sized
	case *ast.UnaryExpr:
		return v.Sized
	case *ast.BinaryExpr:
		if sop, ok := sizedOps[v.Op]; ok && sop < vmpackage.SizedEqual {
			return v.Sized
		}
	case *ast.CallExpr:
		return v.Convert
	case *ast.AsExpr:
		if !v.Optional {
			return v.Sized
		}
	}
	return 0
}

// provenSized reports whether n's value is of kind k without a check.
func (c *compiler) provenSized(k vmpackage.SizedKind, n ast.Node) bool {
	if id, ok := n.(*ast.IdentExpr); ok {
		slot := c.resolveLocal(id.Name)
		return slot >= 0 && c.sizedSlots[slot] == k
	}
	return vmpackage.SizedKind(provenKind(n)) == k
}

// emitSizedCheck checks the value on the stack is of kind k unless n proves
// it. A value through any, a call or a parameter is not proven.
func (c *compiler) emitSizedCheck(k vmpackage.SizedKind, n ast.Node) {
	if !c.provenSized(k, n) {
		c.chunk.Emit(vmpackage.OpSizedCheck, int32(k), 0)
	}
}

// compileSizedBinary emits a typed opcode over v's operands. A nested sized
// operation is stored to a fresh local first, so each statement is one
// three-address window that PromoteRawLocals keeps raw.
func (c *compiler) compileSizedBinary(v *ast.BinaryExpr, sop vmpackage.SizedOp) error {
	left, err := c.lowerSizedOperand(v.Left)
	if err != nil {
		return err
	}
	// Lowering the right first would run it before an unlowered left call.
	right := int32(-1)
	if left >= 0 || pureOperand(v.Left) {
		if right, err = c.lowerSizedOperand(v.Right); err != nil {
			return err
		}
	}
	for i, slot := range [2]int32{left, right} {
		switch {
		case slot >= 0:
			c.emitGetLocal(slot, 0)
		case i == 0:
			err = c.compileExpr(v.Left)
		default:
			err = c.compileExpr(v.Right)
		}
		if err != nil {
			return err
		}
	}
	c.chunk.Emit(vmpackage.SizedOpCode(vmpackage.SizedKind(v.Sized)), int32(sop), 0)
	return nil
}

// pureOperand reports whether evaluating n has no effect to order.
func pureOperand(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.IntLit, *ast.IdentExpr:
		return true
	case *ast.UnaryExpr:
		_, lit := v.Operand.(*ast.IntLit)
		return lit
	}
	return false
}

// lowerSizedOperand stores a nested sized operation to a fresh local and
// returns its slot, or -1 to compile n in place. Only a slot frame lowers.
func (c *compiler) lowerSizedOperand(n ast.Node) (int32, error) {
	k := provenKind(n)
	switch n.(type) {
	case *ast.BinaryExpr, *ast.UnaryExpr, *ast.CallExpr, *ast.AsExpr:
	default:
		return -1, nil
	}
	if k == 0 || !c.useSlots && c.depth == 0 {
		return -1, nil
	}
	if u, ok := n.(*ast.UnaryExpr); ok {
		if _, lit := u.Operand.(*ast.IntLit); lit && u.Op == "-" {
			return -1, nil
		}
	}
	if err := c.compileExpr(n); err != nil {
		return -1, err
	}
	slot := c.defineLocal(" sized")
	if c.sizedSlots == nil {
		c.sizedSlots = map[int32]vmpackage.SizedKind{}
	}
	c.sizedSlots[slot] = vmpackage.SizedKind(k)
	c.emitSetLocal(slot)
	return slot, nil
}

// compileSizedOperand compiles a typed opcode's operand in place.
func (c *compiler) compileSizedOperand(n ast.Node) error {
	if slot, err := c.lowerSizedOperand(n); err != nil || slot >= 0 {
		if slot >= 0 {
			c.emitGetLocal(slot, 0)
		}
		return err
	}
	return c.compileExpr(n)
}

// promotable reports whether a top-level declaration may be slot-promoted instead
// of bound into the shared Env. Only applies in PromoteTopLevel mode at the chunk
// top level; the name must be neither exported nor in keepEnv (the set of names
// referenced from inside a function/fiber body, computed by topLevelKeepEnv). When
// it returns false the caller falls through to the OpDefName path, so the var stays
// an Env binding visible to later chunks exactly as before.
func (c *compiler) promotable(v *ast.DeclStmt) bool {
	return c.promoteTopLevel && c.depth == 0 && !v.IsExported && !c.keepEnv[v.Name]
}

// topLevelKeepEnv returns the set of top-level names that must remain Env bindings
// even under PromoteTopLevel: every identifier referenced from inside any function
// or fiber body. A top-level var captured by a closure cannot become a slot — the
// closure outlives the top-level frame, and slot capture is a by-value upvalue
// snapshot rather than the live-Env read the Env path gives. The scan is a sound
// over-approximation: it collects every name used inside a function body, including
// that function's own params/locals, so a top-level var is only promoted when its
// name appears nowhere inside any nested function. Exported names are handled at the
// declaration site (promotable checks IsExported) and need not be listed here.
func topLevelKeepEnv(prog *ast.Program) map[string]bool {
	keep := map[string]bool{}
	for _, s := range prog.Stmts {
		collectFuncRefs(s, false, keep)
	}
	return keep
}

// collectFuncRefs walks n and records, into keep, the Name of every IdentExpr that
// appears while inFunc is true — i.e. lexically inside a function/fiber body.
// Descending into a FunDecl/FunExpr (or object method) body sets inFunc; all other
// recursion preserves it, so top-level code outside any function contributes no
// names. The switch is exhaustive over ast node types; unrecognized or nil nodes
// contribute nothing.
func collectFuncRefs(n ast.Node, inFunc bool, keep map[string]bool) {
	switch v := n.(type) {
	case nil:
		return
	case *ast.IdentExpr:
		if inFunc {
			keep[v.Name] = true
		}
	case *ast.DeclStmt:
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.AssignStmt:
		collectFuncRefs(v.Target, inFunc, keep)
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.ReturnStmt:
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.ExprStmt:
		collectFuncRefs(v.Expr, inFunc, keep)
	case *ast.MatchExpr:
		collectFuncRefs(v.Subject, inFunc, keep)
		for _, br := range v.Branches {
			for _, cond := range br.Conds {
				collectFuncRefs(cond, inFunc, keep)
			}
			collectFuncRefs(br.Body, inFunc, keep)
		}
	case *ast.BlockStmt:
		for _, s := range v.Stmts {
			collectFuncRefs(s, inFunc, keep)
		}
	case *ast.IfStmt:
		collectFuncRefs(v.Cond, inFunc, keep)
		collectFuncRefs(v.Then, inFunc, keep)
		collectFuncRefs(v.Else, inFunc, keep)
	case *ast.WhileStmt:
		collectFuncRefs(v.Cond, inFunc, keep)
		collectFuncRefs(v.Body, inFunc, keep)
	case *ast.ForStmt:
		for _, n := range v.Init {
			collectFuncRefs(n, inFunc, keep)
		}
		collectFuncRefs(v.Cond, inFunc, keep)
		for _, n := range v.Post {
			collectFuncRefs(n, inFunc, keep)
		}
		collectFuncRefs(v.Body, inFunc, keep)
	case *ast.ForEachStmt:
		collectFuncRefs(v.Iter, inFunc, keep)
		collectFuncRefs(v.Body, inFunc, keep)
	case *ast.DoStmt:
		collectFuncRefs(v.Body, inFunc, keep)
		collectFuncRefs(v.Cond, inFunc, keep)
	case *ast.TryStmt:
		collectFuncRefs(v.Body, inFunc, keep)
		for _, cl := range v.Catches {
			collectFuncRefs(cl.Body, inFunc, keep)
		}
	case *ast.ThrowStmt:
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.FunDecl:
		// Entering a function body: everything inside it captures by reference today.
		// An extern declaration has none.
		if v.Body != nil {
			collectFuncRefs(v.Body, true, keep)
		}
	case *ast.FunExpr:
		collectFuncRefs(v.Body, true, keep)
	case *ast.TestDecl:
		// A test block compiles to its own function chunk, so a name it uses from the
		// enclosing scope is captured exactly as a function body's would be.
		collectFuncRefs(v.Body, true, keep)
	case *ast.ForceExpr:
		collectFuncRefs(v.Operand, inFunc, keep)
	case *ast.TypeOfExpr:
		collectFuncRefs(v.Operand, inFunc, keep)
	case *ast.BlockExpr:
		collectFuncRefs(v.Body, inFunc, keep)
	case *ast.OutStmt:
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.ObjectDecl:
		for i := range v.Fields {
			collectFuncRefs(v.Fields[i].Default, inFunc, keep)
		}
		for i := range v.StaticFields {
			collectFuncRefs(v.StaticFields[i].Default, inFunc, keep)
		}
		for _, m := range v.Methods {
			collectFuncRefs(m, inFunc, keep)
		}
	case *ast.BinaryExpr:
		collectFuncRefs(v.Left, inFunc, keep)
		collectFuncRefs(v.Right, inFunc, keep)
	case *ast.UnaryExpr:
		collectFuncRefs(v.Operand, inFunc, keep)
	case *ast.CallExpr:
		collectFuncRefs(v.Callee, inFunc, keep)
		for _, a := range v.Args {
			collectFuncRefs(a, inFunc, keep)
		}
	case *ast.MemberExpr:
		collectFuncRefs(v.Object, inFunc, keep)
	case *ast.IndexExpr:
		collectFuncRefs(v.Object, inFunc, keep)
		collectFuncRefs(v.Index, inFunc, keep)
	case *ast.MapExpr:
		for _, k := range v.Keys {
			collectFuncRefs(k, inFunc, keep)
		}
		for _, val := range v.Values {
			collectFuncRefs(val, inFunc, keep)
		}
	case *ast.ListExpr:
		for _, it := range v.Items {
			collectFuncRefs(it, inFunc, keep)
		}
	case *ast.ObjectLit:
		for _, val := range v.Values {
			collectFuncRefs(val, inFunc, keep)
		}
	case *ast.InterpExpr:
		for i := range v.Parts {
			collectFuncRefs(v.Parts[i].Expr, inFunc, keep)
		}
	case *ast.RangeExpr:
		collectFuncRefs(v.Lo, inFunc, keep)
		collectFuncRefs(v.Hi, inFunc, keep)
	case *ast.IsExpr:
		collectFuncRefs(v.Expr, inFunc, keep)
	case *ast.AsExpr:
		collectFuncRefs(v.Expr, inFunc, keep)
	case *ast.IfExpr:
		collectFuncRefs(v.Cond, inFunc, keep)
		collectFuncRefs(v.Then, inFunc, keep)
		collectFuncRefs(v.Else, inFunc, keep)
	case *ast.CatchExpr:
		collectFuncRefs(v.Expr, inFunc, keep)
		collectFuncRefs(v.Default, inFunc, keep)
	case *ast.YieldExpr:
		collectFuncRefs(v.Value, inFunc, keep)
	case *ast.FiberExpr:
		collectFuncRefs(v.Call, inFunc, keep)
	case *ast.ResumeExpr:
		collectFuncRefs(v.Fiber, inFunc, keep)
	case *ast.ResolveExpr:
		collectFuncRefs(v.Fiber, inFunc, keep)
	}
	// Leaf nodes (literals, Import/Namespace/Break/Continue/Enum) and any node not
	// listed have no identifier children that matter here.
}

type loopInfo struct {
	breakPatch     []int
	continuePatch  []int
	continueTarget int
	isForeach      bool
	label          string // "" when the loop header declared no `:name`
}

type localVar struct {
	name  string
	depth int
	slot  int32
}

// styp is the compiler's conservative static type for a local slot or an
// expression: a small lattice over the primitive types the VM can cheaply
// type-check. sUnknown means "not statically known to be any single primitive"
// (the gradually-typed `any`, a function result, a member/index read, a
// param/upvalue/global, …). It is deliberately coarse — it only needs to be
// SOUND (never claim a concrete type the runtime value might not have), so the
// fast paths it gates and the OpCheckType narrowings it inserts are correct even
// though it tracks less than the full checker.
type styp uint8

const (
	sUnknown styp = iota
	sInt
	sFloat
	sStr
	sBool
)

// annotStyp maps a primitive type annotation to its styp. Compound/object
// annotations ([int], {str:int}, Foo) are sUnknown — OpCheckType only guards the
// four primitives the VM checks in one tag compare.
func annotStyp(annot string) styp {
	switch annot {
	case "int":
		return sInt
	case "double":
		return sFloat
	case "str":
		return sStr
	case "bool":
		return sBool
	default:
		return sUnknown
	}
}

// checkCode maps an styp to the OpCheckType operand, or 0 if the type is not a
// checkable primitive (caller skips the check).
func checkCode(t styp) int32 {
	switch t {
	case sInt:
		return vmpackage.CheckInt
	case sFloat:
		return vmpackage.CheckFloat
	case sStr:
		return vmpackage.CheckStr
	case sBool:
		return vmpackage.CheckBool
	case sUnknown:
		return 0
	}
	return 0
}

// setSlotType records slot's tracked primitive type (grows slotTypes as slots are
// never reused, only appended). A slot left at sUnknown is treated as dynamic.
func (c *compiler) setSlotType(slot int32, t styp) {
	for int32(len(c.slotTypes)) <= slot {
		c.slotTypes = append(c.slotTypes, sUnknown)
	}
	c.slotTypes[slot] = t
}

// slotType returns the tracked type of a local slot, or sUnknown.
func (c *compiler) slotType(slot int32) styp {
	if slot < 0 || int(slot) >= len(c.slotTypes) {
		return sUnknown
	}
	return c.slotTypes[slot]
}

func (c *compiler) setSlotObjFields(slot int32, fields map[string]int32) {
	for int32(len(c.slotObjFields)) <= slot {
		c.slotObjFields = append(c.slotObjFields, nil)
	}
	c.slotObjFields[slot] = fields
}

func (c *compiler) clearSlotObjFields(slot int32) {
	if slot >= 0 && int(slot) < len(c.slotObjFields) {
		c.slotObjFields[slot] = nil
	}
}

// localObjFieldIndex returns the compile-time field index for obj.name when obj
// is a local variable whose slot was initialized from a statically-known object
// type (and not subsequently reassigned), or ok=false otherwise.
func (c *compiler) localObjFieldIndex(obj ast.Node, name string) (int32, bool) {
	id, ok := obj.(*ast.IdentExpr)
	if !ok {
		return 0, false
	}
	slot := c.resolveLocal(id.Name)
	if slot < 0 || int(slot) >= len(c.slotObjFields) || c.slotObjFields[slot] == nil {
		return 0, false
	}
	idx, ok := c.slotObjFields[slot][name]
	return idx, ok
}

// staticType infers an expression's conservative primitive type. Anything it is
// not certain about (calls, members, indices, params, upvalues, globals, the and/
// or/?? operators) is sUnknown. Only local slots it has tracked, literals, and
// arithmetic/comparison over statically-typed operands yield a concrete type.
func (c *compiler) staticType(n ast.Node) styp {
	if provenKind(n) != 0 {
		return sUnknown
	}
	switch v := n.(type) {
	case *ast.IntLit:
		return sInt
	case *ast.FloatLit:
		return sFloat
	case *ast.StringLit, *ast.InterpExpr:
		return sStr
	case *ast.IdentExpr:
		return c.slotType(c.resolveLocal(v.Name))
	case *ast.UnaryExpr:
		switch v.Op {
		case "-":
			if t := c.staticType(v.Operand); t == sInt || t == sFloat {
				return t
			}
		case "~":
			if c.staticType(v.Operand) == sInt {
				return sInt
			}
		case "not":
			return sBool
		}
		return sUnknown
	case *ast.BinaryExpr:
		switch v.Op {
		case "==", "!=", "<", "<=", ">", ">=":
			return sBool
		case "+", "-", "*", "/", "%":
			lt, rt := c.staticType(v.Left), c.staticType(v.Right)
			if lt == sInt && rt == sInt {
				return sInt
			}
			if (lt == sInt || lt == sFloat) && (rt == sInt || rt == sFloat) {
				return sFloat // mixed/float numeric promotes to float
			}
			if v.Op == "+" && lt == sStr {
				return sStr
			}
		case "&", "|", "^", "<<", ">>":
			if c.staticType(v.Left) == sInt && c.staticType(v.Right) == sInt {
				return sInt
			}
		}
		return sUnknown
	}
	return sUnknown
}

type upvalRef struct {
	isLocal bool
	index   int32
}

type compiler struct {
	chunk  *vmpackage.Chunk
	parent *compiler
	// capturedLocals is the over-approximated set of this function's local NAMES that
	// a nested closure may reference, computed before the body is compiled (see
	// topLevelKeepEnv, which is the same scan). cellSlots is the slot form, filled in
	// by defineLocal. A slot in it is boxed: it holds a *cellObj and every access goes
	// through OpGetLocalCell/OpSetLocalCell, so the frame and the closure share one
	// location. Knowing this UP FRONT is what keeps the fast paths sound -- the
	// peephole never sees an OpGetLocal for a boxed slot to fuse into OpBinLC/OpBinLL.
	capturedLocals map[string]bool
	cellSlots      map[int32]bool
	// sizedSlots is the sized kind each local declared with one holds. A store
	// of a value not proven that kind checks it (OpSizedCheck).
	sizedSlots map[int32]vmpackage.SizedKind
	// typeDecls holds the object types this compiler declared; a nested compiler
	// reads its parents' through typeDecl. Nil until the first declaration.
	typeDecls map[string]*ast.ObjectDecl
	// importedTypes is CompileOptions.ImportedTypes, set on the top-level compiler
	// only. A later entry shadows an earlier one, and any declaration shadows both.
	importedTypes []ast.Node
	// typeBound and entryTypes are CompileOptions.TypeBound and EntryTypes,
	// likewise top-level only.
	typeBound   func(key string) bool
	entryTypes  map[string]*ast.ObjectDecl
	moduleTypes map[string][]ast.Node
	// home and homes are CompileOptions.home and homes, top-level only.
	home  *declHome
	homes map[*ast.ObjectDecl]*declHome
	loops []loopInfo
	// blockExprs is a stack, one entry per `from { ... }` currently being
	// compiled, holding the jump indexes each `out` inside it emitted. They are
	// patched to the block's end once its body is done.
	blockExprs [][]int
	// useSlots selects slot-based locals (a stack register window) over runtime
	// Env bindings for this scope's declarations and lookups. Always true for
	// function bodies; true for the top-level chunk only when compiled as a
	// self-contained unit (see CompileOptions.SharedGlobals).
	useSlots bool
	// promoteTopLevel enables slot promotion of chunk-private top-level vars in
	// SharedGlobals mode (see CompileOptions.PromoteTopLevel). Only set on the
	// top-level compiler; keepEnv lists the names that must stay Env bindings.
	promoteTopLevel bool
	keepEnv         map[string]bool
	// debugLines propagates CompileOptions.DebugLines into nested function
	// compilers so every chunk in the program carries a parallel line table.
	debugLines bool
	locals     []localVar
	upvals     []upvalRef
	depth      int
	nextSlot   int32
	// slotTypes records the conservative static primitive type of each local slot
	// (indexed by slot; slots are never reused). A slot is tracked concrete only
	// when every store to it is statically that type or guarded by an inserted
	// OpCheckType, so reads may trust it. Params, upvalues, globals, and
	// dynamically-initialized locals stay sUnknown.
	slotTypes []styp
	// slotObjFields records the compile-time field map for a local slot that was
	// directly initialized from a named ObjectLit (e.g. `var c = Card{...}`).
	// Enables OpGetField/OpSetField emission for typed local vars, not just `this`.
	// Cleared on any reassignment to that slot; nil entries mean "unknown".
	slotObjFields []map[string]int32
	// thisFields maps a field name to its declaration index when compiling a method
	// body, so `this.field` can be emitted as an inline-cached OpGetField/OpSetField
	// instead of a name lookup. nil outside a method body (and in nested closures,
	// which fall back to the name path). `this` is bound by dispatch, so it is
	// always the object type — these accesses need no shape guard.
	thisFields map[string]int32
	// zdefSeq names the per-statement temporary that holds a lowered top-level
	// zdef handle while its symbols are bound as globals (see zdef_decl.go).
	zdefSeq int32
	// foreignStructs names the object types synthesized from a zdef `extern struct`.
	// Their instances are MUTABLE without the `mut` keyword: the type models a block
	// of C memory, which a foreign function is free to write through, so requiring
	// `mut Data{...}` would be asking a caller to opt into something they do not
	// control. Upstream's ffi.buzz assigns `data.id = 42` on a plain literal.
	foreignStructs map[string]bool
	// privTop holds the private top-level names of a module that declares
	// `namespace X;`. nsPrefix ("\0X\0") keys them, so two modules' privates
	// never collide in the one Env. The entry's few qualified names take "\0\0".
	// Nested function compilers inherit both.
	nsPrefix string
	privTop  map[string]bool

	// ownTop maps each name an imported module owns to its Env key: its
	// exports, and its privates when it has no namespace. A bare binding holds
	// whichever module ran last, so the module never reads its own through one.
	ownTop map[string]string
	// accum names the locals of this function that accumulators found. Nil
	// outside a function body.
	accum map[string]bool
}

// accumParts reports the name v builds onto itself and the parts it appends,
// for `s = "{s}..."` and for `s = s + <str literal or interpolation>`.
func accumParts(v *ast.AssignStmt) (string, []ast.InterpPart, bool) {
	t, ok := v.Target.(*ast.IdentExpr)
	if !ok || t.Name == "_" {
		return "", nil, false
	}
	self := func(n ast.Node) bool {
		id, ok := n.(*ast.IdentExpr)
		return ok && id.Name == t.Name
	}
	switch val := v.Value.(type) {
	case *ast.InterpExpr:
		if len(val.Parts) > 1 && self(val.Parts[0].Expr) {
			return t.Name, val.Parts[1:], true
		}
	case *ast.BinaryExpr:
		if val.Op != "+" || !self(val.Left) {
			break
		}
		switch r := val.Right.(type) {
		case *ast.InterpExpr:
			return t.Name, r.Parts, true
		case *ast.StringLit:
			return t.Name, []ast.InterpPart{{Lit: r.Val}}, true
		}
	}
	return "", nil, false
}

// accumulators returns the names a body reads only as the str an accumParts
// assignment extends or as a return's operand. A str such an assignment
// makes is held by its local alone, so the VM may grow it in place.
func accumulators(stmts []ast.Node) map[string]bool {
	var found, other map[string]bool
	refs := func(n ast.Node) {
		if other != nil {
			collectFuncRefs(n, true, other)
		}
	}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		switch v := n.(type) {
		case nil:
		case *ast.AssignStmt:
			name, parts, ok := accumParts(v)
			if !ok {
				refs(v)
				return
			}
			if found == nil {
				found = map[string]bool{}
			}
			found[name] = true
			for i := range parts {
				refs(parts[i].Expr)
			}
		case *ast.ReturnStmt:
			if _, ok := v.Value.(*ast.IdentExpr); !ok {
				refs(v.Value)
			}
		case *ast.BlockStmt:
			if v == nil {
				return
			}
			for _, s := range v.Stmts {
				walk(s)
			}
		case *ast.IfStmt:
			refs(v.Cond)
			walk(v.Then)
			walk(v.Else)
		case *ast.WhileStmt:
			refs(v.Cond)
			walk(v.Body)
		case *ast.DoStmt:
			walk(v.Body)
			refs(v.Cond)
		case *ast.ForStmt:
			for _, s := range v.Init {
				walk(s)
			}
			refs(v.Cond)
			for _, s := range v.Post {
				walk(s)
			}
			walk(v.Body)
		case *ast.ForEachStmt:
			refs(v.Iter)
			walk(v.Body)
		case *ast.TryStmt:
			walk(v.Body)
			for _, cl := range v.Catches {
				walk(cl.Body)
			}
		default:
			refs(n)
		}
	}
	// The first pass only looks for an accumulating assignment: most bodies
	// have none, and the second pass is the one that costs a map.
	for _, s := range stmts {
		walk(s)
	}
	if found == nil {
		return nil
	}
	other = map[string]bool{}
	for _, s := range stmts {
		walk(s)
	}
	for name := range found {
		if other[name] {
			delete(found, name)
		}
	}
	return found
}

// compileAccumulate compiles v as one flagged OpBuildStr when v extends an
// accumulator held in a plain local, and reports whether it did.
func (c *compiler) compileAccumulate(v *ast.AssignStmt) (bool, error) {
	name, parts, ok := accumParts(v)
	if !ok || !c.accum[name] {
		return false, nil
	}
	slot := c.resolveLocal(name)
	if slot < 0 || c.cellSlots[slot] {
		return false, nil
	}
	st := c.slotType(slot)
	// `+` on a left that is not a str is arithmetic or an error, not a join.
	if _, plus := v.Value.(*ast.BinaryExpr); plus && st != sStr {
		return false, nil
	}
	c.emitGetLocal(slot, int32(st))
	for _, part := range parts {
		if part.Expr == nil {
			c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(part.Lit)), 0)
			continue
		}
		if err := c.compileExpr(part.Expr); err != nil {
			return false, err
		}
	}
	c.chunk.Emit(vmpackage.OpBuildStr, int32(len(parts)+1), 1)
	if st != sUnknown && st != sStr {
		c.chunk.Emit(vmpackage.OpCheckType, checkCode(st), 0)
	}
	c.clearSlotObjFields(slot)
	c.emitSetLocal(slot)
	return true, nil
}

func newCompiler(parent *compiler, name string, params []string) *compiler {
	c := &compiler{
		chunk:  &vmpackage.Chunk{Name: name, Params: params},
		parent: parent,
	}
	if parent != nil {
		for k := range parent.foreignStructs {
			if c.foreignStructs == nil {
				c.foreignStructs = map[string]bool{}
			}
			c.foreignStructs[k] = true
		}
	}
	return c
}

// typeDecl finds the object type name resolves to here: this compiler's own
// declaration, else the nearest enclosing one.
//
// optimization: nested compilers read their parents' types, and the imported
// types in place, instead of each copying them into a map.
//
//	measured: BenchmarkCompileImportedTypes -91% B/op, -42% allocs/op (benchstat, n=10).
//	trade-off: a miss walks the parent chain and scans every imported type.
func (c *compiler) typeDecl(name string) (*ast.ObjectDecl, bool) {
	root := c
	for cc := c; cc != nil; cc = cc.parent {
		if d, ok := cc.typeDecls[name]; ok {
			return d, true
		}
		root = cc
	}
	if d, ok := root.entryTypes[name]; ok {
		return d, true
	}
	return root.importedType(name)
}

// localType reports whether this compile declares an object type called name.
func (c *compiler) localType(name string) bool {
	for cc := c; cc != nil; cc = cc.parent {
		if _, ok := cc.typeDecls[name]; ok {
			return true
		}
	}
	return false
}

// checkConstructible refuses a literal of an imported type the shared Env holds
// no definition for under key. A host can declare a type for the checker alone
// (Session.DeclareModuleTypes); building one could only fail at run time, and in
// a branch that rarely runs, so it fails here, naming the type.
func (c *compiler) checkConstructible(v *ast.ObjectLit, key string) error {
	root := c
	for root.parent != nil {
		root = root.parent
	}
	if root.typeBound == nil || root.typeBound(key) {
		return nil
	}
	name := v.TypeName
	if v.Namespace != "" {
		name = fmt.Sprintf(`%s\%s`, v.Namespace, name)
	}
	return fmt.Errorf("buzz: line %d:%d: %s is declared for type checking only and has no definition to construct", v.Line, v.Col, name)
}

// QualifiedTypeKey is the Env key an import bound as ns binds its exported object name
// under. No identifier can spell it, so it shadows nothing a script declares.
func QualifiedTypeKey(ns, name string) string {
	return ns + `\` + name
}

// qualifiedType resolves `ns\name` to ns's own declaration and the Env key that builds
// it. A type ns declares always takes the qualified key, so an unbound one
// fails checkConstructible. The bare name may hold another module's type.
// Only a namespace that declares no such type falls back to the bare name.
func (c *compiler) qualifiedType(ns, name string) (*ast.ObjectDecl, bool, string) {
	root := c
	for root.parent != nil {
		root = root.parent
	}
	for _, n := range root.moduleTypes[ns] {
		if od, ok := n.(*ast.ObjectDecl); ok && od.Name == name {
			return od, true, QualifiedTypeKey(ns, name)
		}
	}
	decl, ok := c.importedType(name)
	return decl, ok, name
}

// moduleEnum reports whether m names an enum an import bound as m's object exports.
// A nested `a\b\E` is keyed by its whole path, a\b.
func (c *compiler) moduleEnum(m *ast.MemberExpr) bool {
	var segments []string
	var obj ast.Node = m.Object
	for mem, ok := obj.(*ast.MemberExpr); ok; mem, ok = obj.(*ast.MemberExpr) {
		segments = append(segments, mem.Name)
		obj = mem.Object
	}
	id, ok := obj.(*ast.IdentExpr)
	if !ok {
		return false
	}
	segments = append(segments, id.Name)
	slices.Reverse(segments)
	root := c
	for root.parent != nil {
		root = root.parent
	}
	for _, n := range root.moduleTypes[strings.Join(segments, `\`)] {
		if ed, isEnum := n.(*ast.EnumDecl); isEnum && ed.Name == m.Name {
			return true
		}
	}
	return false
}

// importedType finds the object type an import exports as name, skipping any
// declaration of this module's own: what a qualified `ns\name` names.
func (c *compiler) importedType(name string) (*ast.ObjectDecl, bool) {
	root := c
	for root.parent != nil {
		root = root.parent
	}
	for i := len(root.importedTypes) - 1; i >= 0; i-- {
		if od, ok := root.importedTypes[i].(*ast.ObjectDecl); ok && od.Name == name {
			return od, true
		}
	}
	return nil, false
}

func (c *compiler) declareType(od *ast.ObjectDecl) {
	if c.typeDecls == nil {
		c.typeDecls = map[string]*ast.ObjectDecl{}
	}
	c.typeDecls[od.Name] = od
}

func (c *compiler) defineLocal(name string) int32 {
	slot := c.nextSlot
	c.nextSlot++
	c.locals = append(c.locals, localVar{name: name, depth: c.depth, slot: slot})
	// Box the slot the moment it exists, so every later access compiles to the cell
	// form and a capturing closure shares this exact cell. A captured PARAMETER keeps
	// its argument because OpNewCell boxes whatever the slot already holds.
	if c.capturedLocals[name] {
		if c.cellSlots == nil {
			c.cellSlots = map[int32]bool{}
		}
		c.cellSlots[slot] = true
		c.chunk.Emit(vmpackage.OpNewCell, slot, 0)
	}
	if c.debugLines {
		// Slots are never reused (nextSlot only grows), so localNames[slot] is a
		// stable name→slot record for the lifetime of the chunk.
		for int32(len(c.chunk.LocalNames)) <= slot {
			c.chunk.LocalNames = append(c.chunk.LocalNames, "")
		}
		c.chunk.LocalNames[slot] = name
	}
	return slot
}

// emitGetLocal and emitSetLocal are the ONLY way a local is read or written, so a
// captured slot can never be touched as a plain value.
func (c *compiler) emitGetLocal(slot, styp int32) {
	if c.cellSlots[slot] {
		c.chunk.Emit(vmpackage.OpGetLocalCell, slot, 0)
		return
	}
	c.chunk.Emit(vmpackage.OpGetLocal, slot, styp)
}

func (c *compiler) emitSetLocal(slot int32) {
	if c.cellSlots[slot] {
		c.chunk.Emit(vmpackage.OpSetLocalCell, slot, 0)
		return
	}
	c.chunk.Emit(vmpackage.OpSetLocal, slot, 0)
}

func (c *compiler) resolveLocal(name string) int32 {
	for i := len(c.locals) - 1; i >= 0; i-- {
		if c.locals[i].name == name {
			return c.locals[i].slot
		}
	}
	return -1
}

func (c *compiler) addUpvalue(isLocal bool, index int32) int32 {
	for i, u := range c.upvals {
		if u.isLocal == isLocal && u.index == index {
			return int32(i)
		}
	}
	c.upvals = append(c.upvals, upvalRef{isLocal: isLocal, index: index})
	return int32(len(c.upvals) - 1)
}

func (c *compiler) resolveUpvalue(name string) int32 {
	if c.parent == nil || !c.parent.useSlots {
		return -1
	}
	if slot := c.parent.resolveLocal(name); slot >= 0 {
		return c.recordUpvalName(c.addUpvalue(true, slot), name)
	}
	if uv := c.parent.resolveUpvalue(name); uv >= 0 {
		return c.recordUpvalName(c.addUpvalue(false, uv), name)
	}
	return -1
}

// recordUpvalName records idx→name in the chunk's upvalue name table (DebugLines
// only) so the debugger can label captured upvalues, then returns idx unchanged.
func (c *compiler) recordUpvalName(idx int32, name string) int32 {
	if c.debugLines && idx >= 0 {
		for int32(len(c.chunk.UpvalNames)) <= idx {
			c.chunk.UpvalNames = append(c.chunk.UpvalNames, "")
		}
		c.chunk.UpvalNames[idx] = name
	}
	return idx
}

func (c *compiler) enterBlock() { c.depth++ }

func (c *compiler) exitBlock() {
	c.depth--
	for len(c.locals) > 0 && c.locals[len(c.locals)-1].depth > c.depth {
		c.locals = c.locals[:len(c.locals)-1]
	}
}

// blockHasDecls reports whether any direct child of stmts is a *ast.DeclStmt.
// Not recursive — inner blocks handle their own scopes.
func blockHasDecls(stmts []ast.Node) bool {
	for _, s := range stmts {
		if _, ok := s.(*ast.DeclStmt); ok {
			return true
		}
	}
	return false
}

func (c *compiler) nameConst(s string) int32 {
	return c.chunk.AddConst(vmpackage.InternedString(s))
}

// globalName maps a top-level identifier to its shared-Env key. A name the
// module keys for itself (ownTop, privTop) takes that key. An import, a
// builtin, a reassignable export and the entry's own names stay bare.
func (c *compiler) globalName(name string) string {
	if key, own := c.ownTop[name]; own {
		return key
	}
	if c.privTop != nil && c.privTop[name] {
		return c.nsPrefix + name
	}
	return name
}

// typeIdentity is an OpIs or OpAs C operand: one past the const holding the
// Env key of the type annot names, or zero for a builtin or structural shape.
// The VM compares definitions under it, so two modules' Node stay apart.
func (c *compiler) typeIdentity(annot, base string) int32 {
	if builtinTypeShapes[base] || strings.HasPrefix(base, "obj{") {
		return 0
	}
	key := base
	if !strings.Contains(annot, `\`) {
		key = c.globalName(base)
	} else if at := strings.LastIndex(annot, `\`+base); at >= 0 {
		// The bare name holds whichever module exported it last.
		ns := strings.TrimPrefix(strings.TrimSpace(annot[:at]), "mut ")
		_, _, key = c.qualifiedType(ns, base)
	}
	return c.nameConst(key) + 1
}

// resolveProtocol returns the qualified name of the protocol annot names,
// whose runtime shape is base, and whether it names one. A protocol binds
// nothing at run time, so its module's qualifier is the only identity the VM
// can compare.
func (c *compiler) resolveProtocol(annot, base string) (string, bool) {
	if builtinTypeShapes[base] || strings.HasPrefix(base, "obj{") {
		return "", false
	}
	root := c
	for root.parent != nil {
		root = root.parent
	}
	var decl *ast.ObjectDecl
	if at := strings.LastIndex(annot, `\`+base); at >= 0 {
		ns := strings.TrimPrefix(strings.TrimSpace(annot[:at]), "mut ")
		decl, _, _ = c.qualifiedType(ns, base)
	} else if root.home.protocols[base] {
		return protocolName(root.home.qualifier, base), true
	} else {
		decl, _ = c.typeDecl(base)
	}
	if decl == nil || !decl.IsProtocol {
		return "", false
	}
	if home, imported := root.homes[decl]; imported {
		return protocolName(home.qualifier, base), true
	}
	return protocolName(root.home.qualifier, base), true
}

// conformance names each protocol of a conformance list as the VM matches it.
// A bare name that resolves to nothing is this module's own: an earlier chunk
// of the entry may have declared it.
func (c *compiler) conformance(names []string) []string {
	root := c
	for root.parent != nil {
		root = root.parent
	}
	qualified := make([]string, len(names))
	for i, name := range names {
		base := name[strings.LastIndexByte(name, '\\')+1:]
		switch resolved, ok := c.resolveProtocol(name, base); {
		case ok:
			qualified[i] = resolved
		case base == name:
			qualified[i] = protocolName(root.home.qualifier, name)
		default:
			qualified[i] = name
		}
	}
	return qualified
}

// emitTypeTest emits op, an OpIs or OpAs, for annot, whose runtime shape is
// base. A protocol is tested by declared conformance (IsProtocolBit); any
// other declared type by its definition (typeIdentity).
func (c *compiler) emitTypeTest(op vmpackage.OpCode, annot, base string, flag int32) {
	if name, ok := c.resolveProtocol(annot, base); ok {
		c.chunk.Emit(op, c.nameConst(name), flag|vmpackage.IsProtocolBit)
		return
	}
	test := c.chunk.Emit(op, c.nameConst(base), flag)
	c.chunk.Code[test].C = c.typeIdentity(annot, base)
}

// builtinTypeShapes are the bases vm.TypeShape reduces an annotation to that name
// no declared type.
var builtinTypeShapes = map[string]bool{
	"any": true, "null": true, "bool": true, "int": true, "double": true, "str": true,
	"list": true, "map": true, "fun": true, "rng": true, "pat": true, "ud": true,
}

// initModuleScope records the module's namespace and the set of its private
// top-level vars, funcs, objects and enums, so globalName can give them
// per-module Env keys. Only meaningful in SharedGlobals mode (where modules share
// one Env). A protocol is left out: it binds nothing at run time.
//
// A module with no `namespace` (the entry program) keeps bare keys, which host
// lookups and later REPL chunks resolve by name. The exception is a declaration
// named like something an import exports: exports bind bare too, so the entry's
// would replace the one the exporting module's own code reaches by that name.
// Names an earlier entry chunk qualified stay qualified (opts.EntryQualified).
func (c *compiler) initModuleScope(prog *ast.Program, opts CompileOptions) {
	var ns string
	for _, s := range prog.Stmts {
		if n, ok := s.(*ast.NamespaceStmt); ok {
			ns = n.Name
			break
		}
	}
	if opts.ModuleScope != "" {
		prefix := "\x00#" + opts.ModuleScope + "\x00"
		c.ownTop = map[string]string{}
		for _, s := range prog.Stmts {
			// A namespace already keys its module's privates.
			if name, private := topLevelPrivate(s); (private && ns == "") || ownedExport(s) {
				c.ownTop[name] = prefix + name
			}
		}
	}
	priv := map[string]bool{}
	if ns == "" {
		for name := range opts.EntryQualified {
			priv[name] = true
		}
		importedTypes := map[string]bool{}
		for _, n := range opts.ImportedTypes {
			switch d := n.(type) {
			case *ast.ObjectDecl:
				importedTypes[d.Name] = true
			case *ast.EnumDecl:
				importedTypes[d.Name] = true
			}
		}
		for _, s := range prog.Stmts {
			if name, private := topLevelPrivate(s); private && (opts.ImportedNames[name] || importedTypes[name]) {
				priv[name] = true
			}
		}
	} else {
		for _, s := range prog.Stmts {
			if name, private := topLevelPrivate(s); private {
				priv[name] = true
			}
		}
	}
	if len(priv) == 0 {
		return
	}
	c.nsPrefix = fmt.Sprintf("\x00%s\x00", ns)
	c.privTop = priv
}

// entryKeyPrefix is the nsPrefix of a namespace-less program, whose qualified
// names a session tracks (see Session.noteEntryQualified).
const entryKeyPrefix = "\x00\x00"

// ownedExport reports whether s exports a binding its module can keep a second
// key for. A reassignable var is left out: two keys would hold two values once
// either side assigned it. An extern and a protocol bind nothing here.
func ownedExport(s ast.Node) bool {
	switch d := s.(type) {
	case *ast.DeclStmt:
		return d.IsExported && d.IsConst
	case *ast.FunDecl:
		return d.IsExported && !d.IsExtern
	case *ast.ObjectDecl:
		return d.IsExported && !d.IsProtocol
	case *ast.EnumDecl:
		return d.IsExported
	}
	return false
}

// bindBare binds a top-level export its module keeps under its own key by its
// bare name as well, which is the name an importer and the host reach it by.
func (c *compiler) bindBare(name string, exported bool) {
	key, own := c.ownTop[name]
	if !exported || !own || c.parent != nil || c.depth > 0 {
		return
	}
	c.chunk.Emit(vmpackage.OpLoadName, c.nameConst(key), 0)
	c.chunk.Emit(vmpackage.OpDefName, c.nameConst(name), 0)
}

// topLevelPrivate names the non-exported top-level binding s declares, if any.
// An extern is left out: the host binds it under its bare name.
func topLevelPrivate(s ast.Node) (string, bool) {
	switch d := s.(type) {
	case *ast.DeclStmt:
		return d.Name, !d.IsExported
	case *ast.FunDecl:
		return d.Name, !d.IsExported && !d.IsExtern
	case *ast.ObjectDecl:
		return d.Name, !d.IsExported && !d.IsProtocol
	case *ast.EnumDecl:
		return d.Name, !d.IsExported
	}
	return "", false
}

// compileZdefDecl lowers a top-level `zdef("lib", "<decls>")` statement into
// module-global bindings for the symbols it declares (upstream Buzz zdef
// semantics; see zdef_decl.go). It evaluates the zdef call once into a private
// temp holding the handle map, then binds each declared name to handle[name].
// The symbols are exported so importing modules can call them by bare name.
func (c *compiler) compileZdefDecl(call *ast.CallExpr, names []string) error {
	// A struct declares a TYPE, so it gets a real object definition bound under its
	// name rather than the handle's {size, align, offsets} entry. Without this the
	// name resolves at run time to a map and `Data{...}` fails with "not an object
	// type", even though the checker and compiler both know the type statically.
	// The layout is still reachable through the handle and ffi\structLayout.
	structNames := map[string]bool{}
	for _, od := range zdefStructDecls(call) {
		structNames[od.Name] = true
		// No operand pushes: buildObjectDef pops METHODS and STATIC FIELDS, of which a
		// C struct has none, and pushes the definition. Pushing a null per field left
		// them stranded on the stack.
		declIdx := c.chunk.AddConst(vmpackage.ObjDeclValue(od))
		c.chunk.Emit(vmpackage.OpNewObject, declIdx, 0)
		c.chunk.Emit(vmpackage.OpDefName, c.nameConst(od.Name), 0)
		c.chunk.Exports = append(c.chunk.Exports, od.Name)
	}
	if err := c.compileExpr(call); err != nil { // → handle map on the stack
		return err
	}
	tmp := fmt.Sprintf("$zdef%d", c.zdefSeq)
	c.zdefSeq++
	c.chunk.Emit(vmpackage.OpDefName, c.nameConst(tmp), 0) // bind handle, pops it
	c.chunk.Private = append(c.chunk.Private, tmp)
	for _, name := range names {
		if structNames[name] {
			continue // already bound above, as a type
		}
		c.chunk.Emit(vmpackage.OpLoadName, c.nameConst(tmp), 0)   // push handle
		c.chunk.Emit(vmpackage.OpLoadConst, c.nameConst(name), 0) // push key
		c.chunk.Emit(vmpackage.OpGetIndex, 0, 0)                  // → handle[name]
		c.chunk.Emit(vmpackage.OpDefName, c.nameConst(name), 0)   // bind global
		c.chunk.Exports = append(c.chunk.Exports, name)
	}
	return nil
}

func (c *compiler) pushLoop(continueTarget int, isForeach bool, label string) {
	c.loops = append(c.loops, loopInfo{continueTarget: continueTarget, isForeach: isForeach, label: label})
}

// targetLoop resolves the loop a break/continue names: the innermost one for an
// empty label, else the nearest enclosing loop carrying that label. It returns
// the loop's index in c.loops so the caller can also see the loops nested inside
// it, whose iterator state has to come off the stack on the way out.
func (c *compiler) targetLoop(label string) int {
	if len(c.loops) == 0 {
		return -1
	}
	if label == "" {
		return len(c.loops) - 1
	}
	for i := len(c.loops) - 1; i >= 0; i-- {
		if c.loops[i].label == label {
			return i
		}
	}
	return -1
}

// popIterStates emits one OpPop per foreach in c.loops[from:to], discarding the
// iterator state each left on the stack. Jumping out of a foreach without this
// strands its state and desynchronizes every later stack offset.
func (c *compiler) popIterStates(from, to int) {
	for i := from; i < to; i++ {
		if c.loops[i].isForeach {
			c.chunk.Emit(vmpackage.OpPop, 0, 0)
		}
	}
}

func (c *compiler) popLoop() loopInfo {
	n := len(c.loops) - 1
	li := c.loops[n]
	c.loops = c.loops[:n]
	return li
}

func (c *compiler) currentLoop() *loopInfo {
	if len(c.loops) == 0 {
		return nil
	}
	return &c.loops[len(c.loops)-1]
}

func (c *compiler) patchBreaks(li loopInfo) {
	end := int32(c.chunk.Current())
	for _, idx := range li.breakPatch {
		c.chunk.Code[idx].A = end
	}
}

// breakOutsideLoop reports a break/continue that names no reachable loop: either
// there is no enclosing loop at all, or no enclosing loop carries the label.
func breakOutsideLoop(kw, label string) error {
	if label == "" {
		return fmt.Errorf("buzz: %s outside loop", kw)
	}
	return fmt.Errorf("buzz: %s %s: no enclosing loop is labeled %q", kw, label, label)
}

func (c *compiler) compileStmt(n ast.Node) error {
	if c.debugLines {
		c.chunk.CurLine = int32(ast.NodePos(n).Line)
	}
	switch v := n.(type) {
	case *ast.ImportStmt, *ast.NamespaceStmt:
		return nil

	case *ast.DeclStmt:
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		// Determine the slot's tracked type. An explicit primitive annotation is
		// authoritative: if the initializer is not statically that type, the value
		// may be an any-laundered mismatch, so assert it at runtime (OpCheckType)
		// before binding — that assertion is what lets later reads trust the type.
		// An unannotated decl simply inherits the initializer's static type.
		slotType := c.staticType(v.Value)
		if v.TypeAnnot != "" {
			if at := annotStyp(v.TypeAnnot); at != sUnknown {
				if slotType != at {
					c.chunk.Emit(vmpackage.OpCheckType, checkCode(at), 0)
				}
				slotType = at
			} else {
				slotType = sUnknown // compound/object annotation: not slot-tracked
			}
		}
		if v.Sized != 0 {
			c.emitSizedCheck(vmpackage.SizedKind(v.Sized), v.Value)
		}
		if c.useSlots || c.depth > 0 || c.promotable(v) {
			slot := c.defineLocal(v.Name)
			c.setSlotType(slot, slotType)
			if v.Sized != 0 {
				if c.sizedSlots == nil {
					c.sizedSlots = map[int32]vmpackage.SizedKind{}
				}
				c.sizedSlots[slot] = vmpackage.SizedKind(v.Sized)
			}
			if lit, ok := v.Value.(*ast.ObjectLit); ok {
				if decl, found := c.typeDecl(lit.TypeName); found {
					fields := make(map[string]int32, len(decl.Fields))
					for i, f := range decl.Fields {
						fields[f.Name] = int32(i)
					}
					c.setSlotObjFields(slot, fields)
				}
			}
			c.emitSetLocal(slot)
		} else {
			c.chunk.Emit(vmpackage.OpDefName, c.nameConst(c.globalName(v.Name)), 0)
			c.bindBare(v.Name, v.IsExported)
			if v.IsExported {
				c.chunk.Exports = append(c.chunk.Exports, v.Name)
			} else {
				// Non-exported Env binding (a captured var or a non-exported
				// function): stays live for this module's own code, but a flat
				// importer hides it (exports-only visibility). See Chunk.Private.
				c.chunk.Private = append(c.chunk.Private, v.Name)
			}
		}
		return nil

	case *ast.AssignStmt:
		return c.compileAssign(v)

	case *ast.ReturnStmt:
		if v.Value == nil {
			c.chunk.Emit(vmpackage.OpReturnNull, 0, 0)
			return nil
		}
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpReturn, 0, 0)
		return nil

	case *ast.ExprStmt:
		// A top-level `zdef("lib", "<decls>")` declares its symbols as module
		// globals (upstream Buzz semantics), rather than evaluating to a discarded
		// handle. Only at module top level — inside a function it stays an ordinary
		// expression returning the handle. The symbols bind as Env globals
		// (OpDefName), reachable by bare name in both compile modes.
		if c.depth == 0 {
			if call, names, ok := zdefDeclNames(v.Expr); ok {
				// Register each struct as a type BEFORE lowering the call, so an
				// object literal later in the file resolves through c.typeDecls the
				// same way a hand-written `object` does.
				for _, od := range zdefStructDecls(v.Expr) {
					c.declareType(od)
					if c.foreignStructs == nil {
						c.foreignStructs = map[string]bool{}
					}
					c.foreignStructs[od.Name] = true
				}
				return c.compileZdefDecl(call, names)
			}
		}
		if err := c.compileExpr(v.Expr); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpPop, 0, 0)
		return nil

	case *ast.BlockStmt:
		c.enterBlock()
		for _, s := range v.Stmts {
			if err := c.compileStmt(s); err != nil {
				return err
			}
		}
		c.exitBlock()
		return nil

	case *ast.IfStmt:
		return c.compileIf(v)

	case *ast.WhileStmt:
		return c.compileWhile(v)

	case *ast.DoStmt:
		return c.compileDoUntil(v)

	case *ast.ForStmt:
		return c.compileForLoop(v)

	case *ast.ForEachStmt:
		return c.compileForEach(v)

	case *ast.OutStmt:
		if len(c.blockExprs) == 0 {
			return fmt.Errorf("buzz: out outside a from block")
		}
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		top := len(c.blockExprs) - 1
		c.blockExprs[top] = append(c.blockExprs[top], c.chunk.EmitJump(vmpackage.OpJump))
		return nil

	case *ast.BreakStmt:
		target := c.targetLoop(v.Label)
		if target < 0 {
			return breakOutsideLoop("break", v.Label)
		}
		// Leaving the target loop leaves every foreach from here up to and
		// including it, so each of their iterator states is discarded.
		c.popIterStates(target, len(c.loops))
		idx := c.chunk.EmitJump(vmpackage.OpJump)
		c.loops[target].breakPatch = append(c.loops[target].breakPatch, idx)
		return nil

	case *ast.ContinueStmt:
		target := c.targetLoop(v.Label)
		if target < 0 {
			return breakOutsideLoop("continue", v.Label)
		}
		// The target loop is re-entered, not left: only the loops nested inside it
		// are exited, so its own iterator state stays on the stack.
		c.popIterStates(target+1, len(c.loops))
		if t := c.loops[target].continueTarget; t >= 0 {
			c.chunk.Emit(vmpackage.OpJump, int32(t), 0)
		} else {
			idx := c.chunk.EmitJump(vmpackage.OpJump)
			c.loops[target].continuePatch = append(c.loops[target].continuePatch, idx)
		}
		return nil

	case *ast.FunDecl:
		// An extern declaration emits NOTHING: it declares a signature the checker
		// consumes, and the implementation is whatever the host already bound to
		// that name. Emitting a closure here would shadow the native function with
		// an empty one, which is the opposite of the point.
		if v.IsExtern {
			return nil
		}
		idx, err := c.compileFunChunk(v.Name, v.Doc, v.Params, v.Body.Stmts)
		if err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpNewClosure, idx, 0)
		if c.useSlots || c.depth > 0 {
			slot := c.defineLocal(v.Name)
			c.emitSetLocal(slot)
		} else {
			c.chunk.Emit(vmpackage.OpDefName, c.nameConst(c.globalName(v.Name)), 0)
			c.bindBare(v.Name, v.IsExported)
			if v.IsExported {
				c.chunk.Exports = append(c.chunk.Exports, v.Name)
			} else {
				// Non-exported Env binding (a captured var or a non-exported
				// function): stays live for this module's own code, but a flat
				// importer hides it (exports-only visibility). See Chunk.Private.
				c.chunk.Private = append(c.chunk.Private, v.Name)
			}
		}
		return nil

	case *ast.TestDecl:
		return c.compileTestDecl(v)

	case *ast.ObjectDecl:
		if v.IsProtocol {
			// A protocol has no runtime representation: its members are signatures with
			// no bodies, and a call through a protocol-typed value is ordinary dynamic
			// dispatch on whichever object is actually there. Emitting a def would build
			// method entries with nil bodies for something nothing can instantiate.
			return nil
		}
		return c.compileObjectDecl(v)

	case *ast.EnumDecl:
		return c.compileEnumDecl(v)

	case *ast.TryStmt:
		return c.compileTryCatch(v)

	case *ast.ThrowStmt:
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpThrow, 0, 0)
		return nil

	// yield is an expression; if reached here as a statement it was wrapped in ExprStmt.
	// Fall through to default error to catch unexpected direct usage.

	default:
		return fmt.Errorf("buzz: compile: unknown statement %T", n)
	}
}

func (c *compiler) compileAssign(v *ast.AssignStmt) error {
	switch t := v.Target.(type) {
	case *ast.IdentExpr:
		if done, err := c.compileAccumulate(v); done || err != nil {
			return err
		}
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		// `_` is the discard target: evaluate the value (for its side effects, e.g.
		// `_ = yield x`) and drop it. It binds no name, so this is valid anywhere,
		// not only where `_` happens to be a loop variable.
		if t.Name == "_" {
			c.chunk.Emit(vmpackage.OpPop, 0, 0)
			return nil
		}
		if slot := c.resolveLocal(t.Name); slot >= 0 {
			// Preserve the slot's tracked type across reassignment: if the slot is a
			// tracked primitive and the new value is not statically that type, assert
			// it (OpCheckType) so the invariant "this slot always holds T" still holds
			// and downstream reads stay sound.
			if st := c.slotType(slot); st != sUnknown && c.staticType(v.Value) != st {
				c.chunk.Emit(vmpackage.OpCheckType, checkCode(st), 0)
			}
			if k := c.sizedSlots[slot]; k != 0 {
				c.emitSizedCheck(k, v.Value)
			}
			c.clearSlotObjFields(slot)
			c.emitSetLocal(slot)
			return nil
		}
		if c.useSlots {
			if uv := c.resolveUpvalue(t.Name); uv >= 0 {
				c.chunk.Emit(vmpackage.OpSetUpvalue, uv, 0)
				return nil
			}
		}
		// OpStoreName consumes its operand (see the handler in vm.go); no
		// trailing OpPop, mirroring OpSetLocal.
		c.chunk.Emit(vmpackage.OpStoreName, c.nameConst(c.globalName(t.Name)), 0)
		return nil
	case *ast.MemberExpr:
		if idx, ok := c.thisFieldIndex(t.Object, t.Name); ok {
			c.chunk.Emit(vmpackage.OpLoadThis, 0, 0)
			if err := c.compileExpr(v.Value); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpSetField, idx, c.nameConst(t.Name))
			return nil
		}
		if idx, ok := c.localObjFieldIndex(t.Object, t.Name); ok {
			if err := c.compileExpr(t.Object); err != nil {
				return err
			}
			if err := c.compileExpr(v.Value); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpSetField, idx, c.nameConst(t.Name))
			return nil
		}
		if err := c.compileExpr(t.Object); err != nil {
			return err
		}
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpSetMember, c.nameConst(t.Name), 0)
		return nil
	case *ast.IndexExpr:
		if err := c.compileExpr(t.Object); err != nil {
			return err
		}
		if err := c.compileExpr(t.Index); err != nil {
			return err
		}
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpSetIndex, 0, 0)
		return nil
	default:
		return fmt.Errorf("buzz: invalid assignment target %T", v.Target)
	}
}

func (c *compiler) compileIf(v *ast.IfStmt) error {
	if v.BindName != "" {
		return c.compileIfLet(v)
	}
	if err := c.compileExpr(v.Cond); err != nil {
		return err
	}
	jf := c.chunk.EmitJump(vmpackage.OpJumpFalse)
	c.enterBlock()
	for _, s := range v.Then.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	if v.Else == nil {
		c.chunk.PatchJump(jf)
		return nil
	}
	jmp := c.chunk.EmitJump(vmpackage.OpJump)
	c.chunk.PatchJump(jf)
	if err := c.compileStmt(v.Else); err != nil {
		return err
	}
	c.chunk.PatchJump(jmp)
	return nil
}

// compileIfLet lowers optional-call narrowing `if (opt -> name) { Then } else { Else }`.
// OpJumpIfNull splits on the evaluated optional: non-null keeps the value on the
// stack and jumps into Then (where it is bound to name in a fresh block scope);
// null pops the value and falls through to Else. Mirrors the foreach loop-var
// binding: the value on the stack top is stored into name's slot via OpSetLocal.
func (c *compiler) compileIfLet(v *ast.IfStmt) error {
	if err := c.compileExpr(v.Cond); err != nil {
		return err
	}
	jThen := c.chunk.EmitJump(vmpackage.OpJumpIfNull) // non-null: jump to Then (value kept)
	jElse := c.chunk.EmitJump(vmpackage.OpJump)       // null fell through: jump to Else
	c.chunk.PatchJump(jThen)                          // Then starts here
	c.enterBlock()
	slot := c.defineLocal(v.BindName)
	c.emitSetLocal(slot) // bind name = opt (pops the value)
	for _, s := range v.Then.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	if v.Else == nil {
		c.chunk.PatchJump(jElse)
		return nil
	}
	jEnd := c.chunk.EmitJump(vmpackage.OpJump)
	c.chunk.PatchJump(jElse)
	if err := c.compileStmt(v.Else); err != nil {
		return err
	}
	c.chunk.PatchJump(jEnd)
	return nil
}

func (c *compiler) compileWhile(v *ast.WhileStmt) error {
	top := c.chunk.Current()
	c.pushLoop(top, false, v.Label)
	if err := c.compileExpr(v.Cond); err != nil {
		return err
	}
	jf := c.chunk.EmitJump(vmpackage.OpJumpFalse)
	c.enterBlock()
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	c.chunk.Emit(vmpackage.OpJump, int32(top), 0)
	c.chunk.PatchJump(jf)
	li := c.popLoop()
	c.patchBreaks(li)
	return nil
}

func (c *compiler) compileDoUntil(v *ast.DoStmt) error {
	top := c.chunk.Current()
	c.pushLoop(top, false, "")
	c.enterBlock()
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	// Patch any pending continue jumps to the condition check.
	li := c.currentLoop()
	li.continueTarget = c.chunk.Current()
	target := int32(li.continueTarget)
	for _, idx := range li.continuePatch {
		c.chunk.Code[idx].A = target
	}
	if err := c.compileExpr(v.Cond); err != nil {
		return err
	}
	// Jump back to top if condition is false (until = repeat while NOT true).
	c.chunk.Emit(vmpackage.OpJumpFalse, int32(top), 0)
	popped := c.popLoop()
	c.patchBreaks(popped)
	return nil
}

// compileBlockExpr lowers `from { ... }` inline rather than as a called closure:
// the body's statements run in the enclosing frame, and each `out` pushes its
// value and jumps to the end. Falling off the end without an out yields null.
//
// Statements leave the stack balanced, so the only value live at an out is the
// one it just pushed, which is what makes jumping straight out safe.
func (c *compiler) compileBlockExpr(v *ast.BlockExpr) error {
	c.blockExprs = append(c.blockExprs, nil)
	c.enterBlock()
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
	outs := c.blockExprs[len(c.blockExprs)-1]
	c.blockExprs = c.blockExprs[:len(c.blockExprs)-1]
	for _, idx := range outs {
		c.chunk.PatchJump(idx)
	}
	return nil
}

// compileMatchExpr lowers `match (subject) { conds -> body, ... }` into a linear
// chain of tests.
//
// The subject is evaluated ONCE into a temp local and re-read for each condition.
// That is required, not an optimisation: `match (next())` must not advance an
// iterator per arm, and match.buzz's dynamic-condition test depends on the subject
// being one fixed value while the conditions are re-evaluated in order.
//
// Every arm leaves exactly one value on the stack, so both source forms compile the
// same way: a block body pushes null (compileMatchBody), and the statement form is
// an ExprStmt that discards whatever the match produced. Falling off the last arm
// with no `else` yields null.
func (c *compiler) compileMatchExpr(v *ast.MatchExpr) error {
	if err := c.compileExpr(v.Subject); err != nil {
		return err
	}
	c.enterBlock()
	// An empty name is unreachable from source, so nothing can resolve to the temp.
	slot := c.defineLocal("")
	c.emitSetLocal(slot)

	var done []int
	for _, br := range v.Branches {
		if len(br.Conds) == 0 {
			// `else` is unconditional, so nothing after it can run.
			if err := c.compileMatchBody(br.Body); err != nil {
				return err
			}
			done = append(done, c.chunk.EmitJump(vmpackage.OpJump))
			break
		}
		var hit []int
		for _, cond := range br.Conds {
			c.emitGetLocal(slot, 0)
			if err := c.compileExpr(cond); err != nil {
				return err
			}
			test := c.chunk.Emit(vmpackage.OpMatchTest, 0, 0)
			if te, isType := cond.(*ast.TypeExpr); isType {
				base, _ := vmpackage.TypeShape(te.Annot)
				if name, ok := c.resolveProtocol(te.Annot, base); ok {
					c.chunk.Code[test].A = c.nameConst(name)
					c.chunk.Code[test].B = vmpackage.IsProtocolBit
				} else {
					c.chunk.Code[test].C = c.typeIdentity(te.Annot, base)
				}
			}
			hit = append(hit, c.chunk.EmitJump(vmpackage.OpJumpTrue))
		}
		skip := c.chunk.EmitJump(vmpackage.OpJump)
		for _, h := range hit {
			c.chunk.PatchJump(h)
		}
		if err := c.compileMatchBody(br.Body); err != nil {
			return err
		}
		done = append(done, c.chunk.EmitJump(vmpackage.OpJump))
		c.chunk.PatchJump(skip)
	}
	// Reached only when no arm matched; dead when an `else` is present.
	c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
	for _, j := range done {
		c.chunk.PatchJump(j)
	}
	c.exitBlock()
	return nil
}

// compileMatchBody compiles one arm's body so it leaves exactly one value. A
// `-> { ... }` block runs its statements in a sibling scope and yields null, which
// is the same shape compileBlockExpr uses.
func (c *compiler) compileMatchBody(body ast.Node) error {
	blk, isBlock := body.(*ast.BlockStmt)
	if !isBlock {
		return c.compileExpr(body)
	}
	c.enterBlock()
	for _, s := range blk.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
	return nil
}

func (c *compiler) compileTryCatch(v *ast.TryStmt) error {
	// Emit TryBegin with a placeholder for the catch IP.
	tryBeginIdx := c.chunk.EmitJump(vmpackage.OpTryBegin)

	// Compile the try body.
	c.enterBlock()
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()

	// End of try body: pop catch context and jump over catch handler.
	c.chunk.Emit(vmpackage.OpTryEnd, 0, 0)
	skipCatchIdx := c.chunk.EmitJump(vmpackage.OpJump)

	// Patch TryBegin to point here (the catch handler).
	c.chunk.PatchJump(tryBeginIdx)

	// The thrown error is on the stack. Park it in a slot of its own so each
	// clause can type-test it without consuming it, then run the first clause
	// whose declared type it satisfies.
	c.enterBlock()
	errSlot := c.defineLocal("<caught>")
	c.emitSetLocal(errSlot)

	var clauseEnds []int
	for _, cl := range v.Catches {
		nextClause := -1
		if cl.TypeName != "" {
			base, nullable := vmpackage.TypeShape(cl.TypeName)
			c.emitGetLocal(errSlot, 0)
			c.emitTypeTest(vmpackage.OpIs, cl.TypeName, base, boolOperand(nullable))
			nextClause = c.chunk.EmitJump(vmpackage.OpJumpFalse)
		}
		c.enterBlock()
		c.emitGetLocal(errSlot, 0)
		c.emitSetLocal(c.defineLocal(cl.ErrName))
		for _, s := range cl.Body.Stmts {
			if err := c.compileStmt(s); err != nil {
				return err
			}
		}
		c.exitBlock()
		clauseEnds = append(clauseEnds, c.chunk.EmitJump(vmpackage.OpJump))
		if nextClause >= 0 {
			c.chunk.PatchJump(nextClause)
		}
	}
	// No clause matched its type: rethrow, so the error reaches an enclosing
	// handler instead of being swallowed by a try that did not claim it.
	c.emitGetLocal(errSlot, 0)
	c.chunk.Emit(vmpackage.OpThrow, 0, 0)
	for _, idx := range clauseEnds {
		c.chunk.PatchJump(idx)
	}
	c.exitBlock()

	// Patch the jump-over-catch to here.
	c.chunk.PatchJump(skipCatchIdx)
	return nil
}

// compileCatchExpr compiles `expr catch default` (inline catch): expr runs under
// a try handler; if it throws, the handler discards the error and the expression
// evaluates to default. Mirrors compileTryCatch's jump discipline, but leaves
// exactly one value on the stack. The throw machinery truncates the stack to the
// depth recorded at OpTryBegin and pushes the error, so the handler pops that
// error before evaluating the default — both paths net +1 on the stack.
func (c *compiler) compileCatchExpr(v *ast.CatchExpr) error {
	tryBeginIdx := c.chunk.EmitJump(vmpackage.OpTryBegin)
	if err := c.compileExpr(v.Expr); err != nil {
		return err
	}
	c.chunk.Emit(vmpackage.OpTryEnd, 0, 0)
	skipIdx := c.chunk.EmitJump(vmpackage.OpJump)

	c.chunk.PatchJump(tryBeginIdx)
	c.chunk.Emit(vmpackage.OpPop, 0, 0) // discard the thrown error value
	if err := c.compileExpr(v.Default); err != nil {
		return err
	}
	c.chunk.PatchJump(skipIdx)
	return nil
}

func (c *compiler) compileForLoop(v *ast.ForStmt) error {
	// outer block scopes the init variable
	c.enterBlock()
	for _, init := range v.Init {
		if err := c.compileStmt(init); err != nil {
			return err
		}
	}
	top := c.chunk.Current()
	var jf int
	hasCond := v.Cond != nil
	if hasCond {
		if err := c.compileExpr(v.Cond); err != nil {
			return err
		}
		jf = c.chunk.EmitJump(vmpackage.OpJumpFalse)
	}
	c.pushLoop(-1, false, v.Label)
	c.enterBlock()
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	li := c.currentLoop()
	li.continueTarget = c.chunk.Current()
	target := int32(li.continueTarget)
	for _, idx := range li.continuePatch {
		c.chunk.Code[idx].A = target
	}
	for _, post := range v.Post {
		if err := c.compileStmt(post); err != nil {
			return err
		}
	}
	c.chunk.Emit(vmpackage.OpJump, int32(top), 0)
	popped := c.popLoop()
	if hasCond {
		c.chunk.PatchJump(jf)
	}
	c.patchBreaks(popped)
	c.exitBlock()
	return nil
}

func (c *compiler) compileForEach(v *ast.ForEachStmt) error {
	if err := c.compileExpr(v.Iter); err != nil {
		return err
	}
	c.chunk.Emit(vmpackage.OpIterInit, 0, 0)

	var keyB int32
	if v.KeyName != "" {
		keyB = 1
	}

	// Always slot-based: iteration variables are always block-local and never
	// cross-chunk visible, so slots are correct in both slot and SharedGlobals mode.
	top := c.chunk.Current()
	jdone := c.chunk.Emit(vmpackage.OpIterNext, 0, keyB)
	c.pushLoop(top, true, v.Label)
	c.enterBlock()
	// OpIterNext (not done) pushes: [key?,] val (val on top)
	valSlot := c.defineLocal(v.ValName)
	c.emitSetLocal(valSlot)
	if v.KeyName != "" {
		keySlot := c.defineLocal(v.KeyName)
		c.emitSetLocal(keySlot)
	}
	for _, s := range v.Body.Stmts {
		if err := c.compileStmt(s); err != nil {
			return err
		}
	}
	c.exitBlock()
	c.chunk.Emit(vmpackage.OpJump, int32(top), 0)
	c.chunk.Code[jdone].A = int32(c.chunk.Current())
	li := c.popLoop()
	c.patchBreaks(li)
	return nil
}

func (c *compiler) compileFunChunk(name, doc string, params []string, stmts []ast.Node) (int32, error) {
	return c.compileFunChunkThis(name, doc, params, stmts, nil)
}

// compileTestDecl lowers `test "name" { body }` to a call that registers the body
// (compiled as a zero-arg closure) with the session's test runner:
//
//	testRegistrarName("name", fun() { body });
//
// Registration is cheap and side-effect-free; the body runs only when the runner
// (buzz --test → Session.Tests) invokes the closure, so a normal run never
// executes a test block. The registrar is bound in the session env under a name
// no user identifier can spell, so it never collides and the checker — which runs
// on the AST before this lowering — never sees the synthetic reference.
func (c *compiler) compileTestDecl(v *ast.TestDecl) error {
	c.chunk.Emit(vmpackage.OpLoadName, c.nameConst(testRegistrarName), 0)
	c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(v.Name)), 0)
	idx, err := c.compileFunChunk("test "+v.Name, "", nil, v.Body.Stmts)
	if err != nil {
		return err
	}
	c.chunk.Emit(vmpackage.OpNewClosure, idx, 0)
	c.chunk.Emit(vmpackage.OpCall, 2, 0)
	c.chunk.Emit(vmpackage.OpPop, 0, 0)
	return nil
}

// compileFunChunkThis compiles a function/method body. thisFields is non-nil only
// for an object method's direct body, enabling this.field slot access there.
func (c *compiler) compileFunChunkThis(name, doc string, params []string, stmts []ast.Node, thisFields map[string]int32) (int32, error) {
	fc := &compiler{
		chunk: &vmpackage.Chunk{
			Name:       name,
			Doc:        doc,
			Params:     params,
			SourceFile: c.chunk.SourceFile,
		},
		parent:     c,
		useSlots:   true,
		debugLines: c.debugLines,
		thisFields: thisFields,
		// Inherit the module's private-global mangling so a reference to a private
		// top-level name inside this function resolves to the same Env key as its
		// definition (see compiler.nsPrefix).
		nsPrefix: c.nsPrefix,
		privTop:  c.privTop,
		ownTop:   c.ownTop,
	}
	if c.debugLines {
		fc.chunk.Lines = []int32{} // non-nil: record a line per instruction
	}
	// Alongside typeDecls: a foreign struct's instances are mutable, and a `test`
	// block or any nested function compiles through its own compiler, which would
	// otherwise construct an immutable one.
	for k := range c.foreignStructs {
		if fc.foreignStructs == nil {
			fc.foreignStructs = map[string]bool{}
		}
		fc.foreignStructs[k] = true
	}
	// Which of this function's locals a nested closure may capture, computed BEFORE
	// any of the body is emitted. topLevelKeepEnv is the same scan (every name used
	// inside a nested function body), applied here to one function's statements.
	fc.capturedLocals = map[string]bool{}
	for _, st := range stmts {
		collectFuncRefs(st, false, fc.capturedLocals)
	}
	fc.accum = accumulators(stmts)
	// pre-assign param slots 0..numParams-1
	for _, p := range params {
		fc.defineLocal(p)
	}
	for _, s := range stmts {
		if err := fc.compileStmt(s); err != nil {
			return 0, err
		}
	}
	fc.chunk.Emit(vmpackage.OpReturnNull, 0, 0)
	fc.chunk.LocalCount = int(fc.nextSlot)
	fc.chunk.UpvalInfos = make([]vmpackage.UpvalInfo, len(fc.upvals))
	for i, u := range fc.upvals {
		fc.chunk.UpvalInfos[i] = vmpackage.UpvalInfo{IsLocal: u.isLocal, Index: u.index}
	}
	return c.chunk.AddFun(fc.chunk), nil
}

// thisFieldIndex returns the decl-order field index for `obj.name` when obj is
// the `this` identifier inside a method body whose object fields are tracked,
// and ok=false otherwise (the caller then emits the name-based member path).
func (c *compiler) thisFieldIndex(obj ast.Node, name string) (int32, bool) {
	if c.thisFields == nil {
		return 0, false
	}
	if id, ok := obj.(*ast.IdentExpr); !ok || id.Name != "this" {
		return 0, false
	}
	idx, ok := c.thisFields[name]
	return idx, ok
}

func (c *compiler) compileObjectDecl(v *ast.ObjectDecl) error {
	// Field name → declaration index, so a method body can resolve this.field to a
	// fixed slot (instances store fields in this order; see buildObjectVal).
	thisFields := make(map[string]int32, len(v.Fields))
	for i, f := range v.Fields {
		thisFields[f.Name] = int32(i)
	}
	emitted := 0
	for _, m := range v.Methods {
		// An extern method emits NOTHING, for the same reason a top-level extern does:
		// it declares a signature the checker consumes, and the implementation is
		// whatever the host already bound onto this object at run time. Emitting a
		// closure would shadow that native member with an empty one.
		if m.IsExtern {
			continue
		}
		emitted++
		// A static method has no receiver, so it compiles without this-field access.
		tf := thisFields
		if m.IsStatic {
			tf = nil
		}
		idx, err := c.compileFunChunkThis(fmt.Sprintf("%s.%s", v.Name, m.Name), m.Doc, m.Params, m.Body.Stmts, tf)
		if err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpLoadConst, c.nameConst(m.Name), 0)
		c.chunk.Emit(vmpackage.OpNewClosure, idx, 0)
	}
	// Static-field defaults are emitted as (name, value) pairs the same way an
	// instance literal emits its fields, because buildObjectDef, like
	// buildObjectVal, evaluates nothing itself: whatever the type-level state
	// starts as has to arrive on the stack. They follow the methods so the def
	// builder can pop them first.
	for _, f := range v.StaticFields {
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(f.Name)), 0)
		if f.Default != nil {
			if err := c.compileExpr(f.Default); err != nil {
				return err
			}
		} else {
			c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
		}
	}
	// A default that names something (`Shade.light`) must resolve where the type
	// is declared, so it also rides on the def as a hidden static thunk compiled
	// here; a qualified literal in an importing module calls it (compileObjectLit).
	// A thunk, not a value, so a type declared above the enum it names still loads.
	scoped := 0
	for _, f := range v.Fields {
		if !namesSomething(f.Default) {
			continue
		}
		idx, err := c.compileFunChunk(fmt.Sprintf("%s.%s", v.Name, f.Name), "", nil, []ast.Node{&ast.ReturnStmt{Pos: ast.NodePos(f.Default), Value: f.Default}})
		if err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(defaultMember(f.Name))), 0)
		c.chunk.Emit(vmpackage.OpNewClosure, idx, 0)
		scoped++
	}
	c.declareType(v)
	nameIdx := c.nameConst(c.globalName(v.Name))
	decl := v
	if len(v.Conforms) > 0 {
		// The VM cannot tell which module a conformance entry means, so the
		// declaration it reads carries each one already qualified.
		resolved := *v
		resolved.Conforms = c.conformance(v.Conforms)
		decl = &resolved
	}
	// Store the ObjectDecl as a const so the VM can access field info.
	declIdx := c.chunk.AddConst(vmpackage.ObjDeclValue(decl))
	newObj := c.chunk.Emit(vmpackage.OpNewObject, declIdx, int32(emitted))
	// A and B are both spoken for (decl const, method count), so the static-field
	// count rides in C rather than sharing B with the method count: B's high bits
	// already carry InstrMutBit on this opcode's literal path, and a second packed
	// count there would add a masking rule for every reader of that operand.
	c.chunk.Code[newObj].C = int32(len(v.StaticFields) + scoped)
	c.chunk.Emit(vmpackage.OpDefName, nameIdx, 0)
	c.bindBare(v.Name, v.IsExported)
	if c.depth == 0 {
		if v.IsExported {
			c.chunk.Exports = append(c.chunk.Exports, v.Name)
		} else {
			c.chunk.Private = append(c.chunk.Private, v.Name)
		}
	}
	return nil
}

// enumCaseValues resolves each case's `.value`. An explicit `= literal` wins;
// otherwise a str-backed enum takes the case name and any other enum takes the
// case's ordinal. Only literals are accepted, matching upstream: the values are
// baked into the enum's constant, so there is no frame to evaluate them in.
func enumCaseValues(v *ast.EnumDecl) ([]vmpackage.Value, error) {
	out := make([]vmpackage.Value, len(v.Cases))
	for i, name := range v.Cases {
		var explicit ast.Node
		if i < len(v.Values) {
			explicit = v.Values[i]
		}
		switch lit := explicit.(type) {
		case nil:
			if v.Backing == "str" {
				out[i] = vmpackage.InternedString(name)
			} else {
				out[i] = vmpackage.IntValue(int64(i))
			}
		case *ast.IntLit:
			out[i] = vmpackage.IntValue(lit.Val)
		case *ast.FloatLit:
			out[i] = vmpackage.FloatValue(lit.Val)
		case *ast.StringLit:
			out[i] = vmpackage.InternedString(lit.Val)
		case *ast.BoolLit:
			out[i] = vmpackage.BoolValue(lit.Val)
		default:
			pos := ast.NodePos(explicit)
			return nil, fmt.Errorf("buzz: line %d:%d: enum case %s.%s value must be a literal", pos.Line, pos.Col, v.Name, name)
		}
	}
	return out, nil
}

func (c *compiler) compileEnumDecl(v *ast.EnumDecl) error {
	values, err := enumCaseValues(v)
	if err != nil {
		return err
	}
	idx := c.chunk.AddConst(vmpackage.EnumDefValue(v.Name, v.Cases, values))
	c.chunk.Emit(vmpackage.OpLoadConst, idx, 0)
	c.chunk.Emit(vmpackage.OpDefName, c.nameConst(c.globalName(v.Name)), 0)
	c.bindBare(v.Name, v.IsExported)
	if c.depth == 0 {
		if v.IsExported {
			c.chunk.Exports = append(c.chunk.Exports, v.Name)
		} else {
			c.chunk.Private = append(c.chunk.Private, v.Name)
		}
	}
	return nil
}

func (c *compiler) compileExpr(n ast.Node) error {
	if c.debugLines {
		c.chunk.CurLine = int32(ast.NodePos(n).Line)
	}
	switch v := n.(type) {
	case *ast.NullLit:
		c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
	case *ast.BoolLit:
		if v.Val {
			c.chunk.Emit(vmpackage.OpLoadTrue, 0, 0)
		} else {
			c.chunk.Emit(vmpackage.OpLoadFalse, 0, 0)
		}
	case *ast.IntLit:
		if v.Sized != 0 {
			c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.SizedValue(vmpackage.SizedKind(v.Sized), uint64(v.Val))), 0)
			return nil
		}
		if uint64(v.Val) >= 1<<47 {
			return fmt.Errorf("buzz: line %d:%d: int overflow: %d does not fit a 48-bit int", v.Line, v.Col, uint64(v.Val))
		}
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.IntValue(v.Val)), 0)
	case *ast.FloatLit:
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.FloatValue(v.Val)), 0)
	case *ast.StringLit:
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(v.Val)), 0)
	case *ast.TypeExpr:
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.TypeValue(typeConstName(v.Resolved, v.Annot))), 0)
	case *ast.TypeOfExpr:
		// The operand is deliberately NOT compiled: typeof is static, so its value
		// is irrelevant and evaluating it would run side effects upstream does not.
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.TypeValue(typeConstName(v.Resolved, "any"))), 0)
	case *ast.PatLit:
		// Compile the regex once, at compile time, so a malformed pattern is a
		// compile error and the value lives in the const pool (no per-eval recompile,
		// no new Exec opcode).
		pv, err := vmpackage.PatValue(v.Pattern)
		if err != nil {
			return fmt.Errorf("buzz: line %d:%d: %w", v.Line, v.Col, err)
		}
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(pv), 0)
	case *ast.InterpExpr:
		return c.compileInterp(v)
	case *ast.IdentExpr:
		// `this` is the bound receiver: it lives in frame.this (set per call from
		// the method's funObj.This), never in a local slot, upvalue, or Env. Emit
		// the dedicated OpLoadThis so a method body reads it with one field load
		// and the call site allocates no Env for it. The checker governs where
		// `this` is legal; outside a method frame.this is Null.
		if v.Name == "this" {
			c.chunk.Emit(vmpackage.OpLoadThis, 0, 0)
			return nil
		}
		if slot := c.resolveLocal(v.Name); slot >= 0 {
			// B carries the slot's static type so FusePeephole can emit a
			// "both-int proven" flag in fused superinstructions, skipping the
			// per-dispatch tag check. Only the four primitive styps are encoded;
			// sUnknown (=0) means "no guarantee" and the flag won't be set.
			// Limitation: valid only for slot-based locals — upvalues, globals,
			// params, call/member/index results stay sUnknown (B=0). Sound because
			// OpCheckType is emitted wherever an any-typed value enters a typed slot.
			c.emitGetLocal(slot, int32(c.slotType(slot)))
			return nil
		}
		if c.useSlots {
			if uv := c.resolveUpvalue(v.Name); uv >= 0 {
				c.chunk.Emit(vmpackage.OpGetUpvalue, uv, 0)
				return nil
			}
		}
		c.chunk.Emit(vmpackage.OpLoadName, c.nameConst(c.globalName(v.Name)), 0)
	case *ast.BinaryExpr:
		return c.compileBinary(v)
	case *ast.UnaryExpr:
		return c.compileUnary(v)
	case *ast.CallExpr:
		if v.Convert != 0 && len(v.Args) == 1 {
			if err := c.compileExpr(v.Args[0]); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpSizedConv, int32(v.Convert), int32(vmpackage.ConvWrap))
			return nil
		}
		return c.compileCall(v)
	case *ast.MemberExpr:
		if v.OptionalRecv {
			return c.compileOptionalHop(v.Object, func() error {
				c.chunk.Emit(vmpackage.OpGetMember, c.nameConst(v.Name), 0)
				return nil
			})
		}
		if idx, ok := c.thisFieldIndex(v.Object, v.Name); ok {
			c.chunk.Emit(vmpackage.OpLoadThis, 0, 0)
			c.chunk.Emit(vmpackage.OpGetField, idx, c.nameConst(v.Name))
		} else if idx, ok := c.localObjFieldIndex(v.Object, v.Name); ok {
			if err := c.compileExpr(v.Object); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpGetField, idx, c.nameConst(v.Name))
		} else {
			if err := c.compileExpr(v.Object); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpGetMember, c.nameConst(v.Name), 0)
		}
	case *ast.IndexExpr:
		// A=1 selects the checked subscript (out-of-bounds → null); A=0 errors.
		var opt int32
		if v.Optional {
			opt = 1
		}
		emitIndex := func() error {
			if err := c.compileExpr(v.Index); err != nil {
				return err
			}
			c.chunk.Emit(vmpackage.OpGetIndex, opt, 0)
			return nil
		}
		if v.OptionalRecv {
			return c.compileOptionalHop(v.Object, emitIndex)
		}
		if err := c.compileExpr(v.Object); err != nil {
			return err
		}
		return emitIndex()
	case *ast.BlockExpr:
		return c.compileBlockExpr(v)
	case *ast.IfExpr:
		if err := c.compileExpr(v.Cond); err != nil {
			return err
		}
		jElse := c.chunk.EmitJump(vmpackage.OpJumpFalse)
		if err := c.compileExpr(v.Then); err != nil {
			return err
		}
		jEnd := c.chunk.EmitJump(vmpackage.OpJump)
		c.chunk.PatchJump(jElse)
		if err := c.compileExpr(v.Else); err != nil {
			return err
		}
		c.chunk.PatchJump(jEnd)
	case *ast.ForceExpr:
		if err := c.compileExpr(v.Operand); err != nil {
			return err
		}
		// Force-unwrap asserts non-null at runtime, leaving the value in place.
		c.chunk.Emit(vmpackage.OpCheckType, vmpackage.CheckNonNull, 0)
	case *ast.FunExpr:
		idx, err := c.compileFunChunk("<fun>", "", v.Params, v.Body.Stmts)
		if err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpNewClosure, idx, 0)
	case *ast.ListExpr:
		for _, item := range v.Items {
			if err := c.compileExpr(item); err != nil {
				return err
			}
		}
		c.chunk.Emit(vmpackage.OpNewList, int32(len(v.Items)), mutFlag(v.Mut))
	case *ast.MapExpr:
		// An anonymous object literal the checker resolved to a named object is
		// built as that object, so it carries the type's methods and its
		// unmentioned fields' defaults. Without this it stays a map, which
		// answers member reads but has none of the type's methods.
		if v.ObjectName != "" {
			lit := &ast.ObjectLit{Pos: v.Pos, TypeName: v.ObjectName, Mut: v.Mut}
			for i, k := range v.Keys {
				name, ok := k.(*ast.StringLit)
				if !ok {
					return fmt.Errorf("buzz: line %d:%d: anonymous object field name must be an identifier", v.Line, v.Col)
				}
				lit.Keys = append(lit.Keys, name.Val)
				lit.Values = append(lit.Values, v.Values[i])
			}
			return c.compileObjectLit(lit)
		}
		for i, k := range v.Keys {
			if err := c.compileExpr(k); err != nil {
				return err
			}
			if err := c.compileExpr(v.Values[i]); err != nil {
				return err
			}
		}
		c.chunk.Emit(vmpackage.OpNewMap, int32(len(v.Keys)), mutFlag(v.Mut))
	case *ast.ObjectLit:
		return c.compileObjectLit(v)
	case *ast.RangeExpr:
		if err := c.compileExpr(v.Lo); err != nil {
			return err
		}
		if err := c.compileExpr(v.Hi); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpRange, 0, 0)
	case *ast.EnumCaseExpr:
		// The checker resolved which enum this belongs to; emit exactly what an
		// explicit Enum.case would, so there is one code path for enum access and
		// nothing new at runtime.
		if v.Enum == "" {
			return fmt.Errorf("buzz: line %d:%d: unresolved enum case .%s", v.Line, v.Col, v.Name)
		}
		// `ns\Enum` is itself a MemberExpr on the module value, so a namespaced enum
		// nests one level deeper than a bare one.
		var enumRef ast.Node = &ast.IdentExpr{Pos: v.Pos, Name: v.Enum}
		if v.EnumNS != "" {
			enumRef = &ast.MemberExpr{
				Pos:    v.Pos,
				Object: &ast.IdentExpr{Pos: v.Pos, Name: v.EnumNS},
				Name:   v.Enum,
			}
		}
		return c.compileExpr(&ast.MemberExpr{Pos: v.Pos, Object: enumRef, Name: v.Name})
	case *ast.IsExpr:
		if err := c.compileExpr(v.Expr); err != nil {
			return err
		}
		if v.Sized != 0 {
			_, nullable := vmpackage.TypeShape(v.TypeName)
			c.chunk.Emit(vmpackage.OpSizedIs, int32(v.Sized), boolOperand(nullable))
			return nil
		}
		// Reduce the annotation to the runtime shape HERE, once, rather than parsing
		// a type string on every evaluation: `is` can sit inside a loop, and OpIs is
		// dispatched from the I-cache-bound Exec switch where per-execution string
		// work is exactly what the hot path cannot afford. B carries nullability so
		// the VM spends one branch instead of a scan.
		base, nullable := vmpackage.TypeShape(v.TypeName)
		c.emitTypeTest(vmpackage.OpIs, v.TypeName, base, boolOperand(nullable))
	case *ast.AsExpr:
		if err := c.compileExpr(v.Expr); err != nil {
			return err
		}
		if v.Sized != 0 {
			mode := vmpackage.ConvChecked
			if v.Optional {
				mode = vmpackage.ConvOptional
			}
			c.chunk.Emit(vmpackage.OpSizedConv, int32(v.Sized), int32(mode))
			return nil
		}
		// Reduce the annotation to its runtime shape, the same way `is` does above, so
		// A means one thing regardless of B. `as?` needs it because it is a type TEST
		// (a `mut ns\Name` annotation has to match a def's bare name); the coercing
		// bare-`as` path is unaffected, since every name it does not recognise as a
		// primitive returns the value untouched either way.
		base, _ := vmpackage.TypeShape(v.TypeName)
		c.emitTypeTest(vmpackage.OpAs, v.TypeName, base, boolOperand(v.Optional))
	case *ast.MatchExpr:
		return c.compileMatchExpr(v)
	case *ast.CatchExpr:
		return c.compileCatchExpr(v)
	case *ast.YieldExpr:
		if err := c.compileExpr(v.Value); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpYield, 0, 0)
	case *ast.FiberExpr:
		// Compile callee then args, emit OpFiber(argc).
		if err := c.compileExpr(v.Call.Callee); err != nil {
			return err
		}
		for _, arg := range v.Call.Args {
			if err := c.compileExpr(arg); err != nil {
				return err
			}
		}
		c.chunk.Emit(vmpackage.OpFiber, int32(len(v.Call.Args)), 0)
	case *ast.ResumeExpr:
		// Compile as a call to the session-bound "resume" callable.
		c.chunk.Emit(vmpackage.OpLoadName, c.nameConst("resume"), 0)
		if err := c.compileExpr(v.Fiber); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpCall, 1, 0)
	case *ast.ResolveExpr:
		// Compile as a call to the session-bound "resolve" callable.
		c.chunk.Emit(vmpackage.OpLoadName, c.nameConst("resolve"), 0)
		if err := c.compileExpr(v.Fiber); err != nil {
			return err
		}
		c.chunk.Emit(vmpackage.OpCall, 1, 0)
	default:
		return fmt.Errorf("buzz: compile: unknown expression %T", n)
	}
	return nil
}

func (c *compiler) compileInterp(v *ast.InterpExpr) error {
	if len(v.Parts) == 0 {
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString("")), 0)
		return nil
	}
	// Push each part's value; OpBuildStr will convert and join them all at once.
	for _, part := range v.Parts {
		if part.Expr == nil {
			c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(part.Lit)), 0)
		} else {
			if err := c.compileExpr(part.Expr); err != nil {
				return err
			}
		}
	}
	c.chunk.Emit(vmpackage.OpBuildStr, int32(len(v.Parts)), 0)
	return nil
}

func (c *compiler) compileBinary(v *ast.BinaryExpr) error {
	switch v.Op {
	case "and":
		if err := c.compileExpr(v.Left); err != nil {
			return err
		}
		j := c.chunk.EmitJump(vmpackage.OpJumpFalsePeek)
		c.chunk.Emit(vmpackage.OpPop, 0, 0)
		if err := c.compileExpr(v.Right); err != nil {
			return err
		}
		c.chunk.PatchJump(j)
		return nil
	case "or":
		if err := c.compileExpr(v.Left); err != nil {
			return err
		}
		j := c.chunk.EmitJump(vmpackage.OpJumpTruePeek)
		c.chunk.Emit(vmpackage.OpPop, 0, 0)
		if err := c.compileExpr(v.Right); err != nil {
			return err
		}
		c.chunk.PatchJump(j)
		return nil
	case "??":
		if err := c.compileExpr(v.Left); err != nil {
			return err
		}
		j := c.chunk.EmitJump(vmpackage.OpJumpIfNull)
		if err := c.compileExpr(v.Right); err != nil {
			return err
		}
		c.chunk.PatchJump(j)
		return nil
	}

	if sop, ok := sizedOps[v.Op]; ok && v.Sized != 0 {
		return c.compileSizedBinary(v, sop)
	}
	if err := c.compileExpr(v.Left); err != nil {
		return err
	}
	if err := c.compileExpr(v.Right); err != nil {
		return err
	}
	switch v.Op {
	case "+":
		c.chunk.Emit(vmpackage.OpAdd, 0, 0)
	case "-":
		c.chunk.Emit(vmpackage.OpSub, 0, 0)
	case "*":
		c.chunk.Emit(vmpackage.OpMul, 0, 0)
	case "/":
		c.chunk.Emit(vmpackage.OpDiv, 0, 0)
	case "%":
		c.chunk.Emit(vmpackage.OpMod, 0, 0)
	case "&":
		c.chunk.Emit(vmpackage.OpBAnd, 0, 0)
	case "|":
		c.chunk.Emit(vmpackage.OpBOr, 0, 0)
	case "^":
		c.chunk.Emit(vmpackage.OpBXor, 0, 0)
	case "<<":
		c.chunk.Emit(vmpackage.OpShl, 0, 0)
	case ">>":
		c.chunk.Emit(vmpackage.OpShr, 0, 0)
	case "==":
		c.chunk.Emit(vmpackage.OpEqual, 0, 0)
	case "!=":
		c.chunk.Emit(vmpackage.OpNotEqual, 0, 0)
	case "<":
		c.chunk.Emit(vmpackage.OpLess, 0, 0)
	case "<=":
		c.chunk.Emit(vmpackage.OpLessEqual, 0, 0)
	case ">":
		c.chunk.Emit(vmpackage.OpGreater, 0, 0)
	case ">=":
		c.chunk.Emit(vmpackage.OpGreaterEqual, 0, 0)
	default:
		return fmt.Errorf("buzz: compile: unknown binary op %q", v.Op)
	}
	return nil
}

func (c *compiler) compileUnary(v *ast.UnaryExpr) error {
	if k := vmpackage.SizedKind(v.Sized); k != 0 && (v.Op == "-" || v.Op == "~") {
		if lit, ok := v.Operand.(*ast.IntLit); ok && v.Op == "-" {
			c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.SizedValue(k, -uint64(lit.Val))), 0)
			return nil
		}
		if err := c.compileSizedOperand(v.Operand); err != nil {
			return err
		}
		sop := vmpackage.SizedNeg
		if v.Op == "~" {
			sop = vmpackage.SizedNot
		}
		c.chunk.Emit(vmpackage.SizedOpCode(k), int32(sop), 0)
		return nil
	}
	if err := c.compileExpr(v.Operand); err != nil {
		return err
	}
	switch v.Op {
	case "-":
		c.chunk.Emit(vmpackage.OpNeg, 0, 0)
	case "!":
		c.chunk.Emit(vmpackage.OpNot, 0, 0)
	case "~":
		c.chunk.Emit(vmpackage.OpBNot, 0, 0)
	default:
		return fmt.Errorf("buzz: compile: unknown unary op %q", v.Op)
	}
	return nil
}

// compileOptionalHop compiles the `?.`/`?[` guard: recv is evaluated once, and
// when it is null the whole hop yields null instead of running. emitHop emits
// the hop's own opcodes with the (non-null) receiver already on the stack.
//
// It reuses OpJumpIfNull, which peeks and (on null) pops and falls through,
// so no new opcode enters the Exec switch (a new case regresses every benchmark;
// see the README gotcha).
func (c *compiler) compileOptionalHop(recv ast.Node, emitHop func() error) error {
	if err := c.compileExpr(recv); err != nil {
		return err
	}
	notNull := c.chunk.EmitJump(vmpackage.OpJumpIfNull)
	c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
	done := c.chunk.EmitJump(vmpackage.OpJump)
	c.chunk.PatchJump(notNull)
	if err := emitHop(); err != nil {
		return err
	}
	c.chunk.PatchJump(done)
	return nil
}

func (c *compiler) compileCall(v *ast.CallExpr) error {
	// Method-call fast path: obj.name(args) compiles to OpInvoke, which resolves
	// the method on the receiver and enters it with the receiver bound as `this`
	// without allocating a bound method value (the bound-funObj copy getMember
	// would make). The receiver is pushed once and reused as the call's base; the
	// VM handler reads the method name from the const pool (A) and arg count (B).
	// `ns\E(v)` reads the enum off its module and calls it, as `E(v)` does: OpInvoke
	// resolves methods, and an enum is a value that answers its case for v.
	if m, ok := v.Callee.(*ast.MemberExpr); ok && !c.moduleEnum(m) {
		emitInvoke := func() error {
			for _, arg := range v.Args {
				if err := c.compileExpr(arg); err != nil {
					return err
				}
			}
			c.chunk.Emit(vmpackage.OpInvoke, c.nameConst(m.Name), int32(len(v.Args)))
			return nil
		}
		// `recv?.method(args)`: the guard covers the call, so a null receiver
		// yields null rather than invoking a method on nothing.
		if m.OptionalRecv {
			return c.compileOptionalHop(m.Object, emitInvoke)
		}
		if err := c.compileExpr(m.Object); err != nil {
			return err
		}
		return emitInvoke()
	}
	if err := c.compileExpr(v.Callee); err != nil {
		return err
	}
	for _, arg := range v.Args {
		if err := c.compileExpr(arg); err != nil {
			return err
		}
	}
	c.chunk.Emit(vmpackage.OpCall, int32(len(v.Args)), 0)
	return nil
}

func (c *compiler) compileObjectLit(v *ast.ObjectLit) error {
	decl, ok := c.typeDecl(v.TypeName)
	typeKey := c.globalName(v.TypeName)
	if v.Namespace != "" {
		decl, ok, typeKey = c.qualifiedType(v.Namespace, v.TypeName)
	}
	if ok && (v.Namespace != "" || !c.localType(v.TypeName)) {
		if err := c.checkConstructible(v, typeKey); err != nil {
			return err
		}
	}
	if !ok {
		for i, key := range v.Keys {
			c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(key)), 0)
			if err := c.compileExpr(v.Values[i]); err != nil {
				return err
			}
		}
		c.chunk.Emit(vmpackage.OpNewObject, c.nameConst(typeKey), int32(len(v.Keys))|mutFlag(v.Mut))
		return nil
	}

	overrides := make(map[string]ast.Node, len(v.Keys))
	for i, k := range v.Keys {
		overrides[k] = v.Values[i]
	}
	for _, f := range decl.Fields {
		c.chunk.Emit(vmpackage.OpLoadConst, c.chunk.AddConst(vmpackage.InternedString(f.Name)), 0)
		if expr, hasOverride := overrides[f.Name]; hasOverride {
			if err := c.compileExpr(expr); err != nil {
				return err
			}
		} else if v.Namespace != "" && namesSomething(f.Default) {
			// The name means what it means in the exporting module, which only that
			// module's thunk on the def can resolve.
			c.chunk.Emit(vmpackage.OpLoadName, c.nameConst(typeKey), 0)
			c.chunk.Emit(vmpackage.OpGetMember, c.nameConst(defaultMember(f.Name)), 0)
			c.chunk.Emit(vmpackage.OpCall, 0, 0)
		} else if f.Default != nil {
			if err := c.compileExpr(f.Default); err != nil {
				return err
			}
		} else {
			c.chunk.Emit(vmpackage.OpLoadNull, 0, 0)
		}
	}
	c.chunk.Emit(vmpackage.OpNewObject, c.nameConst(typeKey), int32(len(decl.Fields))|mutFlag(v.Mut || c.foreignStructs[v.TypeName]))
	return nil
}

// defaultMember is the hidden static an object def carries for field's default
// thunk. The NUL keeps source from ever naming it.
func defaultMember(field string) string { return "\x00default\x00" + field }

// namesSomething reports whether a field default refers to a declaration by name
// (`Shade.light`, `.light`, `limit`) and so depends on the scope it compiles in.
// Upstream only allows constant defaults, so these are the scope-bound ones; a
// literal compiles the same anywhere.
func namesSomething(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.IdentExpr, *ast.EnumCaseExpr:
		return true
	case *ast.MemberExpr:
		return namesSomething(v.Object)
	}
	return false
}

// mutFlag returns InstrMutBit when mut is set, for packing into a constructor's
// B operand (OpNewList/OpNewMap/OpNewObject).
func mutFlag(mut bool) int32 {
	if mut {
		return vmpackage.InstrMutBit
	}
	return 0
}

// typeConstName picks the spelling a type constant carries. The checker fills in
// resolved; fallback is only reached when a caller compiled without checking
// first, where the source text is still better than an empty type.
func typeConstName(resolved, fallback string) string {
	if resolved != "" {
		return resolved
	}
	return fallback
}

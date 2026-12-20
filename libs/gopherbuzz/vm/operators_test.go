package vm

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// TestBuiltinMethodNamesMatchDispatch reads the `switch name` cases of each
// method dispatcher out of operators.go, so a method added to a switch without
// the table (or the reverse) fails here instead of in the checker.
func TestBuiltinMethodNamesMatchDispatch(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "operators.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	dispatchers := map[string]ReceiverKind{"listMethod": ListReceiver, "mapMethod": MapReceiver, "stringMethod": StrReceiver}
	seen := map[string]bool{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		kind, ok := dispatchers[fd.Name.Name]
		if !ok {
			continue
		}
		seen[fd.Name.Name] = true
		got := map[string]bool{}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			if tag, ok := sw.Tag.(*ast.Ident); !ok || tag.Name != "name" {
				return true
			}
			for _, s := range sw.Body.List {
				for _, e := range s.(*ast.CaseClause).List {
					lit, ok := e.(*ast.BasicLit)
					if !ok {
						t.Fatalf("%s: non-literal case %T", fd.Name.Name, e)
					}
					name, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					got[name] = true
				}
			}
			return true
		})
		want := BuiltinMethods(kind)
		if !slices.IsSorted(want) {
			t.Errorf("%s table is not sorted: %v", fd.Name.Name, want)
		}
		for _, name := range want {
			if !got[name] {
				t.Errorf("%s table lists %q but the switch has no such case", fd.Name.Name, name)
			}
		}
		for name := range got {
			if !HasBuiltinMethod(kind, name) {
				t.Errorf("%s switch resolves %q but the table omits it", fd.Name.Name, name)
			}
		}
	}
	for name := range dispatchers {
		if !seen[name] {
			t.Errorf("operators.go no longer declares %s", name)
		}
	}
}

func TestHasBuiltinMethod(t *testing.T) {
	cases := []struct {
		kind ReceiverKind
		name string
		want bool
	}{
		{ListReceiver, "append", true},
		{ListReceiver, "push", false},
		{StrReceiver, "upper", true},
		{StrReceiver, "toUpperCase", false},
		{MapReceiver, "hasKey", true},
		{MapReceiver, "items", false},
	}
	for _, tc := range cases {
		if got := HasBuiltinMethod(tc.kind, tc.name); got != tc.want {
			t.Errorf("HasBuiltinMethod(%d, %q) = %v, want %v", tc.kind, tc.name, got, tc.want)
		}
	}
}

// arithStrSuite pins + on a str left operand: a short one never stages the
// right operand in the VM's scratch, and a long one still extends its buffer.
type arithStrSuite struct {
	suite.Suite
	vm *VM
}

func TestArithStrSuite(t *testing.T) { suite.Run(t, new(arithStrSuite)) }

func (s *arithStrSuite) SetupTest() { s.vm = NewVM(context.Background()) }

func (s *arithStrSuite) TestShortPlusHugeLeavesTheScratchAlone() {
	huge := strings.Repeat("h", 1<<20)
	got, err := arith(s.vm, OpAdd, StringValue("ab"), StringValue(huge))
	s.Require().NoError(err)
	s.Equal("ab"+huge, got.AsString())
	s.Less(cap(s.vm.strScratch), len(huge))
}

func (s *arithStrSuite) TestShortPlusHugeIsInterned() {
	huge := strings.Repeat("i", 1<<20)
	got, err := arith(s.vm, OpAdd, StringValue("ab"), StringValue(huge))
	s.Require().NoError(err)
	s.Nil(got.asString().buf)
	s.Same(internString("ab"+huge), got.asString())
}

func (s *arithStrSuite) TestShortPlusIntFormatsTheInt() {
	got, err := arith(s.vm, OpAdd, StringValue("n="), IntValue(7))
	s.Require().NoError(err)
	s.Equal("n=7", got.AsString())
}

func (s *arithStrSuite) TestLongLeftExtendsItsBuffer() {
	long := new(VM).appendString(StringValue(strings.Repeat("a", strBufThreshold)), []byte("b"))
	got, err := arith(s.vm, OpAdd, long, IntValue(7))
	s.Require().NoError(err)
	s.Equal(strings.Repeat("a", strBufThreshold)+"b7", got.AsString())
	s.Same(long.asString().buf, got.asString().buf)
}

// wideIntArgSuite hands subscripts and builtin methods ints past 32 bits. Only the
// test-386 and test-arm runs can fail it: there a Go int is 32 bits and int(wide) is 1.
type wideIntArgSuite struct {
	suite.Suite
	vm *VM
}

func TestWideIntArgSuite(t *testing.T) { suite.Run(t, new(wideIntArgSuite)) }

func (s *wideIntArgSuite) SetupTest() { s.vm = NewVM(context.Background()) }

const wide = 1<<32 + 1

func (s *wideIntArgSuite) list() Value {
	return s.vm.listValue([]Value{IntValue(10), IntValue(20), IntValue(30)}, true)
}

func (s *wideIntArgSuite) call(m *directObj, args ...Value) Value {
	got, err := m.Fn(context.Background(), args)
	s.Require().NoError(err)
	return got
}

func (s *wideIntArgSuite) TestListSubscriptPastThirtyTwoBitsIsOutOfBound() {
	_, err := indexGet(s.vm, s.list(), IntValue(wide), false)
	s.ErrorContains(err, "Out of bound list access")
	got, err := indexGet(s.vm, s.list(), IntValue(wide), true)
	s.Require().NoError(err)
	s.True(got.IsNull())
	s.ErrorContains(setIndex(s.vm, s.list(), IntValue(wide), IntValue(0)), "Out of bound list access")
	_, err = indexGet(s.vm, StringValue("abc"), IntValue(wide), false)
	s.ErrorContains(err, "Out of bound str access")
}

func (s *wideIntArgSuite) TestListInsertPastThirtyTwoBitsIsOutOfRange() {
	_, err := listMethod(s.vm, s.list(), "insert").Fn(context.Background(), []Value{IntValue(wide), IntValue(0)})
	s.ErrorContains(err, "out of range")
}

func (s *wideIntArgSuite) TestListRemovePastThirtyTwoBitsIsNull() {
	s.True(s.call(listMethod(s.vm, s.list(), "remove"), IntValue(wide)).IsNull())
}

func (s *wideIntArgSuite) TestListSubReadsTheWholeStartAndLength() {
	s.Empty(s.call(listMethod(s.vm, s.list(), "sub"), IntValue(wide)).ListItems())
	s.Equal([]Value{IntValue(20), IntValue(30)}, s.call(listMethod(s.vm, s.list(), "sub"), IntValue(1), IntValue(wide)).ListItems())
}

func (s *wideIntArgSuite) TestListFillReadsTheWholeCount() {
	list := s.list()
	s.call(listMethod(s.vm, list, "fill"), IntValue(0), IntValue(1), IntValue(wide))
	s.Equal([]Value{IntValue(10), IntValue(0), IntValue(0)}, list.ListItems())
}

// In a 32-bit int, start+count overflows at a count of 2^31-1 and fills nothing.
func (s *wideIntArgSuite) TestListFillCountNearTheIntLimitFillsToTheEnd() {
	list := s.list()
	s.call(listMethod(s.vm, list, "fill"), IntValue(0), IntValue(1), IntValue(1<<31-1))
	s.Equal([]Value{IntValue(10), IntValue(0), IntValue(0)}, list.ListItems())
}

func (s *wideIntArgSuite) TestStringBytePastThirtyTwoBitsIsOutOfRange() {
	_, err := stringMethod(s.vm, StringValue("abc"), "byte").Fn(context.Background(), []Value{IntValue(wide)})
	s.ErrorContains(err, "out of range")
}

func (s *wideIntArgSuite) TestStringIndexOfFromPastThirtyTwoBitsFindsNothing() {
	s.True(s.call(stringMethod(s.vm, StringValue("abc"), "indexOf"), StringValue("b"), IntValue(wide)).IsNull())
}

func (s *wideIntArgSuite) TestStringSubReadsTheWholeStartAndLength() {
	s.Equal("", s.call(stringMethod(s.vm, StringValue("abc"), "sub"), IntValue(wide)).AsString())
	s.Equal("bc", s.call(stringMethod(s.vm, StringValue("abc"), "sub"), IntValue(1), IntValue(wide)).AsString())
}

func (s *wideIntArgSuite) TestStringRepeatOfEmptyIgnoresTheCount() {
	s.Equal("", s.call(stringMethod(s.vm, StringValue(""), "repeat"), IntValue(wide)).AsString())
}

// upstreamIntSuite pins the int rules upstream Buzz 0.6.0 defines in vm.zig:
// floored `%` (OP_MOD_I, OP_MOD_F) and a shift count capped at 31 (OP_SHL,
// OP_SHR). It runs the interpreter only; the JIT's `%` is pinned in
// jit_shared_test.go.
type upstreamIntSuite struct{ suite.Suite }

func TestUpstreamIntSuite(t *testing.T) { suite.Run(t, new(upstreamIntSuite)) }

func (s *upstreamIntSuite) mod(a, b int64) Value {
	got, err := intArith(OpMod, a, b)
	s.Require().NoError(err)
	return got
}

func (s *upstreamIntSuite) TestIntModTakesTheDivisorsSign() {
	s.Equal(IntValue(2), s.mod(-7, 3))
	s.Equal(IntValue(-2), s.mod(7, -3))
	s.Equal(IntValue(-1), s.mod(-7, -3))
	s.Equal(IntValue(1), s.mod(7, 3))
	s.Equal(IntValue(0), s.mod(-6, 3))
}

func (s *upstreamIntSuite) TestIntModByZeroIsAnError() {
	_, err := intArith(OpMod, 1, 0)
	s.ErrorContains(err, "modulo by zero")
}

// The interpreter's inline OpMod case, which arith never reaches.
func (s *upstreamIntSuite) TestExecModFastPathFloors() {
	was := JITEnabled()
	SetJIT(false)
	s.T().Cleanup(func() { SetJIT(was) })
	c := &Chunk{Name: "mod"}
	c.Code = []Instr{
		{Op: OpLoadConst, A: c.AddConst(IntValue(-7))},
		{Op: OpLoadConst, A: c.AddConst(IntValue(3))},
		{Op: OpMod},
		{Op: OpReturn},
	}
	got, err := NewVM(context.Background()).Run(c, NewEnv())
	s.Require().NoError(err)
	s.Equal(IntValue(2), got)
}

func (s *upstreamIntSuite) TestFloatModTakesTheDivisorsSign() {
	got, err := floatArith(OpMod, -7.5, 2)
	s.Require().NoError(err)
	s.Equal(FloatValue(0.5), got)
	got, err = floatArith(OpMod, 7.5, -2)
	s.Require().NoError(err)
	s.Equal(FloatValue(-0.5), got)
	got, err = floatArith(OpMod, 4, 2)
	s.Require().NoError(err)
	s.Equal(FloatValue(0), got)
}

func (s *upstreamIntSuite) TestShiftCountUpToThirtyOneShifts() {
	s.Equal(int64(1)<<31, shiftInt(1, 31, true))
	s.Equal(int64(-1), shiftInt(-1, 31, false))
	s.Equal(int64(4), shiftInt(1, -2, false), "a negative count shifts the other way")
}

func (s *upstreamIntSuite) TestShiftCountPastThirtyOneIsZero() {
	s.Equal(int64(0), shiftInt(1, 32, true))
	s.Equal(int64(0), shiftInt(-1, 32, false), "no sign fill past the cap")
	s.Equal(int64(0), shiftInt(1, -32, false))
}

// A left shift wraps at 48 bits through IntValue, in every build.
func (s *upstreamIntSuite) TestLeftShiftWrapsAtFortyEightBits() {
	s.Equal(IntValue(-(1 << 47)), IntValue(shiftInt(1<<20, 27, true)))
	s.Equal(IntValue(0), IntValue(shiftInt(1<<20, 28, true)))
}

// floatToIntSuite pins Amendment 1's checked conversion on FloatToInt and on
// `as int`. std.toInt shares FloatToInt; this does not run it.
type floatToIntSuite struct{ suite.Suite }

func TestFloatToIntSuite(t *testing.T) { suite.Run(t, new(floatToIntSuite)) }

func (s *floatToIntSuite) convert(f float64) int64 {
	got, err := FloatToInt(f)
	s.Require().NoError(err, "%v", f)
	return got
}

func (s *floatToIntSuite) refuses(f float64) {
	_, err := FloatToInt(f)
	s.ErrorContains(err, "does not fit a 48-bit int", "%v", f)
}

func (s *floatToIntSuite) TestTruncatesTowardZero() {
	s.Equal(int64(2), s.convert(2.9))
	s.Equal(int64(-2), s.convert(-2.9))
	s.Equal(int64(0), s.convert(0.5))
	s.Equal(int64(1<<47-1), s.convert(1<<47-1))
	s.Equal(int64(-(1 << 47)), s.convert(-(1 << 47)))
}

func (s *floatToIntSuite) TestRefusesWhatAnIntCannotHold() {
	s.refuses(math.NaN())
	s.refuses(math.Inf(1))
	s.refuses(math.Inf(-1))
	s.refuses(1 << 47)
	s.refuses(-(1 << 47) - 1)
	s.refuses(1e20)
}

func (s *floatToIntSuite) TestCastToIntRefusesOutOfRange() {
	vm := NewVM(context.Background())
	got, err := vm.buzzCast(FloatValue(-3.7), "int")
	s.Require().NoError(err)
	s.Equal(IntValue(-3), got)
	_, err = vm.buzzCast(FloatValue(1e20), "int")
	s.ErrorContains(err, "does not fit a 48-bit int")
}

// sizedSuite checks the sized integer types against Go itself. Every op over
// edge values of each type must print what Go's own operator gives. The typed
// and the generic opcode are both held to it.
type sizedSuite struct{ suite.Suite }

func TestSizedSuite(t *testing.T) { suite.Run(t, new(sizedSuite)) }

// sizedEdges are the bit patterns each type is probed at, truncated to its width.
var sizedEdges = func() []uint64 {
	base := []uint64{0, 1, 2, 127, 128, 255, 32768, 1 << 31, 1<<47 - 1, 1 << 47, 1<<63 - 1}
	out := slices.Clone(base)
	for _, x := range base {
		out = append(out, -x)
	}
	return out
}()

type goInteger interface {
	~int8 | ~int16 | ~int32 | ~int64 | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// goSized applies op as Go does. ok is false where Go panics.
func goSized[T goInteger](op SizedOp, a, b T) (string, bool) {
	switch op {
	case SizedAdd:
		return fmt.Sprint(a + b), true
	case SizedSub:
		return fmt.Sprint(a - b), true
	case SizedMul:
		return fmt.Sprint(a * b), true
	case SizedDiv:
		if b == 0 {
			return "", false
		}
		return fmt.Sprint(a / b), true
	case SizedMod:
		if b == 0 {
			return "", false
		}
		return fmt.Sprint(a % b), true
	case SizedNeg:
		return fmt.Sprint(-a), true
	case SizedAnd:
		return fmt.Sprint(a & b), true
	case SizedOr:
		return fmt.Sprint(a | b), true
	case SizedXor:
		return fmt.Sprint(a ^ b), true
	case SizedShl:
		if b < 0 {
			return "", false
		}
		return fmt.Sprint(a << b), true
	case SizedShr:
		if b < 0 {
			return "", false
		}
		return fmt.Sprint(a >> b), true
	case SizedNot:
		return fmt.Sprint(^a), true
	case SizedEqual:
		return fmt.Sprint(a == b), true
	case SizedNotEqual:
		return fmt.Sprint(a != b), true
	case SizedLess:
		return fmt.Sprint(a < b), true
	case SizedLessEqual:
		return fmt.Sprint(a <= b), true
	case SizedGreater:
		return fmt.Sprint(a > b), true
	case SizedGreaterEqual:
		return fmt.Sprint(a >= b), true
	}
	return "", false
}

// genericOps is the untyped opcode each SizedOp has, for an operand typed `any`.
var genericOps = [...]OpCode{
	SizedAdd: OpAdd, SizedSub: OpSub, SizedMul: OpMul, SizedDiv: OpDiv, SizedMod: OpMod,
	SizedNeg: OpNeg, SizedAnd: OpBAnd, SizedOr: OpBOr, SizedXor: OpBXor, SizedShl: OpShl,
	SizedShr: OpShr, SizedNot: OpBNot, SizedEqual: OpEqual, SizedNotEqual: OpNotEqual,
	SizedLess: OpLess, SizedLessEqual: OpLessEqual, SizedGreater: OpGreater,
	SizedGreaterEqual: OpGreaterEqual,
}

// runOp runs one instruction over operands and prints what it leaves.
func runOp(ins Instr, operands ...Value) (string, error) {
	c := &Chunk{}
	for _, v := range operands {
		c.Emit(OpLoadConst, c.AddConst(v), 0)
	}
	c.Emit(ins.Op, ins.A, 0)
	c.Emit(OpReturn, 0, 0)
	got, err := NewVM(context.Background()).Run(c, NewEnv())
	if err != nil {
		return "", err
	}
	return got.String(), nil
}

// differential runs every op over every pair of edges as type k, whose Go type
// is T. It fails on the first answer Go does not give.
func differential[T goInteger](s *sizedSuite, k SizedKind) {
	for op := SizedAdd; op <= SizedGreaterEqual; op++ {
		for _, x := range sizedEdges {
			for _, y := range sizedEdges {
				want, ok := goSized(op, T(x), T(y))
				operands := []Value{SizedValue(k, x), SizedValue(k, y)}
				if op == SizedNeg || op == SizedNot {
					operands = operands[:1]
				}
				typed, typedErr := runOp(Instr{Op: SizedOpCode(k), A: int32(op)}, operands...)
				generic, genericErr := runOp(Instr{Op: genericOps[op]}, operands...)
				switch {
				case !ok && (typedErr == nil || genericErr == nil):
					s.Failf("Go panics", "%s %s %d %d: typed %q %v, generic %q %v", k, sizedOpSymbols[op], T(x), T(y), typed, typedErr, generic, genericErr)
					return
				case ok && (typed != want || generic != want):
					s.Failf("differs from Go", "%s %s %d %d: Go %s, typed %q %v, generic %q %v", k, sizedOpSymbols[op], T(x), T(y), want, typed, typedErr, generic, genericErr)
					return
				}
			}
		}
	}
}

func (s *sizedSuite) TestInt8MatchesGo()   { differential[int8](s, KindInt8) }
func (s *sizedSuite) TestInt16MatchesGo()  { differential[int16](s, KindInt16) }
func (s *sizedSuite) TestInt32MatchesGo()  { differential[int32](s, KindInt32) }
func (s *sizedSuite) TestInt64MatchesGo()  { differential[int64](s, KindInt64) }
func (s *sizedSuite) TestUint8MatchesGo()  { differential[uint8](s, KindUint8) }
func (s *sizedSuite) TestUint16MatchesGo() { differential[uint16](s, KindUint16) }
func (s *sizedSuite) TestUint32MatchesGo() { differential[uint32](s, KindUint32) }
func (s *sizedSuite) TestUint64MatchesGo() { differential[uint64](s, KindUint64) }

// rawProbe builds `x = a; y = b; z = x op y; return z` over k. byConst reads
// y's constant in place of its local. A comparison returns whether it holds,
// through OpJumpFalse. The chunk comes back promoted.
func rawProbe(k SizedKind, op SizedOp, a, b uint64, byConst bool) *Chunk {
	c := &Chunk{LocalCount: 3}
	ka, kb := c.AddConst(SizedValue(k, a)), c.AddConst(SizedValue(k, b))
	c.Emit(OpLoadConst, ka, 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpLoadConst, kb, 0)
	c.Emit(OpSetLocal, 1, 0)
	c.Emit(OpGetLocal, 0, 0)
	if byConst {
		c.Emit(OpLoadConst, kb, 0)
	} else {
		c.Emit(OpGetLocal, 1, 0)
	}
	c.Emit(SizedOpCode(k), int32(op), 0)
	if op >= SizedEqual {
		exit := c.EmitJump(OpJumpFalse)
		c.Emit(OpLoadConst, c.AddConst(True), 0)
		c.Emit(OpReturn, 0, 0)
		c.PatchJump(exit)
		c.Emit(OpLoadConst, c.AddConst(False), 0)
	} else {
		c.Emit(OpSetLocal, 2, 0)
		c.Emit(OpGetLocal, 2, 0)
	}
	c.Emit(OpReturn, 0, 0)
	PromoteRawLocals(c)
	return c
}

// rawEdges adds the most negative int64, whose division by -1 traps an x86
// divide, to the edges.
var rawEdges = append(slices.Clone(sizedEdges), 1<<63)

// rawJITRights are the right operands a native run is also probed at. Each
// compile maps executable memory, so the full square would take a minute.
var rawJITRights = []uint64{0, 1, 2, 127, 128, 1 << 31, 1 << 63, math.MaxUint64, math.MaxUint64 - 127}

// rawDifferential holds every fused raw op over every pair of edges as type k
// to Go's answer for T. It runs each interpreted, and natively where a JIT
// backend is compiled in.
func rawDifferential[T goInteger](s *sizedSuite, k SizedKind) {
	was := JITEnabled()
	defer SetJIT(was)
	for op := SizedAdd; op <= SizedGreaterEqual; op++ {
		if op == SizedNeg || op == SizedNot {
			continue
		}
		for _, x := range rawEdges {
			for _, y := range rawEdges {
				want, ok := goSized(op, T(x), T(y))
				modes := []bool{false}
				if slices.Contains(rawJITRights, y) {
					modes = append(modes, true)
				}
				for _, byConst := range []bool{false, true} {
					c := rawProbe(k, op, x, y, byConst)
					s.Require().GreaterOrEqual(c.Code[4].Op, OpRawBinLL, "%s %s was not fused raw", k, sizedOpSymbols[op])
					for _, jit := range modes {
						SetJIT(jit)
						got, err := NewVM(context.Background()).Run(c, NewEnv())
						switch {
						case !ok && err == nil:
							s.Failf("Go panics", "%s %s %d %d const=%v jit=%v: got %s", k, sizedOpSymbols[op], T(x), T(y), byConst, jit, got)
							return
						case ok && (err != nil || got.String() != want):
							s.Failf("differs from Go", "%s %s %d %d const=%v jit=%v: Go %s, got %s %v", k, sizedOpSymbols[op], T(x), T(y), byConst, jit, want, got, err)
							return
						}
					}
				}
			}
		}
	}
}

func (s *sizedSuite) TestRawInt8MatchesGo()   { rawDifferential[int8](s, KindInt8) }
func (s *sizedSuite) TestRawInt16MatchesGo()  { rawDifferential[int16](s, KindInt16) }
func (s *sizedSuite) TestRawInt32MatchesGo()  { rawDifferential[int32](s, KindInt32) }
func (s *sizedSuite) TestRawInt64MatchesGo()  { rawDifferential[int64](s, KindInt64) }
func (s *sizedSuite) TestRawUint8MatchesGo()  { rawDifferential[uint8](s, KindUint8) }
func (s *sizedSuite) TestRawUint16MatchesGo() { rawDifferential[uint16](s, KindUint16) }
func (s *sizedSuite) TestRawUint32MatchesGo() { rawDifferential[uint32](s, KindUint32) }
func (s *sizedSuite) TestRawUint64MatchesGo() { rawDifferential[uint64](s, KindUint64) }

// rawOps lists c's raw opcodes in order, so a test can say what was promoted.
func rawOps(c *Chunk) []string {
	var out []string
	for _, ins := range c.Code {
		if ins.Op >= OpRawConst {
			out = append(out, ins.Op.Name())
		}
	}
	return out
}

func (s *sizedSuite) TestPromotionLeavesUntypedChunksAlone() {
	c := &Chunk{LocalCount: 1}
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindInt64, 1)), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpReturn, 0, 0)
	before := slices.Clone(c.Code)
	PromoteRawLocals(c)
	s.Equal(before, c.Code, "no typed op, so nothing to gain")
}

// sumLocals builds `x = 1; y = 2; <edit>; z = x + y; return z` over int64.
func sumLocals(edit func(c *Chunk)) *Chunk {
	c := &Chunk{LocalCount: 3}
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindInt64, 1)), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindInt64, 2)), 0)
	c.Emit(OpSetLocal, 1, 0)
	edit(c)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpGetLocal, 1, 0)
	c.Emit(OpInt64, int32(SizedAdd), 0)
	c.Emit(OpSetLocal, 2, 0)
	c.Emit(OpGetLocal, 2, 0)
	c.Emit(OpReturn, 0, 0)
	PromoteRawLocals(c)
	return c
}

func (s *sizedSuite) TestPromotionRefusesAnUnprovenLocal() {
	s.Equal([]string{"RawConst", "RawConst", "RawBinLL", "RawBox"}, rawOps(sumLocals(func(*Chunk) {})))

	mixed := sumLocals(func(c *Chunk) {
		c.Emit(OpLoadConst, 0, 0)
		c.Emit(OpLoadConst, 0, 0)
		c.Emit(OpInt64, int32(SizedAdd), 0)
		c.Emit(OpSetLocal, 1, 0)
	})
	s.Equal([]string{"RawConst", "RawBox"}, rawOps(mixed), "y takes a value off the stack, so y and z stay tagged")

	captured := sumLocals(func(c *Chunk) { c.Funs = []*Chunk{{UpvalInfos: []UpvalInfo{{IsLocal: true, Index: 0}}}} })
	s.Equal([]string{"RawConst", "RawBox"}, rawOps(captured), "a closure captures x, so x and z stay tagged")

	param := sumLocals(func(c *Chunk) { c.Params = []string{"x"} })
	s.Equal([]string{"RawConst", "RawBox"}, rawOps(param), "x is a parameter, so x and z stay tagged")

	got, err := NewVM(context.Background()).Run(mixed, NewEnv())
	s.Require().NoError(err)
	s.Equal("3", got.String(), "z still adds through the typed opcode")
}

func (s *sizedSuite) TestPromotionRefusesAReadBeforeTheStore() {
	c := &Chunk{LocalCount: 1}
	one := c.AddConst(SizedValue(KindInt32, 1))
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpPop, 0, 0)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpLoadConst, one, 0)
	c.Emit(OpInt32, int32(SizedAdd), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpReturn, 0, 0)
	PromoteRawLocals(c)
	s.Empty(rawOps(c), "the first read would see stale raw bits, not null")
}

func (s *sizedSuite) TestPromotionKeepsAJumpIntoAWindow() {
	c := &Chunk{LocalCount: 1}
	one := c.AddConst(SizedValue(KindInt64, 1))
	c.Emit(OpLoadConst, one, 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpLoadConst, one, 0)
	c.Emit(OpInt64, int32(SizedAdd), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpJump, 3, 0)
	c.Emit(OpReturnNull, 0, 0)
	PromoteRawLocals(c)
	s.Empty(rawOps(c), "a jump lands inside x's only typed store, so x stays tagged")
}

func (s *sizedSuite) TestMixedKindsAreRefused() {
	_, err := runOp(Instr{Op: OpAdd}, SizedValue(KindInt64, 1), IntValue(1))
	s.ErrorContains(err, `cannot apply "+" to int64 and int`)
	_, err = runOp(Instr{Op: OpInt32, A: int32(SizedAdd)}, SizedValue(KindInt32, 1), SizedValue(KindInt16, 1))
	s.ErrorContains(err, `cannot apply "+" to int32 and int16`)
	_, err = runOp(Instr{Op: OpLess}, SizedValue(KindUint8, 1), FloatValue(1))
	s.ErrorContains(err, `cannot apply "<" to uint8 and double`)
}

func (s *sizedSuite) TestShiftCountMayBeAnInt() {
	got, err := runOp(Instr{Op: OpUint8, A: int32(SizedShl)}, SizedValue(KindUint8, 1), IntValue(3))
	s.Require().NoError(err)
	s.Equal("8", got)
	_, err = runOp(Instr{Op: OpShl}, SizedValue(KindInt64, 1), IntValue(-1))
	s.ErrorContains(err, "negative shift count -1")
}

func (s *sizedSuite) TestConvertWrapsOrChecks() {
	vm := NewVM(context.Background())
	got, err := vm.sizedConvert(KindUint8, ConvWrap, IntValue(300))
	s.Require().NoError(err)
	s.Equal("44", got.String())
	_, err = vm.sizedConvert(KindUint8, ConvChecked, IntValue(300))
	s.ErrorContains(err, "300 does not fit uint8")
	got, err = vm.sizedConvert(KindUint64, ConvWrap, SizedValue(KindInt64, math.MaxUint64))
	s.Require().NoError(err)
	s.Equal("18446744073709551615", got.String())
	_, err = vm.sizedConvert(KindUint64, ConvChecked, SizedValue(KindInt64, math.MaxUint64))
	s.ErrorContains(err, "-1 does not fit uint64", "a negative value has no unsigned counterpart")
	_, err = vm.sizedConvert(KindInt64, ConvChecked, SizedValue(KindUint64, math.MaxUint64))
	s.ErrorContains(err, "does not fit int64")
	got, err = vm.sizedConvert(KindInt64, ConvChecked, FloatValue(-3.9))
	s.Require().NoError(err)
	s.Equal("-3", got.String())
	_, err = vm.sizedConvert(KindInt8, ConvChecked, FloatValue(128))
	s.ErrorContains(err, "does not fit int8")
	_, err = vm.sizedConvert(KindUint64, ConvChecked, FloatValue(math.NaN()))
	s.ErrorContains(err, "does not fit uint64")
	_, err = vm.sizedConvert(KindUint64, ConvChecked, FloatValue(1<<64))
	s.ErrorContains(err, "does not fit uint64")
	_, err = vm.sizedConvert(KindInt8, ConvWrap, FloatValue(1))
	s.ErrorContains(err, "cannot convert double to int8", "a double has no wrapping meaning")
	got, err = vm.sizedConvert(KindInt64, ConvOptional, IntValue(1))
	s.Require().NoError(err)
	s.Equal(Null, got, "as? tests the type and converts nothing")
}

func (s *sizedSuite) TestSizedIsAndCheckReadTheKind() {
	got, err := runOp(Instr{Op: OpSizedIs, A: int32(KindInt64)}, SizedValue(KindInt64, 1))
	s.Require().NoError(err)
	s.Equal("true", got)
	got, err = runOp(Instr{Op: OpSizedIs, A: int32(KindInt64)}, IntValue(1))
	s.Require().NoError(err)
	s.Equal("false", got, "an int is not an int64")
	got, err = runOp(Instr{Op: OpSizedCheck, A: int32(KindInt32)}, SizedValue(KindInt32, 7))
	s.Require().NoError(err)
	s.Equal("7", got)
	_, err = runOp(Instr{Op: OpSizedCheck, A: int32(KindInt32)}, IntValue(7))
	s.ErrorContains(err, "expected int32, got int")
}

func (s *sizedSuite) TestListIndexAndShiftCountTakeASizedInt() {
	c := &Chunk{}
	c.Emit(OpLoadConst, c.AddConst(IntValue(10)), 0)
	c.Emit(OpLoadConst, c.AddConst(IntValue(20)), 0)
	c.Emit(OpNewList, 2, 0)
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindUint8, 1)), 0)
	c.Emit(OpGetIndex, 0, 0)
	c.Emit(OpReturn, 0, 0)
	got, err := NewVM(context.Background()).Run(c, NewEnv())
	s.Require().NoError(err)
	s.Equal("20", got.String())
	shifted, err := runOp(Instr{Op: OpShl}, IntValue(1), SizedValue(KindInt64, 4))
	s.Require().NoError(err)
	s.Equal("16", shifted)
}

// convProbe builds `x = v; y = x converted to k; return y`. x lives raw when
// v is sized, and tagged when it is an int.
func convProbe(k SizedKind, mode ConvMode, v Value) *Chunk {
	c := &Chunk{LocalCount: 2}
	c.Emit(OpLoadConst, c.AddConst(v), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpSizedConv, int32(k), int32(mode))
	c.Emit(OpSetLocal, 1, 0)
	c.Emit(OpGetLocal, 1, 0)
	c.Emit(OpReturn, 0, 0)
	PromoteRawLocals(c)
	return c
}

// convWant is Go's answer for converting n to k: wrapped, or for a checked
// conversion n itself when k holds it. ok is false when the check fails.
func convWant(k SizedKind, mode ConvMode, n *big.Int) (string, bool) {
	width := uint(8) << ((uint(k) - 1) % 4)
	if mode == ConvWrap {
		low := new(big.Int).And(n, new(big.Int).SetUint64(math.MaxUint64)).Uint64()
		bits := k.wrap(low)
		if k.signed() {
			return strconv.FormatInt(int64(bits), 10), true
		}
		return strconv.FormatUint(bits, 10), true
	}
	lo, hi := new(big.Int), new(big.Int).Lsh(big.NewInt(1), width)
	if k.signed() {
		hi.Rsh(hi, 1)
		lo.Neg(hi)
	}
	if n.Cmp(lo) < 0 || n.Cmp(hi) >= 0 {
		return "", false
	}
	return n.String(), true
}

// convEdges are the values each conversion is probed at; convJITEdges the
// subset also run natively, since each native compile maps memory.
var (
	convEdges    = []uint64{0, 1, 127, 128, 255, 256, 32767, 32768, 1 << 31, 1 << 32, 1 << 63, math.MaxUint64, math.MaxUint64 - 127}
	convJITEdges = []uint64{0, 128, 1 << 63, math.MaxUint64}
)

// TestRawConversionMatchesGo holds the fused conversion, from a raw local of
// every kind and from a tagged int, to Go's answer, interpreted and native.
func (s *sizedSuite) TestRawConversionMatchesGo() {
	was := JITEnabled()
	defer SetJIT(was)
	for src := SizedKind(0); src <= KindUint64; src++ {
		for _, x := range convEdges {
			v, n := IntValue(int64(x)>>16), big.NewInt(int64(x)>>16)
			if src != 0 {
				bits := src.wrap(x)
				v, n = SizedValue(src, bits), new(big.Int).SetUint64(bits)
				if src.signed() {
					n.SetInt64(int64(bits))
				}
			}
			modes := []bool{false}
			if slices.Contains(convJITEdges, x) {
				modes = append(modes, true)
			}
			for k := KindInt8; k <= KindUint64; k++ {
				for _, mode := range []ConvMode{ConvChecked, ConvWrap} {
					c := convProbe(k, mode, v)
					s.Require().Equal(OpRawConv, c.Code[2].Op, "%s to %s was not fused raw", v, k)
					want, ok := convWant(k, mode, n)
					for _, jit := range modes {
						SetJIT(jit)
						got, err := NewVM(context.Background()).Run(c, NewEnv())
						if !ok {
							s.Require().ErrorContains(err, "does not fit", "%s %s to %s jit=%v", src, v, k, jit)
							continue
						}
						s.Require().NoError(err, "%s %s to %s mode %d jit=%v", src, v, k, mode, jit)
						s.Require().Equal(want, got.String(), "%s %s to %s mode %d jit=%v", src, v, k, mode, jit)
					}
				}
			}
		}
	}
}

func (s *sizedSuite) TestToIntRefusesPast48Bits() {
	vm := NewVM(context.Background())
	got, err := vm.buzzCast(SizedValue(KindUint32, math.MaxUint32), "int")
	s.Require().NoError(err)
	s.Equal(IntValue(math.MaxUint32), got)
	_, err = vm.buzzCast(SizedValue(KindInt64, 1<<47), "int")
	s.ErrorContains(err, "int64 140737488355328 does not fit a 48-bit int")
	_, err = vm.buzzCast(SizedValue(KindUint64, math.MaxUint64), "int")
	s.ErrorContains(err, "does not fit a 48-bit int")
	got, err = vm.buzzCast(SizedValue(KindUint64, math.MaxUint64), "double")
	s.Require().NoError(err)
	s.Equal(FloatValue(math.MaxUint64), got)
}

// TestBoxedLoopFreesItsBoxes runs a sum whose every result is boxed under a
// collecting owner: the answer must hold, and the dropped boxes must be freed.
func (s *sizedSuite) TestBoxedLoopFreesItsBoxes() {
	const start, n = 1 << 50, 20000
	c := &Chunk{LocalCount: 2}
	limit := c.AddConst(SizedValue(KindInt64, n))
	one := c.AddConst(SizedValue(KindInt64, 1))
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindInt64, start)), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpLoadConst, c.AddConst(SizedValue(KindInt64, 0)), 0)
	c.Emit(OpSetLocal, 1, 0)
	top := c.Current()
	c.Emit(OpGetLocal, 1, 0)
	c.Emit(OpLoadConst, limit, 0)
	c.Emit(OpInt64, int32(SizedLess), 0)
	exit := c.EmitJump(OpJumpFalse)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpGetLocal, 1, 0)
	c.Emit(OpInt64, int32(SizedAdd), 0)
	c.Emit(OpSetLocal, 0, 0)
	c.Emit(OpGetLocal, 1, 0)
	c.Emit(OpLoadConst, one, 0)
	c.Emit(OpInt64, int32(SizedAdd), 0)
	c.Emit(OpSetLocal, 1, 0)
	c.Emit(OpJump, int32(top), 0)
	c.PatchJump(exit)
	c.Emit(OpGetLocal, 0, 0)
	c.Emit(OpReturn, 0, 0)

	owner := NewCollectingOwner()
	defer owner.Release()
	vm := NewVM(context.Background())
	vm.SetOwner(owner)
	swept := ReadCollectStats().Swept
	got, err := vm.Run(c, NewEnv())
	s.Require().NoError(err)
	s.Equal(strconv.FormatInt(start+n*(n-1)/2, 10), got.String())
	if heapSweeps {
		s.Positive(ReadCollectStats().Swept-swept, "no box was freed")
		s.Less(heapOwned(owner), n, "the owner kept every box")
	}
}

// runawayNativesSuite pins the ceiling on natives that allocate in proportion
// to an int argument.
type runawayNativesSuite struct {
	suite.Suite
	vm *VM
}

func TestRunawayNativesSuite(t *testing.T) { suite.Run(t, new(runawayNativesSuite)) }

func (s *runawayNativesSuite) SetupTest() { s.vm = NewVM(context.Background()) }

func (s *runawayNativesSuite) repeat(str string, n int64) (Value, error) {
	return stringMethod(s.vm, StringValue(str), "repeat").Fn(context.Background(), []Value{IntValue(n)})
}

func (s *runawayNativesSuite) TestRepeatOverTheCeilingNamesTheLimitAndTheRequest() {
	_, err := s.repeat("a", maxNativeBytes+1)
	s.ErrorContains(err, "str.repeat")
	s.ErrorContains(err, strconv.FormatInt(maxNativeBytes+1, 10))
	s.ErrorContains(err, strconv.FormatInt(maxNativeBytes, 10))
}

func (s *runawayNativesSuite) TestRepeatCountsTheReceiverLengthTowardTheCeiling() {
	long := strings.Repeat("ab", 8)
	_, err := s.repeat(long, maxNativeBytes/int64(len(long))+1)
	s.ErrorContains(err, "str.repeat")
}

func (s *runawayNativesSuite) TestRepeatOfTheLargestIntOnALongReceiverIsRefused() {
	_, err := s.repeat(strings.Repeat("ab", 8), 1<<46)
	s.ErrorContains(err, "str.repeat")
}

func (s *runawayNativesSuite) TestRepeatUnderTheCeilingBuilds() {
	v, err := s.repeat("ab", 3)
	s.Require().NoError(err)
	s.Equal("ababab", v.AsString())
}

func (s *runawayNativesSuite) TestRepeatOfEmptyIgnoresAHugeCount() {
	v, err := s.repeat("", math.MaxInt64)
	s.Require().NoError(err)
	s.Equal("", v.AsString())
}

func (s *runawayNativesSuite) TestRangeToListOverTheCeilingNamesTheLimit() {
	r := alloc(s.vm, tagRange, &rangeObj{Lo: 0, Hi: math.MaxInt64})
	_, err := rngMethod(s.vm, r, "toList").Fn(context.Background(), nil)
	s.ErrorContains(err, "rng.toList")
	s.ErrorContains(err, strconv.FormatInt(maxNativeItems, 10))
}

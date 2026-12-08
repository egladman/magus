package vm

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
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

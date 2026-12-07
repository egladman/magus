package buzz

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
)

const accumulateSource = `
fun pad() > str {
    return "0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz";
}

export fun interp(n: int) > str {
    var acc = "";
    foreach (i in 0..n) {
        acc = "{acc}{pad()}{i}\n";
    }
    return acc;
}

export fun plus(n: int) > str {
    var acc = "";
    foreach (i in 0..n) {
        acc = acc + "{pad()}{i}\n";
    }
    return acc;
}

export fun plusLiteral(n: int) > str {
    var acc = "";
    foreach (_i in 0..n) {
        acc = acc + "0123456789abcdefghijklmnopqrstuvwxyz";
    }
    return acc;
}

export fun copied(n: int) > str {
    var acc = "";
    foreach (i in 0..n) {
        acc = "{acc}{pad()}{i}\n";
    }
    final size = acc.len();
    return if (size >= 0) acc else "";
}

export fun extend(seed: str, n: int) > str {
    var acc = seed;
    foreach (_i in 0..n) {
        acc = "{acc}xy";
    }
    return acc;
}

export fun snapshot(n: int, at: int) > str {
    var acc = "";
    var kept = "";
    foreach (i in 0..n) {
        acc = "{acc}{pad()}";
        if (i == at) {
            kept = acc;
        }
    }
    return kept;
}

export fun two(n: int) > str {
    var left = "";
    var right = "";
    foreach (i in 0..n) {
        left = "{left}{pad()}{i}";
        right = "{right}{i}{pad()}";
    }
    return left + right;
}

export fun nested(depth: int) > str {
    var acc = "";
    foreach (_i in 0..40) {
        acc = "{acc}{pad()}";
    }
    if (depth > 0) {
        acc = "{acc}{nested(depth - 1)}";
    }
    return acc;
}

export fun caught(n: int) > str {
    var acc = "";
    foreach (i in 0..n) {
        try {
            acc = "{acc}{pad()}{fail(i)}";
        } catch (_err: str) {
            acc = "{acc}!";
        }
    }
    return acc;
}

fun fail(i: int) > str !> str {
    if (i % 2 == 1) {
        throw "odd";
    }
    return "";
}
`

const accumulatePad = "0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz"

type AccumulateSuite struct {
	suite.Suite
	ctx  context.Context
	sess *Session
}

func TestAccumulate(t *testing.T) { suite.Run(t, new(AccumulateSuite)) }

func (s *AccumulateSuite) SetupTest() {
	s.ctx = context.Background()
	s.sess = NewSession(s.ctx, WithCollection())
	s.Require().NoError(s.sess.Exec(s.ctx, accumulateSource))
}

func (s *AccumulateSuite) call(name string, args ...vmpackage.Value) vmpackage.Value {
	v, err := s.sess.CallValue(s.ctx, s.sess.GetGlobal(name), args)
	s.Require().NoError(err)
	return v
}

// keep calls name and pins the result, as a host does for a value it holds.
func (s *AccumulateSuite) keep(name string, args ...vmpackage.Value) vmpackage.Value {
	v := s.call(name, args...)
	pin := s.sess.Pin(v)
	s.T().Cleanup(pin.Release)
	return v
}

func lined(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(accumulatePad)
		b.WriteString(strconv.Itoa(i))
		b.WriteByte('\n')
	}
	return b.String()
}

func (s *AccumulateSuite) TestInterpolationBuildsEveryLine() {
	for _, n := range []int{0, 1, 13, 14, 15, 400} {
		s.Equal(lined(n), s.call("interp", vmpackage.IntValue(int64(n))).AsString(), "n=%d", n)
	}
}

func (s *AccumulateSuite) TestPlusBuildsEveryLine() {
	for _, n := range []int{0, 1, 13, 14, 15, 400} {
		s.Equal(lined(n), s.call("plus", vmpackage.IntValue(int64(n))).AsString(), "n=%d", n)
	}
	s.Equal(strings.Repeat(accumulatePad[:36], 300), s.call("plusLiteral", vmpackage.IntValue(300)).AsString())
}

func (s *AccumulateSuite) TestSecondCallBuildsTheSameStr() {
	first := s.keep("interp", vmpackage.IntValue(400))
	second := s.keep("interp", vmpackage.IntValue(400))
	s.Equal(lined(400), first.AsString())
	s.Equal(lined(400), second.AsString())
}

func (s *AccumulateSuite) TestOtherReadTakesTheCopyingPath() {
	s.Equal(lined(400), s.call("copied", vmpackage.IntValue(400)).AsString())
}

func (s *AccumulateSuite) TestSeedIsNotGrownInPlace() {
	seed := s.keep("interp", vmpackage.IntValue(400))
	want := lined(400)
	first := s.keep("extend", seed, vmpackage.IntValue(3))
	second := s.keep("extend", seed, vmpackage.IntValue(2))
	s.Equal(want, seed.AsString())
	s.Equal(want+"xyxyxy", first.AsString())
	s.Equal(want+"xyxy", second.AsString())
}

func (s *AccumulateSuite) TestResultIsNotGrownByALaterCall() {
	first := s.keep("extend", vmpackage.StringValue("ab"), vmpackage.IntValue(1000))
	again := s.keep("extend", first, vmpackage.IntValue(1))
	s.Equal("ab"+strings.Repeat("xy", 1000), first.AsString())
	s.Equal("ab"+strings.Repeat("xy", 1001), again.AsString())
}

func (s *AccumulateSuite) TestSnapshotKeepsItsLength() {
	got := s.call("snapshot", vmpackage.IntValue(100), vmpackage.IntValue(40)).AsString()
	s.Equal(strings.Repeat(accumulatePad, 41), got)
}

func (s *AccumulateSuite) TestTwoAccumulatorsStayApart() {
	var left, right strings.Builder
	for i := range 200 {
		n := strconv.Itoa(i)
		left.WriteString(accumulatePad + n)
		right.WriteString(n + accumulatePad)
	}
	s.Equal(left.String()+right.String(), s.call("two", vmpackage.IntValue(200)).AsString())
}

func (s *AccumulateSuite) TestRecursionKeepsEachActivationsStr() {
	got := s.call("nested", vmpackage.IntValue(3)).AsString()
	s.Equal(strings.Repeat(accumulatePad, 160), got)
}

func (s *AccumulateSuite) TestThrowInAPartLeavesTheStr() {
	var want strings.Builder
	for i := range 60 {
		if i%2 == 1 {
			want.WriteString("!")
		} else {
			want.WriteString(accumulatePad)
		}
	}
	s.Equal(want.String(), s.call("caught", vmpackage.IntValue(60)).AsString())
}

// BenchmarkStringAccumulate builds one long str in a function. Under proved
// nothing else reads the local, so it grows in place. Under copied a second
// read makes every step a new str over the shared buffer.
func BenchmarkStringAccumulate(b *testing.B) {
	ctx := context.Background()
	sess := NewSession(ctx, WithCollection())
	if err := sess.Exec(ctx, accumulateSource); err != nil {
		b.Fatal(err)
	}
	for _, size := range []struct {
		name  string
		lines int64
	}{{"1e3", 1000}, {"1e4", 10000}} {
		for _, fn := range []struct{ name, fun string }{{"proved", "interp"}, {"copied", "copied"}} {
			b.Run(size.name+"/"+fn.name, func(b *testing.B) {
				b.ReportAllocs()
				args := []vmpackage.Value{vmpackage.IntValue(size.lines)}
				for b.Loop() {
					if _, err := sess.CallValue(ctx, sess.GetGlobal(fn.fun), args); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

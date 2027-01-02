//go:build e2e

package buzz

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// lifetimeProgram is the Buzz the value lifetime and collecting suites call into.
const lifetimeProgram = `
var freed = 0;
var lost = 0;

object Point { x: int, y: int }

object Handle {
    id: int,

    fun collect() > void {
        freed = freed + 1;
        if (this.id < 0) {
            lost = lost + 1;
        }
    }
}

fun hold(n: int) > Handle {
    return Handle{ id = n };
}

fun lostCount(n: int) > int {
    return lost;
}

fun make(n: int) > Point {
    return Point{ x = n, y = n * 2 };
}

fun sum(p: Point) > int {
    return p.x + p.y;
}

fun churn(n: int) > int {
    final points = mut [<Point>];
    for (var i = 0; i < 50; i = i + 1) {
        points.append(Point{ x = i, y = n });
    }
    var total = 0;
    foreach (p in points) {
        total = total + p.x;
    }
    return total;
}

fun open(n: int) > int {
    final handle = Handle{ id = n };
    return handle.id;
}

fun collected(n: int) > int {
    return freed;
}

fun count(n: int) > void *> int? {
    for (var i = 0; i < n; i = i + 1) {
        _ = yield i;
    }
}
`

// churnTotal is what churn returns: the sum of 0 through 49.
const churnTotal = 1225

// longSessionProgram is the Buzz a long session calls again and again.
const longSessionProgram = `
object Point { x: int, y: int }

fun churn(n: int) > int {
    final points = mut [<Point>];
    for (var i = 0; i < 50; i = i + 1) {
        points.append(Point{ x = i, y = n });
    }
    var total = 0;
    foreach (p in points) {
        total = total + p.x;
    }
    return total;
}

fun label(n: int) > str {
    return "row {n}";
}

fun wide(n: int) > str {
    var text = "";
    for (var i = 0; i < 40; i = i + 1) {
        text = text + "row {n} column {i} of a line wide enough to pass a kilobyte; ";
    }
    return text;
}
`

// longSessionCalls is how many calls a session answers after warming up. A host
// that keeps one session open, such as a page, makes this many in minutes.
const longSessionCalls = 5000

// stillHeld reports what the process still holds once Go has collected: the
// live objects in the value table and the bytes on Go's heap.
func stillHeld() (objects int, heapBytes int64) {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return vm.ReadHeapStats().Objects, int64(m.HeapAlloc)
}

// valueLifetimeSuite pins what a host relies on when it keeps a value while
// its session goes on answering calls. Each has to hold whenever a session
// frees its values.
type valueLifetimeSuite struct {
	suite.Suite
	ctx  context.Context
	sess *Session
}

func TestValueLifetimeSuite(t *testing.T) {
	suite.Run(t, new(valueLifetimeSuite))
}

func (s *valueLifetimeSuite) SetupTest() {
	s.ctx = context.Background()
	s.sess = s.open()
}

func (s *valueLifetimeSuite) open() *Session {
	sess := NewSession(s.ctx)
	s.T().Cleanup(func() { _ = sess.Close() })
	s.Require().NoError(sess.Exec(s.ctx, lifetimeProgram))
	return sess
}

func (s *valueLifetimeSuite) call(sess *Session, name string, args ...vm.Value) vm.Value {
	got, err := sess.CallValue(s.ctx, sess.GetGlobal(name), args)
	s.Require().NoError(err)
	return got
}

func (s *valueLifetimeSuite) churn(sess *Session, calls int) {
	for i := range calls {
		s.Require().Equal(vm.IntValue(churnTotal), s.call(sess, "churn", vm.IntValue(int64(i))))
	}
}

func (s *valueLifetimeSuite) TestAValueTheHostKeepsReadsTheSameAfterLaterCalls() {
	point := s.call(s.sess, "make", vm.IntValue(7))
	defer s.sess.Pin(point).Release()

	s.churn(s.sess, 2000)

	s.Equal(vm.IntValue(21), s.call(s.sess, "sum", point))
}

func (s *valueLifetimeSuite) TestAnotherSessionReadsAKeptSessionsValuesWhileItRuns() {
	maker := s.open()
	point := s.call(maker, "make", vm.IntValue(7))
	sum := maker.GetGlobal("sum")
	defer maker.Pin(point).Release()
	release := maker.Keep()
	defer release()
	reader := s.open()

	for range 5 {
		s.churn(maker, 200)
		got, err := reader.CallValue(s.ctx, sum, []vm.Value{point})
		s.Require().NoError(err)
		s.Equal(vm.IntValue(21), got)
	}

	s.Require().NoError(maker.Close())
	got, err := reader.CallValue(s.ctx, sum, []vm.Value{point})
	s.Require().NoError(err)
	s.Equal(vm.IntValue(21), got, "a kept session's values outlive its Close")
}

func (s *valueLifetimeSuite) TestAHostDrivenFiberResumesAfterLaterCalls() {
	fiber, err := s.sess.NewFiber(s.ctx, s.sess.GetGlobal("count"), []vm.Value{vm.IntValue(3)})
	s.Require().NoError(err)
	defer s.sess.Pin(fiber).Release()

	for want := range 3 {
		got, err := s.sess.ResumeFiber(s.ctx, fiber)
		s.Require().NoError(err)
		s.Equal(vm.IntValue(int64(want)), got)
		s.churn(s.sess, 500)
	}
}

func (s *valueLifetimeSuite) TestASessionAnswersWhileOthersOpenAndClose() {
	var others sync.WaitGroup
	others.Go(func() {
		for range 200 {
			sess := NewSession(s.ctx)
			if err := sess.Exec(s.ctx, lifetimeProgram); err != nil {
				s.T().Error(err)
				return
			}
			if _, err := sess.CallValue(s.ctx, sess.GetGlobal("churn"), []vm.Value{vm.IntValue(1)}); err != nil {
				s.T().Error(err)
			}
			if err := sess.Close(); err != nil {
				s.T().Error(err)
			}
		}
	})

	point := s.call(s.sess, "make", vm.IntValue(7))
	defer s.sess.Pin(point).Release()
	s.churn(s.sess, 2000)
	others.Wait()

	s.Equal(vm.IntValue(21), s.call(s.sess, "sum", point))
}

func (s *valueLifetimeSuite) opens(calls int) {
	for i := range calls {
		s.call(s.sess, "open", vm.IntValue(int64(i)))
	}
}

func (s *valueLifetimeSuite) TestAPinnedValueIsNotCollectedUntilReleased() {
	pin := s.sess.Pin(s.call(s.sess, "hold", vm.IntValue(-1)))

	s.opens(1000)
	s.Equal(vm.IntValue(0), s.call(s.sess, "lostCount", vm.IntValue(0)), "collected while pinned")

	pin.Release()
	s.opens(1000)
	s.Equal(vm.IntValue(1), s.call(s.sess, "lostCount", vm.IntValue(0)), "kept after its release")
}

func (s *valueLifetimeSuite) TestAResultTheHostDoesNotPinIsCollectedAfterLaterCalls() {
	s.call(s.sess, "hold", vm.IntValue(-1))

	s.opens(1000)

	s.Equal(vm.IntValue(1), s.call(s.sess, "lostCount", vm.IntValue(0)))
}

func (s *valueLifetimeSuite) TestCollectablesDroppedAcrossCallsAreCollected() {
	for i := range 1000 {
		s.call(s.sess, "open", vm.IntValue(int64(i)))
	}

	s.NotEqual(vm.IntValue(0), s.call(s.sess, "collected", vm.IntValue(0)),
		"collect() ran on none of 1000 handles that earlier calls dropped")
}

// collectingSuite pins what a host may rely on once a session frees values while
// it runs: pins, the last result, globals and collectable instances.
type collectingSuite struct {
	suite.Suite
	ctx  context.Context
	sess *Session
}

func TestCollectingSuite(t *testing.T) {
	suite.Run(t, new(collectingSuite))
}

func (s *collectingSuite) SetupTest() {
	s.ctx = context.Background()
	s.sess = NewSession(s.ctx, WithCollection())
	s.T().Cleanup(func() { _ = s.sess.Close() })
	s.Require().NoError(s.sess.Exec(s.ctx, lifetimeProgram))
}

func (s *collectingSuite) call(name string, args ...vm.Value) vm.Value {
	got, err := s.sess.CallValue(s.ctx, s.sess.GetGlobal(name), args)
	s.Require().NoError(err)
	return got
}

// churn makes garbage worth many collections and checks each call's answer.
func (s *collectingSuite) churn() {
	for i := range 2000 {
		s.Require().Equal(vm.IntValue(churnTotal), s.call("churn", vm.IntValue(int64(i))))
	}
}

func (s *collectingSuite) TestALongCallSequenceCollects() {
	if vm.ReadHeapStats().Objects == 0 {
		s.T().Skip("this build has no value table: Go's collector frees its values")
	}
	before := vm.ReadCollectStats()

	s.churn()

	after := vm.ReadCollectStats()
	s.Greater(after.Collections, before.Collections)
	s.Greater(after.Swept, before.Swept)
}

func (s *collectingSuite) TestAPinnedValueReadsTheSameAfterCollections() {
	pin := s.sess.Pin(s.call("make", vm.IntValue(7)))
	defer pin.Release()

	s.churn()

	s.Equal(vm.IntValue(21), s.call("sum", pin.Value()))
}

func (s *collectingSuite) TestAResultIsValidUntilTheNextCall() {
	for range 20000 {
		point := s.call("make", vm.IntValue(7))
		s.Require().Equal(vm.IntValue(21), s.call("sum", point))
	}
}

func (s *collectingSuite) TestAPinnedFiberResumesAfterCollections() {
	fiber, err := s.sess.NewFiber(s.ctx, s.sess.GetGlobal("count"), []vm.Value{vm.IntValue(3)})
	s.Require().NoError(err)
	pin := s.sess.Pin(fiber)
	defer pin.Release()

	for want := range 3 {
		got, err := s.sess.ResumeFiber(s.ctx, pin.Value())
		s.Require().NoError(err)
		s.Equal(vm.IntValue(int64(want)), got)
		s.churn()
	}
}

// collect() reads its receiver, so a free must never run ahead of it.
func (s *collectingSuite) TestACollectorStillReadsItsReceiver() {
	for i := range 3000 {
		s.call("open", vm.IntValue(int64(i)))
	}

	s.NotEqual(vm.IntValue(0), s.call("collected", vm.IntValue(0)))
	s.Equal(vm.IntValue(0), s.call("lostCount", vm.IntValue(0)))
}

// A test block's body is named only by the session's own list of them.
func (s *collectingSuite) TestATestBlockWaitsForItsTurn() {
	s.Require().NoError(s.sess.Exec(s.ctx, `
test "first" {}
test "second" {}
`))

	s.churn()

	for _, block := range s.sess.Tests() {
		_, err := s.sess.CallValue(s.ctx, block.Fn, nil)
		s.NoError(err, block.Name)
	}
}

func (s *collectingSuite) TestAClosedSessionLeavesNothing() {
	before := vm.ReadHeapStats().Objects

	for range 20 {
		s.Require().NoError(NewSession(s.ctx, WithCollection()).Close())
	}

	s.LessOrEqual(vm.ReadHeapStats().Objects, before, "a closed session kept slots")
}

// nestedProgram runs each callback builtin over values only the builtin still
// holds, with a callback that makes garbage. It needs lifetimeProgram.
const nestedProgram = `
fun row(n: int) > mut [Point] {
    final points = mut [<Point>];
    for (var i = 0; i < n; i = i + 1) {
        points.append(Point{ x = i, y = 1 });
    }
    return points;
}

fun table(n: int) > mut {str: Point} {
    final points = mut {<str: Point>};
    for (var i = 0; i < n; i = i + 1) {
        points["p{i}"] = Point{ x = i, y = 1 };
    }
    return points;
}

fun grind(n: int) > Point {
    for (var i = 0; i < 30; i = i + 1) {
        _ = churn(i);
    }
    return Point{ x = n, y = n * 2 };
}

fun mapped(n: int) > int {
    final points = row(n).map(fun (index: int, p: Point) > Point {
        _ = churn(index);
        return Point{ x = p.x, y = index };
    });
    var total = 0;
    foreach (p in points) {
        total = total + p.x + p.y;
    }
    return total;
}

fun filtered(n: int) > int {
    final points = row(n);
    final even = points.filter(fun (index: int, p: Point) > bool {
        if (index == 0) {
            while (points.len() > 0) {
                _ = points.pop();
            }
        }
        _ = churn(index);
        return p.x % 2 == 0;
    });
    var total = 0;
    foreach (p in even) {
        total = total + p.x;
    }
    return total;
}

fun reduced(n: int) > int {
    final sum = row(n).reduce(fun (index: int, p: Point, acc: Point) > Point {
        _ = churn(index);
        return Point{ x = acc.x + p.x, y = 0 };
    }, initial: Point{ x = 0, y = 0 });
    return sum.x;
}

fun sorted(n: int) > int {
    final points = row(n);
    _ = points.sort(fun (left: Point, right: Point) > bool {
        _ = churn(left.x);
        return left.x > right.x;
    });
    return points[0].x * 1000 + points[n - 1].x;
}

fun mapMapped(n: int) > int {
    final points = table(n).map(fun (key: str, p: Point) => .{
        key = "{key}!{churn(p.x)}",
        value = Point{ x = p.x, y = 2 },
    });
    var total = 0;
    foreach (key, p in points) {
        total = total + p.x + p.y + key.len();
    }
    return total;
}

fun mapFiltered(n: int) > int {
    final even = table(n).filter(fun (key: str, p: Point) > bool {
        _ = churn(p.x);
        return p.x % 2 == 0;
    });
    var total = 0;
    foreach (key, p in even) {
        total = total + p.x;
    }
    return total;
}

fun mapReduced(n: int) > int {
    final sum = table(n).reduce(fun (key: str, p: Point, acc: Point) > Point {
        _ = churn(p.x);
        return Point{ x = acc.x + p.x, y = 0 };
    }, initial: Point{ x = 0, y = 0 });
    return sum.x;
}

fun mapSorted(n: int) > int {
    final points = table(n);
    _ = points.sort(fun (left: str, right: str) > bool {
        _ = churn(left.len());
        return left > right;
    });
    var first = -1;
    foreach (key, p in points) {
        if (first < 0) {
            first = p.x;
        }
    }
    return first;
}

fun gather(collect: fun () > [Point]) > int {
    var total = 0;
    foreach (p in collect()) {
        total = total + p.x + p.y;
    }
    return total;
}
`

// nestedBuiltins names nestedProgram's functions, one per callback builtin.
var nestedBuiltins = []string{
	"mapped", "filtered", "reduced", "sorted",
	"mapMapped", "mapFiltered", "mapReduced", "mapSorted",
}

// nested opens a session over lifetimeProgram, nestedProgram and throwingProgram,
// and returns a func that calls one of their functions.
func (s *collectingSuite) nested(opts ...Option) (*Session, func(name string, args ...vm.Value) vm.Value) {
	sess := NewSession(s.ctx, opts...)
	s.T().Cleanup(func() { _ = sess.Close() })
	s.Require().NoError(sess.Exec(s.ctx, lifetimeProgram+nestedProgram+throwingProgram))
	return sess, func(name string, args ...vm.Value) vm.Value {
		got, err := sess.CallValue(s.ctx, sess.GetGlobal(name), args)
		s.Require().NoError(err, name)
		return got
	}
}

// A builtin holds its working values in Go while its callbacks run. A session
// that never frees gives the answer each must still give.
func (s *collectingSuite) TestACallbackBuiltinKeepsItsValuesWhileItsCallbacksCollect() {
	_, plain := s.nested()
	_, call := s.nested(WithCollection())
	rows := vm.IntValue(300)
	if vm.CollectsEagerly {
		rows = vm.IntValue(12) // eager collection also runs when each callback returns
	}

	for _, name := range nestedBuiltins {
		s.Equal(plain(name, rows), call(name, rows), name)
	}
}

// One call that runs every callback in a nested interpreter still collects.
func (s *collectingSuite) TestACallCollectsWhileItsCallbacksRun() {
	if vm.ReadHeapStats().Objects == 0 {
		s.T().Skip("this build has no value table: Go's collector frees its values")
	}
	_, call := s.nested(WithCollection())
	before := vm.ReadCollectStats()

	call("mapped", vm.IntValue(2000))

	after := vm.ReadCollectStats()
	s.Greater(after.Collections-before.Collections, 2, "the collection waited for the call to return")
	s.Equal(before.Deferred, after.Deferred)
}

// A native that calls back into the session holds every result in Go until it
// returns, while the calls between make garbage.
func (s *collectingSuite) TestANativeKeepsEveryResultOfTheCallsItMakes() {
	sess, call := s.nested(WithCollection())
	grind := sess.GetGlobal("grind")
	calls := 200
	if vm.CollectsEagerly {
		calls = 6
	}
	collect := vm.DirectValue("collect", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		points := make([]vm.Value, 0, calls)
		for i := range calls {
			point, err := sess.CallValue(ctx, grind, []vm.Value{vm.IntValue(int64(i))})
			if err != nil {
				return vm.Null, err
			}
			points = append(points, point)
		}
		return vm.ListValue(points), nil
	})
	defer sess.Pin(collect).Release()
	before := vm.ReadCollectStats()

	// Each point is x = i, y = 2i, so the sum is three times 0 up to calls.
	s.Equal(vm.IntValue(int64(3*calls*(calls-1)/2)), call("gather", collect))

	if vm.ReadHeapStats().Objects != 0 {
		s.Greater(vm.ReadCollectStats().Collections-before.Collections, 2)
	}
}

// throwingProgram catches objects that crossed Go or a finished fiber. It needs
// lifetimeProgram.
const throwingProgram = `
fun fail(n: int) > void !> Point {
    throw Point{ x = n, y = n };
}

fun caught(relay: fun () > void !> any) > int {
    try {
        relay();
    } catch (p: Point) {
        return p.x + p.y;
    }
    return -1;
}

fun fails(n: int) > int *> int? !> Point {
    _ = yield n;
    throw Point{ x = n, y = n };
}

fun finish(fiber: fib<int, int?>) > void {
    _ = resume fiber;
    try {
        _ = resume fiber;
    } catch (_: Point) {}
}

fun rethrown(n: int) > int {
    final fiber = &fails(n);
    finish(fiber);
    for (var i = 0; i < 200; i = i + 1) {
        _ = churn(i);
    }
    try {
        _ = resolve fiber;
    } catch (p: Point) {
        return p.x + p.y;
    }
    return -1;
}

fun popper(n: int) > fun () > Point? {
    final points = mut [Point{ x = n, y = n }];
    return points.pop;
}

fun popped(n: int) > int {
    final pop = popper(n);
    for (var i = 0; i < 200; i = i + 1) {
        _ = churn(i);
    }
    return pop()?.x ?? -1;
}
`

// A native that cleans up after a failed call returns the throw later, as a
// deferred release does. The throw is all that names the object by then.
func (s *collectingSuite) TestAThrownObjectSurvivesTheNativeItCrosses() {
	sess, call := s.nested(WithCollection())
	fail, churn := sess.GetGlobal("fail"), sess.GetGlobal("churn")
	relay := vm.DirectValue("relay", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		_, thrown := sess.CallValue(ctx, fail, []vm.Value{vm.IntValue(21)})
		for i := range 200 {
			if _, err := sess.CallValue(ctx, churn, []vm.Value{vm.IntValue(int64(i))}); err != nil {
				return vm.Null, err
			}
		}
		return vm.Null, thrown
	})

	s.Equal(vm.IntValue(42), call("caught", relay))
}

func (s *collectingSuite) TestAFinishedFiberKeepsTheObjectItThrew() {
	_, call := s.nested(WithCollection())

	s.Equal(vm.IntValue(42), call("rethrown", vm.IntValue(21)))
}

func (s *collectingSuite) TestABoundBuiltinKeepsItsReceiver() {
	_, call := s.nested(WithCollection())

	s.Equal(vm.IntValue(21), call("popped", vm.IntValue(21)))
}

type longSessionSuite struct {
	suite.Suite
	ctx  context.Context
	sess *Session
}

func TestLongSessionSuite(t *testing.T) {
	suite.Run(t, new(longSessionSuite))
}

func (s *longSessionSuite) SetupTest() {
	s.ctx = context.Background()
	s.sess = NewSession(s.ctx, WithCollection())
	s.T().Cleanup(func() { _ = s.sess.Close() })
	s.Require().NoError(s.sess.Exec(s.ctx, longSessionProgram))
}

func (s *longSessionSuite) call(name string, n int) {
	_, err := s.sess.CallValue(s.ctx, s.sess.GetGlobal(name), []vm.Value{vm.IntValue(int64(n))})
	s.Require().NoError(err)
}

func (s *longSessionSuite) TestALongSessionFreesEachCallsValues() {
	for i := range 200 {
		s.call("churn", i)
	}
	objectsBefore, heapBefore := stillHeld()

	for i := range longSessionCalls {
		s.call("churn", i)
	}

	objectsAfter, heapAfter := stillHeld()
	// The two samples can sit anywhere between two collections.
	s.Less(objectsAfter-objectsBefore, vm.CollectFloor+500, "live objects grew with the number of calls")
	if !vm.PoisonsFreedSlots {
		s.Less(heapAfter-heapBefore, int64(1<<20), "Go's heap grew with the number of calls")
	}
}

func (s *longSessionSuite) TestALongSessionFreesStringsNothingHolds() {
	for i := range 200 {
		s.call("label", i)
	}
	stillHeld()
	internedBefore := vm.ReadHeapStats().InternedStrings

	for i := range longSessionCalls {
		s.call("label", 1000+i)
	}

	stillHeld()
	s.Less(vm.ReadHeapStats().InternedStrings-internedBefore, 500, "interned strings grew with the number of calls")
}

func (s *longSessionSuite) TestALongSessionFreesLongStringsItBuilt() {
	for i := range 200 {
		s.call("wide", i)
	}
	stillHeld()
	before := vm.ReadHeapStats()

	for i := range longSessionCalls {
		s.call("wide", 1000+i)
	}

	stillHeld()
	after := vm.ReadHeapStats()
	s.Less(after.BufferedStrings-before.BufferedStrings, 500, "built strings grew with the number of calls")
	s.Less(after.UnownedObjects-before.UnownedObjects, 500, "slots no session owns grew with the number of calls")
}

func (s *longSessionSuite) TestALongSessionFreesStringsAHostHandsIt() {
	s.Require().NoError(s.sess.Exec(s.ctx, `
fun relay(make: fun (n: int) > [str], n: int) > int {
    return make(n).len();
}
`))
	relay := s.sess.GetGlobal("relay")
	names := vm.DirectValue("names", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		n := args[0].AsInt()
		return vm.ListValue([]vm.Value{
			vm.StringValue(fmt.Sprintf("host row %d", n)),
			vm.StringValue(fmt.Sprintf("host column %d", n)),
		}), nil
	})
	defer s.sess.Pin(names).Release()
	call := func(n int) {
		_, err := s.sess.CallValue(s.ctx, relay, []vm.Value{names, vm.IntValue(int64(n))})
		s.Require().NoError(err)
	}
	for i := range 200 {
		call(i)
	}
	stillHeld()
	before := vm.ReadHeapStats()

	for i := range longSessionCalls {
		call(1000 + i)
	}

	stillHeld()
	after := vm.ReadHeapStats()
	s.Less(after.InternedStrings-before.InternedStrings, 500, "interned strings grew with the number of calls")
	s.Less(after.Objects-before.Objects, vm.CollectFloor+500, "live slots grew with the number of calls")
	s.Less(after.UnownedObjects-before.UnownedObjects, 500, "slots no session owns grew with the number of calls")
}

package ffi

import (
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/daemon"
	"math"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type hostConversionBoundsSuite struct {
	suite.Suite
}

func TestHostConversionBoundsSuite(t *testing.T) {
	suite.Run(t, new(hostConversionBoundsSuite))
}

func (s *hostConversionBoundsSuite) TestSelfContainingListIsRefused() {
	list := vm.ListValue(make([]vm.Value, 1))
	list.ListItems()[0] = list
	_, err := ValueToAny(list)
	s.Require().Error(err)
	s.Contains(err.Error(), "cycle")
}

func (s *hostConversionBoundsSuite) TestSelfContainingMapIsRefused() {
	m := vm.NewMap()
	m.MapSet("self", m)
	_, err := ValueToAny(m)
	s.Require().Error(err)
	s.Contains(err.Error(), "cycle")
}

func (s *hostConversionBoundsSuite) TestDeepNestIsRefused() {
	v := vm.ListValue([]vm.Value{vm.IntValue(1)})
	for i := 0; i < 100000; i++ {
		v = vm.ListValue([]vm.Value{v})
	}
	_, err := ValueToAny(v)
	s.Require().Error(err)
	s.Contains(err.Error(), "deep")
}

func (s *hostConversionBoundsSuite) TestSharedChildIsNotACycle() {
	child := vm.ListValue([]vm.Value{vm.IntValue(1)})
	got, err := ValueToAny(vm.ListValue([]vm.Value{child, child}))
	s.Require().NoError(err)
	s.Equal([]any{[]any{int64(1)}, []any{int64(1)}}, got)
}

func (s *hostConversionBoundsSuite) TestOrdinaryNestedValueConverts() {
	m := vm.NewMap()
	m.MapSet("xs", vm.ListValue([]vm.Value{vm.IntValue(1), vm.StringValue("a")}))
	got, err := ValueToAny(m)
	s.Require().NoError(err)
	s.Equal(map[string]any{"xs": []any{int64(1), "a"}}, got)
}

func TestOptStrValCrossesNilAsNull(t *testing.T) {
	assert.True(t, OptStringVal(nil).IsNull())
	empty := ""
	got := OptStringVal(&empty)
	require.True(t, got.IsString(), "an empty string is a value, not an absence")
	assert.Equal(t, "", got.AsString())
}

func TestResultValueHoldsTheValueAndNoError(t *testing.T) {
	got, err := ValueToAny(ResultValue(vm.StringValue("abc")))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"value": "abc", "error": nil}, got)
}

func TestResultErrorCarriesABareErrorsMessage(t *testing.T) {
	got, err := ValueToAny(ResultError(errors.New("no such ref")))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"value": nil,
		"error": map[string]any{"code": "", "message": "no such ref", "url": "", "hint": ""},
	}, got)
}

// codedError is a host error that names its own fields, as a diagnostic does.
type codedError struct{}

func (codedError) Error() string { return "refused" }
func (codedError) BuzzError() map[string]string {
	return map[string]string{"code": "MGS0001", "hint": "try again"}
}

func TestResultErrorKeepsAStructuredErrorsFields(t *testing.T) {
	got, err := ValueToAny(ResultError(fmt.Errorf("fetching: %w", codedError{})))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"value": nil,
		"error": map[string]any{"code": "MGS0001", "message": "fetching: refused", "url": "", "hint": "try again"},
	}, got)
}

func TestEnumArgumentValidatesTypeAndOrdinal(t *testing.T) {
	type selector string
	values := []selector{"first", "second"}
	member := func(name string, backing vm.Value) vm.Value {
		def := vm.EnumDefValue(name, []string{"member"}, []vm.Value{backing})
		cases, ok := def.EnumCases()
		require.True(t, ok)
		return cases[0]
	}
	got, err := EnumArgument([]vm.Value{member("Selector", vm.IntValue(1))}, 0, "Selector", values)
	require.NoError(t, err)
	assert.Equal(t, selector("second"), got)
	for _, args := range [][]vm.Value{
		nil, {vm.StringValue("first")}, {member("Other", vm.IntValue(0))},
		{member("Selector", vm.IntValue(-1))}, {member("Selector", vm.IntValue(2))},
		{member("Selector", vm.StringValue("first"))},
	} {
		_, err := EnumArgument(args, 0, "Selector", values)
		require.ErrorContains(t, err, "Selector")
	}
}

func TestAnyValNamedBuzzObject(t *testing.T) {
	t.Parallel()
	got := AnyVal(types.BuzzObject{"major": 1, "original": "v1.2.3"})
	require.False(t, got.IsNull())
	require.True(t, got.IsMap())
	major, ok := got.MapGet("major")
	require.True(t, ok)
	assert.Equal(t, int64(1), major.AsInt())
	original, ok := got.MapGet("original")
	require.True(t, ok)
	assert.Equal(t, "v1.2.3", original.AsString())
}

func TestAnyMapValNestsBuzzObject(t *testing.T) {
	t.Parallel()
	got := anyMapVal(types.BuzzObject{
		"name":    "v0.3.0",
		"version": types.BuzzObject{"major": 0, "minor": 3},
	})
	require.True(t, got.IsMap())
	inner, ok := got.MapGet("version")
	require.True(t, ok)
	require.True(t, inner.IsMap())
	minor, ok := inner.MapGet("minor")
	require.True(t, ok)
	assert.Equal(t, int64(3), minor.AsInt())
}

// An object a script builds for an Object argument arrives as its field map, like a map
// literal; before, AnyMap read it as absent and the host saw nil.
func TestAnyMapReadsAnObjectInstance(t *testing.T) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()

	require.NoError(t, sess.Exec(ctx, `
		object Retry { attempts: int = 1, note: str = "" }
		final built = Retry{ attempts = 3 };
		final literal = {"attempts": 2};
	`))
	assert.Equal(t, map[string]any{"attempts": int64(3), "note": ""}, mustAnyMap(t, []vm.Value{sess.GetGlobal("built")}))
	assert.Equal(t, map[string]any{"attempts": int64(2)}, mustAnyMap(t, []vm.Value{sess.GetGlobal("literal")}))
	assert.Nil(t, mustAnyMap(t, []vm.Value{vm.StringValue("x")}))
	assert.Nil(t, mustAnyMap(t, nil))
}

func mustAnyMap(t *testing.T, args []vm.Value) map[string]any {
	t.Helper()
	m, err := AnyMap(args, 0)
	require.NoError(t, err)
	return m
}

func TestAnyMapKeepsEntriesUnderNonStrKeys(t *testing.T) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()

	require.NoError(t, sess.Exec(ctx, `
		final ints = {1: "a", 2: "b"};
		final nested = {"k": {2: "z"}};
	`))
	assert.Equal(t, map[string]any{"1": "a", "2": "b"}, mustAnyMap(t, []vm.Value{sess.GetGlobal("ints")}))
	assert.Equal(t, map[string]any{"k": map[string]any{"2": "z"}}, mustAnyMap(t, []vm.Value{sess.GetGlobal("nested")}))
}

// TestStrUnwrapsAnEnumCase covers the second of two breaks that made an inferred
// enum case reach a host method empty.
//
// The compiler lowers both `Enum.case` and an inferred `.case` to the enum MEMBER,
// so a host method declaring an enum argument is handed an enum value, not a str.
// Str returned "" for it, and the host then reported a supplied argument as unset:
// exactly the failure vm.Value.EnumValue's doc calls "the one failure mode a typed
// enum was adopted to prevent". It had been fixed on the decode path and missed here.
func TestStrUnwrapsAnEnumCase(t *testing.T) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()

	require.NoError(t, sess.Exec(ctx, `
		enum<str> SignAlgorithm { Ed25519 = "ed25519" }
		final picked = SignAlgorithm.Ed25519;
	`))
	picked := sess.GetGlobal("picked")
	require.False(t, picked.IsString(), "an enum case is not a str; that is the whole trap")

	assert.Equal(t, "ed25519", String([]vm.Value{picked}, 0),
		"a str-backed enum case must cross as its VALUE")

	// The ordinary cases still behave.
	assert.Equal(t, "plain", String([]vm.Value{vm.StringValue("plain")}, 0))
	assert.Equal(t, "", String([]vm.Value{vm.IntValue(7)}, 0), "a non-str, non-enum is still empty")
	assert.Equal(t, "", String(nil, 0), "a missing arg is still empty")
}

// TestStrUnwrapsOnlyStrBackedEnums: an int-backed enum has no string to give, so it
// must read as empty rather than as some rendering of the number.
func TestStrUnwrapsOnlyStrBackedEnums(t *testing.T) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()

	require.NoError(t, sess.Exec(ctx, `
		enum Level { low, high }
		final picked = Level.high;
	`))
	assert.Equal(t, "", String([]vm.Value{sess.GetGlobal("picked")}, 0))
}

// BenchmarkStr guards the hot path. Str runs for EVERY string argument of every
// host call, so the enum unwrap added to it is the one change in that area that
// could cost something measurable.
//
// The str case is what to watch: it is the overwhelmingly common one, and it now
// runs a tag check before the IsString it always ran. The enum case is rarer and pays
// one extra branch plus the unwrap by definition.
func BenchmarkStr(b *testing.B) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()
	if err := sess.Exec(ctx, `
		enum<str> Alg { Ed25519 = "ed25519" }
		final picked = Alg.Ed25519;
	`); err != nil {
		b.Fatal(err)
	}

	cases := []struct {
		name string
		args []vm.Value
	}{
		{"str", []vm.Value{vm.StringValue("ed25519")}},
		{"enum", []vm.Value{sess.GetGlobal("picked")}},
		{"absent", nil},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				sink = String(c.args, 0)
			}
		})
	}
}

// sink defeats dead-store elimination of the benchmarked call.
var sink string

// A defined type over a basic kind matches no case in AnyVal's type switch, because a
// type switch matches on identity. Before this was handled, every such field crossed as
// NULL: `doctor().checks[0].status` read null rather than "ok", and a magusfile told to
// branch on status was branching on nothing.
func TestAnyValNamedStringType(t *testing.T) {
	got, ok := AnyVal(map[string]any{"status": check.OK}).MapGet("status")
	require.True(t, ok, "status key missing")
	require.True(t, got.IsString(), "a named string crossed as %s, not a string", got.Kind())
	assert.Equal(t, "ok", got.AsString())
}

// The same hole, one type over: TargetRun.state is daemon.TargetRunState.
func TestAnyValNamedStringOnTargetRun(t *testing.T) {
	got, ok := AnyVal(map[string]any{"state": daemon.TargetRunPassed}).MapGet("state")
	require.True(t, ok)
	require.True(t, got.IsString(), "a named string crossed as %s", got.Kind())
	assert.Equal(t, "passed", got.AsString())
}

func TestAnyValKeepsATemplateNestedInAnInterpolation(t *testing.T) {
	inner := types.Template{Strings: []string{"a", "b"}, Interpolations: []types.Interpolation{{Value: "x", Encoding: "go"}}, Source: "case.go.tmpl"}
	got := AnyVal(types.Template{Strings: []string{"", ""}, Interpolations: []types.Interpolation{{Value: inner, Expression: "cases"}}})

	outer, ok := got.MapGet("interpolations")
	require.True(t, ok)
	items := outer.ListItems()
	require.Len(t, items, 1)
	nested, ok := items[0].MapGet("value")
	require.True(t, ok)
	require.True(t, nested.IsMap(), "a nested template crossed as %s", nested.Kind())
	source, _ := nested.MapGet("source")
	assert.Equal(t, "case.go.tmpl", source.AsString())
	strs, _ := nested.MapGet("strings")
	parts := strs.ListItems()
	require.Len(t, parts, 2)
	assert.Equal(t, "b", parts[1].AsString())
	innerItems, _ := nested.MapGet("interpolations")
	values := innerItems.ListItems()
	require.Len(t, values, 1)
	value, _ := values[0].MapGet("value")
	assert.Equal(t, "x", value.AsString())
	encoding, _ := values[0].MapGet("encoding")
	assert.Equal(t, "go", encoding.AsString())
}

// Reflection covers every basic kind, not just string, so the next defined type does
// not reintroduce the same silent null.
func TestAnyValNamedBasicKinds(t *testing.T) {
	type namedInt int
	type namedBool bool
	assert.Equal(t, int64(7), AnyVal(namedInt(7)).AsInt())
	assert.True(t, AnyVal(namedBool(true)).AsBool())

	// A shape the boundary cannot represent still yields null rather than guessing.
	assert.True(t, AnyVal(struct{ X int }{1}).IsNull())
}

// A 64-bit run checks the pass-through; test-386 and test-arm check the default.
// That default is as silent as the one a wrong-typed argument gets.
func TestIntPastTheBuildsIntYieldsTheDefault(t *testing.T) {
	wide := int64(1) << 40
	got := Int([]vm.Value{vm.IntValue(wide)}, 0, -1)
	if wide <= int64(math.MaxInt) {
		assert.Equal(t, wide, int64(got))
	} else {
		assert.Equal(t, -1, got)
	}
}

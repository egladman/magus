package std

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/egladman/magus/libs/codec/json/patch"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// op builds the expected op a constructor emits. Typed, like what it compares against:
// the constructors return spells.Charm rather than hand-built maps, so a field the test
// misspells is now a compile error instead of a silently-absent key.
func op(fields ...string) spells.PatchOp {
	o := spells.PatchOp{Op: patch.OpKind(fields[0]), Path: fields[1]}
	if len(fields) > 2 {
		o.Value = fields[2]
	}
	return o
}

func wantCharm(ops ...spells.PatchOp) spells.Charm {
	return spells.Charm{Ops: ops}
}

func TestCharmConstructors(t *testing.T) {
	ctx := context.Background()
	argv := []string{"run", "ruff", "check", "."}

	assertCharm := func(want spells.Charm, got spells.Charm, err error) {
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	t.Run("append", func(t *testing.T) {
		got, err := CharmAppend(ctx, []string{"-v", "-x"})
		assertCharm(wantCharm(op("add", "/-", "-v"), op("add", "/-", "-x")), got, err)
	})
	t.Run("prepend", func(t *testing.T) {
		got, err := CharmPrepend(ctx, []string{"a", "b"})
		assertCharm(wantCharm(op("add", "/0", "a"), op("add", "/1", "b")), got, err)
	})
	t.Run("after", func(t *testing.T) {
		got, err := CharmAfter(ctx, argv, "check", []string{"--fix"})
		assertCharm(wantCharm(op("add", "/3", "--fix")), got, err)
	})
	t.Run("before", func(t *testing.T) {
		got, err := CharmBefore(ctx, argv, "check", []string{"--fix"})
		assertCharm(wantCharm(op("add", "/2", "--fix")), got, err)
	})
	t.Run("set", func(t *testing.T) {
		got, err := CharmSet(ctx, argv, "check", "format")
		assertCharm(wantCharm(op("replace", "/2", "format")), got, err)
	})
	t.Run("drop", func(t *testing.T) {
		got, err := CharmDrop(ctx, argv, "check")
		assertCharm(wantCharm(spells.PatchOp{Op: "remove", Path: "/2"}), got, err)
	})
	t.Run("move to front", func(t *testing.T) {
		got, err := CharmMove(ctx, argv, "check", "/0")
		assertCharm(wantCharm(spells.PatchOp{Op: "move", From: "/2", Path: "/0"}), got, err)
	})
	t.Run("move to end", func(t *testing.T) {
		got, err := CharmMove(ctx, argv, "run", "/-")
		assertCharm(wantCharm(spells.PatchOp{Op: "move", From: "/0", Path: "/-"}), got, err)
	})
	t.Run("copy to end", func(t *testing.T) {
		got, err := CharmCopy(ctx, argv, "check", "/-")
		assertCharm(wantCharm(spells.PatchOp{Op: "copy", From: "/2", Path: "/-"}), got, err)
	})
	t.Run("test guard", func(t *testing.T) {
		got, err := CharmTest(ctx, argv, "check")
		assertCharm(wantCharm(spells.PatchOp{Op: "test", Path: "/2", Value: "check"}), got, err)
	})
}

// TestCharmAnchorNotFound: a missing anchor is a spell bug surfaced at author time.
func TestCharmAnchorNotFound(t *testing.T) {
	ctx := context.Background()
	_, err := CharmAfter(ctx, []string{"a", "b"}, "missing", []string{"x"})
	assert.Error(t, err, "after with missing anchor: want error")
	_, err = CharmDrop(ctx, []string{"a", "b"}, "missing")
	assert.Error(t, err, "drop with missing anchor: want error")
	_, err = CharmPath(ctx, []string{"a", "b"}, "missing")
	assert.Error(t, err, "path with missing anchor: want error")
	_, err = CharmMove(ctx, []string{"a", "b"}, "missing", "/0")
	assert.Error(t, err, "move with missing anchor: want error")
	// A destination that isn't a JSON Pointer is rejected at author time.
	_, err = CharmMove(ctx, []string{"a", "b"}, "a", "b")
	assert.Error(t, err, "move with non-pointer destination: want error")
}

// TestCharmPath: the path helper resolves an anchor to its 0-based JSON Pointer.
func TestCharmPath(t *testing.T) {
	ctx := context.Background()
	argv := []string{"run", "ruff", "check", "."}
	got, err := CharmPath(ctx, argv, "check")
	require.NoError(t, err)
	assert.Equal(t, "/2", got)
	got, err = CharmPath(ctx, argv, "run")
	require.NoError(t, err)
	assert.Equal(t, "/0", got)
}

// The charm constructors, the decoder that reads them back, and the generated PatchOp
// mirror must all spell the move/copy source the same way. They did not: the
// constructors emitted "from" (the RFC 6902 / JSON name) while the mirror declared
// fromPtr, because `from` is a reserved word in Buzz and no mirror can use it. Nothing
// noticed, because nothing referenced the Buzz name, so a magusfile annotating a charm
// would have read an empty field forever.
func TestCharmMoveUsesTheBuzzFieldName(t *testing.T) {
	got, err := CharmMove(context.Background(), []string{"a", "b", "c"}, "c", "/0")
	require.NoError(t, err)
	require.Len(t, got.Ops, 1)
	assert.Equal(t, "/2", got.Ops[0].From, "the move source is the anchor's index")

	// The name the Buzz side sees comes from the struct tag, which is the point of
	// returning spells.Charm rather than a hand-built map: the constructors used to emit
	// "from" while the generated mirror declared fromPtr, and nothing reconciled them.
	// A tag cannot drift from the field it is written on.
	f, ok := reflect.TypeFor[spells.PatchOp]().FieldByName("From")
	require.True(t, ok)
	assert.Equal(t, "fromPtr", f.Tag.Get("buzz"),
		"`from` is reserved in Buzz, so the mirror and the encoder must both say fromPtr")
	assert.Equal(t, "from,omitempty", f.Tag.Get("json"),
		"the wire form stays RFC 6902's `from`")
}

// covPredicate is the predicate a charm _func constructor takes, answering f.
func covPredicate(f func(string) bool) func(context.Context, string) (bool, error) {
	return func(_ context.Context, s string) (bool, error) { return f(s), nil }
}

// covRaisingPredicate is a predicate that fails instead of answering.
func covRaisingPredicate(err error) func(context.Context, string) (bool, error) {
	return func(context.Context, string) (bool, error) { return false, err }
}

// covIsCheck matches the one argv element the predicate-form tests anchor on.
var covIsCheck = covPredicate(func(s string) bool { return s == "check" })

// TestCharmFuncConstructors is the predicate half of the constructor set: the
// anchor is found by calling back into the VM rather than by string equality, and
// the resulting patch must be identical to the equality form's.
func TestCharmFuncConstructors(t *testing.T) {
	ctx := context.Background()
	argv := []string{"run", "ruff", "check", "."}

	assertCharm := func(t *testing.T, want spells.Charm, got spells.Charm, err error) {
		t.Helper()
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	t.Run("after_func", func(t *testing.T) {
		got, err := CharmAfterFunc(ctx, argv, covIsCheck, []string{"--fix"})
		assertCharm(t, wantCharm(op("add", "/3", "--fix")), got, err)
	})
	t.Run("before_func", func(t *testing.T) {
		got, err := CharmBeforeFunc(ctx, argv, covIsCheck, []string{"--fix", "-v"})
		assertCharm(t, wantCharm(op("add", "/2", "--fix"), op("add", "/3", "-v")), got, err)
	})
	t.Run("set_func", func(t *testing.T) {
		got, err := CharmSetFunc(ctx, argv, covIsCheck, "format")
		assertCharm(t, wantCharm(op("replace", "/2", "format")), got, err)
	})
	t.Run("drop_func", func(t *testing.T) {
		got, err := CharmDropFunc(ctx, argv, covIsCheck)
		assertCharm(t, wantCharm(spells.PatchOp{Op: "remove", Path: "/2"}), got, err)
	})
	t.Run("move_func", func(t *testing.T) {
		got, err := CharmMoveFunc(ctx, argv, covIsCheck, "/0")
		assertCharm(t, wantCharm(spells.PatchOp{Op: "move", From: "/2", Path: "/0"}), got, err)
	})
	t.Run("copy_func", func(t *testing.T) {
		got, err := CharmCopyFunc(ctx, argv, covIsCheck, "/-")
		assertCharm(t, wantCharm(spells.PatchOp{Op: "copy", From: "/2", Path: "/-"}), got, err)
	})
	t.Run("test_func guards the matched element", func(t *testing.T) {
		got, err := CharmTestFunc(ctx, argv, covIsCheck)
		assertCharm(t, wantCharm(spells.PatchOp{Op: "test", Path: "/2", Value: "check"}), got, err)
	})
	t.Run("path_func", func(t *testing.T) {
		got, err := CharmPathFunc(ctx, argv, covIsCheck)
		require.NoError(t, err)
		assert.Equal(t, "/2", got)
	})
}

// TestCharmFuncNoMatch: a predicate that matches nothing is a spell bug, surfaced
// at author time rather than mis-targeting index 0.
func TestCharmFuncNoMatch(t *testing.T) {
	ctx := context.Background()
	argv := []string{"a", "b"}
	never := covPredicate(func(string) bool { return false })

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"after_func", func() error { _, err := CharmAfterFunc(ctx, argv, never, []string{"x"}); return err }},
		{"before_func", func() error { _, err := CharmBeforeFunc(ctx, argv, never, []string{"x"}); return err }},
		{"set_func", func() error { _, err := CharmSetFunc(ctx, argv, never, "x"); return err }},
		{"drop_func", func() error { _, err := CharmDropFunc(ctx, argv, never); return err }},
		{"path_func", func() error { _, err := CharmPathFunc(ctx, argv, never); return err }},
		{"move_func", func() error { _, err := CharmMoveFunc(ctx, argv, never, "/0"); return err }},
		{"copy_func", func() error { _, err := CharmCopyFunc(ctx, argv, never, "/0"); return err }},
		{"test_func", func() error { _, err := CharmTestFunc(ctx, argv, never); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "no argv element matched the predicate")
		})
	}
}

// TestCharmFuncPropagatesAPredicateFailure: a raise inside the VM predicate is the
// caller's error, not a silent "no match".
func TestCharmFuncPropagatesAPredicateFailure(t *testing.T) {
	boom := errors.New("predicate exploded")
	fn := covRaisingPredicate(boom)

	_, err := CharmPathFunc(context.Background(), []string{"a", "b"}, fn)
	assert.ErrorIs(t, err, boom)

	_, err = CharmAfterFunc(context.Background(), []string{"a", "b"}, fn, []string{"x"})
	assert.ErrorIs(t, err, boom)
}

// TestCharmDestinationMustBeAPointer: move and copy validate the destination at
// author time so the hint arrives with the magusfile, not at patch-decode time.
func TestCharmDestinationMustBeAPointer(t *testing.T) {
	ctx := context.Background()
	argv := []string{"run", "ruff", "check", "."}

	for _, to := range []string{"", "check", "0"} {
		_, err := CharmMoveFunc(ctx, argv, covIsCheck, to)
		require.Errorf(t, err, "move_func to %q", to)
		assert.Contains(t, err.Error(), "must be a JSON Pointer")

		_, err = CharmCopyFunc(ctx, argv, covIsCheck, to)
		require.Errorf(t, err, "copy_func to %q", to)

		_, err = CharmCopy(ctx, argv, "check", to)
		require.Errorf(t, err, "copy to %q", to)
	}
}

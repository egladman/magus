package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type filesystemSuite struct{ suite.Suite }

func TestFilesystem(t *testing.T) { suite.Run(t, new(filesystemSuite)) }

// allowlist builds a Ruleset over dir with the given grants and a normalized path.
func allowlist(t *testing.T, dir string, read, write, exec bool) Ruleset {
	t.Helper()
	return Ruleset{Rules: []Rule{{Path: ResolveRulePath(dir), Read: read, Write: write, Exec: exec}}}
}

// requireGrants checks that each access is allowed inside a fresh directory only when
// its flag is set, and a path outside every rule is denied.
func (s *filesystemSuite) requireGrants(read, write, exec bool) {
	t := s.T()
	dir := t.TempDir()
	inside := filepath.Join(dir, "file.txt")
	require.NoError(t, os.WriteFile(inside, []byte("x"), 0o644))
	outside := filepath.Join(t.TempDir(), "other.txt")
	require.NoError(t, os.WriteFile(outside, []byte("x"), 0o644))

	rs := allowlist(t, dir, read, write, exec)
	for access, want := range map[Access]bool{Read: read, Write: write, Exec: exec} {
		if want {
			require.NoError(t, rs.Check(inside, access), access.String())
		} else {
			assert.ErrorIs(t, rs.Check(inside, access), ErrDenied, access.String())
		}
		assert.ErrorIs(t, rs.Check(outside, access), ErrDenied, "a path under no rule is denied")
	}
}

func (s *filesystemSuite) TestAReadOnlyRuleGrantsReadAlone() { s.requireGrants(true, false, false) }

func (s *filesystemSuite) TestAWriteOnlyRuleGrantsWriteAlone() { s.requireGrants(false, true, false) }

func (s *filesystemSuite) TestAnExecOnlyRuleGrantsExecAlone() { s.requireGrants(false, false, true) }

func (s *filesystemSuite) TestAReadWriteRuleGrantsNoExec() { s.requireGrants(true, true, false) }

func (s *filesystemSuite) TestARuleGrantingNothingGrantsNothing() {
	s.requireGrants(false, false, false)
}

// TestSiblingSharingAPathPrefixIsNotUnderTheRule: without the separator Under appends,
// a rule on /ws/allowed would also grant /ws/allowed-evil.
func (s *filesystemSuite) TestSiblingSharingAPathPrefixIsNotUnderTheRule() {
	t := s.T()
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	sibling := filepath.Join(root, "allowed-evil")
	require.NoError(t, os.MkdirAll(allowed, 0o755))
	require.NoError(t, os.MkdirAll(sibling, 0o755))

	rs := allowlist(t, allowed, true, true, false)

	require.NoError(t, rs.Check(filepath.Join(allowed, "ok.txt"), Read))
	assert.ErrorIs(t, rs.Check(filepath.Join(sibling, "escape.txt"), Read), ErrDenied,
		"a sibling sharing the rule's path prefix must not inherit its grant")
	require.NoError(t, rs.Check(allowed, Read), "the rule's own directory is under itself")
}

// TestUnnormalizedRulePathMatchesNothing is why ResolveRulePath exists: a checked path
// is resolved, so an unresolved rule silently matches nothing. On macOS the temp dir
// is under /var, a symlink to /private/var, which reproduces it.
func (s *filesystemSuite) TestUnnormalizedRulePathMatchesNothing() {
	t := s.T()
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	resolved := ResolveRulePath(dir)
	if resolved == filepath.Clean(dir) {
		t.Skip("temp dir has no symlink in its path on this platform; nothing to prove")
	}

	raw := Ruleset{Rules: []Rule{{Path: filepath.Clean(dir), Read: true}}}
	assert.ErrorIs(t, raw.Check(file, Read), ErrDenied,
		"an unresolved rule path must not silently appear to work")
	require.NoError(t, allowlist(t, dir, true, false, false).Check(file, Read),
		"the same rule normalized does grant it")
}

// TestTraversalIsNormalizedBeforeTheAllowlistCheck: ../ cannot leave the allowlist and
// still match it.
func (s *filesystemSuite) TestTraversalIsNormalizedBeforeTheAllowlistCheck() {
	t := s.T()
	root := t.TempDir()
	allowed := filepath.Join(root, "ws")
	secret := filepath.Join(root, "secret")
	require.NoError(t, os.MkdirAll(allowed, 0o755))
	require.NoError(t, os.MkdirAll(secret, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(secret, "key"), []byte("x"), 0o600))

	rs := allowlist(t, allowed, true, true, false)

	escape := filepath.Join(allowed, "..", "secret", "key")
	assert.ErrorIs(t, rs.Check(escape, Read), ErrDenied,
		"a path that traverses out of the allowlist is denied on its resolved form")
}

// A ".." after a symlink climbs out of the link's target, as in the kernel; cleaning
// first would read /ws/l/../x as /ws/x.
func (s *filesystemSuite) TestDotDotAfterASymlinkClimbsTheTarget() {
	t := s.T()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	home := filepath.Join(root, "home")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".config"), 0o755))
	require.NoError(t, os.MkdirAll(ws, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, "x"), []byte("secret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "x"), []byte("fine"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(home, ".config"), filepath.Join(ws, "l")))

	rs := allowlist(t, ws, true, true, false)
	path := ws + "/l/../x"
	assert.ErrorIs(t, rs.Check(path, Read), ErrDenied)
	got, err := normalizePath(path)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(ResolveRulePath(home), "x"), got)
}

// Creating through a dangling link creates its target, so the target is checked.
func (s *filesystemSuite) TestWriteThroughADanglingSymlinkChecksItsTarget() {
	t := s.T()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	outside := filepath.Join(root, "home", ".bashrc")
	require.NoError(t, os.Symlink(outside, filepath.Join(ws, "rc")))

	rs := allowlist(t, ws, true, true, false)
	assert.ErrorIs(t, rs.Check(filepath.Join(ws, "rc"), Write), ErrDenied)

	// A relative dangling link that stays inside is still fine.
	require.NoError(t, os.Symlink("sub/new.txt", filepath.Join(ws, "inside")))
	require.NoError(t, rs.Check(filepath.Join(ws, "inside"), Write))
}

// A symlink loop is refused rather than walked forever.
func (s *filesystemSuite) TestSymlinkLoopIsDenied() {
	t := s.T()
	dir := t.TempDir()
	require.NoError(t, os.Symlink("b", filepath.Join(dir, "a")))
	require.NoError(t, os.Symlink("a", filepath.Join(dir, "b")))
	rs := allowlist(t, dir, true, true, true)
	assert.ErrorIs(t, rs.Check(filepath.Join(dir, "a"), Read), ErrDenied)
}

// TestWriteToANonExistentPathResolvesItsNearestRealAncestor: the existing prefix of a
// create target is resolved and the missing tail re-attached, even when the immediate
// parent is missing too. On macOS temp dirs sit under /var -> /private/var.
func (s *filesystemSuite) TestWriteToANonExistentPathResolvesItsNearestRealAncestor() {
	t := s.T()
	dir := t.TempDir()
	rs := allowlist(t, dir, true, true, false)

	require.NoError(t, rs.Check(filepath.Join(dir, "not-created-yet.txt"), Write),
		"one missing level resolves against its existing parent")
	require.NoError(t, rs.Check(filepath.Join(dir, "missing-dir", "deep.txt"), Write),
		"a missing parent walks further up rather than falling back to a lexical path")
	require.NoError(t, rs.Check(filepath.Join(dir, "a", "b", "c", "deep.txt"), Write),
		"and it keeps walking for arbitrarily deep missing tails")
}

// TestAnyMatchingRuleGrants: rules are alternatives, so a narrow read-only rule does
// not veto a broader one that grants write.
func (s *filesystemSuite) TestAnyMatchingRuleGrants() {
	t := s.T()
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	require.NoError(t, os.MkdirAll(nested, 0o755))

	rs := Ruleset{Rules: []Rule{
		{Path: ResolveRulePath(nested), Read: true},            // narrow, read-only, listed first
		{Path: ResolveRulePath(root), Read: true, Write: true}, // broad, also grants write
	}}
	require.NoError(t, rs.Check(filepath.Join(nested, "f.txt"), Write),
		"the broader rule still grants write even though a narrower read-only rule matched first")
}

// TestEmptyInputsAreDenied: an empty rule path matches nothing, and an empty checked
// path is rejected.
func (s *filesystemSuite) TestEmptyInputsAreDenied() {
	t := s.T()
	assert.False(t, Under("/anything", ""), "an empty rule path must match nothing")

	rs := Ruleset{Rules: []Rule{{Path: "", Read: true, Write: true}}}
	assert.ErrorIs(t, rs.Check("/etc/passwd", Read), ErrDenied)

	full := Ruleset{Rules: []Rule{{Path: "/", Read: true}}}
	err := full.Check("", Read)
	assert.ErrorIs(t, err, ErrDenied, "an empty checked path is denied, not treated as the cwd")
	assert.NotErrorIs(t, err, errors.ErrUnsupported)
}

// TestResolveRulePathFallsBackToLexicalClean: a rejected path yields a clean path, not
// an empty string that would silently drop the rule.
func (s *filesystemSuite) TestResolveRulePathFallsBackToLexicalClean() {
	t := s.T()
	assert.Equal(t, ".", ResolveRulePath(""), "the empty path cleans to . rather than staying empty")
	assert.Equal(t, "/a/b", ResolveRulePath("/a/./b/"), "an existing-path miss still returns a clean form")
}

func (s *filesystemSuite) TestAccessString() {
	t := s.T()
	assert.Equal(t, []string{"read", "write", "exec", "access(9)"},
		[]string{Read.String(), Write.String(), Exec.String(), Access(9).String()})
}

func FuzzNormalizePath(f *testing.F) {
	f.Add("/workspace/foo")
	f.Add("/workspace/../etc/passwd")
	f.Add("relative/path")
	f.Add("")
	f.Add("/workspace/foo\x00bar")
	f.Add("//workspace//foo")
	f.Fuzz(func(t *testing.T, path string) {
		result, err := normalizePath(path)
		if err != nil {
			return // empty or bad paths are rejected; that's fine
		}
		if !filepath.IsAbs(result) || filepath.Clean(result) != result {
			t.Errorf("normalizePath(%q) = %q: not absolute and clean", path, result)
		}
	})
}

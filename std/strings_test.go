package std

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type StringsCaseSuite struct{ suite.Suite }

func TestStringsCaseSuite(t *testing.T) { suite.Run(t, new(StringsCaseSuite)) }

func (s *StringsCaseSuite) recases(fn func(context.Context, string) (string, error), in, want string) {
	s.T().Helper()
	got, err := fn(context.Background(), in)
	s.Require().NoError(err)
	s.Equalf(want, got, "re-casing %q", in)
}

func (s *StringsCaseSuite) TestCamelCase() {
	s.recases(StringsCamelCase, "hello_world-test case", "helloWorldTestCase")
}

func (s *StringsCaseSuite) TestSnakeCase() {
	s.recases(StringsSnakeCase, "hello_world-test case", "hello_world_test_case")
}

func (s *StringsCaseSuite) TestKebabCase() {
	s.recases(StringsKebabCase, "hello_world-test case", "hello-world-test-case")
}

func (s *StringsCaseSuite) TestPascalCase() {
	s.recases(StringsPascalCase, "hello_world-test case", "HelloWorldTestCase")
}

func (s *StringsCaseSuite) TestEveryCaseKeepsADigitInItsWord() {
	s.recases(StringsCamelCase, "run_e2e_k8s", "runE2eK8s")
	s.recases(StringsSnakeCase, "testJsonv2", "test_jsonv2")
	s.recases(StringsKebabCase, "http2Server", "http2-server")
	s.recases(StringsPascalCase, "sha256_sum", "Sha256Sum")
}

func (s *StringsCaseSuite) TestEveryCaseEndsAnAcronymBeforeTheNextWord() {
	s.recases(StringsCamelCase, "HTTPServer", "httpServer")
	s.recases(StringsSnakeCase, "parseURL2", "parse_url2")
	s.recases(StringsPascalCase, "HTTPServer", "HttpServer")
}

func (s *StringsCaseSuite) TestANameOfOnlySeparatorsIsEmpty() {
	s.recases(StringsCamelCase, "--", "")
	s.recases(StringsPascalCase, "", "")
}

func (s *StringsCaseSuite) TestADigitStartingAWordHasNoCapital() {
	s.recases(StringsPascalCase, "2fa_code", "2faCode")
}

func (s *StringsCaseSuite) TestEveryCaseKeepsLettersOfAnyScript() {
	s.recases(StringsKebabCase, "café", "café")
	s.recases(StringsSnakeCase, "über cache", "über_cache")
	s.recases(StringsPascalCase, "über cache", "ÜberCache")
	s.recases(StringsCamelCase, "日本語", "日本語")
	s.recases(StringsKebabCase, "ipv6Check", "ipv6-check")
}

func TestStringsCapitalize(t *testing.T) {
	got, err := StringsCapitalize(context.Background(), "hELLO")
	require.NoError(t, err)
	assert.Equal(t, "Hello", got)
}

// words splits where the re-casers do and keeps each word as written.
func TestStringsWords(t *testing.T) {
	for in, want := range map[string][]string{
		"fooBarBaz":          {"foo", "Bar", "Baz"},
		"parseHTTPResponse2": {"parse", "HTTP", "Response2"},
		"ipv6Check":          {"ipv6", "Check"},
		"über cache":         {"über", "cache"},
		"日本語":                {"日本語"},
	} {
		got, err := StringsWords(context.Background(), in)
		require.NoError(t, err)
		assert.Equal(t, want, got, in)
		kebab, err := StringsKebabCase(context.Background(), in)
		require.NoError(t, err)
		assert.Equal(t, kebab, strings.ToLower(strings.Join(got, "-")), in)
	}
}

func TestStringsEllipsis(t *testing.T) {
	got, err := StringsEllipsis(context.Background(), "abcdefgh", 5)
	require.NoError(t, err)
	assert.Equal(t, "ab...", got)
}

func TestStringsUpperFirst(t *testing.T) {
	ctx := context.Background()
	// Unlike capitalize, the remainder keeps its casing; that difference is the
	// whole reason both exist.
	got, err := StringsUpperFirst(ctx, "hELLO")
	require.NoError(t, err)
	assert.Equal(t, "HELLO", got)

	empty, err := StringsUpperFirst(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, "", empty)
}

func TestStringsCompare(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"a", "b", -1},
		{"b", "a", 1},
		{"a", "a", 0},
		// A prefix sorts before the longer string it prefixes, which is the case
		// the hand-rolled strLess in docs/lib/text.buzz existed to get right.
		{"abc", "abcd", -1},
		{"", "a", -1},
	} {
		got, err := StringsCompare(ctx, tc.a, tc.b)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, "compare(%q, %q)", tc.a, tc.b)
	}
}

func TestStringsTrimAffix(t *testing.T) {
	ctx := context.Background()

	got, err := StringsTrimPrefix(ctx, "v1.2.3", "v")
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", got)

	// An absent affix is not an error; the string comes back untouched.
	got, err = StringsTrimPrefix(ctx, "1.2.3", "v")
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", got)

	got, err = StringsTrimSuffix(ctx, "main.go", ".go")
	require.NoError(t, err)
	assert.Equal(t, "main", got)

	got, err = StringsTrimSuffix(ctx, "main.go", ".rs")
	require.NoError(t, err)
	assert.Equal(t, "main.go", got)
}

func TestStringsPad(t *testing.T) {
	ctx := context.Background()

	got, err := StringsPadLeft(ctx, "7", 4, "0")
	require.NoError(t, err)
	assert.Equal(t, "0007", got)

	got, err = StringsPadRight(ctx, "name", 8, " ")
	require.NoError(t, err)
	assert.Equal(t, "name    ", got)

	// Already at or over the width: returned unchanged, never truncated.
	got, err = StringsPadLeft(ctx, "12345", 4, "0")
	require.NoError(t, err)
	assert.Equal(t, "12345", got)

	// A multi-rune pad is cut to land exactly on the requested width.
	got, err = StringsPadLeft(ctx, "x", 5, "ab")
	require.NoError(t, err)
	assert.Equal(t, "abab"+"x", got)

	// Width counts runes, not bytes, so a non-ASCII string pads as it reads.
	got, err = StringsPadRight(ctx, "é", 3, "-")
	require.NoError(t, err)
	assert.Equal(t, "é--", got)

	_, err = StringsPadLeft(ctx, "x", 4, "")
	require.Error(t, err, "an empty pad can never reach the width")
}

func TestStringsLines(t *testing.T) {
	ctx := context.Background()

	got, err := StringsLines(ctx, "a\nb\nc")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, got)

	// A trailing newline is the normal shape of command output; it must not
	// produce a phantom empty final line.
	got, err = StringsLines(ctx, "a\nb\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)

	got, err = StringsLines(ctx, "a\r\nb\r\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)

	got, err = StringsLines(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{}, got)

	// An interior blank line is real content and is kept.
	got, err = StringsLines(ctx, "a\n\nb\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "", "b"}, got)
}

func TestStringsFields(t *testing.T) {
	ctx := context.Background()

	// The case str.split(" ") gets wrong: runs of spaces yield empty elements.
	got, err := StringsFields(ctx, "go version  go1.25.0   darwin/arm64")
	require.NoError(t, err)
	assert.Equal(t, []string{"go", "version", "go1.25.0", "darwin/arm64"}, got)

	got, err = StringsFields(ctx, "   ")
	require.NoError(t, err)
	assert.Equal(t, []string{}, got)
}

func TestStringsSplitN(t *testing.T) {
	ctx := context.Background()

	// The reason split_n exists: a value that itself contains the separator.
	got, err := StringsSplitN(ctx, "KEY=a=b=c", "=", 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"KEY", "a=b=c"}, got)

	got, err = StringsSplitN(ctx, "a=b=c", "=", -1)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, got)

	got, err = StringsSplitN(ctx, "a=b", "=", 0)
	require.NoError(t, err)
	assert.Equal(t, []string{}, got)
}

func TestStringsCollapseWs(t *testing.T) {
	ctx := context.Background()

	got, err := StringsCollapseWs(ctx, "  one\n\ttwo   three \r\n")
	require.NoError(t, err)
	assert.Equal(t, "one two three", got)

	got, err = StringsCollapseWs(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

func TestStringsContains(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		s, substr string
		want      bool
	}{
		{"magusfile", "file", true},
		{"magusfile", "FILE", false},
		{"magusfile", "", true},
		{"", "x", false},
	} {
		got, err := StringsContains(ctx, tc.s, tc.substr)
		require.NoError(t, err)
		assert.Equalf(t, tc.want, got, "contains(%q, %q)", tc.s, tc.substr)
	}
}

type StringsPluralSuite struct{ suite.Suite }

func TestStringsPluralSuite(t *testing.T) { suite.Run(t, new(StringsPluralSuite)) }

func (s *StringsPluralSuite) TestPluralOneIsSingular() {
	got, err := StringsPlural(context.Background(), 1, "target", "targets")
	s.Require().NoError(err)
	s.Equal("target", got)
}

func (s *StringsPluralSuite) TestPluralZeroIsPlural() {
	got, err := StringsPlural(context.Background(), 0, "target", "targets")
	s.Require().NoError(err)
	s.Equal("targets", got)
}

func (s *StringsPluralSuite) TestPluralCountOne() {
	got, err := StringsPluralCount(context.Background(), 1, "branch", "branches")
	s.Require().NoError(err)
	s.Equal("1 branch", got)
}

func (s *StringsPluralSuite) TestPluralCountMany() {
	got, err := StringsPluralCount(context.Background(), 3, "branch", "branches")
	s.Require().NoError(err)
	s.Equal("3 branches", got)
}

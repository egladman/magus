package types

import (
	"context"
	"testing"
	"time"

	spells "github.com/egladman/magus/libs/spell"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestTargetString(t *testing.T) {
	assert.Equal(t, "api:build", Target{Path: "api", Name: "build"}.String())
	// An empty path (all-projects target) still renders the leading colon.
	assert.Equal(t, ":test", Target{Name: "test"}.String())
}

func TestParseTarget(t *testing.T) {
	got, err := ParseTarget("build") // bare target
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "build"}, got)

	got, err = ParseTarget("lint:read")
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "lint", Charms: []string{"read"}}, got)

	got, err = ParseTarget("lint:read,strict")
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "lint", Charms: []string{"read", "strict"}}, got)

	got, err = ParseTarget("format:write")
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "format", Charms: []string{"write"}}, got)

	// Project is positional now; this is target=api charm=build.
	got, err = ParseTarget("api:build")
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "api", Charms: []string{"build"}}, got)
}

// Declared records the raw spelling ONLY when normalization rewrote it, so a
// caller can react to a non-canonical name without the parser printing anything.
func TestParseTarget_NormalizesName(t *testing.T) {
	canonical, err := ParseTarget("go-build")
	require.NoError(t, err)
	assert.Equal(t, Target{Name: "go-build"}, canonical, "canonical input carries no provenance")

	for _, in := range []string{"go_build", "goBuild"} {
		got, err := ParseTarget(in)
		require.NoErrorf(t, err, "ParseTarget(%q)", in)
		assert.Equalf(t, Target{Name: "go-build", Declared: in}, got, "ParseTarget(%q)", in)
	}

	// Charms carry the same provenance, and only the rewritten ones.
	mixed, err := ParseTarget("lint:rw,NoCache")
	require.NoError(t, err)
	assert.Equal(t, Target{
		Name:           "lint",
		Charms:         []string{"rw", "no-cache"},
		DeclaredCharms: []string{"NoCache"},
	}, mixed, "only the charm that was rewritten is recorded")
}

func TestParseTarget_Errors(t *testing.T) {
	invalid := []string{
		"lint:",           // empty charm
		"lint:read,",      // empty charm in list
		"web/studio:test", // '/' not allowed in target
		"go::lint",        // '::' not a target char (spell filter stripped earlier)
		"",                // empty string
	}
	for _, in := range invalid {
		_, err := ParseTarget(in)
		assert.Errorf(t, err, "ParseTarget(%q) should error", in)
	}
}

func TestValidateTargetName(t *testing.T) {
	for _, n := range []string{"build", "test", "lint-fix", "gen_2", "ABC123", "a"} {
		require.NoErrorf(t, ValidateTargetName(n), "ValidateTargetName(%q)", n)
	}
	for _, n := range []string{"", "lint:read", "go::lint", "foo@bar", "web/studio", "build prod", "test.unit"} {
		assert.Errorf(t, ValidateTargetName(n), "ValidateTargetName(%q) should error", n)
	}
}

// NormalizeSuite holds the rows the targets page publishes under "Name
// normalization": when a row here changes, that page is wrong.
type NormalizeSuite struct{ suite.Suite }

func TestNormalize(t *testing.T) { suite.Run(t, new(NormalizeSuite)) }

func (s *NormalizeSuite) normalizes(in, want string) {
	s.T().Helper()
	s.Equalf(want, Normalize(in), "Normalize(%q)", in)
}

func (s *NormalizeSuite) TestCanonicalNamesAreUnchanged() {
	s.normalizes("go-build", "go-build")
	s.normalizes("build", "build")
	s.normalizes("build-2", "build-2")
}

func (s *NormalizeSuite) TestDelimitersSeparateWords() {
	s.normalizes("go_build", "go-build")
	s.normalizes("go--build", "go-build")
	s.normalizes("image_build_static", "image-build-static")
	s.normalizes("_go build_", "go-build")
}

func (s *NormalizeSuite) TestCaseChangesSeparateWords() {
	s.normalizes("goBuild", "go-build")
	s.normalizes("GoBuild", "go-build")
	s.normalizes("Go_Build", "go-build")
	s.normalizes("fooBarBaz", "foo-bar-baz")
	s.normalizes("NoCache", "no-cache")
	s.normalizes("WRITE", "write")
}

func (s *NormalizeSuite) TestAnAcronymEndsBeforeTheWordAfterIt() {
	s.normalizes("HTTPServer", "http-server")
	s.normalizes("parseURL", "parse-url")
	s.normalizes("parseURL2", "parse-url2")
}

func (s *NormalizeSuite) TestDigitsInsideAWordStayInIt() {
	s.normalizes("e2e", "e2e")
	s.normalizes("E2E", "e2e")
	s.normalizes("k8s", "k8s")
	s.normalizes("s3", "s3")
	s.normalizes("i18n", "i18n")
	s.normalizes("http2", "http2")
	s.normalizes("sha256", "sha256")
	s.normalizes("build2", "build2")
	s.normalizes("v1alpha1", "v1alpha1")
}

func (s *NormalizeSuite) TestTheWordAfterADigitStartsAtItsCapital() {
	s.normalizes("testJsonv2", "test-jsonv2")
	s.normalizes("test_jsonv2", "test-jsonv2")
	s.normalizes("http2Server", "http2-server")
	s.normalizes("HTTP2Server", "http2-server")
	s.normalizes("V2Alpha", "v2-alpha")
	s.normalizes("E2ETest", "e2e-test")
}

func (s *NormalizeSuite) TestANameMayStartWithADigit() {
	s.normalizes("123", "123")
	s.normalizes("2fa", "2fa")
	s.normalizes("3D", "3d")
	s.normalizes("2Factor", "2-factor")
}

func (s *NormalizeSuite) TestLettersAndDigitsOfAnyScriptAreKept() {
	s.normalizes("café_build", "café-build")
	s.normalizes("Über cache", "über-cache")
	s.normalizes("日本語", "日本語")
	s.normalizes("--", "")
	s.normalizes("", "")
}

// A separator next to a digit is kept, so the two spellings never collide.
func (s *NormalizeSuite) TestBuild2AndBuildDash2AreDifferentNames() {
	s.normalizes("build2", "build2")
	s.normalizes("build-2", "build-2")
	s.normalizes("build_2", "build-2")
	s.NotEqual(Normalize("build2"), Normalize("build-2"))
}

func (s *NormalizeSuite) TestAnAcronymKeepsAOneLetterVersionMarker() {
	s.normalizes("IPv6", "ipv6")
	s.normalizes("APIv2", "apiv2")
	s.normalizes("URLv2", "urlv2")
	s.normalizes("MyIPv6", "my-ipv6")
	s.normalizes("ipv6", "ipv6")
	s.normalizes("ip_v6", "ip-v6")
}

func (s *NormalizeSuite) TestAVersionMarkerLeavesOtherAcronymsAlone() {
	s.normalizes("HTTPServer", "http-server")
	s.normalizes("AToB", "a-to-b")
	s.normalizes("parseURL2", "parse-url2")
	s.normalizes("HTTP2Server", "http2-server")
	s.normalizes("V2Alpha", "v2-alpha")
}

func (s *NormalizeSuite) TestTheVersionMarkerRuleAtItsEdges() {
	s.normalizes("IPv6Address", "ipv6-address")
	s.normalizes("IPv4v6", "ipv4v6")
	// Two lowercase letters before the digit are a word, not a marker.
	s.normalizes("APIrc1", "ap-irc1")
	// A lone capital is no acronym.
	s.normalizes("Xv2", "xv2")
	s.normalizes("myXv2", "my-xv2")
}

// A canonical name is a fixed point, or registration and lookup could disagree.
func (s *NormalizeSuite) TestNormalizingTwiceChangesNothing() {
	once := Normalize("HTTP2ServerE2ETest_v1alpha1")
	s.Equal("http2-server-e2e-test-v1alpha1", once)
	s.Equal(once, Normalize(once))
	marker := Normalize("MyIPv6Address_APIv2")
	s.Equal("my-ipv6-address-apiv2", marker)
	s.Equal(marker, Normalize(marker))
}

func TestValidateCharmName(t *testing.T) {
	for _, n := range []string{"read", "write", "strict", "ci-only", "x"} {
		require.NoErrorf(t, ValidateCharmName(n), "ValidateCharmName(%q)", n)
	}
	for _, n := range []string{"", "read:write", "a b", "fast@v2"} {
		assert.Errorf(t, ValidateCharmName(n), "ValidateCharmName(%q) should error", n)
	}
}

// expiredCeiling is a context already past its deadline, which is the only state
// CeilingExceededError reports on.
func expiredCeiling(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(WithDependencyWait(context.Background()), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

// The split is the whole point of the message: elapsed time alone reads as "this target is
// slow", which is wrong exactly when it matters most, for a target queued behind a
// serialization upstream while doing seconds of its own work.
func TestCeilingExceededErrorSplitsWaitingFromOwnWork(t *testing.T) {
	ctx := expiredCeiling(t)
	DependencyWaitFromContext(ctx).Add(14 * time.Minute)

	err := CeilingExceededError(ctx, nil, "ci", 15*time.Minute, 15*time.Minute+52*time.Second)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `target "ci" exceeded its declared timeout of 15m0s after 15m52s`)
	assert.Contains(t, err.Error(), "14m0s of it on the targets it composes and 1m52s on its own work")
}

// A leaf target composes nothing, so there is no split to report and the clause is omitted
// rather than printed as a pair of zeroes.
//
// Asserted as one contiguous span, not as NotContains on the clause's wording: a negative
// assertion on emitted prose goes vacuous the moment that prose is reworded, and this has to
// fail whatever a wrongly-emitted split would have said.
func TestCeilingExceededErrorOmitsTheSplitForALeaf(t *testing.T) {
	err := CeilingExceededError(expiredCeiling(t), nil, "build", time.Minute, 90*time.Second)

	require.Error(t, err)
	assert.Contains(t, err.Error(),
		`target "build" exceeded its declared timeout of 1m0s after 1m30s; its process tree was killed`)
}

// TestChainBuilderReadsLikeTheBody: Needs(a, b).Needs(c) is `ctx.needs(a, b); ctx.needs(c)`,
// with a cross-project step spelled the way ChainStep.Ref prints one.
func TestChainBuilderReadsLikeTheBody(t *testing.T) {
	t.Parallel()
	assert.Equal(t, Chain{
		{Target: "generate"}, {Project: "libs/gopherbuzz", Target: "build"},
		{Target: "test", CallIndex: 1},
	}, Needs("generate", "libs/gopherbuzz:build").Needs("test"))
	assert.Equal(t, "libs/gopherbuzz:build", Needs("libs/gopherbuzz:build")[0].Ref(), "and prints back the same way")
}

// The two units of work must keep identical Key signatures so a future consumer can
// declare one interface over both. Asserted from the test rather than by an exported
// interface: nothing consumes them yet, and Go declares an interface where it is used.
//
// It matters more now that they live in separate packages: spells.Op and types.Target
// can no longer drift into each other's shape by accident, and nothing else holds them
// to a signature a single interface could still cover.
func TestKeySignaturesMatch(t *testing.T) {
	t.Parallel()
	var (
		_ interface{ Key() []string } = spells.Op{}
		_ interface{ Key() []string } = Target{}
	)
}

// A composer that declares its inputs keys only on the gate artifacts those inputs can
// read, and a gate whose artifacts all fall outside is not one it must run ahead.
func TestChainSkipCacheOutputsHonorsAnExplicitFootprint(t *testing.T) {
	p := &Project{
		Path: ".",
		TargetPolicies: map[string]Target{
			"graph": {SkipCache: true},
			"index": {SkipCache: true},
		},
		TargetOutputs: map[string][]OutputRef{
			"graph": {{Glob: "gen/graph.json"}},
			"index": {{Glob: "MAGUS.md"}},
		},
		TargetChains: map[string][]ChainStep{"test": {{Target: "graph"}, {Target: "index"}}},
	}
	assert.Equal(t, MustParseGlobs("MAGUS.md", "gen/graph.json"), ChainSkipCacheOutputs(p, "test", nil),
		"no declared footprint keys every artifact")

	p.TargetInputs = map[string][]InputRef{"test": {{Glob: "**/*.go"}, {Glob: "MAGUS.md"}}}
	assert.Equal(t, MustParseGlobs("MAGUS.md"), ChainSkipCacheOutputs(p, "test", nil))
	assert.Equal(t, []ChainStep{{Project: ".", Target: "index"}}, ChainSkipCacheSteps(p, "test", nil))
}

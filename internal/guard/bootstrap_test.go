package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// The bootstrap the rules exempt is one environment prefix and a go command, which is what
// bootstrapParts splits it into; a ward.BootstrapCommand of another shape exempts nothing.
func TestBootstrapCommandIsOnePrefixAndAGoCommand(t *testing.T) {
	env, goArgv, ok := bootstrapParts()
	require.True(t, ok, ward.BootstrapCommand)
	assert.Equal(t, "GOEXPERIMENT=jsonv2", env)
	assert.Equal(t, "go", goArgv[0])
}

// checkoutFixture writes a go.mod declaring module, and a magus binary when withBinary.
func checkoutFixture(t *testing.T, module string, withBinary bool) string {
	t.Helper()
	w := testkit.NewWorkspace(t)
	w.Write("go.mod", fmt.Sprintf(`module %s

go 1.26
`, module))
	if withBinary {
		w.WriteExecutable("magus", "binary")
	}
	return w.Root()
}

func judgeOwnBuild(ctx context.Context, cwd, command string) ShellVerdict {
	return judgeOwnBuildWith(ctx, strict(testDependencies()), cwd, command)
}

func judgeOwnBuildWith(ctx context.Context, deps Dependencies, cwd, command string) ShellVerdict {
	d := effectiveDialect("")
	return rankOwnBuild(ctx, Evaluate(ctx, deps, command), ownBuildVerdict(ctx, deps, cwd, command, d))
}

// loadingAs is testDependencies with the workspace load answering err, counting each load.
func loadingAs(err error, loads *int) Dependencies {
	deps := strict(testDependencies())
	deps.Inspect = func(context.Context, string) (types.WorkspaceRepository, error) {
		*loads++
		return nil, err
	}
	return deps
}

func TestOwnModuleIsReadFromTheBinary(t *testing.T) {
	assert.Equal(t, "github.com/egladman/magus", ownModule)
}

// The exemption and every limit on it. A bootstrap row passes as a raw-tool advisory;
// every other row keeps the verdict the pure rules reached, or is denied outright.
func TestRankOwnBuild(t *testing.T) {
	fresh := checkoutFixture(t, ownModule, false)
	built := checkoutFixture(t, ownModule, true)
	foreign := checkoutFixture(t, "example.com/other", false)
	elsewhere := t.TempDir()

	tests := []struct {
		name, cwd, command string
		// advise is true for the exemption; otherwise deny is whether the line is refused.
		advise, deny bool
		// says is a fragment the verdict text must carry.
		says string
	}{
		{name: "bootstrap", cwd: fresh, command: ward.BootstrapCommand, advise: true, says: "Go's build cache stays on"},
		{name: "bare package operand", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run -trimpath cmd/magus run go-build --no-cache .", advise: true},
		{name: "trailing slash", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus/ run go-build --no-cache .", advise: true},
		{name: "subcommand -C inside the workspace", cwd: filepath.Dir(fresh), command: fmt.Sprintf("GOEXPERIMENT=jsonv2 go run -C %s -trimpath ./cmd/magus run go-build --no-cache .", filepath.Base(fresh)), advise: true, says: fresh},

		{name: "binary exists", cwd: built, command: ward.BootstrapCommand, deny: true, says: "already has a magus binary"},
		{name: "a bare link with a binary", cwd: built, command: "go build -o magus ./cmd/magus", deny: true},
		{name: "a bare link with no binary", cwd: fresh, command: "go build -o magus ./cmd/magus", deny: true},
		{name: "a trimmed link", cwd: fresh, command: "go build -trimpath -o magus ./cmd/magus", deny: true},
		{name: "without the prefix", cwd: fresh, command: "go run -trimpath ./cmd/magus run go-build --no-cache .", deny: true, says: "go -C " + fresh},
		{name: "another experiment", cwd: fresh, command: "GOEXPERIMENT=none go run -trimpath ./cmd/magus run go-build --no-cache .", deny: true, says: "go -C " + fresh},
		{name: "a second prefix", cwd: fresh, command: "CGO_ENABLED=0 " + ward.BootstrapCommand, deny: true, says: "go -C " + fresh},
		{name: "wrapped", cwd: fresh, command: "env " + ward.BootstrapCommand, deny: true, says: "go -C " + fresh},
		{name: "without --no-cache", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build .", deny: true, says: "go -C " + fresh},
		{name: "without -trimpath", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run ./cmd/magus run go-build --no-cache .", deny: true, says: "go -C " + fresh},
		{name: "another target", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run test --no-cache .", deny: true},
		{name: "another package", cwd: fresh, command: "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus-docs run go-build --no-cache .", deny: true},
		{name: "go generate", cwd: fresh, command: "go generate ./...", deny: true},
		{name: "chained", cwd: fresh, command: ward.BootstrapCommand + " && go vet ./...", deny: true, says: "alone on its line"},
		{name: "foreign module", cwd: foreign, command: ward.BootstrapCommand, deny: true},

		// A -C outside the workspace passes the pure rule, which has no way to know what is
		// there; a checkout of magus there is this repository's policy to judge.
		{name: "another magus checkout by -C", cwd: elsewhere, command: fmt.Sprintf("go -C %s test ./...", built)},
		{name: "a bootstrap into another checkout by -C", cwd: elsewhere, command: fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C %s run -trimpath ./cmd/magus run go-build --no-cache .", fresh)},
		{name: "foreign tree by -C", cwd: elsewhere, command: fmt.Sprintf("go -C %s test ./...", foreign)},
		{name: "magus against another root", cwd: elsewhere, command: fmt.Sprintf("./magus --root %s run go-build .", fresh)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := judgeOwnBuild(t.Context(), tt.cwd, tt.command)
			switch {
			case tt.advise:
				assert.Empty(t, v.Deny)
				assert.Equal(t, denyRuleRawTool, v.Rule.Name)
				assert.Contains(t, v.Context, "bootstrap allowed")
				assert.Contains(t, fmt.Sprintf(`%s
%s`, v.Context, v.Why), tt.says)

			case tt.deny:
				assert.Equal(t, denyRuleRawTool, v.Rule.Name)
				assert.Contains(t, v.Deny+hint.Render(v.Next, func(types.NextStep) string { return "" }), tt.says,
					"the verdict or the one command served with it")
			default:
				assert.Empty(t, v.Deny)
			}
		})
	}
}

// A bootstrap refused only for sharing its line names what to drop, each part with the
// operator that joins it, and serves the bootstrap alone.
func TestRankOwnBuildNamesWhatToDropBesideTheBootstrap(t *testing.T) {
	fresh := checkoutFixture(t, ownModule, false)
	for command, drop := range map[string]string{
		ward.BootstrapCommand + " | tail -5; ls -la magus": "drop `| tail -5` and `; ls -la magus`.",
		"cd x && " + ward.BootstrapCommand:                 "drop `cd x &&`.",
	} {
		v := judgeOwnBuild(t.Context(), fresh, command)
		assert.Equal(t, "magus workspace: the bootstrap runs only alone on its line; "+drop, v.Deny, command)
		require.Len(t, v.Next, 1, command)
		assert.Equal(t, fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C %s run -trimpath ./cmd/magus run go-build --no-cache .", fresh), v.Next[0].Run, command)
	}
}

// A fresh checkout serves the bootstrap as the next command for any raw go call, and a
// checkout with a binary keeps the verdict the pure rules reached.
func TestRankOwnBuildServesTheBootstrap(t *testing.T) {
	fresh := checkoutFixture(t, ownModule, false)
	built := checkoutFixture(t, ownModule, true)
	for _, command := range []string{"go run ./cmd/magus", "go vet ./...", "go test ./..."} {
		v := judgeOwnBuild(t.Context(), fresh, command)
		require.Len(t, v.Next, 1, command)
		assert.Equal(t, types.NextStep{
			ID:   hint.DenyRemedyPrefix + string(denyRuleRawTool),
			Run:  fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C %s run -trimpath ./cmd/magus run go-build --no-cache .", fresh),
			Argv: []string{"GOEXPERIMENT=jsonv2", "go", "-C", fresh, "run", "-trimpath", "./cmd/magus", "run", "go-build", "--no-cache", "."},
			Why:  bootstrapWhy,
		}, v.Next[0], command)
		assert.Equal(t, Evaluate(t.Context(), strict(testDependencies()), command), judgeOwnBuild(t.Context(), built, command), command)
	}
}

// declareFallback writes a magus.yaml at root declaring line as its checkout.fallback.
func declareFallback(t *testing.T, root, line string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), fmt.Appendf(nil, "checkout:\n  fallback:\n    - %s\n", line), 0o644))
}

// The declared fallback passes agent-authoring while the checkout it names has no binary,
// from any cwd. A workspace that declares none gets no exemption, magus's own included.
func TestAgentAuthoringPassesTheDeclaredFallback(t *testing.T) {
	const declared = "GOEXPERIMENT=jsonv2 go -C {checkout} run -trimpath ./cmd/magus run go-build --no-cache ."
	fresh := checkoutFixture(t, ownModule, false)
	built := checkoutFixture(t, ownModule, true)
	undeclared := checkoutFixture(t, ownModule, false)
	declareFallback(t, fresh, declared)
	declareFallback(t, built, declared)
	elsewhere := t.TempDir()
	d := effectiveDialect("")
	line := func(root string) string { return strings.ReplaceAll(declared, "{checkout}", root) }

	served := judgeOwnBuild(t.Context(), fresh, "go build -o magus ./cmd/magus").Next[0].Run
	assert.Equal(t, line(fresh), served, "the raw-tool rule serves the declared line")
	assert.Empty(t, agentAuthoringCommand(served, d, location{workspace: fresh, dir: fresh}, fresh))
	assert.Empty(t, agentAuthoringCommand(served, d, location{workspace: fresh, dir: elsewhere}, elsewhere))
	unclassified := string(types.AuthoringSpawnUnclassified)
	assert.Contains(t, agentAuthoringCommand(line(built), d, location{workspace: built, dir: built}, built), unclassified)
	assert.Contains(t, agentAuthoringCommand(line(undeclared), d, location{workspace: undeclared, dir: undeclared}, undeclared), unclassified)
}

// A consumer's declared fallback passes the raw-tool rule while its checkout has no binary.
func TestRankOwnBuildPassesAConsumersDeclaredFallback(t *testing.T) {
	consumer := checkoutFixture(t, "example.com/tool", false)
	const line = "go build -o tool ./cmd/tool"
	ctx := WithLocation(t.Context(), t.TempDir(), consumer, "")
	require.NotEmpty(t, judgeOwnBuild(ctx, consumer, line).Deny, "undeclared, the go call is a raw tool")
	declareFallback(t, consumer, line)
	v := judgeOwnBuild(ctx, consumer, line)
	assert.Empty(t, v.Deny)
	assert.Contains(t, v.Context, "bootstrap allowed")
}

type DeclaredFallbackSuite struct {
	suite.Suite
	fresh string
	line  string
}

func TestDeclaredFallbackSuite(t *testing.T) { suite.Run(t, new(DeclaredFallbackSuite)) }

const declaredFallbackLine = "GOEXPERIMENT=jsonv2 go -C {checkout} run -trimpath ./cmd/magus run go-build --no-cache ."

func (s *DeclaredFallbackSuite) SetupTest() {
	w := testkit.NewWorkspace(s.T())
	w.Write("a checkout/go.mod", "module example.com/tool\n\ngo 1.26\n")
	s.fresh = filepath.Join(w.Root(), "a checkout")
	declareFallback(s.T(), s.fresh, declaredFallbackLine)
	s.line = strings.ReplaceAll(declaredFallbackLine, "{checkout}", fmt.Sprintf("'%s'", s.fresh))
}

func (s *DeclaredFallbackSuite) matches(command, cwd string) bool {
	checkout, ok := declaredFallback(s.fresh, command, cwd)
	return ok && checkout == s.fresh
}

func (s *DeclaredFallbackSuite) TestAQuotedCheckoutPathMatches() {
	s.True(s.matches(s.line, s.T().TempDir()))
	s.True(s.matches(strings.ReplaceAll(declaredFallbackLine, "{checkout}", fmt.Sprintf(`"%s"`, s.fresh)), s.T().TempDir()))
}

func (s *DeclaredFallbackSuite) TestACdIntoTheSameCheckoutMatches() {
	s.True(s.matches(fmt.Sprintf("cd '%s' && %s", s.fresh, s.line), s.T().TempDir()))
}

// The cd is no second command: the line passes as the bootstrap, not refused as one
// sharing its line.
func (s *DeclaredFallbackSuite) TestACdIntoTheSameCheckoutPassesTheGuard() {
	const line = "go build -o tool ./cmd/tool"
	command := fmt.Sprintf("cd '%s' && %s", s.fresh, line)
	ctx := WithLocation(s.T().Context(), s.T().TempDir(), s.fresh, "")
	s.Require().NotEmpty(judgeOwnBuild(ctx, s.fresh, command).Deny, "undeclared, the go call is a raw tool")
	declareFallback(s.T(), s.fresh, line)
	v := judgeOwnBuild(ctx, s.fresh, command)
	s.Empty(v.Deny)
	s.Contains(v.Context, "bootstrap allowed")
}

func (s *DeclaredFallbackSuite) TestACdIntoAnotherDirectoryIsRefused() {
	s.False(s.matches(fmt.Sprintf("cd %s && %s", s.T().TempDir(), s.line), s.fresh))
}

func (s *DeclaredFallbackSuite) TestAnotherCommandIsRefused() {
	s.False(s.matches(fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C '%s' build ./...", s.fresh), s.fresh))
	s.False(s.matches(fmt.Sprintf("cd '%s' && go build ./...", s.fresh), s.fresh))
}

func (s *DeclaredFallbackSuite) TestAnAppendedCommandIsRefused() {
	s.False(s.matches(s.line+" && rm -rf x", s.fresh))
	s.False(s.matches(fmt.Sprintf("cd '%s' && %s && rm -rf x", s.fresh, s.line), s.fresh))
	s.False(s.matches(fmt.Sprintf("cd '%s'; %s", s.fresh, s.line), s.fresh))
	s.False(s.matches(s.line+" | tail -5", s.fresh))
	s.False(s.matches(s.line+" > build.log", s.fresh))
}

func (s *DeclaredFallbackSuite) TestAnExpandedCheckoutIsRefused() {
	s.False(s.matches(strings.ReplaceAll(declaredFallbackLine, "{checkout}", "\"$HOME\""), s.fresh))
}

// Judge reads the envelope's cwd, so a worker's fresh checkout is judged as the worker
// sees it rather than as the hook process's directory.
func TestJudgeAllowsTheBootstrapBuildAtTheEnvelopeCwd(t *testing.T) {
	testkit.Isolate(t)
	fresh := checkoutFixture(t, ownModule, false)
	ctx := context.WithValue(t.Context(), locationKey{}, location{cacheDir: t.TempDir(), workspace: fresh})
	envelope := fmt.Sprintf("{\"hook_event_name\":\"PreToolUse\",\"tool_name\":\"Bash\",\"cwd\":\"%s\",\"tool_input\":{\"command\":\"%s\"}}", fresh, ward.BootstrapCommand)

	v := Judge(ctx, strict(testDependencies()), Request{Input: envelope})

	assert.Equal(t, verdictWithRule("advise", string(denyRuleRawTool)), unworded(v))
	assert.Contains(t, v.Context, "use ./magus from then on")
}

// Over a ./magus no go call is exempt: a relink or a regenerate is the
// checkout.bootstrap script's to run.
func TestRankOwnBuildDeniesEveryGoCallOverABinary(t *testing.T) {
	root := checkoutFixture(t, ownModule, true)
	for _, command := range []string{
		"go build -o magus ./cmd/magus",
		"go build -trimpath -o magus ./cmd/magus",
		"GOEXPERIMENT=jsonv2 go build -trimpath -o magus ./cmd/magus",
		"go generate ./cmd/magus-utils",
		"go generate ./std/... ./internal/langservice",
		"go test ./...",
		"go vet ./...",
		"go build ./cmd/magus",
		"go build -o magus.new ./cmd/magus",
		"go build -o magus ./cmd/magus-docs",
		"go build -o magus -ldflags=-s ./cmd/magus",
		"go generate",
		"go generate -run bindings ./std",
		"go generate ../other",
		"go generate /tmp/elsewhere",
		"go generate net/http",
		"go generate github.com/example/pkg",
		"go generate ...",
		"go generate ./std/../../other",
		"go run ./cmd/magus-utils diffdemo",
		"go run ./cmd/magus-utils cut",
		"go run ./cmd/magus-utils release-index",
		"go run ./cmd/magus run go-build .",
		"CGO_ENABLED=1 go build -o magus ./cmd/magus",
		"GOFLAGS=-mod=mod go generate ./cmd/magus-utils",
		"GOEXPERIMENT=jsonv2 CGO_ENABLED=0 go build -o magus ./cmd/magus",
		"env GOEXPERIMENT=jsonv2 go build -o magus ./cmd/magus",
		"bash -c 'go generate ./cmd/magus-utils'",
		"go generate ./cmd/magus-utils && go vet ./...",
		"go generate ./cmd/magus-utils > generate.log",
	} {
		v := judgeOwnBuild(t.Context(), root, command)
		assert.Equal(t, denyRuleRawTool, v.Rule.Name, command)
		assert.NotEmpty(t, v.Deny, command)
	}
}

// RelinkSuite pins that nobody relinks ./magus with go: the checkout.bootstrap
// script rebuilds it.
type RelinkSuite struct {
	suite.Suite
	layers ctxLayers
	built  string
}

func TestRelinkSuite(t *testing.T) {
	suite.Run(t, new(RelinkSuite))
}

func (s *RelinkSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.built = checkoutFixture(s.T(), ownModule, true)
	servesPlacement(s.T(), s.built)
	s.layers = ctxLayers{atLayer(location{cacheDir: s.T().TempDir(), workspace: s.built})}
}

func (s *RelinkSuite) judge(lease, command string) verdict.Judgment {
	deps := strict(testDependencies())
	deps.lease = lease
	envelope := fmt.Sprintf("{\"hook_event_name\":\"PreToolUse\",\"tool_name\":\"Bash\",\"cwd\":\"%s\",\"tool_input\":{\"command\":\"%s\"}}", s.built, command)
	return Judge(s.layers.of(s.T()), deps, Request{Input: envelope})
}

func (s *RelinkSuite) TestTheRootDoesNotRelink() {
	v := s.judge("", ward.RelinkAt(""))
	s.Equal(verdictWithRule("deny", string(denyRuleRawTool)), unworded(v))
}

func (s *RelinkSuite) worker() Dependencies {
	deps := strict(testDependencies())
	deps.lease = "worker"
	return deps
}

func (s *RelinkSuite) TestAWorkerDoesNotRelink() {
	s.Equal(workerBuildVerdict, judgeOwnBuildWith(s.T().Context(), s.worker(), s.built, ward.RelinkAt("")).Deny)
}

func (s *RelinkSuite) TestAWorkerDoesNotRegenerate() {
	s.NotEmpty(judgeOwnBuildWith(s.T().Context(), s.worker(), s.built, "go generate ./internal/spell").Deny)
}

// A binary that exists keeps "not a bootstrap" whatever its load says.
// The deny names the remedy for a ./magus that cannot load the tree.
func TestRankOwnBuildDeniesTheBootstrapOverABinary(t *testing.T) {
	built := checkoutFixture(t, ownModule, true)
	for name, loadErr := range map[string]error{
		"loads":        nil,
		"syntax error": errors.New("magusfile: syntax error"),
		"stale":        types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "out of date"),
	} {
		loads := 0
		v := judgeOwnBuildWith(t.Context(), loadingAs(loadErr, &loads), built, ward.BootstrapCommand)
		assert.Contains(t, v.Deny, "already has a magus binary", name)
		assert.Contains(t, v.Deny, rebuildOwnFix(built), name)
	}
}

func TestBootstrapRemedyNamesTheCheckout(t *testing.T) {
	fresh := filepath.Join(t.TempDir(), "landing $cache 'quoted'")
	require.NoError(t, os.Rename(checkoutFixture(t, ownModule, false), fresh))
	v := judgeOwnBuild(t.Context(), fresh, "go run ./cmd/magus")
	require.Len(t, v.Next, 1)
	assert.Equal(t, []string{"GOEXPERIMENT=jsonv2", "go", "-C", fresh, "run", "-trimpath", "./cmd/magus", "run", "go-build", "--no-cache", "."}, v.Next[0].Argv)
	commands, parsed := ParseCommandsDialect(v.Next[0].Run, effectiveDialect(""))
	require.True(t, parsed)
	require.Len(t, commands, 1)
	call, ok := readGoCall(commands[0])
	require.True(t, ok)
	assert.Equal(t, fresh, call.buildRoot(t.TempDir()))
	// A remedy copied into a different session still builds the named checkout.
	assert.Empty(t, judgeOwnBuild(t.Context(), t.TempDir(), v.Next[0].Run).Deny)
}

func TestRankOwnBuildKeepsAWorkersBootstrapDenied(t *testing.T) {
	checkout := checkoutFixture(t, ownModule, true)
	servesPlacement(t, checkout)
	deps := strict(testDependencies())
	deps.lease = "worker"
	v := judgeOwnBuildWith(t.Context(), deps, checkout, ward.BootstrapCommand)
	assert.Equal(t, workerBuildVerdict, v.Deny)
}

func writeSource(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("package guard\n"), 0o644))
}

// testCheckoutHook is the checkout.bootstrap declareCheckoutHook declares.
const testCheckoutHook = "hack/dev/bootstrap-checkout.buzz"

// declareCheckoutHook writes a magus.yaml at root declaring testCheckoutHook.
func declareCheckoutHook(t *testing.T, root string) {
	t.Helper()
	body := "checkout:\n  bootstrap: " + testCheckoutHook + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), []byte(body), 0o644))
}

type CheckoutHookSuite struct {
	suite.Suite
	root string
}

func TestCheckoutHookSuite(t *testing.T) {
	suite.Run(t, new(CheckoutHookSuite))
}

func (s *CheckoutHookSuite) SetupTest() {
	s.root = s.T().TempDir()
}

func (s *CheckoutHookSuite) TestAWorkspaceDeclaringNoHookMatchesNoBootstrapLine() {
	cmds, ok := ParseCommandsDialect("./magus buzz "+testCheckoutHook+"", effectiveDialect(""))
	s.Require().True(ok)
	_, matched := checkoutBootstrapDir(cmds, s.root, checkoutHook(s.root))
	s.False(matched)
}

func (s *CheckoutHookSuite) TestTheDeclaredHookMatchesItsBootstrapLine() {
	declareCheckoutHook(s.T(), s.root)
	cmds, ok := ParseCommandsDialect("./magus buzz "+testCheckoutHook+"", effectiveDialect(""))
	s.Require().True(ok)
	dir, matched := checkoutBootstrapDir(cmds, s.root, checkoutHook(s.root))
	s.True(matched)
	s.Equal(s.root, dir)
}

func (s *CheckoutHookSuite) TestATestOrCheckRunMatchesNoBootstrapLine() {
	declareCheckoutHook(s.T(), s.root)
	for _, mode := range []string{"-t", "-test", "--check"} {
		cmds, ok := ParseCommandsDialect(fmt.Sprintf("./magus buzz %s %s", mode, testCheckoutHook), effectiveDialect(""))
		s.Require().True(ok)
		_, matched := checkoutBootstrapDir(cmds, s.root, checkoutHook(s.root))
		s.False(matched, mode)
	}
}

// CheckoutBootstrapSuite pins who runs the checkout bootstrap: the root and
// the integrator. Any other lease is refused, the checkout's holder included,
// since a ./magus it built there is pinned by no row.
type CheckoutBootstrapSuite struct {
	suite.Suite
	layers         ctxLayers
	root, checkout string
	holder, other  jobtypes.Job
}

func TestCheckoutBootstrapSuite(t *testing.T) {
	suite.Run(t, new(CheckoutBootstrapSuite))
}

func (s *CheckoutBootstrapSuite) SetupTest() {
	s.checkout = s.T().TempDir()
	s.layers, s.root = fleetLayers(s.T())
	s.holder = jobtypes.Job{ID: "pages-fix", State: jobtypes.StateRunning, Registered: 1, CheckoutRoot: s.checkout, Worktree: &jobtypes.Worktree{Root: s.checkout, Source: s.root}}
	s.other = jobtypes.Job{ID: "other", State: jobtypes.StateRunning, Registered: 1}
	s.layers = append(s.layers, snapshotLayer(jobs.Snapshot{Rows: []jobtypes.Job{s.holder, s.other}}))
	declareCheckoutHook(s.T(), s.root)
}

func (s *CheckoutBootstrapSuite) verdict(lease, cwd, command string) ShellVerdict {
	deps := strict(testDependencies())
	deps.lease = lease
	deps.caller = jobs.Caller{Host: "claude", Session: "s1"}
	if lease != "" {
		deps.caller.Agent = "agent-a1b2c3"
	}
	return rankOwnBuild(s.T().Context(), Evaluate(s.T().Context(), deps, command), ownBuildVerdict(s.layers.of(s.T()), deps, cwd, command, effectiveDialect("")))
}

func (s *CheckoutBootstrapSuite) refused(v ShellVerdict, lease string) {
	s.Equal(denyRuleRawTool, v.Rule.Name)
	s.Contains(v.Deny, "builds ./magus under lease "+lease)
	s.Contains(v.Deny, " -- -C ", "names the command")
	s.Contains(v.Why, unpinnedRebuild)
}

func (s *CheckoutBootstrapSuite) TestTheRootRunsIt() {
	s.Empty(s.verdict("", s.root, jobs.CheckoutBootstrap(testCheckoutHook, s.checkout)).Deny)
}

func (s *CheckoutBootstrapSuite) TestTheHolderOfTheCheckoutIsRefused() {
	s.refused(s.verdict(s.holder.ID, s.checkout, jobs.CheckoutBootstrap(testCheckoutHook, s.checkout)), s.holder.ID)
}

func (s *CheckoutBootstrapSuite) TestTheHolderIsRefusedHere() {
	s.refused(s.verdict(s.holder.ID, s.checkout, "./magus buzz hack/dev/bootstrap-checkout.buzz"), s.holder.ID)
}

func (s *CheckoutBootstrapSuite) TestATestOrCheckRunOfTheScriptIsNoBuild() {
	for _, command := range []string{
		"./magus buzz -t hack/dev/bootstrap-checkout.buzz",
		"./magus buzz -test hack/dev/bootstrap-checkout.buzz",
		"./magus buzz --check hack/dev/bootstrap-checkout.buzz",
	} {
		s.Empty(s.verdict(s.holder.ID, s.checkout, command).Deny, command)
	}
}

func (s *CheckoutBootstrapSuite) TestAnUnparsedFlagSetStaysABuild() {
	s.refused(s.verdict(s.holder.ID, s.checkout, "./magus buzz -t=maybe hack/dev/bootstrap-checkout.buzz"), s.holder.ID)
}

func (s *CheckoutBootstrapSuite) TestAnotherLeaseIsRefused() {
	s.refused(s.verdict(s.other.ID, s.root, jobs.CheckoutBootstrap(testCheckoutHook, s.checkout)), s.other.ID)
}

func (s *CheckoutBootstrapSuite) TestAnotherLeaseIsRefusedByTheScriptsAbsolutePath() {
	command := fmt.Sprintf("./magus buzz %s -- -C %s", filepath.Join(s.root, testCheckoutHook), s.checkout)
	s.refused(s.verdict(s.other.ID, s.root, command), s.other.ID)
}

func (s *CheckoutBootstrapSuite) TestAnotherScriptPasses() {
	s.Empty(s.verdict(s.other.ID, s.root, "./magus buzz hack/dev/ls-uncommitted.buzz").Deny)
}

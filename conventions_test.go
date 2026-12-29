package magus

// Source-level convention guards: assertions about the SHAPE of this repository
// rather than the behavior of any symbol in it. They scan the tree as text because
// what they prevent has no runtime signal to observe. The scanners they share live in
// conventions.go.

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/parsecache"
	codecjson "github.com/egladman/magus/libs/codec/json"
	buzzast "github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A source-level check over the Buzz this repository ships, in the spirit of
// cmd/magus's TestEveryCommandBindsDisplayFlags: a text scan, because the thing
// it prevents cannot be observed at runtime without rendering the whole site and
// watching memory.

// scanLoopRe matches `while (<expr>.indexOf(...) != null)`, the shape of a loop
// that rescans a string it is also rewriting.
var scanLoopRe = regexp.MustCompile(`while\s*\([^)]*\.indexOf\([^)]*\)\s*!=\s*null`)

var scanLoopSkipDirs = skipDirs("worktrees", "gen")

// buzzScanOptOut lets a genuine case through, and demands a reason in the same
// breath: the same shape as the repo's other acknowledged suppressions.
const buzzScanOptOut = "buzz-scan-ok:"

// TestNoRescanningStringLoops keeps a quadratic, memory-retaining idiom out of
// the Buzz sources.
//
// `while (s.indexOf(x) != null) { s = s.replace(x, y) }` is the natural way to
// write replace-all in Buzz, because str.replace substitutes only the FIRST
// occurrence. It is also the most expensive way: each pass copies the whole
// string, and on the default VM build every copy is a distinct string interned
// for the life of the process and never freed (see libs/gopherbuzz/vm/value.go;
// the intern table has no eviction, and it is what bounds the never-freed heap,
// so the fix cannot be eviction). Removing three of these from the docs render
// cut its measured peak from 5806MB to 4259MB.
//
// The replacements:
//
//	s.split(x).join(y)                 replace-all, one pass
//	s.split(x).len() - 1               count occurrences, one pass
//
// Neither is a drop-in for collapsing RUNS of a substring: splitting on two
// spaces leaves the odd one behind. Split on one and drop the empty parts.
func TestNoRescanningStringLoops(t *testing.T) {
	var findings []string

	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable subtree is not this gate's business: it scans the
			// sources that ARE readable and says nothing about the rest, rather
			// than failing a lint over a permissions quirk.
			return nil //nolint:nilerr // deliberate: skip, do not abort the walk
		}
		if d.IsDir() {
			if scanLoopSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".buzz" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil //nolint:nilerr // same: an unreadable file is skipped, not fatal
		}
		lines := strings.Split(string(body), "\n")
		for i, line := range lines {
			if !scanLoopRe.MatchString(line) {
				continue
			}
			// An opt-out on the loop or the line above it.
			if strings.Contains(line, buzzScanOptOut) ||
				(i > 0 && strings.Contains(lines[i-1], buzzScanOptOut)) {
				continue
			}
			findings = append(findings, fmt.Sprintf("%s:%s: %s", path, itoa(i+1), strings.TrimSpace(line)))
		}
		return nil
	})
	require.NoError(t, err)

	assert.Emptyf(t, findings,
		"a string loop that rescans what it rewrites copies the whole string per pass,\n"+
			"and every copy is interned for the life of the process:\n  %s\n\n"+
			"Use s.split(x).join(y) to replace all, or s.split(x).len()-1 to count.\n"+
			"To collapse RUNS, split on ONE separator and drop the empty parts.\n"+
			"If a loop genuinely has to rescan, put `%s <reason>` on it.",
		strings.Join(findings, "\n  "), buzzScanOptOut)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// Dogfooding checks: assertions that this repository actually uses what it publishes.
//
// Their subject is not a Go symbol but the agreement between three artifacts (the repo's
// own config, the guide, and the templates a reader downloads), so they sit with the other
// conventions rather than beside any one of them. Anything else asserting "we use what we
// ship" belongs here too.
//
// The guard hook this repository dogfoods, the one its documentation teaches,
// and the one a reader downloads must all be the SAME file. They drifted once
// already: the docs kept advertising `command -v magus || exit 0` after the
// shipped config had moved on, so a reader copying the documented form got a
// guard that fails open in silence: the exact failure the change removed.
//
// The templates under docs/guides/integrations/agents/ are the source of truth. This
// repository's own config invokes them rather than inlining a copy, so
// dogfooding exercises the artifact readers actually get. These tests keep that
// true: a config that stops referencing a template is a test failure, and a
// template that stops being embedded in the guide fails the docs conventions
// target, rather than either being something only a careful reader would notice.

const (
	dogfoodedHookConfig = ".claude/settings.json"
	hookTemplateDir     = "docs/guides/integrations/agents"
	// installedHookDir is where `magus agent harness install` puts the glue a hook runs
	// (#790): a copy of each template plus a stamp line, or a link to the template.
	installedHookDir = ".magus/harness/hooks"
)

// hookEntry is one wiring in a host's hook config: an optional matcher and the
// commands it runs when the event fires.
type hookEntry struct {
	Matcher string `json:"matcher"`
	Hooks   []struct {
		Command string `json:"command"`
	} `json:"hooks"`
}

// checkoutMagusPrefix is how libs/spell/claude-code/harness runs the checkout's own ./magus
// when it is executable and PATH's magus otherwise.
const checkoutMagusPrefix = `m="$CLAUDE_PROJECT_DIR"/magus; [ -x "$m" ] || m=magus; "$m" `

// failClosedOpen and failClosedRun bracket the wrapper the claude-code spell puts around
// the checkout's magus so a hook that cannot judge refuses the call. The spell's own tests
// pin the wrapper's body; this test checks only what it runs.
const (
	failClosedOpen = `m="$CLAUDE_PROJECT_DIR"/magus; [ -x "$m" ] || m=magus; fail_closed() { `
	failClosedRun  = `; fail_closed "$m" `
)

// hookSettings is a host hook config keyed by event name.
type hookSettings struct {
	Hooks map[string][]hookEntry `json:"hooks"`
}

// TestDogfoodedHookInvokesTheTemplate keeps this repository honest: its own
// guard must run the same file a reader downloads, not a copy that can drift.
//
// The config is TRACKED, so its absence is a failure rather than a skip. It used to be
// per-developer, on the theory that committing one machine's settings.json would ship that
// machine's wiring everywhere: true of a config naming an absolute path, false of this
// one, which names only the session root's build and a repo-relative script.
//
// The skip is what made the change worth making: it fired in every fresh clone and in CI,
// so the one test that checks this repo's own guard wiring had effectively never run. An
// absent guard and a passing suite is the combination worth refusing.
func TestDogfoodedHookInvokesTheTemplate(t *testing.T) {
	raw, err := os.ReadFile(dogfoodedHookConfig)
	require.NoError(t, err, "read %s - it is tracked, so a missing one means this checkout has no guard wired", dogfoodedHookConfig)

	var cfg hookSettings
	require.NoError(t, codecjson.Unmarshal(raw, &cfg), "parse %s", dogfoodedHookConfig)
	require.NotEmpty(t, cfg.Hooks["PreToolUse"], "%s declares no PreToolUse hooks", dogfoodedHookConfig)

	// Every event, not only the pre-tool ones. A checkpoint or a rehydration hook
	// inlining its own copy of a template drifts from the file a reader downloads
	// exactly as a guard hook would, and used to do so unwatched.
	for event, entries := range cfg.Hooks {
		for _, entry := range entries {
			require.NotEmpty(t, entry.Hooks, "%s matcher %q has no hooks", event, entry.Matcher)
			for _, h := range entry.Hooks {
				// One magus command per hook: a shell around it is logic no template
				// carries and no reader downloads. The claude-code spell's checkout-first
				// prefix and its fail-closed wrapper are the one exception. The harness marker on a
				// hook a spell owns is the other.
				command := strings.TrimSuffix(h.Command, " # magus:harness")
				if rest, ok := strings.CutPrefix(command, checkoutMagusPrefix); ok {
					command = "magus " + rest
				}
				if strings.HasPrefix(command, failClosedOpen) {
					if _, rest, ok := strings.Cut(command, failClosedRun); ok {
						command = "magus " + rest
					}
				}
				// A harness-owned entry trails " # magus:harness"; that comment is the
				// ownership marker, not a second command.
				command = strings.TrimSuffix(strings.TrimSpace(command), " # magus:harness")
				for _, control := range []string{";", "&&", "||", "|", ">", "$(", "#"} {
					assert.NotContains(t, command, control, "the %s %q hook must be one plain magus command", event, entry.Matcher)
				}
				assert.Contains(t, h.Command, installedHookDir,
					"the %s %q hook must invoke the installed glue under %s rather than inline its own copy, "+
						"so dogfooding exercises the file readers download", event, entry.Matcher, installedHookDir)

				// The referenced file must exist: a hook pointing at a moved or
				// renamed template fails open silently, which is the failure mode
				// this whole arrangement exists to remove.
				// The installed copy must still begin with the template a reader
				// downloads, so the glue cannot drift from the documented file.
				for _, field := range strings.Fields(h.Command) {
					if !strings.HasPrefix(field, installedHookDir) {
						continue
					}
					installed, err := os.ReadFile(field)
					require.NoError(t, err, "%s %q hook references glue that is not installed", event, entry.Matcher)
					template, err := os.ReadFile(filepath.Join(hookTemplateDir, filepath.Base(field)))
					require.NoError(t, err, "%s %q hook runs glue with no template under %s", event, entry.Matcher, hookTemplateDir)
					assert.True(t, bytes.HasPrefix(installed, template),
						"%s %q hook glue %s has drifted from its template; re-run magus agent harness install", event, entry.Matcher, field)
				}
			}
		}
	}
}

// crosscheckLib holds the docs checks that compare a page with the files it documents:
// the parity tables, the embedded templates, the host wiring. They run in the docs
// project's conventions target, so no test here reads a page; the tests below hold its
// hand-kept lists to the ones this file owns.
const crosscheckLib = "docs/lib/crosscheck.buzz"

// buzzListBlock captures the body of `export final <NAME> = [ ... ];` or `{ ... };`.
func buzzListBlock(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(crosscheckLib)
	require.NoError(t, err, "read %s", crosscheckLib)
	m := regexp.MustCompile(fmt.Sprintf(`(?s)export final %s = [\[{](.*?)[\]}];`, name)).FindStringSubmatch(string(body))
	require.Len(t, m, 2, "%s declares no %s", crosscheckLib, name)
	return m[1]
}

// A module split removes its packages from the root go list ./... selection.
// Catch a stale prefix before every race shard starts.
func TestRaceUnitPrefixesStayInRootModule(t *testing.T) {
	body, err := os.ReadFile("magusfile.buzz")
	require.NoError(t, err)
	_, units, ok := strings.Cut(string(body), "final RACE_UNITS = {")
	require.True(t, ok)
	units, _, ok = strings.Cut(units, "};")
	require.True(t, ok)
	lists := regexp.MustCompile(`(?s)\[(.*?)\]`).FindAllStringSubmatch(units, -1)
	require.NotEmpty(t, lists)
	for _, list := range lists {
		for _, prefix := range quotedString.FindAllStringSubmatch(list[1], -1) {
			require.True(t, filepath.IsLocal(prefix[1]), "invalid race prefix %q", prefix[1])
			for dir := prefix[1]; dir != "."; dir = filepath.Dir(dir) {
				assert.NoFileExists(t, filepath.Join(dir, "go.mod"), "RACE_UNITS claims %s outside the root module", prefix[1])
			}
		}
	}
}

// TestDocsCheckReadsTheSameDetectionVariables keeps the docs half of the
// environment-sniffing rule reading the variables this file's half reads.
func TestDocsCheckReadsTheSameDetectionVariables(t *testing.T) {
	var listed []string
	for _, m := range quotedString.FindAllStringSubmatch(buzzListBlock(t, "ENVIRONMENT_DETECTION_VARS"), -1) {
		listed = append(listed, m[1])
	}
	assert.Equal(t, environmentDetectionVars, listed,
		"%s ENVIRONMENT_DETECTION_VARS must match environmentDetectionVars", crosscheckLib)
}

var quotedString = regexp.MustCompile(`"([^"]+)"`)

// environmentDetectionVars are the variables that say WHERE magus runs: which CI system,
// which runner, which hosting platform or agent host. Reading one to change WHAT magus does
// (a default, a result, which provider or feature is on) is sniffing; docs/design/judgment/told-never-guessed.md, is the rule.
//
// Terminal and interaction variables (TERM, TERM_SESSION_ID, WINDOWID, SSH_TTY and the like)
// are deliberately absent. They describe the terminal in front of the person, and adapting
// how magus talks to that terminal (color, links, hover, which prompt it can show, which
// window a once-only notice belongs to) is the interaction the principle keeps. A variable a
// person sets to state what they want (NO_COLOR, MAGUS_*) is configuration, not detection.
var environmentDetectionVars = []string{
	"CI", "GITHUB_ACTIONS", "GITHUB_WORKFLOW_REF", "RUNNER_ENVIRONMENT", "RUNNER_OS",
	"GITLAB_CI", "BUILDKITE", "CIRCLECI", "TRAVIS", "JENKINS_URL", "JENKINS_HOME",
	"TEAMCITY_VERSION", "TF_BUILD", "BITBUCKET_BUILD_NUMBER", "CODEBUILD_BUILD_ID", "DRONE",
	"APPVEYOR", "KUBERNETES_SERVICE_HOST", "container",
	"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CURSOR_TRACE_ID", "CODEX_SANDBOX",
}

// environmentDetectionAllowed maps "<path>:<variable>" to why that read is not sniffing.
// Each entry reads a listed variable as INPUT, after the caller already chose the code that
// reads it, and switches nothing on it.
var environmentDetectionAllowed = map[string]string{
	"libs/spell/github/actions/spell.buzz:GITHUB_WORKFLOW_REF": "input, not detection: the Actions provider, wired only when the workflow asks, reads which workflow's runs last_green_run should search",
}

// skipDirs is the set of directory names a walk in this file skips: version control, cache
// and installed agent state and dependencies, which no convention governs, plus extra.
// .magus changes on every magus run, so a walk that entered it would cost this package
// Go's test cache every time.
func skipDirs(extra ...string) map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Concat([]string{".git", ".magus", ".claude", ".agents", ".opencode", ".testcache", "node_modules"}, extra) {
		out[name] = true
	}
	return out
}

// environmentDetectionSkipDirs are trees the rule does not govern: generated output,
// vendored code, fixtures, and history. docs is scanned, because the agent glue a reader
// installs lives there; its pages are checked by the docs project instead.
var environmentDetectionSkipDirs = skipDirs("gen", "testdata", "blog", "releases", "manpage", "schema")

var (
	environmentDetectionNames = strings.Join(environmentDetectionVars, "|")
	// A call whose callee spells env or lookup (os.Getenv, os.LookupEnv, os\env, env\get,
	// a local getenv or envOr) with a listed name as its first argument.
	environmentDetectionCall = regexp.MustCompile(
		fmt.Sprintf(`(?i:env|lookup)[\w\\]*\s*\(\s*"(%s)"\s*[,)]`, environmentDetectionNames))
	environmentDetectionProcessEnv = regexp.MustCompile(
		fmt.Sprintf(`process\.env(?:\.|\[\s*["'])(%s)\b`, environmentDetectionNames))
	environmentDetectionShell = regexp.MustCompile(fmt.Sprintf(`\$\{?(%s)\b`, environmentDetectionNames))
)

// environmentDetectionReads returns every listed variable one line reads.
func environmentDetectionReads(path, line string) []string {
	matchers := []*regexp.Regexp{environmentDetectionCall, environmentDetectionProcessEnv}
	if strings.HasSuffix(path, ".sh") {
		matchers = append(matchers, environmentDetectionShell)
	}
	var names []string
	for _, re := range matchers {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			names = append(names, m[1])
		}
	}
	return names
}

// TestNoEnvironmentSniffing fails on any read of a known environment-detection variable
// outside environmentDetectionAllowed, in Go, Buzz, shell, TypeScript and the markdown
// outside docs/ and changes/. Those two are the docs conventions target's half of the rule
// (TestDocsCheckReadsTheSameDetectionVariables keeps both halves on one list). Test files
// are exempt, since a test sets these to prove they are ignored.
func TestNoEnvironmentSniffing(t *testing.T) {
	t.Parallel()

	var files []string
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if environmentDetectionSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".test.ts") || path == "CHANGELOG.md" {
			return nil
		}
		// The docs pages and the changelog fragments are the docs project's to check
		// (docs/lib/crosscheck.buzz), so a page edit does not re-run this suite.
		slashed := filepath.ToSlash(path)
		if filepath.Ext(path) == ".md" && (strings.HasPrefix(slashed, "docs/") || strings.HasPrefix(slashed, "changes/")) {
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".buzz", ".sh", ".ts", ".js", ".mjs", ".md":
			files = append(files, path)
		}
		return nil
	})
	require.NoError(t, err)

	found := make([][]string, len(files))
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, path := range files {
		g.Go(func() error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			slashed := filepath.ToSlash(path)
			for n, line := range strings.Split(string(data), "\n") {
				for _, name := range environmentDetectionReads(path, line) {
					if _, ok := environmentDetectionAllowed[fmt.Sprintf("%s:%s", slashed, name)]; ok {
						continue
					}
					found[i] = append(found[i], fmt.Sprintf("%s:%d: reads %s: %s",
						slashed, n+1, name, strings.TrimSpace(line)))
				}
			}
			return nil
		})
	}
	require.NoError(t, g.Wait())
	var violations []string
	for _, lines := range found {
		violations = append(violations, lines...)
	}

	assert.Empty(t, violations,
		"magus must not detect where it runs (docs/design/judgment/told-never-guessed.md).\n"+
			"Reading one of these variables to pick a default, an output or a provider makes the same\n"+
			"command behave differently on a laptop, a runner and inside an agent's shell, and nobody\n"+
			"can see why. Take a flag, a charm or a magus.yaml key instead, and have the caller pass\n"+
			"it: a workflow sets the variable or passes the flag on purpose. Code that reads one as\n"+
			"input after the caller chose it, switching nothing on it, goes in\n"+
			"environmentDetectionAllowed with its reason.\n\nviolations:\n%s",
		strings.Join(violations, "\n"))
}

// TestEnvironmentDetectionMatcher grades the matcher against lines, because a tree scan
// that finds nothing is equally consistent with a matcher that matches nothing.
func TestEnvironmentDetectionMatcher(t *testing.T) {
	for _, tc := range []struct {
		path, line string
		want       []string
	}{
		{"a.go", `if os.Getenv("GITHUB_ACTIONS") == "true" {`, []string{"GITHUB_ACTIONS"}},
		{"a.go", `v, ok := os.LookupEnv("CI")`, []string{"CI"}},
		{"a.go", `return getenv("GITHUB_ACTIONS") == "" && getenv("RUNNER_ENVIRONMENT") == ""`, []string{"GITHUB_ACTIONS", "RUNNER_ENVIRONMENT"}},
		{"a.buzz", `fun in_ci() > bool { return os\env("GITLAB_CI") == "true"; }`, []string{"GITLAB_CI"}},
		{"a.buzz", `final host = env\get("CLAUDECODE") catch "";`, []string{"CLAUDECODE"}},
		{"a.ts", `if (process.env.CI) {`, []string{"CI"}},
		{"a.sh", `[ -n "${CI:-}" ] && exit 0`, []string{"CI"}},

		// The terminal in front of the person is not where magus runs.
		{"a.go", `return os.Getenv("SSH_TTY") == ""`, nil},
		{"a.go", `if os.Getenv("TERM") != "dumb" {`, nil},
		{"a.go", `"ci": "CI", "json": "JSON",`, nil},
		{"a.go", `os.Getenv("CI_PROVIDER")`, nil},
		{"a.buzz", `final path = os\env("GITHUB_STEP_SUMMARY");`, nil},
		{"a.go", `tags: []string{"docker", "container", "image"},`, nil},
		{"a.buzz", `echo "$CI"`, nil},
	} {
		assert.Equal(t, tc.want, environmentDetectionReads(tc.path, tc.line),
			"environmentDetectionReads(%q, %q)", tc.path, tc.line)
	}
}

// mgsDeclarationFile is the set of files declaring every diagnostic code. A reference
// there declares the code rather than raising it, so the raise-site scan skips them.
var mgsDeclarationFile = map[string]bool{"types/diagnostic.go": true, "types/emit.go": true}

// mgsCodeRe matches a diagnostic code written out as text, which is how a Buzz spell
// raises one: it throws the string, having no Go constant to reach for.
var mgsCodeRe = regexp.MustCompile(`MGS[0-9]{4}`)

// raiseSiteSkipDirs are trees a raise site cannot live in: version control and cache
// state, generated output, fixtures, and vendored code.
var raiseSiteSkipDirs = skipDirs("gen", "testdata")

// mgsCodesWithoutRaiseSite are the codes that fail TestEveryDiagnosticCodeHasARaiseSite
// today, listed rather than tolerated so the gate is green and the debt is named.
var mgsCodesWithoutRaiseSite = map[types.DiagnosticCode]string{}

// TestEveryDiagnosticCodeHasARaiseSite pins the property the code registry silently lost:
// a code magus can never emit.
//
// An enumerated code is a promise: it becomes a knowledge-graph node, a docs page, and a
// string a reader is told to search for. A code with no production raise site keeps every
// one of those and honours none: the page exists, the node exists, and the condition it
// describes reports as something else or as nothing. Nothing at runtime can observe the
// absence, which is why it is asserted over the source shape instead.
//
// Declaring the code in a doctor check registry counts, since that routes a real finding.
// Naming it only in a test does not: a code no shipped path reaches is the defect.
func TestEveryDiagnosticCodeHasARaiseSite(t *testing.T) {
	var decls []ast.Decl
	for path := range mgsDeclarationFile {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		require.NoError(t, err, "parse %s", path)
		decls = append(decls, f.Decls...)
	}

	// identifier per code, so the scan can look for the Go name a raise site would use
	// rather than the string literal, which almost nothing writes out.
	name := map[types.DiagnosticCode]string{}
	for _, d := range decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			code, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			name[types.DiagnosticCode(code)] = vs.Names[0].Name
		}
	}

	raised := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if raiseSiteSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		slash := filepath.ToSlash(path)
		// Shipped spells raise diagnostic codes as strings. Documentation examples only quote them.
		if strings.HasSuffix(slash, ".buzz") {
			if strings.HasPrefix(slash, "libs/spell/") {
				body, rerr := os.ReadFile(path)
				if rerr != nil {
					return rerr
				}
				for _, code := range mgsCodeRe.FindAllString(string(body), -1) {
					if id, ok := name[types.DiagnosticCode(code)]; ok {
						raised[id] = true
					}
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if mgsDeclarationFile[slash] {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if perr != nil {
			return nil //nolint:nilerr // a file that does not parse is the build's finding, not this gate's
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				raised[id.Name] = true
			}
			return true
		})
		return nil
	})
	require.NoError(t, err, "walk")

	var unraised []string
	for _, code := range types.AllDiagnosticCodes() {
		id, ok := name[code]
		require.True(t, ok, "code %s is enumerated but declared by no constant", code)
		if raised[id] {
			assert.NotContains(t, mgsCodesWithoutRaiseSite, code,
				"%s (%s) now has a raise site; drop it from mgsCodesWithoutRaiseSite", code, id)
			continue
		}
		if why, excepted := mgsCodesWithoutRaiseSite[code]; excepted {
			t.Logf("known exception %s (%s): %s", code, id, why)
			continue
		}
		unraised = append(unraised, fmt.Sprintf("%s (%s)", code, id))
	}
	sort.Strings(unraised)

	assert.Empty(t, unraised,
		"every enumerated diagnostic code must have at least one production raise site.\n"+
			"A code nothing emits still ships a docs page, a graph node, and a promise that the\n"+
			"condition will be reported under it. Raise it where the condition is detected, or\n"+
			"remove it from types.allDiagnosticCodes.\n\nunraised:\n%s",
		strings.Join(unraised, "\n"))
}

// commentSymbolAllowlist are references that deliberately name something absent. Keyed by
// file where cataloguing removals is the file's whole job, and by `file:pkg.sym` for a
// single exception. The value is WHY: an exception nobody can justify later is one that
// should never have been added.
var commentSymbolAllowlist = map[string]string{
	"internal/interp/runtime.go":                     "removedMagusfileAPI tables magus.needs, magus.ledger.clear and eight more calls magus no longer binds; absent on purpose is what the table says",
	"types/target.go:magus.Context":                  "names the dotted spelling precisely to say it is NOT valid Buzz type syntax",
	"types/target.go:magus.WithTargetNameNormalizer": "names the injection seam this change removed, which is the paragraph's subject",
	"vcs/jj.go:diff.files":                           "diff.files() belongs to jj's template language, which nothing here indexes",
}

// TestCommentsNameSymbolsThatExist scores every `pkg.Symbol` a Go comment names against
// what this module declares, and fails the ones that look like a rename left behind.
//
// A stale comment is worse than no comment: it is believed precisely because someone
// bothered to write it. MEASURED 2026-09-20 on the first run: four comments citing
// `internal/diff.PatchDigest` for a function that has lived in internal/changeset since
// that package was renamed, plus three from types.TrackDependencyWait ->
// types.WithDependencyWait, in files the rename had otherwise touched.
//
// Scored rather than asserted, because "this symbol does not exist" is not decidable
// here. That same run also turned up `diff.files()` (a function in jj's TEMPLATE
// language), `vcs.exe` (a Buzz host binding) and `vcs.go` (a filename). No index this
// module can build will ever resolve a foreign DSL, so a hard existence check would have
// to be narrowed by filters until it caught nothing, and every filter would blind it to
// a real class. Scoring keeps the loose match and ranks it instead: the two rules worth
// commentRefFailScore each describe a rename specifically, and anything below the
// threshold is printed for a reader to judge rather than enforced.
//
// What this CANNOT catch, stated so nobody trusts it further than it goes: a comment
// whose every symbol resolves and whose CLAIM is false. Two of that first batch also
// asserted behaviour already measured false, and no parser sees that. This is the
// mechanical half only.
func TestCommentsNameSymbolsThatExist(t *testing.T) {
	ix, files := buildSymbolIndex(t)
	require.NotEmpty(t, ix.byPkg, "parsed no packages; the walk stopped finding Go sources")

	var refs []commentRef
	for _, path := range files {
		slash := filepath.ToSlash(path)
		if _, allowed := commentSymbolAllowlist[slash]; allowed {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			continue // unparseable source is the compiler's finding, not this gate's
		}
		external, aliases := commentImports(f)
		for _, group := range f.Comments {
			for _, c := range group.List {
				for _, m := range commentRefRe().FindAllStringSubmatch(c.Text, -1) {
					pkg, sym := m[1], m[2]
					if external[pkg] {
						continue
					}
					if name, ok := aliases[pkg]; ok {
						pkg = name
					}
					if ix.resolves(pkg, sym) {
						continue
					}
					if _, allowed := commentSymbolAllowlist[fmt.Sprintf("%s:%s.%s", slash, pkg, sym)]; allowed {
						continue
					}
					score, why := ix.score(pkg, sym)
					if score == 0 {
						continue
					}
					refs = append(refs, commentRef{
						file: slash, line: fset.Position(c.Pos()).Line,
						pkg: pkg, sym: sym, score: score, why: why,
					})
				}
			}
		}
	}
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].score > refs[j].score })

	var failed []string
	for _, r := range refs {
		line := fmt.Sprintf("%s:%d: %s.%s (score %d: %s)", r.file, r.line, r.pkg, r.sym, r.score, r.why)
		if r.score >= commentRefFailScore {
			failed = append(failed, line)
			continue
		}
		t.Log("below the threshold, judge it yourself: " + line)
	}
	assert.Empty(t, failed, "comments naming symbols this module no longer declares:\n%s",
		strings.Join(failed, "\n"))
}

var symbolIndexSkipDirs = skipDirs("worktrees", "gen", "vendor", "testdata", "dist")

// buildSymbolIndex walks the tree once and returns the index plus the Go files to scan.
//
// Packages sharing a name have their symbols UNIONED, and each is indexed under its
// directory name as well. Both widen what resolves, which is the conservative direction:
// a union can only hide a rotted reference, never invent one, and this gate would rather
// miss than accuse.
func buildSymbolIndex(t *testing.T) (symbolIndex, []string) {
	t.Helper()
	ix := symbolIndex{
		byPkg:    map[string]map[string]bool{},
		exported: map[string]string{},
		host:     map[string]bool{},
		files:    map[string]bool{},
	}
	var files []string

	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable subtree is skipped, not fatal
		}
		if d.IsDir() {
			if symbolIndexSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		ix.files[d.Name()] = true
		if filepath.Ext(path) != ".go" {
			return nil
		}
		fset := token.NewFileSet()
		f, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return nil //nolint:nilerr // unparseable source is the compiler's finding, not this gate's
		}
		files = append(files, path)
		ix.add(f, filepath.Base(filepath.Dir(path)))
		return nil
	})
	require.NoError(t, err)
	return ix, files
}

// envNameLiteralRe matches a string literal that is exactly a MAGUS_* name, or a
// NAME=value pair handed to a child: the shapes a read (os.Getenv("NAME"), a const) and
// an export take. Prose naming a variable inside a longer message does not match.
var envNameLiteralRe = regexp.MustCompile(`^(MAGUS_[A-Z0-9_]*[A-Z0-9])(=.*)?$`)

// buzzEnvLiteralRe is envNameLiteralRe for a quoted Buzz string.
var buzzEnvLiteralRe = regexp.MustCompile("[\"`](MAGUS_[A-Z0-9_]*[A-Z0-9])(?:=[^\"`\\n]*)?[\"`]")

// envRegistrySkipDirs are trees whose MAGUS_* names are not reads: VCS and cache state,
// installed agent copies, dependencies, and fixtures. gen/ is walked on purpose, since the
// generated ApplyEnv is where every config-derived variable is read.
var envRegistrySkipDirs = skipDirs("testdata")

// envNamesNeverInEnvironment are MAGUS_* literals in shipped code that name something other
// than a variable magus reads, each with what it is. Registering one would admit a
// variable nothing reads.
var envNamesNeverInEnvironment = map[string]string{
	"MAGUS_QUEUE_APP_CLIENT_ID":   "a GitHub Actions variable the merge queue's GitHub provider sets up; workflows read it as vars.MAGUS_QUEUE_APP_CLIENT_ID",
	"MAGUS_QUEUE_APP_PRIVATE_KEY": "the GitHub Actions secret the merge queue's GitHub provider stores the queue app's key under; the setup-magus action reads it, magus never does",
}

// repoToolingPrefixes are the paths this repository builds and releases itself with,
// which ship to nobody. A MAGUS_* name only they read is theirs, not magus's.
var repoToolingPrefixes = []string{
	"cmd/magus-utils/", ".github/", "benchmarks/", "hack/", "lint/", "magusfile.buzz",
}

// shipsWithMagus reports whether slash (a slash-separated repo path) is code that ships:
// not the repository's own tooling, and not the docs site except the agent glue a reader
// installs.
func shipsWithMagus(slash string) bool {
	for _, p := range repoToolingPrefixes {
		if strings.HasPrefix(slash, p) {
			return false
		}
	}
	return !strings.HasPrefix(slash, "docs/") || strings.HasPrefix(slash, "docs/guides/integrations/agents/")
}

// TestEveryReadMagusEnvVarIsRegistered holds config.EnvVars complete for what ships, and
// keeps this repository's own tooling clear of MGS1046. A name shipped code reads and
// nobody registered is one doctor calls unknown and a near miss of it is not caught; a
// tooling name a typo away from a registered one would stop every magus command in the
// job that sets it.
func TestEveryReadMagusEnvVarIsRegistered(t *testing.T) {
	t.Parallel()

	found := map[string]string{}
	tooling := map[string]string{}
	note := func(name, where string) {
		into := found
		if !shipsWithMagus(where) {
			into = tooling
		}
		if _, ok := into[name]; !ok {
			into[name] = where
		}
	}
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if envRegistrySkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		slash := filepath.ToSlash(path)
		switch {
		case strings.HasSuffix(slash, ".buzz"):
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range buzzEnvLiteralRe.FindAllStringSubmatch(string(body), -1) {
				note(m[1], slash)
			}
		// retired.go names exactly what magus stopped reading; MGS1046 reports those by
		// name, so they are the one set that must NOT be registered.
		case strings.HasSuffix(slash, ".go") && !strings.HasSuffix(slash, "_test.go") && slash != "internal/config/retired.go":
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return nil //nolint:nilerr // a file that does not parse is the build's finding, not this gate's
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				if m := envNameLiteralRe.FindStringSubmatch(s); m != nil {
					note(m[1], fmt.Sprintf("%s:%d", slash, fset.Position(lit.Pos()).Line))
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err, "walk")
	require.Contains(t, found, "MAGUS_CACHE_DIR", "the scan found nothing it should have; it is broken, not green")

	var missing []string
	for name, where := range found {
		_, notEnv := envNamesNeverInEnvironment[name]
		assert.False(t, notEnv && config.KnownEnvVar(name), "%s is registered, so drop it from envNamesNeverInEnvironment", name)
		if !notEnv && !config.KnownEnvVar(name) {
			missing = append(missing, fmt.Sprintf("%s (%s)", name, where))
		}
	}
	for name := range envNamesNeverInEnvironment {
		assert.Contains(t, found, name, "%s is named nowhere any more; drop it from envNamesNeverInEnvironment", name)
	}
	slices.Sort(missing)
	assert.Empty(t, missing,
		"these MAGUS_* names are read or exported by shipped code but missing from config.EnvVars;\n"+
			"give each a config field or an envOnly entry, or rename it off the prefix:\n%s",
		strings.Join(missing, "\n"))

	var refused []string
	for name, where := range tooling {
		if msg, bad := config.EnvVarProblem(name); bad {
			refused = append(refused, fmt.Sprintf("%s (%s)", msg, where))
		}
	}
	slices.Sort(refused)
	assert.Empty(t, refused,
		"this repository's own tooling uses MAGUS_* names every magus command refuses (MGS1046);\n"+
			"rename them off the prefix:\n%s",
		strings.Join(refused, "\n"))
}

// hostSchemaDir holds the vendored agent-host schemas internal/agent's and internal/render's
// tests grade hook configs and rendered verdicts against, with the provenance of each in SOURCES.md.
const hostSchemaDir = "internal/render/testdata/hosts"

// sourcesEntry matches one entry of the provenance table, which is the only
// place a vendored schema's origin and digest are written down.
var sourcesEntry = regexp.MustCompile("(?m)^\\| `([^`]+)` \\| (published|derived-from-binary|derived) \\|.*\\| `([0-9a-f]{64})` \\|")

// TestVendoredHostSchemasMatchTheirRecordedDigest keeps the provenance honest.
//
// The whole value of a vendored schema is that it is the host's bytes and not our
// opinion of them. Nothing else stops a failing gate from being "fixed" by editing the
// schema, which would leave the test green and the claim false.
func TestVendoredHostSchemasMatchTheirRecordedDigest(t *testing.T) {
	body, err := os.ReadFile(filepath.Join(hostSchemaDir, "SOURCES.md"))
	require.NoError(t, err, "read the provenance table")

	recorded := map[string]string{}
	for _, entry := range sourcesEntry.FindAllStringSubmatch(string(body), -1) {
		recorded[entry[1]] = entry[3]
	}
	require.NotEmpty(t, recorded, "SOURCES.md must carry a row per vendored schema")

	vendored, err := filepath.Glob(filepath.Join(hostSchemaDir, "*", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, vendored)

	for _, path := range vendored {
		rel := filepath.ToSlash(strings.TrimPrefix(path, hostSchemaDir+string(filepath.Separator)))
		want, ok := recorded[rel]
		require.True(t, ok, "%s is vendored but SOURCES.md says nothing about where it came from", rel)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		assert.Equal(t, want, hex.EncodeToString(sum[:]),
			"%s no longer matches the digest SOURCES.md records. If you refreshed it, update the\n"+
				"digest and the read date in the same commit. If you edited it to make a gate pass,\n"+
				"that gate was telling you a shipped file drifted from what its host accepts.", rel)
	}

	for rel := range recorded {
		assert.FileExists(t, filepath.Join(hostSchemaDir, filepath.FromSlash(rel)),
			"SOURCES.md records %s, which is not vendored", rel)
	}
}

// storeMechanicsAllowed maps "<path>:<func>" to why that function still hand-rolls a
// temp-file rename or takes an flock itself instead of calling internal/file. It only
// shrinks: TestStoreMechanicsLiveInInternalFile fails on an entry whose site is gone.
var storeMechanicsAllowed = map[string]string{
	"internal/cache/artifact.go:copyBlob":                        "streams a blob into the CAS, hashing as it copies",
	"internal/cache/snapshot.go:Cache.snapshotOne":               "streams a blob into the CAS, hashing as it copies",
	"internal/container/layer.go:writeBlob":                      "streams a layer blob into the layer cache, hashing as it copies",
	"internal/maintenance/build_lock.go:acquireGraphBuild":       "a graph build lock waits on the build it names and is held across a whole build",
	"internal/maintenance/build_lock.go:tryGraphBuild":           "a graph build lock is held across a whole build, and a refused try names the holder",
	"internal/interp/replay/log.go:claim":                        "a record's one-writer lock is held across the whole recorded run, and a refused claim names the holder",
	"internal/interp/replay/interrupted.go:writerAlive":          "probes a record's writer lock without holding it",
	"internal/workspace/lock/lock.go:projectLocker.acquire":      "a project lock waits unbounded with a heartbeat: its holder is a build",
	"internal/workspace/lock/lock.go:lockIsHeld":                 "probes a project lock without holding it",
	"internal/workspace/lock/pipe.go:projectLocker.publishHolds": "a project lock waits unbounded with a heartbeat: its holder is a build",
}

// storeMechanicsSkipDirs are trees the rule does not govern. libs/, and any other directory
// with its own go.mod, hold modules of their own, which ship apart from magus.
var storeMechanicsSkipDirs = skipDirs("gen", "testdata")

// TestStoreMechanicsLiveInInternalFile holds the file-persistence mechanics to one
// implementation. A temp file renamed into place and an flock-guarded read-modify-write
// each had several copies that differed in fsync, file mode, temp cleanup and whether the
// wait honored ctx; internal/file (WriteFileAtomic, ReplaceFile, WithLock) and libs/codec
// (JSONL) are the one copy. The scan is per function and textual, so a copy split across two functions slips
// past it; what it catches is the shape every copy so far has had.
func TestStoreMechanicsLiveInInternalFile(t *testing.T) {
	t.Parallel()

	files, err := storeGoFiles(".")
	require.NoError(t, err)

	found := make([][]string, len(files))
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, path := range files {
		g.Go(func() error {
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(src), "Rename(") && !strings.Contains(string(src), ".New(") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			found[i] = storeMechanicsSites(filepath.ToSlash(path), f)
			return nil
		})
	}
	require.NoError(t, g.Wait())

	var sites []allowlistSite
	for _, fileSites := range found {
		for _, site := range fileSites {
			sites = append(sites, allowlistSite{key: site, label: site})
		}
	}
	slices.SortFunc(sites, func(a, b allowlistSite) int { return strings.Compare(a.label, b.label) })
	violations, stale := allowlistVerdict(sites, storeMechanicsAllowed)

	assert.Empty(t, violations,
		"these functions write a file by temp and rename, or take an flock, themselves.\n"+
			"Use internal/file: WriteFileAtomic or ReplaceFile to replace a file, WithLock to\n"+
			"hold a lock. A site that truly cannot (it streams while hashing, publishes a\n"+
			"directory, waits unbounded) goes in\n"+
			"storeMechanicsAllowed with its reason.\n\nviolations:\n%s", strings.Join(violations, "\n"))
	assert.Empty(t, stale,
		"storeMechanicsAllowed names sites that no longer hand-roll these mechanics; delete\n"+
			"their entries so the list only shrinks:\n%s", strings.Join(stale, "\n"))
}

// TestStoreMechanicsMatcher grades the scan against sources, because a tree scan that
// finds nothing is equally consistent with a matcher that matches nothing.
func TestStoreMechanicsMatcher(t *testing.T) {
	src := `package p

import (
	osx "os"

	"github.com/gofrs/flock"
)

func handRolled(p string) error {
	f, _ := osx.CreateTemp(".", "x")
	_ = f.Close()
	return osx.Rename(f.Name(), p)
}

func (s *store) locks() { _ = flock.New("x") }

func renameOnly(a, b string) error { return osx.Rename(a, b) }

func tempOnly() { _, _ = osx.CreateTemp(".", "x") }
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.SkipObjectResolution)
	require.NoError(t, err)
	assert.Equal(t, []string{"p.go:handRolled", "p.go:store.locks"}, storeMechanicsSites("p.go", f))
}

// appendAllowed maps "<path>:<func>" to why that function opens a file for append itself
// instead of calling lines.Append: none of them is a JSON Lines store. It only shrinks:
// TestStoresAreJSONLines fails on an entry whose site is gone.
var appendAllowed = map[string]string{
	"internal/proc/detach_other.go:RedirectStdio":         "a log: the process's stderr, held open as an fd",
	"internal/proc/detach_windows.go:RedirectStdio":       "a log: the process's stderr, held open as an fd",
	"internal/render/output.go:Tee.openFile":              "--tee mirrors a stream into a file held open for the command",
	"internal/proc/detach.go:SpawnDetached":               "a log: the daemon's stdio, handed to the child",
	"internal/server/broker_seam.go:trapBrokerSpawn":      "a test trap's tally of spawn lines, counted by the test that set it",
	"internal/hint/marker.go:Gate.Count":                  "a one-byte tally read back by its offset after the write",
	"internal/guard/drift.go:scopeDrift.record":           "plain lines of project paths, not JSON Lines",
	"internal/interp/pry_history.go:history.appendLocked": "plain lines of REPL input, not JSON Lines",
	"std/fs.go:FsAppendFile":                              "Buzz's fs.append_file, a user API that appends what the script hands it",
	"vcs/hg.go:enableHgShareExtension":                    "an hgrc section Mercurial reads, not JSON Lines",
}

// A single write per batch keeps readers from seeing a partial JSON line.
func TestStoresAreJSONLines(t *testing.T) {
	t.Parallel()

	sites, err := appendSites(".")
	require.NoError(t, err)

	found := make([]allowlistSite, 0, len(sites))
	for _, s := range sites {
		found = append(found, allowlistSite{key: s.key(), label: s.String()})
	}
	violations, stale := allowlistVerdict(found, appendAllowed)

	assert.Empty(t, violations,
		"these functions open a file with O_APPEND themselves. Append through libs/codec:\n"+
			"codeclines.Append, with codeclines.WithoutSync() where a sync per append costs more than\n"+
			"a lost tail. A site that is not a store (a log, a user API) goes in appendAllowed\n"+
			"with its reason.\n\nviolations:\n%s", strings.Join(violations, "\n"))
	assert.Empty(t, stale,
		"appendAllowed names sites that no longer open a file for append; delete their\n"+
			"entries so the list only shrinks:\n%s", strings.Join(stale, "\n"))
}

// TestStoresAreJSONLinesMatcher plants a hand-rolled append in a temp tree, because a tree
// scan that finds nothing is equally consistent with a matcher that matches nothing.
func TestStoresAreJSONLinesMatcher(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	planted := `package store

import osx "os"

type journal struct{ path string }

func (j *journal) add(line []byte) error {
	f, err := osx.OpenFile(j.path, osx.O_CREATE|osx.O_WRONLY|osx.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}
`
	for rel, src := range map[string]string{
		"store/store.go":         planted,
		"store/store_test.go":    strings.ReplaceAll(planted, "package store", "package store_test"),
		"store/gen/journal.go":   planted,
		"internal/file/jsonl.go": strings.ReplaceAll(planted, "package store", "package file"),
		"libs/x/store.go":        planted,
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
	}

	sites, err := appendSites(root)
	require.NoError(t, err)
	got := make([]string, 0, len(sites))
	for _, s := range sites {
		got = append(got, s.String())
	}
	assert.Equal(t, []string{"store/store.go:8 in journal.add"}, got)
}

// appendSite is one O_APPEND in the function fn.
type appendSite struct {
	path string
	line int
	fn   string
}

// key is what appendAllowed names: the function, so an entry survives its lines moving.
func (s appendSite) key() string { return fmt.Sprintf("%s:%s", s.path, s.fn) }

func (s appendSite) String() string { return fmt.Sprintf("%s:%d in %s", s.path, s.line, s.fn) }

// appendSites returns every O_APPEND in a non-test Go file under root, sorted, outside
// internal/file and the trees TestStoreMechanicsLiveInInternalFile skips too.
func appendSites(root string) ([]appendSite, error) {
	files, err := storeGoFiles(root)
	if err != nil {
		return nil, err
	}
	var sites []appendSite
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(src), "O_APPEND") {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				name = fmt.Sprintf("%s.%s", strings.TrimPrefix(gotypes.ExprString(fn.Recv.List[0].Type), "*"), name)
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "O_APPEND" {
					sites = append(sites, appendSite{path: filepath.ToSlash(rel), line: fset.Position(sel.Pos()).Line, fn: name})
				}
				return true
			})
		}
	}
	slices.SortFunc(sites, func(a, b appendSite) int {
		return cmp.Or(strings.Compare(a.path, b.path), a.line-b.line)
	})
	return sites, nil
}

// storeGoFiles lists the non-test Go files under root that the store rules govern: it
// skips storeMechanicsSkipDirs, libs/ and internal/file.
func storeGoFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slashed := filepath.ToSlash(rel)
		if d.IsDir() {
			if storeMechanicsSkipDirs[d.Name()] || slashed == "libs" || slashed == "internal/file" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	return files, err
}

// allowlistSite is one finding of a store rule: key is what the allowlist names, label what
// a violation prints.
type allowlistSite struct{ key, label string }

// allowlistVerdict grades found against allowed: violations are the labels of sites whose
// key is not allowed, stale the sorted allowed keys no site matched.
func allowlistVerdict(found []allowlistSite, allowed map[string]string) (violations, stale []string) {
	seen := map[string]bool{}
	for _, s := range found {
		seen[s.key] = true
		if _, ok := allowed[s.key]; !ok {
			violations = append(violations, s.label)
		}
	}
	for key := range allowed {
		if !seen[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	return violations, stale
}

// TestNoDirectEncodingJSONImport is the whole-tree rule: every Go file marshals through
// libs/codec, so which codec magus uses is one decision in one place.
//
// libs/codec is a module of its own, which the scan skips like every nested module, so the
// allowlist holds only the one test that must speak the stdlib codec. Test files are
// deliberately in scope: a test that marshals through the stdlib asserts the behaviour of
// a codec the binary does not use, which is how a GOEXPERIMENT the codec absorbs passes
// its tests and breaks the CLI.
func TestNoDirectEncodingJSONImport(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{
		// mcp-go puts every frame on the wire through encoding/json, so this test re-encodes
		// with the codec the binary actually ships to prove structured content survives it.
		"internal/handler/mcp/mcp_test.go": true,
	}
	importers, err := encodingJSONImporters(".", allowed)
	require.NoError(t, err)
	assert.Empty(t, importers, "JSON must go through libs/codec")
}

func TestEncodingJSONImportersSkipsDependencyAndBuildTrees(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, path := range []string{
		"cmd/magus/main.go",
		"node_modules/example/index.go",
		"vendor/example/json.go",
		"third_party/example/json.go",
		"build/generated.go",
		"dist/generated.go",
		"libs/nested/go.mod",
		"libs/nested/json.go",
	} {
		fullPath := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0o755))
		body := "package example\nimport _ \"encoding/json\"\n"
		if filepath.Base(path) == "go.mod" {
			body = "module example.com/nested\n"
		}
		require.NoError(t, os.WriteFile(fullPath, []byte(body), 0o644))
	}

	importers, err := encodingJSONImporters(root, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"cmd/magus/main.go"}, importers)
}

// encodingJSONImporters returns every Go file under root that imports encoding/json,
// workspace-relative and sorted, minus the allowed set.
func encodingJSONImporters(root string, allowed map[string]bool) ([]string, error) {
	var importers []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipJSONScanDir(d.Name()) {
				return filepath.SkipDir
			}
			// A nested module ships apart from magus and cannot import libs/codec
			// without depending on it, so it keeps its own rule.
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || allowed[filepath.ToSlash(rel)] {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if strings.HasPrefix(strings.Trim(imp.Path.Value, "\""), "encoding/json") {
				importers = append(importers, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	slices.Sort(importers)
	return importers, err
}

func skipJSONScanDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".cache", ".magus", ".quad", ".claude", "node_modules", "vendor", "third_party", "third-party", "build", "dist", "out":
		return true
	default:
		return false
	}
}

// The aggregate lint can pass while a module only runs vet.
func TestProjectAnalyzerCoverage(t *testing.T) {
	root, err := filepath.Abs(".")
	require.NoError(t, err)
	m, err := Open(t.Context(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, m.Close()) })

	runtime, err := interp.NewBuzzReplSession(t.Context(), root, false)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, runtime.Close()) })
	require.NoError(t, runtime.DoString(t.Context(), `import "libs/analyzer/policy" as policy; final projectPolicy = policy\FILE;`))
	policyFile, ok := runtime.GetGlobal("projectPolicy").AsString()
	require.True(t, ok)

	require.NotEmpty(t, m.All())
	backend, err := vcs.Resolve(t.Context(), root, "", types.VCSOptions{})
	require.NoError(t, err)
	require.NotNil(t, backend.VCS)
	tracked, err := backend.VCS.TrackedFiles(t.Context(), root, []string{"."})
	require.NoError(t, err)
	owner := m.projectOwner()
	files := map[string][]string{}
	for _, path := range tracked {
		switch filepath.Ext(path) {
		case ".go", ".ts", ".tsx", ".js", ".mjs", ".buzz", ".md":
			project := owner(path)
			files[project] = append(files[project], path)
		}
	}
	for _, p := range m.All() {
		if p.Origin != types.OriginMagusfile || strings.HasPrefix(p.Path, "testdata/") {
			continue
		}
		t.Run(p.Path, func(t *testing.T) {
			ci := analyzerDependencies(m, p, "ci")
			assert.True(t, ci[types.TargetRef{Project: p.Path, Target: "lint"}], "ci must reach the project's own lint")
			inputs := m.buildStep(p, "lint").Sources
			checkInput := func(path string) {
				t.Helper()
				assert.True(t, slices.ContainsFunc(inputs, func(g types.Glob) bool { return g.Match(path) }), "lint cache misses %s", path)
			}
			checkInput(filepath.Join(p.Path, policyFile))
			if p.Path == "." {
				// The custom analyzers read the module policy.
				policy := filepath.Join(p.Path, policyFile)
				assert.True(t, slices.ContainsFunc(m.buildStep(p, "golangci-lint").Sources, func(g types.Glob) bool { return g.Match(policy) }), "golangci-lint cache misses %s", policy)
				// A job's scoped root lint judges any project's files. A root glob stops at a
				// nested project, so root lint needs a glob for each project.
				var nested []string
				for _, q := range m.All() {
					if q.Path != "." {
						nested = append(nested, q.Path)
					}
				}
				for project, paths := range files {
					if project == "." {
						continue
					}
					for _, path := range paths {
						claimed := slices.ContainsFunc(inputs, func(g types.Glob) bool { return g.Match(path) && types.GlobClaims(g.Pattern, path, nested) })
						assert.True(t, claimed, "root lint cache misses %s; add %s to its scoped reads", path, project)
					}
				}
				assertLintBuildsNothing(t, p, analyzerDependencies(m, p, "lint"))
				install := m.buildStep(p, "install")
				for _, path := range []string{"libs/proofread/internal/wordclass/gen/model.gz", "libs/testpairing/.custom-gcl.yml", "magusfiles/quality/prose-lint.buzz", "lint/no-throw.mjs"} {
					assert.True(t, slices.ContainsFunc(install.Sources, func(g types.Glob) bool { return g.Match(path) }), "install cache misses %s", path)
				}
				for _, plugin := range []string{"libs/testpairing", "libs/conventions", "libs/proofread"} {
					for _, path := range []string{filepath.Join(plugin, "go.mod"), filepath.Join(plugin, "go.sum"), filepath.Join(plugin, "new_analyzer.go")} {
						assert.True(t, slices.ContainsFunc(install.Sources, func(g types.Glob) bool { return g.Match(path) }), "install cache misses %s", path)
					}
				}
				installCalls := analyzerInstallCalls(t, m, p)
				assert.Contains(t, installCalls, "magusfiles/quality/run-golangci/linkFresh", "install must link the custom binary")
				assert.Contains(t, installCalls, "magusfiles/quality/run-golangci/checkAnalyzers", "install must check the shared analyzer scripts")
				return // The root also runs workspace-wide rules.
			}
			deps := analyzerDependencies(m, p, "lint")
			assertLintBuildsNothing(t, p, deps)
			for _, path := range []string{".gitattributes", "magusfiles/quality/prose-lint.buzz", "lint/no-throw.mjs", "hack/policy/gen/proofread-decisions.json", "libs/proofread/proofread.buzz"} {
				checkInput(path)
			}
			outputs := p.AllOutputs()
			authoredGo := false
			for _, path := range files[p.Path] {
				generated := slices.ContainsFunc(outputs, func(g types.Glob) bool { return g.Root(p.Path).Match(path) })
				if generated {
					continue
				}
				checkInput(path)
				authoredGo = authoredGo || strings.HasSuffix(path, ".go")
			}
			calls := analyzerLintCalls(t, p, deps)
			assert.True(t, slices.Contains(calls, "magusfiles/quality/prose-lint/lint") || slices.Contains(calls, "magusfiles/quality/prose-lint/check"), "lint must run the shared prose checker")
			if !authoredGo {
				return
			}
			_, err := os.Stat(filepath.Join(p.Dir, "go.mod"))
			if os.IsNotExist(err) {
				return // The enclosing Go module runs these packages.
			}
			require.NoError(t, err)
			assert.Contains(t, calls, "magusfiles/quality/run-golangci/lintLib", "vet skips the module's custom analyzers")
			assert.False(t, deps[types.TargetRef{Project: p.Path, Target: "golangci-lint"}], "a dependency inherits rw, so lint would run golangci-lint --fix")
			// The installed binary is stale once these move, so lint must rerun and refuse.
			checkInput(".golangci.yml")
			checkInput("libs/proofread/internal/wordclass/gen/model.gz")
			checkInput("libs/testpairing/.custom-gcl.yml")
			for _, plugin := range []string{"libs/testpairing", "libs/conventions", "libs/proofread"} {
				checkInput(filepath.Join(plugin, "go.mod"))
				checkInput(filepath.Join(plugin, "go.sum"))
				checkInput(filepath.Join(plugin, "new_analyzer.go"))
			}
		})
	}
}

var customGcl = types.TargetRef{Project: "libs/proofread", Target: "custom-gcl"}

// Install reaches linkFresh through its dependency on libs/proofread custom-gcl.
func analyzerInstallCalls(t *testing.T, m *Magus, p *types.Project) []string {
	t.Helper()
	deps := analyzerDependencies(m, p, "install")
	assert.True(t, deps[customGcl], "install must depend on the custom binary's linker")
	var calls []string
	for ref := range deps {
		calls = append(calls, analyzerLintCalls(t, m.Get(ref.Project), map[types.TargetRef]bool{ref: true})...)
	}
	return calls
}

func analyzerDependencies(m *Magus, p *types.Project, target string) map[types.TargetRef]bool {
	seen := map[types.TargetRef]bool{}
	var visit func(*types.Project, string)
	visit = func(p *types.Project, target string) {
		ref := types.TargetRef{Project: p.Path, Target: target}
		if seen[ref] {
			return
		}
		seen[ref] = true
		for _, step := range invokedChain(p.TargetChains[target], nil) {
			owner := p
			if step.Project != "" {
				owner = m.Get(step.Project)
			}
			if owner != nil {
				visit(owner, step.Target)
			}
		}
	}
	visit(p, target)
	return seen
}

// Lints run in parallel, so one that links gen/custom-gcl/custom-gcl rewrites the binary another
// is executing. Only the root install links it. A project's own install stays: a
// TypeScript lint needs its node_modules.
func assertLintBuildsNothing(t *testing.T, p *types.Project, deps map[types.TargetRef]bool) {
	t.Helper()
	assert.False(t, deps[types.TargetRef{Project: ".", Target: "install"}], "lint reaches the root install; it must only run the installed binary")
	// Every lint is ordered after custom-gcl, the one linker; set that edge aside and the rest must link nothing.
	own := map[types.TargetRef]bool{}
	for ref := range deps {
		if ref != customGcl {
			own[ref] = true
		}
	}
	calls := analyzerLintCalls(t, p, own)
	assert.NotContains(t, calls, "magusfiles/quality/run-golangci/linkFresh", "lint must refuse a stale binary, never link one")
	assert.NotContains(t, calls, "magusfiles/quality/run-golangci/checkAnalyzers", "install checks the shared analyzer scripts")
}

// Imported aliases and local wrappers do not change which analyzer runs.
func analyzerLintCalls(t *testing.T, p *types.Project, deps map[types.TargetRef]bool) []string {
	t.Helper()
	files, err := interp.FindAll(p.Dir)
	require.NoError(t, err)
	funcs := map[string]*buzzast.FunDecl{}
	modules := map[string]string{}
	for _, src := range files {
		for _, file := range src.Files {
			text, err := os.ReadFile(file)
			require.NoError(t, err)
			program, err := parsecache.Shared().ParseEmbedded(string(text))
			require.NoError(t, err)
			for _, stmt := range program.Stmts {
				switch decl := stmt.(type) {
				case *buzzast.FunDecl:
					funcs[decl.Name] = decl
				case *buzzast.ImportStmt:
					name := filepath.Base(decl.Path)
					alias := decl.Alias
					if alias == "" {
						alias = name
					}
					module := decl.Path
					if strings.HasPrefix(module, ".") {
						module = filepath.Join(p.Path, module)
					}
					modules[alias] = filepath.ToSlash(module)
				}
			}
		}
	}
	var calls []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(name string) {
		fn := funcs[name]
		if fn == nil || seen[name] {
			return
		}
		seen[name] = true
		buzzast.Inspect(fn.Body, func(node buzzast.Node) bool {
			call, ok := node.(*buzzast.CallExpr)
			if !ok {
				return true
			}
			switch callee := call.Callee.(type) {
			case *buzzast.IdentExpr:
				visit(callee.Name)
			case *buzzast.MemberExpr:
				id, ok := callee.Object.(*buzzast.IdentExpr)
				if ok && callee.Namespaced {
					module := modules[id.Name]
					calls = append(calls, filepath.ToSlash(filepath.Join(module, callee.Name)))
				}
			}
			return true
		})
	}
	for ref := range deps {
		if ref.Project == p.Path {
			visit(strings.ReplaceAll(ref.Target, "-", "_"))
		}
	}
	return calls
}

func TestProjectAnalyzerCoverageVetOnly(t *testing.T) {
	dir := t.TempDir()
	const source = `import "magus";
import "magus/spell/go";
import "magusfiles/quality/prose-lint" as prose;
magus\project({"spells": [go]});
export fun lint(ctx: magus\Context, args: [str]) > void { go["go-vet"](ctx); }`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), []byte(source), 0o600))
	calls := analyzerLintCalls(t, &types.Project{Dir: dir}, map[types.TargetRef]bool{{Target: "lint"}: true})
	assert.NotContains(t, calls, "magusfiles/quality/prose-lint/lint", "an unused import provides no coverage")
	assert.NotContains(t, calls, "magusfiles/quality/run-golangci/lintLib", "vet runs no custom analyzer")
}

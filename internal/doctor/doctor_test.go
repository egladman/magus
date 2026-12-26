package doctor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

func TestMain(m *testing.M) {
	// The embedded harness spells need the Buzz bindings, which doctor does not link.
	agent.RegisterShippedSkillsLoader(func() (map[string]types.HarnessSkills, error) {
		return map[string]types.HarnessSkills{
			"claude-code/harness": {Paths: []string{".claude/skills"}, Frontmatter: map[string]string{"disable-model-invocation": "true"}},
			"codex/harness":       {Paths: []string{".agents/skills"}, Files: map[string]string{"agents/openai.yaml": "policy:\n  allow_implicit_invocation: false\n"}},
		}, nil
	})
	testkit.Main(m)
}

// withSecrets gives a context the resolver main installs in production; the
// activity trail refuses to record without one.
func withSecrets(ctx context.Context) context.Context {
	return testkit.WithEnvResolver(ctx)
}

func TestCheckLanguageCoverage(t *testing.T) {
	r := &runner{}

	t.Run("all have spell", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{{Spell: "go"}, {Spell: "rust"}})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	// Advice, not failure: a project with no toolchain spell is a real and common
	// shape, and magus does not get to decide it is wrong.
	t.Run("some missing", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{{Spell: ""}, {Spell: "go"}})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
	t.Run("all missing", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{{Spell: ""}, {Spell: ""}})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
	t.Run("empty list", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
}

func TestCheckCITarget(t *testing.T) {
	// projectWith writes name→body magusfile(s) into a fresh dir and returns it.
	projectWith := func(files map[string]string) *types.Project {
		w := testkit.NewWorkspace(t)
		w.WriteTree(files)
		return &types.Project{Dir: w.Root()}
	}

	t.Run("no projects skipped", func(t *testing.T) {
		got := (&runner{}).checkCITarget(nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("ci declared", func(t *testing.T) {
		got := (&runner{}).checkCITarget([]*types.Project{
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun ci(ctx: magus\\Context, _a: [str]) > void {}\n"}),
		})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("ci declared (buzz, any casing)", func(t *testing.T) {
		got := (&runner{}).checkCITarget([]*types.Project{
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun CI(ctx: magus\\Context, _a: [str]) > void {}\n"}),
		})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("ci declared in one of several projects", func(t *testing.T) {
		got := (&runner{}).checkCITarget([]*types.Project{
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\n"}),
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun ci(ctx: magus\\Context, _a: [str]) > void {}\n"}),
		})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("no ci anywhere fails", func(t *testing.T) {
		got := (&runner{}).checkCITarget([]*types.Project{
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\n"}),
		})
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
	t.Run("cipher is not ci", func(t *testing.T) {
		got := (&runner{}).checkCITarget([]*types.Project{
			projectWith(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun cipher(ctx: magus\\Context, _a: [str]) > void {}\n"}),
		})
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
}

// TestCheckCITarget_FailDetails pins that the failure points the user at how to
// define ci and references the MGS1001 doc.
func TestCheckCITarget_FailDetails(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\n")
	got := (&runner{}).checkCITarget([]*types.Project{{Dir: w.Root()}})
	require.Equal(t, check.Fail, got.Status)
	joined := strings.Join(got.Details, "\n")
	assert.Contains(t, joined, "ctx.needs", "details should show how to define ci")
	assert.Contains(t, joined, string(types.NoCITarget), "details should reference the doc")
}

func TestCheckSpellDocs(t *testing.T) {
	// A local Buzz spell with one documented and one undocumented handler target.
	localMissing := spell.New("local",
		spell.WithTargets("build", "test"),
		spell.WithTargetDocs(map[string]string{"build": "build compiles."}),
		spell.WithDocRequiredTargets("build", "test"),
	)
	localComplete := spell.New("local",
		spell.WithTargets("build", "test"),
		spell.WithTargetDocs(map[string]string{"build": "build compiles.", "test": "test runs the suite."}),
		spell.WithDocRequiredTargets("build", "test"),
	)
	// A record-style target ("deploy" not in the doc-required set) is exempt even
	// when undocumented, alongside a documented handler target.
	recordStyle := spell.New("local",
		spell.WithTargets("build", "deploy"),
		spell.WithTargetDocs(map[string]string{"build": "build compiles."}),
		spell.WithDocRequiredTargets("build"),
	)
	// A spell that opts in nothing (built-in / Teal) is exempt even with no docs.
	exempt := spell.New("builtin", spell.WithTargets("build", "test"))

	r := &runner{}

	t.Run("no spells", func(t *testing.T) {
		got := r.checkSpellDocs(nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("exempt spell with no docs", func(t *testing.T) {
		got := r.checkSpellDocs([]*spell.Spell{exempt})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("local spell fully documented", func(t *testing.T) {
		got := r.checkSpellDocs([]*spell.Spell{localComplete})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("local spell missing a doc", func(t *testing.T) {
		got := r.checkSpellDocs([]*spell.Spell{localMissing})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
	t.Run("record-style target exempt", func(t *testing.T) {
		got := r.checkSpellDocs([]*spell.Spell{recordStyle})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("exempt does not rescue local", func(t *testing.T) {
		got := r.checkSpellDocs([]*spell.Spell{exempt, localMissing})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
}

// TestCheckSpellDocs_Details pins that the failure lists the exact missing
// spell:target pairs, which is what tells the user what to document.
func TestCheckSpellDocs_Details(t *testing.T) {
	s := spell.New("local",
		spell.WithTargets("build", "lint", "test"),
		spell.WithTargetDocs(map[string]string{"build": "build compiles."}),
		spell.WithDocRequiredTargets("build", "lint", "test"),
	)
	got := (&runner{}).checkSpellDocs([]*spell.Spell{s})
	require.Equal(t, check.Check{
		Status:  check.Advice,
		Details: []string{"local:lint", "local:test"},
	}, withoutWording(got))
}

func TestCheckTargetNameConventions(t *testing.T) {
	// run writes files into a fresh project dir and returns the check result.
	run := func(files map[string]string) check.Check {
		root := t.TempDir()
		for name, body := range files {
			path := filepath.Join(root, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		}
		r := &runner{root: root}
		return r.checkTargetNameConventions([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("consistent snake_case", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun go_build(ctx: magus\\Context, _a: [str]) > void {}\nexport fun go_test(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("neutral names only", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\nexport fun test(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("snake and camel mixed", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun go_build(ctx: magus\\Context, _a: [str]) > void {}\nexport fun goTest(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
	t.Run("mixed across magusfiles dir", func(t *testing.T) {
		got := run(map[string]string{
			"magusfiles/a.buzz": "import \"magus\";\nexport fun go_build(ctx: magus\\Context, _a: [str]) > void {}\n",
			"magusfiles/b.buzz": "import \"magus\";\nexport fun GoTest(ctx: magus\\Context, _a: [str]) > void {}\n",
		})
		assert.Equal(t, check.Advice, got.Status, got.Message)
	})
}

func TestCheckBespokePhaseFragmentTargets(t *testing.T) {
	// run writes files into a fresh project dir and returns the check result.
	run := func(files map[string]string) check.Check {
		root := t.TempDir()
		for name, body := range files {
			path := filepath.Join(root, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		}
		r := &runner{root: root}
		return r.checkBespokePhaseFragmentTargets([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("canonical names only", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\nexport fun lint(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("typecheck flagged", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun typecheck(ctx: magus\\Context, _a: [str]) > void {}\n"})
		require.Equal(t, check.Advice, got.Status, got.Message)
		assert.Contains(t, got.Details[0], "typecheck")
	})
	t.Run("camelCase typeCheck normalizes to type-check and is flagged", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun typeCheck(ctx: magus\\Context, _a: [str]) > void {}\n"})
		require.Equal(t, check.Advice, got.Status, got.Message)
	})
	t.Run("vet audit style prettify all flagged", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun vet(ctx: magus\\Context, _a: [str]) > void {}\n" +
			"export fun audit(ctx: magus\\Context, _a: [str]) > void {}\n" +
			"export fun style(ctx: magus\\Context, _a: [str]) > void {}\n" +
			"export fun prettify(ctx: magus\\Context, _a: [str]) > void {}\n"})
		require.Equal(t, check.Advice, got.Status, got.Message)
		assert.Len(t, got.Details, 4)
	})

	// security is NOT a fragment: a scanner reads an advisory database that changes
	// independently of the tree, so it carries skip_cache, and composing it into lint
	// would cost that whole phase its caching. magus's own projects declare one.
	t.Run("security is not flagged", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun security(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	// Two projects naming the same target are two separate decisions. Reporting
	// one example per NAME hid the second behind whichever magusfile was scanned
	// first, so the report could not say how many there actually were.
	t.Run("the same name in two projects is reported twice", func(t *testing.T) {
		root := t.TempDir()
		for _, dir := range []string{"web", "docs"} {
			require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, dir, "magusfile.buzz"),
				[]byte("import \"magus\";\nexport fun vet(ctx: magus\\Context, _a: [str]) > void {}\n"), 0o644))
		}
		r := &runner{root: root}
		got := r.checkBespokePhaseFragmentTargets([]*types.Project{
			{Path: "web", Dir: filepath.Join(root, "web")},
			{Path: "docs", Dir: filepath.Join(root, "docs")},
		})
		require.Equal(t, check.Advice, got.Status, got.Message)
		require.Len(t, got.Details, 2)
		assert.Contains(t, got.Details[0], "docs/magusfile.buzz")
		assert.Contains(t, got.Details[1], "web/magusfile.buzz")
	})
	// A detail line exists to name a file. Doctor runs with an empty root on the
	// server path, where filepath.Rel fails and used to leave the path blank:
	// the failure said a name was wrong without saying where it lived.
	t.Run("an empty root still names the file", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"),
			[]byte("import \"magus\";\nexport fun vet(ctx: magus\\Context, _a: [str]) > void {}\n"), 0o644))
		r := &runner{} // no root, no workspace
		got := r.checkBespokePhaseFragmentTargets([]*types.Project{{Path: ".", Dir: root}})
		require.Equal(t, check.Advice, got.Status, got.Message)
		require.Len(t, got.Details, 1)
		assert.Contains(t, got.Details[0], filepath.ToSlash(filepath.Join(root, "magusfile.buzz")))
	})
}

func TestCheckUnreachedFootprintDecls(t *testing.T) {
	run := func(magusfile string) check.Check {
		w := testkit.NewWorkspace(t)
		w.Magusfile(magusfile)
		root := w.Root()
		r := &runner{root: root}
		return r.checkUnreachedFootprintDecls([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("reachable declaration is clean", func(t *testing.T) {
		got := run("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void { ctx.readsFiles([\"src/**\"]); }\n")
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("orphan in uncalled helper is flagged", func(t *testing.T) {
		got := run("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\nfun dead() > void { ctx.writesFiles([\"dist/**\"]); }\n")
		require.Equal(t, check.Fail, got.Status, got.Message)
		assert.Contains(t, got.Details[0], "ctx.writesFiles")
	})
}

// TestCheckCacheableSecretReads is MGS1026. The case that matters is the SECOND one: a
// cacheable target reading a credential replays and reports a successful login without ever
// contacting the provider, so a check that cannot fail here is worth nothing.
func TestCheckCacheableSecretReads(t *testing.T) {
	run := func(magusfile string, policies map[string]types.Target) check.Check {
		w := testkit.NewWorkspace(t)
		w.Magusfile(magusfile)
		root := w.Root()
		r := &runner{root: root}
		return r.checkCacheableSecretReads([]*types.Project{{Path: ".", Dir: root, TargetPolicies: policies}})
	}
	const readsSecret = "import \"magus\";\nexport fun login(ctx: magus\\Context, _a: [str]) > void { final t = magus\\secret.read(\"TOKEN\"); }\n"

	t.Run("a target that reads no secret is clean", func(t *testing.T) {
		got := run("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void { ctx.readsFiles([\"src/**\"]); }\n", nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("a cacheable secret read is flagged", func(t *testing.T) {
		got := run(readsSecret, nil)
		require.Equal(t, check.Fail, got.Status, got.Message)
		assert.Contains(t, got.Details[0], `target "login"`)
		assert.Contains(t, got.Message, "skip_cache", "the message must name the remedy")
	})
	t.Run("skip_cache exempts it", func(t *testing.T) {
		got := run(readsSecret, map[string]types.Target{"login": {SkipCache: true, SkipCacheReason: "authenticates per invocation"}})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("a lookalike member is not a secret read", func(t *testing.T) {
		// `.read` on anything that is not the magus\secret namespace must not trip it.
		got := run("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void { final t = fs\\file.read(\"x\"); }\n", nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
}

// TestCheckCacheableExternalOps is MGS1033. The two shapes get different remedies, and
// the reads-external case has to be exempted by a PROBE as well as by skip_cache, or the
// check would push every scanner out of the cache when keying its database would do.
func TestCheckCacheableExternalOps(t *testing.T) {
	scanner := func(observe bool) *spell.Spell {
		tool := spell.Tool{Probe: spell.Command{Bin: "trivy", Args: []string{"version"}}}
		if observe {
			tool.Observe = spell.Command{Bin: "trivy", Args: []string{"version", "--format", "json"}}
		}
		return spell.New("docker",
			spell.WithTools(map[string]spell.Tool{"trivy": tool}),
			spell.Options{Operations: map[string]spell.Op{
				"trivy-image":  {Command: spell.Command{Bin: "trivy", Args: []string{"image"}, External: spell.ExternalReads}},
				"docker-push":  {Command: spell.Command{Bin: "docker", Args: []string{"push"}, External: spell.ExternalMutates}},
				"docker-build": {Command: spell.Command{Bin: "docker", Args: []string{"build"}}},
			}})
	}
	run := func(magusfile string, sp *spell.Spell, policies map[string]types.Target) check.Check {
		w := testkit.NewWorkspace(t)
		w.Magusfile(magusfile)
		root := w.Root()
		r := &runner{root: root}
		return r.checkCacheableExternalOps([]*types.Project{{
			Path: ".", Dir: root, TargetPolicies: policies, ResolvedSpells: []*spell.Spell{sp},
		}})
	}
	// The import is load-bearing: the extractor only reads a bracket call as a spell op
	// when the handle came from a spell import, so a body without it produces no ops and
	// the check would pass for the wrong reason.
	const imports = "import \"magus/spell/docker\";\n"
	const scan = imports + "import \"magus\";\nexport fun scan(ctx: magus\\Context, _a: [str]) > void { docker[\"trivy-image\"](ctx); }\n"
	const push = imports + "import \"magus\";\nexport fun ship(ctx: magus\\Context, _a: [str]) > void { docker[\"docker-push\"](ctx); }\n"

	t.Run("an op that declares nothing is clean", func(t *testing.T) {
		got := run(imports+"import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void { docker[\"docker-build\"](ctx); }\n", scanner(false), nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("a cacheable reads-external op with no probe is flagged", func(t *testing.T) {
		got := run(scan, scanner(false), nil)
		require.Equal(t, check.Fail, got.Status, got.Message)
		require.Len(t, got.Details, 1)
		assert.Contains(t, got.Details[0], `target "scan"`)
		assert.Contains(t, got.Details[0], "docker::trivy-image", "the finding must name the op")
		assert.Contains(t, got.Details[0], "skip_cache")
		assert.Contains(t, got.Details[0], "observe probe", "both fixes, or the reader takes the lossy one")
	})
	t.Run("an observation probe keeps it cacheable", func(t *testing.T) {
		got := run(scan, scanner(true), nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("skip_cache exempts it too", func(t *testing.T) {
		got := run(scan, scanner(false), map[string]types.Target{"scan": {SkipCache: true, SkipCacheReason: "reads a feed"}})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("a mutates-external op is flagged with a probe present", func(t *testing.T) {
		// A side effect cannot be hashed, so an observation is no answer here: the
		// finding must survive the fix that clears the reads-external case.
		got := run(push, scanner(true), nil)
		require.Equal(t, check.Fail, got.Status, got.Message)
		assert.Contains(t, got.Details[0], "docker::docker-push")
		assert.Contains(t, got.Details[0], "effect outside this tree")
		assert.NotContains(t, got.Details[0], "observe probe")
	})
	t.Run("skip_cache exempts the mutating op", func(t *testing.T) {
		got := run(push, scanner(true), map[string]types.Target{"ship": {SkipCache: true, SkipCacheReason: "publishes per invocation"}})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
}

func TestCheckRedundantFootprintGlobs(t *testing.T) {
	r := &runner{root: t.TempDir()}
	t.Run("no redundancy is clean", func(t *testing.T) {
		p := &types.Project{Path: ".", Sources: types.MustParseGlobs("**/*.go"),
			TargetInputs: map[string][]types.InputRef{"build": {{Project: ".", Glob: "src/**"}}}}
		got := r.checkRedundantFootprintGlobs([]*types.Project{p})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("explicit input duplicating a project source is clean", func(t *testing.T) {
		p := &types.Project{Path: ".", Sources: types.MustParseGlobs("src/**"),
			TargetInputs: map[string][]types.InputRef{"build": {{Project: ".", Glob: "src/**"}}}}
		got := r.checkRedundantFootprintGlobs([]*types.Project{p})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("cross-project input is never flagged redundant", func(t *testing.T) {
		// A cross input's Rel is relative to the OTHER project, so it must not be
		// compared against this project's sources even when the strings coincide.
		p := &types.Project{Path: "consumer", Sources: types.MustParseGlobs("go.mod"),
			TargetInputs: map[string][]types.InputRef{"build": {{Project: "lib", Glob: "go.mod"}}}}
		got := r.checkRedundantFootprintGlobs([]*types.Project{p})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("an output restated alongside one the baseline lacks is required, not redundant", func(t *testing.T) {
		// ctx.writesFiles REPLACES the baseline, so this target's snapshot is exactly what
		// it names. Reporting "gen/**" as a duplicate would advise dropping the only thing
		// keeping it in that snapshot: the check would be arguing for silent data loss.
		p := &types.Project{Path: "proto", Outputs: types.MustParseGlobs("gen/**"),
			TargetOutputs: map[string][]types.OutputRef{"generate": {
				{Project: "proto", Glob: "gen/**"},
				{Project: "docs", Glob: "src/gen/**"},
			}}}
		got := r.checkRedundantFootprintGlobs([]*types.Project{p})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("a declaration restating only baseline globs is genuinely redundant", func(t *testing.T) {
		// Nothing here is lost by dropping it: replacing the baseline with the same set
		// leaves the snapshot identical, so the declaration buys nothing.
		p := &types.Project{Path: ".", Outputs: types.MustParseGlobs("gen/**"),
			TargetOutputs: map[string][]types.OutputRef{"generate": {{Project: ".", Glob: "gen/**"}}}}
		got := r.checkRedundantFootprintGlobs([]*types.Project{p})
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
}

func TestCheckMagusfileSyntax(t *testing.T) {
	// run writes files into a fresh project dir and returns the check result.
	run := func(files map[string]string) check.Check {
		root := t.TempDir()
		for name, body := range files {
			path := filepath.Join(root, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		}
		r := &runner{root: root}
		return r.checkMagusfileSyntax([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("clean magusfile", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun ci(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("embedding constructs are allowed", func(t *testing.T) {
		// Top-level host calls and statements are embedding-only constructs that
		// upstream-strict parsing rejects; magusfiles parse in embedded mode.
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nmagus.log.info(\"hi\");\nexport fun ci(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("syntax error fails", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun ci(ctx: magus\\Context, _a: [str]) > void {\n"})
		assert.Equal(t, check.Fail, got.Status, got.Message)
		assert.NotEmpty(t, got.Details, "expected the offending file in details")
	})

	t.Run("all magusfiles reported, not just the first", func(t *testing.T) {
		got := run(map[string]string{
			"magusfiles/a.buzz": "import \"magus\";\nexport fun a(ctx: magus\\Context, _a: [str]) > void {\n", // broken
			"magusfiles/b.buzz": "import \"magus\";\nexport fun b(ctx: magus\\Context, _a: [str]) > void {\n", // broken
		})
		require.Equal(t, check.Fail, got.Status, got.Message)
		assert.Len(t, got.Details, 2, "both broken magusfiles should be reported in one pass")
	})

	t.Run("no projects ok", func(t *testing.T) {
		got := (&runner{}).checkMagusfileSyntax(nil)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
}

func TestCheckCharmTargetCollision(t *testing.T) {
	// run writes files into a fresh project dir and returns the check result.
	run := func(files map[string]string) check.Check {
		root := t.TempDir()
		for name, body := range files {
			require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(body), 0o644))
		}
		r := &runner{root: root}
		return r.checkCharmTargetCollision([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("no charms, no collision", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("charm distinct from every target", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"container\"); }\n"})
		assert.Equal(t, check.OK, got.Status, got.Message)
	})
	t.Run("body charm shares a target name", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun container(ctx: magus\\Context, _a: [str]) > void {}\nexport fun build(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"container\"); }\n"})
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
	t.Run("target named like a reserved charm", func(t *testing.T) {
		got := run(map[string]string{"magusfile.buzz": "import \"magus\";\nexport fun cd(ctx: magus\\Context, _a: [str]) > void {}\n"})
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
}

func TestCheckHasCharmTypos(t *testing.T) {
	run := func(body string) check.Check {
		w := testkit.NewWorkspace(t)
		w.Magusfile(body)
		root := w.Root()
		r := &runner{root: root}
		return r.checkHasCharmTypos([]*types.Project{{Path: ".", Dir: root}})
	}

	t.Run("no has_charm reads", func(t *testing.T) {
		assert.Equal(t, check.OK, run("import \"magus\";\nexport fun build(ctx: magus\\Context, _a: [str]) > void {}\n").Status)
	})
	t.Run("live read of a reserved charm", func(t *testing.T) {
		assert.Equal(t, check.OK, run("import \"magus\";\nexport fun b(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"rw\"); }\n").Status)
	})
	t.Run("separator variant of a real charm is live, not a typo", func(t *testing.T) {
		// has_charm("rw_") normalizes to "rw", so the branch is live and must not flag.
		assert.Equal(t, check.OK, run("import \"magus\";\nexport fun b(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"rw_\"); }\n").Status)
	})
	t.Run("novel undeclared charm has no near match, so no flag", func(t *testing.T) {
		assert.Equal(t, check.OK, run("import \"magus\";\nexport fun b(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"container\"); }\n").Status)
	})
	t.Run("misspelling of a real charm is flagged", func(t *testing.T) {
		got := run("import \"magus\";\nexport fun b(ctx: magus\\Context, _a: [str]) > void { ctx.hasCharm(\"rww\"); }\n")
		assert.Equal(t, check.Fail, got.Status, got.Message)
		require.Len(t, got.Details, 1)
		assert.Contains(t, got.Details[0], "rww")
		assert.Contains(t, got.Details[0], "rw")
	})
}

// clearMagusEnv unsets every ambient MAGUS_* variable for the test. t.Setenv has no
// unset form, and this check read the ambient environment for real until CI exported
// three MAGUS_* vars and failed it.
func clearMagusEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MAGUS_") {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		require.NoError(t, os.Unsetenv(k))
		t.Cleanup(func() { _ = os.Setenv(k, v) })
	}
}

// A provable mistake (retired, or a near miss) fails with the MGS1046 line; a name magus
// does not read but cannot call wrong is advice; the names magus sets for its own
// children, which no config field carries, pass.
func TestCheckEnvVars(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		status check.Status
		detail []string
	}{
		{name: "none", status: check.OK},
		{
			name:   "near miss",
			env:    map[string]string{"MAGUS_CACHE_DIRR": "/tmp/c"},
			status: check.Fail,
			detail: []string{"MAGUS_CACHE_DIRR is set, but magus does not read it; did you mean MAGUS_CACHE_DIR?"},
		},
		{
			name:   "retired, beside an unknown one",
			env:    map[string]string{"MAGUS_DAEMON_ADDRESS": "unix:///tmp/s", "MAGUS_OWN_TOOL": "1"},
			status: check.Fail,
			detail: []string{"MAGUS_DAEMON_ADDRESS was renamed to MAGUS_SERVER_ADDRESS in v0.5.0; magus no longer reads it", "MAGUS_OWN_TOOL"},
		},
		{
			name:   "unknown",
			env:    map[string]string{"MAGUS_CACHE_MOD": "auto"},
			status: check.Advice,
			detail: []string{"MAGUS_CACHE_MOD"},
		},
		{
			name: "set by magus for its children",
			env: map[string]string{
				"MAGUS_LEVEL": "1", "MAGUS_INVOCATION_ANCESTORS": "1:inv", "MAGUS_SHARD": "0",
				"MAGUS_N_SHARDS": "2", "MAGUS_CACHE_SIGNING_KEY": "seed", "MAGUS_VCS_GIT_BASE_REF": "origin/main",
			},
			status: check.OK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearMagusEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			got := (&runner{}).checkEnvVars()
			assert.Equal(t, check.Check{Status: tc.status, Details: tc.detail}, withoutWording(got))
		})
	}
}

// TestDisplayPath covers the server path displayPath's own doc cites as the
// motivation: r.root empty but r.ws set (the server passes the workspace
// through r.ws instead of root), which must fall back to r.ws.Root() rather
// than leaving filepath.Rel to fail against an empty root and print nothing.
func TestDisplayPath(t *testing.T) {
	t.Run("root set: workspace-relative", func(t *testing.T) {
		r := &runner{root: "/repo"}
		assert.Equal(t, "internal/doctor/checks.go", r.displayPath("/repo/internal/doctor/checks.go"))
	})

	t.Run("root empty, ws set: falls back to ws.Root()", func(t *testing.T) {
		r := &runner{ws: rootedWorkspace{root: "/repo"}}
		assert.Equal(t, "internal/doctor/checks.go", r.displayPath("/repo/internal/doctor/checks.go"))
	})

	t.Run("root empty, ws nil: absolute path", func(t *testing.T) {
		r := &runner{}
		assert.Equal(t, "/repo/internal/doctor/checks.go", r.displayPath("/repo/internal/doctor/checks.go"))
	})
}

// rootedWorkspace is a types.WorkspaceReader that answers Root() with a fixed value;
// every other method panics via the embedded nil interface if exercised. Its harness
// wiring is unknown unless boundWorkspace built it.
type rootedWorkspace struct {
	types.WorkspaceReader
	root string
}

func (r rootedWorkspace) Root() string { return r.root }

// boundWorkspace is a rootedWorkspace at root whose magusfile wired ids, bound the way a
// load binds a workspace to its registry, until the test ends.
func boundWorkspace(t testing.TB, root string, ids ...string) *rootedWorkspace {
	t.Helper()
	ws := &rootedWorkspace{root: root}
	reg := workspace.NewWorkspaceRegistry()
	for _, id := range ids {
		reg.AddHarness(id)
	}
	workspace.BindRegistry(ws, reg)
	t.Cleanup(func() { workspace.UnbindRegistry(ws) })
	return ws
}

// A check that reads the wiring of a workspace no load bound reports it unknown, never
// a pass over "nothing wired".
func TestHarnessChecksReportUnknownWiring(t *testing.T) {
	r := &runner{ws: rootedWorkspace{root: t.TempDir()}}
	for _, got := range []check.Check{r.checkGuardWiring(t.Context()), r.checkCheckpointWiring(t.Context()), r.checkMCPClient(t.Context())} {
		assert.Equal(t, check.Advice, got.Status, got.Name)
		assert.Equal(t, check.EvidenceUnknown, got.Evidence, got.Name)
		assert.Contains(t, got.Message, "the wired harnesses are unknown", got.Name)
	}
}

func TestCheckConfigFile(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)

	t.Run("no config file", func(t *testing.T) {
		root := t.TempDir()
		r := &runner{root: root}
		got := r.checkConfigFile()
		assert.Equal(t, check.OK, got.Status, got.Message)
		assert.Contains(t, got.Message, "defaults")
	})

	t.Run("valid config", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.Write("magus.yaml", "log:\n  format: json\n")
		r := &runner{root: w.Root()}
		got := r.checkConfigFile()
		assert.Equal(t, check.OK, got.Status, got.Details)
	})

	t.Run("unknown key", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.Write("magus.yaml", "chace:\n  size_mb: 100\n")
		r := &runner{root: w.Root()}
		got := r.checkConfigFile()
		assert.Equal(t, check.Fail, got.Status)
		assert.NotEmpty(t, got.Details, "expected at least one detail line")
	})

	t.Run("invalid enum value", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.Write("magus.yaml", "cache:\n  mode: turbo\n")
		r := &runner{root: w.Root()}
		got := r.checkConfigFile()
		assert.Equal(t, check.Fail, got.Status)
	})

	t.Run("dotted filename", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.Write(".magus.yaml", "log:\n  format: text\n")
		r := &runner{root: w.Root()}
		got := r.checkConfigFile()
		assert.Equal(t, check.OK, got.Status, got.Details)
	})
}

func TestCheckCacheWritable(t *testing.T) {
	t.Run("writable dir", func(t *testing.T) {
		root := t.TempDir()
		userCache := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", userCache)
		r := &runner{root: root, opts: options{cfg: config.Config{}}}
		got := r.checkCacheWritable()
		assert.Equal(t, check.OK, got.Status, got.Message)
		assert.Contains(t, got.Message, root)
		_, err := os.Stat(filepath.Join(root, ".magus"))
		require.NoError(t, err, "cache dir not created")
		store, err := config.StoreDir(root, config.Config{})
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(store, userCache), "the shared store lives in the user cache: %s", store)
		assert.Contains(t, got.Message, store, "the check names the store every checkout shares")
		_, err = os.Stat(store)
		require.NoError(t, err, "store not created")
	})

	t.Run("absolute cache dir override", func(t *testing.T) {
		root := t.TempDir()
		cacheDir := t.TempDir()
		r := &runner{root: root, opts: options{cfg: config.Config{Cache: config.Cache{Dir: cacheDir}}}}
		got := r.checkCacheWritable()
		assert.Equal(t, check.OK, got.Status, got.Message)
		assert.Contains(t, got.Message, cacheDir)
	})

	t.Run("unwritable dir", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can write anywhere; skipping permission test")
		}
		root := t.TempDir()
		cacheDir := filepath.Join(root, "locked")
		require.NoError(t, os.MkdirAll(cacheDir, 0o755))
		require.NoError(t, os.Chmod(cacheDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(cacheDir, 0o755) })
		r := &runner{root: root, opts: options{cfg: config.Config{Cache: config.Cache{Dir: cacheDir}}}}
		got := r.checkCacheWritable()
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})
}

func TestCheckVCSBaseRef(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}

	t.Run("disabled", func(t *testing.T) {
		f := false
		got := checkVCSBaseRef(context.Background(), t.TempDir(), types.VCSOptions{Enabled: &f})
		assert.Equal(t, check.OK, got.Status)
	})

	t.Run("valid HEAD ref", func(t *testing.T) {
		root := testkit.NewRepository(t, map[string]string{"README": "hello"}).Root()
		t.Setenv("MAGUS_VCS_BASE_REF", "HEAD")
		got := checkVCSBaseRef(context.Background(), root, types.VCSOptions{})
		assert.Equal(t, check.OK, got.Status, got.Details)
	})

	t.Run("bogus ref fails", func(t *testing.T) {
		root := testkit.NewRepository(t, map[string]string{"README": "hello"}).Root()
		t.Setenv("MAGUS_VCS_BASE_REF", "refs/does/not/exist")
		got := checkVCSBaseRef(context.Background(), root, types.VCSOptions{})
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, got.Message, "refs/does/not/exist")
		_, arg, ok := strings.Cut(strings.Join(got.Details, "\n"), " config set ")
		require.True(t, ok)
		key, value, err := config.ParseSetArg(arg)
		require.NoError(t, err)
		assert.Contains(t, config.KnownKeys(), key)
		assert.Equal(t, "main", value)
	})

	t.Run("detached HEAD ok when base_ref resolves", func(t *testing.T) {
		repo := testkit.NewRepository(t, map[string]string{"README": "hello"})
		repo.Git("checkout", "--detach", "HEAD")
		t.Setenv("MAGUS_VCS_BASE_REF", "HEAD")
		got := checkVCSBaseRef(context.Background(), repo.Root(), types.VCSOptions{})
		assert.Equal(t, check.OK, got.Status)
	})
}

func TestCheckSymlinks(t *testing.T) {
	t.Run("no symlinks", func(t *testing.T) {
		root := testkit.NewWorkspace(t).Root()
		mustMkdir(t, filepath.Join(root, "api"))
		got := checkSymlinks(root)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("in-tree symlink is ok", func(t *testing.T) {
		root := testkit.NewWorkspace(t).Root()
		mustMkdir(t, filepath.Join(root, "api"))
		mustSymlink(t, "api", filepath.Join(root, "alias"))
		got := checkSymlinks(root)
		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("escaping symlink fails", func(t *testing.T) {
		root := testkit.NewWorkspace(t).Root()
		outside := testkit.NewWorkspace(t).Root()
		mustSymlink(t, outside, filepath.Join(root, "escape"))
		got := checkSymlinks(root)
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})

	t.Run("dangling symlink to outside fails", func(t *testing.T) {
		root := testkit.NewWorkspace(t).Root()
		mustSymlink(t, "../../nonexistent", filepath.Join(root, "escape"))
		got := checkSymlinks(root)
		assert.Equal(t, check.Fail, got.Status, got.Message)
	})

	t.Run("symlinks inside ignore dirs are skipped", func(t *testing.T) {
		root := testkit.NewWorkspace(t).Root()
		outside := testkit.NewWorkspace(t).Root()
		gitDir := filepath.Join(root, ".git")
		mustMkdir(t, gitDir)
		mustSymlink(t, outside, filepath.Join(gitDir, "escape"))
		got := checkSymlinks(root)
		assert.Equal(t, check.OK, got.Status, "ignore dir not scanned: "+got.Message)
	})
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	require.NoErrorf(t, os.MkdirAll(p, 0o755), "mkdir %s", p)
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	require.NoErrorf(t, os.Symlink(target, link), "symlink %s -> %s", link, target)
}

func TestCheckNearDuplicateServices(t *testing.T) {
	dbProject := func(path string, args ...string) *types.Project {
		fixture := spell.New("docker",
			spell.WithTargets("db"),
			spell.WithServiceTargets("db"),
			spell.Options{Operations: map[string]spell.Op{
				"db": {Command: spell.Command{Bin: "docker", Args: append([]string{"run"}, args...)}},
			}},
		)
		return &types.Project{Path: path, ResolvedSpells: []*spell.Spell{fixture}}
	}

	t.Run("clean when no services", func(t *testing.T) {
		got := (&runner{}).checkNearDuplicateServices(nil)
		assert.Equal(t, check.OK, got.Status)
	})

	t.Run("flags near-duplicates", func(t *testing.T) {
		got := (&runner{}).checkNearDuplicateServices([]*types.Project{
			dbProject("web", "-e", "POSTGRES_DB=api", "-p", "5432:5432", "postgres:15"),
			dbProject("billing", "-e", "POSTGRES_DB=billing", "-p", "5432:5432", "postgres:15"),
		})
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, strings.Join(got.Details, "\n"), "MGS5001")
	})

	t.Run("silent for identical services", func(t *testing.T) {
		got := (&runner{}).checkNearDuplicateServices([]*types.Project{
			dbProject("a", "-p", "5432:5432", "postgres:15"),
			dbProject("b", "-p", "5432:5432", "postgres:15"),
		})
		assert.Equal(t, check.OK, got.Status)
	})
}

// TestCheckGraphBounds pins the sibling of the escaping-symlink check: the graph
// must not name a location outside the workspace. A real graph carried 93 such
// nodes, put there by a language indexer reporting document paths for the dependencies it
// resolved.
func TestCheckGraphBounds(t *testing.T) {
	t.Run("in-workspace nodes pass", func(t *testing.T) {
		got := checkGraphBounds([]types.KnowledgeNode{
			{ID: "file:cmd/magus/vcs.go", Kind: "file", Label: "cmd/magus/vcs.go", Source: "cmd/magus/vcs.go"},
			{ID: "dir:cmd/magus", Kind: "dir", Label: "cmd/magus", Source: "cmd/magus"},
		})
		assert.Equal(t, check.Check{
			Name:    "graph-bounds",
			Status:  check.OK,
			Message: "2 graph node(s); none name a path outside the workspace",
		}, got)
	})

	t.Run("escaping dir node fails", func(t *testing.T) {
		const escape = "../../../../../Library/Caches/go-build/01"
		got := checkGraphBounds([]types.KnowledgeNode{{ID: "dir:" + escape, Kind: "dir", Label: escape, Source: escape}})
		assert.Equal(t, check.Check{
			Name:    "graph-bounds",
			Status:  check.Fail,
			Message: "1 graph node(s) name a location outside the workspace; the graph is rendered into the docs site and shared through the remote cache, so they leak a local machine's layout",
			Details: []string{"dir:" + escape},
		}, got)
	})

	t.Run("path carried only in the label is still caught", func(t *testing.T) {
		// The overlay shards (@coverage, @vcs) mint partial nodes with no Source, so a
		// check reading Source alone would wave these through.
		got := checkGraphBounds([]types.KnowledgeNode{{ID: "file:../escape.go", Kind: "file", Label: "../escape.go"}})
		assert.Equal(t, check.Check{
			Status:  check.Fail,
			Details: []string{"file:../escape.go"},
		}, withoutWording(got))
	})

	t.Run("import specifiers are exempt", func(t *testing.T) {
		// An import node's ID is the specifier a source file literally wrote, so it
		// records what the code says rather than a path magus resolved.
		got := checkGraphBounds([]types.KnowledgeNode{{ID: "import:../../badge", Kind: "import", Label: "../../badge"}})
		assert.Equal(t, check.OK, got.Status)
	})

	t.Run("no graph supplied is skipped, not passed", func(t *testing.T) {
		r := &runner{}
		assert.Equal(t, check.Check{
			Name:     "graph-bounds",
			Status:   check.OK,
			Evidence: check.EvidenceUnknown,
			Message:  "no knowledge graph supplied; skipped",
		}, r.checkGraphBounds(t.Context()))
	})

	t.Run("a graph that fails to build fails loudly", func(t *testing.T) {
		r := &runner{opts: options{graphNodes: func(context.Context) ([]types.KnowledgeNode, error) {
			return nil, errors.New("boom")
		}}}
		assert.Equal(t, check.Check{
			Name:    "graph-bounds",
			Status:  check.Fail,
			Message: "could not build the knowledge graph: boom",
		}, r.checkGraphBounds(t.Context()))
	})
}

// TestBuildServerInfoRespectsServerDisabled pins that server.enabled=false stops the
// probe before it resolves an address, let alone dials one.
//
// The regression this guards is a silent one: the probe used to fall straight through to
// address resolution, which never consults the setting, so an invocation that had opted
// out of the server still reached whatever server the host happened to be running. It
// surfaced as a testscript failure: the suite sets MAGUS_SERVER_ENABLED=false to stay
// hermetic, and `magus doctor` then probed the real socket and reported on a bridge the
// test never asked about. It reproduced only where a server was actually up (CI), which
// is what made it hard to see.
//
// Addr is set deliberately: it is the one input BuildServerInfo honours
// without any discovery, so asserting SockAddr stays EMPTY proves the short-circuit fires
// ahead of address resolution. Without it the field is populated even when nothing
// answers, which is exactly the assertion that fails if the guard is removed. Testing it
// this way needs no live server, so the test discriminates on any machine, unlike a
// Reachable-only assertion, which passes vacuously wherever discovery finds nothing.
func TestBuildServerInfoRespectsServerDisabled(t *testing.T) {
	di := BuildServerInfo(context.Background(), ServerSource{
		Addr:          "unix:///nonexistent/magus-test.sock",
		ServerEnabled: false,
	})

	assert.Empty(t, di.SockAddr, "a disabled server must not even resolve an address")
	assert.False(t, di.Reachable, "a disabled server must never be dialled")
	assert.Empty(t, di.Workspaces, "no workspaces are reported from a server that was not asked")
}

// TestStatusGlyph maps every documented status to its plain (uncoloured) marker and
// confirms the unknown-status fallback.
func TestStatusGlyph(t *testing.T) {
	assert.Equal(t, "[pass]", statusGlyph(check.OK, false))
	assert.Equal(t, "[fail]", statusGlyph(check.Fail, false))
	assert.Equal(t, "[?]", statusGlyph("", false))
	assert.Equal(t, "[?]", statusGlyph("unknown", false))
	assert.Equal(t, "[?]", statusGlyph("OK", false)) // case-sensitive by design
	// Coloured variant wraps the marker in ANSI but preserves the label.
	assert.Contains(t, statusGlyph(check.Fail, true), "[fail]")
	assert.Contains(t, statusGlyph(check.Fail, true), "\x1b[31m")
}

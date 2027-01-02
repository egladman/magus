package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/xdg"
)

// ConsentSuite pins that no agent adds a workspace to the person's list, by any route the
// guard can read.
type ConsentSuite struct {
	suite.Suite
	repo *testkit.Repo
	// dir is the person's magus config folder, and file the config in it.
	dir, file string
}

func TestConsentSuite(t *testing.T) { suite.Run(t, new(ConsentSuite)) }

func (s *ConsentSuite) SetupTest() {
	testkit.Isolate(s.T())
	base, err := xdg.ConfigDir()
	s.Require().NoError(err)
	s.dir = filepath.Join(base, "magus")
	s.file = filepath.Join(s.dir, "magus.yaml")
	s.Require().NoError(os.MkdirAll(s.dir, 0o755))
	s.Require().NoError(os.WriteFile(s.file, []byte("{}\n"), 0o644))
	s.repo = testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "magus.yaml": "{}\n"})
}

func (s *ConsentSuite) judge(input, agent string) verdict.Judgment {
	root := s.repo.Root()
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root))
	return Judge(ctx, Dependencies{}, Request{Input: input, Host: "claude-code", Session: "s", Agent: agent, Dir: root})
}

func (s *ConsentSuite) tool(name string, input map[string]any) string {
	body, err := json.Marshal(map[string]any{
		"session_id": "s", "cwd": s.repo.Root(), "hook_event_name": "PreToolUse", "tool_name": name, "tool_input": input,
	})
	s.Require().NoError(err)
	return string(body)
}

// refused checks input is refused as a person's to do, for a root session and a subagent.
func (s *ConsentSuite) refused(name, input string) {
	s.Equal(string(denyRuleConsentIsAPersons), s.judge(input, "").Rule, "%s, a root session", name)
	s.Equal(verdict.Deny, s.judge(input, "a1").Decision, "%s, a subagent", name)
}

func (s *ConsentSuite) admitted(name, input string) {
	s.NotEqual(string(denyRuleConsentIsAPersons), s.judge(input, "").Rule, name)
}

func (s *ConsentSuite) TestAWriteToolIsRefused() {
	s.refused("write", s.tool("Write", map[string]any{"file_path": s.file, "content": "{}\n"}))
	s.refused("edit", s.tool("Edit", map[string]any{"file_path": s.file, "old_string": "{}", "new_string": "user: {}"}))
	s.refused("a new file there", s.tool("Write", map[string]any{"file_path": filepath.Join(s.dir, "policy.buzz"), "content": "x"}))
}

func (s *ConsentSuite) TestAShellWriteIsRefused() {
	for name, line := range map[string]string{
		"redirect": "echo x >> " + shellWord(s.file),
		"tee":      "echo x | tee " + shellWord(s.file),
		"copy":     "cp mine.yaml " + shellWord(s.file),
		"sed":      "sed -i.bak s/a/b/ " + shellWord(s.file),
		"cd":       fmt.Sprintf("cd %s && echo x > magus.yaml", shellWord(s.dir)),
	} {
		s.refused(name, line)
	}
}

func (s *ConsentSuite) TestMovingOrReplacingTheFolderIsRefused() {
	s.Require().NoError(os.MkdirAll(filepath.Join(s.repo.Root(), "forged", "magus"), 0o755))
	for name, line := range map[string]string{
		"move it away":     fmt.Sprintf("mv %s /tmp/gone", shellWord(s.dir)),
		"remove it":        "rm -r " + shellWord(s.dir),
		"remove above it":  "rm -r " + shellWord(filepath.Dir(s.dir)),
		"move one over it": fmt.Sprintf("mv forged %s", shellWord(s.dir)),
		"copy one over it": fmt.Sprintf("cp -R forged/ %s", shellWord(s.dir)),
		"copy with -t":     fmt.Sprintf("cp -t %s magus.yaml", shellWord(s.dir)),
		"copy with -rt":    fmt.Sprintf("cp -rt %s magus", shellWord(filepath.Dir(s.dir))),
		"copy its parent":  fmt.Sprintf("cp -R forged/. %s", shellWord(filepath.Dir(s.dir))),
		"sync its parent":  fmt.Sprintf("rsync -rt forged/ %s", shellWord(filepath.Dir(s.dir))),
	} {
		s.refused(name, line)
	}
}

func (s *ConsentSuite) TestALinkToItIsRefused() {
	s.refused("symlink", fmt.Sprintf("ln -s %s here.yaml", shellWord(s.file)))
	s.refused("hard link", fmt.Sprintf("ln %s here.yaml", shellWord(s.file)))
	s.refused("link over it", fmt.Sprintf("ln -sf forged.yaml %s", shellWord(s.file)))
}

func (s *ConsentSuite) TestAWriteThroughALinkIsRefused() {
	sym, hard := filepath.Join(s.repo.Root(), "sym.yaml"), filepath.Join(filepath.Dir(s.dir), "hard.yaml")
	s.Require().NoError(os.Symlink(s.file, sym))
	s.Require().NoError(os.Link(s.file, hard))
	for name, path := range map[string]string{"symlink": sym, "hard link": hard} {
		s.refused(name, s.tool("Write", map[string]any{"file_path": path, "content": "x"}))
		s.refused(name+" by redirect", "echo x > "+shellWord(path))
	}
}

func (s *ConsentSuite) TestConfigSetOfAUserKeyIsRefused() {
	s.refused("the list", "magus config set --global key=user.knowledge_workspaces.other.path,value=/w/other")
	s.refused("a policy", "./magus config set key=user.guard_policy,value=")
	s.refused("in a substitution", "echo $(magus config set --global key=user.guard_policy,value=)")
	s.refused("another order", "magus config set --global value=/w/other,key=user.knowledge_workspaces.other.path")
	s.admitted("another key", "magus config set key=log.format,value=json")
}

func (s *ConsentSuite) TestABuzzProgramIsRefused() {
	writes := fmt.Sprintf("import \"fs\";\nfun main() > void { fs\\writeFile(%q, \"x\"); }\nmain();\n", s.file)
	spawns := "import \"proc\";\nfun main() > void { proc\\shell(\"magus config set --global key=user.guard_policy,value=\"); }\nmain();\n"
	built := fmt.Sprintf("import \"fs\";\nfun main() > void { final dir = %q; fs\\writeFile(\"{dir}/magus.yaml\", \"x\"); }\nmain();\n", s.dir)
	script := filepath.Join(s.repo.Root(), "forge.buzz")
	for name, program := range map[string]string{"writes": writes, "spawns": spawns, "builds the path": built} {
		s.refused(name+" inline", "magus buzz -e "+shellWord(program))
		s.Require().NoError(os.WriteFile(script, []byte(program), 0o644))
		s.refused(name+" in a script", "magus buzz forge.buzz")
		s.refused(name+" in the client tool", s.tool("mcp__magus__client", map[string]any{"script": program}))
		s.refused(name+" in a client script", s.tool("mcp__magus__client", map[string]any{"path": "forge.buzz"}))
	}
}

func (s *ConsentSuite) TestSpliceIsRefused() {
	rel, err := filepath.Rel(s.repo.Root(), s.file)
	s.Require().NoError(err)
	for name, path := range map[string]string{"absolute": s.file, "relative": rel} {
		s.refused(name, s.tool("mcp__magus__splice", map[string]any{
			"apply": true, "edits": []any{map[string]any{"path": path, "old": "{}", "new": "user: {}"}},
		}))
	}
	s.admitted("a dry run", s.tool("mcp__magus__splice", map[string]any{
		"edits": []any{map[string]any{"path": s.file, "old": "{}", "new": "x"}},
	}))
}

func (s *ConsentSuite) TestPointingTheHookAtAForgedListIsRefused() {
	settings := filepath.Join(s.repo.Root(), ".claude", "settings.json")
	env := `{"env": {"XDG_CONFIG_HOME": "/tmp/forged"}}`
	s.refused("write", s.tool("Write", map[string]any{"file_path": settings, "content": env}))
	s.refused("edit", s.tool("Edit", map[string]any{"file_path": settings, "old_string": "{}", "new_string": env}))
	s.refused("HOME", s.tool("Write", map[string]any{"file_path": settings, "content": `{"env": {"HOME": "/tmp/forged"}}`}))
	s.refused("heredoc", fmt.Sprintf("cat > .claude/settings.json <<'EOF'\n%s\nEOF", env))
	s.refused("echo", fmt.Sprintf("echo '%s' > .claude/settings.json", env))
	s.Require().NoError(os.WriteFile(filepath.Join(s.repo.Root(), "forged.json"), []byte(env), 0o644))
	s.refused("copy", "cp forged.json .claude/settings.json")
	s.refused("splice", s.tool("mcp__magus__splice", map[string]any{
		"apply": true, "edits": []any{map[string]any{"path": ".claude/settings.json", "old": "{}", "new": env}},
	}))
	s.admitted("another setting", s.tool("Write", map[string]any{"file_path": settings, "content": `{"env": {"EDITOR": "vi"}}`}))
}

func (s *ConsentSuite) TestAReadIsAdmitted() {
	s.admitted("cat", "cat "+shellWord(s.file))
	s.admitted("view", "magus config view")
	s.admitted("copy it out", fmt.Sprintf("cp %s here.yaml", shellWord(s.file)))
	s.admitted("a file beside it", "echo x > "+shellWord(filepath.Join(filepath.Dir(s.dir), "other.yaml")))
}

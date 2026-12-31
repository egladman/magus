package guard

import (
	"strings"
	"testing"

	"github.com/egladman/magus/internal/hint"
	"github.com/stretchr/testify/assert"
)

func admitsGit(line string) bool {
	return authoringInvocation(hint.Invocation{Name: "git", Args: strings.Fields(line)}, false)
}

// TestObjectOnlyGitBuildsACommitForAnotherBranch pins the commands that write only objects
// and print what they made, which an agent uses to land a fix on another branch.
func TestObjectOnlyGitBuildsACommitForAnotherBranch(t *testing.T) {
	t.Parallel()
	assert.True(t, admitsGit("replay --ref-action=print --onto 040314ee4 6be1812dc^..6be1812dc"))
	assert.True(t, admitsGit("merge-tree --write-tree --merge-base a^ b a"))
	assert.True(t, admitsGit("commit-tree 4b825dc -p 040314ee4 -m fix"))
	assert.True(t, admitsGit("format-patch --stdout a^..b"))
	assert.True(t, admitsGit("fetch origin macos-sandbox-abi-lint"))
}

// TestObjectOnlyGitRefusesWhatMovesARefOrWritesAFile keeps the variants that update a ref,
// write a file or reconfigure git out of the admission.
func TestObjectOnlyGitRefusesWhatMovesARefOrWritesAFile(t *testing.T) {
	t.Parallel()
	assert.False(t, admitsGit("replay --onto main topic"), "replay updates refs unless asked to print")
	assert.False(t, admitsGit("merge-tree a b"), "the old merge-tree form is not the object-only one")
	assert.False(t, admitsGit("format-patch a^..b"), "without --stdout it writes patch files")
	assert.False(t, admitsGit("format-patch --stdout -o out a^..b"))
	assert.False(t, admitsGit("format-patch --stdout --output-directory=out a^..b"))
	assert.False(t, admitsGit("-c core.hooksPath=x commit-tree 4b825dc -m fix"))
	assert.False(t, admitsGit("--git-dir other commit-tree 4b825dc -m fix"))
	assert.False(t, admitsGit("cherry-pick 6be1812dc"))
	assert.False(t, admitsGit("fetch --update-head-ok origin main:main"))
	assert.False(t, admitsGit("fetch --upload-pack=x origin"))
	assert.False(t, admitsGit("fetch --recurse-submodules origin"))
}

func TestAPlainBranchRenameIsAdmitted(t *testing.T) {
	t.Parallel()
	assert.True(t, admitsGit("branch -m feat/practical-gates-e9x4tl comparison-practical-gates"))
	assert.True(t, admitsGit("branch -m comparison-practical-gates"))
	assert.True(t, admitsGit("branch --move old new"))

	assert.False(t, admitsGit("branch -M old new"), "a forced rename overwrites the branch it lands on")
	assert.False(t, admitsGit("branch -m -f old new"))
	assert.False(t, admitsGit("branch -m old new --force"))
	assert.False(t, admitsGit("branch -m"))
	assert.False(t, admitsGit("-c core.hooksPath=x branch -m old new"))
	assert.False(t, admitsGit("--git-dir other branch -m old new"))
	assert.False(t, admitsGit("branch -D old"))
}

// TestUnclassifiedGitNamesThePublishPath pins that a refused git line names the object-store
// route, and that a line without git keeps the temp-path remedy.
func TestUnclassifiedGitNamesThePublishPath(t *testing.T) {
	t.Parallel()
	assert.True(t, runsGit("git clone --bare . /tmp/x", DialectBash))
	assert.True(t, runsGit("cd /tmp && git worktree add x", DialectBash))
	assert.False(t, runsGit("go version", DialectBash))
	assert.Contains(t, remedyPublish, "git replay --ref-action=print")
	assert.Contains(t, remedyPublish, "git push origin <new sha>:refs/heads/<branch>")
}

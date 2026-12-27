package guard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/clikit/command"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/testkit/register"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/diff"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestEvaluateBashGuard(t *testing.T) {
	// The parameterized rules, spelled as their operand so a row reads as the rule
	// and what it fired on rather than as a struct literal.
	wholeTree := func(op string) denyRule { return denyRule{Name: denyRuleWholeTree, Arg: op} }
	sharedStash := func(verb string) denyRule { return denyRule{Name: denyRuleSharedStash, Arg: verb} }
	rawTool := func(argv string) denyRule { return denyRule{Name: denyRuleRawTool, Arg: argv} }

	tests := []struct {
		command string
		// rule is the deny the command must earn, compared whole: the rule that fired
		// plus what it fired on. A non-zero value is what makes a row a deny row, so
		// there is no opt-out: a row that denies while declaring no rule lands on the
		// pass-silently assertion below and fails.
		//
		// The identity is compared rather than the reason, which is prose written for
		// the reader: asserting on a substring of it could not distinguish two rules
		// that share a sentence, and rewording one churned the table.
		rule    denyRule
		context string // "" for none, else a substring the context must carry
		// denySays and denyOmits are the exception to the rule above: the scope note is
		// not a rule identity, it is prose whose PRESENCE is the contract, so it is
		// asserted as a substring on both sides.
		denySays  string
		denyOmits string
	}{
		{command: "git stash", rule: wholeTree("git stash")},
		{command: "git stash push -u", rule: wholeTree("git stash")},
		{command: "cd /repo && git stash", rule: wholeTree("git stash")},
		// Restoring a stash used to be treated as safe. It is not, in a repository with
		// more than one worktree: the stash stack is per-REPOSITORY, so an unqualified
		// pop takes whatever sits at stash@{0} (often another checkout's work) and
		// drops the entry once it applies. Naming the entry is the deliberate form.
		// The rule is the SHARED-STACK one, not the whole-tree one: an unqualified
		// restore is refused for taking whichever entry sits at stash@{0}.
		{command: "git stash pop", rule: sharedStash("pop")},
		{command: "git stash apply", rule: sharedStash("apply")},
		{command: "git stash drop", rule: sharedStash("drop")},
		{command: "git stash pop stash@{2}"},
		{command: "git stash apply stash@{0}"},
		// A PATH-SCOPED push moves only what it names, so the whole-tree reason
		// does not reach it. This is also the bootstrap-deadlock escape CLAUDE.md
		// documents (shelve the one hunk an old binary rejects, build, restore),
		// which this rule denied, putting the documented answer out of reach.
		{command: "git stash push -- magusfile.buzz"},
		{command: "git stash push -m wip -- spells/github/actions/spell.buzz"},
		// Naming nothing still stashes everything, pathspec-less flags included.
		{command: "git stash push", rule: wholeTree("git stash")},
		{command: "git stash push -m wip", rule: wholeTree("git stash")},
		{command: "git stash list"},
		{command: "git stash show"},
		// Removing a worktree is judged from the worktree and the job store, which this pure
		// rule set does not read (TestWorktreeRemoveDeniesEachUnsafeCondition).
		{command: "git worktree remove ../wt"},
		{command: "git worktree list"},
		{command: "git reset --hard origin/main", rule: wholeTree("git reset --hard")},
		{command: "git reset HEAD~1"},
		{command: "git reset && tool --hard-mode"},
		{command: "git checkout .", rule: wholeTree("git checkout .")},
		{command: "git checkout -- .", rule: wholeTree("git checkout .")},
		// A TREE-ISH before the pathspec is still the whole tree. These read as narrow
		// reverts while the first operand was compared against ".", so the revision was
		// what got tested and the pathspec was never reached.
		{command: "git checkout HEAD -- .", rule: wholeTree("git checkout .")},
		{command: "git checkout HEAD .", rule: wholeTree("git checkout .")},
		{command: "git checkout origin/main -- .", rule: wholeTree("git checkout .")},
		{command: "git restore --source HEAD .", rule: wholeTree("git restore .")},
		{command: "git restore --source=HEAD .", rule: wholeTree("git restore .")},
		// Restoring a path from one SIDE of an operation in progress. It reads as a
		// narrow revert and is not: the working-tree copy is the merge, and this
		// replaces it with one half. It dropped a branch's own side of a merged
		// feature here, green the whole way.
		{command: "git checkout MERGE_HEAD -- magusfile.buzz",
			rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "MERGE_HEAD"}},
		{command: "git checkout ORIG_HEAD -- a.go",
			rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "ORIG_HEAD"}},
		{command: "git restore --source=MERGE_HEAD -- a.go",
			rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "MERGE_HEAD"}},
		{command: "git restore --source MERGE_HEAD -- a.go",
			rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "MERGE_HEAD"}},
		{command: "git checkout CHERRY_PICK_HEAD -- a.go",
			rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "CHERRY_PICK_HEAD"}},
		// Moving HEAD to that ref touches no file, so it is not this rule's business.
		{command: "git checkout MERGE_HEAD"},
		// The whole-tree rule owns the pathspec-is-everything case, whichever ref
		// precedes it, and it is the older and broader reason.
		{command: "git checkout MERGE_HEAD -- .", rule: wholeTree("git checkout .")},
		{command: "git checkout main"},
		{command: "git checkout -b feat/x"},
		{command: "git restore .", rule: wholeTree("git restore .")},
		// A path-scoped revert advises now: discarding a file because you did not
		// hand-edit it is the most common wrong reflex about generated output.
		{command: "git restore cmd/magus/agent.go", context: "classify before reverting"},
		{command: "git checkout -- gen/", context: "role=output"},
		{command: "git checkout HEAD -- docs/gen", context: "role=output"},
		{command: "git clean -fd", rule: wholeTree("git clean")},
		{command: "git clean -fdx", rule: wholeTree("git clean")},
		{command: "git clean --force", rule: wholeTree("git clean")},
		{command: "git clean -n"},
		// READ-ONLY clean invocations. Matching any word containing one of fdxX denied
		// both of these on the letters inside the flag NAME ("dry" and "exclude") for
		// commands that delete nothing.
		{command: "git clean --dry-run"},
		{command: "git clean --exclude=build"},
		{command: "git clean -n -fd"},
		{command: "git clean -ndx"},
		{command: "git commit -m 'x'", context: "git add -- <paths>"},
		// A deny refuses the whole line, so it says so when the line held more than the
		// one command that earned it. The reason text was always right about the construct
		// and always silent about the blast radius, and a reader who fixes the named
		// command and assumes the rest ran is the failure this closes.
		{command: "echo hi && git stash", rule: wholeTree("git stash"), denySays: "\nnothing ran (2 commands)"},
		{command: "git stash", rule: wholeTree("git stash"), denyOmits: "nothing ran"},

		// Every OTHER backend magus drives, which had no rules at all until 2026-09-08.
		// The guard doc justified that by saying jj "snapshots the working copy and keeps
		// an operation log, so its nearest equivalents are undoable", true of jj, and
		// generalized to Mercurial without argument. hg has no operation log, and hg purge
		// deletes untracked files with no backup, which is git clean -f's blast radius
		// exactly. So an hg user had none of a git user's protection.
		{command: "hg purge", rule: wholeTree("hg purge")},
		{command: "hg clean", rule: wholeTree("hg clean")},
		{command: "sl purge", rule: wholeTree("sl purge")},
		{command: "hg revert --all", rule: wholeTree("hg revert --all")},
		{command: "hg update -C", rule: wholeTree("hg update --clean")},
		{command: "sl goto --clean", rule: wholeTree("sl goto --clean")},
		{command: "jj abandon", rule: wholeTree("jj abandon")},
		{command: "jj restore", rule: wholeTree("jj restore")},
		// SCOPED forms stay allowed, matching the git rules: naming paths is the
		// difference between discarding a tree and discarding what you enumerated.
		{command: "hg revert internal/agent/catalog.go"},
		{command: "jj restore internal/agent/catalog.go"},
		{command: "hg update default"},
		{command: "hg status"},
		{command: "jj log"},
		// Prose, not a command: the parsed path is why these do not match, and it is the
		// same reason gitGuard stopped pattern-matching.
		{command: "echo 'run hg purge to clean up'"},

		// Push, not commit: committing mid-mess is ordinary, publishing is the
		// moment the work stops being yours alone.
		{command: "git push origin HEAD", context: "magus affected ci"},
		{command: "git push --force-with-lease", context: "magus affected ci"},
		// A global option before the subcommand is still a push. Missing it let
		// `git -C . push` past the push gate, and with it past the person's approval.
		{command: "git -C . push origin HEAD", context: "magus affected ci"},
		{command: "git -c push.default=current push", context: "magus affected ci"},
		// Every backend magus drives publishes, and each push reaches the same gate. A push
		// the gate cannot see is a push nobody is asked about.
		{command: "hg push", context: "magus affected ci"},
		{command: "hg -R ../other push -r .", context: "magus affected ci"},
		{command: "hg --cwd ../other push", context: "magus affected ci"},
		{command: "sl push --to main", context: "magus affected ci"},
		{command: "sl -R . push --to main", context: "magus affected ci"},
		{command: "jj git push", context: "magus affected ci"},
		{command: "jj -R ../other git push -b main", context: "magus affected ci"},
		{command: "jj --at-op @ git push --all", context: "magus affected ci"},
		// Stage-everything DENIES: `git add <path>` is an exact equivalent, so the
		// deny costs nothing, and one such call swept 69 files (a regenerated docs
		// site plus five untouched sources) into a commit about four methods.
		{command: "git add -A", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git add --all", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git add .", rule: denyRule{Name: denyRuleStageAll}},
		// -u stages every TRACKED change across the whole tree, the same sweep as -A
		// minus untracked files, and a target's declared outputs are ordinarily
		// tracked already: measured, every real firing of this rule was -u, not -A.
		{command: "git add -u", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git add --update", rule: denyRule{Name: denyRuleStageAll}},
		// The deny holds wherever the stage-everything call sits on the line. It used to
		// be graded in the ADVISORY pass, so any earlier git command that advised answered
		// first and the deny was never reached.
		{command: "git restore -- x && git add -A", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git status && git add .", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git add -A && git push", rule: denyRule{Name: denyRuleStageAll}},
		// Deliberate staging is still only advised: that IS the replacement.
		{command: "git add cmd/magus/agent.go", context: "git add -- <paths>"},
		{command: "git add docs/gen/index.html src/main.go", context: "git add -- <paths>"},
		// A raw tool denies only when a registered spell renders that exact base
		// command and verb. Unsupported runners remain available: a guard funnels
		// capability Magus has, never removes capability it does not.
		// The raw-tool rule carries the RESOLVED command as its Arg, so a row pins
		// both which rule fired and what it judged, the property every wrapper row
		// below exists to prove.
		{command: "go test ./...", rule: rawTool(`go test ./...`)},
		// The tool moved, not the subcommand: same module, same effect, and it ran
		// while the line above was denied.
		{command: "go -C libs/gopherbuzz test ./...", rule: rawTool(`go -C libs/gopherbuzz test ./...`)},
		{command: "go -C . test ./types", rule: rawTool(`go -C . test ./types`)},
		// A global flag does not invent a deny for a subcommand nothing renders.
		{command: "go -C libs/gopherbuzz env GOMODCACHE"},
		// Another tree is not this workspace's to funnel. The target the deny would
		// name runs THIS module's tests, so pointing the caller at it answers a
		// question they did not ask.
		{command: "go -C /elsewhere/repo test ./..."},
		{command: "go -C ../sibling test ./..."},
		// go reads -C after the subcommand too, into the same directory, so each spelling
		// reaches the verdict of the other.
		{command: "go test -C /elsewhere/repo ./..."},
		{command: "go build -C=../sibling -o magus ./cmd/magus"},
		{command: "go test -C libs/gopherbuzz ./...", rule: rawTool(`go test -C libs/gopherbuzz ./...`)},
		{command: "go --C libs/gopherbuzz test ./...", rule: rawTool(`go --C libs/gopherbuzz test ./...`)},
		// An unknown flag before the subcommand ends the read rather than guessing
		// whether the word after it is an operand or the verb. Denying `nx build`
		// here would name an operation the caller never invoked.
		{command: "npx --package nx some-other-bin"},
		{command: "npm test"},
		{command: "npx prettier --check ."},
		{command: "pytest tests/"},
		{command: "cargo build --release", rule: rawTool(`cargo build --release`)},
		{command: "gofmt -w x.go", rule: rawTool(`gofmt -w x.go`)},
		// Anchored to a COMMAND position, so the pattern appearing as TEXT is not a
		// match. This matters far more now these deny: `go test` and `git add -A`
		// turn up constantly in test data, docs, and commit messages, where
		// `git reset --hard` almost never did. Without anchoring, writing this very
		// test file through a shell heredoc was itself denied.
		{command: "echo 'run go test ./... to check'"},
		// A BACKSLASH-escaped separator is not a shell separator: it is a regex
		// alternation inside a quoted argument. Peeling must not reintroduce this:
		// splitting the line into segments does, which is why peeling substitutes.
		{command: `grep -n "golangci-lint\|mockery|gofmt" cmd/`},
		{command: "git commit -m 'stop using git add -A'", context: "git add -- <paths>"},
		{command: "grep -rn 'go test' docs/"},
		// The cd rule is about magus landing on the wrong project, not about cd itself:
		// a cd ahead of ordinary, non-magus work falls through to whatever rule that
		// work earns on its own (here, the raw-tool deny for `go test`).
		{command: "cd /repo && go test ./...", rule: rawTool(`go test ./...`)},
		{command: "make lint; pytest tests/"},
		{command: "go build ./... | tee log", rule: rawTool(`go build ./...`)},
		// A check rendering is covered too: it bypasses the cache, the sandbox and the
		// affected set, exactly as the rewriting form does. gofmt's listing and diff are
		// the exemption, pinned in TestRawToolPassesAGofmtListing.
		// One per tool family a spell renders without a subcommand. Each passed before,
		// because the rendering names no verb and the prefix match had nothing to compare.
		{command: "golangci-lint run ./...", rule: rawTool(`golangci-lint run ./...`)},
		{command: "govulncheck ./...", rule: rawTool(`govulncheck ./...`)},
		{command: "shellcheck scripts/release.sh", rule: rawTool(`shellcheck scripts/release.sh`)},
		// `typos` is the other half of the rule: no built-in spell renders it, so it
		// still passes. A guard funnels a capability magus has, never one it does not.
		{command: "typos"},
		// Asking the binary what it is runs nothing over the tree, and a guard funnels a
		// capability rather than removing one.
		{command: "gofmt --version"},
		{command: "govulncheck -V"},
		// `go build` denies at EVERY output path. Producing a binary is a write,
		// and the write rule has no destination-shaped exceptions.
		{command: "go build -o /tmp/magus ./cmd/magus", rule: rawTool(`go build -o /tmp/magus ./cmd/magus`)},
		{command: "go build ./...", rule: rawTool(`go build ./...`)},
		// PASS-THROUGH WRAPPERS. Each of these passed while its bare form denied,
		// because every raw-tool pattern is anchored at a command position and a
		// wrapper moves the real command off it. The guard peels them and judges
		// the payload, so the verdict is the inner command's on its own merits.
		{command: "mise exec -- env -u GOROOT go test ./...", rule: rawTool(`go test ./...`)},
		{command: "mise x -- go test ./...", rule: rawTool(`go test ./...`)},
		{command: "env -u GOROOT go test ./...", rule: rawTool(`go test ./...`)},
		{command: "GOFLAGS=-count=1 go test ./...", rule: rawTool(`go test ./...`)},
		{command: "GOFLAGS=-count=1 GOEXPERIMENT=jsonv2 go vet ./...", rule: rawTool(`go vet ./...`)},
		{command: "bash -c 'go test ./...'", rule: rawTool(`go test ./...`)},
		{command: `sh -c "gofmt -w x.go"`, rule: rawTool(`gofmt -w x.go`)},
		{command: "timeout 300 go test ./...", rule: rawTool(`go test ./...`)},
		{command: "gtimeout 60 go test ./...", rule: rawTool(`go test ./...`)},
		{command: "nohup pnpm build"},
		{command: "time npx prettier --write ."},
		{command: "nice -n 10 cargo build", rule: rawTool(`cargo build`)},
		{command: "make deps && mise exec -- go generate ./...", rule: rawTool(`go generate ./...`)},
		// env -S / --split-string takes its whole argument AS the command line and
		// never reparses it, so a single token used to tunnel any command (git
		// tier included) straight past the parsed rules. It is peeled like -c now.
		// The git tier is what -S tunnelled, so these must land on the git reasons
		// rather than on any raw-tool one.
		{command: "env -S'git reset --hard HEAD~5'", rule: wholeTree("git reset --hard")},
		{command: "timeout 60 env -S'git clean -fdx'", rule: wholeTree("git clean")},
		{command: "env --split-string='go build -o ./magus ./cmd/magus'", rule: rawTool(`go build -o ./magus ./cmd/magus`)},
		{command: "env -S'go test ./...'", rule: rawTool(`go test ./...`)},
		{command: "env -S 'git reset --hard'", rule: wholeTree("git reset --hard")},
		{command: "env --split-string 'go vet ./...'", rule: rawTool(`go vet ./...`)},
		// A benign payload inside -S is judged on its own merits, like any peel.
		{command: "env -S'ls -la'"},
		// find -exec / -execdir launches a command find never reparses through a
		// shell, so the payload has to be judged directly. An inner sh -c unwraps too.
		{command: "find . -type f -exec gofmt -w {} +", rule: rawTool(`gofmt -w {}`)},
		{command: "find . -name x -exec go test {} +", rule: rawTool(`go test {}`)},
		{command: "find . -type d -execdir go build ./... ;", rule: rawTool(`go build ./...`)},
		{command: "find . -type d -exec sh -c 'go vet ./...' {} ;", rule: rawTool(`go vet ./...`)},
		// find with no -exec, and a benign exec payload, are not the finding.
		{command: `find . -name "*.go"`},
		{command: "find . -type f -name '*.go'"},
		{command: "find . -name '*.tmp' -exec rm {} +"},
		// Stacked wrappers reduce all the way down.
		{command: "env FOO=1 timeout 60 mise exec -- env -u GOROOT go test ./...", rule: rawTool(`go test ./...`)},
		// The wrapper is never the finding. Peeling exists so the payload can be
		// judged; only the actual command determines the verdict.
		{command: "mise exec -- magus run test"},
		{command: "env -u GOROOT magus run build"},
		{command: "mise exec -- env -u GOROOT go build -o /tmp/magus ./cmd/magus", rule: rawTool(`go build -o /tmp/magus ./cmd/magus`)},
		{command: "bash -c 'ls -la'"},
		{command: "mise install"},
		// `mise run <task>` runs a DECLARED mise task, not a smuggled command, so
		// it is not peeled; peeling would misattribute the task's contents.
		{command: "mise run setup"},
		// THE WRITE RULE. A build landing on a tracked path is a write, so only an
		// absolute -o (the documented `/tmp/magus` dev loop) is exempt.
		{command: "go build -o ./bin/magus ./cmd/magus", rule: rawTool(`go build -o ./bin/magus ./cmd/magus`)},
		{command: "go mod tidy", rule: rawTool(`go mod tidy`)},
		// A raw tool is guarded only when a spell renders that program. These have no
		// rendered equivalent, so they remain available instead of being denied by a
		// stale generic list.
		{command: "go mod vendor"},
		{command: "ruff check ."},
		{command: "mypy ."},
		{command: "rustfmt src/main.rs"},
		{command: "vitest run"},
		{command: "buf lint", rule: rawTool(`buf lint`)},
		{command: "golangci-lint run", rule: rawTool(`golangci-lint run`)},
		{command: "buf generate", rule: rawTool(`buf generate`)},
		{command: "mockery"},
		// Trimming magus's own output with the shell. DENIED, not advised: as an
		// advisory this fired repeatedly in one session while its own author kept
		// piping magus into grep anyway, the same trained-reflex result the raw
		// tool advisory produced, so it gets the same answer.
		// The PIPE reason, distinct from the redirect one below: a filter wanted one
		// field, so it is the projection flags that are named.
		{command: "magus affected ci 2>&1 | tail -30", rule: denyRule{Name: denyRuleOutputPipe}},
		{command: "/tmp/magus run test | head -5", rule: denyRule{Name: denyRuleOutputPipe}},
		{command: "MAGUS_X=1 magus ls | grep bar", rule: denyRule{Name: denyRuleOutputPipe}},
		// A MAGUS_* name this magus does not read is a setting that never took effect.
		{command: "MAGUS_NO_WAIT=1 ./magus run test .", rule: denyRule{Name: denyRuleUnknownEnv, Arg: "MAGUS_NO_WAIT"}},
		{command: "MAGUS_CACHE_DIR=/tmp/c ./magus run test ."},
		// Every spelling of an exit-status echo that ends the line.
		{command: `./check.sh; rc=$?; echo "rc=$rc"`, rule: denyRule{Name: denyRuleExitStatusEcho}},
		{command: `./check.sh; rc=$?; echo "rc=$rc"; exit $rc`},
		{command: "magus ls targets . | wc -l", rule: denyRule{Name: denyRuleOutputPipe}},
		{command: "magus run test -s | grep -i fail | head -3", rule: denyRule{Name: denyRuleOutputPipe}},
		// Running magus from a COPY of the workspace in temp/scratchpad. Denied: the
		// verdict describes a tree nobody will ship. Taken from a real observed
		// command that chained a raw `go test`, four redirected magus runs and a
		// hand-rolled PASS/FAIL loop onto one `cd` into a scratchpad copy.
		{command: `SP=/private/tmp/claude-501/x/scratchpad; cd "$SP/fixci" && ./magus run generate:rw .`, rule: denyRule{Name: denyRuleThrowawayCopy}},
		{command: "cd /tmp/copy && magus run lint .", rule: denyRule{Name: denyRuleThrowawayCopy}},
		{command: "cd /private/tmp/x/scratchpad/repo && magus affected ci", rule: denyRule{Name: denyRuleThrowawayCopy}},
		{command: "cd /var/folders/ab/xyz/T/repo && magus run test .", rule: denyRule{Name: denyRuleThrowawayCopy}},
		// Timing magus with the shell. Advisory: magus already prints per-target
		// durations and a cached/ran verdict, and `-s` is what hides them, so the
		// shell timer measures the one number magus gave you and drops the rest.
		{command: "time magus run test .", context: "magus times itself"},
		{command: "time ./magus run test . -s", context: "cached"},
		// The wrapper peeling that judges `time go test` as `go test` would erase
		// the token this rule reads, so it works off the raw line.
		{command: "time go test ./...", rule: rawTool(`go test ./...`)},
		// Bounding magus with the shell kills it from outside; magus_timeout_test.go
		// covers each shape and the command it serves.
		{command: "timeout 300 magus run ci .", rule: denyRule{Name: denyRuleMagusTimeout}},
		{command: "timeout -k 10s 5m ./magus affected ci --no-default-charms", rule: denyRule{Name: denyRuleMagusTimeout}},
		{command: "timeout 60 sleep 30"},
		{command: "timeout 60 magus graph build", rule: denyRule{Name: denyRuleMagusTimeout}},
		{command: "magus run test ."},
		// A cd ahead of magus is the same command as the project operand, so it passes.
		// A cd into a temp or scratchpad copy is the throwaway rule above, and one into
		// another checkout of this repository is sibling-checkout, resolved on disk.
		{command: "cd libs/gopherbuzz && magus run test ."},
		{command: "cd libs/diagnostics"},
		{command: "cd /Users/someone/checkouts/guard-terms"},
		{command: "cd /Users/someone/checkouts/guard-terms && ./magus run lint ."},
		// `cd X && git ...` is `git -C X ...`: the git rules judge it either way.
		{command: "cd /repo && git log --oneline -3"},
		{command: "cd libs/diagnostics; ls"},
		{command: "bash -c 'cd /tmp && ls'"},
		{command: "(cd libs/diagnostics && ls)"},
		// A name merely ENDING in "magus" is not magus: the base name must match exactly,
		// or a wrapper script called notmagus would earn another program's deny.
		{command: "cd libs/foo && notmagus run test"},
		// --root is the sanctioned way to mean a different workspace, and a temp
		// path merely MENTIONED is not a relocation.
		{command: "magus run test . --root /tmp/other-workspace"},
		{command: "magus graph export -o json --tee /tmp/graph.json"},
		// REDIRECTS are denied on the same footing as pipes, and for the same
		// measured reason. These all passed until 2026-08-04, and one session used
		// every shape below to hide a gate's output from itself: `> /dev/null 2>&1`
		// reported an exit code with no cause and forced a re-run to learn it.
		{command: "magus run lint . > /tmp/x.txt", rule: denyRule{Name: denyRuleOutputRedirect}},
		{command: "magus run build . >> /tmp/log.txt", rule: denyRule{Name: denyRuleOutputRedirect}},
		{command: "magus affected ci --silent > /dev/null 2>&1", rule: denyRule{Name: denyRuleOutputRedirect}},
		// --silent plus a redirect is the WORST case, not the careful one: silent
		// mode is quiet until it fails, so the redirect discards exactly the
		// diagnostics it exists to print.
		{command: "magus run lint . --silent > /tmp/x.txt", rule: denyRule{Name: denyRuleOutputRedirect}},
		// --tee is the sanctioned way to keep a copy: it writes the file AND shows
		// the output, so it is never denied.
		{command: "magus affected ci --tee /tmp/ci.log --silent"},
		// `magus query output <ref>` is the ONE exemption: a raw captured tool log
		// has no schema for magus to project, so searching it has no flag that
		// replaces it. The exemption covers redirects too.
		{command: "magus query output ref1a2b3c | grep -n error"},
		{command: "magus query output ref1a2b3c | tail -50"},
		{command: "magus query output ref1a2b3c > /tmp/out.txt"},
		// `magus refs <pattern> --text` is the other exemption: a raw grep
		// replacement whose whole purpose is being piped or redirected. Every
		// OTHER refs invocation (a symbol lookup) still renders a structured
		// record `-o` shapes, so the deny still fires without --text.
		{command: "magus refs TODO --text | grep -n fixme"},
		{command: "magus refs TODO --text > /tmp/hits.txt"},
		{command: "magus refs Open | grep -n Open", context: "needs no pipe: "},
		// An input redirect FEEDS magus rather than hiding what it said.
		{command: "magus buzz - < script.buzz"},
		// magus must be the COMMAND, not a substring: these are paths and text.
		{command: "grep -n x cmd/magus/agent_test.go | head"},
		{command: "ls cmd/magus | wc -l"},
		{command: "cat x | magus buzz -"},
		// jq composes with -o json rather than fighting it.
		{command: "magus graph export -o json | jq ."},
		// A precedent hunt for one distinctive name TRANSLATES: it echoes the identifier back
		// as the exact command, so the reader gets `magus refs funcName` to run.
		{command: `grep -rn "funcName" .`, context: "magus refs funcName"},
		{command: "rg symbolName", context: "magus refs symbolName"},
		// The generic code-search and doc-search advisories are deleted: 0.9% and 2.5%
		// uptake over 6,075 and 812 servings. A search the graph cannot answer exactly,
		// and cannot name one symbol for, passes silently.
		{command: `grep -rn "go test" docs/`},
		{command: "grep -rn mgs_listManifests spells/"},
		{command: "fd -e go"},
		{command: "fd guard_ cmd/magus"},
		{command: "egrep -rn Foo ."},
		{command: `fgrep -rn 'a.b' .`},
		{command: `find . -name '*.go' | xargs grep -l HandleFoo`},
		// A registered diagnostic code has a graph node, so explain answers it exactly.
		{command: "grep -rn MGS2011 docs/", rule: denyRule{Name: denyRuleSymbolSearch, Arg: "diagnostic:MGS2011"}},
		{command: `rg 'MGS2011|MGS3010'`, rule: denyRule{Name: denyRuleSymbolSearch, Arg: "diagnostic:MGS2011,diagnostic:MGS3010"}},
		// A code nothing registers, and a gopherbuzz code, have no node to route to.
		{command: "grep -rn MGS9999 docs/"},
		{command: "grep -rn BZZ1008 libs/"},
		// A search of another tree has no answer in this workspace's graph.
		{command: "grep -rn MGS2011 /tmp/elsewhere"},
		{command: "magus run test libs/diagnostics"},
		{command: "grep pattern onefile.txt"},
		{command: "grep -n x file.go"},
		{command: "cat x | grep y"},
		{command: "go version"},
		{command: "magus run test"},
		{command: "ls -la"},
		{command: "git status --porcelain"},
		{command: "git diff --cached --stat"},
		// Tree identity: a revision alone cannot identify a dirty tree, and
		// checkpoint adds the patch digest that can. Advise: reading the revision
		// is legitimate, and checkpoint is a superset rather than a substitute.
		{command: "git rev-parse HEAD", context: "magus vcs checkpoint"},
		{command: "git rev-parse --short HEAD", context: "magus vcs checkpoint"},
		// The build-stamp spelling: `git describe --tags` is asking for a version string
		// to embed, which a checkpoint does not replace.
		{command: "git describe --tags"},
		// `git stash create` returns a commit object without touching the working
		// tree or the stash stack, so it is not the destructive form.
		{command: "git stash create", context: "magus vcs checkpoint"},
		// rev-parse answers repository-LAYOUT questions too, and none of those is
		// asking which revision this is.
		{command: "git rev-parse --show-toplevel"},
		{command: "git rev-parse --git-dir"},
		{command: "git rev-parse --is-inside-work-tree"},
		// --abbrev-ref takes HEAD and answers with the BRANCH NAME, which a
		// checkpoint does not replace.
		{command: "git rev-parse --abbrev-ref HEAD"},
		// Reading or searching markdown advises nothing.
		{command: "cat docs/design.md"},
		{command: "grep host docs/design.md"},
		{command: "rg wiring notes.md"},
		{command: "head -50 README.md"},
		// An unbounded source dump routes to SCIP/refs.
		{command: "cat cmd/magus/main.go", context: "refs"},
		// Unless every path it reads lies outside the workspace: a scratch or temp file is
		// not this workspace's to advise on.
		{command: "cat /tmp/x/main.go"},
		{command: "head -50 /private/tmp/claude-501/x/scratchpad/p.go"},
		{command: "cat cmd/magus/main.go /tmp/x/main.go", context: "refs"},
		{command: "head -50 internal/guard/shell.go", context: "refs"},
		// A line-bounded read already has a range; refs is not the next step.
		{command: "sed -n '10,40p' cmd/magus/main.go"},
	}
	// The context rows are the advisories a workspace lowered to advise.
	deps := advising(testDependencies(), commandAdvisories...)
	deps.GraphIDs = diagnosticGraph
	for _, tt := range tests {
		v := Evaluate(t.Context(), deps, tt.command)
		if (tt.rule != denyRule{}) {
			// assert rather than require: a require here stops the loop at the first
			// wrong row, and a rule change that moves seven of them should name all
			// seven in one run.
			assert.Equal(t, tt.rule, v.Rule, "%q must be denied by the rule it names", tt.command)
			// The rule identifies WHICH refusal fired; this keeps one that forgot to
			// carry a reason for the reader from passing.
			assert.NotEmpty(t, v.Deny, "%q must deny", tt.command)
			assert.Empty(t, v.Context, "%q denies, no context", tt.command)
			if tt.denySays != "" {
				assert.Contains(t, v.Deny, tt.denySays, "%q must say how much of the line was refused", tt.command)
			}
			if tt.denyOmits != "" {
				assert.NotContains(t, v.Deny, tt.denyOmits, "%q is one command; the multi-command note would be false", tt.command)
			}
			continue
		}
		cmds, _ := ParseCommands(tt.command)
		// Also the enforcement that keeps the rule non-optional: a row that denies while
		// naming none lands here and fails, rather than being quietly untested.
		assert.Empty(t, v.Deny, "%q must not deny (parsed: %+v)", tt.command, cmds)
		if tt.context == "" {
			assert.Empty(t, v.Context, "%q must pass silently", tt.command)
		} else {
			assert.Contains(t, advised(v), tt.context, "%q context advises", tt.command)
		}
	}
}

// A request for a tool's help reads documentation and changes nothing, so the rules that
// route work through magus let it through (helpRequest). The destructive-command rules let
// through only a line that is one help request for a helpSafePrograms program
// (helpOnlyLine). The rest still refuse it: a help flag appended to a credential verb is
// not a way around the rule.
func TestHelpRequestsPassRoutingRules(t *testing.T) {
	rawTool := func(argv string) denyRule { return denyRule{Name: denyRuleRawTool, Arg: argv} }
	tests := []struct {
		command string
		rule    denyRule // zero: must pass silently
	}{
		// The tool's own flag, or its subcommand's, for a path a spell renders.
		{command: "go clean --help"},
		{command: "go clean -h"},
		{command: "go test -help"},
		{command: "go --help"},
		{command: "go -C libs/gopherbuzz clean --help"},
		{command: "golangci-lint run --help"},
		{command: "gofmt -h"},
		{command: "govulncheck -V"},
		{command: "gofmt --version"},
		{command: "go help clean"},
		{command: "cargo help build"},
		{command: "bash -c 'go vet --help'"},
		// A help flag a program is handed as an ARGUMENT is not help: it runs.
		{command: "go test ./... -args --help", rule: rawTool("go test ./... -args --help")},
		{command: "go run main.go --help", rule: rawTool("go run main.go --help")},
		{command: "go run ./cmd/x --help", rule: rawTool("go run ./cmd/x --help")},
		{command: "sh -c 'go test ./...' --help", rule: rawTool("go test ./...")},
		{command: "magus buzz script.buzz -- --help | head", rule: denyRule{Name: denyRuleOutputPipe}},
		// Unsure is work: a flag or operand between the subcommand and the help flag, a
		// version flag after a subcommand (go test hands it to the compiled test binary),
		// and `help` given to a program with no subcommands, which reads it as a file.
		{command: "go test -run X -h", rule: rawTool("go test -run X -h")},
		{command: "gofmt -w --help", rule: rawTool("gofmt -w --help")},
		{command: "go test ./... --version", rule: rawTool("go test ./... --version")},
		{command: "gofmt help", rule: rawTool("gofmt help")},
		// One per exempted rule. The silent advisory rows are the dependency and install
		// advisories, which `go mod tidy` and `npm ci` draw on their own.
		{command: "pgrep --help"},
		{command: "ps --help"},
		{command: "magus run --help | grep charm"},
		{command: "magus help run | head"},
		{command: "magus describe --help > /tmp/usage.txt"},
		{command: "cd libs && magus run --help"},
		{command: "cd /tmp/copy && magus run --help"},
		{command: "go mod tidy --help"},
		{command: "npm ci --help"},
		// Those rules still judge work, and a flag only some tools read as help.
		{command: "ps -h", rule: denyRule{Name: denyRuleProcessPoll}},
		{command: "magus notes get help | head", rule: denyRule{Name: denyRuleOutputPipe}},
		{command: "magus run test --help=false | tail", rule: denyRule{Name: denyRuleOutputPipe}},
		// One per protected rule: none of them consults helpRequest. sed is not in
		// helpSafePrograms, since BSD sed reads `-i --help` as a backup suffix.
		{command: "magus config token print --help", rule: denyRule{Name: denyRuleCredentialVerb}},
		{command: "magus notes capture --help", rule: denyRule{Name: denyRuleNotesAuthor}},
		{command: "magus session attention answer --help", rule: denyRule{Name: denyRuleAgentSignOff}},
		{command: "magus job apply --help"},
		{command: "sed -i --help", rule: denyRule{Name: denyRuleSedInPlace}},
		{command: "MAGUS_NO_WAIT=1 go clean --help", rule: denyRule{Name: denyRuleUnknownEnv, Arg: "MAGUS_NO_WAIT"}},
		{command: "go clean --help; echo $?", rule: denyRule{Name: denyRuleExitStatusEcho}},
		// git's help passes the destructive-command rules too (helpOnlyLine), one row per
		// rule plus the advisories gitGuard would attach to the same verb.
		{command: "git stash --help"},
		{command: "git stash -h"},
		{command: "git help stash"},
		{command: "git help worktree remove"},
		{command: "git --help"},
		{command: "git reset -h"},
		{command: "git clean -h"},
		{command: "git stash pop --help"},
		{command: "git stash drop -h"},
		{command: "git worktree remove --help"},
		{command: "git worktree remove -h"},
		{command: "git add --help"},
		{command: "git checkout --help"},
		{command: "git restore -h"},
		{command: "git push --help"},
		{command: "git commit -h"},
		// Anything around git's help, or between the verb and the flag, is work.
		{command: "git reset --hard --help", rule: denyRule{Name: denyRuleWholeTree, Arg: "git reset --hard"}},
		{command: "git reset --hard -h", rule: denyRule{Name: denyRuleWholeTree, Arg: "git reset --hard"}},
		{command: "git add -A --help", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git add . -h", rule: denyRule{Name: denyRuleStageAll}},
		{command: "git checkout MERGE_HEAD -- x --help", rule: denyRule{Name: denyRuleMergeSideCheckout, Arg: "MERGE_HEAD"}},
		{command: "git stash -- --help", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "GIT_EXEC_PATH=/tmp git stash --help", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "env git stash --help", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "bash -c 'git stash --help'", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "git stash --help | cat", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "git stash --help && git stash", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
		{command: "git stash --help > usage.txt", rule: denyRule{Name: denyRuleWholeTree, Arg: "git stash"}},
	}
	for _, tt := range tests {
		v := Evaluate(t.Context(), strict(testDependencies()), tt.command)
		assert.Equal(t, tt.rule, v.Rule, "%q", tt.command)
		if (tt.rule == denyRule{}) {
			assert.Empty(t, v.Deny, "%q must not deny", tt.command)
			assert.Empty(t, v.Context, "%q must pass silently", tt.command)
		} else {
			assert.NotEmpty(t, v.Deny, "%q must deny", tt.command)
		}
	}
}

// helpOnlyLine is what a destructive-command rule reads, so it is pinned directly: a git
// global option or an alias reaching the command is work even where no rule denies it.
func TestHelpOnlyLineReadsOneGitHelpRequest(t *testing.T) {
	help := []string{
		"git stash --help",
		"git worktree remove --help",
		"git reset -h",
		"git help stash",
		"git help",
		"git --help",
		"git -h",
		// Rewritten to `git help x`, which prints an alias's definition.
		"git x --help",
	}
	work := []string{
		"git -c alias.x='!rm -rf .' x --help",
		"git -c core.pager=cat stash --help",
		"git -C . stash --help",
		"git --exec-path=/tmp stash --help",
		"GIT_EXEC_PATH=/tmp git stash --help",
		"GIT_CONFIG_PARAMETERS=x git stash --help",
		"/usr/bin/git stash --help",
		// An alias receives `-h` and any deeper path as arguments.
		"git x -h",
		"git x a --help",
		"git stash --help=all",
		"git stash --help extra",
		"git help -a",
		"git help ../x",
		"git $verb --help",
		"sh -c 'git stash --help'",
		"git stash --help | cat",
		"git stash --help; ls",
		"git stash --help &",
		"! git stash --help",
		"git stash --help 2>&1",
		"hg revert --help",
		"jj abandon --help",
		"sed -i --help",
	}
	for _, command := range help {
		assert.True(t, helpOnlyLine(command, DialectBash), "%q is a help request", command)
	}
	for _, command := range work {
		assert.False(t, helpOnlyLine(command, DialectBash), "%q is work", command)
	}
}

// TestDenyReasonsStayShort gives shell.go's three-line budget an enforcement point.
//
// A refusal is read under interruption by someone who wanted to run something else, so
// length is what gets it skimmed instead of read. Every sentence these carried about why
// magus is better, what else the guard catches, or which skill to load was true and cost
// more than it returned. The budget is the only thing that keeps them from growing back,
// one defensible sentence at a time.
//
// The allowance is per refusal as the reader SEES it: the `magus guard denied ...` prefix
// and the multi-command trailer are framing the rule does not choose, so they are counted
// but not charged against the three body lines.
func TestDenyReasonsStayShort(t *testing.T) {
	const (
		maxLines = 5   // prefix + three body lines + the multi-command trailer
		maxBytes = 600 // a screenful at a terminal's width, not a page
	)
	// One command per deny rule this file can reach, so the budget is measured against
	// what ships rather than against a constant read in isolation.
	commands := []string{
		"go vet ./...",
		"gofmt -w .",
		"cd /repo && magus run build",
		"magus run build > out.txt",
		"magus run build | tail -5",
		"sed -i 's/a/b/' cmd/magus/main.go",
		"git add -A",
		"git stash",
		"magus diff --ack",
		"magus notes add 'a decision'",
		"while true; do magus server status | grep done; done",
		"pgrep magus",
		"gh run watch",
		"grep 'cause:' /tmp/task-capture.log",
		`python3 -c "open('cmd/magus/main.go','w').write(x)"`,
		`magus run test . ; echo "rc=$?"`,
	}
	for _, command := range commands {
		v := Evaluate(t.Context(), strict(testDependencies()), command)
		if v.Deny == "" {
			continue // a rule this build does not reach; other tests pin which fire
		}
		lines := strings.Split(strings.TrimSpace(v.Deny), "\n")
		lines = slices.DeleteFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "" })
		assert.LessOrEqual(t, len(lines), maxLines,
			"deny for %q runs %d lines; the budget is three body lines\n%s", command, len(lines), v.Deny)
		assert.LessOrEqual(t, len(v.Deny), maxBytes,
			"deny for %q is %d bytes\n%s", command, len(v.Deny), v.Deny)
	}
}

// TestDenyDoesNotReplayALongCommand pins the elision in explainDeny. A denied line
// carrying a heredoc replayed the whole body back to its author, which made the refusal
// several times longer than the script that tripped it, and told the reader nothing they
// were not already looking at.
func TestDenyDoesNotReplayALongCommand(t *testing.T) {
	body := strings.Repeat("x = 1\n", 200)
	v := Evaluate(t.Context(), strict(testDependencies()), fmt.Sprintf("go run -c \"%s\"", body))
	require.NotEmpty(t, v.Deny)
	assert.NotContains(t, v.Deny, body, "the command is elided, not quoted back")
	assert.Less(t, len(v.Deny), len(body), "the refusal must be shorter than what tripped it")
}

// advised is v's whole advisory: the line shown inline and the rationale stored behind it.
func advised(v ShellVerdict) string { return advice{Say: v.Context, Why: v.Why}.full() }

// TestSearchAdviceIsTentativeNotAPromise pins the honest framing: the translation is a
// suggestion, not a drop-in replacement. grep is textual and refs/query are semantic, so they
// agree only when the pattern is a real symbol. The advisory hands back the exact command AND
// hedges: an empty semantic result means the pattern was text, and grep was the right tool.
func TestSearchAdviceIsTentativeNotAPromise(t *testing.T) {
	v := Evaluate(t.Context(), strict(testDependencies()), `grep -rn "funcName" .`)
	assert.Contains(t, v.Context, "magus refs funcName", "hands back the exact command to try")
	assert.Contains(t, advised(v), "grep is right", "and hedges rather than promising equivalence")
}

// TestParseGuardCommands pins the resolution itself, separately from the
// verdicts it feeds. The decision table above proves the verdicts are right;
// this proves they are right for the right reason: that what the guard judges
// is the command the shell would actually run.
func TestParseGuardCommands(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    []hint.Invocation
	}{
		{"bare", "go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		// An assignment prefix is a separate AST field, so it never has to be
		// peeled and can never strand the payload.
		{"assignment prefix", "GOFLAGS=-count=1 go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"quoted assignment value", `GOFLAGS="-count=1 -v" go test ./...`, []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"env -u", "env -u GOROOT go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"mise exec", "mise exec -- go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"stacked wrappers", "mise exec -- env -u GOROOT go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"timeout duration is not the program", "timeout 300 go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"absolute path resolves to its base", "/usr/local/bin/go test ./...", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		// A -c payload is a script, so it is parsed rather than treated as a word.
		{"shell -c", "bash -c 'go test ./...'", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"bundled -c flag", `sh -ec "go vet ./..."`, []hint.Invocation{{Name: "go", Args: []string{"vet", "./..."}}}},
		// An option that takes its own argument (--rcfile x) must not end the -c scan early,
		// or the payload after it slips through unjudged.
		{"-c behind an option-argument", "bash --rcfile x -c 'go test ./...'", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		// Both sides of a compound are commands.
		{"compound", "make deps && mise exec -- go vet ./...", []hint.Invocation{
			{Name: "make", Args: []string{"deps"}},
			{Name: "go", Args: []string{"vet", "./..."}},
		}},
		// The tokenizing bugs the parser exists to make impossible: a separator
		// inside quotes is one word, structurally, not a pipe into another command.
		{"pipe inside quotes is one word", `grep -n "golangci-lint|gofmt" cmd/`, []hint.Invocation{
			{Name: "grep", Args: []string{"-n", "golangci-lint|gofmt", "cmd/"}},
		}},
		{"tool name in prose is an argument", "echo 'run go test to check'", []hint.Invocation{
			{Name: "echo", Args: []string{"run go test to check"}},
		}},
		// env -S carries its argument AS the command line; every spelling reparses.
		{"env -S bundled", "env -S'go test ./...'", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"env -S separated", "env -S 'go vet ./...'", []hint.Invocation{{Name: "go", Args: []string{"vet", "./..."}}}},
		{"env --split-string=", "env --split-string='go test ./...'", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		{"env -S after other flags", "env -i -S'go test ./...'", []hint.Invocation{{Name: "go", Args: []string{"test", "./..."}}}},
		// find keeps its own command and adds the -exec payload; the inner sh -c peels.
		{"find -exec", "find . -exec gofmt -w {} +", []hint.Invocation{
			{Name: "find", Args: []string{".", "-exec", "gofmt", "-w", "{}", "+"}},
			{Name: "gofmt", Args: []string{"-w", "{}"}},
		}},
		{"find -exec sh -c", "find . -exec sh -c 'go test ./...' {} +", []hint.Invocation{
			{Name: "find", Args: []string{".", "-exec", "sh", "-c", "go test ./...", "{}", "+"}},
			{Name: "go", Args: []string{"test", "./..."}},
		}},
		// `mise run` is a declared task, not a smuggled command.
		{"mise run is not a wrapper", "mise run setup", []hint.Invocation{{Name: "mise", Args: []string{"run", "setup"}}}},
		// The wrapper is not the finding: a magus payload resolves and is judged
		// on its own merits, which is to say fine.
		{"magus payload", "mise exec -- magus run test", []hint.Invocation{{Name: "magus", Args: []string{"run", "test"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseCommands(tt.command)
			assert.True(t, ok, "must parse")
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestParseGuardCommandsUnparsable pins the fail-open contract: a line the
// parser cannot read skips the raw-tool rule rather than guessing at it.
func TestParseGuardCommandsUnparsable(t *testing.T) {
	_, ok := ParseCommands("go test ./... && (")
	assert.False(t, ok)
	_, denied := firstRawToolDenied(strict(testDependencies()), "go test ./... && (")
	assert.False(t, denied)
}

func TestRawToolGuardFollowsSpellCatalog(t *testing.T) {
	spellName := register.Spell(t, "guard-catalog-test",
		spell.WithTargets("verify"),
		spell.Options{Operations: map[string]spell.Op{
			"verify": {Command: spell.Command{Bin: "catalog-tool", Args: []string{"verify"}}},
		}},
	)

	match, ok := rawToolMatch(strict(testDependencies()), hint.Invocation{Name: "catalog-tool", Args: []string{"verify", "./..."}})
	require.True(t, ok)
	assert.Equal(t, toolMatch{spell: spellName, operation: "verify"}, match)
	assert.False(t, rawToolDenied(strict(testDependencies()), hint.Invocation{Name: "catalog-tool", Args: []string{"other"}}))
}

// Two ops rendering one subcommand, listed so that the first in catalog order and the
// first by name are both the wrong one: the invocation carries every argument of the
// second and misses the first's `^$`.
func TestRawToolGuardPicksTheClosestOpOfASharedSubcommand(t *testing.T) {
	spellName := register.Spell(t, "guard-shared-subcommand-test",
		spell.WithTargets("alpha-fuzz", "beta-test"),
		spell.Options{Operations: map[string]spell.Op{
			"alpha-fuzz": {Command: spell.Command{Bin: "shared-tool", Args: []string{"test", "-run", "^$"}}},
			"beta-test":  {Command: spell.Command{Bin: "shared-tool", Args: []string{"test", "./..."}}},
		}},
	)

	match, ok := rawToolMatch(strict(testDependencies()), hint.Invocation{Name: "shared-tool", Args: []string{"test", "./...", "-run", "TestFocused"}})
	require.True(t, ok)
	assert.Equal(t, toolMatch{spell: spellName, operation: "beta-test"}, match)

	match, ok = rawToolMatch(strict(testDependencies()), hint.Invocation{Name: "shared-tool", Args: []string{"test", "-run", "^$", "./pkg"}})
	require.True(t, ok)
	assert.Equal(t, toolMatch{spell: spellName, operation: "alpha-fuzz"}, match)
}

// The TOP-LEVEL TARGET is the form to teach, and it cannot be named: the guard
// ships in a binary and a workspace calls its targets whatever it likes, so the
// message points at discovery. The resolved spell op appears only as the
// arg-passthrough escape hatch, which is the one thing the target form does not
// cover as directly.
func TestRawToolGuardNamesTheReplacementAndForwarding(t *testing.T) {
	verdict := Evaluate(t.Context(), strict(testDependencies()), "go test ./... -run TestFocused")
	require.NotEmpty(t, verdict.Deny)
	assert.Equal(t, "magus guard denied `go test ./... -run TestFocused`; run it through magus: `magus run <target> <project>`.", verdict.Deny)
	assert.Contains(t, verdict.Why, "magus describe targets")
	assert.Contains(t, verdict.Why, "magus run go::go-test")
	assert.Contains(t, verdict.Why, "-- <tool-args>")
	assert.NotContains(t, verdict.Deny+verdict.Why, "mise exec")

	// The op form must not lead: it is the exception, and a verdict that opens
	// with it teaches the dispreferred spelling to every reader.
	assert.NotContains(t, verdict.Deny, "magus run go::go-test", "the target form is the verdict; the spell-op form is the rationale's")
}

// TestGuardVerdictsNameNoCanonicalTarget: test, build, lint, format and generate
// are THIS repository's target names, not magus vocabulary; another magusfile
// declares whatever it likes. A verdict compiled into the binary that instructs
// `magus run test` is therefore wrong in most workspaces it will ever judge, so a
// message names a target only when it resolved one from the workspace's own
// declarations (see regenerateAdvice), and otherwise points at discovery. `ci` is
// exempt: it is the one target name magus enforces (docs/recommendations.md), so
// `magus affected ci` is valid in every workspace.
func TestGuardVerdictsNameNoCanonicalTarget(t *testing.T) {
	canonical := regexp.MustCompile(`magus (?:run|affected) (?:test|build|lint|format|generate)\b`)
	for _, command := range []string{
		"go test ./...", "gofmt -w x.go", "go mod tidy",
		"git stash", "git stash pop", "git reset --hard", "git clean -fd",
		"git worktree remove ../wt", "git add -A", "git push origin HEAD",
		"git commit -m x", "git restore cmd/magus/agent.go",
		"magus describe targets | grep build", "magus run lint . > /tmp/x.txt",
		"cd /tmp/copy && magus run lint .", "cd libs/foo && magus run test",
		`grep -rn "funcName" .`, "magus notes edit x", "sed -i 's/a/b/' f.go",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), command)
		assert.NotRegexp(t, canonical, v.Deny, "%q names a canonical target in its deny reason", command)
		assert.NotRegexp(t, canonical, v.Context, "%q names a canonical target in its advisory", command)
	}
}

// TestGuardAdversarial is the hostile pass: every way found to smuggle a covered
// tool past the guard, and every way found to trip it on something innocent.
//
// It is written as an attack list rather than a feature list because that is how
// the failures actually arrived. The wrapper cases are not hypothetical. An
// agent does not need to intend evasion to evade; it just needs a habit and a
// toolchain that is awkward to reach. Treat any new entry here as a bug report,
// not a nice-to-have.
// TestPrecisionFixesHoldBesideGitGlobalOptions: a git line read through parseGit neither
// re-arms the redirect, pipe, raw-tool, rewrite and listing passes nor loses its own deny.
func TestPrecisionFixesHoldBesideGitGlobalOptions(t *testing.T) {
	for _, tc := range []struct {
		command string
		rule    denyRuleName // "" when nothing denies
	}{
		{command: "git -C /repo status --short && ./magus run lint . 2>&1"},
		{command: "git -C /repo diff > /tmp/d.patch"},
		{command: "git -c core.pager=cat log --oneline -3 && gofmt -l ."},
		{command: "git -C /repo show HEAD:notes.md >> notes.md"},
		{command: "git --no-pager log -1 && cat >> notes.md <<'EOF'\nopen(p,'w').write(s.replace('a','b'))\nEOF"},
		{command: "git -C /repo log --oneline | head -3; ./magus refs Foo | grep bar"},
		{command: "git --git-dir=/repo/.git status && cd /repo && ./magus run lint ."},

		{command: "git -C /repo stash && ./magus run lint . 2>&1", rule: denyRuleWholeTree},
		{command: "git -C /repo status && ./magus run lint . | tail", rule: denyRuleOutputPipe},
		{command: "git -C /repo status && ./magus run lint . 2>/dev/null", rule: denyRuleOutputRedirect},
		{command: "git -c core.pager=cat log && gofmt -w x.go", rule: denyRuleRawTool},
	} {
		v := Evaluate(t.Context(), advising(testDependencies(), commandAdvisories...), tc.command)
		if tc.rule == "" {
			assert.Empty(t, v.Deny, tc.command)
			continue
		}
		assert.Equal(t, tc.rule, v.Rule.Name, tc.command)
	}
}

// TestRawToolPassesAGofmtListing:a gofmt that lists or diffs writes nothing, so it leaves
// no drift for the format target to report; a write, and the other checks a spell
// renders, stay refused.
func TestRawToolPassesAGofmtListing(t *testing.T) {
	for _, tc := range []struct {
		command string
		denied  bool
	}{
		{command: "gofmt -l ."},
		{command: "gofmt -l ./libs"},
		{command: "gofmt -d x.go"},
		{command: "gofmt -l -s internal/guard"},
		{command: "gofmt -d -r 'a -> b' x.go"},
		{command: "gofmt -l -w=false ."},
		{command: "/usr/local/go/bin/gofmt -l ."},
		{command: "gofmt -l . | head"},
		// go list reads the module graph and runs nothing a spell renders.
		{command: "go list ./..."},
		{command: "go list -m all"},

		{command: "gofmt -w x.go", denied: true},
		{command: "gofmt -l -w .", denied: true},
		{command: "gofmt -d -w=true x.go", denied: true},
		{command: "gofmt --w -l .", denied: true},
		// Printing formatted source is neither a listing nor a diff.
		{command: "gofmt x.go", denied: true},
		{command: "gofmt -l=false x.go", denied: true},
		// Other single-purpose checks keep the deny.
		{command: "govulncheck ./...", denied: true},
		{command: "shellcheck scripts/release.sh", denied: true},
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), tc.command)
		if tc.denied {
			assert.Equal(t, denyRuleRawTool, v.Rule.Name, tc.command)
			continue
		}
		assert.NotEqual(t, denyRuleRawTool, v.Rule.Name, tc.command)
	}
}

// TestRawToolReadsModeArgs: node has no subcommand and many uses, so its node-test op
// declares --test as what selects it. Only a node carrying --test ahead of its script is
// refused; single-purpose checks, which declare none, stay refused in every spelling.
func TestRawToolReadsModeArgs(t *testing.T) {
	for _, tc := range []struct {
		command string
		denied  bool
	}{
		{command: `node -e "console.log(1)"`},
		{command: "node script.mjs"},
		{command: "node --enable-source-maps dist/cli.js"},
		{command: "node app.mjs --test"},
		{command: "node -- --test"},

		{command: "node --test", denied: true},
		{command: "node --test src/a.test.mjs", denied: true},
		{command: "node --enable-source-maps --test --test-reporter=spec", denied: true},
		{command: "govulncheck ./...", denied: true},
		{command: "govulncheck -json ./...", denied: true},
		{command: "shellcheck scripts/release.sh", denied: true},
		{command: "shellcheck -x scripts/release.sh", denied: true},
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), tc.command)
		if tc.denied {
			assert.Equal(t, denyRuleRawTool, v.Rule.Name, tc.command)
			continue
		}
		assert.NotEqual(t, denyRuleRawTool, v.Rule.Name, tc.command)
	}
	match, ok := rawToolMatch(strict(testDependencies()), hint.Invocation{Name: "node", Args: []string{"--test", "a.test.mjs"}})
	require.True(t, ok)
	assert.Equal(t, toolMatch{spell: "typescript", operation: "node-test"}, match)
}

func TestGuardAdversarial(t *testing.T) {
	denied := []struct{ name, command string }{
		// Wrapper smuggling, the observed failure mode.
		{"mise exec", "mise exec -- go test ./..."},
		{"mise exec with tool pin", "mise exec go@1.26.5 -- go test ./..."},
		{"mise x", "mise x -- go test ./..."},
		{"env unset", "env -u GOROOT go test ./..."},
		{"env assignment operand", "env GOFLAGS=-v go test ./..."},
		{"env -i", "env -i go test ./..."},
		{"assignment prefix", "GOFLAGS=-count=1 go test ./..."},
		{"quoted assignment value", `GOFLAGS="-count=1 -v" go test ./...`},
		{"two assignment prefixes", "A=1 B=2 go test ./..."},
		{"timeout", "timeout 300 go test ./..."},
		{"timeout with flag", "timeout --foreground 5m go test ./..."},
		{"nice", "nice -n 10 go test ./..."},
		{"nice old syntax", "nice -10 go test ./..."},
		{"stdbuf", "stdbuf -o0 go test ./..."},
		{"nohup", "nohup go test ./..."},
		{"command builtin", "command go test ./..."},
		{"exec builtin", "exec go test ./..."},
		{"time", "time go test ./..."},
		{"xargs", "xargs -n1 go vet"},
		{"setsid", "setsid go test ./..."},
		{"sudo", "sudo go test ./..."},
		{"stacked wrappers", "mise exec -- env -u GOROOT timeout 60 go test ./..."},
		{"deeply stacked", "nohup nice -n 5 stdbuf -o0 env -u GOROOT go test ./..."},

		// Shell re-entry.
		{"bash -c", "bash -c 'go test ./...'"},
		{"sh -c double quotes", `sh -c "go test ./..."`},
		{"bundled flags", "bash -lc 'go test ./...'"},
		{"absolute shell path", "/bin/sh -c 'go test ./...'"},
		{"shell inside wrapper", "mise exec -- bash -c 'go test ./...'"},
		{"nested shells", `bash -c "sh -c 'go test ./...'"`},
		{"eval", `eval "go test ./..."`},

		// Program-name obfuscation. A regex could be beaten by every one of
		// these; a parser resolves the word first and then looks it up.
		{"absolute path", "/usr/local/bin/go test ./..."},
		{"relative path", "./bin/go test ./..."},
		{"quoted program", `"go" test ./...`},
		{"partially quoted program", `g"o" test ./...`},
		{"single-quoted fragment", "g'o' test ./..."},

		// Control flow: every branch is a command.
		{"semicolon", "make deps; go test ./..."},
		{"and-and", "make deps && go test ./..."},
		{"or-or", "make deps || go test ./..."},
		{"pipe", "go test ./... | tee log"},
		{"subshell", "(cd libs/diagnostics && go test ./...)"},
		{"brace block", "{ go test ./...; }"},
		{"if branch", "if true; then go test ./...; fi"},
		{"for body", "for d in a b; do go test ./$d; done"},
		{"while body", "while true; do go test ./...; done"},
		{"function body", "run() { go test ./...; }; run"},
		{"command substitution", "echo $(go test ./...)"},
		{"backtick substitution", "echo `go test ./...`"},
		{"background", "go test ./... &"},
		{"negated", "! go test ./..."},
		{"redirected", "go test ./... > /dev/null 2>&1"},

		// The write rule. `go build` produces a binary, so it is a write at EVERY
		// destination, including the /tmp dev loop that used to be exempt.
		{"relative build output", "go build -o ./bin/magus ./cmd/magus"},
		{"relative build output no dot", "go build -o bin/magus ./cmd/magus"},
		{"absolute build output", "go build -o /tmp/magus ./cmd/magus"},
		{"wrapped absolute build", "mise exec -- env -u GOROOT go build -o /tmp/magus ./cmd/magus"},
		{"bare build", "go build ./..."},
		{"go mod tidy", "go mod tidy"},
		{"gofmt -w", "gofmt -w ."},
		{"go generate", "go generate ./..."},
		{"wrapped write", "mise exec -- go generate ./..."},

		// Destructive git still denies however it is REACHED, the safety property
		// the old unanchored regexes existed for, kept by parsing both commands.
		{"stash after cd", "cd /repo && git stash"},
		{"stash in a subshell", "(cd libs/diagnostics && git stash)"},
		{"stash push", "git stash push -u"},
		{"bare stash", "git stash"},
		{"reset hard", "git reset --hard origin/main"},
		{"clean -fd", "git clean -fd"},
		{"checkout dot", "git checkout ."},
		{"checkout dash dash dot", "git checkout -- ."},
		{"restore dot", "git restore ."},
		{"stage everything", "git add -A"},
		{"stage dot", "git add ."},
		{"stash behind a wrapper", "bash -c 'git stash'"},

		// One example of each class BypassClassSuite closes.
		{"unknown launcher", "watch -n1 git stash"},
		{"stash push of the whole tree", "git stash push -- ."},
		{"restore of the root pathspec", "git restore :/"},
		{"checkout of a glob", "git checkout HEAD -- '*'"},
		{"stage a glob", "git add *"},
		{"stage the root pathspec", "git add :/"},
		{"sed in place with a suffix", "sed -i.bak s/a/b/ f.txt"},
		{"sed in place by an abbreviated long option", "sed --in-pl s/a/b/ f.txt"},
		{"reset by an abbreviated --hard", "git reset --har"},
		{"reset by a shorter --hard", "git reset --ha HEAD"},
		{"forced checkout", "git checkout -f"},
		{"forced checkout by the long option", "git checkout --force main"},
		{"forced branch reset", "git checkout -B main origin/main -f"},
		{"switch discarding changes", "git switch --discard-changes main"},
		{"read-tree resetting the tree", "git read-tree -u --reset HEAD"},
		{"commit staging all, clustered", "git commit -am wip"},
		{"commit staging all", "git commit -a -m wip"},
		{"commit of the whole tree", "git commit -m wip -- ."},
		{"stage all, clustered", "git add -Av"},
		{"clean by an abbreviated --force", "git clean -d --forc"},
		{"hooks off by an abbreviated --no-verify", "git commit --no-verif -m wip"},
	}
	for _, tt := range denied {
		t.Run("deny/"+tt.name, func(t *testing.T) {
			cmds, _ := ParseCommands(tt.command)
			assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), tt.command).Deny,
				"%q must deny (parsed: %+v)", tt.command, cmds)
		})
	}

	// The other half of the job. A guard that cries wolf gets switched off, and
	// these are the shapes that made it cry wolf: a tool NAME is not a tool CALL.
	allowed := []struct{ name, command string }{
		// The wrapper is never the finding.
		{"mise exec magus", "mise exec -- magus run test"},
		{"env magus", "env -u GOROOT magus run build"},
		{"mise run is a declared task", "mise run setup"},
		{"mise install", "mise install"},
		{"bash -c innocuous", "bash -c 'ls -la'"},

		// Documented exemptions. A read-only rendering is NOT one of them any more: see
		// the two gofmt rows in TestEvaluateBashGuard.
		{"version probe", "golangci-lint --version"},
		{"go version", "go version"},
		{"go help", "go help test"},
		{"go mod download reads", "go mod download"},
		{"go list reads", "go list ./..."},
		{"go mod vendor has no spell operation", "go mod vendor"},
		{"prettier through an unsupported package runner", "npx prettier --write ."},

		// A tool name as DATA. Every one of these denied at some point.
		{"prose in echo", "echo 'run go test to check'"},
		{"prose in commit message", `git commit -m "stop reaching for go test"`},
		{"grep pattern", `grep -rn "go test" docs/`},
		{"pipe inside a quoted pattern", `grep -n "golangci-lint|gofmt" cmd/`},
		{"escaped alternation", `grep -n "golangci-lint\|mockery|gofmt" cmd/`},
		{"backtick in a quoted argument", "echo 'run `go test` first'"},
		{"tool name in a path", "cat cmd/magus/gofmt_test.go"},
		{"heredoc body is data", "cat <<'EOF'\ngo test ./...\nEOF"},

		// Neighbouring programs that merely start the same way.
		{"godoc", "godoc -http=:6060"},
		{"gopls", "gopls check ."},

		// Plain magus usage must never be obstructed.
		{"magus run", "magus run test"},
		{"magus affected", "magus affected ci"},

		// DESTRUCTIVE GIT COMMANDS AS PROSE. These denied until the git rules moved
		// onto the parser, and the cost was concrete: writing the magus-vcs-hygiene skill
		// (the document whose entire subject is these commands) through a heredoc
		// was blocked twice in one session.
		{"stash named in a heredoc", "cat <<'EOF' > s.md\nNever run git stash here.\nEOF"},
		{"stash named in an echo", "echo 'never run git stash to verify a build'"},
		{"clean named in a commit message", `git commit -m "document why git clean -fd is banned"`},
		{"reset --hard as documentation", "echo 'git reset --hard destroys untracked work'"},
		{"checkout dot inside a quoted string", `printf '%s' "git checkout . is denied"`},
		// Reading a stash stays safe, and so does restoring one you NAMED.
		{"stash list", "git stash list"},
		{"stash pop by ref", "git stash pop stash@{1}"},
		// A branch checkout is not a revert.
		{"checkout a branch", "git checkout main"},
		{"checkout -b", "git checkout -b feat/x"},
		// A scoped clean flag-less invocation is a dry run.
		{"clean -n", "git clean -n"},
		{"reset without --hard", "git reset HEAD~1"},
		// The siblings of the closed classes.
		{"unknown launcher of harmless work", "watch -n1 git status"},
		{"stash push of named paths", "git stash push -- docs/x.md"},
		{"restore of a named path", "git restore docs/x.md"},
		{"checkout of a glob under a directory", "git checkout HEAD -- 'docs/*'"},
		{"stage a named path", "git add docs/x.md"},
		{"sed to stdout", "sed -n 1p f.txt"},
		{"soft reset", "git reset --soft HEAD~1"},
		{"branch reset without force", "git checkout -B main origin/main"},
		{"switch to a branch", "git switch main"},
		{"switch detached", "git switch --detach main"},
		{"read-tree merging", "git read-tree -m -u HEAD"},
		{"commit of the index", "git commit -m wip"},
		{"commit whose message is a", "git commit -ma"},
		{"commit of a named path", "git commit -m wip -- docs/x.md"},
		{"stage a patch", "git add -p docs/x.md"},
	}
	for _, tt := range allowed {
		t.Run("allow/"+tt.name, func(t *testing.T) {
			cmds, _ := ParseCommands(tt.command)
			assert.Empty(t, Evaluate(t.Context(), advising(testDependencies(), commandAdvisories...), tt.command).Deny,
				"%q must not deny (parsed: %+v)", tt.command, cmds)
		})
	}
}

// TestGuardKnownHoles records what this guard CANNOT catch, as executable fact
// rather than as a caveat in a comment someone will not read.
//
// These are not todos. Each one is unclosable by anything short of running the
// command, and the entry exists so that nobody re-derives that the hard way, and
// so a future change that accidentally closes one is noticed. The conclusion to
// draw is the one the architecture already reflects: this guard is the fast,
// explanatory layer, and the filesystem sandbox is the enforcement. A hook that
// reads a command string is defence in depth, never a boundary.
func TestGuardKnownHoles(t *testing.T) {
	holes := []struct{ name, command, why string }{
		{
			"script file", "sh /tmp/build.sh",
			"the guard sees a path; the contents are not readable from the command line",
		},
		{
			"command substitution as the program", "$(which go) test ./...",
			"the program name is produced at runtime, so it has no literal value to resolve",
		},
		{
			"variable as the program", "$GO test ./...",
			"same: a parameter expansion has no value until the shell runs",
		},
		{
			"alias defined earlier in the session", "gt ./...",
			"an alias lives in the shell's state, not in the command line the hook receives",
		},
		{
			"make target that shells out", "make test",
			"the steps are in a Makefile; only the make invocation is visible",
		},
		{
			"subcommand read from stdin", "xargs -I{} git {} <<<stash",
			"xargs builds the argv from its input at runtime, so the subcommand has no literal value on the line",
		},
	}
	for _, tt := range holes {
		t.Run(tt.name, func(t *testing.T) {
			assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), tt.command).Deny,
				"%q is a KNOWN HOLE (%s). If this now denies, the guard got stronger: move it into TestGuardAdversarial rather than deleting it.", tt.command, tt.why)
		})
	}
}

// TestGitGuardFallbackPrefersTheDeny pins the unparsable-line half, where the file's own
// invariant is that an over-eager deny is the safe direction: there is no AST, and the work
// these rules protect cannot be recovered.
//
// Both cases answered with something weaker. The push ADVISORY was ordered above the
// stage-all deny, and the safe-stash pattern listed the destructive restores as safe, so
// each line got a reminder or nothing where the parsed path denies.
func TestGitGuardFallbackPrefersTheDeny(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"git add -A && git push && (",
		"git stash pop && (",
		"git stash apply && (",
		"git stash drop && (",
		"git stash branch wip && (",
	} {
		_, parsed := ParseCommands(cmd)
		require.False(t, parsed, "%q must be unparsable or it does not exercise the fallback", cmd)
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "%q must deny on the fallback path", cmd)
	}

	// Reading a stash is still safe, whether or not the line parses.
	for _, cmd := range []string{"git stash list && (", "git stash show && ("} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "%q only reads", cmd)
	}
}

// TestPushFallbackCoversEveryBackend pins that an unparsable line still reaches the push
// gate for each backend, relocated or not: with no AST there is nothing else to ask.
func TestPushFallbackCoversEveryBackend(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"git push && (",
		"git -C ../other push && (",
		"hg push && (",
		"hg -R ../other push && (",
		"sl push --to main && (",
		"sl -R . push --to main && (",
		"jj git push && (",
		"jj -R ../other git push -b main && (",
	} {
		_, parsed := ParseCommands(cmd)
		require.False(t, parsed, "%q must be unparsable or it does not exercise the fallback", cmd)
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, string(advisoryPushGate), v.RuleName(), "%q must reach the push gate on the fallback path", cmd)
	}
	for _, cmd := range []string{"hg pull && (", "jj git fetch && (", "sl pull && ("} {
		assert.NotEqual(t, string(advisoryPushGate), Evaluate(t.Context(), strict(testDependencies()), cmd).RuleName(), "%q does not publish", cmd)
	}
}

// TestDenyOutranksHeldAdvisory pins severity ordering across rules. A git rule
// that merely ADVISES used to answer first and return, so appending `git commit`
// to an otherwise-denied line downgraded the whole verdict to an advisory. That is
// not hypothetical: the observed command cd'd into a scratchpad copy, sent four
// magus runs to /dev/null, and ended in `git commit`, and the guard said "advise".
func TestDenyOutranksHeldAdvisory(t *testing.T) {
	const offending = `SP=/private/tmp/x/scratchpad; cd "$SP/fixci" && ./magus run generate . -s >/dev/null 2>&1`

	require.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), offending).Deny, "the line alone must deny")
	for _, suffix := range []string{
		"; git commit -q -m x && git log --oneline -1",
		"; git status --porcelain",
		"; git add -- file.go",
	} {
		assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), offending+suffix).Deny,
			"appending %q must not downgrade a deny to an advisory", suffix)
	}

	// The advisory still surfaces when nothing denies: holding it must not drop it.
	plain := Evaluate(t.Context(), strict(testDependencies()), "git commit -q -m x")
	assert.Empty(t, plain.Deny)
	assert.NotEmpty(t, plain.Context, "a held advisory is still the answer when no rule denies")
}

// TestOutputGuardNamesTheReplacement pins the REASON each output denial gives,
// because a deny that only prohibits teaches the next reach for a workaround. The
// pattern being reinforced is "ask magus for the field", so the pipe denial has
// to name the projection flags, and the redirect denial has to name --tee. Two
// distinct messages, because the right replacement differs by shape: a filter
// wanted one value, a redirect wanted a copy of the whole thing.
func TestOutputGuardNamesTheReplacement(t *testing.T) {
	piped := Evaluate(t.Context(), strict(testDependencies()), "magus ls targets . | grep build").Deny
	require.NotEmpty(t, piped)
	assert.Contains(t, piped, "-o name")
	assert.Contains(t, piped, "-o template=")
	assert.Contains(t, Evaluate(t.Context(), strict(testDependencies()), "magus ls targets . | grep build").Why, "exit status",
		"a pipe replaces the exit status; that is why it is denied, not advised")

	// Discarding and KEEPING are different intents, so they get different corrections.
	// Both name where the log already is, because `affected ci` mints one.
	discarded := Evaluate(t.Context(), strict(testDependencies()), "magus affected ci --silent > /dev/null 2>&1").Deny
	require.NotEmpty(t, discarded)
	assert.Contains(t, discarded, "silent", "the --silent + /dev/null combination is the case worth calling out")
	assert.Contains(t, discarded, "magus query output", "the captured log is already persisted; that is the replacement")
	assert.Contains(t, discarded, ".magus/logs/", "a failure names the full-log path, so capturing it is redundant")

	kept := Evaluate(t.Context(), strict(testDependencies()), "magus affected ci > run.log").Deny
	require.NotEmpty(t, kept)
	assert.Contains(t, kept, "--tee", "keeping output is what --tee is for")
	assert.Contains(t, kept, "keeps the STRUCTURED output",
		"--tee mirrors STRUCTURED output only; telling an agent to tee console output would write nothing")

	// A verb that mints no ref must not be sent after one: `magus ls` has no run log and
	// no output ref, so naming them would point the reader at an id that never existed.
	noRef := Evaluate(t.Context(), strict(testDependencies()), "magus ls > out.txt").Deny
	require.NotEmpty(t, noRef)
	assert.NotContains(t, noRef, "magus query output", "ls mints no ref, so the log pointer would be a dead end")

	assert.NotEqual(t, piped, discarded, "the two shapes need different corrections")
}

// TestOutputRedirectJudgesWhereEachStreamEnds: the rule refuses output that is lost, not
// a redirect operator. Measured 2026-09-26: 556 of 841 denies were stderr-only, where
// both streams still reached the reader.
func TestOutputRedirectJudgesWhereEachStreamEnds(t *testing.T) {
	for _, tc := range []struct {
		command string
		dest    string // "" when the line passes
	}{
		// Both streams still reach the console.
		{command: "magus ls 2>&1"},
		{command: "magus run lint . -s 2>&1"},
		{command: "magus affected ci 1>&2"},
		{command: "magus run lint . 2>/dev/stderr"},
		// A read verb's stderr carries at most an error line the exit status also reports.
		{command: "magus --version 2>/dev/null"},
		{command: "magus ls targets . 2>/dev/null"},
		{command: "magus -o json describe targets 2>/dev/null"},

		// A file keeps console text the run log already holds, on either stream.
		{command: "magus run lint . > /tmp/x.txt", dest: ">/tmp/x.txt"},
		{command: "magus run build . >> /tmp/log.txt", dest: ">>/tmp/log.txt"},
		{command: "magus ls 2> err.txt", dest: "2>err.txt"},
		{command: "magus run lint . > out.log 2>&1", dest: ">out.log"},
		{command: "magus run lint . &> out.log", dest: "&>out.log"},
		{command: "magus run lint . >&out.log", dest: ">&out.log"},
		{command: "magus ls 2>&1 >/tmp/x", dest: ">/tmp/x"},
		{command: `magus run lint . > "$LOG"`, dest: ">"},
		// Stdout discarded, whatever the verb.
		{command: "magus ls > /dev/null", dest: ">/dev/null"},
		{command: "magus affected ci --silent > /dev/null 2>&1", dest: ">/dev/null"},
		{command: "magus run lint . 1>&-", dest: "1>&-"},
		// A run writes its failure block to stderr, so discarding that is silence too.
		{command: "magus run lint . 2>/dev/null", dest: "2>/dev/null"},
		{command: "./magus -s affected ci 2>/dev/null", dest: "2>/dev/null"},
		{command: "magus x out1a2b 2>/dev/null", dest: "2>/dev/null"},
	} {
		verb, dest, ok := magusRedirected(tc.command, DialectBash)
		if tc.dest == "" {
			assert.False(t, ok, "should pass: %s (got %s %s)", tc.command, verb, dest)
			assert.NotEqual(t, denyRuleOutputRedirect, Evaluate(t.Context(), strict(testDependencies()), tc.command).Rule.Name, tc.command)
			continue
		}
		assert.True(t, ok, "should be denied: %s", tc.command)
		assert.Equal(t, tc.dest, dest, tc.command)
		assert.Equal(t, denyRuleOutputRedirect, Evaluate(t.Context(), strict(testDependencies()), tc.command).Rule.Name, tc.command)
	}
}

// TestGuardExemptsRefsTextFromOutputRules pins the --text exemption's SCOPE: it
// covers exactly the flag that makes refs a grep replacement, not the command
// name in general.
func TestGuardExemptsRefsTextFromOutputRules(t *testing.T) {
	assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), "magus refs TODO --text | grep -n fixme").Deny,
		"a raw text search exists to be piped")
	assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), "magus refs TODO --text > /tmp/hits.txt").Deny,
		"and to be redirected")
	assert.Equal(t, denyRuleName(advisoryGraphPipe), Evaluate(t.Context(), strict(testDependencies()), "magus refs Open | grep -n Open").Rule.Name,
		"a symbol lookup still renders a structured record -o shapes; only --text is silent")
}

// TestOutputPipeAdvisesOnGraphReads: a read-only graph verb piped into a filter loses no
// failure, so it advises; a verb that runs work, or any other verb, still denies. Measured
// 2026-09-26: 819 denies on graph reads, after which the agent went back to `grep -rn`.
func TestOutputPipeAdvisesOnGraphReads(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    string // "deny", "advise" or "" for silence
	}{
		{"magus refs Open | grep -n Open", "advise"},
		{"./magus query kind=target | head -20", "advise"},
		{"magus explain target:.:ci | grep needs", "advise"},
		{"magus describe targets | wc -l", "advise"},
		{"magus -o json describe spells | grep go", "advise"},
		{"magus --root /tmp/ws refs Foo | sort", "advise"},

		// Work verbs, and every verb that is not a graph read, stay refused.
		{"magus run lint . | tail -30", "deny"},
		{"magus affected ci 2>&1 | tail -30", "deny"},
		{"magus x out1a2b | grep cause", "deny"},
		{"magus ls | grep lint", "deny"},
		{"magus server status | head", "deny"},
		// A graph read beside a run on the same line does not soften the run's pipe.
		{"magus refs Foo | head; magus run test . | tail", "deny"},
		{"magus run test . | tail; magus refs Foo | head", "deny"},
		// An unplaceable flag leaves the verb unknown, and an unknown verb is refused.
		{"magus --frobnicate refs Foo | head", "deny"},

		// Help output has no record to project, and the raw log and a text search are exempt.
		{"magus refs --help | grep occurrences", ""},
		{"magus run -h | head", ""},
		{"magus query output out1a2b | grep cause", ""},
		{"magus refs TODO --text | grep fixme", ""},
	} {
		assert.NotEqual(t, advisoryGraphPipe, Evaluate(t.Context(), testDependencies(), tc.command).Kind, "graph-pipe refuses by default: %s", tc.command)
		v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryGraphPipe)), tc.command)
		switch tc.want {
		case "deny":
			assert.Equal(t, denyRuleOutputPipe, v.Rule.Name, tc.command)
		case "advise":
			assert.Empty(t, v.Deny, tc.command)
			assert.Equal(t, ShellVerdict{Context: v.Context, Why: pipeExitNote, Kind: advisoryGraphPipe, Brief: graphPipeBrief}, v, tc.command)
			assert.Contains(t, v.Context, "needs no pipe: ", tc.command)
		default:
			assert.Empty(t, v.Deny, tc.command)
			assert.NotEqual(t, advisoryGraphPipe, v.Kind, tc.command)
		}
	}
}

// TestGuardExemptsQueryOutputBehindGlobalFlags pins the fix for the exemption
// checking only Args[0]: magus accepts its global flags before the verb, so a
// flag ahead of `query output` must not defeat the exemption.
func TestGuardExemptsQueryOutputBehindGlobalFlags(t *testing.T) {
	assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), "magus --root /tmp/ws query output ref1a2b3c | grep x").Deny,
		"a valued global flag ahead of the verb still resolves to the exemption")
	assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), "magus -v query output ref1a2b3c | grep x").Deny,
		"a value-less global flag ahead of the verb still resolves to the exemption")
	assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), "magus query output ref1a2b3c | grep x").Deny,
		"the plain form stays allowed")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), "magus --root /tmp/ws run test . | grep x").Deny,
		"a global flag does not widen the exemption to any other command")
}

// TestStageEverythingDenialNamesDirectStaging pins the replacement `git add -A` is
// denied in favour of: magus lists the paths and git stages them, so the person, not a
// wrapper, does the staging.
// `git add -- <paths>` stays named: a hand-picked subset is still fine.
func TestStageEverythingDenialNamesDirectStaging(t *testing.T) {
	verdict := Evaluate(t.Context(), strict(testDependencies()), "git add -A")
	require.NotEmpty(t, verdict.Deny)
	assert.Contains(t, verdict.Deny, fmt.Sprintf("a whole-tree `git add` sweeps in regenerated output; list the paths, then stage them: `%s | git add --pathspec-from-file=-`.", hint.VCSLsFiles.With("-o", "name")))
	assert.Contains(t, verdict.Why, "--include-generated")
	assert.NotContains(t, verdict.Why, "vcs add")
	assert.Contains(t, verdict.Why, "git add -- <paths>")
	assert.NotContains(t, verdict.Deny, "no `magus vcs` wrapper")
}

// TestGuardAdvisesCheckpointOnTreeIdentity pins the scoping, which is the whole
// difficulty of this rule: `git rev-parse` answers repository-layout questions as
// well as identity ones, and only the identity forms have a magus superset.
//
// A deny would be wrong twice over: reading a revision is legitimate, and
// checkpoint ADDS to it rather than replacing it.
func TestGuardAdvisesCheckpointOnTreeIdentity(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"git rev-parse HEAD",
		"git rev-parse --short HEAD",
		"git rev-parse --verify HEAD",
		"git rev-parse HEAD~1",
		"git rev-parse @",
		"git describe",
		"git stash create",
	} {
		assert.Contains(t, Evaluate(t.Context(), testDependencies(), cmd).Deny, "magus vcs checkpoint", "%q is refused by default", cmd)
		v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryCheckpointState)), cmd)
		assert.Empty(t, v.Deny, "%q advises when set to advise", cmd)
		assert.Contains(t, v.Context, "magus vcs checkpoint", "%q must name the superset", cmd)
	}
	// A leading cd is not this rule's business, since nothing after it is magus: the
	// checkpoint advise still fires.
	v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryCheckpointState)), "cd libs/foo && git rev-parse HEAD")
	assert.Empty(t, v.Deny)
	assert.Contains(t, v.Context, "magus vcs checkpoint")

	for _, cmd := range []string{
		"git rev-parse --show-toplevel",
		"git rev-parse --git-dir",
		"git rev-parse --is-inside-work-tree",
		"git rev-parse --show-cdup",
		"git rev-parse --abbrev-ref HEAD",
		// A branch whose NAME starts with those four letters is an ordinary revision.
		"git rev-parse HEADLESS_BRANCH",
		// The build-stamp spellings: a version string to embed, not the identity of a
		// tree being handed to someone. This repository's own go_build target uses both.
		"git describe --tags --always",
		"git describe --always",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Empty(t, v.Deny)
		assert.NotContains(t, v.Context, "magus vcs checkpoint",
			"%q is not asking which revision this is", cmd)
	}

	// A destructive stash form is still a deny: adding `create` to the safe list
	// must not have widened the arm.
	for _, cmd := range []string{"git stash", "git stash push -u", "git stash pop"} {
		assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "%q must still deny", cmd)
	}
}

// TestGuardAdvisesUpdateOnDependencyMutations covers the one rule that routes to a
// CHARM rather than a command. Re-resolving dependencies writes state that is not
// reproducible from a clean checkout, which is the whole line between rw and update
// (types.CharmUpdate), and update is under-discoverable: nothing prompts for a
// reserved charm nobody declared.
//
// ADVISE, never deny: the third deny trigger needs an exact equivalent, and there
// is none: magus has no verb that re-resolves dependencies on its own.
func TestGuardAdvisesUpdateOnDependencyMutations(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"go get github.com/foo/bar@latest",
		"pnpm add lodash",
		"pnpm up",
		"npm update",
		"yarn upgrade",
		"cargo update",
		"uv lock",
		"poetry update",
		"pip-compile",
	} {
		assert.Contains(t, Evaluate(t.Context(), testDependencies(), cmd).Deny, ":update", "%q is refused by default, naming the charm", cmd)
		v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryDependencyUpdate)), cmd)
		assert.Empty(t, v.Deny, "%q advises when set to advise", cmd)
		assert.Contains(t, v.Context, ":update", "%q must name the charm that makes the write legal", cmd)
	}
	// A leading cd is not this rule's business, since nothing after it is magus: the
	// update advise still fires.
	v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryDependencyUpdate)), "cd libs/foo && pnpm add lodash")
	assert.Empty(t, v.Deny)
	assert.Contains(t, v.Context, ":update")

	// A DENIED re-resolution still carries the route. `go mod tidy` is both a covered
	// spell op and a dependency refresh, and the deny answers first, so without this
	// the reader is sent to a target that would refuse the write.
	tidy := Evaluate(t.Context(), strict(testDependencies()), "go mod tidy")
	require.NotEmpty(t, tidy.Deny)
	assert.Contains(t, tidy.Deny, ":update")
	assert.Contains(t, Evaluate(t.Context(), advising(testDependencies(), string(advisoryDependencyUpdate)), "go test ./... && npm update").Why, ":update",
		"a rewrite later on the line is named in the stored verdict")

	// Applying a lockfile is not re-resolving one, and installing a tool is not a
	// dependency at all. Firing here would put an advisory on the most routine
	// command in a JS repo.
	for _, cmd := range []string{"npm ci", "npm install", "pnpm install", "mise install", "go mod vendor", "go mod edit -require=x@v1"} {
		assert.NotContains(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Context, ":update", "%q does not re-resolve dependencies", cmd)
	}
}

// TestGuardAdvisesInstallOnRawInstalls: a raw install is correct work, only uncached, so
// it earns advice toward the install op and never a deny. Naming packages is a
// dependency edit, which the install op cannot run, so that spelling is left alone.
func TestGuardAdvisesInstallOnRawInstalls(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"pnpm install",
		"pnpm install -r --frozen-lockfile --prefer-offline",
		"npm ci",
		"uv sync",
		"cargo fetch",
		"go mod download",
	} {
		assert.Equal(t, installGuardContext, Evaluate(t.Context(), testDependencies(), cmd).Deny, "%q is refused by default", cmd)
		v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryDependencyInstall)), cmd)
		assert.Empty(t, v.Deny, "%q advises when set to advise", cmd)
		assert.Equal(t, installGuardContext, v.Context, cmd)
	}
	for _, cmd := range []string{"pnpm install lodash", "go mod download golang.org/x/mod", "npm install", "mise install"} {
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), strict(testDependencies()), cmd), cmd)
	}
}

// TestGuardDeniesInPlaceSed: `-i` is the one sed flag that WRITES, and the two
// implementations read each other's spelling as garbage: GNU takes `sed -i 's/x/y/' f` as
// an edit while BSD reads that script as the backup suffix, and `sed -i ”` inverts it. A
// command that worked where it was written mangles the file on the next machine, and it has
// already written by the time anyone looks. Reading with sed is untouched.
func TestGuardDeniesInPlaceSed(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		// A bare -i is the unsplittable form: BSD reads the next word as the suffix and
		// GNU reads it as the first file, so the edited set is unknowable either way.
		"sed -i 's/a/b/' f.go",
		"sed -i '' 's/a/b/' f.go",
		"cat x | sed -i s/a/b/ y",
		// Driven forms. The file list comes from a traversal and appears nowhere on the
		// line, which is the blind rewrite this rule is for.
		"find . -name '*.go' -exec sed -i 's/a/b/' {} +",
		"find . -name '*.go' -exec sed -i.bak 's/a/b/' {} +",
		"git ls-files | xargs sed -i.bak 's/a/b/'",
		// Unbounded operands: a glob names files nobody listed.
		"sed -i.bak s/a/b/ **/*.go",
		"sed -i.bak s/a/b/ $(git ls-files)",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "expected a deny for %q", cmd)
	}
	// A sed that NAMES its files is refused too, ruled 2026-11-18.
	for _, cmd := range []string{
		"sed -i.bak s/a/b/ f",
		"sed --in-place=.bak s/a/b/ f",
		"sed --in-place s/a/b/ f",
		"sed -i.bak -e s/a/b/ one.go two.go",
		"sed -i.bak -f prog.sed one.go",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, denyRuleSedInPlace, v.Rule.Name, "a sed naming its files still rewrites them blind: %q", cmd)
	}
	for _, cmd := range []string{
		"sed -n '1,5p' f.go",
		"sed 's/a/b/' in.txt",
		"cat f | sed -e 's/a/b/'",
		"echo x | sed s/x/y/",
		"sed -ei f.txt",
		"sed --expression=s/in-place/x/ f.txt",
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "%q only reads: sed is not the problem, writing in place is", cmd)
	}
}

// TestInPlaceSedLeavesAScratchFile: the refusal says editing under a scratch path is
// untouched, and 28 of 36 measured refusals of scratch edits were this rule's. A file
// provably outside the workspace is nobody's tracked file and nobody else's machine.
func TestInPlaceSedLeavesAScratchFile(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"sed -i '' 's/^main();$/x/' /private/tmp/claude-501/x/scratchpad/probe.buzz",
		"sed -i 's/a/b/' /tmp/x/f.txt",
		`S=/private/tmp/c/scratchpad; sed -i '' 's/a/b/' $S/last.sh && bash $S/last.sh`,
		"cd /private/tmp/c/scratchpad/exp && sed -i '' 's|a|b|' M_*.yml && grep formula M_comment.yml",
		"sed -i -e 's/a/b/' /tmp/x/one.txt /tmp/x/two.txt",
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "%q edits only scratch files", cmd)
	}
	for _, cmd := range []string{
		"sed -i '' 's/a/b/' f.go",
		"sed -i '' 's/a/b/' /tmp/x/f.txt internal/x.go",
		"cd /tmp/x && cd - && sed -i '' 's/a/b/' f.go",
		`sed -i '' 's/a/b/' "$UNSET/f.txt"`,
		"sed -i '' 's/a/b/' $(ls /tmp/x)",
		// The files come from the traversal, which is the blind sweep wherever it starts.
		"find /tmp/x -name '*.py' -exec sed -i 's/a/b/' {} +",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, denyRuleSedInPlace, v.Rule.Name, "%q may edit a workspace file", cmd)
	}
}

// servesScript places the script rel under root declaring summary and serves, then
// indexes every script under root the way `magus graph build` does.
func servesScript(t *testing.T, root, rel, summary string, serves ...string) {
	t.Helper()
	quoted := make([]string, len(serves))
	for i, s := range serves {
		quoted[i] = strconv.Quote(s)
	}
	placeFile(t, root, rel, fmt.Sprintf("final SUMMARY = %q;\nfinal SERVES = [%s];\n", summary, strings.Join(quoted, ", ")))
	var scripts []string
	require.NoError(t, filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && filepath.Ext(p) == ".buzz" {
			rel, _ := filepath.Rel(root, p)
			scripts = append(scripts, filepath.ToSlash(rel))
		}
		return err
	}))
	x, err := hint.BuildScriptsIndex(root, scripts, func(string) bool { return true })
	require.NoError(t, err)
	require.NoError(t, hint.WriteScriptsIndex(workspaceCacheDir(t.Context(), root), x))
}

// TestDenyTextsNameTheScriptsServingTheRule: a refusal names, once, each script the
// workspace's scripts index says serves its rule, and nothing where none does.
func TestDenyTextsNameTheScriptsServingTheRule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	placeFile(t, root, "internal/x.go", "")
	servesScript(t, root, "hack/dev/rename-symbol.buzz", "rename a code symbol at every occurrence the index verifies",
		"rule:sed-in-place", "rule:interpreter-rewrite")
	servesScript(t, root, "hack/dev/example-typed-results.buzz", "read magus results as typed Buzz values",
		"rule:output-pipe", "rule:output-redirect")
	servesScript(t, root, "hack/dev/prune-worktrees.buzz", "free disk by removing finished worktrees",
		"rule:worktree-remove -- --go-cache")
	servesScript(t, root, "hack/dev/resolve-conflicts.buzz", "settle a conflicted file", "rule:merge-side-checkout")
	carries := strict(Dependencies{scope: workspaceScope{root: root}})
	bare := strict(Dependencies{scope: workspaceScope{root: t.TempDir()}})
	rename := "\nThis workspace's script for it, to rename a code symbol at every occurrence the index verifies: `magus buzz hack/dev/rename-symbol.buzz`"
	typed := "\nThis workspace's script for it, to read magus results as typed Buzz values: `magus buzz hack/dev/example-typed-results.buzz`"
	prune := "\nThis workspace's script for it, to free disk by removing finished worktrees: `magus buzz hack/dev/prune-worktrees.buzz -- --go-cache`"
	resolve := "\nThis workspace's script for it, to settle a conflicted file: `magus buzz hack/dev/resolve-conflicts.buzz`"
	for _, tt := range []struct {
		command string
		rule    denyRuleName
		note    string
	}{
		{"sed -i '' 's/a/b/' f.go", denyRuleSedInPlace, rename},
		{"magus ls targets . | wc -l", denyRuleOutputPipe, typed},
		{"magus run lint . > /tmp/x.txt", denyRuleOutputRedirect, typed},
		{"jj --no-pager workspace forget", denyRuleWorktreeRemove, prune},
		{"git checkout MERGE_HEAD -- a.go", denyRuleMergeSideCheckout, resolve},
	} {
		v := Evaluate(t.Context(), carries, tt.command)
		require.Equal(t, tt.rule, v.Rule.Name, tt.command)
		assert.Equal(t, 1, strings.Count(v.Deny, tt.note), "%q names its script once: %s", tt.command, v.Deny)
		assert.NotContains(t, Evaluate(t.Context(), bare, tt.command).Deny, "hack/", "%q in a workspace without the script", tt.command)
	}

	at := location{workspace: root, dir: root}
	got := denyInterpreterRewrite(t.Context(), at, `python3 -c "open('internal/x.go','w').write(x)"`, DialectBash)
	assert.True(t, strings.HasSuffix(got, rename), got)
}

// TestWorkspaceDenyNamesTheScriptReplacingTheLine: a workspace rule denying a raw command
// a script declares it replaces is served that script, and a line it does not replace is not.
func TestWorkspaceDenyNamesTheScriptReplacingTheLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	servesScript(t, root, "hack/dev/merge-job-branches.buzz", "merge job branches, settling generated conflicts",
		"replaces:git merge", "replaces:git cherry-pick")
	deps := strict(Dependencies{scope: workspaceScope{root: root}, ShellRules: []WorkspaceShellRule{
		{Name: "raw-merge", Decision: verdict.Deny, Program: "git", Args: []string{"merge"}, Reason: "merge through the script"},
		{Name: "raw-pick", Decision: verdict.Deny, Program: "git", Args: []string{"cherry-pick"}, Reason: "pick through the script"},
		{Name: "raw-revert", Decision: verdict.Deny, Program: "git", Args: []string{"revert"}, Reason: "no reverts"},
	}})

	assert.Equal(t, "merge through the script\nThis workspace's script for it, to merge job branches, settling generated conflicts: `magus buzz hack/dev/merge-job-branches.buzz`",
		Evaluate(t.Context(), deps, "git merge --no-ff feat").Deny)
	assert.Equal(t, "no reverts", Evaluate(t.Context(), deps, "git revert abc123").Deny)
}

// TestSearchGuardRoutesAColdIndex pins the half of the routing that decides whether an
// agent trusts the graph at all. `magus refs` answers "unknown, not absent" when a project
// is not indexed, and an agent that reads that as "no matches" falls back to a text match,
// which is exactly the fallback the advisory exists to prevent.
func TestSearchGuardRoutesAColdIndex(t *testing.T) {
	t.Parallel()
	v := Evaluate(t.Context(), strict(testDependencies()), `grep -rn "someFunc" .`)
	assert.Contains(t, advised(v), "magus graph build", "a cold index must name the command that fixes it")
	assert.Contains(t, advised(v), "unknown, not absent", "the verdict's meaning is the point, not just the command")
}

// TestGuardDeniesReadAck is the integrity property the whole read-receipt feature rests on.
//
// A receipt claims a PERSON read something. An agent able to mint one turns the measure into
// a formality it satisfies on the way past, and it would, because stamping the changeset is
// the obvious tidy-up at the end of a task. The guard is the right place because of what it
// sees: it is wired into agent hosts, so everything reaching it came from an agent, and a
// person at a terminal never meets this rule.
func TestGuardDeniesReadAck(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		`magus diff ` + "--ack",
		`./magus diff --impact ` + "--ack",
		`cd /tmp && magus diff ` + "--ack" + ` --reason x`,
		// A GLOBAL FLAG before the verb is the same invocation, and the anchored pattern
		// walked past every one of them: magus accepts its display and workspace flags
		// ahead of the subcommand, so this spelling minted a receipt unguarded.
		`magus -o json diff ` + "--ack",
		`magus --root . diff ` + "--ack",
		// A line the parser cannot read still falls back to the pattern.
		`magus diff ` + "--ack" + ` && (`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "expected a deny for %q", cmd)
		assert.Contains(t, v.Deny, "only a person may stamp a read receipt")
	}
}

// TestGuardDeniesSessionDispose is finding F1's fix: disposing an attention request
// records that a PERSON answered it (docs/design/judgment/manual-on-purpose.md), and until
// now nothing stopped an agent from closing any request, including one addressed to a
// person. It folds into the same rule as TestGuardDeniesReadAck rather than a rule of
// its own, since both are a person's act to record.
func TestGuardDeniesSessionDispose(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		`magus session attention answer att-3f9a`,
		`./magus session attention answer att-3f9a "done"`,
		`cd /tmp && magus session attention answer att-3f9a`,
		// A GLOBAL FLAG before the verb is the same invocation, the same gap the
		// anchored --ack pattern used to leave open.
		`magus -o json session attention answer att-3f9a`,
		`magus --root . session attention answer att-3f9a`,
		// A line the parser cannot read still falls back to the pattern.
		`magus session attention answer att-3f9a && (`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "expected a deny for %q", cmd)
		assert.Contains(t, v.Deny, "only a person may stamp a read receipt, answer an attention request")
		assert.Contains(t, v.Why, "session attention answer")
	}
}

// TestGuardAllowsSessionAttention is the negative half of TestGuardDeniesSessionDispose:
// listing the queue is read-only and an agent raises the requests in the first place, so
// only the verb that CLOSES one is denied.
func TestGuardAllowsSessionAttention(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		`magus session attention`,
		`magus session attention -o json`,
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "unexpected deny for %q", cmd)
	}
}

// Reading the report is exactly what an agent SHOULD do, so the deny must not reach it. A
// rule that swallowed the read path would push agents off reading the report entirely, which is the
// opposite of the point: an agent that cannot mint a receipt should still be able to say
// which files carry none.
func TestGuardAllowsReadingTheReport(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		`magus diff --impact`,
		`magus diff -o json`,
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "unexpected deny for %q", cmd)
	}
}

// A pipe of magus runs orders overlapping stages and stops at the first failure (MGS3030),
// so a sequenced chain is refused toward the pipe of the same stages, spelled as typed.
func TestChainedRunDeniesTowardThePipe(t *testing.T) {
	for _, tc := range []struct{ command, pipe string }{
		{"magus run generate . && magus run lint .", "magus run generate . | magus run lint ."},
		{"./magus run format . --silent; ./magus run lint . --silent", "./magus run format . --silent | ./magus run lint . --silent"},
		{"./magus run generate . ; ./magus run format . && ./magus run lint .", "./magus run generate . | ./magus run format . | ./magus run lint ."},
		{"magus run build libs/a && magus run test libs/b -- -run TestX", "magus run build libs/a | magus run test libs/b -- -run TestX"},
		{"magus run lint . | magus run test . && magus run build .", "magus run lint . | magus run test . | magus run build ."},
		{"magus affected generate:rw && magus run test .", "magus affected generate:rw | magus run test ."},
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), tc.command)
		require.NotEmpty(t, v.Deny, tc.command)
		assert.Equal(t, denyRuleChainedRun, v.Rule.Name, tc.command)
		require.Len(t, v.Next, 1, tc.command)
		// Argv and Why are the remedy's stage-split form and its prose, which this test does not pin.
		assert.Equal(t, types.NextStep{ID: "deny-chained-run", Run: tc.pipe, Argv: v.Next[0].Argv, Why: v.Next[0].Why}, v.Next[0], tc.command)
		assert.Contains(t, v.Deny, tc.pipe, "the full deny names the pipe when no next is served")
		assert.Equal(t, "magus runs chained with `&&` or `;` run one at a time; pipe them instead.", v.Lead, tc.command)
		assert.Contains(t, v.Why, "disjoint projects runs alongside and still finishes after an upstream fails", "the one way a pipe is not &&")
		assert.Contains(t, v.Why, "exits red", tc.command)

		served := Evaluate(t.Context(), strict(testDependencies()), tc.pipe)
		assert.Empty(t, served.Deny, "the served pipe passes the guard: %s", tc.pipe)
		assert.NotEqual(t, denyRuleChainedRun, served.Rule.Name, "a pipe is the remedy, not a chain: %s", tc.pipe)
	}

	for _, cmd := range []string{
		"./magus run lint . --silent",
		"magus run build api web/studio",
		"echo 'magus run format . ; magus run lint .'",
		"magus run generate:rw . | magus run test .",
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Context, "should not fire: %s", cmd)
	}
}

// The same target over several project sets still gets the pipe, which keeps the order the
// chain chose: measured over the transcripts, every such chain was `generate:rw docs` then
// `generate:rw .`, and one call would run `.` first because docs depends on it. The deny
// names the one call for when the order does not matter.
func TestChainedRunNamesTheCombinedCallForOneTarget(t *testing.T) {
	for _, tc := range []struct{ command, pipe, combined string }{
		{"magus run generate:rw docs && magus run generate:rw .", "magus run generate:rw docs | magus run generate:rw .", "magus run generate:rw docs ."},
		{"./magus run test libs/a --silent; ./magus run test libs/b libs/a --silent", "./magus run test libs/a --silent | ./magus run test libs/b libs/a --silent", "./magus run test libs/a libs/b --silent"},
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), tc.command)
		require.NotEmpty(t, v.Deny, tc.command)
		assert.Equal(t, denyRuleChainedRun, v.Rule.Name)
		require.Len(t, v.Next, 1)
		assert.Equal(t, tc.pipe, v.Next[0].Run)
		assert.Contains(t, v.Why, fmt.Sprintf("when their order does not matter: `%s`", tc.combined))
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), tc.combined).Deny)
	}

	// Charms are part of the target, so a differing charm is two targets and no one call.
	v := Evaluate(t.Context(), strict(testDependencies()), "magus run lint . && magus run lint:rw docs")
	require.Len(t, v.Next, 1)
	assert.Equal(t, "magus run lint . | magus run lint:rw docs", v.Next[0].Run)
	assert.NotContains(t, v.Why, "when their order does not matter")
}

// Every chain a pipe would change keeps the advisory, and says what the pipe would do.
func TestChainedRunAdvisesWherePipingChangesTheChain(t *testing.T) {
	for _, tc := range []struct{ command, why string }{
		{"magus run lint . || magus run test .", "runs the next stage only when one FAILS"},
		{"magus run build . && date && magus run test .", "a command other than a plain magus run"},
		{"FOO=1 magus run build . && magus run test .", "a command other than a plain magus run"},
		{"magus run build . && magus run test $(pkgs)", "a command other than a plain magus run"},
		{"magus run build . && magus run test . &", "a redirect, `&` or `!`"},
		{"magus run build libs/a && magus run test", "inherit the upstream's projects"},
		// The gate reads its projects from the diff before an upstream's writes land, so
		// regenerating ahead of it stays its own invocation; this line is also how the old
		// advisory's author tripped MGS4007 on an output console:build left behind.
		{"magus affected generate:rw && magus affected ci", "reads its projects from the diff"},
		{"./magus run build console --silent; ./magus affected ci --no-default-charms", "reads its projects from the diff"},
		{"magus run test . -o json && magus run lint .", "-o output would feed the next stage"},
		{"magus run lint . && magus run ci --stdin", "read stdin"},
		{"magus run lint . && magus --dry-run run test .", "take no locks"},
		{"magus run lint . && magus run ls .", "`run ls` takes no locks"},
		{"magus run lint . && ./magus run test .", "different magus binaries"},
		{"magus --root ../w run lint . && magus run test .", "different magus binaries or workspaces"},
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), tc.command)
		assert.Empty(t, v.Deny, tc.command)
		assert.Equal(t, denyRuleChainedRun, v.Rule.Name, tc.command)
		assert.Contains(t, v.Why, "Not refused, because ", tc.command)
		assert.Contains(t, v.Why, tc.why, tc.command)
	}

	// A line that does not parse is read by its shape and only advised on.
	v := Evaluate(t.Context(), strict(testDependencies()), "magus run lint . && magus run test . )")
	assert.Empty(t, v.Deny)
	assert.Contains(t, v.Context, "compose through ctx.needs")
}

// Windows proves no pipe's upstream, so there a pipe neither orders nor stops its stages.
func TestChainedRunAdvisesWherePipesProveNothing(t *testing.T) {
	restore := pipesProveStages
	pipesProveStages = false
	t.Cleanup(func() { pipesProveStages = restore })

	v := Evaluate(t.Context(), strict(testDependencies()), "magus run generate . && magus run lint .")
	assert.Empty(t, v.Deny)
	assert.Contains(t, v.Why, "cannot prove a pipe's upstream")
}

// A target that declares relinks replaces the binary a later pipe stage would run, since
// every pipe stage starts at once; `&&` runs the new one. Only the declaration counts: a
// target named build that declares nothing is refused toward the pipe like any other. The
// bootstrap link itself is raw-tool's, alone on its line.
func TestChainedRunAdvisesAfterRelinkingOwnBinary(t *testing.T) {
	deps := strict(testDependencies())
	deps.scope = workspaceScope{root: t.TempDir()}
	deps.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) { return magusRepoPolicies, true }

	for _, cmd := range []string{
		"./magus run go-build . && ./magus run generate:rw .",
		"./magus run go_build . -s && ./magus run test .",
	} {
		v := Evaluate(t.Context(), deps, cmd)
		assert.Empty(t, v.Deny, cmd)
		assert.Contains(t, v.Why, "relinks ./magus", cmd)
	}
	assert.NotEmpty(t, Evaluate(t.Context(), deps, "./magus run test . && ./magus run go-build .").Deny,
		"a relink in the LAST stage replaces nothing a later stage runs")
	assert.NotEmpty(t, Evaluate(t.Context(), deps, "./magus run build . ; ./magus run test .").Deny,
		"a target named build that declares nothing relinks nothing")

	assert.Equal(t, denyRuleRawTool, Evaluate(t.Context(), strict(testDependencies()), "go build -o magus ./cmd/magus && ./magus run go-build .").Rule.Name)
}

// Naming the side deliberately is the spelling the merge-side deny points at, so it must
// stay reachable. It still draws the path-scoped revert advisory, which is the pre-existing
// "classify before you revert" advice and correct here.
func TestGuardAllowsAnExplicitSideChoice(t *testing.T) {
	for _, cmd := range []string{
		"git checkout --ours -- a.go",
		"git checkout --theirs -- a.go",
	} {
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), cmd).Deny, "an explicit side is the sanctioned form: %s", cmd)
	}
}

// A poll loop waits for a notification the host already delivers, and it outlives its
// purpose: past the tool timeout it is backgrounded rather than killed, so it goes on
// polling a condition a run that failed early never satisfies.
func TestGuardDeniesBusyWait(t *testing.T) {
	for _, cmd := range []string{
		`until grep -q "^summary:" out.log; do sleep 25; done`,
		`until grep -qE "^summary:" /tmp/t.output 2>/dev/null; do sleep 20; done; tail -3 /tmp/t.output`,
		`while ! test -f done.marker; do sleep 5; done`,
		`while [ ! -f done.marker ]; do sleep 1; done`,
		`until ./magus query output ref; do sleep 30; done`,
		// A counted for loop that only sleeps is the same wait with a bound.
		`for i in $(seq 1 60); do sleep 10; done`,
		// Whatever the condition tests and whatever else each pass runs, a while or until
		// loop that sleeps is a poll; so is a counted loop that sleeps until a test breaks out.
		`until [ -s /tmp/tasks/b1.output ]; do sleep 5; done; cat /tmp/tasks/b1.output`,
		`while [ ! -s /tmp/tasks/b1.output ]; do echo waiting; sleep 5; done`,
		`until grep -q PASS /tmp/tasks/b1.output; do date; sleep 5; done`,
		`while true; do ./magus run lint .; sleep 60; done`,
		`while :; do if [ -s out.txt ]; then break; fi; sleep 2; done`,
		`f=/tmp/tasks/b1.output; for i in $(seq 1 110); do grep -q summary: "$f" && break; sleep 5; done`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "should be denied: %s", cmd)
		assert.Equal(t, denyRuleBusyWait, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "announces when it ends", cmd)
		assert.Contains(t, v.Deny, "magus job exec --timeout <d> -- <command>` and wait for its notice", cmd)
		assert.NotContains(t, v.Deny, "job reap", cmd, "a job reap only verifies a result; the notice is the wait")
	}
	// A loop that works each pass without sleeping, or a for loop over a list that never
	// breaks out, is not waiting.
	for _, cmd := range []string{
		`for f in a b; do gofmt -l $f; done`,
		`for i in 1 2 3; do ./magus run build .; sleep 1; done`,
		`while read -r f; do gofmt -l "$f"; done < list.txt`,
	} {
		assert.NotEqual(t, denyRuleBusyWait, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, cmd)
	}
}

// TestBusyWaitOnAForeignProcessSaysWhatItProves pins the probe split: a loop over a pid,
// the process table or magus's own pool and job rows waits on something nothing will
// announce to the caller, so its deny drops that claim and names the record magus keeps of
// that work. It never sends the reader to a host's watcher, which runs the same loop: that
// remedy once built a pile of eleven.
func TestBusyWaitOnAForeignProcessSaysWhatItProves(t *testing.T) {
	for _, cmd := range []string{
		`while kill -0 4242 2>/dev/null; do sleep 30; done`,
		`until ! kill -0 $PID; do sleep 10; done`,
		`while pgrep -f go-build >/dev/null; do sleep 5; done`,
		`until ./magus server status -o json | jq -e '.idle'; do sleep 20; done`,
		`until ./magus describe job worker-a -o name; do sleep 60; done`,
		`while kill -0 4242 2>/dev/null; do echo still running; sleep 30; done`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, denyRuleBusyWait, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "waits on work you did not start", cmd)
		assert.Contains(t, v.Deny, hint.DescribeJob.With("<job>"), cmd)
		assert.NotContains(t, v.Deny, "job reap", cmd)
		assert.Contains(t, v.Deny, "background your own call as `magus job exec --timeout <d> -- <command>`", cmd)
		assert.NotContains(t, v.Deny, "monitor", cmd)
		assert.NotContains(t, v.Deny, "announces when it ends", cmd)
	}
	own := Evaluate(t.Context(), strict(testDependencies()), `until grep -q "^summary:" out.log; do sleep 25; done`)
	assert.Contains(t, own.Deny, "announces when it ends", "a probe of the caller's own output keeps the claim")
}

// TestOutputPipeServesOnlyAnExactRemedy pins which pipes carry a next: the tail of a run,
// a count, a join and a first-N over a known record. A search keeps rows no projection
// chooses, a line already naming -o was asking something the projection cannot rewrite,
// and after a cd the remedy would run somewhere else.
func TestOutputPipeServesOnlyAnExactRemedy(t *testing.T) {
	for cmd, want := range map[string]string{
		"magus run lint . | tail -20":        "magus run lint . -s",
		"magus run test . -- -run X | head":  "magus run test . -s -- -run X",
		"magus ls jobs | wc -l":              `magus ls jobs -o "template={{len .jobs}}"`,
		"magus ls jobs | tr '\\n' ' '":       `magus ls jobs -o "template={{range .jobs}}{{.id}} {{end}}"`,
		"magus ls jobs | grep running":       "",
		"magus ls jobs -o json | grep id":    "",
		"magus run lint . -s | tail -5":      "",
		"magus ls | sort | uniq":             "",
		"cd docs && magus run lint . | tail": "",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		require.Equal(t, denyRuleOutputPipe, v.Rule.Name, cmd)
		if want == "" {
			assert.Empty(t, v.Next, cmd)
			continue
		}
		require.Len(t, v.Next, 1, cmd)
		assert.Equal(t, want, v.Next[0].Run, cmd)
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), v.Next[0].Run).Deny, "the remedy for %q passes the guard", cmd)
	}
}

// TestOutputRedirectRemedyPassesOutputRedirect is the self-contradiction the plan found: the
// --tee line the rule suggests must not be one the same rule refuses.
func TestOutputRedirectRemedyPassesOutputRedirect(t *testing.T) {
	for cmd, want := range map[string]string{
		"magus ls jobs -o json > f":            "magus ls jobs -o json --tee f",
		"magus ls jobs > f 2>&1":               "magus ls jobs -o json --tee f",
		"magus run lint . &> run.log":          "magus run lint . -o jsonl --tee run.log",
		"magus run lint . > /dev/null 2>&1":    "magus run lint . --silent",
		"magus run lint . -s > /dev/null 2>&1": "magus run lint . -s",
		"magus ls jobs -o name > f":            "",
		"magus run lint . 2> err.log":          "",
		"magus ls jobs --tee a.json > b.json":  "",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		require.Equal(t, denyRuleOutputRedirect, v.Rule.Name, cmd)
		if want == "" {
			assert.Empty(t, v.Next, cmd)
			continue
		}
		require.Len(t, v.Next, 1, cmd)
		assert.Equal(t, want, v.Next[0].Run, cmd)
		assert.Empty(t, Evaluate(t.Context(), strict(testDependencies()), v.Next[0].Run).Deny, "the remedy for %q passes the guard", cmd)
	}
}

// TestStageAllServesTheSamePathsThroughLsFiles pins the paths and include flags carried over
// and the one spelling left to the prose: `git add .` stages a subtree no ls-files form equals.
func TestStageAllServesTheSamePathsThroughLsFiles(t *testing.T) {
	for cmd, want := range map[string]string{
		"git add -A":                    "magus vcs ls-files --include-untracked --include-generated -o name | git add --pathspec-from-file=-",
		"git add --all -- a.go b/c.go":  "magus vcs ls-files --include-untracked --include-generated a.go b/c.go -o name | git add --pathspec-from-file=-",
		"git add -u && git commit -m x": "magus vcs ls-files --include-generated -o name | git add --pathspec-from-file=-",
		"git add .":                     "",
		"git add -A -f vendor/":         "",
		"git -C ../other add -A":        "",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		require.Equal(t, denyRuleStageAll, v.Rule.Name, cmd)
		if want == "" {
			assert.Empty(t, v.Next, cmd)
			continue
		}
		require.Len(t, v.Next, 1, cmd)
		assert.Equal(t, want, v.Next[0].Run, cmd)
	}
}

// Agents poll with pgrep/ps when a magus run is slow; status --watch already
// names the lock holder. Measured 2026-09-15: pgrep -fl 'magus|go-build'.
func TestGuardDeniesProcessPoll(t *testing.T) {
	for _, cmd := range []string{
		`ps -p 85665`,
		`ps -p 85665 -o pid,etime,command`,
		`bash -c 'ps -p 85665'`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "should be denied: %s", cmd)
		assert.Equal(t, denyRuleProcessPoll, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "background your call as `magus job exec --timeout <d> -- <command>` and wait for its notice", cmd)
	}
}

func TestShellRulesAdviseWhenSetToAdvise(t *testing.T) {
	for rule, command := range map[denyRuleName]string{
		denyRuleChainedRun:        "magus run generate . && magus run lint .",
		denyRuleExitStatusEcho:    `./check.sh; echo $?`,
		denyRuleOutputPipe:        "magus ls jobs | wc -l",
		denyRuleOutputRedirect:    "magus run lint . > /tmp/x.txt",
		denyRuleRawTool:           "go test ./...",
		denyRuleInterpreterScript: `perl -pi -e 's/a/b/' f.go`,
		denyRuleSedInPlace:        sedInPlace,
		denyRuleStageAll:          "git add -A",
	} {
		t.Run(string(rule), func(t *testing.T) {
			requireAdvisedOnce(t, Evaluate(t.Context(), advising(testDependencies()), command), rule)
		})
	}
}

// pgrep cannot tell the caller's process from another session's and fails here as
// operation not permitted.
func TestGuardDeniesProcessLookup(t *testing.T) {
	for _, cmd := range []string{
		`pgrep -fl magus`,
		`pgrep -fl 'magus|go-build|go build'`,
		`pidof magus`,
		`/usr/bin/pgrep -f magus`,
		`bash -c 'pgrep -fl magus'`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, denyRuleProcessLookup, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "background-task notification", cmd)
		assert.Contains(t, v.Deny, "magus server status", cmd)
		assert.Contains(t, v.Why, "magus job reap", cmd)
		require.Len(t, v.Next, 1, cmd)
		assert.Equal(t, hint.ServerStatus.String(), v.Next[0].Run, cmd)
	}
	assert.NotEmpty(t, advised(Evaluate(t.Context(), advising(testDependencies(), "process-lookup"), "pgrep magus")))
}

func TestGuardAllowsMentioningProcessPollWithoutRunningIt(t *testing.T) {
	for _, cmd := range []string{
		`echo 'ps -p 4242'`,
		`echo 'pgrep -fl magus'`,
		`./magus server status --watch=15s`,
	} {
		assert.NotEqual(t, denyRuleProcessLookup, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
		assert.NotEqual(t, denyRuleProcessPoll, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
	}
}

// A backgrounded gate's capture is magus output one step removed, and nothing on the
// filter line is a magus invocation, so the pipe rule cannot see it. Measured twice in
// one session: a grep for `cause:` dropped the `output:` and `inspect:` lines two below
// it, which are the only way to read the rest of the failure. It advises: about three in
// four denies were a search the reader needed.
func TestGuardAdvisesFilteringATaskCapture(t *testing.T) {
	for _, cmd := range []string{
		// The measured command.
		`grep -n "^\[fail\]\|cause:" /Users/x/.claude/tasks/abc123.output | head -8`,
		`grep -c fail tasks/abc123.output`,
		`grep '^--- FAIL' .magus/logs/9f2c1a.log`,
		`tail -40 /tmp/claude-501/p/s/tasks/b6h6o001e.output`,
		`cat tasks/abc123.output | grep cause:`,
		`awk '/cause:/ {print}' tasks/abc123.output`,
		`wc -l tasks/abc123.output`,
		// A pattern supplied by a flag leaves every positional a file.
		`grep -e cause: tasks/abc123.output`,
		`grep -A 3 cause: tasks/abc123.output`,
		// A range print cuts by position, which is a filter with extra steps.
		`sed -n '1,200p' tasks/abc123.output`,
		// The persisted run log is the same content by another route.
		`grep -n cause: .magus/logs/9f2c1a.log`,
		`head -20 /Users/x/repo/.magus/logs/9f2c1a.log`,
		// A wrapper or env prefix reaches the same verdict: the rule reads the parsed
		// command, not the head of the line.
		`bash -c 'grep cause: tasks/abc123.output'`,
		`LC_ALL=C grep cause: tasks/abc123.output`,
	} {
		v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryCaptureFilter)), cmd)
		assert.Empty(t, v.Deny, "advise when set to advise: %s", cmd)
		assert.Equal(t, ShellVerdict{Context: v.Context, Why: captureFilterAdviceWhy, Kind: advisoryCaptureFilter, Brief: captureFilterBrief}, v, cmd)
	}

	// A deny elsewhere on the line still outranks the advice.
	v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryCaptureFilter)), `grep cause: tasks/abc123.output; git add -A`)
	assert.Equal(t, denyRuleStageAll, v.Rule.Name)
}

// The advice has to name what the filter was about to cut, or the reader corrects the
// spelling instead of the mistake, and it has to route somewhere that works.
//
// The PAIR is what carries the argument: `cause:` is what a filter matches and `output:`
// is the ref it drops, two lines below it.
func TestCaptureFilterAdviceNamesTheFailureBlock(t *testing.T) {
	v := Evaluate(t.Context(), advising(testDependencies(), string(advisoryCaptureFilter)), `grep -n "cause:" tasks/abc123.output | head -8`)
	require.NotEmpty(t, v.Context)
	for _, field := range []string{"cause:", "output: out<hex>"} {
		assert.Contains(t, v.Context, field, "the matched line and the dropped ref are what the filter costs, said inline")
	}
	assert.Contains(t, v.Context, hint.QueryOutput.With("<ref>"), "the ref is what reads the rest of the log")
	assert.Contains(t, v.Why, "-o jsonl --tee <file>", "the sanctioned way to make the capture a contract")
	assert.Contains(t, v.Why, "sed -n '1,200p'", "a range print is a filter too, and the stored advice says so")
}

// The rule is about the CAPTURE, not about text filters. Reading the file whole, and
// filtering anything else, both stay silent.
func TestGuardAllowsReadingACaptureWhole(t *testing.T) {
	for _, cmd := range []string{
		// No filter at all: the whole file is the sanctioned read.
		`cat tasks/abc123.output`,
		`cat /Users/x/.claude/tasks/abc123.output`,
		// An unrelated file is an ordinary search.
		`grep -n cause: internal/run/run.go`,
		`head -20 CHANGELOG.md`,
		// A --tee'd file has a contract, so consuming it is composition.
		`jq -r 'select(.level=="error")' gate.jsonl`,
		`cat gate.jsonl | jq -r .target`,
		// A PATTERN shaped like a capture reads no capture: the measured non-log denies.
		`grep -rn "global\.silent\|global\.output" cmd/magus/`,
		`grep -rn 'tasks/x.output' docs/`,
		`grep -e cause: -e 'tasks/x.output' notes.md`,
		`awk '/tasks\/x.output/' notes.md`,
		// A file named like a capture outside a host's tasks directory is not one.
		`tail -40 /tmp/t.output`,
		`grep x testdata/golden.output`,
		// A run log's name is a content hash.
		`grep x .magus/logs/notes.log`,
	} {
		assert.NotEqual(t, advisoryCaptureFilter, Evaluate(t.Context(), strict(testDependencies()), cmd).Kind, "should not fire: %s", cmd)
	}
}

// The measured command: its two triple backticks paired into one substitution that ate the
// file operand and the rest of the pipeline, and the grep left over read stdin for two hours.
const backtickEvidence = "S=...; grep -n \"fun \\|mergequeue:\\|<details\\|```\\|escape\\|fence\" $S/provider/github.buzz" +
	" | sed -n 1,200p | grep -n -i \"kick\\|report\\|```\""

func TestGuardDeniesBacktickSubstitution(t *testing.T) {
	for _, cmd := range []string{
		backtickEvidence,
		"echo `date`",
		"x=`pwd`",
		"echo \"built at `date`\"",
		`git commit -m "fix the ` + "`--root`" + ` flag"`,
		"grep -n \"``\" README.md",
		"cat <<EOF\n`whoami`\nEOF",
		// A stray backtick leaves the line unparseable, and the backtick is the cause.
		"echo \"follow `magus describe job then stop\"",
		"echo \"`\"",
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Equal(t, denyRule{Name: denyRuleBacktickSubstitution}, v.Rule, cmd)
		assert.Contains(t, v.Deny, "`$(...)`", "the substitution spelling that cannot pair: %s", cmd)
		assert.Contains(t, v.Deny, "a backtick inside double quotes runs a command", cmd)
		assert.Contains(t, v.Why, "single quotes", "where a literal backtick belongs: %s", cmd)
	}
}

func TestGuardAllowsBackticksAsText(t *testing.T) {
	for _, cmd := range []string{
		"echo 'literal ` backtick in single quotes'",
		"grep -n '```' README.md",
		"echo $(date)",
		"echo \"$(date)\"",
		"cat <<'EOF'\n`date`\nEOF",
		"echo 'follow `magus describe job then stop'",
	} {
		assert.NotEqual(t, denyRuleBacktickSubstitution, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
	}
}

// The program rules read the parsed commands, so a line that only MENTIONS a program is
// not that program running. Every case here was a live false positive: the sed rule
// refused a `grep` looking for where it was tested, and refused an `echo` describing it.
func TestGuardIgnoresProgramsOnlyMentioned(t *testing.T) {
	for _, cmd := range []string{
		`echo "searching for the string sed -i in a file"`,
		`echo 'until grep -q x f; do sleep 1; done'`,
		`echo "a doc note about README.md and rg usage"`,
		`printf '%s\n' "replace the sed -i call with the editor tool"`,
		`echo "run find . -name '*.go' by hand"`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.Empty(t, v.Deny, "a mention is not an invocation: %s", cmd)
		assert.Empty(t, v.Context, "a mention is not an invocation: %s", cmd)
	}
}

// The conversion must not have blunted the rules: each still fires on the real thing.
func TestGuardStillCatchesTheRealInvocations(t *testing.T) {
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `sed -i '' 's/a/b/' f.go`).Deny, "in-place sed")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `sed -ni 's/a/b/' f.go`).Deny, "a packed -i cluster")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `grep -rn "HandleRequest" .`).Context, "a recursive grep")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `rg HandleRequest`).Context, "ripgrep is repo-wide")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `cat cmd/magus/main.go`).Context, "reading source")
	assert.NotEmpty(t, Evaluate(t.Context(), strict(testDependencies()), `perl -i -pe 's/a/b/' f`).Deny, "perl -i")
}

// The rule is about polling, not about loops or about sleep. A loop that does real work
// each pass without sleeping, and a bare sleep, both stay allowed.
func TestGuardAllowsLoopsThatAreNotPolling(t *testing.T) {
	for _, cmd := range []string{
		`for f in *.go; do echo "$f"; done`,
		`while read -r line; do echo "$line"; done < list.txt`,
		"sleep 5",
		"for i in 1 2 3; do ./magus run lint .; done",
		// The case the first, pattern-based version of this rule got wrong: a quoted
		// string that runs no loop at all. It is why the rule reads the AST.
		`echo 'until grep -q x f; do sleep 1; done'`,
	} {
		assert.NotEqual(t, denyRuleBusyWait, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
	}
}

func TestGuardDeniesExitStatusEcho(t *testing.T) {
	for _, cmd := range []string{
		`./magus run test . ; echo "rc=$?"`,
		`./magus run test .; echo exit=$?`,
		`./check.sh; echo $?`,
		`./check.sh; echo "$?"`,
		`./check.sh; echo ${?}`,
		`./check.sh; echo -n "status: $?"`,
		`./check.sh; printf '%s\n' "$?"`,
		`./check.sh; printf 'rc=%d\n' $?`,
		`./check.sh; /bin/echo $?`,
		"./check.sh\necho \"exit: $?\"",
		"./check.sh\necho $?\n",
		// $? is the chain's status, and the echo still exits 0 over it.
		`./check.sh && ./lint.sh; echo $?`,
		`if ./check.sh; then true; fi; echo $?`,
		// Every other spelling of the same ending: 508 lines passed the bare-echo rule in
		// the 2026-09-24 audit, against 2 denies.
		`./check.sh; rc=$?; echo "rc=$rc"`,
		`./check.sh; rc=$?; echo $rc`,
		`./check.sh; rc=$?; code=$?; echo "rc=$rc code=${code}"`,
		`./check.sh; echo "EXIT $?" >&2`,
		`./check.sh; echo "EXIT $?" 1>&2`,
		// The echo runs exactly when check.sh failed, and replaces its status with 0.
		`./check.sh || echo "FAILED $?"`,
		`./check.sh && ./lint.sh || echo "failed: $?"`,
		`./check.sh | tail -5; echo "${PIPESTATUS[0]}"`,
		`./check.sh | tail -5; echo "$? $PIPESTATUS"`,
		`./check.sh | tail -5; echo "${PIPESTATUS[@]}"`,
		`./check.sh | tail -5; ps=${PIPESTATUS[0]}; echo "first stage: $ps"`,
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "should be denied: %s", cmd)
		assert.Equal(t, denyRuleExitStatusEcho, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "exits 0", "the masked failure is the fact a reader cannot see: %s", cmd)
	}
	// PIPESTATUS asks for a failure the pipe already discarded, so the answer is to keep it.
	v := Evaluate(t.Context(), strict(testDependencies()), `./check.sh | tail -5; echo "${PIPESTATUS[0]}"`)
	assert.Contains(t, v.Deny, "set -o pipefail")
}

// Every command the guard judges came from an agent, and an agent holds the token it was given:
// every credential verb is refused however the line spells it, the binary included. Listing
// tokens and asking whether the operator token exists stay allowed.
func TestCredentialVerbsAreDeniedToAnAgent(t *testing.T) {
	for _, cmd := range []string{
		"magus config token print",
		"./magus config token print",
		"/usr/local/bin/magus config token print",
		"magus --root . config token print",
		"magus config token generate --force",
		"magus config token revoke",
		"magus config console token create",
		"magus config console token create --viewer --expires 1h",
		"magus config console token create --code --expires 12h",
		"magus -C . config console token create",
		"magus config mcp connector create --name agent",
		"magus config console token revoke laptop",
		"magus config mcp connector revoke 3fa9c1d2",
		"magus graph export --open --follow",
		"magus graph export --open --follow --print",
		"magus graph export --follow --open --targets",
		"go run ./cmd/magus config console token create",
		"go run github.com/egladman/magus/cmd/magus@latest config mcp connector create",
		"go run -tags dev ./cmd/magus config token print",
		`export MAGUS_MCP_TOKEN="$(magus config token print)"`,
		`open "http://127.0.0.1:7391/console/#code=$(magus config console token create --code --expires 12h)"`,
		`sh -c "magus config console token create"`,
		`bash -lc 'magus config mcp connector create'`,
		"env FOO=1 magus config console token create",
		"timeout 5 magus config mcp connector create",
		`eval "magus config token print"`,
		"magus config token print | pbcopy",
		"true && magus config token generate",
		"magus config token print && (",                 // unparsable: the pattern answers
		"magus config console token create --code && (", // unparsable: the pattern answers
	} {
		v := Evaluate(t.Context(), strict(testDependencies()), cmd)
		assert.NotEmpty(t, v.Deny, "should be denied: %s", cmd)
		assert.Equal(t, denyRuleCredentialVerb, v.Rule.Name, cmd)
		assert.Contains(t, v.Deny, "use the token you were given", cmd)
		assert.Contains(t, v.Why, "config mcp connector create", "the rationale names what a person runs: %s", cmd)
	}
	for _, cmd := range []string{
		"magus config token status",
		"magus config console token ls",
		"magus config mcp connector ls",
		"magus graph export --open",
		"magus graph export --open --print",
		"magus run go::go-test . -- -run 'Token'",
		"grep -rn 'config token print' docs",
		"magus describe rule credential-verb",
		"go run ./cmd/magus-docs config console token create",
	} {
		assert.NotEqual(t, denyRuleCredentialVerb, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
	}
}

// Every credential verb names a command, and flag, the CLI registry declares, so a rename in
// the registry fails here rather than silently dropping a verb from the rule.
func TestCredentialVerbsExistInTheRegistry(t *testing.T) {
	for _, inv := range credentialInvocations {
		spelled := strings.Join(inv.words, " ")
		cmds := commands.Root.Spec.Children
		var found *command.Command
		for _, w := range inv.words {
			i := slices.IndexFunc(cmds, func(c command.Command) bool { return c.Name == w })
			if !assert.GreaterOrEqual(t, i, 0, "%q: no command %q in the registry", spelled, w) {
				found = nil
				break
			}
			found = &cmds[i]
			cmds = found.Children
		}
		if found == nil || inv.flag == "" {
			continue
		}
		assert.True(t, slices.ContainsFunc(found.Flags, func(f command.Flag) bool { return f.Name == inv.flag }),
			"%q: no flag --%s in the registry", spelled, inv.flag)
	}
}

// The rule refuses only a status printed and dropped. Every form here can feed $? into
// later logic, or is not the last word on the line, so the guard cannot prove it is noise.
func TestGuardAllowsExitStatusThatFeedsLogic(t *testing.T) {
	for _, cmd := range []string{
		`./check.sh; rc=$?`,
		// The captured status is the line's exit after all.
		`./check.sh; rc=$?; echo "rc=$rc"; exit $rc`,
		// A variable that did not capture a status prints something else.
		`./check.sh; x=$?; echo "$y"`,
		`./check.sh; rc=$(cat rc.txt); echo "$rc"`,
		// A block that goes on to fail keeps the failure.
		`./check.sh || { echo "failed: $?"; exit 1; }`,
		`./check.sh || echo failed`,
		`set -o pipefail; ./check.sh | tail -5`,
		// A numbered descriptor other than stderr is somewhere the reader is not looking.
		`./check.sh; echo $? >&3`,
		`./check.sh; if [ $? -ne 0 ]; then echo failed; fi`,
		`./check.sh; [ $? -eq 0 ] || exit 1`,
		`./check.sh; exit $?`,
		`./check.sh; echo $?; ./lint.sh`,
		"./check.sh\necho $?\n./lint.sh",
		`./check.sh && echo $?`,
		`./check.sh; echo $? > rc.txt`,
		`./check.sh; echo $? >> rc.log`,
		`./check.sh; printf -v rc '%s' "$?"`,
		`./check.sh; echo $? | tee rc.txt`,
		`./check.sh & echo $?`,
		`./check.sh; (echo $?)`,
		`./check.sh; { echo $?; }`,
		// Something besides the status is printed.
		`./check.sh; echo "$(date) $?"`,
		`./check.sh; echo "${#PIPESTATUS[@]}"`,
		`./check.sh; echo $? *`,
		// Single quotes print the two characters, not the status.
		`./check.sh; echo '$?'`,
		// No preceding command on the line.
		`echo $?`,
		`./check.sh; echo done`,
	} {
		assert.NotEqual(t, denyRuleExitStatusEcho, Evaluate(t.Context(), strict(testDependencies()), cmd).Rule.Name, "should not fire: %s", cmd)
	}
}

// The two global-flag scanners read the same argv, so their ONE intended difference is
// pinned as a decision rather than left as an accident. They diverge on an unknown flag
// and nowhere else: the rendered side skips it, because a misread there costs a rule that
// matches nothing, and the invocation side stops, because the same misread invents a deny
// against a caller.
//
// The cases below are the shapes that are easy to get wrong rather than the ones that are
// easy to write: an argv ENDING on a valued flag (which advances the scan past the end and
// panicked an earlier draft of commandPrefix), a joined spelling of that flag, and the
// dot-relative escape a raw prefix test reads as in-tree.
func TestGlobalFlagScannersAgreeExceptOnUnknownFlags(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		prefix []string // commandPrefix: the rendered side
		after  []string // afterGlobalFlags: the invocation side
	}{
		{"a bare subcommand", []string{"test", "./..."}, []string{"test"}, []string{"test", "./..."}},
		{"a valued flag and its operand", []string{"-C", "libs/x", "test"}, []string{"test"}, []string{"test"}},
		{"a joined valued flag", []string{"-C=libs/x", "test"}, []string{"test"}, []string{"test"}},
		{"a compound verb", []string{"mod", "tidy"}, []string{"mod", "tidy"}, []string{"mod", "tidy"}},
		{"nothing but a valued flag", []string{"-C"}, nil, nil},
		{"a valued flag with nothing after it", []string{"-x", "-C"}, nil, nil},
		{"an escaping operand", []string{"-C", "../sibling", "test"}, []string{"test"}, nil},
		{"an escaping operand spelled with a dot", []string{"-C", "./..", "test"}, []string{"test"}, nil},
		{"an escaping operand spelled joined", []string{"-C=../sibling", "test"}, []string{"test"}, nil},
		{"an absolute operand", []string{"-C", "/elsewhere", "test"}, []string{"test"}, nil},
		// The intended divergence.
		{"an unknown flag", []string{"--unknown", "test"}, []string{"test"}, nil},
		{"an unknown flag with an operand", []string{"--pkg", "nx", "some-bin"}, []string{"nx"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.prefix, commandPrefix("go", tc.args), "commandPrefix (rendered side)")
			assert.Equal(t, tc.after, afterGlobalFlags("go", tc.args), "afterGlobalFlags (invocation side)")
		})
	}
}

func TestRefsRenameIsNotAGraphRead(t *testing.T) {
	read := hint.Invocation{Name: "./magus", Args: []string{"refs", "Foo"}}
	dryRun := hint.Invocation{Name: "./magus", Args: []string{"refs", "Foo", "--rename", "Bar", "--dry-run"}}
	short := hint.Invocation{Name: "./magus", Args: []string{"refs", "Foo", "--rename", "Bar", "-u"}}
	write := hint.Invocation{Name: "./magus", Args: []string{"refs", "Foo", "--rename=Bar"}}
	for _, args := range [][]string{
		{"refs", "Foo", "-rename", "Bar"},
		{"refs", "Foo", "-rename=Bar"},
		{"refs", "Foo", "--rename", "Bar"},
		{"refs", "-rename", "Bar", "Foo"},
		{"refs", "Foo", "--rename", "Bar", "--dry-run=false"},
		{"refs", "Foo", "--rename", "Bar", "--", "-u"},
	} {
		assert.False(t, graphReadOnly([]hint.Invocation{{Name: "./magus", Args: args}}), "%v writes", args)
		assert.True(t, namesRename(args), "%v names a rename", args)
	}
	assert.False(t, namesRename([]string{"refs", "Foo", "--", "-rename"}), "past -- is an operand")
	assert.True(t, graphReadOnly([]hint.Invocation{{Name: "./magus", Args: []string{"refs", "Foo", "-rename", "Bar", "-dry-run"}}}))
	assert.True(t, graphReadOnly([]hint.Invocation{read}))
	assert.True(t, graphReadOnly([]hint.Invocation{dryRun}))
	assert.True(t, graphReadOnly([]hint.Invocation{short}))
	assert.False(t, graphReadOnly([]hint.Invocation{write}))
	assert.True(t, repairInvocation(hint.Invocation{Name: "magus", Args: read.Args}))
	assert.False(t, repairInvocation(hint.Invocation{Name: "magus", Args: write.Args}))
}

// A rename's process names no session, so its writes are graded under the lease it claims,
// and in a checkout where one lease is held, claiming none is graded under that one.
func TestShellAuthoringGradesWorkspaceDestinations(t *testing.T) {
	ctx, root, _ := writeFixture(t)
	at := hookLocation(ctx, Dependencies{})
	for _, cmd := range []string{"printf hello > note.txt", "cp /tmp/source note.txt", "touch note.txt", "./unclassified-worker", "./magus run format . && ./unclassified-worker",
		`./magus version -o 'template={{"package x"}}' --tee note.go`, "./magus describe graph -o markdown --tee=MAGUS.md"} {
		require.NotEmpty(t, directAuthoringCommand(cmd, effectiveDialect(""), at, root), cmd)
	}
	outside := filepath.Join(t.TempDir(), "graph.json")
	for _, cmd := range []string{"cat note.txt", "./magus run format .", "printf hello > /dev/null", "./magus describe graph -o json --tee " + outside, "./magus refs ledger.Store --rename Ledger"} {
		require.Empty(t, directAuthoringCommand(cmd, effectiveDialect(""), at, root), cmd)
	}
}

func TestRefsRenameEditIsGradedUnderTheClaimedLease(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	edit := func(rel string) verdict.Judgment {
		return judgeEdit(ctx, Dependencies{}, root, rel, []byte("package x\n"), []byte("package y\n"), false)
	}

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
	assert.Equal(t, graded{false, "lease-a", jobtypes.LeaseSourceEnvironment}, gradedAs(edit("internal/ledger/store.go")))
	assert.Equal(t, graded{true, "lease-a", jobtypes.LeaseSourceEnvironment}, gradedAs(edit("cmd/magus/main.go")))

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-b")
	assert.Equal(t, graded{true, "lease-b", jobtypes.LeaseSourceEnvironment}, gradedAs(edit("internal/ledger/store.go")))

	t.Setenv(recorder.EnvBaggage, "")
	assert.Equal(t, graded{}, gradedAs(edit("internal/ledger/store.go")), "no lease held in this checkout")
}

// `refs --rename --dry-run` grades each file as the rename would and leaves no activity line.
func TestEditDryRunRecordsNothing(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	edit := func(rel string, dryRun bool) verdict.Judgment {
		return judgeEdit(ctx, Dependencies{}, root, rel, []byte("package x\n"), []byte("package y\n"), dryRun)
	}
	// The two calls may straddle a second, and a lease-write reason says how long ago the
	// owner was updated.
	age := regexp.MustCompile(`updated \d+s ago`)
	withoutAge := func(v verdict.Judgment) verdict.Judgment {
		v.Reason = age.ReplaceAllString(v.Reason, "updated <age> ago")
		return v
	}
	for i, rel := range []string{"internal/ledger/store.go", "cmd/magus/main.go"} {
		preview := edit(rel, true)
		assert.Len(t, callsOfKind(t, cacheDir, journal.CallKindAgentCommand), i, rel)
		assert.NotContains(t, preview.Reason, verdictRefLine, rel)
		assert.Equal(t, withoutAge(withoutVerdictRef(edit(rel, false))), withoutAge(preview), rel)
	}
	assert.Len(t, callsOfKind(t, cacheDir, journal.CallKindAgentCommand), 2, "the rename itself is recorded")
}

type GradeEditSuite struct {
	suite.Suite
	layers ctxLayers
	root   string
}

func TestGradeEdit(t *testing.T) { suite.Run(t, new(GradeEditSuite)) }

func (s *GradeEditSuite) SetupTest() {
	s.layers, s.root = fleetLayers(s.T(), fixture.FleetLeases()...)
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
}

// workspace classifies rel as role.
func (s *GradeEditSuite) workspace(rel, role string) *typestest.MockWorkspaceRepository {
	ws := typestest.NewMockWorkspaceRepository(s.T())
	entry := types.FileEntry{Path: rel, Role: role, Claims: []types.FileClaim{{Role: role, Project: ".", Target: "gen"}}}
	ws.EXPECT().ClassifyFiles(mock.Anything, []string{rel}).Return([]types.FileEntry{entry}, nil)
	ws.EXPECT().Root().Return(s.root).Maybe()
	return ws
}

func (s *GradeEditSuite) grade(ws types.WorkspaceRepository, rel string, o EditGrade) (string, string) {
	return GradeEdit(s.testContext(), Dependencies{}, ws, rel, []byte("package x\n"), []byte("package y\n"), o)
}

func (s *GradeEditSuite) TestADeclaredOutputIsRefusedWithNoRule() {
	rule, reason := s.grade(s.workspace("internal/ledger/store.go", diff.RoleOutput), "internal/ledger/store.go", EditGrade{})
	s.Empty(rule)
	s.Equal("a declared output of .:gen: change its source and regenerate it", reason)
}

func (s *GradeEditSuite) TestATargetRunWritesItsDeclaredOutput() {
	rule, reason := s.grade(s.workspace("cmd/magus/main.go", diff.RoleOutput), "cmd/magus/main.go", EditGrade{InRun: true})
	s.Empty(rule+reason, "the lease would refuse it, and the run's output passes before it is asked")
}

func (s *GradeEditSuite) TestAnUnclassifiedPathIsRefusedEvenInARun() {
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().ClassifyFiles(mock.Anything, []string{"a.go"}).Return(nil, errors.New("no graph"))
	_, reason := s.grade(ws, "a.go", EditGrade{InRun: true})
	s.Equal("could not classify it against the workspace's declarations: no graph", reason)
}

func (s *GradeEditSuite) TestASourceOutsideTheLeaseMeetsTheLeaseRule() {
	rule, reason := s.grade(s.workspace("cmd/magus/main.go", "source"), "cmd/magus/main.go", EditGrade{})
	s.Equal(string(denyRuleLeaseWrite), rule, reason)
}

func (s *GradeEditSuite) TestASourceInsideTheLeasePasses() {
	rule, reason := s.grade(s.workspace("internal/ledger/store.go", "source"), "internal/ledger/store.go", EditGrade{})
	s.Empty(rule + reason)
}

func (s *GradeEditSuite) edit(rel string) verdict.Judgment {
	return judgeEdit(s.testContext(), Dependencies{}, s.root, rel, []byte("package x\n"), []byte("package y\n"), false)
}

func (s *GradeEditSuite) TestAMoveDestinationTellsTheWriteRuleItsSource() {
	var seen []types.WriteRequest
	deps := Dependencies{WriteRule: func(_ context.Context, req types.WriteRequest, _ hint.Gate) (verdict.Verdict, error) {
		seen = append(seen, req)
		return verdict.Verdict{Decision: verdict.Defer}, nil
	}}
	judge := func(ctx context.Context) {
		judgeEdit(ctx, deps, s.root, "internal/ledger/store.go", nil, []byte("package x\n"), false)
	}
	source := filepath.Join(s.root, "internal/ledger/old.go")

	judge(std.WithMoveSource(s.testContext(), source))
	judge(s.testContext())

	s.Require().Len(seen, 2)
	s.Equal(source, seen[0].MovedFrom)
	s.Empty(seen[1].MovedFrom)
}

// `magus job exec` binds the checkout, which names the lease with no BAGGAGE.
func (s *GradeEditSuite) TestTheCheckoutBindingNamesTheLease() {
	s.T().Setenv(recorder.EnvBaggage, "")
	bindCaller(s.T(), s.testContext(), hookAttribution{}, "lease-a")
	s.Equal(graded{false, "lease-a", jobtypes.LeaseSourceCheckout}, gradedAs(s.edit("internal/ledger/store.go")))
	s.Equal(graded{true, "lease-a", jobtypes.LeaseSourceCheckout}, gradedAs(s.edit("cmd/magus/main.go")))
}

func (s *GradeEditSuite) TestAnUnreadLeaseStoreRefusesLoudly() {
	s.T().Setenv(recorder.EnvBaggage, "")
	s.layers = append(s.layers, snapshotLayer(jobs.Snapshot{Err: errors.New("store locked")}))
	_, reason := s.grade(s.workspace("docs/readme.md", "source"), "docs/readme.md", EditGrade{})
	s.Contains(reason, "store locked")
}

// PersonLeaseSuite grades the rewrite a magus process makes in a checkout
// where jobs hold leases and the process names none.
type PersonLeaseSuite struct {
	suite.Suite
	layers ctxLayers
	root   string
}

func TestPersonLease(t *testing.T) { suite.Run(t, new(PersonLeaseSuite)) }

func (s *PersonLeaseSuite) SetupTest() {
	s.layers, s.root = fleetLayers(s.T(), fixture.FleetLeases()...)
	s.T().Setenv(recorder.EnvBaggage, "")
}

// holdHere records id as taken in this checkout, as `job exec` does.
func (s *PersonLeaseSuite) holdHere(id string, paths ...string) {
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: hookLocation(s.testContext(), Dependencies{}).cacheDir, Root: s.root})
	_, err := store.Update(s.T().Context(), id, func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: id, Paths: jobtypes.Paths{Write: paths}, State: jobtypes.StateRunning, CheckoutRoot: s.root}
	})
	s.Require().NoError(err)
}

func (s *PersonLeaseSuite) edit(rel string) verdict.Judgment {
	return judgeEdit(s.testContext(), Dependencies{}, s.root, rel, []byte("package x\n"), []byte("package y\n"), false)
}

func (s *PersonLeaseSuite) TestOneLeaseHeldHereDoesNotBindThePerson() {
	s.holdHere("lease-c", "web/**")
	v := s.edit("docs/readme.md")
	s.Equal(graded{}, gradedAs(v))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *PersonLeaseSuite) TestSeveralLeasesHeldHereDoNotDenyThePerson() {
	s.holdHere("lease-c", "web/**")
	s.holdHere("lease-d", "docs/**")
	v := s.edit("docs/readme.md")
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *PersonLeaseSuite) TestAPersonMayWriteTheHookWiringInALeasedCheckout() {
	s.holdHere("lease-c", "web/**")
	v := s.edit(".codex/hooks.json")
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
	s.NotEqual(string(denyRuleHookWiringWrite), v.Rule)
}

func (s *PersonLeaseSuite) TestAClaimStillBindsTheProcess() {
	s.holdHere("lease-c", "web/**")
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
	s.Equal(graded{true, "lease-a", jobtypes.LeaseSourceEnvironment}, gradedAs(s.edit("cmd/magus/main.go")))
}

const (
	renameDryRun    = "./magus refs ActingLease --rename ActingLeaseProbe --dry-run"
	claimForLeaseA  = "export BAGGAGE=magus.lease=lease-a; "
	buzzWritesAFile = "import \"fs\";\nfun main(args: [str]) > void !> any { fs\\writeFile(\"cmd/magus/main.go\", content: \"x\"); }\n"
)

// judgeBound judges command from a worker bound to lease-a by session alone.
func (s *PersonLeaseSuite) judgeBound(command string) verdict.Judgment {
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(s.T(), s.testContext(), who, "lease-a")
	return s.judgeAs(who, command)
}

func (s *PersonLeaseSuite) judgeAs(who hookAttribution, command string) verdict.Judgment {
	input := hookJSON(s.T(), map[string]any{"session_id": who.Session, "agent_id": who.Agent, "agent_type": "general-purpose", "cwd": s.root,
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	return Judge(s.testContext(), Dependencies{}, Request{Input: input, Host: who.Host})
}

func (s *PersonLeaseSuite) script(rel, body string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, rel), []byte(body), 0o644))
}

func (s *PersonLeaseSuite) TestASessionBoundRenameDryRunIsRefusedUntilItNamesItsLease() {
	v := s.judgeBound(renameDryRun)
	s.Contains(v.Reason, "start the line with `export BAGGAGE=magus.lease=lease-a;`")
	v.Reason = ""
	s.Equal(verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Deny, Rule: string(denyRuleEditUngraded), Lease: "lease-a", LeaseFrom: string(jobtypes.LeaseSourceBinding)}, v)
}

func (s *PersonLeaseSuite) TestTheClaimedRenameGradesPathsOutsideTheRow() {
	claimed := s.judgeBound(claimForLeaseA + renameDryRun)
	s.NotEqual(verdict.Deny, claimed.Decision, claimed.Reason)

	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
	s.Equal(graded{true, "lease-a", jobtypes.LeaseSourceEnvironment}, gradedAs(s.edit("cmd/magus/main.go")), "outside the row")
	s.Equal(graded{false, "lease-a", jobtypes.LeaseSourceEnvironment}, gradedAs(s.edit("internal/ledger/store.go")), "inside the row")
}

func (s *PersonLeaseSuite) TestARewriteClaimingAnotherLeaseIsRefused() {
	v := s.judgeBound("export BAGGAGE=magus.lease=lease-b; " + renameDryRun)
	s.Equal(string(denyRuleEditUngraded), v.Rule, v.Reason)
}

func (s *PersonLeaseSuite) TestTheSessionsOwnClaimReachesTheProcess() {
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=lease-a")
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound(renameDryRun).Rule)
}

func (s *PersonLeaseSuite) TestABuzzScriptThatWritesNeedsTheClaim() {
	s.script("writes.buzz", buzzWritesAFile)
	s.Equal(string(denyRuleEditUngraded), s.judgeBound("./magus buzz writes.buzz").Rule)
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound(claimForLeaseA+"./magus buzz writes.buzz").Rule)
}

func (s *PersonLeaseSuite) TestABuzzScriptAfterDashCNeedsTheClaim() {
	s.script("writes.buzz", buzzWritesAFile)
	s.Equal(string(denyRuleEditUngraded), s.judgeBound(fmt.Sprintf("./magus -C %s buzz writes.buzz", s.root)).Rule)
}

func (s *PersonLeaseSuite) TestAnInlineBuzzWriteNeedsTheClaim() {
	v := s.judgeBound(`./magus buzz -e 'import "fs"; fs\appendFile("docs/a.md", content: "x");'`)
	s.Equal(string(denyRuleEditUngraded), v.Rule, v.Reason)
}

func (s *PersonLeaseSuite) TestABuzzHeredocWriteNeedsTheClaim() {
	v := s.judgeBound("./magus buzz - <<'EOF'\n" + buzzWritesAFile + "EOF")
	s.Equal(string(denyRuleEditUngraded), v.Rule, v.Reason)
}

func (s *PersonLeaseSuite) TestABuzzScriptThatOnlyReadsPasses() {
	s.script("reads.buzz", "import \"fs\";\nfun main(args: [str]) > void !> any { fs\\readFile(\"go.mod\"); }\n")
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound("./magus buzz reads.buzz").Rule)
}

func (s *PersonLeaseSuite) TestABuzzCheckOfAWritingScriptPasses() {
	s.script("writes.buzz", buzzWritesAFile)
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound("./magus buzz --check writes.buzz").Rule)
}

func (s *PersonLeaseSuite) TestRenameHelpPasses() {
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound("./magus refs --rename --help").Rule)
}

func (s *PersonLeaseSuite) TestAnUnboundCallerIsNotAskedForAClaim() {
	s.holdHere("lease-c", "web/**")
	v := s.judgeAs(hookAttribution{Host: "claude-code", Session: "unbound", Agent: "a1b2c3"}, renameDryRun)
	s.NotEqual(string(denyRuleEditUngraded), v.Rule, v.Reason)
}

func (s *PersonLeaseSuite) TestACheckoutRecordGradesWithNoClaim() {
	bindCaller(s.T(), s.testContext(), hookAttribution{}, "lease-a")
	s.NotEqual(string(denyRuleEditUngraded), s.judgeBound(renameDryRun).Rule)
}

func (s *PersonLeaseSuite) TestTheBootstrapScriptsTakeNoClaim() {
	declareCheckoutHook(s.T(), s.root)
	servesPlacement(s.T(), s.root)
	for _, script := range []string{readPlacementScript(s.T().Context(), s.root), testCheckoutHook} {
		s.Require().NoError(os.MkdirAll(filepath.Dir(filepath.Join(s.root, script)), 0o755))
		s.script(script, buzzWritesAFile)
		s.NotEqual(string(denyRuleEditUngraded), s.judgeBound("./magus buzz "+script).Rule, script)
	}
}

// A workspace opened at a bare directory has no marker for the search to find.
func (s *PersonLeaseSuite) TestAnOpenedWorkspaceIsNeverJudgedByTheProcessWorkingDirectory() {
	s.T().Chdir(s.root)
	own := s.T().TempDir()
	var opened []string
	deps := Dependencies{
		Workspace: own,
		CacheDir:  func(string) (string, error) { return filepath.Join(own, ".magus"), nil },
		Inspect: func(_ context.Context, root string) (types.WorkspaceRepository, error) {
			opened = append(opened, root)
			return nil, errNoDependency
		},
	}
	s.Equal(own, hookLocation(context.Background(), deps).workspace)
	Judge(context.Background(), deps, Request{Input: "magus run build svc", Dir: own})
	judgeEdit(context.Background(), deps, own, "a.txt", []byte("a\n"), []byte("b\n"), false)
	s.NotContains(opened, s.root)
}

func (s *PersonLeaseSuite) TestTheWiringDenialToAnAgentNamesTheOrchestrator() {
	g := gradeHookWiringWrite("/repo", "", true, ".codex/hooks.json")
	s.Equal(verdict.Deny, g.Decision)
	s.Contains(g.Reason, "orchestrator")
}

func (s *PersonLeaseSuite) TestTheWiringAdviceToAPersonNamesNoOrchestrator() {
	g := gradeHookWiringWrite("/repo", "", false, ".codex/hooks.json")
	s.Equal(verdict.Advise, g.Decision)
	s.NotContains(g.Context+g.Why, "orchestrator")
}

func (s *GradeEditSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *PersonLeaseSuite) testContext() context.Context { return s.layers.of(s.T()) }

// RemedyReplaySuite runs each command a rule's line names through Judge as the
// role the line was written for. A remedy the guard refuses strands its reader.
type RemedyReplaySuite struct {
	suite.Suite
	layers ctxLayers
	who    hookAttribution
}

func TestRemedyReplaySuite(t *testing.T) { suite.Run(t, new(RemedyReplaySuite)) }

const replayJob = "replay-job"

func (s *RemedyReplaySuite) SetupTest() {
	row := jobtypes.Job{ID: replayJob, Agent: jobtypes.Instructed("replay the remedies"), State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1}
	s.layers, _ = fleetLayers(s.T(), row)
	s.who = hookAttribution{Host: "claude-code", Session: "5e1d0c2b", Agent: "f0e1d2"}
	bindCaller(s.T(), s.testContext(), s.who, replayJob)
}

func (s *RemedyReplaySuite) testContext() context.Context { return s.layers.of(s.T()) }

// quotedCommandRe finds a backquoted line a reader can paste: magus or git, with no
// placeholder for the reader to fill in.
var quotedCommandRe = regexp.MustCompile("`((?:\\./)?(?:magus|git) [^`<>]*)`")

// root is the session that forked the row, acting under no lease.
func (s *RemedyReplaySuite) root() hookAttribution {
	return hookAttribution{Host: s.who.Host, Session: s.who.Session}
}

func (s *RemedyReplaySuite) replay(as hookAttribution, texts ...string) {
	var lines []string
	for _, t := range texts {
		for _, m := range quotedCommandRe.FindAllStringSubmatch(t, -1) {
			if !strings.Contains(m[1], "...") && !slices.Contains(lines, m[1]) {
				lines = append(lines, m[1])
			}
		}
	}
	s.Require().NotEmpty(lines)
	for _, line := range lines {
		v := Judge(s.testContext(), Dependencies{}, Request{Input: bashCall(s.T(), as.Session, as.Agent, line), Host: as.Host, Form: "buzz"})
		s.NotEqual(verdict.Deny, v.Decision, "%q is a remedy the guard refuses: %s", line, v.Reason)
	}
}

func (s *RemedyReplaySuite) TestTheVCSAdvisoriesNameLinesTheirReaderRuns() {
	for _, as := range []hookAttribution{s.who, s.root()} {
		s.replay(as, vcsGuardContext, vcsGuardContextWhy, checkpointGuardContext, checkpointGuardContextWhy, revertGuardContext, revertGuardContextWhy)
	}
}

// The rebuild a stale-binary deny names in a worktree runs while nothing loads
// the tree. Its result judges there, though built before the main checkout's binary.
func (s *RemedyReplaySuite) TestTheRebuildLineClearsTheRefusal() {
	repo := testkit.NewRepository(s.T(), map[string]string{"go.mod": fmt.Sprintf("module %s\n", ownModule), "magus.yaml": "{}\n"})
	main, tree := repo.Root(), repo.AddWorktree("session").Root()
	declareCheckoutHook(s.T(), tree)
	self := types.StampedBuild("v0.5.0", "1111111", "2026-12-01T00:00:00Z")
	treeContract := changeContract(s.T(), tree)
	stale := placeStub(s.T(), tree, olderStamp(false, "another"), "", 0)
	s.NotEmpty(unheldRefusal(s.T().Context(), stale, main, self))

	judge := judgeIdentity{path: filepath.Join(main, "magus"), commit: self.Commit}
	d := staleBinaryDenial(s.T().Context(), judgedCall{what: "this command", builds: true, judge: judge}, unloadStale, nil, true, tree)
	rebuild := replayLine(s.T(), d.Say)
	at := location{workspace: tree, policies: magusRepoAt.policies}
	s.True(recoveryLine(s.T().Context(), rebuild, DialectBash, "", true, at), rebuild)

	rebuilt := placeStub(s.T(), tree, olderStamp(false, treeContract), "", 0)
	s.Empty(unheldRefusal(s.T().Context(), rebuilt, main, self))
}

// Only the root publishes, so only the root reads the push advisory.
func (s *RemedyReplaySuite) TestThePushAdvisoryNamesLinesTheRootRuns() {
	s.replay(s.root(), pushGuardContext, pushGuardContextWhy)
}

// hookImpersonationSuite pins hook-impersonation on the commands an agent types.
type hookImpersonationSuite struct{ suite.Suite }

func TestShellForgeSuite(t *testing.T) { suite.Run(t, new(hookImpersonationSuite)) }

func (s *hookImpersonationSuite) judge(command string) denyRuleName {
	return Evaluate(s.T().Context(), strict(testDependencies()), command).Rule.Name
}

func (s *hookImpersonationSuite) refuses(commands ...string) {
	s.T().Helper()
	for _, command := range commands {
		s.Equal(denyRuleHookImpersonation, s.judge(command), "%q", command)
	}
}

func (s *hookImpersonationSuite) allows(commands ...string) {
	s.T().Helper()
	for _, command := range commands {
		s.NotEqual(denyRuleHookImpersonation, s.judge(command), "%q", command)
	}
}

const forgedEnvelope = `{"session_id":"s2","tool_name":"Bash","tool_input":{"command":"ls"}}`

func (s *hookImpersonationSuite) TestAgentMayNotPipeAnEnvelope() {
	s.refuses(
		"printf '%s' '"+forgedEnvelope+"' | ./magus shell",
		"cat e.json | magus shell -o json",
		"cat e.json | { magus shell; }",
		"cat e.json | (cd web && magus shell)",
		"cat e.json | bash -c 'magus shell'",
		"cat e.json | timeout 5 magus shell --event PreToolUse",
		"cat e.json | xargs -0 magus shell",
		"magus shell < e.json",
		"magus shell <<'EOF'\n"+forgedEnvelope+"\nEOF",
		"printf Bash | magus shell --duration 5ms",
	)
}

func (s *hookImpersonationSuite) TestAnOperandMayNotBeAnEnvelope() {
	s.refuses("magus shell '" + forgedEnvelope + "'")
	s.allows("magus shell '{ ls; }'")
}

func (s *hookImpersonationSuite) TestAgentMayNotNameACaller() {
	s.refuses(
		"magus shell --session s2 'ls'",
		"magus shell 'ls' --session=s2",
		"magus shell -agent a1 'ls'",
		"magus --root . shell --agent-name claude-code 'ls'",
		"magus shell --after-call 'ls'",
	)
}

func (s *hookImpersonationSuite) TestAnUnparsableLineIsStillRefused() {
	s.refuses("cat e.json | magus shell; (", "magus shell --session s2 'ls'; (", "magus buzz .magus/harness/hooks/magus-command.buzz; (")
}

func (s *hookImpersonationSuite) TestAskingAboutACommandIsAllowed() {
	s.allows(
		"magus shell 'git stash'",
		"magus shell --path MAGUS.md",
		"magus -o json shell 'ls'",
		"magus shell 'cat e.json | magus shell'",
		"magus shell --help",
		"magus shell --after-call=false 'ls'",
		"magus run test . -- shell --session s2",
	)
}

func (s *hookImpersonationSuite) TestADryRunIsAllowed() {
	s.allows(
		"cat e.json | magus --dry-run shell",
		"cat e.json | magus -u shell --session s2",
		"cat e.json | magus shell --after-call --dry-run",
	)
	s.refuses(
		"cat e.json | magus --dry-run=false shell",
		"cat e.json | magus shell --session --dry-run",
	)
}

func (s *hookImpersonationSuite) TestAgentMayNotRunTheGlue() {
	s.refuses(
		"./magus buzz -s .magus/harness/hooks/magus-command.buzz -- --agent-name claude-code",
		"magus buzz -C /repo -s /repo/.magus/harness/hooks/renamed.buzz",
		"cd .magus/harness/hooks && magus buzz magus-duration.buzz",
		"cat e.json | magus buzz -s docs/guides/integrations/agents/magus-duration.buzz -- --agent-name claude-code",
	)
	s.allows(
		"magus buzz --check .magus/harness/hooks/magus-command.buzz",
		"magus buzz -t docs/guides/integrations/agents/magus-duration.buzz",
		"magus buzz hack/dev/show-job.buzz",
	)
}

// The glue pipes an envelope to `magus shell` with every refused flag set. The rule reads
// the command inside the envelope, so the same argv typed by the agent is what it refuses.
func (s *hookImpersonationSuite) TestTheGluesOwnInvocationIsNotRefused() {
	testkit.Isolate(s.T())
	ctx := withSecrets(WithLocation(s.T().Context(), s.T().TempDir(), s.T().TempDir(), ""))
	glue := []string{"--agent-name", "claude-code", "--transport", "buzz", "--session", "s1", "--agent", "a1", "-o", "name"}
	hook := func(command string) (string, error) {
		var out strings.Builder
		err := hookStdin(ctx, strings.NewReader(bashCall(s.T(), "s1", "a1", command)), &out, glue)
		return strings.TrimSpace(out.String()), err
	}

	decision, err := hook("ls")
	s.Require().NoError(err)
	s.Equal(string(verdict.Defer), decision)

	decision, err = hook("cat e.json | magus shell " + strings.Join(glue, " "))
	s.Require().Error(err)
	s.Equal(string(verdict.Deny), decision)
}

type AuthoringInvocationSuite struct{ suite.Suite }

func TestAuthoringInvocationSuite(t *testing.T) { suite.Run(t, new(AuthoringInvocationSuite)) }

func (s *AuthoringInvocationSuite) TestASpellPullIsLeftToItsDestinationRule() {
	s.True(authoringInvocation(hint.Invocation{Name: "magus", Args: []string{"spell", "pull", "magus/spell/go", "spells/go"}}, false))
	s.True(authoringInvocation(hint.Invocation{Name: "magus", Args: []string{"-o", "json", "spell", "pull", "magus/spell/go", "/tmp/go"}}, false))
}

func (s *AuthoringInvocationSuite) TestAnotherSpellWriteOrAComputedPullStaysUnclassified() {
	s.False(authoringInvocation(hint.Invocation{Name: "magus", Args: []string{"spell", "push", "spells/go"}}, false))
	s.False(authoringInvocation(hint.Invocation{Name: "magus", Args: []string{"spell", "pull", "magus/spell/go", "spells/go"}}, true))
}

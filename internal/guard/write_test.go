package guard

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	codecjson "github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// fleetFixture stands up a workspace root and a lease ledger holding leases, and
// returns the context pinning both plus the root. Everything lands in temporary
// directories, so a guard test never reads or writes the checkout's real ledger.
func fleetFixture(t *testing.T, leases ...jobtypes.Job) (context.Context, string) {
	t.Helper()
	root, cacheDir := fixture.SeedLeases(t, leases...)
	location := location{cacheDir: cacheDir, workspace: root}
	return withSecrets(context.WithValue(t.Context(), locationKey{}, location)), root
}

// TestGradeLeasedWriteDenies pins the two denials and the fact each one must carry:
// the owning lease's id, its goal's first line, and a next step. A denial that only says
// no sends the agent around the guard, which is the failure the whole ledger design is
// built to avoid.
func TestGradeLeasedWriteDenies(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)

	t.Run("inside another live lease's write paths", func(t *testing.T) {
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "lease-a", "the denial must name the owner")
		assert.Contains(t, got.Reason, "own the ledger store", "the denial must carry the owner's goal")
		assert.NotContains(t, got.Reason, "acceptance:",
			"only the goal's FIRST line belongs in a denial; the criteria block would bury the next step")
		assert.Contains(t, got.Reason, "re-partition", "the denial must name a next step")
		assert.Contains(t, got.Reason, "lease-b", "the denial must say who magus thinks is writing")
	})

	t.Run("inside the acting lease's own deny paths", func(t *testing.T) {
		// Also pins the precedence: cmd/magus/gen is inside lease-b's write tree AND on its
		// deny list, and the more specific declaration is the one that decides.
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/gen/cli_flags.go"))
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "DENIED")
		assert.Contains(t, got.Reason, "lease-b")
		assert.Contains(t, got.Reason, "cmd/magus/gen/**", "the denial must quote the declaration it matched")
	})

	t.Run("outside the acting lease's own write paths", func(t *testing.T) {
		// Ground nobody else claims. The boundary the orchestrator handed out is still the
		// boundary, and a worker that widens its own is what the declaration exists to catch.
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "README.md"))
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "lease-b")
		assert.Contains(t, got.Reason, "README.md")
		assert.Contains(t, got.Reason, "paths.write", "the denial must name the field that decided it")
		assert.Contains(t, got.Reason, "cmd/magus/**", "the denial must list the write paths it was measured against")
	})

	t.Run("a read-only lease writing anywhere", func(t *testing.T) {
		leases := append(fixture.FleetLeases(), jobtypes.Job{
			ID:       "scout",
			Agent:    jobtypes.Instructed("inventory the guard rules"),
			ReadOnly: true,
			State:    jobtypes.StateRunning,
		})
		ctx, root := fleetFixture(t, leases...)
		got := gradeLeasedWrite(ctx, Dependencies{}, "scout", filepath.Join(root, "README.md"))
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "read_only", "the denial must name the field that decided it")
		assert.Contains(t, got.Reason, "scout")
		// Ahead of the registration rule: this row never registered, and being told to
		// checkpoint first would be a second refusal for one mistake.
		assert.NotContains(t, got.Reason, "checkpoint")
	})
}

// TestGradeLeasedWriteKnocksOnTheOwnersTreeRoot: a writer outside the owner's job tree
// can neither verify nor end the owner, so the denial names the root of the owner's tree
// and files one attention row for it, however often the write is retried.
func TestGradeLeasedWriteKnocksOnTheOwnersTreeRoot(t *testing.T) {
	leases := append(fixture.FleetLeases(), jobtypes.Job{ID: "orch", Agent: jobtypes.Instructed("plan"), ReadOnly: true, State: jobtypes.StateRunning, Registered: 1})
	leases[0].Parent = "orch"
	ctx, root := fleetFixture(t, leases...)
	for range 2 {
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "magus filed an attention row for orch, the root of lease lease-a's job tree")
		assert.NotContains(t, got.Reason, "job exit lease-a", "the writer cannot end a job outside its tree")
	}
	queue := heldAttention(t, root)
	require.Len(t, queue, 1)
	assert.Equal(t, "orch", queue[0].Lease)
	assert.Contains(t, queue[0].Message, "internal/ledger/store.go")
}

// heldAttention is the attention queue at root, where a knock on a holder's tree root lands.
func heldAttention(t *testing.T, root string) []sessions.AttentionRequest {
	t.Helper()
	dir, err := sessions.Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	return sessions.AttentionQueue(fold)
}

// TestGradeLeasedWritePasses covers the silences. Each is a case where the guard has
// no opinion, which is different from clearing the write: a later rule still gets to
// speak, and the empty Decision is what leaves room for it.
func TestGradeLeasedWritePasses(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)

	t.Run("inside the acting lease's own write paths", func(t *testing.T) {
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/agent.go")).Decision)
	})

	t.Run("a lease that declared no write paths", func(t *testing.T) {
		// An empty owned set is a boundary nobody wrote, not a boundary of size zero, so it
		// scopes nothing. read_only is what says a lease writes nothing on purpose.
		leases := fixture.FleetLeases()
		leases[1].Paths.Write, leases[1].Paths.Deny = nil, nil
		ctx, root := fleetFixture(t, leases...)
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "README.md")).Decision)
	})

	t.Run("outside the workspace", func(t *testing.T) {
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(t.TempDir(), "elsewhere.go")).Decision)
	})

	t.Run("un-enrolled on ground no lease claims", func(t *testing.T) {
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "README.md")).Decision)
	})
}

// TestGradeLeasedWriteIdleFleet is the zero-cost contract: with nothing to grade
// against, the guard reads the ledger and then says nothing, whatever the path.
func TestGradeLeasedWriteIdleFleet(t *testing.T) {
	t.Run("no ledger at all", func(t *testing.T) {
		ctx, root := fleetFixture(t)
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go")).Decision)
	})

	t.Run("every lease terminal", func(t *testing.T) {
		leases := fixture.FleetLeases()
		leases[0].State, leases[1].State = jobtypes.StatePass, jobtypes.StateNoReturn
		ctx, root := fleetFixture(t, leases...)
		// A finished lease has stopped competing for its paths, which is the rule
		// types.leaseOverlaps applies when it decides which pairs to report.
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go")).Decision)
	})

	t.Run("no state recorded", func(t *testing.T) {
		// The store stores a row naming no state as declared, so the legacy row an older
		// magus left is planted as the lines it wrote.
		ctx, root := fleetFixture(t)
		leases := fixture.FleetLeases()
		leases[0].State, leases[1].State = "", ""
		var body []byte
		for _, row := range leases {
			line, err := codecjson.Marshal(row)
			require.NoError(t, err)
			body = append(append(body, line...), '\n')
		}
		path, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: ctx.Value(locationKey{}).(location).cacheDir, Root: root}).Path()
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, body, 0o644))
		// Only a binary built on the base migrates the store, so this one is built at
		// the commit origin/main names.
		head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
		require.NoError(t, err)
		commit := strings.TrimSpace(string(head))
		require.NoError(t, exec.Command("git", "-C", root, "update-ref", "refs/remotes/origin/main", commit).Run())
		ctx = types.WithMagusBuild(ctx, types.MagusBuild{Version: "v0.0.0", Commit: commit, Source: types.BuildSourceStamp})
		graded := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
		assert.Empty(t, graded.Decision, "%+v", graded)
	})

	t.Run("no trail location", func(t *testing.T) {
		// Pinned to an EMPTY location rather than left unpinned: an unpinned context sends
		// hookLocation up from the CWD to this checkout's real cache dir, and the test
		// would then grade against whatever plan the developer is actually running.
		ctx := context.WithValue(t.Context(), locationKey{}, location{})
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", "internal/ledger/store.go").Decision)
	})
}

// TestGradeLeasedWriteMalformedDeclaration pins the fail-open being made VISIBLE. The
// matcher's error was discarded, so a declaration it could not read matched nothing: a
// deny path spelled with a stray bracket stopped denying and said so nowhere, which
// is the shape of failure this rule is least able to afford: a boundary that looks
// enforced and is not.
func TestGradeLeasedWriteMalformedDeclaration(t *testing.T) {
	t.Run("the acting lease's own deny list", func(t *testing.T) {
		leases := fixture.FleetLeases()
		leases[1].Paths.Deny = []string{"cmd/magus/[gen/**"}
		ctx, root := fleetFixture(t, leases...)
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/gen/cli_flags.go"))
		require.Equal(t, verdict.Advise, got.Decision, "an unreadable pattern says nothing about the write, only that nothing graded it")
		assert.Contains(t, got.Context, "cmd/magus/[gen/**", "the advisory must name the pattern to fix")
		assert.Contains(t, got.Context, "lease-b")
		assert.Contains(t, got.Why, "not being enforced")
	})

	t.Run("another lease's write paths", func(t *testing.T) {
		leases := fixture.FleetLeases()
		leases[0].Paths.Write = []string{"internal/[ledger/**"}
		ctx, root := fleetFixture(t, leases...)
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Advise, got.Decision)
		assert.Contains(t, got.Context, "lease-a")
	})

	t.Run("a valid entry still denies through an earlier malformed one", func(t *testing.T) {
		// The malformed pattern comes first, the valid glob that covers the write second.
		// Short-circuiting on the bad pattern downgraded this deny to an advisory: a valid
		// deny boundary must still hold when a sibling entry is unreadable.
		leases := fixture.FleetLeases()
		leases[1].Paths.Deny = []string{"cmd/magus/[gen/**", "cmd/magus/gen/**"}
		ctx, root := fleetFixture(t, leases...)
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/gen/cli_flags.go"))
		require.Equal(t, verdict.Deny, got.Decision, "the valid deny pattern must deny even though an earlier entry could not be read")
	})
}

// TestGradeLeasedWriteUnenrolled is the design principle's case: a writer magus cannot attribute
// is told what it is walking into and is never stopped. magus cannot tell "not part of the
// fleet" from "part of it and not saying so", and blocking a person in their own checkout
// is the wrong way to be wrong.
func TestGradeLeasedWriteUnenrolled(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	got := gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "internal/ledger/store.go"))
	require.Equal(t, verdict.Advise, got.Decision)
	assert.Contains(t, got.Context, "lease-a", "the advisory must name the lease already working there")
	assert.Contains(t, got.Why, "own the ledger store")
	assert.Contains(t, got.Why, "magus.lease", "the advisory must say how to enroll")
	assert.Contains(t, got.Why, "seatbelt", "the advisory must say why it is not a block")
}

// TestGradeLeasedWriteInvalidLeaseID pins the treated-as-absent contract. A typo'd id must
// not silently buy un-enrolled treatment: erroring would block the tool call over metadata,
// so the write is graded as naming no lease and the notice saying so comes from
// adviseInvalidLease, which hookCmd fires for BOTH kinds of call.
func TestGradeLeasedWriteInvalidLeaseID(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)

	t.Run("the notice itself is the id rule, not the write rule", func(t *testing.T) {
		assert.Contains(t, adviseInvalidLease("lease b!").Say, "not a valid lease id")
		assert.Contains(t, adviseInvalidLease("lease b!").Say, "magus.lease")
		assert.Contains(t, adviseInvalidLease(strings.Repeat("u", jobtypes.MaxIDLen+1)).Say, "not a valid lease id")
		assert.Empty(t, adviseInvalidLease("lease-a"))
		assert.Empty(t, adviseInvalidLease(""), "naming no lease is not a typo")
	})

	t.Run("on unclaimed ground the write rule has nothing to say", func(t *testing.T) {
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease b!", filepath.Join(root, "README.md"))
		assert.Empty(t, got.Decision)
	})

	t.Run("on owned ground it advises rather than denying", func(t *testing.T) {
		// The id is unusable, so the write is graded as un-enrolled, and an un-enrolled
		// write is never denied, even on another lease's ground.
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease b!", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Advise, got.Decision)
		assert.Contains(t, got.Context, "lease-a")
	})

	t.Run("a valid id nobody declared is un-enrolled, not denied", func(t *testing.T) {
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-z", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Advise, got.Decision)
		assert.Contains(t, got.Context, "lease-a")
		assert.NotContains(t, got.Context, "not a valid lease id")
	})
}

// TestGradeLeasedWriteCorruptLedger is the fail-open case. A guard that blocked on a
// file it cannot parse would take the whole fleet down with one bad write; it says so
// instead, because a boundary that silently stopped being checked looks exactly like a
// fleet nobody declared.
func TestGradeLeasedWriteCorruptLedger(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	path, err := fleetLedger(t, ctx).Path()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))

	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
	assert.NotEqual(t, verdict.Deny, got.Decision, "a job store magus cannot read must never block an edit")
	require.Equal(t, verdict.Advise, got.Decision)
	assert.Contains(t, got.Context, "could not be read")
	assert.Contains(t, got.Context, `magus\workspace().putJob`, "the advisory must name the tool that re-declares the plan")
}

func TestGradeLeasedWriteSaysAnUnresolvedCache(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), nil, 0o644))
	deps := Dependencies{CacheDir: func(string) (string, error) { return "", fmt.Errorf("no state dir") }}

	got := gradeLeasedWrite(context.Background(), deps, "lease-b", filepath.Join(root, "store.go"))
	require.Equal(t, verdict.Advise, got.Decision)
	assert.Contains(t, got.Context, "no lease boundary was checked")
	assert.Contains(t, got.Context, "no state dir")
}

func TestGradeLeasedWriteOutsideEveryWorkspaceSaysNothing(t *testing.T) {
	deps := Dependencies{CacheDir: func(string) (string, error) { return "", fmt.Errorf("no state dir") }}

	assert.Equal(t, writeGrade{}, adviseUnresolvedCache(deps, filepath.Join(string(filepath.Separator), "nowhere", "store.go")))
}

// TestDeclarationCovering pins the glob vocabulary a denial rests on. The precision matters
// more here than in types.pathsIntersect, which over-reports on purpose: this answer blocks
// a write, and a guard that blocks legitimate edits is one agents learn to route around.
func TestDeclarationCovering(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		decl, rel string
		want      bool
	}{
		{"internal/ledger", "internal/ledger/store.go", true},
		{"internal/ledger/**", "internal/ledger/sub/store.go", true},
		{"internal/ledger/*.go", "internal/ledger/store.go", true},
		{"internal/ledger/*.go", "internal/ledger/sub/store.go", false},
		{"cmd/magus/agent.go", "cmd/magus/agent.go", true},
		{"cmd/magus/agent.go", "cmd/magus/agent_test.go", false},
		{"internal/ledger", "internal/ledgerkeeper/store.go", false},
		{"console/src/**/*.ts", "console/src/a/b.ts", true},
		// The case types.pathsIntersect deliberately gets "wrong": two leases splitting one
		// directory by extension do NOT collide, and truncating both to "console/src" would
		// deny an edit nobody is competing for.
		{"console/src/**/*.css", "console/src/a/b.ts", false},
		{"**/*.go", "internal/ledger/store.go", true},
		{"", "internal/ledger/store.go", false},
		{"   ", "internal/ledger/store.go", false},
		{".", "internal/ledger/store.go", false},
		{"/", "internal/ledger/store.go", false},
	} {
		t.Run(fmt.Sprintf("%s vs %s", tt.decl, tt.rel), func(t *testing.T) {
			_, got, err := declarationCovering([]string{tt.decl}, tt.rel)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("returns the declaration it matched, verbatim", func(t *testing.T) {
		decl, ok, err := declarationCovering([]string{"docs/**", "internal/ledger/**"}, "internal/ledger/store.go")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "internal/ledger/**", decl, "a denial quotes the declaration as the orchestrator wrote it")
	})

	// A pattern the matcher rejects used to be swallowed and read as "no declaration
	// covers this path", so a deny entry with a stray bracket silently stopped
	// denying while the rule still looked enforced.
	t.Run("a malformed pattern is reported, not silently unmatched", func(t *testing.T) {
		_, ok, err := declarationCovering([]string{"internal/[ledger"}, "internal/ledger/store.go")
		require.Error(t, err)
		assert.False(t, ok)
		assert.Contains(t, err.Error(), "internal/[ledger", "the advisory has to name the pattern to fix")
	})
}

// A deny path naming one declaration denies the edits that change it and no others.
// Observed: a job denied `knowledge.go#loadKnowledgeAgentContacts` had every edit to
// knowledge.go denied, a doc comment in another function included.
func TestGradeLeasedEditDeniedDeclaration(t *testing.T) {
	denier := claimLease("denier", "run.go", "notes.txt")
	denier.Paths.Deny = []string{"run.go#A", "notes.txt#Intro"}
	ctx, root := claimFixture(t, denier)
	run := filepath.Join(root, "run.go")
	notes := filepath.Join(root, "notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("Intro\nhello\n"), 0o644))
	edit := func(oldText, newText string) writeFields { return writeFields{OldText: oldText, NewText: newText} }

	for _, tc := range []struct {
		name   string
		path   string
		fields writeFields
		want   string // "" passes; otherwise a fragment of the deny reason
	}{
		{name: "another declaration", path: run, fields: edit("b()", "b2()")},
		{name: "above the first declaration", path: run, fields: edit("package run\n", "package run\n\nimport \"fmt\"\n")},
		{name: "a whole-file write leaving the declaration alone", path: run, fields: writeFields{Content: strings.Replace(claimedGo, "c()", "c2()", 1)}},
		{name: "the named declaration", path: run, fields: edit("a()", "a2()"), want: `this edit changes func A() { in run.go, which your lease denier declared DENIED as "run.go#A"`},
		{name: "every edit of a sequence is placed", path: run, fields: writeFields{Edits: []textEdit{
			{OldText: "b()", NewText: "b2()"}, {OldText: "a()", NewText: "a2()"},
		}}, want: `declared DENIED as "run.go#A"`},
		{name: "a whole-file write changing the declaration", path: run, fields: writeFields{Content: strings.Replace(claimedGo, "a()", "a2()", 1)}, want: `declared DENIED as "run.go#A"`},
		{name: "deleting the declaration", path: run, fields: edit("func A() {\n\ta()\n}\n\n", ""), want: `declared DENIED as "run.go#A"`},
		{name: "an edit that does not apply is denied whole", path: run, fields: edit("absent()", "x()"), want: "could not be placed in a declaration"},
		{name: "a write with no payload is denied whole", path: run, want: `declared "run.go#A" DENIED`},
		{name: "a file no diff driver reads is denied whole", path: notes, fields: edit("hello", "bye"), want: `declared "notes.txt#Intro" DENIED`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gradeLeasedEdit(ctx, Dependencies{}, "denier", tc.path, tc.fields)
			if tc.want == "" {
				assert.Empty(t, got.Decision, got.Reason)
				return
			}
			require.Equal(t, verdict.Deny, got.Decision)
			assert.Contains(t, got.Reason, tc.want)
		})
	}
}

// A deny path naming a file or a pattern still denies every edit to what it covers, and so
// does a declaration of a pattern, which names no one file to read a declaration from.
func TestGradeLeasedEditWholeFileDeny(t *testing.T) {
	for _, deny := range []string{"run.go", "*.go", "**", "*.go#A"} {
		t.Run(deny, func(t *testing.T) {
			denier := claimLease("denier", "run.go")
			denier.Paths.Deny = []string{deny}
			ctx, root := claimFixture(t, denier)
			got := gradeLeasedEdit(ctx, Dependencies{}, "denier", filepath.Join(root, "run.go"), writeFields{OldText: "b()", NewText: "b2()"})
			require.Equal(t, verdict.Deny, got.Decision)
			assert.Contains(t, got.Reason, "is covered by "+strconv.Quote(deny))
		})
	}
}

// A path the lease deletes is never edited, and never claimed under write on the way;
// the job holds it only to remove it.
func TestGradeLeasedEditUnderARemoveEntry(t *testing.T) {
	remover := claimLease("remover", "keep.go")
	remover.Paths.Remove = []string{"gone"}
	ctx, root := claimFixture(t, remover)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "gone"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "gone", "a.go"), []byte("package gone\n"), 0o644))

	got := gradeLeasedEdit(ctx, Dependencies{}, "remover", filepath.Join(root, "gone", "a.go"), writeFields{OldText: "gone", NewText: "kept"})

	require.Equal(t, verdict.Deny, got.Decision)
	assert.Contains(t, got.Reason, "gone/a.go is held for removal: move it out or remove it, or claim it under write")
	assert.NotContains(t, got.Reason, "claimed")
}

// A removal under paths.remove passes without a claim under write. Another lease's
// removal entry stays that lease's.
func TestGradeLeasedRemovalUnderARemoveEntry(t *testing.T) {
	remover := claimLease("remover", "keep.go")
	remover.Paths.Remove = []string{"gone"}
	other := claimLease("other")
	other.Paths.Remove = []string{"theirs"}
	ctx, root := claimFixture(t, remover, other)
	removal := std.WithRemoval(ctx)

	assert.Empty(t, gradeLeasedEdit(removal, Dependencies{}, "remover", filepath.Join(root, "gone", "a.go"), writeFields{}).Decision)

	got := gradeLeasedEdit(removal, Dependencies{}, "remover", filepath.Join(root, "theirs", "a.go"), writeFields{})
	require.Equal(t, verdict.Deny, got.Decision)
	assert.Contains(t, got.Reason, "theirs/a.go is owned by lease other")
}

// A declaration claim is graded per declaration only for a writer whose own write paths
// claim declarations of the same file. A writer holding the file whole may edit the claimed
// declaration: fork reports that pair as an overlap, and sequencing it is the plan's. A
// writer claiming none of the file meets the claim at the path level, as owning the file.
func TestGradeLeasedEditAgainstAnotherJobsDeclarationClaim(t *testing.T) {
	stray := claimLease("stray")
	ctx, root := claimFixture(t, claimLease("whole", "run.go"), stray)
	run := filepath.Join(root, "run.go")
	edit := func(oldText, newText string) writeFields { return writeFields{OldText: oldText, NewText: newText} }

	assert.Empty(t, gradeLeasedEdit(ctx, Dependencies{}, "whole", run, edit("c()", "c2()")).Decision)
	assert.Empty(t, gradeLeasedEdit(ctx, Dependencies{}, "whole", run, edit("a()", "a2()")).Decision,
		"a whole-file holder is not graded against own-a's run.go#A")

	for _, fields := range []writeFields{edit("c()", "c2()"), edit("a()", "a2()")} {
		got := gradeLeasedEdit(ctx, Dependencies{}, "stray", run, fields)
		require.Equal(t, verdict.Deny, got.Decision)
		assert.Contains(t, got.Reason, "run.go is outside the paths lease stray was given (none), and lease own-a claims A in it")
		assert.NotContains(t, got.Reason, "is owned by lease")
	}
}

// The lease-id shape itself is pinned in internal/trail's TestValidLeaseID; the guard's
// treated-as-absent behavior for a bad id is pinned by TestGradeLeasedWriteInvalidLeaseID.

// TestAdviseInstructionWrite pins the nudge to the two cross-host instruction files and
// to a wording that says what the file costs without telling the reader not to write it:
// host instructions belong exactly where they are being written.
func TestAdviseInstructionWrite(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"AGENTS.md", "CLAUDE.md", "claude.md", "/repo/nested/AGENTS.md", "  AGENTS.md  "} {
		got := adviseInstructionWrite(path)
		require.NotEmpty(t, got.Say, "expected an advisory for %q", path)
		assert.Contains(t, got.Say, "every session", "the advisory names the cost")
		assert.Contains(t, got.Why, "magus doctor", "and the tool whose output makes a sentence here redundant")
	}
	for _, path := range []string{"", "README.md", "MAGUS.md", "docs/agents.md.tmpl", "agents.mdx"} {
		assert.Empty(t, adviseInstructionWrite(path), "no advisory belongs on %q", path)
	}
}

// TestDenyNotesWrite covers the only deny among the file-write rules. The negative cases matter
// more than the positive one: this rule blocks work, so it must be silent in every
// workspace that did not opt in by DECLARING a store.
func TestDenyNotesWrite(t *testing.T) {
	root := t.TempDir()
	// A workspace workspace.FindRoot can resolve, so the rule reaches its real decision
	// rather than bailing out on a missing workspace and passing for the wrong reason.
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("// scratch\n"), 0o644))
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(root))
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	// Nothing declared: the feature is off, so nothing is judged and nothing is guessed.
	for _, path := range []string{"notes/a.md", filepath.Join(root, "notes", "a.md"), "internal/foo.go"} {
		assert.Empty(t, denyNotesWrite(t.Context(), Dependencies{}, path),
			"with no declared store, %q must pass - a deny fired on a guess blocks work in a workspace that never opted in", path)
	}

	deps := Dependencies{NotesShared: "notes"}
	// The store must exist to be defended; see TestDenyNotesWriteRequiresTheStoreToExist.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "notes", "nested"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "team", "notes"), 0o755))

	for _, path := range []string{"notes/a.md", "./notes/a.md", filepath.Join(root, "notes", "a.md"), "  notes/nested/b.md  "} {
		reason := denyNotesWrite(t.Context(), deps, path)
		require.NotEmpty(t, reason, "expected a deny for %q", path)
		assert.Contains(t, reason, "NOTES store", "the reason names what was blocked")
		assert.Contains(t, reason, "magus notes edit", "and says how a person writes it instead")
	}

	// A path outside the declared store is untouched, including one that merely looks
	// like it (notes-archive shares the prefix but is a different directory).
	for _, path := range []string{"internal/foo.go", "docs/notes.md", "notes-archive/a.md", "../outside/a.md"} {
		assert.Empty(t, denyNotesWrite(t.Context(), deps, path), "%q is not in the declared store", path)
	}

	// The exclusion follows the declaration, not the name.
	wide := Dependencies{NotesShared: "team/notes"}
	assert.Empty(t, denyNotesWrite(t.Context(), wide, "notes/a.md"), "a different directory named notes is not the store")
	assert.NotEmpty(t, denyNotesWrite(t.Context(), wide, "team/notes/a.md"))
}

// TestDenyNotesWriteRequiresTheStoreToExist closes the hole a user-global config opens.
// magus reads config from an explicit --config path or $XDG_CONFIG_HOME before the
// workspace, so one global `knowledge.notes.path` would declare a store in every
// workspace. A declaration nobody acted on must defend nothing.
// TestDenyNotesWriteIgnoresAForeignDeclaration: the merged config carries settings from
// outside this repo (user-global, an explicit --config anywhere on disk), so a `notes.shared`
// set once on a machine is "declared" in every workspace on it. Acting on that alone would
// deny writes in repositories that never adopted the policy, so a declaration this repo did
// not make is backed by the on-disk store or it defends nothing.
func TestDenyNotesWriteIgnoresAForeignDeclaration(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("// scratch\n"), 0o644))
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(root))
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	deps := Dependencies{NotesShared: "notes"}

	// No magus.yaml here, so the declaration can only have come from elsewhere on the
	// machine. This repo never opted in.
	assert.Empty(t, denyNotesWrite(t.Context(), deps, "notes/a.md"),
		"a declaration this repo did not make must not deny writes in it")

	require.NoError(t, os.MkdirAll(filepath.Join(root, "notes"), 0o755))
	assert.NotEmpty(t, denyNotesWrite(t.Context(), deps, "notes/a.md"),
		"a store that exists on disk is defended whoever declared it")
}

// TestDenyNotesWriteDefendsAnEmptyDeclaredStore is the regression guard for the hole that
// dogfooding found on 2026-08-13: with the key declared and no note yet written, a direct
// file write to notes/<name>.md PASSED.
//
// The gate was "the directory exists", on the reasoning that a person creates the store by
// writing the first note, so an agent could never bring it into being. The reverse held.
// An agent could author the store's FIRST note (the single entry with nothing beside it to
// look wrong against), and the deny would switch on immediately afterwards, defending the
// forgery it had just let through. The opt-in is the committed key, not the directory.
func TestDenyNotesWriteDefendsAnEmptyDeclaredStore(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("// scratch\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"),
		[]byte("knowledge:\n  notes:\n    shared: notes\n"), 0o644))
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(root))
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	deps := Dependencies{NotesShared: "notes"}

	require.NoDirExists(t, filepath.Join(root, "notes"), "the store has no files yet - that is the case under test")
	assert.NotEmpty(t, denyNotesWrite(t.Context(), deps, "notes/first.md"),
		"a repo that committed the key is defended before its first note exists, or an agent writes that first note")
	assert.NotEmpty(t, denyNotesWrite(t.Context(), deps, filepath.Join(root, "notes", "nested", "deep.md")))

	// Still scoped: declaring a notes store does not defend the rest of the repo.
	assert.Empty(t, denyNotesWrite(t.Context(), deps, "internal/foo.go"))
}

// TestGuardDeniesAuthoringANote closes the gap the path rule cannot see: these verbs
// author through a COMMAND, so denyNotesWrite's file-write rule never meets them.
func TestGuardDeniesAuthoringANote(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"magus notes edit team-conventions",
		"printf 'prose' | magus notes edit team-conventions --anchor project:.",
		"cat body.md | ./magus notes edit foo",
		// A GLOBAL FLAG between the program and the verb. magus accepts these ahead of
		// the subcommand, so requiring `notes` immediately after `magus` left the rule
		// with a one-word bypass.
		"magus --root . notes edit team-conventions",
		"magus -o json notes edit foo",
		// A line the parser cannot read still falls back to the pattern.
		"magus notes edit foo && (",
		// `capture` defaults to the PRIVATE store, which denyNotesWrite never resolves.
		"magus notes capture",
		"magus notes capture --shared --title x",
		"./magus --root . notes capture",
		"magus notes capture && (",
	} {
		v := Evaluate(t.Context(), testDependencies(), cmd)
		assert.NotEmpty(t, v.Deny, "expected a deny for %q", cmd)
		assert.Equal(t, denyRule{Name: denyRuleNotesAuthor}, v.Rule, "%q must deny as the notes rule", cmd)
	}
	// Tokens after `--` go to the spell's tool, not to magus.
	assert.Empty(t, Evaluate(t.Context(), testDependencies(), "magus run go::go-test . -- notes capture").Deny)
	// Reading is untouched: the boundary is on authorship, not on access.
	for _, cmd := range []string{"magus notes ls", "magus notes get foo", "magus notes verify"} {
		assert.Empty(t, Evaluate(t.Context(), testDependencies(), cmd).Deny, "%q only reads", cmd)
	}
}

// fleetLedger reopens the ledger the guard just graded against, resolved exactly the way the guard
// resolves it, so these assertions read the same store the code under test wrote.
func fleetLedger(t *testing.T, ctx context.Context) *jobs.Store {
	t.Helper()
	loc := hookLocation(ctx, Dependencies{})
	return jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: loc.cacheDir, Root: loc.workspace})
}

func unattributedWrites(t *testing.T, store *jobs.Store, id string) []jobtypes.UnattributedWrite {
	t.Helper()
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	for _, r := range rows {
		if r.ID == id {
			return r.Unattributed
		}
	}
	return nil
}

func TestGradeEntryRefusesWhenConsumptionCannotBeRecorded(t *testing.T) {
	ctx, _ := fleetFixture(t)
	owner := jobtypes.Job{
		ID:      "missing-owner",
		Entries: []jobtypes.Entry{{Path: "file.go", At: 1}},
	}
	g, covered := gradeEntry(ctx, Dependencies{}, hookLocation(ctx, Dependencies{}), owner, "file.go")

	require.True(t, covered)
	assert.Equal(t, verdict.Deny, g.Decision)
	assert.Contains(t, g.Reason, "lease missing-owner's entry for file.go could not be spent")
	assert.Contains(t, g.Reason, "nothing was written. Retry the write", "the denial must name a next step")
}

// TestGradeEntryRefusesALeaseThatEndedSinceItWasRead pins the race between reading the
// owner's row and spending its entry: the row says running, the store says it passed.
func TestGradeEntryRefusesALeaseThatEndedSinceItWasRead(t *testing.T) {
	entries := []jobtypes.Entry{{Path: "internal/ledger/store.go", At: 1}}
	ended := fixture.FleetLeases()[0]
	ended.State, ended.Entries = jobtypes.StatePass, entries
	ctx, _ := fleetFixture(t, ended)
	read := ended
	read.State = jobtypes.StateRunning

	g, covered := gradeEntry(ctx, Dependencies{}, hookLocation(ctx, Dependencies{}), read, "internal/ledger/store.go")

	require.True(t, covered)
	assert.Equal(t, verdict.Deny, g.Decision)
	assert.Contains(t, g.Reason, `lease "lease-a" is pass`)
	assert.Contains(t, g.Reason, "Retry the write to grade it against the lease as it stands now")
}

// TestGradeLeasedWriteRecordsWhatItAdvisedAbout is the half the advisory was missing.
//
// Telling the WRITER to coordinate left the lease whose file moved as the only party never
// informed, and it is the one holding a now-stale read. The record is what lets it find out by
// asking rather than by being told.
func TestGradeLeasedWriteRecordsWhatItAdvisedAbout(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	owned := filepath.Join(root, "internal/ledger/store.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(owned), 0o755))
	require.NoError(t, os.WriteFile(owned, []byte("package ledger // edited by hand\n"), 0o644))

	store := fleetLedger(t, ctx)
	preview, cancel := withDryRunDeadline(ctx)
	t.Cleanup(cancel)
	got := gradeLeasedEdit(preview, Dependencies{}, "", owned, writeFields{})
	require.Equal(t, verdict.Advise, got.Decision)
	require.Empty(t, unattributedWrites(t, store, "lease-a"))

	got = gradeLeasedWrite(ctx, Dependencies{}, "", owned)
	require.Equal(t, verdict.Advise, got.Decision)

	recorded := unattributedWrites(t, store, "lease-a")
	require.Len(t, recorded, 1, "the owner is told what moved under it")
	assert.Equal(t, "internal/ledger/store.go", recorded[0].Path)
	assert.NotEmpty(t, recorded[0].Digest)
	assert.NotEqual(t, jobtypes.DigestAbsent, recorded[0].Digest,
		"a digest of nothing gives the owner nothing to compare against")
	assert.NotZero(t, recorded[0].At)

	// The controls. Without these the test would pass against a guard that recorded on every
	// write, which would fill the ledger with a lease's own ordinary work.
	t.Run("a lease writing its own owned path is not an intrusion", func(t *testing.T) {
		ctx, root := fleetFixture(t, fixture.FleetLeases()...)
		mine := filepath.Join(root, "internal/ledger/store.go")
		require.NoError(t, os.MkdirAll(filepath.Dir(mine), 0o755))
		require.NoError(t, os.WriteFile(mine, []byte("package ledger\n"), 0o644))

		gradeLeasedWrite(ctx, Dependencies{}, "lease-a", mine)

		assert.Empty(t, unattributedWrites(t, fleetLedger(t, ctx), "lease-a"))
	})

	t.Run("unclaimed ground records nothing", func(t *testing.T) {
		ctx, root := fleetFixture(t, fixture.FleetLeases()...)
		loose := filepath.Join(root, "README.md")
		require.NoError(t, os.WriteFile(loose, []byte("# readme\n"), 0o644))

		gradeLeasedWrite(ctx, Dependencies{}, "", loose)

		store := fleetLedger(t, ctx)
		assert.Empty(t, unattributedWrites(t, store, "lease-a"))
		assert.Empty(t, unattributedWrites(t, store, "lease-b"))
	})
}

// TestGradeLeasedWriteRequiresACheckpoint is the rule that turns a skill into a guarantee.
//
// The instruction to checkpoint before working lived only in a skill, which an agent can skip;
// and the record it was meant to leave is missing exactly when somebody needs to recover from it.
// This is the enforcement point, and it is a deny because an advisory is the same pinky promise
// with better wording.
func TestGradeLeasedWriteRequiresACheckpoint(t *testing.T) {
	unregistered := func() []jobtypes.Job {
		fleet := fixture.FleetLeases()
		fleet[1].Registered = 0
		fleet[1].ReportedBase = ""
		fleet[1].BaseVerdict = jobtypes.BaseUnknown
		return fleet
	}

	t.Run("an unregistered lease is denied even inside its own paths", func(t *testing.T) {
		ctx, root := fleetFixture(t, unregistered()...)

		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/diff.go"))

		require.Equal(t, verdict.Deny, got.Decision, "owning the path is not enough; the base has to be on record")
		assert.Contains(t, got.Reason, "magus vcs checkpoint", "the denial must name the base it records")
		assert.Contains(t, got.Reason, "magus job exec lease-b", "and the command that records it")
		assert.Contains(t, got.Reason, "lease-b")
	})

	t.Run("a registered lease writes its own paths freely", func(t *testing.T) {
		// The positive control. Without it this would pass against a guard that denied everything.
		ctx, root := fleetFixture(t, fixture.FleetLeases()...)

		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/diff.go"))

		assert.Empty(t, got.Decision)
	})

	t.Run("a human is never subject to it", func(t *testing.T) {
		// An un-enrolled writer never reaches this rule: magus cannot tell "not in the fleet" from
		// "in it and not saying so", and blocking a person in their own checkout is the one
		// failure the guard must not have.
		ctx, root := fleetFixture(t, unregistered()...)

		got := gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "cmd/magus/diff.go"))

		assert.NotEqual(t, verdict.Deny, got.Decision)
	})
}

// A worker that registered on a base other than the one it was handed is ADVISED, not blocked: an
// orchestrator may have rebased the plan deliberately, and magus cannot tell that from a worker
// that wandered. What it refuses is letting the divergence stay silent until the merge finds it.
func TestGradeLeasedWriteFlagsADivergedBase(t *testing.T) {
	fleet := fixture.FleetLeases()
	fleet[1].ReportedBase = "rev-somewhere-else"
	fleet[1].BaseVerdict = jobtypes.BaseDiverged
	ctx, root := fleetFixture(t, fleet...)

	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/diff.go"))

	require.Equal(t, verdict.Advise, got.Decision, "a deliberate rebase must not be blocked")
	assert.Contains(t, got.Context, "rev-somewhere-else")
	assert.Contains(t, got.Context, "rev-a", "the advisory names both bases so the reader can tell which moved")

	// The verdict was recorded at registration; the checkout's revision now is what the
	// advisory reads, so a worker that switched onto its checkpoint since is not advised.
	on := func(revision string) Dependencies {
		return Dependencies{Revision: func(context.Context, string, string) string { return revision }}
	}
	assert.Empty(t, gradeLeasedWrite(ctx, on(fleet[1].Checkpoint), "lease-b", filepath.Join(root, "cmd/magus/diff.go")).Decision,
		"a checkout on its checkpoint")
	moved := gradeLeasedWrite(ctx, on("rev-third"), "lease-b", filepath.Join(root, "cmd/magus/diff.go"))
	require.Equal(t, verdict.Advise, moved.Decision, "a checkout still off its checkpoint")
	assert.Contains(t, moved.Context, "landed on rev-third, not its checkpoint rev-a", "names where the checkout is now")
}

// TestAdviseUnleasedWorker is the teaching case for a fleet running unrecorded: a process
// that claims a spawner, names no lease, and writes into a workspace whose ledger holds no
// live row to grade it against. Nothing records who owns which paths, so a collision is
// invisible until somebody reads the diff.
func TestAdviseUnleasedWorker(t *testing.T) {
	// A well-formed W3C traceparent: version, trace id, parent span id, flags.
	const spawned = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	t.Run("spawn ancestry and no lease advises", func(t *testing.T) {
		ctx, root := fleetFixture(t)
		t.Setenv(recorder.EnvTraceparent, spawned)
		got := gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "internal/thing/x.go"))

		require.Equal(t, writeGrade{Decision: verdict.Advise, Context: got.Context, Why: got.Why, Kind: advisoryUnleasedWrite}, got,
			"the spawn chain is a claim, so it may teach and may never block; a standing fact, so it is held to one firing per session")
		assert.Contains(t, got.Context, `magus\workspace().putJob`, "the advisory must name the tool that declares the plan")
		assert.Contains(t, got.Context, envHookLease, "and the channel a worker enrolls over")
	})

	t.Run("no ancestry stays silent", func(t *testing.T) {
		ctx, root := fleetFixture(t)
		t.Setenv(recorder.EnvTraceparent, "")
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "internal/thing/x.go")).Decision,
			"a run carrying no trace context IS a person, and a person editing their own checkout is owed silence")
	})

	t.Run("a malformed claim stays silent", func(t *testing.T) {
		// Dropped rather than salvaged, which is recorder.SpawnFromEnv's contract. A value that
		// does not parse claims nothing, so there is no worker here to teach.
		ctx, root := fleetFixture(t)
		t.Setenv(recorder.EnvTraceparent, "not-a-traceparent")
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "internal/thing/x.go")).Decision)
	})

	t.Run("an enrolled worker stays silent", func(t *testing.T) {
		ctx, root := fleetFixture(t)
		t.Setenv(recorder.EnvTraceparent, spawned)
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-a", filepath.Join(root, "internal/thing/x.go")).Decision,
			"naming a lease is the whole thing being asked for")
	})

	t.Run("a live ledger grades instead", func(t *testing.T) {
		// The rule fills a silence and never competes: with live rows on record the existing
		// grading answers, and this advisory is not reached at all.
		ctx, root := fleetFixture(t, fixture.FleetLeases()...)
		t.Setenv(recorder.EnvTraceparent, spawned)
		got := gradeLeasedWrite(ctx, Dependencies{}, "", filepath.Join(root, "internal/ledger/store.go"))
		require.Equal(t, verdict.Advise, got.Decision)
		assert.Contains(t, got.Context, "lease-a", "the collision report is the more specific answer")
	})
}

// magusTreeFixture makes the working directory look like a checkout of magus's own
// sources, which is the gate the two rules below are scoped by.
func magusTreeFixture(t *testing.T) string {
	t.Helper()
	root := inWorkspace(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), nil, 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd", "magus"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "agent"), 0o755))
	return root
}

// TestAdviseAgentSourceWrite: an edit to what agents are TAUGHT routes through the method
// that maintains it, because both ways to get it wrong here are silent.
func TestAdviseAgentSourceWrite(t *testing.T) {
	magusTreeFixture(t)

	for _, rel := range []string{
		"internal/agent/skills/magus-run/SKILL.md",
		"internal/handler/mcp/registry.go",
		"internal/hint/mcp_tool.go",
		"internal/hint/cli_command.go",
	} {
		got := adviseAgentSourceWrite(".", rel)
		assert.Contains(t, got.Say, "magus-skill-authoring", rel)
		assert.Contains(t, got.Why, "a passage lands in one form, both, or neither", rel)
	}

	assert.Empty(t, adviseAgentSourceWrite(".", "internal/handler/mcp/diff.go"), "one handler is not the registry")
	assert.Empty(t, adviseAgentSourceWrite(".", "internal/agent/catalog.go"))
	assert.Empty(t, adviseAgentSourceWrite(".", "cmd/magus/agent.go"))
}

// TestAdviseDescriptorWrite: the generator INPUT, not the generated output. The first is
// the omitted edit, the second is the wasted one, and adviseGeneratedWrite already has the
// second.
func TestAdviseDescriptorWrite(t *testing.T) {
	magusTreeFixture(t)

	for _, rel := range []string{"proto/magus/v1/run.proto", "std/fs.go"} {
		got := adviseDescriptorWrite(".", rel).Say
		assert.Contains(t, got, "SAME commit", rel)
		assert.Contains(t, got, "magus run generate .", rel)
	}

	assert.Empty(t, adviseDescriptorWrite(".", "std/fs_test.go"), "a test beside a descriptor feeds no generator")
	assert.Empty(t, adviseDescriptorWrite(".", "std/http/client.go"), "a subdirectory is a module's implementation, not its API")
	assert.Empty(t, adviseDescriptorWrite(".", "proto/README.md"))
	assert.Empty(t, adviseDescriptorWrite(".", "internal/cache/cache.go"))
}

// Both rules name paths and a target belonging to magus's OWN checkout, which a shipped
// verdict may not normally do. The gate is what makes that legitimate, so it is the part
// worth pinning: in anybody else's workspace neither rule can fire at all.
func TestMagusOwnSourceTreeGatesTheRepoScopedRules(t *testing.T) {
	inWorkspace(t) // an ordinary workspace: no magusfile, no cmd/magus
	assert.Empty(t, adviseAgentSourceWrite(".", "internal/agent/skills/magus-run/SKILL.md"))
	assert.Empty(t, adviseDescriptorWrite(".", "std/fs.go"))
	assert.Empty(t, adviseDescriptorWrite(".", "proto/magus/v1/run.proto"))
}

// The host sends an ABSOLUTE path, and this repository is routinely checked out under
// .claude/worktrees/<name>. Matching the absolute form is how adviseNewSourceDir once
// shipped inert with a green suite; both rules here resolve relative first for that reason.
func TestRepoScopedRulesHandleTheAbsolutePathTheHostSends(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, ".claude", "worktrees", "feature-x")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	t.Chdir(ws)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "magusfile.buzz"), nil, 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "cmd", "magus"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "internal", "agent"), 0o755))

	assert.Contains(t, adviseAgentSourceWrite(".", filepath.Join(ws, "internal", "agent", "skills", "magus-run", "SKILL.md")).Say, "magus-skill-authoring")
	assert.Contains(t, adviseDescriptorWrite(".", filepath.Join(ws, "std", "fs.go")).Say, "SAME commit")
	assert.Empty(t, adviseDescriptorWrite(".", filepath.Join(root, "elsewhere", "std", "fs.go")), "outside the workspace is not this workspace's business")
}

// wideningForms are the spellings of a command that widens a job's write paths. A
// refusal served to the worker it refused is a command that worker runs, so one naming a
// widening hands the worker the escalation the boundary exists to withhold. An entry
// (`enter`) admits one write into another job's paths and widens nothing, so it may stay.
var wideningForms = []string{"job write-paths", "job apply", `"paths": {"write"`, "paths.write="}

// A write outside the lease names the read-only view of what the job holds and who to
// ask, and no command that would widen it.
func TestGradeLeasedWriteServesNoWidening(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)

	for name, rel := range map[string]string{
		"a path outside the write paths":     "internal/thing/new.go",
		"a path another live lease owns":     "internal/ledger/store.go",
		"a path the row's deny list refuses": "cmd/magus/gen/cli_flags.go",
	} {
		got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, rel))
		require.Equal(t, verdict.Deny, got.Decision, name)
		for _, form := range wideningForms {
			assert.NotContains(t, got.Reason, form, name)
		}
	}

	outside := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/thing/new.go"))
	assert.Contains(t, outside.Reason, fmt.Sprintf("`%s`", hint.DescribeJob.With("lease-b")))
	assert.Contains(t, outside.Reason, "ask the job's owner")
}

// The sweep over every refusal this package can serve: no source file spells
// the CLI's widening flag or renders a put of paths.write. A new refusal then
// cannot serve one either. The guard still PARSES paths.write (mcp.go), which
// serves nothing.
func TestNoRefusalNamesAWideningCommand(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.NotRegexp(t, `JobWritePaths|job write-paths|hint\.JobEdit|clientJobPut\([^)]*(paths\.write|writePathsParam)`, string(raw),
			"%s spells a widening command", f)
	}
}

// A path the orchestrator revoked is refused by name, with when it was taken, so the
// worker reads why a write that passed before is refused now.
func TestGradeLeasedWriteNamesARevokedPath(t *testing.T) {
	leases := fixture.FleetLeases()
	leases[1].Paths.Write = append(leases[1].Paths.Write, "internal/thing/new.go")
	ctx, root := fleetFixture(t, leases...)
	store := openTestStore(ctx)
	revoked, err := store.Update(ctx, "lease-b", func(u *jobtypes.Job) {
		u.Paths.Write = slices.DeleteFunc(u.Paths.Write, func(p string) bool { return p == "internal/thing/new.go" })
	})
	require.NoError(t, err)
	require.Len(t, revoked.Releases, 1)

	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/thing/new.go"))
	require.Equal(t, verdict.Deny, got.Decision)
	assert.Contains(t, got.Reason, `The orchestrator revoked "internal/thing/new.go" from lease lease-b at `+
		time.Unix(revoked.Releases[0].ReleasedAt, 0).UTC().Format(time.RFC3339))
}

// dependentFleet is a plan where "waiter" is queued behind "dep" and declares the paths dep
// has to write in. dep declares no write paths, which scopes nothing, so the only thing
// that can deny its write is another job's ownership.
func dependentFleet(depState jobtypes.State) []jobtypes.Job {
	registered := func(j jobtypes.Job) jobtypes.Job {
		j.Checkpoint, j.ReportedBase, j.BaseVerdict, j.Registered = "rev-a", "rev-a", jobtypes.BaseMatch, 1
		return j
	}
	return []jobtypes.Job{
		registered(jobtypes.Job{ID: "dep", Agent: jobtypes.Instructed("land the store"), State: depState}),
		registered(jobtypes.Job{ID: "waiter", Agent: jobtypes.Instructed("build on the store"), Paths: jobtypes.Paths{Write: []string{"internal/job/**"}}, DependsOn: []string{"dep"}, State: jobtypes.StateDeclared}),
		registered(jobtypes.Job{ID: "other", Agent: jobtypes.Instructed("unrelated"), Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StateRunning}),
	}
}

func TestGradeLeasedWriteQueuedDependentDoesNotBlockItsDependency(t *testing.T) {
	ctx, root := fleetFixture(t, dependentFleet(jobtypes.StateRunning)...)
	got := gradeLeasedWrite(ctx, Dependencies{}, "dep", filepath.Join(root, "internal/job/store.go"))
	assert.Empty(t, got.Decision, got.Reason)

	stray := gradeLeasedWrite(ctx, Dependencies{}, "other", filepath.Join(root, "internal/job/store.go"))
	assert.NotContains(t, stray.Reason, "waiter", "a queued job is nobody's owner")
}

func TestGradeLeasedWriteDependentBlocksOnceItsDependencyPasses(t *testing.T) {
	for _, tt := range []struct {
		state jobtypes.State
		owns  bool
	}{
		{jobtypes.StateDeclared, false},
		{jobtypes.StateRunning, false},
		{jobtypes.StateExited, false},
		{jobtypes.StateFail, false},
		{jobtypes.StateNoReturn, false},
		{jobtypes.StatePass, true},
	} {
		t.Run(string(tt.state), func(t *testing.T) {
			ctx, root := fleetFixture(t, dependentFleet(tt.state)...)
			got := gradeLeasedWrite(ctx, Dependencies{}, "other", filepath.Join(root, "internal/job/verify.go"))
			if !tt.owns {
				assert.NotContains(t, got.Reason, "owned by lease waiter")
				return
			}
			require.Equal(t, verdict.Deny, got.Decision)
			assert.Contains(t, got.Reason, "owned by lease waiter")
		})
	}
}

// A holder that filed its result and was sent back still holds its boundary: exited is
// live, so its write outside its paths is denied whether or not another job is editing.
func TestGradeLeasedWriteHoldsAnExitedHolderToItsPaths(t *testing.T) {
	registered := func(j jobtypes.Job) jobtypes.Job {
		j.Checkpoint, j.ReportedBase, j.BaseVerdict, j.Registered = "rev-a", "rev-a", jobtypes.BaseMatch, 1
		return j
	}
	holder := registered(jobtypes.Job{ID: "holder", Agent: jobtypes.Instructed("land the store"), Paths: jobtypes.Paths{Write: []string{"internal/job/**"}}, State: jobtypes.StateExited})
	sibling := registered(jobtypes.Job{ID: "sibling", Agent: jobtypes.Instructed("unrelated"), Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StateRunning})
	for name, rows := range map[string][]jobtypes.Job{
		"alone":            {holder},
		"beside a sibling": {holder, sibling},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, root := fleetFixture(t, rows...)
			got := gradeLeasedWrite(ctx, Dependencies{}, "holder", filepath.Join(root, "cmd/magus/main.go"))
			require.Equal(t, verdict.Deny, got.Decision, got.Reason)
			assert.Contains(t, got.Reason, "holder")

			assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "holder", filepath.Join(root, "internal/job/store.go")).Decision,
				"its own paths stay its to write")
		})
	}
}

// The read that grades a write does not sweep. A lease past its deadline keeps its
// boundary until a swept read ends it.
func TestGradeLeasedWriteUnderAnOverdueLease(t *testing.T) {
	leases := fixture.FleetLeases()
	leases[1].Deadline = time.Now().Add(-time.Minute).Unix()
	ctx, root := fleetFixture(t, leases...)

	assert.Equal(t, verdict.Deny, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/main.go")).Decision)
	rows, err := leaseRows(ctx, hookLocation(ctx, Dependencies{}))
	require.NoError(t, err)
	i := slices.IndexFunc(rows, func(r jobtypes.Job) bool { return r.ID == "lease-b" })
	require.GreaterOrEqual(t, i, 0)
	assert.False(t, rows[i].State.Terminal())

	leases[1].Registered = 0
	ctx, root = fleetFixture(t, leases...)
	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/main.go"))
	require.Equal(t, verdict.Deny, got.Decision, "an overdue lease writing inside its own write paths is denied")
	assert.Contains(t, got.Reason, "lease-b")
	assert.Contains(t, got.Reason, "deadline")
	assert.Contains(t, got.Reason, time.Unix(leases[1].Deadline, 0).UTC().Format(time.RFC3339))

	leases[1].Deadline, leases[1].Registered = time.Now().Add(time.Hour).Unix(), 1
	ctx, root = fleetFixture(t, leases...)
	assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "cmd/magus/main.go")).Decision,
		"a deadline still ahead bounds nothing yet")
}

func TestGradeLeasedWriteIgnoresAnOverdueOwner(t *testing.T) {
	leases := fixture.FleetLeases()
	leases[0].Deadline = time.Now().Add(-time.Minute).Unix()
	ctx, root := fleetFixture(t, leases...)

	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
	assert.NotContains(t, got.Reason, "is owned by lease lease-a", "an overdue lease no longer holds its write paths against others")
}

// An owner below the writer is one the writer releases itself, so nothing is filed.
func TestGradeLeasedWriteNamesHowToReleaseAnOwner(t *testing.T) {
	leases := fixture.FleetLeases()
	leases[0].Parent = "lease-b"
	ctx, root := fleetFixture(t, leases...)

	got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "internal/ledger/store.go"))
	require.Equal(t, verdict.Deny, got.Decision)
	assert.Contains(t, got.Reason, "last updated")
	assert.Contains(t, got.Reason, "ago")
	assert.Contains(t, got.Reason, hint.JobExit.With("lease-a"))
	assert.Empty(t, heldAttention(t, root))
}

// TestLeasedPathAdvisesOncePerSessionPerLease: the owned-path advisory was 52% of every
// advisory served in the 2026-09-24 audit, 8,419 servings, because it spoke on every edit.
// The writer has the fact after the first, so a session hears it once per lease; a
// second lease is a second fact, and a second session has heard nothing.
func TestLeasedPathAdvisesOncePerSessionPerLease(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()...)
	write := func(session, rel string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: filepath.Join(root, rel), IsPath: true, Session: session, Host: "test-host"})
	}

	first := write("s1", "internal/ledger/store.go")
	assert.Equal(t, verdictWithRule("advise", string(advisoryLeasedPath)), unworded(first))
	assert.Contains(t, first.Context, "lease lease-a (running) owns; if you are that lease")
	assert.NotContains(t, first.Context, "concurrent agent")
	assert.Contains(t, storedVerdict(t, hookLocation(ctx, Dependencies{}).cacheDir, first.Context), "whoever took it may be editing this file now", "FleetLeases registers lease-a with no checkout")

	assert.Equal(t, verdict.Defer, write("s1", "internal/ledger/other.go").Decision, "the same lease, told once")
	assert.Equal(t, verdict.Defer, write("s1", "internal/ledger/store.go").Decision)

	other := write("s1", "cmd/magus/main.go")
	assert.Equal(t, string(advisoryLeasedPath), other.Rule, "a different lease is a new fact")
	assert.Contains(t, other.Context, "lease lease-b (declared) owns; if you are that lease")

	assert.Equal(t, string(advisoryLeasedPath), write("s2", "internal/ledger/store.go").Rule, "a new session has heard nothing")
}

// The holder of a leased path may be a person or an agent, so the advisory says where the
// job was taken, or that nobody has taken it, and never guesses which.
func TestHolderNoticeSaysWhereTheJobWasTaken(t *testing.T) {
	assert.Contains(t, holderNotice(jobtypes.Job{Registered: 1, CheckoutRoot: "/src/ana"}), "whoever took it in /src/ana")
	assert.Contains(t, holderNotice(jobtypes.Job{Registered: 1}), "whoever took it may be editing")
	assert.Contains(t, holderNotice(jobtypes.Job{}), "nobody has taken it yet")
}

// entryFleet is an orchestrator lease and a worker forked beneath it, whose holder took
// its job in the fixture's workspace so the guard reads its trail from there.
func entryFleet(root string) []jobtypes.Job {
	return []jobtypes.Job{
		{ID: "orch", Paths: jobtypes.Paths{Write: []string{"cmd/**"}}, State: jobtypes.StateRunning, Registered: 1},
		{ID: "orch/worker", Parent: "orch", Paths: jobtypes.Paths{Write: []string{"internal/ledger/**"}}, State: jobtypes.StateRunning, Registered: 1, CheckoutRoot: root},
	}
}

// holderCalled plants a tool call the guard graded under lease, ago before now.
func holderCalled(t *testing.T, ctx context.Context, lease string, ago time.Duration) {
	t.Helper()
	recorder.AppendCall(ctx, hookLocation(ctx, Dependencies{}).cacheDir, journal.Call{
		Time: time.Now().Add(-ago), Kind: journal.CallKindAgentCommand, Name: "Edit", Lease: lease, Outcome: journal.OutcomeOK,
	})
}

// TestEnterAdmitsAnOrchestratorIntoALiveJobsWritePath pins the entry: denied without one,
// held while the holder works, one write through once it is idle, and the next write
// denied again.
func TestEnterAdmitsAnOrchestratorIntoALiveJobsWritePath(t *testing.T) {
	ctx, root := fleetFixture(t)
	store := openTestStore(ctx)
	for _, row := range entryFleet(root) {
		_, err := store.Update(ctx, row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(t, err)
	}
	target := filepath.Join(root, "internal/ledger/store.go")

	denied := gradeLeasedWrite(ctx, Dependencies{}, "orch", target)
	require.Equal(t, verdict.Deny, denied.Decision)
	assert.Contains(t, denied.Reason, `magus\workspace().putJob("orch/worker", opts: {"enter": "internal/ledger/store.go"})`)

	_, err := store.Enter(ctx, "orch/worker", "internal/ledger/store.go")
	require.NoError(t, err)

	holderCalled(t, ctx, "orch/worker", 5*time.Second)
	busy := gradeLeasedWrite(ctx, Dependencies{}, "orch", target)
	require.Equal(t, verdict.Deny, busy.Decision, "the holder is mid-turn")
	assert.Contains(t, busy.Reason, "idle")

	require.NoError(t, os.RemoveAll(filepath.Join(hookLocation(ctx, Dependencies{}).cacheDir, "activity")))
	holderCalled(t, ctx, "orch/worker", 2*time.Minute)
	assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "orch", target).Decision, "one write through")

	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	entries := jobs.Entries(rows, "orch/worker")
	require.Len(t, entries, 1)
	assert.NotZero(t, entries[0].Consumed)
	assert.Equal(t, verdict.Deny, gradeLeasedWrite(ctx, Dependencies{}, "orch", target).Decision, "the entry is single-use")

	t.Run("the holder is told to re-read", func(t *testing.T) {
		got := gradeLeasedWrite(ctx, Dependencies{}, "orch/worker", target)
		assert.Equal(t, verdict.Advise, got.Decision)
		assert.Contains(t, got.Context, "re-read internal/ledger/store.go")
		assert.NotEmpty(t, got.Key)
	})

	t.Run("an unattributed writer consumes an entry without the advisory", func(t *testing.T) {
		other := filepath.Join(root, "internal/ledger/other.go")
		_, err := store.Enter(ctx, "orch/worker", "internal/ledger/other.go")
		require.NoError(t, err)
		assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "", other).Decision)
		assert.Equal(t, advisoryLeasedPath, gradeLeasedWrite(ctx, Dependencies{}, "", other).Kind)
	})
}

// TestEnterRefuses pins what the store will not record as an entry.
func TestEnterRefuses(t *testing.T) {
	ctx, root := fleetFixture(t)
	store := openTestStore(ctx)
	for _, row := range append(entryFleet(root), jobtypes.Job{ID: "done", Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StatePass}) {
		_, err := store.Update(ctx, row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(t, err)
	}

	for name, tc := range map[string]struct{ id, rel, want string }{
		"no such job":            {"nobody", "internal/ledger/a.go", "nothing to enter"},
		"an ended job":           {"done", "docs/a.md", "free to write"},
		"outside write paths":    {"orch/worker", "cmd/main.go", "widened into it"},
		"not workspace-relative": {"orch/worker", "../elsewhere.go", "workspace-relative"},
	} {
		_, err := store.Enter(ctx, tc.id, tc.rel)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.want, name)
	}

	_, err := store.Enter(ctx, "orch/worker", "internal/ledger/a.go")
	require.NoError(t, err)
	_, err = store.Enter(ctx, "orch/worker", "internal/ledger/a.go")
	require.ErrorContains(t, err, "not yet written", "an open entry is not entered twice")
	_, err = store.Enter(ctx, "orch/worker", "internal/ledger/b.go")
	require.NoError(t, err)
	_, err = store.Enter(ctx, "orch/worker", "internal/ledger/c.go")
	require.ErrorContains(t, err, "resume its holder", "a job takes two")

	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	assert.Len(t, jobs.Entries(rows, "orch/worker"), jobtypes.MaxJobEntries)
}

// openTestStore is the job store the fixture's context pins.
func openTestStore(ctx context.Context) *jobs.Store {
	at := hookLocation(ctx, Dependencies{})
	return jobs.NewStore(at.jobs())
}

const rekeyFile = "proofread:\n  baseline:\n    old.go: {banner: 2}\n    keep.go: {banner: 3}\n"

// movedRowFleet is a job in a git checkout that moved old.go to pkg/new.go since its checkpoint.
func movedRowFleet(t *testing.T) (context.Context, string) {
	t.Helper()
	body := "package a\n\nfunc One() {}\nfunc Two() {}\nfunc Three() {}\n"
	declared := "jobs:\n  path_keyed_files:\n    - {glob: \"**/lint-baseline.yaml\", keys: file}\n"
	repo := testkit.NewRepository(t, map[string]string{"magusfile.buzz": "", "magus.yaml": declared, "old.go": body, "keep.go": "package k\n", "lint-baseline.yaml": rekeyFile})
	base := repo.Head()
	ctx := withSecrets(context.WithValue(t.Context(), locationKey{}, location{cacheDir: t.TempDir(), workspace: repo.Root()}))
	_, err := openTestStore(ctx).Update(ctx, "w", func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: "w", Paths: jobtypes.Paths{Write: []string{"pkg/*.go"}}, State: jobtypes.StateRunning,
			Checkpoint: base, ReportedBase: base, BaseVerdict: jobtypes.BaseMatch, Registered: 1, CheckoutRoot: repo.Root()}
	})
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(repo.Root(), "old.go")))
	repo.Commit("move", map[string]string{"pkg/new.go": body + "func Four() {}\n"})
	return ctx, repo.Root()
}

func TestALeasedRekeyPasses(t *testing.T) {
	ctx, root := movedRowFleet(t)

	got := gradeLeasedEdit(ctx, Dependencies{}, "w", filepath.Join(root, "lint-baseline.yaml"),
		writeFields{OldText: "    old.go: {banner: 2}", NewText: "    pkg/new.go: {banner: 2}"})

	assert.Empty(t, got.Decision, got.Reason)
}

func TestALeasedRowEditStaysRefused(t *testing.T) {
	ctx, root := movedRowFleet(t)
	target := filepath.Join(root, "lint-baseline.yaml")

	other := gradeLeasedEdit(ctx, Dependencies{}, "w", target, writeFields{OldText: "    keep.go: {banner: 3}\n", NewText: ""})
	assert.Equal(t, verdict.Deny, other.Decision)
	assert.Contains(t, other.Reason, "keep.go")
	assert.Contains(t, other.Reason, "old.go -> pkg/new.go", "the denial names the rows the diff lets the job touch")

	value := gradeLeasedEdit(ctx, Dependencies{}, "w", target, writeFields{OldText: "    old.go: {banner: 2}", NewText: "    pkg/new.go: {banner: 1}"})
	assert.Equal(t, verdict.Deny, value.Decision, "a changed count is no re-key")
}

// vcsOffSwitchWorkspace puts the test in a workspace workspace.FindRoot resolves, the way
// TestDenyNotesWrite does: a marker file workspace.FindRoot's own walk recognizes, so the rule
// reaches its real decision instead of bailing out on "no workspace" and passing for the
// wrong reason.
func vcsOffSwitchWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("// scratch\n"), 0o644))
	t.Chdir(root)
	return root
}

// vcsOffSwitchSpawned is a well-formed W3C traceparent, the same fixture value
// TestAdviseUnleasedWorker uses for "some tool started this process deliberately".
const vcsOffSwitchSpawned = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// TestVCSOffSwitchDeniesLeasedWrite is finding 3 of the guard-boundary audit (U8): a
// leased write that leaves the workspace's own magus.yaml with vcs.enabled: false is
// denied, since vcs.Resolve then returns no VCS at all and the guard's approval
// authority (HEAD of whatever VCS resolves) goes with it.
func TestVCSOffSwitchDeniesLeasedWrite(t *testing.T) {
	root := vcsOffSwitchWorkspace(t)
	fields := writeFields{Content: "concurrency: 4\nvcs:\n  enabled: false\n"}

	got := denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields)

	require.Equal(t, writeGrade{Decision: verdict.Deny, Reason: got.Reason, Rule: string(denyRuleVCSOffSwitch)}, got)
	assert.Contains(t, got.Reason, "vcs.enabled", "names the field the write is denied over")
	assert.Contains(t, got.Reason, "lease-a", "leaseActorClause names the acting lease")
	assert.Contains(t, got.Reason, "orchestrator", "a leased write is told its orchestrator can do this, it cannot")
}

// TestVCSOffSwitchDeniesAgentAttributedEdit covers the other half of "leased or
// agent-attributed": no lease is named, but the process carries spawn ancestry
// (recorder.SpawnFromEnv), the same claim adviseUnleasedWorker already reads elsewhere among
// the file-write rules. The edit is a replacement applied to what the file holds on disk,
// not a whole-file write, so this also proves resolvedWriteContent applies it correctly.
func TestVCSOffSwitchDeniesAgentAttributedEdit(t *testing.T) {
	root := vcsOffSwitchWorkspace(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"),
		[]byte("concurrency: 4\nvcs:\n  enabled: true\n"), 0o644))
	t.Setenv(recorder.EnvTraceparent, vcsOffSwitchSpawned)
	fields := writeFields{OldText: "enabled: true", NewText: "enabled: false"}

	got := denyVCSOffSwitch("", filepath.Join(root, "magus.yaml"), fields)

	require.Equal(t, verdict.Deny, got.Decision)
	assert.Contains(t, got.Reason, "by hand", "an unleased writer is told a person makes this edit, not it")
}

// TestVCSOffSwitchDeniesUserTierFile covers the other tier config.Load reads:
// $XDG_CONFIG_HOME/magus/magus.yaml is in effect in every workspace on the machine
// (internal/config/load.go tier 2), and a workspace magus.yaml that never mentions vcs
// still inherits whatever it sets, so a write there is in scope exactly like the repo's
// own file.
func TestVCSOffSwitchDeniesUserTierFile(t *testing.T) {
	root := vcsOffSwitchWorkspace(t)
	udc := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", udc)
	userConfig := filepath.Join(udc, "magus", "magus.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(userConfig), 0o755))
	fields := writeFields{Content: "vcs:\n  enabled: false\n"}

	got := denyVCSOffSwitch("lease-a", userConfig, fields)

	require.Equal(t, verdict.Deny, got.Decision, "root is %q", root)
}

// TestVCSOffSwitchPassesEverythingElse is the negative space: every case this rule must
// leave exactly as it was before it existed.
func TestVCSOffSwitchPassesEverythingElse(t *testing.T) {
	t.Run("unleased and unattributed is a person in their own checkout", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		t.Setenv(recorder.EnvTraceparent, "")
		fields := writeFields{Content: "vcs:\n  enabled: false\n"}
		assert.Empty(t, denyVCSOffSwitch("", filepath.Join(root, "magus.yaml"), fields).Decision,
			"a run carrying no lease and no trace context IS a person, owed silence like every other rule here")
	})

	t.Run("vcs.enabled left true passes", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		fields := writeFields{Content: "vcs:\n  enabled: true\n"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields).Decision)
	})

	t.Run("vcs.enabled unset passes", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		fields := writeFields{Content: "concurrency: 8\n"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields).Decision)
	})

	t.Run("a path that is not a magus.yaml tier passes, whatever it says", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		fields := writeFields{Content: "vcs:\n  enabled: false\n"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "internal", "config.go"), fields).Decision)
	})

	t.Run("decided by parsing, not by grepping: the text lives under an unrelated key", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		fields := writeFields{Content: "notes: \"remember to set vcs:\\n  enabled: false somewhere\"\n"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields).Decision,
			"the literal text appears in the document but never under the vcs key, so a parse finds nothing to fire on")
	})

	t.Run("malformed YAML fails open", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		fields := writeFields{Content: "vcs: [not a mapping\n"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields).Decision,
			"a document this rule cannot parse must not be guessed at")
	})

	t.Run("an edit whose OldText is not on disk fails open", func(t *testing.T) {
		root := vcsOffSwitchWorkspace(t)
		require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("concurrency: 4\n"), 0o644))
		fields := writeFields{OldText: "enabled: true", NewText: "enabled: false"}
		assert.Empty(t, denyVCSOffSwitch("lease-a", filepath.Join(root, "magus.yaml"), fields).Decision,
			"a replacement that would not apply is one the host itself refuses; nothing here guesses at the result")
	})
}

// A worker isolated in a worktree nested in the session's checkout has its hooks resolve the
// session's checkout, while its lease names files in the worktree it took the lease in. The
// same relative path in the session's checkout is another file, and a scratch directory
// holding only a go.mod is no checkout at all.
func TestGradeLeasedWriteInTheLeasesOwnCheckout(t *testing.T) {
	ctx, outer := fleetFixture(t)
	wt := filepath.Join(outer, ".claude", "worktrees", "w")
	for _, dir := range []string{outer, wt} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "std"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	}
	_, err := openTestStore(ctx).Update(ctx, "w", func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: "w", Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: jobtypes.StateRunning,
			Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1, CheckoutRoot: wt}
	})
	require.NoError(t, err)
	scratch := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "go.mod"), []byte("module repro\n"), 0o644))

	assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(wt, "std", "module.go")).Decision)

	other := gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(outer, "std", "module.go"))
	assert.Equal(t, verdict.Deny, other.Decision, "the same relative path in another checkout is not the file handed out")
	assert.Contains(t, other.Reason, "another checkout")

	assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(scratch, "main.go")).Decision,
		"a go.mod alone makes no magus checkout")
}

// A --checkout job widened by an apply run in the session's checkout keeps its lease where
// its fork put it, whether its holder is still on it or has returned it and is continued:
// the added path is written in the job's checkout like the declared ones, and a write in the
// session's checkout is the one refused.
func TestGradeLeasedWriteToAPathAWideningAddedInTheLeasesCheckout(t *testing.T) {
	for _, state := range []jobtypes.State{jobtypes.StateRunning, jobtypes.StateExited} {
		t.Run(string(state), func(t *testing.T) {
			ctx, session := fleetFixture(t)
			own := t.TempDir()
			for _, dir := range []string{session, own} {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "std"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
			}
			store := openTestStore(ctx)
			_, err := store.Update(ctx, "w", func(cur *jobtypes.Job) {
				*cur = jobtypes.Job{ID: "w", Agent: jobtypes.Instructed("widen me"), Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: state,
					Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1, CheckoutRoot: own}
			})
			require.NoError(t, err)
			_, err = store.RecordWorktree(ctx, "w", jobtypes.Worktree{Root: own, Source: session})
			require.NoError(t, err)

			widen := jobtypes.Declaration{Schema: jobtypes.Schema{Version: jobtypes.APIVersion}, ID: "w", Agent: jobtypes.Instructed("widen me"),
				Checkpoint: "rev-a", Paths: jobtypes.Paths{Write: []string{"std/*.go", "cmd/*.go"}},
				Postconditions: []jobtypes.Postcondition{{ID: "done", Kind: jobtypes.PostconditionKindPaths, Expect: jobtypes.ExpectChanged, Paths: []string{"cmd/*.go"}}}}
			_, err = jobs.Apply(ctx, store, []jobtypes.Declaration{widen}, config.Jobs{}, nil, nil, false)
			require.NoError(t, err)

			added := gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(own, "cmd", "main.go"))
			assert.Empty(t, added.Decision, "%s", added.Reason)
			assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(own, "std", "module.go")).Decision)
			there := gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(session, "cmd", "main.go"))
			assert.Equal(t, verdict.Deny, there.Decision, "the session's checkout is not the one the lease was taken in")
			assert.Contains(t, there.Reason, "write main.go in "+own)
		})
	}
}

// A worker its spawn bound is taken in the session's checkout while its fork made it one of
// its own, nested or not. Its editor writes into that checkout are graded against its write
// paths like the rest of its work, and a write into a third checkout is still refused.
func TestGradeLeasedWriteInTheCheckoutTheLeasesForkMade(t *testing.T) {
	ctx, session := fleetFixture(t)
	nested := filepath.Join(session, ".claude", "worktrees", "w")
	for name, own := range map[string]string{"apart": t.TempDir(), "nested": nested} {
		t.Run(name, func(t *testing.T) {
			third := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(third, ".git"), 0o755))
			for _, dir := range []string{session, own, third} {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "std"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
			}
			row := jobtypes.Job{ID: "w", Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: jobtypes.StateRunning,
				Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1,
				CheckoutRoot: session, Worktree: &jobtypes.Worktree{Root: own, Source: session}}
			// Only a fork writes the worktree record, so the rows are pinned rather than stored.
			ctx := jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: []jobtypes.Job{row}})

			assert.Empty(t, gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(own, "std", "module.go")).Decision,
				"a write the lease's paths cover, in the checkout its fork made")
			outside := gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(own, "cmd", "main.go"))
			assert.Equal(t, verdict.Deny, outside.Decision, "the fork's checkout is graded against the lease's paths, not waved through")
			other := gradeLeasedWrite(ctx, Dependencies{}, "w", filepath.Join(third, "std", "module.go"))
			assert.Equal(t, verdict.Deny, other.Decision)
			assert.Contains(t, other.Reason, "another checkout")
		})
	}
}

// The host's own Write and Edit calls, from a session rooted in another checkout, reach the
// same grading through Judge: each is graded against the lease's paths in the checkout its
// fork made, and neither is waved through as a write outside every checkout.
func TestJudgeGradesWriteAndEditInTheCheckoutTheLeasesForkMade(t *testing.T) {
	ctx, session := fleetFixture(t)
	own := t.TempDir()
	for _, dir := range []string{session, own} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "std"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	}
	module := filepath.Join(own, "std", "module.go")
	require.NoError(t, os.WriteFile(module, []byte("package std\n\nfunc A() {}\n"), 0o644))
	row := jobtypes.Job{ID: "w", Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: jobtypes.StateRunning,
		Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1, Authority: "rev-a",
		CheckoutRoot: session, Worktree: &jobtypes.Worktree{Root: own, Source: session}}
	ctx = jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: []jobtypes.Job{row}})
	judge := func(tool string, input map[string]any) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Host: "claude-code", Lease: "w", Input: hookJSON(t, map[string]any{
			"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": tool, "cwd": session,
			"tool_input": input,
		})})
	}

	for tool, payload := range map[string]map[string]any{
		"Write": {"content": "package std\n\nfunc B() {}\n"},
		"Edit":  {"old_string": "func A() {}", "new_string": "func A() { _ = 1 }"},
	} {
		t.Run(tool, func(t *testing.T) {
			at := func(path string) map[string]any {
				input := map[string]any{"file_path": path}
				maps.Copy(input, payload)
				return input
			}
			inside := judge(tool, at(module))
			assert.NotEqual(t, verdict.Deny, inside.Decision, inside.Reason)
			outside := judge(tool, at(filepath.Join(own, "cmd", "main.go")))
			assert.Equal(t, verdict.Deny, outside.Decision, "a path outside the lease's paths, in the checkout its fork made")
		})
	}
}

// ExtendFootprint adds a tested file's tests to the row soft, and a lease that never touches
// them must not own them against anyone.
func TestASoftPathOwnsNothingUntilItHardens(t *testing.T) {
	const rel = "internal/ledger/store_test.go"
	for _, tc := range []struct {
		name  string
		soft  []string
		owned bool
	}{
		{name: "soft", soft: []string{rel}},
		{name: "hardened", owned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leases := fixture.FleetLeases()
			leases[0].Paths.Write = []string{"internal/ledger/store.go", rel}
			leases[0].Paths.Soft = tc.soft
			ctx, root := fleetFixture(t, leases...)

			got := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, rel))
			unleased := Judge(ctx, Dependencies{}, Request{Input: filepath.Join(root, rel), IsPath: true, Session: "s1", Host: "test-host"})
			if tc.owned {
				assert.Contains(t, got.Reason, "is owned by lease lease-a")
				assert.Equal(t, verdictWithRule("advise", string(advisoryLeasedPath)), unworded(unleased))
				return
			}
			assert.NotContains(t, got.Reason, "lease-a")
			assert.NotEqual(t, verdictWithRule("advise", string(advisoryLeasedPath)), unworded(unleased))
			assert.NotContains(t, unleased.Context, "lease-a")
		})
	}
}

// The store keeps a written soft path soft until something reads the holder's diff, so the
// guard reads it before naming no owner for a write that lands there.
func TestASoftPathItsHolderWroteIsOwned(t *testing.T) {
	const rel = "run_test.go"
	files := map[string]string{".gitattributes": "*.go diff=golang\n", rel: "package run\n\nfunc a() {}\n"}
	_, cacheDir := fixture.SeedLeases(t)
	holder := testkit.NewRepository(t, files)
	root := holder.Root()
	row := jobtypes.Job{ID: "holder", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{rel}, Soft: []string{rel}},
		Checkpoint: holder.Head(), CheckoutRoot: root, Registered: 1, Validated: 1}
	_, err := jobs.NewStore(jobs.Location{CacheDir: cacheDir, StateBase: fixture.StateBase(t), Root: root}).
		Update(t.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), locationKey{}, location{cacheDir: cacheDir, workspace: root})
	write := func(session string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: filepath.Join(root, rel), IsPath: true, Session: session, Host: "test-host"})
	}

	assert.NotEqual(t, verdictWithRule("advise", string(advisoryLeasedPath)), unworded(write("s1")), "an unwritten soft path is nobody's")
	holder.WriteTree(map[string]string{rel: "package run\n\nfunc a2() {}\n"})
	got := write("s2")
	assert.Equal(t, verdictWithRule("advise", string(advisoryLeasedPath)), unworded(got))
	assert.Contains(t, got.Context, "lease holder")
}

// A write grade hands the hardening only the soft entries covering the written path, so an
// integration row's hundreds of soft paths cost one entry, not one per path, against its diff.
func TestHardenCoveringHandsOnlyTheEntriesCoveringThePath(t *testing.T) {
	var soft []string
	for i := range 500 {
		soft = append(soft, fmt.Sprintf("internal/p%d/p_test.go", i))
	}
	rows := []jobtypes.Job{
		{ID: "integrate", Paths: jobtypes.Paths{Soft: append(slices.Clone(soft), "internal/guard/guard_test.go")}},
		{ID: "other", Paths: jobtypes.Paths{Soft: []string{"internal/guard/*_test.go", "docs/a.md"}}},
		{ID: "quiet", Paths: jobtypes.Paths{Write: []string{"internal/guard/guard.go"}}},
	}
	var handed [][]string
	got := hardenCovering(rows, "internal/guard/guard_test.go", func(narrowed []jobtypes.Job) []jobtypes.Job {
		out := slices.Clone(narrowed)
		for i, row := range narrowed {
			handed = append(handed, row.Paths.Soft)
			if row.ID == "integrate" {
				out[i].Paths.Soft = nil
			}
		}
		return out
	})
	assert.Equal(t, [][]string{{"internal/guard/guard_test.go"}, {"internal/guard/*_test.go"}, nil}, handed)
	assert.Equal(t, []jobtypes.Job{
		{ID: "integrate", Paths: jobtypes.Paths{Soft: soft}},
		{ID: "other", Paths: jobtypes.Paths{Soft: []string{"internal/guard/*_test.go", "docs/a.md"}}},
		{ID: "quiet", Paths: jobtypes.Paths{Write: []string{"internal/guard/guard.go"}}},
	}, got)
}

// UnboundWriteInJobCheckoutSuite grades writes by a caller bound to no job
// into the checkout a job's fork made: a subagent is denied, and a person or
// the root session writes freely.
type UnboundWriteInJobCheckoutSuite struct {
	suite.Suite
	layers  ctxLayers
	session string
	own     string
}

func TestUnboundWriteInJobCheckoutSuite(t *testing.T) {
	suite.Run(t, new(UnboundWriteInJobCheckoutSuite))
}

func (s *UnboundWriteInJobCheckoutSuite) SetupTest() {
	s.layers, s.session = fleetLayers(s.T())
	s.own = s.T().TempDir()
	for _, dir := range []string{s.session, s.own} {
		s.Require().NoError(os.MkdirAll(filepath.Join(dir, "std"), 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	}
	s.pin(jobtypes.StateRunning)
}

// pin holds the job store at one row in state whose fork made s.own.
func (s *UnboundWriteInJobCheckoutSuite) pin(state jobtypes.State) {
	row := jobtypes.Job{ID: "w", Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: state,
		Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1,
		CheckoutRoot: s.own, Worktree: &jobtypes.Worktree{Root: s.own, Source: s.session}}
	s.layers = append(s.layers, snapshotLayer(jobs.Snapshot{Rows: []jobtypes.Job{row}}))
}

// write is an editor Write of path by agent, or by the root session when
// agent is "".
func (s *UnboundWriteInJobCheckoutSuite) write(agent, path string) verdict.Judgment {
	env := map[string]any{"session_id": "8f2c6a1e", "cwd": s.session, "hook_event_name": "PreToolUse",
		"tool_name": "Write", "tool_input": map[string]any{"file_path": path, "content": "package std\n"}}
	if agent != "" {
		env["agent_id"], env["agent_type"] = agent, "general-purpose"
	}
	return Judge(s.testContext(), Dependencies{}, Request{Input: hookJSON(s.T(), env), Host: "claude-code"})
}

func (s *UnboundWriteInJobCheckoutSuite) TestUnboundSubagentWriteInAJobMadeCheckoutIsDenied() {
	v := s.write("a1b2c3", filepath.Join(s.own, "std", "module.go"))
	got := withoutVolatile(v)
	got.Lease = ""
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleLeaseWrite)}, got)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyNamesTheJobAndJobExec() {
	v := s.write("a1b2c3", filepath.Join(s.own, "std", "module.go"))
	s.Contains(v.Reason, "the checkout job w's fork made")
	s.Contains(v.Reason, "job exec w")
}

func (s *UnboundWriteInJobCheckoutSuite) TestUnboundSubagentWriteAfterTerminalWaitIsDenied() {
	s.pin(jobtypes.StatePass)
	v := s.write("a1b2c3", filepath.Join(s.own, "std", "module.go"))
	s.Equal(verdict.Deny, v.Decision)
	s.Contains(v.Reason, "that job is pass")
	s.Contains(v.Reason, "ask your orchestrator to fork a job for this write")
}

func (s *UnboundWriteInJobCheckoutSuite) TestPersonWriteInAJobMadeCheckoutPasses() {
	v := Judge(s.testContext(), Dependencies{}, Request{Input: filepath.Join(s.own, "std", "module.go"), IsPath: true})
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *UnboundWriteInJobCheckoutSuite) TestRootSessionWriteInAJobMadeCheckoutPasses() {
	v := s.write("", filepath.Join(s.own, "std", "module.go"))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *UnboundWriteInJobCheckoutSuite) TestRootSessionWriteInItsOwnCheckoutPasses() {
	v := s.write("", filepath.Join(s.session, "std", "module.go"))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *UnboundWriteInJobCheckoutSuite) TestUnboundSubagentWriteOutsideEveryCheckoutPasses() {
	v := s.write("a1b2c3", filepath.Join(s.T().TempDir(), "notes.txt"))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

// The empty-lease arm of denyOtherCheckout: a magus checkout no job's fork
// made is nobody's to grade for a caller holding no lease.
func (s *UnboundWriteInJobCheckoutSuite) TestUnboundSubagentWriteInAnotherCheckoutNoJobMadePasses() {
	other := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magusfile.buzz"), nil, 0o644))
	v := s.write("a1b2c3", filepath.Join(other, "std", "module.go"))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutLeavesAnUnleasedWrite() {
	other := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magusfile.buzz"), nil, 0o644))
	s.Empty(denyOtherCheckout(s.session, "", filepath.Join(other, "std", "module.go")).Decision)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutLeavesARelativePath() {
	s.Empty(denyOtherCheckout(s.session, "w", filepath.Join("std", "module.go")).Decision)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutLeavesAPathInNoMagusCheckout() {
	s.Empty(denyOtherCheckout(s.session, "w", filepath.Join(s.T().TempDir(), "notes.txt")).Decision)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutLeavesAScratchDirWithAStrayMagusfile() {
	scratch := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(scratch, "magusfile.buzz"), nil, 0o644))
	s.Empty(denyOtherCheckout(s.session, "w", filepath.Join(scratch, "notes.txt")).Decision)
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutRefusesAWorkspaceNoVCSClaims() {
	other := canonicalPath(s.T().TempDir())
	s.Require().NoError(os.MkdirAll(filepath.Join(other, "docs"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magus.yaml"), nil, 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(other, "docs", "magusfile.buzz"), nil, 0o644))
	got := denyOtherCheckout(s.session, "w", filepath.Join(other, "docs", "page.md"))
	s.Equal(verdict.Deny, got.Decision)
	s.Contains(got.Reason, fmt.Sprintf("is under %s,", filepath.Join(other, "magus.yaml")))
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutNamesTheMagusfileOfTheCheckout() {
	other := canonicalPath(s.T().TempDir())
	s.Require().NoError(os.MkdirAll(filepath.Join(other, ".git"), 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(other, "docs"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magusfile.buzz"), nil, 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(other, "docs", "magusfile.buzz"), nil, 0o644))
	got := denyOtherCheckout(s.session, "w", filepath.Join(other, "docs", "page.md"))
	s.Equal(verdict.Deny, got.Decision)
	s.Contains(got.Reason, fmt.Sprintf("is under %s,", filepath.Join(other, "magusfile.buzz")))
}

func (s *UnboundWriteInJobCheckoutSuite) TestDenyOtherCheckoutLeavesTheLeasesOwnCheckout() {
	s.Empty(denyOtherCheckout(s.own, "w", filepath.Join(s.own, "std", "module.go")).Decision)
}

// write is the holder's editor Write of path, from a session rooted at cwd.
func (s *ExitedHolderBindingSuite) write(cwd, path string) verdict.Judgment {
	input := hookJSON(s.T(), map[string]any{"session_id": s.who.Session, "cwd": cwd, "hook_event_name": "PreToolUse",
		"agent_id": s.who.Agent, "agent_type": "general-purpose",
		"tool_name": "Write", "tool_input": map[string]any{"file_path": path, "content": "package x\n"}})
	return Judge(s.testContext(), Dependencies{}, Request{Input: input, Host: s.who.Host})
}

func (s *ExitedHolderBindingSuite) TestWriteOutsidePathsAfterOwnExitIsDenied() {
	s.exitOwnJob()
	v := s.write(s.root, filepath.Join(s.root, "cmd", "magus", "main.go"))
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleLeaseWrite), Lease: heldJob}, withoutVolatile(v), "the exited row still grades the write")
}

func (s *ExitedHolderBindingSuite) TestWriteInsidePathsAfterOwnExitPasses() {
	s.exitOwnJob()
	v := s.write(s.root, filepath.Join(s.root, "internal", "held", "a.go"))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *ExitedHolderBindingSuite) TestDenyAfterExitNamesTheExitedStateAndRemedy() {
	s.exitOwnJob()
	v := s.write(s.root, filepath.Join(s.root, "cmd", "magus", "main.go"))
	s.Contains(v.Reason, "job held-job is exited")
	s.Contains(v.Reason, "job exec held-job")
	s.Contains(v.Reason, "ask your orchestrator to widen it")
}

// The 10-29 case: the holder's Edit, from the root checkout, into the
// checkout its job's fork made, after its own exit.
func (s *ExitedHolderBindingSuite) TestEditIntoTheJobCheckoutAfterOwnExitIsDenied() {
	own := s.T().TempDir()
	s.Require().NoError(os.MkdirAll(filepath.Join(own, "hack"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(own, "magusfile.buzz"), nil, 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(own, "hack", "README.md"), []byte("# hack\n"), 0o644))
	_, err := s.store.Update(s.testContext(), heldJob, func(cur *jobtypes.Job) { cur.CheckoutRoot = own })
	s.Require().NoError(err)
	_, err = s.store.RecordWorktree(s.testContext(), heldJob, jobtypes.Worktree{Root: own, Source: s.root})
	s.Require().NoError(err)
	s.exitOwnJob()

	input := hookJSON(s.T(), map[string]any{"session_id": s.who.Session, "cwd": s.root, "hook_event_name": "PreToolUse",
		"agent_id": s.who.Agent, "agent_type": "general-purpose", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(own, "hack", "README.md"), "old_string": "# hack", "new_string": "# hack scripts"}})
	v := Judge(s.testContext(), Dependencies{}, Request{Input: input, Host: s.who.Host})
	s.Equal(verdict.Deny, v.Decision)
	s.Contains(v.Reason, "job held-job is exited")
}

// withoutVolatile drops the fields of v that vary between runs.
func withoutVolatile(v verdict.Judgment) verdict.Judgment {
	v.APIVersion, v.Reason, v.Context, v.LeaseFrom, v.NextSteps = "", "", "", "", nil
	return v
}

type ctxLayers []func(context.Context) context.Context

func (l ctxLayers) of(t *testing.T) context.Context {
	ctx := withSecrets(t.Context())
	for _, layer := range l {
		ctx = layer(ctx)
	}
	return ctx
}

func atLayer(at location) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context { return context.WithValue(ctx, locationKey{}, at) }
}

func snapshotLayer(snap jobs.Snapshot) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context { return jobs.WithSnapshot(ctx, snap) }
}

func fleetLayers(t *testing.T, leases ...jobtypes.Job) (ctxLayers, string) {
	ctx, root := fleetFixture(t, leases...)
	return ctxLayers{atLayer(ctx.Value(locationKey{}).(location))}, root
}

func locationLayers(ctx context.Context) ctxLayers {
	return ctxLayers{atLayer(ctx.Value(locationKey{}).(location))}
}

func (s *UnboundWriteInJobCheckoutSuite) testContext() context.Context { return s.layers.of(s.T()) }

func spawnLayers(t *testing.T) (ctxLayers, string) {
	ctx, cacheDir := spawnFixture(t)
	return locationLayers(ctx), cacheDir
}

// unknownKeysSuite reads the workspace's notes store, one guard rule's config load, with
// the default logger captured.
type unknownKeysSuite struct {
	suite.Suite
	root   string
	logged bytes.Buffer
	prev   *slog.Logger
}

func TestUnknownKeysSuite(t *testing.T) {
	suite.Run(t, new(unknownKeysSuite))
}

func (s *unknownKeysSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "")
	s.logged.Reset()
	s.prev = slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.logged, nil)))
}

func (s *unknownKeysSuite) TearDownTest() { slog.SetDefault(s.prev) }

func (s *unknownKeysSuite) write(doc string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte(doc), 0o644))
}

func (s *unknownKeysSuite) TestAnUnknownKeyLeavesTheConfigUnreadByDefault() {
	s.write("knowledge:\n  notes:\n    shared: notes\nfrom_a_newer_magus_default: 1\n")
	s.False(workspaceDeclaresNotes(s.T().Context(), s.root))
	s.Empty(s.logged.String(), "a refused load skips nothing")
}

func (s *unknownKeysSuite) TestTheEnvironmentSkipsTheKey() {
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "1")
	s.write("knowledge:\n  notes:\n    shared: notes\nfrom_a_newer_magus_skipped: 1\n")
	s.True(workspaceDeclaresNotes(s.T().Context(), s.root), "the rule judges with the known keys")
}

func (s *unknownKeysSuite) TestEachSkippedKeyIsLoggedOnce() {
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "1")
	s.write("knowledge:\n  notes:\n    shared: notes\nfrom_a_newer_magus_logged_a: 1\nfrom_a_newer_magus_logged_b: 1\n")
	s.True(workspaceDeclaresNotes(s.T().Context(), s.root))
	s.True(workspaceDeclaresNotes(s.T().Context(), s.root), "a second rule loads the same file")
	logged := s.logged.String()
	for _, key := range []string{"from_a_newer_magus_logged_a", "from_a_newer_magus_logged_b"} {
		s.Equal(1, strings.Count(logged, fmt.Sprintf(`skipped unknown key \"%s\"`, key)), "%s in %s", key, logged)
	}
	s.Equal(2, strings.Count(logged, "level=WARN"), logged)
	s.Equal(2, strings.Count(logged, "notice=warning"), logged)
}

func (s *unknownKeysSuite) TestABadValueStaysUnreadWithTheEnvironmentSet() {
	s.T().Setenv(config.IgnoreUnknownKeysEnv, "1")
	s.write("knowledge:\n  notes:\n    shared: notes\nconcurrency: nope\nfrom_a_newer_magus_bad_value: 1\n")
	s.False(workspaceDeclaresNotes(s.T().Context(), s.root))
}

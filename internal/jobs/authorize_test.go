package jobs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/auth"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// declared plants one row through an unbound store, which is how an orchestrator declares
// a plan, and returns the location the worker's own store shares.
func declared(t *testing.T, rows ...job.Job) Location {
	t.Helper()

	loc := tempLocation(t, t.TempDir())
	s := NewStore(loc)
	for _, row := range rows {
		seed(t, s, row)
	}
	return loc
}

func workerRow() job.Job {
	return job.Job{
		ID:         "adj/store",
		Agent:      job.Instructed("the store is the enforcement point"),
		Paths:      job.Paths{Write: []string{"internal/ledger", "types/lease.go"}},
		Validation: "magus run test internal/ledger",
		State:      job.StateRunning,
	}
}

// The escape the whole rule exists to close: the guard's own denial text told a worker to
// widen its write paths with the ledger tool, and nothing checked who was running it.
func TestBoundWorkerCannotWidenItsOwnRow(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow())
	s := boundStore(loc, "adj/store")

	_, err := s.Update(t.Context(), "adj/store", func(u *job.Job) {
		u.Paths.Write = append(u.Paths.Write, "internal/sessions")
	})

	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, err.Error(), "adj/store is bound to this session")
	assert.Contains(t, err.Error(), "SHRINK paths.write")
	assert.Contains(t, err.Error(), "row adj/store is what this targeted")
	assert.Contains(t, err.Error(), "ask your orchestrator to make this write")

	after, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, workerRow().Paths.Write, after[0].Paths.Write, "a refused write changes nothing")
}

// Shrinking IS the release announcement, so it has to work from inside the lease: the
// waiter on a contested path starts when the holder drops it.
func TestBoundWorkerReleasesAPath(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow())
	s := boundStore(loc, "adj/store")

	stored, err := s.Update(t.Context(), "adj/store", func(u *job.Job) {
		u.Paths.Write = []string{"internal/ledger"}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/ledger"}, stored.Paths.Write)
	require.Len(t, stored.Releases, 1)
	assert.Equal(t, "types/lease.go", stored.Releases[0].Path)
}

// A worker ends itself in fail, no_return, or exited and nowhere else. pass is a verdict
// somebody else reaches by grading evidence, and a row that could set it has no acceptance step.
func TestBoundWorkerEndsItselfInFailureOrExit(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow())

	for _, state := range []job.State{job.StateFail, job.StateNoReturn, job.StateExited} {
		_, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store", func(u *job.Job) { u.State = state })
		require.NoError(t, err, "a worker reports its own %s", state)
	}

	_, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store", func(u *job.Job) { u.State = job.StatePass })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "never pass")
}

// The plan's shape is the orchestrator's. A worker that rewrites its own validation has
// chosen the check it is graded by, which is the same escape as widening the boundary.
func TestBoundWorkerCannotRewriteThePlan(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow())
	cases := map[string]func(*job.Job){
		"validation":  func(u *job.Job) { u.Validation = "magus run ci ." },
		"paths.read":  func(u *job.Job) { u.Paths.Read = []string{"/"} },
		"parent":      func(u *job.Job) { u.Parent = "adj/other" },
		"agent.model": func(u *job.Job) { u.Agent.Model = job.Model{Tier: "design"} },
		"breaks":      func(u *job.Job) { u.Breaks = []string{"--any-flag"} },
		"read_only":   func(u *job.Job) { u.ReadOnly = true },
		"deadline":    func(u *job.Job) { u.Deadline = 1 << 40 },
		// A holder that raised its own cap could fork itself past it.
		"max_attempts": func(u *job.Job) { u.MaxAttempts = 9 },
		"max_claims":   func(u *job.Job) { u.MaxClaims = 9 },
		"postconditions": func(u *job.Job) {
			u.Postconditions = []job.Postcondition{{ID: "gate", Check: fixtureCheck(types.LeaseCheck{Target: "ci", Project: "."})}}
		},
	}
	for field, apply := range cases {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			_, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store", apply)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "may not change "+field)
		})
	}
}

// A holder that could loosen its own postcondition could grade itself done. The kind, the
// expectation and the subject were once left out of the comparison, so each one alone
// went through.
func TestBoundWorkerCannotLoosenItsPostconditions(t *testing.T) {
	t.Parallel()

	row := workerRow()
	row.Postconditions = []job.Postcondition{{ID: "gone", Kind: job.PostconditionKindSymbol, Expect: job.ExpectAbsent, Symbols: []string{"Legacy"}}}
	loc := declared(t, row)
	for name, loosen := range map[string]func(*job.Postcondition){
		"kind": func(g *job.Postcondition) {
			g.Kind, g.Symbols, g.Paths = job.PostconditionKindPaths, nil, []string{"nothing"}
		},
		"expect":  func(g *job.Postcondition) { g.Expect = job.ExpectPresent },
		"symbols": func(g *job.Postcondition) { g.Symbols = []string{"NeverExisted"} },
		"paths":   func(g *job.Postcondition) { g.Paths = []string{"x"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store", func(u *job.Job) { loosen(&u.Postconditions[0]) })
			require.Error(t, err)
			assert.Contains(t, err.Error(), "may not change postconditions")
		})
	}
}

// A worker writes no row but its own, and the children it hands out inside its own paths.
func TestBoundWorkerWritesOnlyItsOwnRowAndChildren(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow(), job.Job{ID: "adj/other", Paths: job.Paths{Write: []string{"internal/sessions"}}})

	_, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/other", func(u *job.Job) {
		u.Agent = job.Instructed("rewritten by a neighbour")
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no row but its own")

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/store/child", func(u *job.Job) {
		u.Parent = "adj/store"
		u.Paths.Write = []string{"internal/ledger"}
	})
	require.NoError(t, err, "a child inside the parent's own paths")

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/store/wide", func(u *job.Job) {
		u.Parent = "adj/store"
		u.Paths.Write = []string{"internal/ledger", "cmd/magus"}
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only be handed paths its parent owns")

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/orphan", func(u *job.Job) {
		u.Paths.Write = []string{"internal/ledger"}
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must name adj/store as its parent")
}

// Clearing drops rows the caller did not write, including the one grading it.
func TestBoundWorkerCannotClearTheLedger(t *testing.T) {
	t.Parallel()

	loc := declared(t, workerRow())

	_, err := boundStore(loc, "adj/store").Clear(t.Context())
	require.Error(t, err)
	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

// Spawning is not a way around the boundary: a child holds no path its parent does not.
func TestChildCarriesEveryWritePathOfItsParent(t *testing.T) {
	t.Parallel()

	parent := job.Job{
		ID: "adj/store",
		Paths: job.Paths{
			Write: []string{"internal/ledger", "types/lease.go"},
			Read:  []string{"internal/ledger", "internal/hint"},
			Deny:  []string{"MAGUS.md"},
		},
		State: job.StateRunning,
	}
	loc := declared(t, parent)

	tests := []struct {
		name  string
		child job.Job
		want  string
	}{
		{
			name:  "inside every boundary",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}, Read: []string{"internal/hint"}, Deny: []string{"MAGUS.md", "go.mod"}}},
		},
		{
			name:  "no focus of its own reads the paths it was handed",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}, Deny: []string{"MAGUS.md"}}},
		},
		{
			name:  "a wider read boundary",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}, Read: []string{"/"}, Deny: []string{"MAGUS.md"}}},
			want:  "may only read what its parent reads",
		},
		{
			name:  "a shorter deny list",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}}},
			want:  "every deny_path its parent carries",
		},
		{
			name:  "carrying a registration it never made",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}, Deny: []string{"MAGUS.md"}}, ReportedBase: "abc123", Registered: 42},
		},
		{
			name:  "graded on the way out",
			child: job.Job{Paths: job.Paths{Write: []string{"internal/ledger"}, Deny: []string{"MAGUS.md"}}, State: job.StatePass},
			want:  "never pass",
		},
		{
			// The guard reads a row whose check IS the gate as owning it, so a child
			// declaring one would be minting a capability its parent does not hold.
			name: "a check the parent's does not name",
			child: job.Job{
				Paths: job.Paths{Write: []string{"internal/ledger"}, Deny: []string{"MAGUS.md"}},
				Check: fixtureCheck(types.LeaseCheck{Target: types.TargetCI, Project: "."}),
			},
			want: "only a lease whose parent runs the gate runs the gate",
		},
		{
			name: "a check of its own that is not the gate",
			child: job.Job{
				Paths: job.Paths{Write: []string{"internal/ledger"}, Deny: []string{"MAGUS.md"}},
				Check: fixtureCheck(types.LeaseCheck{Target: "test", Project: "internal/ledger"}),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			child := tt.child
			child.Parent = "adj/store"
			id := "adj/store/" + strings.ReplaceAll(tt.name, " ", "-")
			stored, err := boundStore(loc, "adj/store").Update(t.Context(), id, func(u *job.Job) { *u = child })
			if tt.want == "" {
				require.NoError(t, err)
				assert.Zero(t, stored.Registered, "a child registers for itself or not at all")
				assert.Empty(t, stored.ReportedBase)
				return
			}
			var refused *job.RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// The server builds one Store at startup and serves every MCP caller from it, so an actor
// frozen at construction grades a worker that bound its checkout afterwards as the server.
func TestStoreGradesTheActorItHasAtEachWrite(t *testing.T) {
	t.Setenv(recorder.EnvBaggage, "")

	loc := Location{StateBase: t.TempDir(), CacheDir: t.TempDir(), Root: t.TempDir()}
	s := NewStore(loc)
	seed(t, s, workerRow())

	require.NoError(t, s.Bind(Caller{}, "adj/other"))

	_, err := s.Update(t.Context(), "adj/store", func(u *job.Job) { u.Agent = job.Instructed("rewritten") })
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused, "the worker bound after construction writes no row but its own")
	_, err = s.Clear(t.Context())
	require.ErrorAs(t, err, &refused)

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, workerRow().Instructions(), rows[0].Instructions())
}

// A process a shared server forks for a remote caller acts as that caller or as nobody, and
// the marker saying so can only take rights away: a worker that sets it on itself to claim
// another lease is outranked by its own checkout's record.
func TestStampedLeaseOnlyDowngrades(t *testing.T) {
	for name, tc := range map[string]struct {
		record, claim, stamped string
		want                   job.Actor
	}{
		"unstamped, nothing claimed":         {"", "", "", job.Actor{}},
		"unstamped, the record wins":         {"adj/store", "adj/other", "", job.Actor{Lease: "adj/store"}},
		"stamped lease":                      {"", "adj/other", "1", job.Actor{Lease: "adj/other"}},
		"stamped absence":                    {"", "", "1", job.Actor{Unstamped: true}},
		"stamped absence under a record":     {"adj/store", "", "1", job.Actor{Unstamped: true}},
		"stamped lease against a record":     {"adj/store", "adj/other", "1", job.Actor{Unstamped: true}},
		"stamped lease the record agrees on": {"adj/store", "adj/store", "1", job.Actor{Lease: "adj/store"}},
	} {
		t.Run(name, func(t *testing.T) {
			loc := Location{StateBase: t.TempDir(), CacheDir: t.TempDir(), Root: t.TempDir()}
			if tc.record != "" {
				require.NoError(t, NewStore(loc).Bind(Caller{}, tc.record))
			}
			t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, tc.claim))
			t.Setenv(EnvStampedLease, tc.stamped)
			assert.Equal(t, tc.want, ActingActor(loc))

			ctx, err := job.WithLease(t.Context(), tc.claim)
			require.NoError(t, err)
			t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=adj/daemon")
			assert.Equal(t, &tc.want, ActingActorFromContext(ctx, loc))
		})
	}
}

// An unstamped caller reads the book and writes nothing in it: every row may be some other
// caller's, and a new one would be a plan nobody can be held to.
func TestUnstampedActorReadsAndWritesNothing(t *testing.T) {
	t.Setenv(recorder.EnvBaggage, "")
	t.Setenv(EnvStampedLease, "1")
	// A checkout with a revision, so the exec below is refused for its caller and not for
	// a missing base.
	loc := tempLocation(t, execRepository(t).Root())
	seed(t, NewStore(loc), workerRow())
	loc.Actor = nil
	s := NewStore(loc)

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)

	for name, write := range map[string]func() error{
		"its row": func() error {
			_, err := s.Update(t.Context(), "adj/store", func(u *job.Job) { u.Paths.Write = u.Paths.Write[:1] })
			return err
		},
		"a new row": func() error {
			_, err := s.Update(t.Context(), "stray", func(u *job.Job) { u.Agent = job.Instructed("a plan of its own") })
			return err
		},
		"an ending": func() error {
			_, err := Exit(t.Context(), s, "adj/store", nil, nil)
			return err
		},
		"exec":   func() error { _, err := s.Exec(t.Context(), "adj/store"); return err },
		"clear":  func() error { _, err := s.Clear(t.Context()); return err },
		"delete": func() error { _, err := s.Delete(t.Context(), "adj/store", true); return err },
	} {
		err := write()
		var refused *job.RefusedError
		require.ErrorAs(t, err, &refused, name)
		assert.True(t, strings.HasPrefix(err.Error(), "job: this call arrived with no lease stamped on it"), "%s: %v", name, err)
		assert.Contains(t, err.Error(), "send the lease you act under", name)
	}

	after, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, []job.Job{rows[0]}, after, "a refused write changes nothing")
}

// The row records who declared it: what the door the write came through put on its
// context (entry point, verified credential, the MCP client as host), plus the OS account.
// Before, registered_by came from an actor origin no door filled, so it held the account alone.
func TestRowRecordsTheDoorThatDeclaredIt(t *testing.T) {
	t.Parallel()

	loc := tempLocation(t, t.TempDir())
	cred := auth.Credential{Kind: auth.KindStored, ID: "3fa9c1d2", Name: "connector-1", Grant: auth.AccessConnector()}
	ctx := recorder.ContextWithHost(recorder.ContextWithCredential(recorder.ContextWithEntryPoint(t.Context(), job.EntryPointMCP), cred), "claude-code")
	row := workerRow()
	stored, err := NewStore(loc).Update(ctx, row.ID, func(cur *job.Job) { *cur = row })
	require.NoError(t, err)
	want := recorder.LocalOrigin(t.Context())
	want.EntryPoint, want.Credential, want.Harness = job.EntryPointMCP, cred.Recorded(), "claude-code"
	require.NotEmpty(t, want.UID, "the OS always answers with a uid")
	assert.Equal(t, want, stored.RegisteredBy, "the door's facts, plus the OS account the store read itself")

	after, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store", func(u *job.Job) {
		u.State = job.StateFail
	})
	require.NoError(t, err)
	assert.Equal(t, stored.RegisteredBy, after.RegisteredBy, "the registrant is the row's, not the last writer's")
}

// An unattributed write is an OBSERVATION the guard makes about somebody else's row, so
// it is the one write the boundary does not apply to: grading it would discard the notice
// exactly when it matters.
func TestUnattributedWriteIsRecordedAcrossLeases(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "held.go"), []byte("package held\n"), 0o644))
	loc := tempLocation(t, root)
	loc.Actor = &job.Actor{}
	seed(t, NewStore(loc), job.Job{ID: "adj/other", Paths: job.Paths{Write: []string{"held.go"}}, State: job.StateRunning})

	require.NoError(t, boundStore(loc, "adj/store").RecordUnattributedWrite(t.Context(), "adj/other", "held.go"))

	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows[0].Unattributed, 1)
	assert.Equal(t, "held.go", rows[0].Unattributed[0].Path)
}

// Shrinking a whole-file lease to a declaration of that same file is a narrower boundary,
// not a wider one, so subset has to admit it even though the two spellings differ as
// strings; widening back out to the whole file is not admitted the same way.
func TestBoundWorkerNarrowsAWriteToADeclaration(t *testing.T) {
	t.Parallel()

	row := job.Job{ID: "adj/magusfile", Paths: job.Paths{Write: []string{"magusfile.buzz"}}, State: job.StateRunning}
	loc := declared(t, row)

	stored, err := boundStore(loc, "adj/magusfile").Update(t.Context(), "adj/magusfile", func(u *job.Job) {
		u.Paths.Write = []string{"magusfile.buzz#lint"}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"magusfile.buzz#lint"}, stored.Paths.Write)

	_, err = boundStore(loc, "adj/magusfile").Update(t.Context(), "adj/magusfile", func(u *job.Job) {
		u.Paths.Write = []string{"magusfile.buzz"}
	})
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused, "widening a claimed declaration back to the whole file is not a shrink")
	assert.Contains(t, err.Error(), "SHRINK paths.write")
}

// Containment is by glob match, not string equality: a glob narrows to the files it matches.
func TestBoundWorkerNarrowsAGlobToItsFiles(t *testing.T) {
	t.Parallel()

	row := job.Job{ID: "adj/globs", Paths: job.Paths{Write: []string{"internal/**/*.go"}}, State: job.StateRunning}
	loc := declared(t, row)

	stored, err := boundStore(loc, "adj/globs").Update(t.Context(), "adj/globs", func(u *job.Job) {
		u.Paths.Write = []string{"internal/job/authorize.go", "internal/job/*_test.go"}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/job/authorize.go", "internal/job/*_test.go"}, stored.Paths.Write)
}

func TestBoundWorkerCannotWidenAGlob(t *testing.T) {
	t.Parallel()

	for _, wider := range []string{"internal/**", "internal/job/*", "internal/job/*.txt", "."} {
		t.Run(wider, func(t *testing.T) {
			t.Parallel()

			row := job.Job{ID: "adj/globs", Paths: job.Paths{Write: []string{"internal/job/*.go"}}, State: job.StateRunning}
			loc := declared(t, row)

			_, err := boundStore(loc, "adj/globs").Update(t.Context(), "adj/globs", func(u *job.Job) {
				u.Paths.Write = []string{wider}
			})
			var refused *job.RefusedError
			require.ErrorAs(t, err, &refused, "%q is not within internal/job/*.go", wider)
			assert.Contains(t, err.Error(), "SHRINK paths.write")
		})
	}
}

func TestChildIsHandedAFileItsParentsGlobMatches(t *testing.T) {
	t.Parallel()

	parent := job.Job{ID: "adj/store", Paths: job.Paths{Write: []string{"internal/job/*.go"}}, State: job.StateRunning}
	loc := declared(t, parent)

	stored, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store/plan", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"internal/job/plan.go"}}}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/job/plan.go"}, stored.Paths.Write)

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/store/wide", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"internal/job/plan.go", "internal/sessions/a.go"}}}
	})
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, err.Error(), "may only be handed paths its parent owns")
}

// A child may be handed one declaration of a file its parent owns whole: that is a
// narrower boundary than the parent's, the same admission [job.Subset] makes for a worker
// shrinking its own row. A child claiming anything beyond what the parent owns is still
// refused.
func TestChildIsHandedADeclarationOfItsParentsFile(t *testing.T) {
	t.Parallel()

	parent := job.Job{ID: "adj/store", Paths: job.Paths{Write: []string{"magusfile.buzz"}}, State: job.StateRunning}
	loc := declared(t, parent)

	stored, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store/lint", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"magusfile.buzz#lint"}}}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"magusfile.buzz#lint"}, stored.Paths.Write)

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/store/extra", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"magusfile.buzz#lint", "other.go"}}}
	})
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused, "a child claims more than its parent owns when it also names other.go")
	assert.Contains(t, err.Error(), "may only be handed paths its parent owns")
}

// A child breaks at most what its parent may: handing out breaks the parent lacks would mint
// the authority the parent's own row is refused.
func TestChildBreaksOnlyWhatItsParentMayBreak(t *testing.T) {
	t.Parallel()

	parent := job.Job{ID: "adj/store", Paths: job.Paths{Write: []string{"internal/ledger"}}, Breaks: []string{"--old-flag"}, State: job.StateRunning}
	loc := declared(t, parent)

	stored, err := boundStore(loc, "adj/store").Update(t.Context(), "adj/store/a", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"internal/ledger"}}, Breaks: []string{"--old-flag"}}
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"--old-flag"}, stored.Breaks)

	_, err = boundStore(loc, "adj/store").Update(t.Context(), "adj/store/b", func(u *job.Job) {
		*u = job.Job{Parent: "adj/store", Paths: job.Paths{Write: []string{"internal/ledger"}}, Breaks: []string{"--old-flag", "api.Open"}}
	})
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, err.Error(), "may only break what its parent may break")
}

// A verdict is graded by the store, not only by Wait's door: a holder passes a row below
// its lease and nothing else, and a verdict carries no other change.
func TestAuthorizeGradesAHoldersVerdict(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	holder := job.Actor{Lease: "root/worker"}
	outside := "a holder grades only the rows below its own lease, never its own, a sibling's or an ancestor's"
	for name, tc := range map[string]struct {
		target string
		apply  func(*job.Job)
		want   error
	}{
		"a child passes": {
			target: "root/worker/child",
			apply:  func(row *job.Job) { row.State = job.StatePass },
		},
		"its own row": {target: "root/worker", want: refuse(holder, "root/worker", outside)},
		"a sibling":   {target: "root/sibling", want: refuse(holder, "root/sibling", outside)},
		"an ancestor": {target: "root", want: refuse(holder, "root", outside)},
		"unrelated":   {target: "other", want: refuse(holder, "other", outside)},
		"a child fails": {
			target: "root/worker/child",
			apply:  func(row *job.Job) { row.State = job.StateFail },
			want:   refuse(holder, "root/worker/child", "a verdict moves a row to pass and changes nothing else, and this one changes state"),
		},
		"a pass that widens the child": {
			target: "root/worker/child",
			apply: func(row *job.Job) {
				row.State = job.StatePass
				row.Paths.Write = append(row.Paths.Write, "cmd/magus")
			},
			want: refuse(holder, "root/worker/child", "a verdict moves a row to pass and changes nothing else, and this one changes paths.write"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			rows := lineage(lineageRow("root/worker/child", "root/worker"))
			loc := declared(t, rows...)
			apply := tc.apply
			if apply == nil {
				apply = func(row *job.Job) { row.State = job.StatePass }
			}

			_, err := boundStore(loc, holder.Lease).Mutate(t.Context(), tc.target, job.AsVerdict, func(row *job.Job, _ bool, _ int64) error {
				apply(row)
				return nil
			})

			want := map[string]job.State{}
			for _, row := range rows {
				want[row.ID] = job.StateRunning
			}
			if tc.want == nil {
				require.NoError(t, err)
				want[tc.target] = job.StatePass
			} else {
				assert.Equal(t, tc.want, err)
			}
			assert.Equal(t, want, jobStates(t, loc))
		})
	}
}

// The lease a ctx carries is the claim of the process that asked, so it beats the
// environment; a ctx stamped with no lease, as the daemon stamps a client that sent none,
// never falls back to the daemon's own BAGGAGE. Only an unstamped ctx reads BAGGAGE, and
// the checkout's record outranks every claim.
func TestRunLeaseResolvesTheStampedLeaseBeforeTheEnvironment(t *testing.T) {
	type answer struct {
		Lease string
		From  job.LeaseSource
	}
	for name, tc := range map[string]struct {
		unstamped                 bool
		forwarded, baggage, bound string
		want                      answer
	}{
		"nothing":                          {unstamped: true},
		"an unstamped ctx reads BAGGAGE":   {unstamped: true, baggage: "fleet/env", want: answer{"fleet/env", job.LeaseSourceEnvironment}},
		"a stamped absence over BAGGAGE":   {baggage: "fleet/env"},
		"the forwarded lease":              {forwarded: "fleet/client", want: answer{"fleet/client", job.LeaseSourceEnvironment}},
		"the forwarded lease over BAGGAGE": {forwarded: "fleet/client", baggage: "fleet/env", want: answer{"fleet/client", job.LeaseSourceEnvironment}},
		"the record over a claim":          {forwarded: "fleet/client", bound: "fleet/bound", want: answer{"fleet/bound", job.LeaseSourceContested}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(recorder.EnvBaggage, "")
			if tc.baggage != "" {
				t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, tc.baggage))
			}
			cacheDir := t.TempDir()
			if tc.bound != "" {
				require.NoError(t, NewStore(placeAt(t, cacheDir)).Bind(Caller{}, tc.bound))
			}

			ctx := t.Context()
			if !tc.unstamped {
				var err error
				ctx, err = job.WithLease(ctx, tc.forwarded)
				require.NoError(t, err)
			}
			lease, from := RunLease(ctx, placeAt(t, cacheDir))
			assert.Equal(t, tc.want, answer{lease, from})
		})
	}
}

// The footprint cache keys on the build, so a view that writes as another actor must keep
// the build or it would silently recompute every footprint.
func TestAsKeepsTheBuildTheFootprintCacheKeysOn(t *testing.T) {
	t.Parallel()

	s := NewStore(Location{StateBase: t.TempDir(), Root: t.TempDir(), Build: testBuild})
	assert.Equal(t, testBuild, s.footprintCache().build)
	assert.Equal(t, testBuild, s.As(job.Actor{Lease: "wave/worker"}).footprintCache().build)
}

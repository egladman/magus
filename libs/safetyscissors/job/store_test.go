package job

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/reagent/object"
)

type StoreSuite struct {
	suite.Suite
	dir string
}

func TestStoreSuite(t *testing.T) { suite.Run(t, new(StoreSuite)) }

func (s *StoreSuite) SetupTest() { s.dir = s.T().TempDir() }

func (s *StoreSuite) open(opts ...Option) *Store {
	st, err := Open(s.T().Context(), Config{Dir: s.dir}, append(writable(), opts...)...)
	s.Require().NoError(err)
	return st
}

// writable is opts with the seams every write needs: an unbound actor, a notice sink and
// the tests' check spec.
func writable(opts ...Option) []Option {
	return append([]Option{WithActor(func() Actor { return Actor{} }), WithNotices(func(Notice) {}), testCheckSpec()}, opts...)
}

func (s *StoreSuite) TestObserverReportsOneResultPerLedgerWrite() {
	ctx := s.T().Context()
	var results []WriteResult
	st := s.open(WithWriteObserver(func(_ context.Context, result WriteResult) {
		results = append(results, result)
	}))
	s.Require().NoError(st.Rewrite(ctx, func(f *Rows) error {
		f.Jobs = []Job{{ID: "a", State: StateDeclared}, {ID: "b", State: StateDeclared}}
		return nil
	}))
	s.Require().NoError(st.Rewrite(ctx, func(*Rows) error { return nil }))
	s.Require().NoError(st.Rewrite(ctx, func(*Rows) error { return ErrSkipWrite }))
	_, err := st.Delete(ctx, "a", false)
	s.Require().NoError(err)
	_, err = st.Clear(ctx)
	s.Require().NoError(err)
	s.Equal([]WriteResult{
		{action: "rewrite", Committed: true},
		{action: "delete", ID: "a", Committed: true},
		{action: "clear", Committed: true},
	}, results)
}

func (s *StoreSuite) TestAStoreWithNoActorRefusesAWrite() {
	st, err := Open(s.T().Context(), Config{Dir: s.dir}, WithNotices(func(Notice) {}))
	s.Require().NoError(err)

	_, err = st.Update(s.T().Context(), "a", func(*Job) {})

	refused, ok := errors.AsType[*UnconfiguredError](err)
	s.Require().True(ok, err)
	s.Equal("WithActor", refused.Option)
	s.NoFileExists(filepath.Join(s.dir, jobsFileName))
}

func (s *StoreSuite) TestAStoreWithNoNoticesRefusesAWrite() {
	st, err := Open(s.T().Context(), Config{Dir: s.dir}, WithActor(func() Actor { return Actor{} }))
	s.Require().NoError(err)

	_, err = st.Update(s.T().Context(), "a", func(*Job) {})

	refused, ok := errors.AsType[*UnconfiguredError](err)
	s.Require().True(ok, err)
	s.Equal("WithNotices", refused.Option)
}

func (s *StoreSuite) TestAPinnedActorNeedsNoActorOption() {
	st, err := Open(s.T().Context(), Config{Dir: s.dir}, WithNotices(func(Notice) {}), testCheckSpec())
	s.Require().NoError(err)

	_, err = st.As(Actor{}).Update(s.T().Context(), "a", func(*Job) {})

	s.NoError(err)
}

func (s *StoreSuite) TestARewriteLeavingTwoRowsUnderOneIDIsRefused() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)

	err = st.Rewrite(s.T().Context(), func(f *Rows) error {
		f.Jobs = append(f.Jobs, f.Jobs[0].Clone())
		return nil
	})

	refused, ok := errors.AsType[*DuplicateRowError](err)
	s.Require().True(ok, err)
	s.Equal("a", refused.ID)
	rows, err := st.List(s.T().Context(), IncludingEnded(), Swept())
	s.Require().NoError(err)
	s.Len(rows, 1)
}

func (s *StoreSuite) TestListKeepsOnlyTheEndedRowsALiveRowNames() {
	st := s.open()
	ctx := s.T().Context()
	for id, state := range map[string]State{"root": StatePass, "dep": StatePass, "stray": StateNoReturn} {
		_, err := st.Update(ctx, id, func(j *Job) { j.State = state })
		s.Require().NoError(err)
	}
	_, err := st.Update(ctx, "live", func(j *Job) {
		j.State, j.Parent, j.DependsOn = StateRunning, "root", []string{"dep"}
	})
	s.Require().NoError(err)

	rows, err := st.List(ctx, IncludingNamed())

	s.Require().NoError(err)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	s.ElementsMatch([]string{"root", "dep", "live"}, ids, "an ended row nothing live names is not listed")
}

func (s *StoreSuite) TestListSkipsEndedRowsAndTheSweepByDefault() {
	swept := 0
	st := s.open(WithSweep(func(_ context.Context, rows Rows) (Rows, error) { swept++; return rows, nil }))
	ctx := s.T().Context()
	_, err := st.Update(ctx, "live", func(j *Job) { j.State = StateRunning })
	s.Require().NoError(err)
	_, err = st.Update(ctx, "done", func(j *Job) { j.State = StateNoReturn })
	s.Require().NoError(err)

	rows, err := st.List(ctx)
	s.Require().NoError(err)
	s.Require().Len(rows, 1)
	s.Equal("live", rows[0].ID)
	s.Zero(swept)

	rows, err = st.List(ctx, IncludingEnded())
	s.Require().NoError(err)
	s.Len(rows, 2)
	s.Zero(swept)

	_, err = st.List(ctx, Swept())
	s.Require().NoError(err)
	s.Equal(1, swept)
}

func (s *StoreSuite) TestAWriteReadsTheStoresClock() {
	at := time.Unix(1_700_000_000, 0)
	st := s.open(WithClock(func() time.Time { return at }))

	row, err := st.Update(s.T().Context(), "a", func(*Job) {})

	s.Require().NoError(err)
	s.Equal(at.Unix(), row.Updated)
}

func (s *StoreSuite) TestACancelledReadStopsWaitingOnAnAppendInFlight() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, jobsFileName), []byte(`{"api_version":`), 0o600))
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()

	_, err := s.open().List(ctx, IncludingEnded(), Swept())

	s.ErrorIs(err, context.Canceled)
}

func (s *StoreSuite) TestOpenRefusesNoDirectory() {
	_, err := Open(s.T().Context(), Config{Dir: " "})

	refused, ok := errors.AsType[*ConfigError](err)
	s.Require().True(ok, err)
	s.Equal("Dir", refused.Field)
}

func (s *StoreSuite) TestOpenRefusesEveryNilOptionAtOnce() {
	_, err := Open(s.T().Context(), Config{Dir: s.dir}, WithActor(nil), WithNotices(nil), WithRoot(""),
		WithMigrations("safetyscissors.job/v1alpha2", nil), WithCredentialKinds(), WithVerifier(nil))

	var refused []string
	for _, e := range err.(interface{ Unwrap() []error }).Unwrap() {
		opt, ok := errors.AsType[*OptionError](e)
		s.Require().True(ok, "%v is an OptionError", e)
		refused = append(refused, opt.Option)
	}
	s.Equal([]string{"WithActor", "WithNotices", "WithRoot", "WithMigrations", "WithCredentialKinds", "WithVerifier"}, refused)
}

func (s *StoreSuite) TestAnUnopenedStoreFailsEveryOperation() {
	cause := errors.New("no state dir")
	st := Unopened(cause)

	_, err := st.List(s.T().Context(), IncludingEnded(), Swept())
	s.ErrorIs(err, cause)
	_, err = st.Update(s.T().Context(), "a", func(*Job) {})
	s.ErrorIs(err, cause, "an unplaceable store never reads as an empty ledger")
}

func (s *StoreSuite) TestAnAbsentFileIsAnEmptyLedger() {
	rows, err := s.open().List(s.T().Context(), IncludingEnded(), Swept())

	s.Require().NoError(err)
	s.Empty(rows)
}

func (s *StoreSuite) TestUpdateCreatesAndMergesARow() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Paths.Write = []string{"a.go"} })
	s.Require().NoError(err)

	row, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Parent = "root" })

	s.Require().NoError(err)
	s.Equal(StateDeclared, row.State, "a declaration naming no state is stored declared")
	s.Equal([]string{"a.go"}, row.Paths.Write, "a merge keeps what it does not change")
	s.Equal("root", row.Parent)
	s.Equal(2, row.Generation, "changing the declared spec moves the generation")
}

func (s *StoreSuite) TestARowWithNoIDIsRefused() {
	_, err := s.open().Update(s.T().Context(), " ", func(*Job) {})

	s.ErrorIs(err, ErrNoID)
}

func (s *StoreSuite) TestTheFileIsStampedWithTheModuleGroup() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)

	raw, err := os.ReadFile(filepath.Join(s.dir, jobsFileName))
	s.Require().NoError(err)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	s.Require().Len(lines, 2)
	s.Contains(lines[0], `"api_version":"safetyscissors.job/v1alpha1","kind":"JobList"`)
	s.Contains(lines[1], `"api_version":"safetyscissors.job/v1alpha1","kind":"Job"`)
}

func (s *StoreSuite) TestALineOfAnotherGroupIsRefused() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, jobsFileName),
		[]byte(`{"api_version":"batch.magus/v1alpha1","kind":"JobList"}`+"\n"), 0o600))

	_, err := s.open().List(s.T().Context(), IncludingEnded(), Swept())

	var version *RecordVersionError
	s.Require().ErrorAs(err, &version)
	s.Equal(1, version.Line)
}

// A file an older build wrote, keyed in camelCase, names no api_version, so it is
// refused rather than read as an empty plan.
func (s *StoreSuite) TestAnOlderBuildsCamelCaseFileIsRefused() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, jobsFileName),
		[]byte(`{"apiVersion":"safetyscissors.job/v1alpha1","kind":"JobList"}`+"\n"+
			`{"apiVersion":"safetyscissors.job/v1alpha1","kind":"Job","metadata":{"name":"a"},"spec":{"readOnly":true},"status":{"created":1,"updated":1}}`+"\n"), 0o600))

	_, err := s.open().List(s.T().Context(), IncludingEnded(), Swept())

	var refused *RecordVersionError
	s.Require().ErrorAs(err, &refused)
	s.Equal(1, refused.Line)
	s.Empty(refused.Got)
}

func (s *StoreSuite) TestAFileAtANewerStoreVersionIsRefused() {
	ctx := s.T().Context()
	const next = "safetyscissors.job/v1alpha3"
	current := s.open(WithMigrations(next, func(_ context.Context, path string, from object.Version, _ []codeclines.Entry) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(path, []byte(strings.Replace(string(data), string(from), next, 1)), 0o600)
	}))
	snapshot := func() map[string]string {
		files := map[string]string{}
		for _, name := range []string{jobsFileName, attemptsFileName, grantsFileName, gradesFileName} {
			data, err := os.ReadFile(filepath.Join(s.dir, name))
			s.Require().NoError(err)
			files[name] = string(data)
		}
		return files
	}
	var before map[string]string
	old := s.open(WithTree(func(context.Context) (string, error) {
		// Upgrade between Grade reading the job and committing its verdict.
		_, err := current.Read(ctx)
		s.Require().NoError(err)
		before = snapshot()
		return "tree", nil
	}))
	row, err := old.Update(ctx, "a", func(row *Job) { row.State = StateRunning })
	s.Require().NoError(err)
	ended := Attempt{Job: "a", N: 1, Status: AttemptStatus{Started: 1, Ended: 2, End: AttemptEndExit}}
	s.Require().NoError(old.RecordAttempt(ctx, ended))
	_, err = old.Grant(ctx, row.ID, "once", 0)
	s.Require().NoError(err)
	_, err = old.record(ctx, run{job: row.ID})
	s.Require().NoError(err)

	_, err = old.Grade(ctx, row.ID, nil)
	var newer *NewerWriterError
	s.Require().ErrorAs(err, &newer)
	s.Equal(object.Version(next), newer.Found)
	s.Equal(APIVersion, newer.Known)
	_, err = old.List(ctx, IncludingEnded(), Swept())
	s.Require().ErrorAs(err, &newer)
	s.Require().ErrorAs(old.Rewrite(ctx, func(*Rows) error {
		s.FailNow("an older writer entered the rewrite")
		return nil
	}), &newer)
	ended.N++
	s.Require().ErrorAs(old.RecordAttempt(ctx, ended), &newer)
	_, err = old.ChangeLiveAttempt(ctx, row.ID, func(*Attempt) bool {
		s.FailNow("an older writer began changing the attempt")
		return true
	})
	s.Require().ErrorAs(err, &newer)
	_, err = old.Revoke(ctx, row.ID, "once")
	s.Require().ErrorAs(err, &newer)
	spent, err := old.ConsumeGrant(ctx, row, "once")
	s.Require().ErrorAs(err, &newer)
	s.False(spent)
	s.Equal(before, snapshot())

	spent, err = current.ConsumeGrant(ctx, row, "once")
	s.Require().NoError(err)
	s.True(spent)
}

func (s *StoreSuite) TestAnOlderFileIsMigratedUnderTheLock() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, jobsFileName),
		[]byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"JobList"}`+"\n"), 0o600))
	var found []object.Version
	migrate := func(_ context.Context, path string, from object.Version, _ []codeclines.Entry) error {
		found = append(found, from)
		return os.WriteFile(path, []byte(`{"api_version":"safetyscissors.job/v1alpha2","kind":"JobList"}`+"\n"), 0o600)
	}

	st := s.open(WithMigrations("safetyscissors.job/v1alpha2", migrate))
	_, err := st.PinAuthorities(s.T().Context())
	s.Require().Error(err)
	s.Empty(found, "a pin lookup must not migrate the ledger")
	f, err := st.Read(s.T().Context())

	s.Require().NoError(err)
	s.Equal([]object.Version{"safetyscissors.job/v1alpha1"}, found)
	s.Equal(object.Version("safetyscissors.job/v1alpha2"), f.Version, "the header's api_version is the store version")

	stale := s.open(WithMigrations(APIVersion, func(context.Context, string, object.Version, []codeclines.Entry) error {
		return nil // A successful callback alone does not prove that the header matches.
	}))
	_, err = stale.Update(s.T().Context(), "a", func(*Job) { s.FailNow("incompatible header after migration") })
	s.Require().ErrorAs(err, new(*NewerWriterError))
}

func (s *StoreSuite) TestAStoreVersionThatDoesNotParseIsRefused() {
	_, err := Open(s.T().Context(), Config{Dir: s.dir},
		WithMigrations("v2", func(context.Context, string, object.Version, []codeclines.Entry) error { return nil }))

	s.Require().ErrorContains(err, `job: option WithMigrations: api version "v2" is not group`)
}

// A reader that saw the older file before the lock, and finds another writer migrated
// it while it waited, migrates nothing from what it read.
func (s *StoreSuite) TestAMigrationReReadsTheFileUnderTheLock() {
	path := filepath.Join(s.dir, jobsFileName)
	s.Require().NoError(os.WriteFile(path, []byte(`{"api_version":"safetyscissors.job/v1alpha1","kind":"JobList"}`+"\n"), 0o600))
	migrated := 0
	migrate := func(context.Context, string, object.Version, []codeclines.Entry) error {
		migrated++
		return nil
	}
	held := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_ = codec.WithLock(s.T().Context(), path+".lock", time.Second, func() error {
			close(held)
			<-release
			return os.WriteFile(path, []byte(`{"api_version":"safetyscissors.job/v1alpha2","kind":"JobList"}`+"\n"), 0o600)
		})
	}()
	<-held
	done := make(chan error, 1)
	go func() {
		st, err := Open(s.T().Context(), Config{Dir: s.dir}, append(writable(), WithMigrations("safetyscissors.job/v1alpha2", migrate))...)
		if err != nil {
			done <- err
			return
		}
		_, err = st.List(s.T().Context(), IncludingEnded(), Swept())
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)

	s.Require().NoError(<-done)
	s.Zero(migrated, "the file another writer migrated under the lock is not migrated again")
}

func (s *StoreSuite) TestTheDocumentAnOlderWriterKeptIsRefused() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, documentFileName), []byte(`{}`), 0o600))

	_, err := s.open().List(s.T().Context(), IncludingEnded(), Swept())

	var legacy *LegacyDocumentError
	s.Require().ErrorAs(err, &legacy)
	s.Equal(filepath.Join(s.dir, documentFileName), legacy.Document)
}

func (s *StoreSuite) TestARowRequiringAnUnknownFeatureIsReadButNotWritten() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)
	s.Require().NoError(st.Rewrite(s.T().Context(), func(f *Rows) error {
		f.Jobs[0].Requires = []string{"never-implemented"}
		return nil
	}))

	rows, err := st.List(s.T().Context(), IncludingEnded(), Swept())
	s.Require().NoError(err)
	s.Require().Len(rows, 1)
	_, err = st.PinAuthorities(s.T().Context())
	s.Require().ErrorAs(err, new(*NewerRecordsError))
	_, err = st.Update(s.T().Context(), "a", func(r *Job) { r.Parent = "p" })

	var newer *NewerRecordsError
	s.Require().ErrorAs(err, &newer)
	s.Equal([]string{"never-implemented"}, newer.Lacks)
}

func (s *StoreSuite) TestErrorWrapSeesTheStoresOwnRefusals() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, documentFileName), []byte(`{}`), 0o600))
	coded := errors.New("coded")

	_, err := s.open(WithErrorWrap(func(err error) error { return errors.Join(coded, err) })).List(s.T().Context(), IncludingEnded(), Swept())

	s.ErrorIs(err, coded)
}

func (s *StoreSuite) TestASkippedRewriteWritesNothing() {
	st := s.open()

	s.Require().NoError(st.Rewrite(s.T().Context(), func(*Rows) error { return ErrSkipWrite }))

	s.NoFileExists(filepath.Join(s.dir, jobsFileName))
}

func (s *StoreSuite) TestRetentionRunsInsideEveryRewrite() {
	var seen int
	st := s.open(WithRetention(func(_ context.Context, f *Rows, _ time.Time) error {
		seen = len(f.Jobs)
		f.Jobs = nil
		return nil
	}))
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)

	rows, err := st.List(s.T().Context(), IncludingEnded(), Swept())

	s.Require().NoError(err)
	s.Equal(1, seen)
	s.Empty(rows, "the pass dropped the row before the write")
}

func (s *StoreSuite) TestAFencedWriteTouchesNoFile() {
	ctx := s.T().Context()
	var fenced error
	st := s.open(WithWriteFence(func(context.Context) error { return fenced }))
	_, err := st.Update(ctx, "a", func(*Job) {})
	s.Require().NoError(err)
	before, err := os.ReadDir(s.dir)
	s.Require().NoError(err)
	rows, err := os.ReadFile(filepath.Join(s.dir, jobsFileName))
	s.Require().NoError(err)
	fenced = errors.New("stale")

	_, err = st.Update(ctx, "b", func(*Job) {})
	s.Require().ErrorIs(err, fenced, "a row write")
	err = st.RecordAttempt(ctx, Attempt{Job: "a", N: 1, Status: AttemptStatus{Started: 1, Ended: 2, End: AttemptEndExit}})
	s.Require().ErrorIs(err, fenced, "a log append")

	after, err := os.ReadDir(s.dir)
	s.Require().NoError(err)
	s.Equal(baseNamesOf(before), baseNamesOf(after), "no attempts log, no lock file")
	unchanged, err := os.ReadFile(filepath.Join(s.dir, jobsFileName))
	s.Require().NoError(err)
	s.Equal(rows, unchanged)
}

func baseNamesOf(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func (s *StoreSuite) TestClearArchivesWhatItDrops() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)

	dropped, err := st.Clear(s.T().Context())

	s.Require().NoError(err)
	s.Equal(1, dropped)
	archives, err := filepath.Glob(filepath.Join(s.dir, "jobs-*.jsonl"))
	s.Require().NoError(err)
	s.Len(archives, 1)
}

func (s *StoreSuite) TestTwoDropsWithinASecondKeepBothArchives() {
	ctx := s.T().Context()
	st := s.open(WithClock(func() time.Time { return time.Unix(100, 0) }))
	for _, id := range []string{"a", "b"} {
		_, err := st.Update(ctx, id, func(*Job) {})
		s.Require().NoError(err)
		s.Require().NoError(st.appendAttempts(ctx, Attempt{Job: id, N: 1}))
		_, err = st.Delete(ctx, id, true)
		s.Require().NoError(err)
	}

	rows, err := filepath.Glob(filepath.Join(s.dir, "jobs-19700101T000140Z*.jsonl"))
	s.Require().NoError(err)
	s.ElementsMatch([]string{
		"jobs-19700101T000140Z.jsonl", "jobs-19700101T000140Z.attempts.jsonl",
		"jobs-19700101T000140Z-2.jsonl", "jobs-19700101T000140Z-2.attempts.jsonl",
	}, baseNames(rows))
	for _, stem := range []string{"jobs-19700101T000140Z", "jobs-19700101T000140Z-2"} {
		read, err := codeclines.Read(filepath.Join(s.dir, stem+".jsonl"))
		s.Require().NoError(err)
		s.Len(read.Lines, 2, "%s holds its header and the one row it dropped", stem)
	}
}

func baseNames(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, filepath.Base(p))
	}
	return out
}

func (s *StoreSuite) TestAnEntryIsRecordedOnceAndConsumed() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Paths.Write = []string{"internal/x"} })
	s.Require().NoError(err)

	row, err := st.Enter(s.T().Context(), "a", "internal/x/y.go")
	s.Require().NoError(err)
	s.Require().Len(row.Entries, 1)
	_, err = st.Enter(s.T().Context(), "a", "internal/x/y.go")
	s.ErrorContains(err, "already has an entry")

	ctx := s.T().Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			<-start
			results <- st.ConsumeEntry(ctx, "a", "internal/x/y.go")
		}()
	}
	close(start)
	var failed []error
	for range cap(results) {
		if err := <-results; err != nil {
			failed = append(failed, err)
		}
	}
	s.Require().Len(failed, 1, "only one caller can consume the entry")
	s.ErrorContains(failed[0], "has no open entry")
	rows, err := st.List(s.T().Context(), IncludingEnded(), Swept())
	s.Require().NoError(err)
	_, open := OpenEntry(rows[0], "internal/x/y.go")
	s.False(open, "a consumed entry is no longer open")
}

func (s *StoreSuite) TestAnUnattributedWriteToNoRowIsDropped() {
	s.NoError(s.open().RecordUnattributedWrite(s.T().Context(), "nobody", "a.go"))
}

// The guard notes every write it grades, so an unbounded list would make a long editing
// session against a declared plan grow the store without limit.
func (s *StoreSuite) TestUnattributedWritesKeepTheNewest() {
	st := s.open()
	const over = 5
	var owned []string
	for i := range maxUnattributedWrites + over {
		owned = append(owned, fmt.Sprintf("f%d.go", i))
	}
	_, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Paths.Write = owned })
	s.Require().NoError(err)
	for _, p := range owned {
		s.Require().NoError(st.RecordUnattributedWrite(s.T().Context(), "a", p))
	}

	rows, err := st.List(s.T().Context(), IncludingEnded(), Swept())
	s.Require().NoError(err)
	kept := rows[0].Unattributed
	s.Require().Len(kept, maxUnattributedWrites)
	s.Equal(fmt.Sprintf("f%d.go", over), kept[0].Path, "the oldest are dropped")
	s.Equal(fmt.Sprintf("f%d.go", maxUnattributedWrites+over-1), kept[len(kept)-1].Path)
}

func (s *StoreSuite) TestAReleaseOfARootlessStoreIsAbsent() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Paths.Write = []string{"a.go"} })
	s.Require().NoError(err)

	row, err := st.Update(s.T().Context(), "a", func(r *Job) { r.Paths.Write = nil })

	s.Require().NoError(err)
	s.Require().Len(row.Releases, 1)
	s.Equal(DigestAbsent, row.Releases[0].Digest)
}

func (s *StoreSuite) TestARewriteDroppingAnUnfinishedAttemptLineIsANotice() {
	var notices []Notice
	st := s.open(WithNotices(func(n Notice) { notices = append(notices, n) }))
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)
	path := filepath.Join(s.dir, attemptsFileName)
	s.Require().NoError(os.WriteFile(path, []byte(`{"api_version":`), 0o600))

	s.Require().NoError(st.appendAttempts(s.T().Context(), Attempt{Job: "a", N: 1}))

	s.Contains(notices, Notice{Path: path, Text: "line 1 was one no writer finished; the rewrite dropped it"})
	tries, err := st.Attempts(s.T().Context())
	s.Require().NoError(err)
	s.Len(tries, 1, "the append landed after the rewrite")
}

// The tries end before the row does, so a drop whose tries could not end keeps the row
// rather than leave tries a later job under the id would inherit.
func (s *StoreSuite) TestARowWhoseTriesCannotEndIsKept() {
	ctx := s.T().Context()
	st := s.open()
	_, err := st.Update(ctx, "a", func(*Job) {})
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, attemptsFileName), []byte("not json\n"), 0o600))

	err = st.Rewrite(ctx, func(f *Rows) error {
		f.Jobs = nil
		return nil
	})

	s.Require().ErrorIs(err, codeclines.ErrUndecodable)
	rows, err := st.List(ctx, IncludingEnded(), Swept())
	s.Require().NoError(err)
	s.Len(rows, 1)
}

func (s *StoreSuite) TestAttemptsLiveBesideTheRows() {
	st := s.open()
	_, err := st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)

	s.Require().NoError(st.appendAttempts(s.T().Context(), Attempt{Job: "a", N: 1, Status: AttemptStatus{Started: 3}}))
	_, err = st.Delete(s.T().Context(), "a", true)
	s.Require().NoError(err)

	tries, err := st.Attempts(s.T().Context())
	s.Require().NoError(err)
	s.Empty(tries, "a dropped row's tries end with it")
	archives, err := filepath.Glob(filepath.Join(s.dir, "jobs-*.attempts.jsonl"))
	s.Require().NoError(err)
	s.Len(archives, 1, "the archive keeps the dropped row's tries")
}

func (s *StoreSuite) TestAnAttemptOfAnotherVersionIsRefused() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, attemptsFileName),
		[]byte(`{"api_version":"safetyscissors.job/v1alpha99","kind":"Attempt","spec":{"job":"a","n":1},"status":{}}`+"\n"), 0o600))

	_, err := s.open().Attempts(s.T().Context())

	var newer *NewerRecordsError
	s.Require().ErrorAs(err, &newer)
	s.Equal("attempt 1 of a", newer.Record)

	st := s.open()
	ctx := s.T().Context()
	_, err = st.Update(ctx, "b", func(*Job) {})
	s.Require().NoError(err)
	err = st.RecordAttempt(ctx, Attempt{Job: "b", N: 1, Status: AttemptStatus{Started: 1, Ended: 2, End: AttemptEndExit}})
	s.Require().ErrorAs(err, &newer, "a write for another job can compact the unknown attempt")
}

func (s *StoreSuite) TestARowThatEndsClosesItsRunningTry() {
	ctx := s.T().Context()
	st := s.open(WithClock(func() time.Time { return time.Unix(100, 0) }))
	for _, id := range []string{"a", "b"} {
		_, err := st.Update(ctx, id, func(*Job) {})
		s.Require().NoError(err)
		s.Require().NoError(st.appendAttempts(ctx, Attempt{Job: id, N: 1, Status: AttemptStatus{Started: 3}}))
	}

	_, err := st.Update(ctx, "a", func(row *Job) { row.State = StateNoReturn })
	s.Require().NoError(err)

	tries, err := st.Attempts(ctx)
	s.Require().NoError(err)
	live := NewAttempts(tries)
	s.Equal(AttemptStatus{Started: 3, Ended: 100, End: AttemptEndJob}, live.Live("a").Status)
	s.True(live.Live("b").Running(), "a row still working keeps its try open")
}

func (s *StoreSuite) TestAnEndObservedAfterTheStoreClosedTheTryReplacesIt() {
	ctx := s.T().Context()
	st := s.open(WithClock(func() time.Time { return time.Unix(100, 0) }))
	_, err := st.Update(ctx, "a", func(*Job) {})
	s.Require().NoError(err)
	s.Require().NoError(st.appendAttempts(ctx, Attempt{Job: "a", N: 1, Status: AttemptStatus{Started: 3}}))
	_, err = st.Update(ctx, "a", func(row *Job) { row.State = StateNoReturn })
	s.Require().NoError(err)

	kept, err := st.ChangeLiveAttempt(ctx, "a", func(*Attempt) bool { return false })
	s.Require().NoError(err)
	s.Equal(AttemptEndJob, kept.Status.End, "an unchanged try keeps the store's end")
	ended, err := st.ChangeLiveAttempt(ctx, "a", func(a *Attempt) bool {
		if a.Status.Ended != 0 {
			return false
		}
		a.Status.Ended, a.Status.End = 101, AttemptEndExit
		return true
	})
	s.Require().NoError(err)

	s.Equal(AttemptStatus{Started: 3, Ended: 101, End: AttemptEndExit}, ended.Status)
	tries, err := st.Attempts(ctx)
	s.Require().NoError(err)
	s.Equal(ended.Status, NewAttempts(tries).Live("a").Status)
}

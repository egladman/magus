package recordlog

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type TxSuite struct {
	suite.Suite
	path string
	s    *Store[env]
}

func TestTx(t *testing.T) { suite.Run(t, new(TxSuite)) }

func (s *TxSuite) SetupTest() {
	s.path = filepath.Join(s.T().TempDir(), "envs")
	s.s = openEnvs(s.T(), s.path)
}

func (s *TxSuite) lines() int { return len(splitLines(s.T(), s.path)) }

func (s *TxSuite) TestUpdateChangesOneRecord() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Version: "v1"}))
	require.NoError(s.T(), s.s.Update(ctx, "a", func(e *env) error {
		e.Version = "v2"
		return nil
	}))
	got, err := s.s.Get(s.T().Context(), "a")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), env{Name: "a", Version: "v2"}, got)
}

func (s *TxSuite) TestAMissingKeyIsAnError() {
	ctx := s.T().Context()
	for range 2 {
		_, err := s.s.Get(ctx, "a")
		require.ErrorIs(s.T(), err, ErrNotFound)
		require.ErrorIs(s.T(), s.s.Update(ctx, "a", func(*env) error {
			s.Fail("ran without a record")
			return nil
		}), ErrNotFound)
		require.ErrorIs(s.T(), s.s.Delete(ctx, "a"), ErrNotFound)
		require.NoError(s.T(), s.s.Put(ctx, env{Name: "b"}))
	}
	assert.Equal(s.T(), 2, s.lines(), "the header and the put")
}

func (s *TxSuite) TestATransactionIsOneLine() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "staging", Version: "v2"}))
	before := s.lines()
	require.NoError(s.T(), s.s.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error {
		staging, err := tx.Get("staging")
		if err != nil {
			return err
		}
		return errors.Join(tx.Put(env{Name: "production", Version: staging.Version}), tx.Delete("staging"))
	}))
	assert.Equal(s.T(), before+1, s.lines())
	got, err := s.s.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "production", Version: "v2"}}, got)
}

func (s *TxSuite) TestReadsSeeTheTransactionsOwnChanges() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a"}, env{Name: "b"}, env{Name: "c"}))
	require.NoError(s.T(), s.s.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error {
		require.NoError(s.T(), tx.Put(env{Name: "a", Version: "v2"}))
		require.NoError(s.T(), tx.Delete("b"))
		_, err := tx.Get("b")
		require.ErrorIs(s.T(), err, ErrNotFound)
		got, err := tx.Load()
		require.NoError(s.T(), err)
		assert.Equal(s.T(), []env{{Name: "c"}, {Name: "a", Version: "v2"}}, got)
		return nil
	}))
}

func (s *TxSuite) TestALoadSeesARecordPutTwiceOnce() {
	require.NoError(s.T(), s.s.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		require.NoError(s.T(), tx.Put(env{Name: "a"}, env{Name: "a", Version: "v2"}))
		got, err := tx.Load()
		require.NoError(s.T(), err)
		assert.Equal(s.T(), []env{{Name: "a", Version: "v2"}}, got)
		return nil
	}))
}

func (s *TxSuite) TestAFailedFunctionSavesNothing() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a"}))
	before := s.lines()
	no := errors.New("no")
	got := s.s.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error {
		require.NoError(s.T(), tx.Put(env{Name: "b"}))
		return no
	})
	assert.Equal(s.T(), no, got, "the function's error comes back as it is")
	assert.Equal(s.T(), before, s.lines())
}

func (s *TxSuite) TestAPanicSavesNothingAndFreesTheLock() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a"}))
	assert.Panics(s.T(), func() {
		_ = s.s.Update(ctx, "a", func(e *env) error {
			var none *env
			e.Version = none.Version
			return nil
		})
	})
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "b"}))
	got, err := s.s.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "a"}, {Name: "b"}}, got)
}

func (s *TxSuite) TestATransactionInsideAnotherFailsAtOnce() {
	other := openEnvs(s.T(), s.path)
	elsewhere := openEnvs(s.T(), filepath.Join(s.T().TempDir(), "other"))
	require.NoError(s.T(), s.s.RunTransaction(s.T().Context(), func(ctx context.Context, tx *Tx[env]) error {
		require.ErrorIs(s.T(), s.s.Put(ctx, env{Name: "a"}), ErrInTransaction)
		require.ErrorIs(s.T(), other.Put(ctx, env{Name: "a"}), ErrInTransaction, "another store on the same file")
		require.NoError(s.T(), elsewhere.Put(ctx, env{Name: "a"}), "another file is free")
		return tx.Put(env{Name: "b"})
	}))
}

func (s *TxSuite) TestATxKeptAfterItsFunctionReturnsFails() {
	var kept *Tx[env]
	require.NoError(s.T(), s.s.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		kept = tx
		return nil
	}))
	require.ErrorIs(s.T(), kept.Put(env{Name: "a"}), ErrTxDone)
	require.ErrorIs(s.T(), kept.Delete("a"), ErrTxDone)
	_, err := kept.Get("a")
	require.ErrorIs(s.T(), err, ErrTxDone)
	_, err = kept.Load()
	require.ErrorIs(s.T(), err, ErrTxDone)
}

func (s *TxSuite) TestAnUnchangedRecordWritesNothing() {
	ctx := s.T().Context()
	tags := []string{"x"}
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Tags: tags}))
	before := s.lines()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Tags: []string{"x"}}))
	require.NoError(s.T(), s.s.Update(ctx, "a", func(*env) error { return nil }))
	assert.Equal(s.T(), before, s.lines())

	tags[0] = "changed through the caller's slice"
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Tags: tags}))
	assert.Equal(s.T(), before+1, s.lines(), "the comparison is with the file")
	got, err := openEnvs(s.T(), s.path).Get(s.T().Context(), "a")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), tags, got.Tags)
}

func (s *TxSuite) TestAChangeUndoneInOneTransactionWritesNothing() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Version: "v1"}))
	before := s.lines()
	require.NoError(s.T(), s.s.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error {
		return errors.Join(
			tx.Put(env{Name: "a", Version: "v2"}), tx.Put(env{Name: "a", Version: "v1"}),
			tx.Put(env{Name: "b"}), tx.Delete("b"))
	}))
	assert.Equal(s.T(), before, s.lines())
}

func (s *TxSuite) TestAnUpdateMayNotChangeTheKey() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a"}))
	err := s.s.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error {
		assert.ErrorIs(s.T(), tx.Update("a", func(e *env) error {
			e.Name = "b"
			return nil
		}), ErrKeyChanged)
		return tx.Put(env{Name: "c"})
	})
	require.ErrorIs(s.T(), err, ErrKeyChanged, "a refused change fails the transaction that dropped its error")
	_, err = s.s.Get(s.T().Context(), "c")
	require.ErrorIs(s.T(), err, ErrNotFound)
}

func (s *TxSuite) TestAnOlderProgramKeepsAFieldItDoesNotKnow() {
	ctx := s.T().Context()
	type newer struct {
		env
		Region string `json:"region"`
	}
	n, err := openPath(s.path, func(v newer) string { return v.Name }, quiet, Prefix{Holds: "env"})
	require.NoError(s.T(), err)
	defer func() { require.NoError(s.T(), n.Close()) }()
	require.NoError(s.T(), n.Put(ctx, newer{env{Name: "a"}, "eu"}, newer{env{Name: "b"}, "us"}))

	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Version: "v2"}))
	require.NoError(s.T(), s.s.Update(ctx, "b", func(e *env) error {
		e.Version = "v3"
		return nil
	}))
	got, err := n.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []newer{{env{Name: "a", Version: "v2"}, "eu"}, {env{Name: "b", Version: "v3"}, "us"}}, got)
}

func (s *TxSuite) TestARecordThatDoesNotDecodeStopsOnlyItsOwnChange() {
	ctx := s.T().Context()
	type other struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
	}
	o, err := openPath(s.path, func(v other) string { return v.Name }, quiet, Prefix{Holds: "env"})
	require.NoError(s.T(), err)
	defer func() { require.NoError(s.T(), o.Close()) }()
	require.NoError(s.T(), o.Put(ctx, other{Name: "a", Version: 7}))

	require.NoError(s.T(), s.s.Put(ctx, env{Name: "b"}))
	err = s.s.Put(ctx, env{Name: "a"})
	require.ErrorIs(s.T(), err, ErrUndecodable, "it would replace a record this program cannot read")
	require.ErrorContains(s.T(), err, `put "a"`)
	require.ErrorContains(s.T(), err, "Delete removes it")
	got, err := s.s.Load(s.T().Context())
	require.ErrorIs(s.T(), err, ErrUndecodable)
	assert.Equal(s.T(), []env{{Name: "b"}}, got)
	require.NoError(s.T(), s.s.Delete(ctx, "a"), "deleting it is how to be rid of it")
	_, err = s.s.Load(s.T().Context())
	require.NoError(s.T(), err)
}

func (s *TxSuite) TestATypeThatIsNotAStructReplacesOnlyWhatItCanRead() {
	ctx := s.T().Context()
	require.NoError(s.T(), s.s.Put(ctx, env{Name: "a", Tags: []string{"x"}}))
	m, err := openPath(s.path, func(v map[string]string) string { return v["name"] }, quiet, Prefix{Holds: "env"})
	require.NoError(s.T(), err)
	defer func() { require.NoError(s.T(), m.Close()) }()
	require.ErrorIs(s.T(), m.Put(ctx, map[string]string{"name": "a"}), ErrUndecodable)
	require.NoError(s.T(), m.Delete(ctx, "a"))
	require.NoError(s.T(), m.Put(ctx, map[string]string{"name": "a"}))
	require.NoError(s.T(), m.Put(ctx, map[string]string{"name": "a", "version": "v2"}))
}

// closeSoon is Close, or an error when it hangs.
func (s *TxSuite) closeSoon() error {
	done := make(chan error, 1)
	go func() { done <- s.s.Close() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		return errors.New("still waiting")
	}
}

func (s *TxSuite) TestCloseInsideATransactionFailsAtOnceAndClosesNothing() {
	require.NoError(s.T(), s.s.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		assert.ErrorIs(s.T(), s.closeSoon(), ErrInTransaction)
		return tx.Put(env{Name: "a"})
	}))
	_, err := s.s.Get(s.T().Context(), "a")
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.s.Put(s.T().Context(), env{Name: "b"}))
}

func (s *TxSuite) TestCloseWaitsForASaveAndTurnsAwayTheWritersBehindIt() {
	closed := make(chan error, 1)
	errs := s.group(3, writeSynced, func(i int) error {
		if i == 0 {
			go func() { closed <- s.s.Close() }()
		}
		// No writer joins the queue until Close has begun to wait.
		assert.Eventually(s.T(), func() bool {
			s.s.file.mu.RLock()
			defer s.s.file.mu.RUnlock()
			return s.s.file.closing
		}, 5*time.Second, time.Millisecond)
		return s.put(i)
	})
	require.NoError(s.T(), <-closed)
	for _, err := range errs {
		require.ErrorIs(s.T(), err, fs.ErrClosed)
	}
	got, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "seed"}, {Name: "blocker"}}, got, "the save in progress finished")
}

// group blocks one save, queues n more writers behind it, then lets go. The writers' own
// errors come back by number.
func (s *TxSuite) group(n int, save func(*os.File, []byte, int64) error, write func(i int) error) []error {
	require.NoError(s.T(), s.s.Put(s.T().Context(), env{Name: "seed"}))
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	s.s.file.write = func(f *os.File, data []byte, at int64) error {
		if !first {
			return save(f, data, at)
		}
		first = false
		close(started)
		<-release
		return writeSynced(f, data, at)
	}
	var all sync.WaitGroup
	all.Go(func() { assert.NoError(s.T(), s.s.Put(s.T().Context(), env{Name: "blocker"})) })
	<-started
	errs := make([]error, n)
	for i := range n {
		all.Go(func() { errs[i] = write(i) })
	}
	require.Eventually(s.T(), func() bool {
		s.s.file.writers.mu.Lock()
		defer s.s.file.writers.mu.Unlock()
		return len(s.s.file.writers.waiting) == n
	}, 5*time.Second, time.Millisecond)
	close(release)
	all.Wait()
	return errs
}

func (s *TxSuite) put(i int) error {
	return s.s.Put(s.T().Context(), env{Name: strconv.Itoa(i)})
}

func (s *TxSuite) TestWaitingWritersShareOneFlush() {
	saves := 0
	errs := s.group(20, func(f *os.File, data []byte, at int64) error {
		saves++
		return writeSynced(f, data, at)
	}, s.put)
	require.NoError(s.T(), errors.Join(errs...))
	assert.Equal(s.T(), 1, saves)
	assert.Equal(s.T(), 23, s.lines(), "each transaction keeps a line of its own")
	got, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Len(s.T(), got, 22)
}

func (s *TxSuite) TestAFailedFlushFailsEveryWriterInIt() {
	for _, err := range s.group(20, full(50), s.put) {
		require.ErrorIs(s.T(), err, syscall.ENOSPC)
	}
	got, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "seed"}, {Name: "blocker"}}, got)
}

func (s *TxSuite) TestOneWritersFailureLeavesTheOthersInItsFlush() {
	errs := s.group(9, writeSynced, func(i int) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = errors.New("panicked")
			}
		}()
		return s.s.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
			err := tx.Put(env{Name: strconv.Itoa(i)})
			switch i % 3 {
			case 0:
				return errors.New("changed its mind")
			case 1:
				panic("boom")
			}
			return err
		})
	})
	for i, err := range errs {
		assert.Equal(s.T(), i%3 == 2, err == nil, "writer %d: %v", i, err)
	}
	got, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []env{{Name: "seed"}, {Name: "blocker"}, {Name: "2"}, {Name: "5"}, {Name: "8"}}, got)
}

func (s *TxSuite) TestAWriterStopsWaitingWhenItsContextEnds() {
	require.NoError(s.T(), s.s.RunTransaction(s.T().Context(), func(context.Context, *Tx[env]) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		require.ErrorIs(s.T(), s.s.Put(ctx, env{Name: "a"}), context.DeadlineExceeded)
		return nil
	}))
	require.NoError(s.T(), s.s.Put(s.T().Context(), env{Name: "b"}))
	assert.Equal(s.T(), 2, s.lines())
}

func (s *TxSuite) TestABusyStoreLetsAnotherIn() {
	ctx, stop := context.WithCancel(s.T().Context())
	var busy sync.WaitGroup
	for i := range 8 {
		busy.Go(func() {
			for n := 0; ctx.Err() == nil; n++ {
				assert.NoError(s.T(), s.s.Put(context.WithoutCancel(ctx), env{Name: strconv.Itoa(i), Version: strconv.Itoa(n)}))
			}
		})
	}
	other := openEnvs(s.T(), s.path)
	var longest time.Duration
	for n := range 20 {
		start := time.Now()
		require.NoError(s.T(), other.Put(s.T().Context(), env{Name: "other", Version: strconv.Itoa(n)}))
		longest = max(longest, time.Since(start))
	}
	stop()
	busy.Wait()
	s.T().Logf("longest wait %v", longest)
	assert.Less(s.T(), longest, 2*time.Second)
}

func (s *TxSuite) TestAKeyThatIsNotUTF8IsRefused() {
	require.Error(s.T(), s.s.Put(s.T().Context(), env{Name: "a\xff"}))
	_, err := os.Stat(s.path)
	require.ErrorIs(s.T(), err, os.ErrNotExist)
}

package recordlog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type env struct {
	Name    string   `json:"name"`
	Version string   `json:"version,omitzero"`
	Tags    []string `json:"tags,omitzero"`
}

func envKey(e env) string { return e.Name }

var quiet = slog.New(slog.DiscardHandler)

// openPath opens the one store a directory declares, with the settings in p.
func openPath[T any](path string, key func(T) string, logger *slog.Logger, p Prefix) (*Store[T], error) {
	p.Name = filepath.Base(path)
	d, err := OpenDir(filepath.Dir(path), logger, p)
	if err != nil {
		return nil, err
	}
	return Open(d, p.Name, key)
}

func openEnv(path string) (*Store[env], error) {
	return openPath(path, envKey, quiet, Prefix{Holds: "env"})
}

func openEnvs(t testing.TB, path string) *Store[env] {
	t.Helper()
	return openLoggedEnvs(t, path, quiet)
}

func openLoggedEnvs(t testing.TB, path string, logger *slog.Logger) *Store[env] {
	t.Helper()
	s, err := openPath(path, envKey, logger, Prefix{Holds: "env"})
	return closeAfter(t, s, err)
}

func openUnsyncedEnvs(t testing.TB, path string) *Store[env] {
	t.Helper()
	s, err := openPath(path, envKey, quiet, Prefix{Holds: "env", NoSync: true})
	return closeAfter(t, s, err)
}

// closeAfter closes s when the test ends.
func closeAfter[T any](t testing.TB, s *Store[T], err error) *Store[T] {
	t.Helper()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s
}

// addCount adds one to the record named count, and creates it at first.
func addCount(tx *Tx[env]) error {
	count, err := tx.Get("count")
	if errors.Is(err, ErrNotFound) {
		return tx.Put(env{Name: "count", Version: "1"})
	}
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(count.Version)
	if err != nil {
		return err
	}
	return tx.Put(env{Name: "count", Version: strconv.Itoa(n + 1)})
}

func splitLines(t testing.TB, path string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return bytes.SplitAfter(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
}

// TestMain runs a helper process's role when a test started this binary as one.
func TestMain(m *testing.M) {
	role := os.Getenv(roleEnv)
	if role == "" {
		os.Exit(m.Run())
	}
	if err := runRole(role, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, role, err)
		os.Exit(1)
	}
}

func runRole(role string, args []string) error {
	switch role {
	case "read-lines":
		s, err := lineStore(args[0])
		if err != nil {
			return err
		}
		return readLoop(func() error {
			_, err := s.Load()
			return err
		})
	case "read-file":
		s, err := openRow(args[0])
		if err != nil {
			return err
		}
		return errors.Join(readLoop(func() error {
			_, err := s.Load(context.Background())
			return err
		}), s.Close())
	case "write":
		return writeMany(args[0], args[1])
	case "print":
		s, err := openEnv(args[0])
		if err != nil {
			return err
		}
		got, err := s.Load(context.Background())
		for _, e := range got {
			fmt.Println(e.Name, e.Version)
		}
		return errors.Join(err, s.Close())
	case "hold":
		return holdLock(args[0])
	}
	return fmt.Errorf("no role %q", role)
}

const perProcess = 40

// writeMany adds its own records and counts each one in a record every writer shares.
func writeMany(path, who string) error {
	s, err := openEnv(path)
	if err != nil {
		return err
	}
	for i := range perProcess {
		err := s.RunTransaction(context.Background(), func(_ context.Context, tx *Tx[env]) error {
			return errors.Join(tx.Put(env{Name: fmt.Sprintf("%s/%d", who, i)}), addCount(tx))
		})
		if err != nil {
			return errors.Join(err, s.Close())
		}
	}
	return s.Close()
}

// holdLock stops inside a transaction until it is killed.
func holdLock(path string) error {
	s, err := openEnv(path)
	if err != nil {
		return err
	}
	return s.RunTransaction(context.Background(), func(_ context.Context, tx *Tx[env]) error {
		if err := tx.Put(env{Name: "never"}); err != nil {
			return err
		}
		fmt.Println("held")
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	})
}

type StoreSuite struct {
	suite.Suite
	path string
}

func TestStore(t *testing.T) { suite.Run(t, new(StoreSuite)) }

func (s *StoreSuite) SetupTest() { s.path = filepath.Join(s.T().TempDir(), "envs") }

func (s *StoreSuite) load(path string) []env {
	got, err := openEnvs(s.T(), path).Load(s.T().Context())
	require.NoError(s.T(), err)
	return got
}

func (s *StoreSuite) TestTheFileIsReadable() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Version: "v1"}))
	require.NoError(s.T(), st.Delete(s.T().Context(), "a"))
	raw, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), `{"codec":"jsonl","format":"codec.file/v1alpha1","holds":"env"}
{"sum":"597e7e06","key":"a","put":{"name":"a","version":"v1"}}
{"sum":"38139e85","key":"a","delete":true}
`, string(raw))
}

func (s *StoreSuite) TestStoresOnOneFileSeeEachOther() {
	a, b := openEnvs(s.T(), s.path), openEnvs(s.T(), s.path)
	for i := range 5 {
		want := env{Name: "a", Version: strconv.Itoa(i)}
		require.NoError(s.T(), a.Put(s.T().Context(), want))
		got, err := b.Get(s.T().Context(), "a")
		require.NoError(s.T(), err)
		assert.Equal(s.T(), want, got)
		require.NoError(s.T(), b.Put(s.T().Context(), env{Name: "b", Version: strconv.Itoa(i)}))
	}
	got, err := a.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "a", Version: "4"}, {Name: "b", Version: "4"}}, got)
}

func (s *StoreSuite) TestRefusesAFileThatIsNotItsOwn() {
	for _, text := range []string{"hello", "hello\n", "{\"a\":1}\n", `{"codec":"jsonl","format":"codec.file/v1alpha1","holds":"job"}` + "\n"} {
		require.NoError(s.T(), os.WriteFile(s.path, []byte(text), 0o600))
		_, err := openEnv(s.path)
		require.ErrorIs(s.T(), err, ErrWrongFile, text)
	}
}

func (s *StoreSuite) TestAForeignFileFailsEveryRead() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	require.NoError(s.T(), os.WriteFile(s.path+".new", []byte("hello\n"), 0o600))
	require.NoError(s.T(), os.Rename(s.path+".new", s.path))
	for range 2 {
		_, err := st.Load(s.T().Context())
		require.ErrorIs(s.T(), err, ErrWrongFile)
	}
	require.ErrorIs(s.T(), st.Put(s.T().Context(), env{Name: "b"}), ErrWrongFile)
}

func (s *StoreSuite) TestAnEmptyFileIsAnEmptyStore() {
	require.NoError(s.T(), os.WriteFile(s.path, nil, 0o600))
	assert.Empty(s.T(), s.load(s.path))
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	assert.Equal(s.T(), []env{{Name: "a"}}, s.load(s.path))
}

func (s *StoreSuite) TestNewDirectoriesFollowThePermission() {
	path := filepath.Join(s.T().TempDir(), "x", "y", "envs")
	require.NoError(s.T(), openEnvs(s.T(), path).Put(s.T().Context(), env{Name: "a"}))
	info, err := os.Stat(filepath.Dir(path))
	require.NoError(s.T(), err)
	assert.Equal(s.T(), os.FileMode(0o700), info.Mode().Perm())
	info, err = os.Stat(path)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), os.FileMode(0o600), info.Mode().Perm())
}

// A crash leaves any prefix of the bytes a save was writing.
func (s *StoreSuite) TestACrashAtEachByteLeavesAllOrNoneOfASave() {
	ctx := s.T().Context()
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(ctx, env{Name: "a", Version: "v1"}, env{Name: "b", Version: "v1"}))
	before, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	require.NoError(s.T(), st.Put(ctx, env{Name: "a", Version: "v2"}, env{Name: "b", Version: "v2"}))
	after, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)

	for n := len(before); n <= len(after); n++ {
		path := filepath.Join(s.T().TempDir(), strconv.Itoa(n))
		require.NoError(s.T(), os.WriteFile(path, after[:n], 0o600))
		want := []env{{Name: "a", Version: "v1"}, {Name: "b", Version: "v1"}}
		if n >= len(after)-1 {
			want = []env{{Name: "a", Version: "v2"}, {Name: "b", Version: "v2"}}
		}
		next := openUnsyncedEnvs(s.T(), path)
		got, err := next.Load(s.T().Context())
		require.NoError(s.T(), err, "cut at byte %d", n)
		require.Equal(s.T(), want, got, "cut at byte %d", n)

		require.NoError(s.T(), next.Put(ctx, env{Name: "c"}))
		require.Equal(s.T(), append(want, env{Name: "c"}), s.load(path), "the next save is not joined to the cut one")
	}
}

// sharedFlush saves a, and gives the file as it is with the bytes of one flush of three more
// transactions.
func (s *StoreSuite) sharedFlush() (before string, flush []byte) {
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	before = s.read()
	var bodies [][]byte
	for _, r := range []record{{kind: recordPut, key: "a", raw: []byte(`{"name":"a","version":"v2"}`)},
		{kind: recordPut, key: "b", raw: []byte(`{"name":"b"}`)}, {kind: recordPut, key: "c", raw: []byte(`{"name":"c"}`)}} {
		body, err := appendBody(nil, []record{r})
		require.NoError(s.T(), err)
		bodies = append(bodies, body)
	}
	return before, encodeFlush(bodies, int64(len(before)))
}

func (s *StoreSuite) write(text string) {
	require.NoError(s.T(), os.WriteFile(s.path, []byte(text), 0o600))
}

func (s *StoreSuite) TestACrashAtEachByteLeavesAllOrNoneOfASharedFlush() {
	before, flush := s.sharedFlush()
	for n := range len(flush) + 1 {
		s.write(before + string(flush[:n]))
		want := []env{{Name: "a"}}
		if n >= len(flush)-1 {
			want = []env{{Name: "a", Version: "v2"}, {Name: "b"}, {Name: "c"}}
		}
		require.Equal(s.T(), want, s.load(s.path), "cut at byte %d", n)
		next := openUnsyncedEnvs(s.T(), s.path)
		require.NoError(s.T(), next.Put(s.T().Context(), env{Name: "d"}))
		require.Equal(s.T(), append(want, env{Name: "d"}), s.load(s.path), "cut at byte %d", n)
	}
}

func (s *StoreSuite) TestALostPageDropsTheWholeFlush() {
	before, flush := s.sharedFlush()
	first := bytes.IndexByte(flush, '\n')
	for _, at := range []int{0, first + 1} {
		lost := bytes.Clone(flush[:len(flush)-1])
		clear(lost[at : at+20])
		s.write(before + string(lost))
		assert.Equal(s.T(), []env{{Name: "a"}}, s.load(s.path))
		next := openEnvs(s.T(), s.path)
		require.NoError(s.T(), next.Put(s.T().Context(), env{Name: "z"}))
		assert.Equal(s.T(), []env{{Name: "a"}, {Name: "z"}}, s.load(s.path))
	}
}

func (s *StoreSuite) TestDamageToAnyByteOfASharedFlushIsAnError() {
	before, flush := s.sharedFlush()
	for i := range flush {
		bad := bytes.Clone(flush)
		bad[i] ^= 1
		s.write(before + string(bad))
		_, err := openEnvs(s.T(), s.path).Load(s.T().Context())
		require.ErrorIs(s.T(), err, ErrDamaged, "byte %d", i)
	}
}

// A power cut can lose the last newline of a save that was reported.
func (s *StoreSuite) TestASaveThatLacksOnlyItsNewlineIsKept() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	whole := s.read()
	require.NoError(s.T(), os.Truncate(s.path, int64(len(whole)-1)))
	require.NoError(s.T(), st.file.withLock(s.T().Context(), func() error {
		assert.Empty(s.T(), s.load(s.path), "a held lock means it may still be taken back")
		return nil
	}))
	assert.Equal(s.T(), []env{{Name: "a"}}, s.load(s.path))
	assert.Equal(s.T(), whole, s.read())
}

// cutNewline saves a, then takes the last newline off as a power cut can.
func (s *StoreSuite) cutNewline() {
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	require.NoError(s.T(), os.Truncate(s.path, int64(len(s.read())-1)))
}

func (s *StoreSuite) TestASaveThatCannotBeJudgedIsAnError() {
	s.cutNewline()
	require.NoError(s.T(), os.Remove(s.path+lockSuffix))
	require.NoError(s.T(), os.Mkdir(s.path+lockSuffix, 0o700))
	_, err := openEnv(s.path)
	require.ErrorContains(s.T(), err, "could not take the lock to check the last save")
}

func (s *StoreSuite) TestASaveThatCannotBeFinishedIsAnError() {
	s.cutNewline()
	require.NoError(s.T(), os.Chmod(s.path, 0o400))
	_, err := openEnv(s.path)
	require.ErrorIs(s.T(), err, os.ErrPermission)
	require.ErrorContains(s.T(), err, "finish the last save")
}

func (s *StoreSuite) TestASaveOnlyAddsToAFileItDoesNotReplace() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	works, replaced := st.file.write, 0
	st.file.compactFloor = 0
	for i := range 100 {
		before := s.read()
		was, err := os.Stat(s.path)
		require.NoError(s.T(), err)
		st.file.write = works
		if i%7 == 0 {
			st.file.write = full(i)
		}
		if err := st.Put(s.T().Context(), env{Name: strconv.Itoa(i % 3), Version: strconv.Itoa(i)}); i%7 != 0 {
			require.NoError(s.T(), err)
		}
		is, err := os.Stat(s.path)
		require.NoError(s.T(), err)
		if !os.SameFile(was, is) {
			replaced++
			continue
		}
		require.True(s.T(), strings.HasPrefix(s.read(), before), "save %d", i)
	}
	assert.Positive(s.T(), replaced)
}

func (s *StoreSuite) TestDamageToAnySavedByteIsAnError() {
	st := openEnvs(s.T(), s.path)
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: name, Version: "v1"}))
	}
	raw, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	for i := range raw {
		bad := bytes.Clone(raw)
		bad[i] ^= 1
		path := filepath.Join(s.T().TempDir(), "bad")
		require.NoError(s.T(), os.WriteFile(path, bad, 0o600))
		damaged, err := openEnv(path)
		if i < bytes.IndexByte(raw, '\n')+1 {
			require.ErrorIs(s.T(), err, ErrWrongFile, "byte %d", i)
			continue
		}
		require.NoError(s.T(), err)
		_, err = damaged.Load(s.T().Context())
		require.ErrorIs(s.T(), err, ErrDamaged, "byte %d", i)
		require.ErrorIs(s.T(), damaged.Put(s.T().Context(), env{Name: "d"}), ErrDamaged, "byte %d", i)
		after, err := os.ReadFile(path)
		require.NoError(s.T(), err)
		require.Equal(s.T(), bad, after, "a refused write changes nothing")
		require.NoError(s.T(), damaged.Close())
	}
}

func (s *StoreSuite) TestDamageStillGivesTheOtherRecords() {
	st := openEnvs(s.T(), s.path)
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: name}))
	}
	raw, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	raw[bytes.Index(raw, []byte(`"name":"b"`))]++
	require.NoError(s.T(), os.WriteFile(s.path, raw, 0o600))
	got, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.ErrorContains(s.T(), err, s.path+":3: ")
	assert.Equal(s.T(), []env{{Name: "a"}, {Name: "c"}}, got)
}

// reportsDamage checks that no call on st succeeds without saying the file is damaged.
func (s *StoreSuite) reportsDamage(st *Store[env]) {
	ctx, before := s.T().Context(), s.read()
	for range 2 {
		got, err := st.Load(s.T().Context())
		require.ErrorIs(s.T(), err, ErrDamaged, "Load")
		require.Equal(s.T(), []env{{Name: "a"}, {Name: "c"}}, got)
		_, err = st.Get(s.T().Context(), "a")
		require.ErrorIs(s.T(), err, ErrDamaged, "Get of a whole record")
		_, err = st.Get(s.T().Context(), "b")
		require.ErrorIs(s.T(), err, ErrDamaged, "Get of the damaged record")
		require.ErrorIs(s.T(), err, ErrNotFound, "Get of the damaged record")
	}
	require.ErrorIs(s.T(), st.Put(ctx, env{Name: "a"}), ErrDamaged, "Put")
	require.ErrorIs(s.T(), st.Put(ctx), ErrDamaged, "Put of nothing")
	unused := func(*env) error { s.Fail("ran on a damaged file"); return nil }
	require.ErrorIs(s.T(), st.Update(ctx, "a", unused), ErrDamaged, "Update")
	require.ErrorIs(s.T(), st.Update(ctx, "b", unused), ErrDamaged, "Update")
	require.ErrorIs(s.T(), st.Delete(ctx, "a"), ErrDamaged, "Delete")
	require.ErrorIs(s.T(), st.Delete(ctx, "b"), ErrDamaged, "Delete")
	require.ErrorIs(s.T(), st.RunTransaction(ctx, func(context.Context, *Tx[env]) error {
		s.Fail("ran on a damaged file")
		return nil
	}), ErrDamaged, "RunTransaction")
	require.Equal(s.T(), before, s.read(), "a refused write changes nothing")
}

func (s *StoreSuite) read() string {
	raw, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	return string(raw)
}

// damageB saves a, b and c, and gives a function that damages b's line.
func (s *StoreSuite) damageB() func() {
	st := openEnvs(s.T(), s.path)
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: name}))
	}
	return func() {
		bad := strings.Replace(s.read(), `"name":"b"`, `"name":"x"`, 1)
		require.NoError(s.T(), os.WriteFile(s.path, []byte(bad), 0o600))
	}
}

func (s *StoreSuite) TestEveryCallReportsDamageFoundByOpen() {
	s.damageB()()
	s.reportsDamage(openEnvs(s.T(), s.path))
}

func (s *StoreSuite) TestEveryCallReportsDamageDoneToAnOpenStore() {
	damage := s.damageB()
	st := openEnvs(s.T(), s.path)
	_, err := st.Load(s.T().Context())
	require.NoError(s.T(), err)
	damage()
	s.reportsDamage(st)
}

func (s *StoreSuite) TestAWriteFindsDamageBeforeAnyRead() {
	calls := map[string]func(*Store[env]) error{
		"Put":    func(st *Store[env]) error { return st.Put(s.T().Context(), env{Name: "d"}) },
		"Update": func(st *Store[env]) error { return st.Update(s.T().Context(), "a", func(*env) error { return nil }) },
		"Delete": func(st *Store[env]) error { return st.Delete(s.T().Context(), "a") },
		"RunTransaction": func(st *Store[env]) error {
			return st.RunTransaction(s.T().Context(), func(context.Context, *Tx[env]) error { return nil })
		},
	}
	for name, call := range calls {
		s.path = filepath.Join(s.T().TempDir(), "envs")
		damage := s.damageB()
		st := openEnvs(s.T(), s.path)
		damage()
		require.ErrorIs(s.T(), call(st), ErrDamaged, name)
	}
}

func (s *StoreSuite) TestARefusedWriteNamesTheFileTheLinesAndTheRepair() {
	ctx := s.T().Context()
	s.damageB()()
	s.write(strings.Replace(s.read(), `"name":"c"`, `"name":"y"`, 1))
	st := openEnvs(s.T(), s.path)
	for name, err := range map[string]error{
		"Put":            st.Put(ctx, env{Name: "d"}),
		"Update":         st.Update(ctx, "a", func(*env) error { return nil }),
		"Delete":         st.Delete(ctx, "a"),
		"RunTransaction": st.RunTransaction(ctx, func(context.Context, *Tx[env]) error { return nil }),
	} {
		assert.EqualError(s.T(), err, "write "+st.file.path+": refused until Store.Repair removes the damaged lines: "+
			st.file.path+":3: line is damaged\n"+st.file.path+":4: line is damaged", name)
	}
}

func (s *StoreSuite) TestDamageIsReportedWhenTheLockCannotBeTaken() {
	s.damageB()()
	require.NoError(s.T(), os.Remove(s.path+lockSuffix))
	require.NoError(s.T(), os.Mkdir(s.path+lockSuffix, 0o700))
	st := openEnvs(s.T(), s.path)
	for range 2 {
		_, err := st.Load(s.T().Context())
		require.ErrorIs(s.T(), err, ErrDamaged)
		_, err = st.Get(s.T().Context(), "a")
		require.ErrorIs(s.T(), err, ErrDamaged)
	}
}

func writeSynced(f *os.File, data []byte, at int64) error {
	return (&storeFile{sync: (*os.File).Sync}).writeThenSync(f, data, at)
}

// full fails a save the way a full disk does, after part of it is written.
func full(at int) func(*os.File, []byte, int64) error {
	return func(f *os.File, data []byte, off int64) error {
		_, err := f.WriteAt(data[:min(at, len(data))], off)
		return errors.Join(err, syscall.ENOSPC)
	}
}

func (s *StoreSuite) TestAFullDiskKeepsTheOldData() {
	ctx := s.T().Context()
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(ctx, env{Name: "a", Version: "v1"}))
	before, err := os.ReadFile(s.path)
	require.NoError(s.T(), err)
	works := st.file.write
	for _, at := range []int{0, 1, 30, 1 << 20} {
		st.file.write = full(at)
		require.ErrorIs(s.T(), st.Put(ctx, env{Name: "a", Version: "v2"}), syscall.ENOSPC)
		after, err := os.ReadFile(s.path)
		require.NoError(s.T(), err)
		assert.Equal(s.T(), string(before), string(after))
		got, err := st.Get(s.T().Context(), "a")
		require.NoError(s.T(), err)
		assert.Equal(s.T(), "v1", got.Version)
	}
	st.file.write = works
	require.NoError(s.T(), st.Put(ctx, env{Name: "a", Version: "v3"}))
	assert.Equal(s.T(), []env{{Name: "a", Version: "v3"}}, s.load(s.path))
}

func (s *StoreSuite) TestNoReaderSeesASaveThatIsTakenBack() {
	ctx := s.T().Context()
	st, reader := openEnvs(s.T(), s.path), openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(ctx, env{Name: "a", Version: "v1"}))
	_, err := reader.Load(s.T().Context())
	require.NoError(s.T(), err)
	works, looked := st.file.sync, 0
	st.file.sync = func(*os.File) error {
		looked++
		assert.Contains(s.T(), s.read(), `"version":"v2"`, "the save is in the file")
		want := []env{{Name: "a", Version: "v1"}}
		got, err := reader.Load(s.T().Context())
		require.NoError(s.T(), err)
		assert.Equal(s.T(), want, got, "a store that was open")
		assert.Equal(s.T(), want, s.load(s.path), "a store opened during the flush")
		out, err := helper("print", s.path).Output()
		require.NoError(s.T(), err)
		assert.Equal(s.T(), "a v1\n", string(out), "another process")
		return syscall.EIO
	}
	require.ErrorIs(s.T(), st.Put(ctx, env{Name: "a", Version: "v2"}), syscall.EIO)
	require.Equal(s.T(), 1, looked)
	st.file.sync = works
	require.NoError(s.T(), st.Put(ctx, env{Name: "b", Version: "v2"}), "as long as the save taken back")
	got, err := reader.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "a", Version: "v1"}, {Name: "b", Version: "v2"}}, got)
}

func (s *StoreSuite) TestCompactionKeepsOneLinePerRecord() {
	ctx := s.T().Context()
	st, reader := openEnvs(s.T(), s.path), openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(ctx, env{Name: "kept"}, env{Name: "gone"}))
	require.NoError(s.T(), st.Delete(ctx, "gone"))
	fewest := 1000
	st.file.compactFloor = 0
	for i := range 200 {
		want := env{Name: "a", Version: strconv.Itoa(i)}
		require.NoError(s.T(), st.Put(ctx, want))
		got, err := reader.Load(s.T().Context())
		require.NoError(s.T(), err)
		require.Equal(s.T(), []env{{Name: "kept"}, want}, got)
		if i > 50 {
			fewest = min(fewest, len(splitLines(s.T(), s.path)))
		}
	}
	assert.Equal(s.T(), 4, fewest, "the header, two records and the change that followed")
}

func (s *StoreSuite) TestAFailedCompactionStillSaves() {
	var said bytes.Buffer
	st := openLoggedEnvs(s.T(), s.path, slog.New(slog.NewTextHandler(&said, nil)))
	st.file.compactFloor = 0
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	require.NoError(s.T(), os.Mkdir(s.path+".next", 0o700))
	require.NoError(s.T(), os.WriteFile(filepath.Join(s.path+".next", "x"), nil, 0o600))
	for i := range 80 {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Version: strconv.Itoa(i)}))
	}
	assert.Contains(s.T(), said.String(), "store not compacted")
	assert.Equal(s.T(), []env{{Name: "a", Version: "79"}}, s.load(s.path))
}

func (s *StoreSuite) TestReadersDuringCompactionsSeeWholeStates() {
	st := openUnsyncedEnvs(s.T(), s.path)
	st.file.compactFloor = 0
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Version: "0"}, env{Name: "b", Version: "0"}))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		reader := openEnvs(s.T(), s.path)
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := reader.Load(s.T().Context())
				if err != nil || len(got) != 2 || got[0].Version != got[1].Version {
					s.Failf("not a whole state", "%v %v", got, err)
					return
				}
			}
		})
	}
	for i := range 1000 {
		v := strconv.Itoa(i + 1)
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Version: v}, env{Name: "b", Version: v}))
	}
	close(stop)
	wg.Wait()
}

func (s *StoreSuite) TestProcessesWritingAtOnceLoseNothing() {
	const processes = 6
	var wg sync.WaitGroup
	for i := range processes {
		wg.Go(func() {
			out, err := helper("write", s.path, strconv.Itoa(i)).Output()
			assert.NoError(s.T(), err, string(out))
		})
	}
	wg.Wait()
	st := openEnvs(s.T(), s.path)
	got, err := st.Load(s.T().Context())
	require.NoError(s.T(), err)
	assert.Len(s.T(), got, processes*perProcess+1)
	count, err := st.Get(s.T().Context(), "count")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), strconv.Itoa(processes*perProcess), count.Version)
}

func (s *StoreSuite) TestGoroutinesWritingAtOnceLoseNothing() {
	ctx := s.T().Context()
	st := openEnvs(s.T(), s.path)
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			assert.NoError(s.T(), st.RunTransaction(ctx, func(_ context.Context, tx *Tx[env]) error { return addCount(tx) }), i)
		})
	}
	wg.Wait()
	assert.Equal(s.T(), []env{{Name: "count", Version: "200"}}, s.load(s.path))
}

func (s *StoreSuite) TestAProcessKilledHoldingTheLockBlocksNobody() {
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	cmd := helper("hold", s.path)
	in, err := cmd.StdinPipe()
	require.NoError(s.T(), err)
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	require.NoError(s.T(), err)
	require.NoError(s.T(), cmd.Start())
	said, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(s.T(), err)
	require.Equal(s.T(), "held\n", said)

	st := openEnvs(s.T(), s.path)
	short, cancel := context.WithTimeout(s.T().Context(), 50*time.Millisecond)
	defer cancel()
	_, busy := errors.AsType[*codec.LockHeldError](st.Put(short, env{Name: "b"}))
	require.True(s.T(), busy, "it is held until the process dies")
	require.NoError(s.T(), cmd.Process.Kill())
	require.Error(s.T(), cmd.Wait())
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
	assert.Equal(s.T(), []env{{Name: "a"}, {Name: "b"}}, s.load(s.path))
}

func (s *StoreSuite) TestSaveRefusesAVanishedParent() {
	parent := filepath.Join(s.T().TempDir(), "data")
	path := filepath.Join(parent, "envs")
	st := openEnvs(s.T(), path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	require.NoError(s.T(), os.Rename(parent, parent+".moved"))

	require.ErrorIs(s.T(), st.Put(s.T().Context(), env{Name: "b"}), fs.ErrNotExist)
	assert.NoDirExists(s.T(), parent)

	require.NoError(s.T(), os.Mkdir(parent, 0o700))
	require.Error(s.T(), st.Put(s.T().Context(), env{Name: "c"}))
	assert.NoFileExists(s.T(), path)
	assert.Equal(s.T(), []env{{Name: "a"}}, s.load(filepath.Join(parent+".moved", "envs")))
}

func (s *StoreSuite) TestAPutCreatesARemovedFileAgain() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	require.NoError(s.T(), os.Remove(s.path))
	_, err := st.Load(s.T().Context())
	require.ErrorIs(s.T(), err, fs.ErrNotExist)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
	assert.Equal(s.T(), []env{{Name: "b"}}, s.load(s.path))
}

func (s *StoreSuite) TestASaveToAReplacedFileIsAnError() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	works := st.file.write
	st.file.write = func(f *os.File, data []byte, at int64) error {
		require.NoError(s.T(), os.Rename(s.path, s.path+".moved"))
		return works(f, data, at)
	}
	require.Error(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
}

// row has the shape of a stored job: a few names, a list, and a note of any length.
type row struct {
	ID     string   `json:"id"`
	Status string   `json:"status"`
	Owner  string   `json:"owner,omitzero"`
	Rev    int      `json:"rev"`
	Paths  []string `json:"paths,omitzero"`
	Note   string   `json:"note,omitzero"`
}

func rowKey(r row) string { return r.ID }

func rowID(i int) string { return fmt.Sprintf("job/%06d", i) }

func rows(n, note int) []row {
	out := make([]row, n)
	for i := range out {
		out[i] = row{ID: rowID(i), Status: "running", Owner: "worker-7", Rev: i,
			Paths: []string{"libs/codec/recordlog/store.go", "libs/codec/recordlog/tx.go"}, Note: strings.Repeat("a note ", note/7)}
	}
	return out
}

type size struct {
	name    string
	records int
	note    int
}

var sizes = []size{{"100", 100, 0}, {"10000", 10_000, 0}, {"13MB", 10_000, 1170}}

func openRow(path string) (*Store[row], error) {
	return openPath(path, rowKey, quiet, Prefix{Holds: "row"})
}

func openRows(b testing.TB, path string) *Store[row] {
	b.Helper()
	s, err := openRow(path)
	return closeAfter(b, s, err)
}

func lineStore(path string) (lines.Store[row], error) {
	return lines.NewStore(lines.Config[row]{Path: path, Perm: 0o600, Key: rowKey})
}

func lineRows(b testing.TB, path string) lines.Store[row] {
	b.Helper()
	s, err := lineStore(path)
	require.NoError(b, err)
	return s
}

func putLines(ctx context.Context, s lines.Store[row], add ...row) error {
	return s.Update(ctx, func([]row) []row { return add })
}

// each runs fn over every size for both stores, each on a file already filled.
func each(b *testing.B, today func(*testing.B, string, size), handle func(*testing.B, string, size)) {
	for _, z := range sizes {
		b.Run("lines/"+z.name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "rows")
			require.NoError(b, putLines(b.Context(), lineRows(b, path), rows(z.records, z.note)...))
			b.ReportAllocs()
			b.ResetTimer()
			today(b, path, z)
		})
		b.Run("file/"+z.name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "rows")
			require.NoError(b, openRows(b, path).Put(b.Context(), rows(z.records, z.note)...))
			b.ReportAllocs()
			b.ResetTimer()
			handle(b, path, z)
		})
	}
}

func BenchmarkOpenLoadClose(b *testing.B) {
	each(b, func(b *testing.B, path string, z size) {
		for b.Loop() {
			got, err := lineRows(b, path).Load()
			if err != nil || len(got) != z.records {
				b.Fatal(err)
			}
		}
	}, func(b *testing.B, path string, z size) {
		for b.Loop() {
			s, err := openRow(path)
			if err != nil {
				b.Fatal(err)
			}
			got, err := s.Load(b.Context())
			if err != nil || len(got) != z.records || s.Close() != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkOpenGetClose(b *testing.B) {
	each(b, func(b *testing.B, path string, _ size) {
		for b.Loop() {
			got, err := lineRows(b, path).Load()
			if err != nil || got[50].ID != rowID(50) {
				b.Fatal(err)
			}
		}
	}, func(b *testing.B, path string, _ size) {
		for b.Loop() {
			s, err := openRow(path)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := s.Get(b.Context(), rowID(50)); err != nil || s.Close() != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkLoadAgain(b *testing.B) {
	each(b, func(b *testing.B, path string, _ size) {
		s := lineRows(b, path)
		for b.Loop() {
			if _, err := s.Load(); err != nil {
				b.Fatal(err)
			}
		}
	}, func(b *testing.B, path string, _ size) {
		s := openRows(b, path)
		for b.Loop() {
			if _, err := s.Load(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkGetAgain(b *testing.B) {
	each(b, func(b *testing.B, path string, _ size) {
		s := lineRows(b, path)
		for b.Loop() {
			if got, err := s.Load(); err != nil || got[50].ID != rowID(50) {
				b.Fatal(err)
			}
		}
	}, func(b *testing.B, path string, _ size) {
		s := openRows(b, path)
		for b.Loop() {
			if _, err := s.Get(b.Context(), rowID(50)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func benchChange(b *testing.B, changed int) {
	each(b, func(b *testing.B, path string, z size) {
		s, all := lineRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			for i := range changed {
				all[i].Rev = -n
			}
			if err := putLines(b.Context(), s, all[:changed]...); err != nil {
				b.Fatal(err)
			}
		}
	}, func(b *testing.B, path string, z size) {
		s, all := openRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			for i := range changed {
				all[i].Rev = -n
			}
			if err := s.Put(b.Context(), all[:changed]...); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkChangeOne(b *testing.B) { benchChange(b, 1) }

// BenchmarkChangeOneUnsynced is a save less its disk flush.
func BenchmarkChangeOneUnsynced(b *testing.B) {
	for _, z := range sizes {
		b.Run("file/"+z.name, func(b *testing.B) {
			all := rows(z.records, z.note)
			opened, err := openPath(filepath.Join(b.TempDir(), "rows"), rowKey, quiet, Prefix{Holds: "row", NoSync: true})
			s := closeAfter(b, opened, err)
			require.NoError(b, s.Put(b.Context(), all...))
			b.ReportAllocs()
			for n := 1; b.Loop(); n++ {
				all[0].Rev = -n
				if err := s.Put(b.Context(), all[0]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkReadParts is the parts of a first read that no parser can save: reading the
// bytes, and checking every line's sum.
func BenchmarkReadParts(b *testing.B) {
	for _, z := range sizes {
		path := filepath.Join(b.TempDir(), "rows")
		require.NoError(b, openRows(b, path).Put(b.Context(), rows(z.records, z.note)...))
		data, err := os.ReadFile(path)
		require.NoError(b, err)
		b.Run("read/"+z.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := os.ReadFile(path); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("sum/"+z.name, func(b *testing.B) {
			for b.Loop() {
				checksumField(data)
			}
		})
	}
}

// BenchmarkCheckOldBytes is the cost of noticing damage to bytes read before. A compaction
// starts with the reread.
func BenchmarkCheckOldBytes(b *testing.B) {
	for _, z := range sizes {
		path := filepath.Join(b.TempDir(), "rows")
		s := openRows(b, path)
		require.NoError(b, s.Put(b.Context(), rows(z.records, z.note)...))
		require.NoError(b, s.file.compact(b.Context()))
		all := make([]byte, s.file.snapshot.end)
		check := func(buf []byte) func(*testing.B) {
			return func(b *testing.B) {
				for b.Loop() {
					if _, err := s.file.snapshot.file.ReadAt(buf, 0); err != nil {
						b.Fatal(err)
					}
					checksumField(buf)
				}
			}
		}
		b.Run("all/"+z.name, check(all))
		b.Run("64KiB/"+z.name, check(all[:min(len(all), 64<<10)]))
		b.Run("reread/"+z.name, func(b *testing.B) {
			for b.Loop() {
				if err := s.file.readAll(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkChangeTwo(b *testing.B) { benchChange(b, 2) }

func BenchmarkChange100Together(b *testing.B) { benchChange(b, 100) }

func BenchmarkChange100Singly(b *testing.B) {
	each(b, func(b *testing.B, path string, z size) {
		s, all := lineRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			for i := range 100 {
				all[i].Rev = -n
				if err := putLines(b.Context(), s, all[i]); err != nil {
					b.Fatal(err)
				}
			}
		}
	}, func(b *testing.B, path string, z size) {
		s, all := openRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			for i := range 100 {
				all[i].Rev = -n
				if err := s.Put(b.Context(), all[i]); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
}

// BenchmarkChange100AtOnce is 100 changes from 100 goroutines, which can share flushes.
func BenchmarkChange100AtOnce(b *testing.B) {
	each(b, func(b *testing.B, path string, z size) {
		s, all := lineRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			atOnce(b, all, n, func(r row) error { return putLines(b.Context(), s, r) })
		}
	}, func(b *testing.B, path string, z size) {
		s, all := openRows(b, path), rows(z.records, z.note)
		for n := 1; b.Loop(); n++ {
			atOnce(b, all, n, func(r row) error { return s.Put(b.Context(), r) })
		}
	})
}

func atOnce(b *testing.B, all []row, n int, put func(row) error) {
	errs := make(chan error)
	for i := range 100 {
		r := all[i]
		r.Rev = -n
		go func() { errs <- put(r) }()
	}
	for range 100 {
		if err := <-errs; err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWriteUnderReaders changes one record while four other processes load the file in
// a loop. Its reads/op counts the loads they finished.
func BenchmarkWriteUnderReaders(b *testing.B) {
	each(b, func(b *testing.B, path string, z size) {
		s, all := lineRows(b, path), rows(z.records, z.note)
		underReaders(b, "read-lines", path, func(n int) error {
			all[0].Rev = -n
			return putLines(b.Context(), s, all[0])
		})
	}, func(b *testing.B, path string, z size) {
		s, all := openRows(b, path), rows(z.records, z.note)
		underReaders(b, "read-file", path, func(n int) error {
			all[0].Rev = -n
			return s.Put(b.Context(), all[0])
		})
	})
}

func underReaders(b *testing.B, role, path string, write func(int) error) {
	var stops []func() int
	for range 4 {
		stops = append(stops, startReader(b, role, path))
	}
	b.ResetTimer()
	n := 0
	for b.Loop() {
		n++
		if err := write(n); err != nil {
			b.Fatal(err)
		}
	}
	reads := 0
	for _, stop := range stops {
		reads += stop()
	}
	b.ReportMetric(float64(reads)/b.Elapsed().Seconds(), "reads/s")
}

// startReader runs this test binary as a reader and returns once its first load is done.
func startReader(b *testing.B, role, path string) (stop func() int) {
	b.Helper()
	cmd := helper(role, path)
	in, err := cmd.StdinPipe()
	require.NoError(b, err)
	out, err := cmd.StdoutPipe()
	require.NoError(b, err)
	require.NoError(b, cmd.Start())
	r := bufio.NewReader(out)
	_, err = r.ReadString('\n')
	require.NoError(b, err)
	return func() int {
		require.NoError(b, in.Close())
		var n int
		_, err := fmt.Fscan(r, &n)
		require.NoError(b, err)
		require.NoError(b, cmd.Wait())
		return n
	}
}

const roleEnv = "CODEC_FILE_TEST_ROLE"

// helper is this test binary run as role, which TestMain dispatches.
func helper(role string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), roleEnv+"="+role)
	cmd.Stderr = os.Stderr
	return cmd
}

// readLoop loads until stdin closes, then prints how many loads it finished.
func readLoop(load func() error) error {
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, os.Stdin)
		done <- err
	}()
	for n := 0; ; n++ {
		select {
		case err := <-done:
			fmt.Println(n)
			return err
		default:
		}
		if err := load(); err != nil {
			return err
		}
		if n == 0 {
			fmt.Println("ready")
		}
	}
}

package recordlog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// swapFile puts a new file with this text and mode in the store's place.
func (s *StoreSuite) swapFile(text string, mode os.FileMode) {
	require.NoError(s.T(), os.WriteFile(s.path+".swap", []byte(text), 0o600))
	require.NoError(s.T(), os.Chmod(s.path+".swap", mode))
	require.NoError(s.T(), os.Rename(s.path+".swap", s.path))
}

// A read that fails or finds a changed file empties the snapshot. That must not pass for an
// empty file, whether the save would only append or compact as well.
func (s *StoreSuite) TestASaveNeverReplacesAFileItDidNotRead() {
	foreign := strings.Replace(`{"codec":"jsonl","format":"codec.file/v1alpha1","holds":"job"}`+"\n", "\n", "\nrecords\n", 1)
	breaks := map[string]func(st *Store[env], text string) string{
		"failed read": func(st *Store[env], text string) string {
			require.NoError(s.T(), st.file.snapshot.file.Close())
			s.write(text + "{")
			return text + "{"
		},
		"failed open": func(_ *Store[env], text string) string {
			s.swapFile(text, 0)
			return text
		},
		"write permission taken away": func(_ *Store[env], text string) string {
			s.swapFile(text, 0o400)
			return text
		},
		"another store's file": func(*Store[env], string) string {
			s.swapFile(foreign, 0o600)
			return foreign
		},
	}
	for name, breakFile := range breaks {
		for _, compact := range []bool{false, true} {
			s.path = filepath.Join(s.T().TempDir(), "envs")
			st := openEnvs(s.T(), s.path)
			for i := range 200 {
				require.NoError(s.T(), st.Put(s.T().Context(), env{Name: strconv.Itoa(i % 3), Version: strconv.Itoa(i)}))
			}
			if compact {
				st.file.compactFloor = 0
			}
			var want string
			err := st.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
				require.NoError(s.T(), tx.Put(env{Name: "b"}))
				want = breakFile(st, s.read())
				_, _ = st.Load(s.T().Context()) // only what it does to the snapshot matters
				return nil
			})
			require.Error(s.T(), err, "%s, compact %v", name, compact)
			require.NoError(s.T(), os.Chmod(s.path, 0o600))
			assert.True(s.T(), want == s.read(), "%s, compact %v: the file changed", name, compact)
		}
	}
}

// Damage to the last line leaves it after the last finished save, where unfinished ones are.
func (s *StoreSuite) TestASaveNeverCutsOffADamagedLine() {
	s.damageB()
	st := openEnvs(s.T(), s.path)
	bad := strings.Replace(s.read(), `"name":"c"`, `"name":"x"`, 1)
	err := st.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		require.NoError(s.T(), tx.Put(env{Name: "d"}))
		s.write(bad)
		short, cancel := context.WithTimeout(s.T().Context(), 10*time.Millisecond)
		defer cancel()
		_, err := st.Load(short)
		require.ErrorIs(s.T(), err, ErrDamaged)
		return nil
	})
	assert.Equal(s.T(), bad, s.read())
	require.ErrorIs(s.T(), err, ErrDamaged)
}

func (s *StoreSuite) TestASaveNeverReplacesAFileThatAppearedMeanwhile() {
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	text := s.read()
	require.NoError(s.T(), os.Remove(s.path))
	st := openEnvs(s.T(), s.path)
	err := st.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		s.write(text)
		return tx.Put(env{Name: "b"})
	})
	require.Error(s.T(), err)
	assert.Equal(s.T(), text, s.read())
}

func (s *StoreSuite) TestOnlyAWholeUnchangedReadMayReplaceTheFile() {
	s.damageB()
	text := s.read()
	f := openEnvs(s.T(), s.path).file
	for name, spoil := range map[string]func(*wholeFile){
		"never read":              func(w *wholeFile) { require.NoError(s.T(), w.reset()) },
		"short read":              func(w *wholeFile) { w.end-- },
		"grown since":             func(*wholeFile) { s.write(text + "{") },
		"cut since":               func(*wholeFile) { s.write(text[:len(text)-1]) },
		"replaced since":          func(*wholeFile) { s.swapFile(text, 0o600) },
		"newline not yet written": func(w *wholeFile) { w.tail = tailNeedsNewline },
	} {
		s.swapFile(text, 0o600)
		whole, err := f.readWholeFile()
		require.NoError(s.T(), err)
		spoil(whole)
		before := s.read()
		require.Error(s.T(), f.replace(whole, nil), name)
		assert.Equal(s.T(), before, s.read(), name)
		require.NoError(s.T(), whole.reset())
	}
}

func (s *StoreSuite) TestAWriteThatNeverGetsTheLockChangesNothing() {
	s.damageB()()
	before := s.read()
	st, holder := openEnvs(s.T(), s.path), openEnvs(s.T(), s.path)
	require.NoError(s.T(), holder.file.withLock(s.T().Context(), func() error {
		ctx, cancel := context.WithTimeout(s.T().Context(), 10*time.Millisecond)
		defer cancel()
		require.ErrorIs(s.T(), st.Put(ctx, env{Name: "d"}), context.DeadlineExceeded)
		_, err := st.Repair(ctx)
		require.ErrorIs(s.T(), err, context.DeadlineExceeded)
		return nil
	}))
	assert.Equal(s.T(), before, s.read())
}

func (s *StoreSuite) TestARepairNeverReplacesAFileItCannotRead() {
	s.damageB()()
	text := s.read()
	st := openEnvs(s.T(), s.path)
	for name, mode := range map[string]os.FileMode{"unreadable": 0, "read-only": 0o400} {
		s.swapFile(text, mode)
		_, err := st.Repair(s.T().Context())
		require.ErrorIs(s.T(), err, os.ErrPermission, name)
		require.NoError(s.T(), os.Chmod(s.path, 0o600))
		assert.Equal(s.T(), text, s.read(), name)
	}
	s.swapFile("hello\n", 0o600)
	_, err := st.Repair(s.T().Context())
	require.Error(s.T(), err)
	assert.Equal(s.T(), "hello\n", s.read())
}

// The lock cannot be taken, so no reread of the whole file hides a wrong count.
func (s *StoreSuite) TestADamagedLineIsCountedOnceAsTheFileGrows() {
	before, flush := s.sharedFlush()
	first := bytes.IndexByte(flush, '\n') + 1
	bad := encodeFlush([][]byte{[]byte(`"key":"x","put":{"name":"x"}`)}, 0)
	bad[len(bad)-4] ^= 1
	s.write(before + string(bad) + string(flush[:first]))
	require.NoError(s.T(), os.Remove(s.path+lockSuffix))
	require.NoError(s.T(), os.Mkdir(s.path+lockSuffix, 0o700))
	st := openEnvs(s.T(), s.path)
	for n := range 3 {
		s.write(before + string(bad) + string(flush[:first+n]))
		_, err := st.Load(s.T().Context())
		require.ErrorContains(s.T(), err, s.path+":3: line is damaged")
		assert.Equal(s.T(), 1, strings.Count(err.Error(), "line is damaged"), err.Error())
	}
}

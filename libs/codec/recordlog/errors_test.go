package recordlog

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *StoreSuite) TestALineFromANewerProgramIsNotDamage() {
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	s.appendRaw(`"new":1`)
	st := openEnvs(s.T(), s.path)
	got, err := st.Load(s.T().Context())
	require.ErrorIs(s.T(), err, ErrUnknownFormat)
	require.NotErrorIs(s.T(), err, ErrDamaged)
	assert.Equal(s.T(), []env{{Name: "a"}}, got)
	err = st.Put(s.T().Context(), env{Name: "b"})
	require.ErrorIs(s.T(), err, ErrUnknownFormat)
	assert.NotContains(s.T(), err.Error(), "Repair", "it would refuse")
}

func (s *StoreSuite) TestADamagedLineIsNotALineThatDoesNotDecode() {
	s.damageB()()
	_, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	require.ErrorIs(s.T(), err, ErrDamaged)
	require.NotErrorIs(s.T(), err, ErrUndecodable)
}

func (s *StoreSuite) TestAReadOfAMissingFileSaysSo() {
	st := openEnvs(s.T(), s.path)
	got, err := st.Load(s.T().Context())
	require.ErrorIs(s.T(), err, fs.ErrNotExist)
	require.ErrorContains(s.T(), err, s.path)
	assert.Nil(s.T(), got)
	_, err = st.Repair(s.T().Context())
	require.ErrorIs(s.T(), err, fs.ErrNotExist)
	_, err = st.Get(s.T().Context(), "a")
	require.ErrorIs(s.T(), err, ErrNotFound)
	require.ErrorIs(s.T(), err, fs.ErrNotExist)
	require.ErrorIs(s.T(), st.Delete(s.T().Context(), "a"), fs.ErrNotExist)
	require.NoFileExists(s.T(), s.path)

	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	_, err = st.Get(s.T().Context(), "b")
	require.ErrorIs(s.T(), err, ErrNotFound)
	require.NotErrorIs(s.T(), err, fs.ErrNotExist)
}

func (s *StoreSuite) TestAClosedStoreIsAClosedFile() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Close())
	_, err := st.Load(s.T().Context())
	require.ErrorIs(s.T(), err, fs.ErrClosed)
	_, err = st.Get(s.T().Context(), "a")
	require.ErrorIs(s.T(), err, fs.ErrClosed)
	require.ErrorIs(s.T(), st.Put(s.T().Context(), env{Name: "a"}), fs.ErrClosed)
}

func (s *StoreSuite) TestALineErrorSaysWhereTheLineIs() {
	s.damageB()()
	s.appendRaw(`"key":"n","put":{"name":7}`)
	_, err := openEnvs(s.T(), s.path).Load(s.T().Context())
	joined, ok := errors.AsType[interface {
		error
		Unwrap() []error
	}](err)
	require.True(s.T(), ok)
	var damaged, undecodable *LineError
	require.ErrorAs(s.T(), joined.Unwrap()[0], &damaged)
	require.ErrorAs(s.T(), joined.Unwrap()[1], &undecodable)
	require.ErrorIs(s.T(), damaged, ErrDamaged)
	require.ErrorIs(s.T(), undecodable, ErrUndecodable)
	assert.Equal(s.T(), []int{3, 5}, []int{damaged.Line, undecodable.Line})
	assert.Equal(s.T(), `{"name":7}`, string(undecodable.Text))
	for _, found := range []*LineError{damaged, undecodable} {
		assert.Contains(s.T(), strings.Split(s.read()[found.Offset:], "\n")[0], string(found.Text))
		assert.NotContains(s.T(), found.Error(), string(found.Text), "the message leaves the text out")
	}
}

func (s *StoreSuite) TestATransactionStartsAMissingFile() {
	require.NoError(s.T(), openEnvs(s.T(), s.path).RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		got, err := tx.Load()
		require.NoError(s.T(), err)
		assert.Empty(s.T(), got)
		_, err = tx.Get("a")
		require.ErrorIs(s.T(), err, ErrNotFound)
		return tx.Put(env{Name: "a"})
	}))
	assert.Equal(s.T(), []env{{Name: "a"}}, s.load(s.path))
}

func (s *StoreSuite) TestATransactionSaysWhenItCannotRead() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a"}))
	text := s.read()
	require.Error(s.T(), st.RunTransaction(s.T().Context(), func(_ context.Context, tx *Tx[env]) error {
		s.swapFile(text, 0)
		_, err := st.Load(s.T().Context())
		require.ErrorIs(s.T(), err, fs.ErrPermission)
		_, err = tx.Load()
		require.ErrorIs(s.T(), err, errNotRead)
		_, err = tx.Get("a")
		require.ErrorIs(s.T(), err, errNotRead)
		require.ErrorIs(s.T(), tx.Delete("a"), errNotRead)
		return tx.Put(env{Name: "a"})
	}))
}

func (s *StoreSuite) TestADroppedSaveIsLoggedOnlyOnceItIsCut() {
	var said bytes.Buffer
	require.NoError(s.T(), openEnvs(s.T(), s.path).Put(s.T().Context(), env{Name: "a"}))
	s.write(s.read() + `{"sum":"0000`)
	st := openLoggedEnvs(s.T(), s.path, slog.New(slog.NewTextHandler(&said, nil)))
	writable := st.file.snapshot.file
	readOnly, err := os.Open(s.path)
	require.NoError(s.T(), err)
	st.file.snapshot.file = readOnly
	require.Error(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
	assert.Empty(s.T(), said.String())

	st.file.snapshot.file = writable
	require.NoError(s.T(), readOnly.Close())
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
	assert.Contains(s.T(), said.String(), "dropped a save no writer finished")
}

func (s *StoreSuite) TestACompactionLogsTheSaveItDrops() {
	var said bytes.Buffer
	st := openLoggedEnvs(s.T(), s.path, slog.New(slog.NewTextHandler(&said, nil)))
	for i := range 200 {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Version: strconv.Itoa(i)}))
	}
	s.write(s.read() + `{"sum":"0000`)
	st.file.compactFloor = 0
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "b"}))
	assert.Len(s.T(), splitLines(s.T(), s.path), 3, "it compacted")
	assert.Equal(s.T(), 1, strings.Count(said.String(), "dropped a save no writer finished"))
}

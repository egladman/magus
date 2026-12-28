package recordlog

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saved is the text of every line that repairs have removed so far.
func (s *StoreSuite) saved() []string {
	var out []string
	for _, text := range splitLines(s.T(), s.path+damagedSuffix) {
		var l struct {
			Text  string `json:"text"`
			Bytes []byte `json:"bytes"`
		}
		require.NoError(s.T(), json.Unmarshal(text, &l), string(text))
		out = append(out, l.Text+string(l.Bytes))
	}
	return out
}

func (s *StoreSuite) TestARepairKeepsWhatReadsAndSavesTheRestElsewhere() {
	s.damageB()()
	bad := strings.Split(s.read(), "\n")[2]
	st, other := openEnvs(s.T(), s.path), openEnvs(s.T(), s.path)
	got, err := st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.True(s.T(), got.Rewritten)
	assert.Equal(s.T(), st.file.path+damagedSuffix, got.SavedPath)
	require.Len(s.T(), got.Removed, 1)
	assert.Equal(s.T(), 3, got.Removed[0].Line)
	assert.Equal(s.T(), bad, string(got.Removed[0].Text))
	require.ErrorIs(s.T(), got.Removed[0], ErrDamaged)
	assert.Equal(s.T(), []string{bad}, s.saved())
	for _, each := range []*Store[env]{st, other} {
		records, err := each.Load(s.T().Context())
		require.NoError(s.T(), err)
		assert.Equal(s.T(), []env{{Name: "a"}, {Name: "c"}}, records)
		require.NoError(s.T(), each.Put(s.T().Context(), env{Name: "a"}))
	}
}

func (s *StoreSuite) TestASecondRepairKeepsTheLinesOfTheFirst() {
	s.damageB()()
	st := openEnvs(s.T(), s.path)
	_, err := st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	first := s.saved()
	require.Len(s.T(), first, 1)
	s.write(strings.Replace(s.read(), `"name":"c"`, `"name":"y"`, 1))
	_, err = st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	require.Len(s.T(), s.saved(), 2)
	assert.Equal(s.T(), first[0], s.saved()[0])
	assert.Contains(s.T(), s.saved()[1], `"name":"y"`)
}

func (s *StoreSuite) TestARepairLeavesAWholeFileAlone() {
	s.damageB()
	before := s.read()
	got, err := openEnvs(s.T(), s.path).Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), RepairResult{Rewritten: false}, got)
	assert.Equal(s.T(), before, s.read())
	assert.NoFileExists(s.T(), s.path+damagedSuffix)
}

// Each step is on the disk before the next begins, so a crash leaves what a failed step does.
func (s *StoreSuite) TestARepairThatStopsPartWayLosesNothing() {
	s.damageB()()
	before, bad := s.read(), strings.Split(s.read(), "\n")[2]
	st := openEnvs(s.T(), s.path)
	for _, step := range []struct {
		blocked string
		saved   []string
		message string
	}{{blocked: damagedSuffix, message: "save the damaged lines"},
		{blocked: damagedSuffix + ".next", message: "save the damaged lines"},
		{blocked: ".next", saved: []string{bad}, message: "rewrite without the lines saved in " + st.file.path + damagedSuffix}} {
		require.NoError(s.T(), os.MkdirAll(s.path+step.blocked+"/x", 0o700))
		_, err := st.Repair(s.T().Context())
		require.ErrorContains(s.T(), err, step.message)
		assert.Equal(s.T(), before, s.read(), step.blocked)
		s.reportsDamage(st)
		require.NoError(s.T(), os.RemoveAll(s.path+step.blocked))
		if step.saved == nil {
			assert.NoFileExists(s.T(), s.path+damagedSuffix, step.blocked)
			continue
		}
		assert.Equal(s.T(), step.saved, s.saved(), "the damaged line is safe before the file changes")
	}
	_, err := st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []string{bad, bad}, s.saved())
	assert.Equal(s.T(), []env{{Name: "a"}, {Name: "c"}}, s.load(s.path))
}

func (s *StoreSuite) TestDamageToAnyByteCanBeRepaired() {
	before, flush := s.sharedFlush()
	body, err := appendBody(nil, []record{{kind: recordPut, key: "z", raw: []byte(`{"name":"z"}`)}})
	require.NoError(s.T(), err)
	after := encodeFlush([][]byte{body}, int64(len(before)+len(flush)))
	// kept is what still reads with byte i damaged. A damaged newline joins two lines and
	// spoils both, but the last one in the file spoils none.
	kept := func(i int, later string) []env {
		hit, newline := bytes.Count(flush[:i], []byte{'\n'}), flush[i] == '\n'
		out := []env{{Name: "a"}}
		for n, e := range []env{{Name: "a", Version: "v2"}, {Name: "b"}, {Name: "c"}, {Name: "z"}} {
			switch {
			case n == 3 && later == "":
			case i == len(flush)-1 && later == "", n != hit && (!newline || n != hit+1):
				if n == 0 {
					out = nil
				}
				out = append(out, e)
			}
		}
		return out
	}
	for _, later := range []string{"", string(after)} {
		for i := range flush {
			bad := bytes.Clone(flush)
			bad[i] ^= 1
			s.write(before + string(bad) + later)
			st := openUnsyncedEnvs(s.T(), s.path)
			got, err := st.Repair(s.T().Context())
			require.NoError(s.T(), err, "byte %d", i)
			records, err := st.Load(s.T().Context())
			require.NoError(s.T(), err, "byte %d", i)
			require.ElementsMatch(s.T(), kept(i, later), records, "byte %d", i)
			for _, l := range got.Removed {
				require.Contains(s.T(), string(bad)+later, string(l.Text), "byte %d", i)
			}
			require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "next"}))
		}
	}
}

func (s *StoreSuite) TestARepairKeepsALineWhoseNewlineWasDamaged() {
	s.damageB()
	s.write(strings.TrimSuffix(s.read(), "\n") + "\v")
	st := openEnvs(s.T(), s.path)
	_, err := st.Load(s.T().Context())
	require.ErrorIs(s.T(), err, ErrDamaged)
	require.NoError(s.T(), os.MkdirAll(s.path+".next/x", 0o700))
	_, err = st.Repair(s.T().Context())
	require.ErrorContains(s.T(), err, "rewrite the file: ")
	require.NoError(s.T(), os.RemoveAll(s.path+".next"))
	got, err := st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), RepairResult{Rewritten: true}, got, "the file was mended and nothing was lost")
	assert.Equal(s.T(), []env{{Name: "a"}, {Name: "b"}, {Name: "c"}}, s.load(s.path))
}

func (s *StoreSuite) TestARepairSavesBytesThatAreNotText() {
	s.damageB()()
	bad := strings.Replace(s.read(), `"name":"x"`, "\"name\":\"\xff\"", 1)
	s.write(bad)
	_, err := openEnvs(s.T(), s.path).Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []string{strings.Split(bad, "\n")[2]}, s.saved())
}

func (s *StoreSuite) TestARepairRemovesAnUnfinishedSaveToo() {
	s.damageB()()
	s.write(s.read() + `{"sum":"0000`)
	got, err := openEnvs(s.T(), s.path).Repair(s.T().Context())
	require.NoError(s.T(), err)
	require.Len(s.T(), got.Removed, 2)
	require.ErrorIs(s.T(), got.Removed[1], ErrUnfinished)
	assert.Equal(s.T(), `{"sum":"0000`, s.saved()[1])
}

// appendRaw adds a line with a good checksum to the file.
func (s *StoreSuite) appendRaw(body string) {
	s.write(s.read() + string(encodeFlush([][]byte{[]byte(body)}, 0)))
}

func (s *StoreSuite) TestARepairKeepsARecordThatDoesNotDecode() {
	s.damageB()()
	s.appendRaw(`"key":"n","put":{"name":7}`)
	_, err := openEnvs(s.T(), s.path).Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Contains(s.T(), s.read(), `{"name":7}`)
}

// A newer program wrote this line, so taking it for damage would lose a good save.
func (s *StoreSuite) TestALineInAnUnknownFormStopsARepair() {
	s.damageB()()
	s.appendRaw(`"new":1`)
	before := s.read()
	_, err := openEnvs(s.T(), s.path).Repair(s.T().Context())
	require.ErrorIs(s.T(), err, ErrUnknownFormat)
	assert.Equal(s.T(), before, s.read())
	assert.NoFileExists(s.T(), s.path+damagedSuffix)
}

func (s *StoreSuite) TestARepairIsAWriteLikeAnyOther() {
	st := openEnvs(s.T(), s.path)
	require.NoError(s.T(), st.RunTransaction(s.T().Context(), func(ctx context.Context, _ *Tx[env]) error {
		_, err := st.Repair(ctx)
		require.ErrorIs(s.T(), err, ErrInTransaction)
		return nil
	}))
	require.NoError(s.T(), st.Close())
	_, err := st.Repair(s.T().Context())
	require.ErrorIs(s.T(), err, fs.ErrClosed)
}

func (s *StoreSuite) TestARepairDuringSavesLosesNone() {
	st := openUnsyncedEnvs(s.T(), s.path)
	require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "0"}))
	done := make(chan struct{})
	for i := range 4 {
		go func() {
			for n := range 100 {
				assert.NoError(s.T(), st.Put(context.Background(), env{Name: strconv.Itoa(1000*i + n)}))
			}
			done <- struct{}{}
		}()
	}
	var errs error
	for left := 4; left > 0; {
		select {
		case <-done:
			left--
		default:
		}
		_, err := st.Repair(s.T().Context())
		errs = errors.Join(errs, err)
	}
	require.NoError(s.T(), errs)
	assert.Len(s.T(), s.load(s.path), 400)
}

// The file grows after an old line is damaged, so the open store reads only the new bytes.
func (s *StoreSuite) TestACompactionNeverHidesDamage() {
	damage := s.damageB()
	st := openEnvs(s.T(), s.path)
	_, err := st.Load(s.T().Context())
	require.NoError(s.T(), err)
	damage()
	s.appendRaw(`"key":"d","put":{"name":"d"}`)

	st.file.compactFloor = 0
	for i := 0; err == nil && i < 200; i++ {
		err = st.Put(s.T().Context(), env{Name: "a", Version: strconv.Itoa(i)})
	}
	require.ErrorIs(s.T(), err, ErrDamaged)
	assert.Contains(s.T(), s.read(), `"name":"x"`, "the damaged line is still there to repair")
	got, err := st.Repair(s.T().Context())
	require.NoError(s.T(), err)
	assert.Len(s.T(), got.Removed, 1)
}

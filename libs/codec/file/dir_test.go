package file

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type DirSuite struct {
	suite.Suite
	root string
}

func TestDir(t *testing.T) { suite.Run(t, new(DirSuite)) }

func (s *DirSuite) SetupTest() { s.root = s.T().TempDir() }

func (s *DirSuite) dir(prefixes ...DirOption) *Dir {
	d, err := OpenDir(s.root, prefixes...)
	require.NoError(s.T(), err)
	return d
}

// envs declares a prefix whose stores hold env records.
func envs(name string, opts ...Option) DirOption {
	return Prefix(name, append([]Option{WithHolds("env")}, opts...)...)
}

func (s *DirSuite) save(d *Dir, name string) error {
	st, err := Open(d, name, envKey)
	if err != nil {
		return err
	}
	defer func() { require.NoError(s.T(), st.Close()) }()
	return st.Put(s.T().Context(), env{Name: "a"})
}

func (s *DirSuite) TestAStoreGoesUnderTheRoot() {
	require.NoError(s.T(), s.save(s.dir(envs("deploys/history")), "deploys/history/staging"))
	raw, err := os.ReadFile(filepath.Join(s.root, "deploys", "history", "staging"))
	require.NoError(s.T(), err)
	assert.Contains(s.T(), string(raw), `"holds":"env"`)
}

func (s *DirSuite) TestAPrefixCanBeAStore() {
	require.NoError(s.T(), s.save(s.dir(envs("jobs")), "jobs"))
	assert.FileExists(s.T(), filepath.Join(s.root, "jobs"))
}

func (s *DirSuite) TestTheLongestPrefixWinsAndTakesNothingFromAShorterOne() {
	d := s.dir(envs("deploys", WithPerm(0o640), WithoutSync()), Prefix("deploys/history", WithHolds("deploy")))
	_, o, err := d.place("deploys/staging")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), options{holds: "env", perm: 0o640, noSync: true, log: o.log}, o)
	_, o, err = d.place("deploys/history/staging")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), options{holds: "deploy", perm: 0o600, log: o.log}, o)
	_, o, err = d.place("deploys/history-of-staging")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "env", o.holds, "a prefix matches whole segments")
}

func (s *DirSuite) TestAnUndeclaredNameNamesTheClosestPrefix() {
	d := s.dir(envs("deploys"), envs("deploys/history"), envs("jobs"))
	for name, closest := range map[string]string{
		"deploy/staging":         "deploys",
		"deploy/history/staging": "deploys/history",
		"job":                    "jobs",
		"deploys-old":            "deploys",
	} {
		err := s.save(d, name)
		require.ErrorIs(s.T(), err, ErrUndeclared, name)
		assert.ErrorContains(s.T(), err, `the closest is "`+closest+`"`, name)
	}
	left, err := os.ReadDir(s.root)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), left, "nothing is written to a near match")
}

func (s *DirSuite) TestTheDirectoryOfAPrefixIsNotAStore() {
	require.ErrorIs(s.T(), s.save(s.dir(envs("deploys"), envs("deploys/history")), "deploys"), ErrBadName)
}

func (s *DirSuite) TestEveryBadPrefixIsReportedAtOnce() {
	_, err := OpenDir(s.root, envs("Deploys"), envs("jobs.jsonl"), envs("a"), envs("a"),
		envs("deploys/deploy-history"), envs("b//c"), envs("/abs"), envs("../up"), envs(""),
		envs("mode", WithPerm(0)), envs("log", WithLog(nil)))
	require.ErrorIs(s.T(), err, ErrBadName)
	for _, want := range []string{`"Deploys" holds "D"`, `"jobs.jsonl" holds "."`, `"a" is declared twice`,
		`"deploy-history" repeats its parent "deploys"`, `"b//c" has an empty segment`, `"/abs" has an empty segment`,
		`"../up" holds "."`, `"" has an empty segment`, `prefix "mode" needs`, `prefix "log" needs`} {
		assert.ErrorContains(s.T(), err, want)
	}
	_, err = OpenDir(s.root)
	require.Error(s.T(), err)
	_, err = OpenDir("", envs("a"))
	require.Error(s.T(), err)
}

func (s *DirSuite) TestEveryPrefixSaysWhatItsStoresHold() {
	_, err := OpenDir(s.root, Prefix("deploys"), envs("jobs"), Prefix("builds", WithoutSync()), Prefix("runs", WithHolds("")))
	for _, name := range []string{"deploys", "builds", "runs"} {
		require.ErrorContains(s.T(), err, `prefix "`+name+`" needs WithHolds`)
	}
	assert.NotContains(s.T(), err.Error(), `"jobs"`)
}

func (s *DirSuite) TestANameCannotLeaveTheRoot() {
	d := s.dir(envs("envs"))
	for _, name := range []string{"envs/../../x", "../x", "/etc/x", "envs/./x", "envs/", "envs/x.lock", `envs\x`, ""} {
		require.ErrorIs(s.T(), s.save(d, name), ErrBadName, name)
	}
}

func (s *DirSuite) TestALinkCannotLeaveTheRoot() {
	outside := s.T().TempDir()
	for name, target := range map[string]string{
		"envs/file":       filepath.Join(outside, "file"),
		"envs/there":      outside,
		"envs/up":         filepath.Join("..", "..", "elsewhere"),
		"envs/plain.lock": filepath.Join(outside, "lock"),
	} {
		link := filepath.Join(s.root, filepath.FromSlash(name))
		require.NoError(s.T(), os.MkdirAll(filepath.Dir(link), 0o700))
		require.NoError(s.T(), os.Symlink(target, link))
	}
	d := s.dir(envs("envs"))
	for _, name := range []string{"envs/file", "envs/there/x", "envs/up", "envs/up/x", "envs/plain"} {
		require.ErrorIs(s.T(), s.save(d, name), ErrEscapes, name)
	}
	left, err := os.ReadDir(outside)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), left)
}

func (s *DirSuite) TestASaveThroughALinkInsideTheRootKeepsTheLink() {
	d := s.dir(envs("envs"))
	require.NoError(s.T(), s.save(d, "envs/one"))
	link := filepath.Join(s.root, "envs", "two")
	require.NoError(s.T(), os.Symlink("one", link))
	st, err := Open(d, "envs/two", envKey)
	require.NoError(s.T(), err)
	defer func() { require.NoError(s.T(), st.Close()) }()
	st.compactFloor = 0
	for i := range 200 {
		require.NoError(s.T(), st.Put(s.T().Context(), env{Name: "a", Tags: make([]string, i%2+1)}))
	}
	info, err := os.Lstat(link)
	require.NoError(s.T(), err)
	assert.NotZero(s.T(), info.Mode()&fs.ModeSymlink)
	one, err := Open(d, "envs/one", envKey)
	require.NoError(s.T(), err)
	defer func() { require.NoError(s.T(), one.Close()) }()
	got, err := one.Load()
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []env{{Name: "a", Tags: make([]string, 2)}}, got)
}

func (s *DirSuite) TestTheFirstSaveCreatesTheRoot() {
	s.root = filepath.Join(s.root, "not", "yet")
	d := s.dir(envs("envs"))
	assert.NoDirExists(s.T(), s.root)
	require.NoError(s.T(), s.save(d, "envs/a"))
	assert.FileExists(s.T(), filepath.Join(s.root, "envs", "a"))
}

func (s *DirSuite) TestOpenNeedsADirectoryAndAKey() {
	_, err := Open(nil, "envs", envKey)
	require.Error(s.T(), err)
	_, err = Open[env](s.dir(envs("envs")), "envs", nil)
	require.Error(s.T(), err)
}

func BenchmarkPlace(b *testing.B) {
	d, err := OpenDir(b.TempDir(), envs("deploys"), envs("deploys/history"), envs("jobs"))
	require.NoError(b, err)
	for b.Loop() {
		if _, _, err := d.place("deploys/history/staging"); err != nil {
			b.Fatal(err)
		}
	}
}

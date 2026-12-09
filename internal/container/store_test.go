package container

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

type StoreSuite struct{ suite.Suite }

func TestStoreSuite(t *testing.T) { suite.Run(t, new(StoreSuite)) }

func (s *StoreSuite) TestLastLinePerKeyWins() {
	dir := s.T().TempDir()
	store := NewStore(dir)
	s.Equal(filepath.Join(dir, "container", "layers.jsonl"), store.Path())

	_, ok, err := store.Get("k")
	s.Require().NoError(err, "a file not written yet holds nothing")
	s.False(ok)

	call := containertypes.Call{
		Process: containertypes.Process{Args: []string{"/bin/true"}, Cwd: "/"},
		Network: containertypes.NetworkNone,
		Mounts:  []containertypes.Mount{{Source: "src", Destination: "/src"}},
	}
	parent := imagetypes.Digest{Algorithm: "sha256", Encoded: "aa"}
	digest := func(enc string) imagetypes.Digest { return imagetypes.Digest{Algorithm: "sha256", Encoded: enc} }
	first := Entry{
		Key: "k", Parent: parent, Call: call, Blob: digest("01"), DiffID: digest("d1"), Size: 5,
		ExitStatus: 2, Duration: 1500 * time.Millisecond, Tool: "docker", ToolVersion: "27",
	}
	first.Call.Process.Env = map[string]string{"A": "1"}
	second := first
	second.Blob = digest("02")
	other := Entry{Key: "j", Parent: digest("bb"), Call: call, Blob: digest("03")}
	for _, e := range []Entry{first, second, other} {
		s.Require().NoError(store.Put(s.T().Context(), e))
	}

	got, ok, err := store.Get("k")
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(second, got)

	reopened := NewStore(dir)
	got, ok, err = reopened.Get("k")
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(second, got, "a reopened store sees the last line")
	_, ok, err = reopened.Get("absent")
	s.Require().NoError(err)
	s.False(ok)

	raw, err := os.ReadFile(store.Path())
	s.Require().NoError(err)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	s.Len(lines, 3, "one line per Put")
	s.Contains(lines[0], `"mounts":[{"source":"src","destination":"/src"}]`, "a line's keys are snake_case")

	got, ok, err = reopened.Nearest([]string{"/bin/true"}, parent)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("k", got.Key, "the entry over the parent wins over a later one over another")
	got, ok, err = reopened.Nearest([]string{"/bin/true"}, digest("cc"))
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("j", got.Key, "failing the parent, the latest entry with the args")
	_, ok, err = reopened.Nearest([]string{"/bin/false"}, parent)
	s.Require().NoError(err)
	s.False(ok)

	s.Require().NoError(os.WriteFile(store.Path(), []byte("not json\n"), 0o644))
	_, _, err = store.Get("k")
	var undecodable *codeclines.EntryError
	s.Require().ErrorAs(err, &undecodable)
	s.Equal(1, undecodable.Line)
}

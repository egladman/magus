package container

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/container/apitest"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

type ContainerSuite struct{ suite.Suite }

func TestContainerSuite(t *testing.T) { suite.Run(t, new(ContainerSuite)) }

func (s *ContainerSuite) call() containertypes.Call {
	return containertypes.Call{
		Process: containertypes.Process{Args: []string{"/bin/true"}, Cwd: "/"},
		Network: containertypes.NetworkNone,
	}
}

func (s *ContainerSuite) TestClientSpeaksOverAUnixSocket() {
	_, err := NewClient("")
	s.Require().ErrorContains(err, "empty")
	_, err = NewClient("api.sock")
	s.Require().ErrorContains(err, "absolute")

	srv := apitest.New(s.T())
	c, err := NewClient(srv.Socket())
	s.Require().NoError(err)
	s.Equal(srv.Socket(), c.Socket())

	ctx := s.T().Context()
	_, err = c.Version(ctx)
	s.Require().ErrorIs(err, errNotBuilt)
	s.Require().ErrorIs(c.Load(ctx, nil), errNotBuilt)
	_, err = c.Create(ctx, "img", s.call())
	s.Require().ErrorIs(err, errNotBuilt)
	s.Require().ErrorIs(c.Start(ctx, "id"), errNotBuilt)
	_, err = c.Wait(ctx, "id")
	s.Require().ErrorIs(err, errNotBuilt)
	_, err = c.Logs(ctx, "id")
	s.Require().ErrorIs(err, errNotBuilt)
	_, err = c.Changes(ctx, "id")
	s.Require().ErrorIs(err, errNotBuilt)
	_, err = c.Export(ctx, "id")
	s.Require().ErrorIs(err, errNotBuilt)
	s.Require().ErrorIs(c.Remove(ctx, "id"), errNotBuilt)
}

func (s *ContainerSuite) TestKeyChangesWithEachInput() {
	parent := imagetypes.Digest{Algorithm: "sha256", Encoded: "aa"}
	s.Empty(Key(parent, s.call().Process, containertypes.NetworkNone, nil, nil), "the key is not built: it answers \"\"")
}

func (s *ContainerSuite) TestStoreLastLinePerKeyWins() {
	dir := s.T().TempDir()
	store := NewStore(dir)
	s.Equal(filepath.Join(dir, "container", "layers.jsonl"), store.Path())

	first := Entry{Key: "k", Call: s.call(), Blob: imagetypes.Digest{Algorithm: "sha256", Encoded: "01"}}
	second := first
	second.Blob = imagetypes.Digest{Algorithm: "sha256", Encoded: "02"}
	firstLine, err := first.MarshalJSON()
	s.Require().NoError(err)
	secondLine, err := second.MarshalJSON()
	s.Require().NoError(err)
	s.Require().NoError(os.MkdirAll(filepath.Dir(store.Path()), 0o755))
	s.Require().NoError(os.WriteFile(store.Path(), append(append(append(firstLine, '\n'), secondLine...), '\n'), 0o644))

	var back Entry
	s.Require().NoError(back.UnmarshalJSON(firstLine))
	s.Equal(first, back)

	_, ok, err := store.Get("k")
	s.Require().NoError(err)
	s.False(ok, "the reader is not built: every key misses")
	_, ok, err = store.Nearest([]string{"/bin/true"}, imagetypes.Digest{})
	s.Require().NoError(err)
	s.False(ok)
	s.Require().ErrorIs(store.Put(first), errNotBuilt)
}

func (s *ContainerSuite) TestLayerHitStartsNoProcess() {
	srv := apitest.New(s.T())
	started := false
	srv.OnProcess(func(*apitest.Tree, containertypes.Process) int {
		started = true
		return 0
	})
	c, err := NewClient(srv.Socket())
	s.Require().NoError(err)
	store := NewStore(s.T().TempDir())

	unset := s.call()
	unset.Network = containertypes.NetworkUnset
	_, err = Layer(s.T().Context(), c, store, "from", "to", unset)
	s.Require().ErrorIs(err, containertypes.ErrNetworkUnset)

	_, err = Layer(s.T().Context(), c, store, "from", "to", s.call())
	s.Require().ErrorIs(err, errNotBuilt)
	s.False(started)
}

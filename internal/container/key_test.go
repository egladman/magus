package container

import (
	"testing"

	"github.com/stretchr/testify/suite"

	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

type KeySuite struct{ suite.Suite }

func TestKeySuite(t *testing.T) { suite.Run(t, new(KeySuite)) }

func (s *KeySuite) TestKeyChangesWithEachInput() {
	parent := imagetypes.Digest{Algorithm: "sha256", Encoded: "aa"}
	mount := []MountDigest{{Destination: "/src", Digest: imagetypes.Digest{Algorithm: "sha256", Encoded: "m1"}}}
	dirs := []containertypes.PersistentDir{{Name: "cache", Destination: "/cache"}}
	proc := containertypes.Process{
		Args: []string{"/bin/build"}, Env: map[string]string{"A": "1"}, Cwd: "/src",
		User: containertypes.User{UID: 1, GID: 1},
	}
	with := func(edit func(*containertypes.Process)) containertypes.Process {
		p := proc
		p.Env = map[string]string{"A": "1"}
		edit(&p)
		return p
	}
	net := containertypes.NetworkNone

	base := Key(parent, proc, net, mount, dirs)
	s.Len(base, 64)
	s.Equal(base, Key(parent, proc, net, mount, dirs), "the key is deterministic")

	variants := map[string]string{
		"parent":   Key(imagetypes.Digest{Algorithm: "sha256", Encoded: "bb"}, proc, net, mount, dirs),
		"args":     Key(parent, with(func(p *containertypes.Process) { p.Args = []string{"/bin/build", "-v"} }), net, mount, dirs),
		"env key":  Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"B": "1"} }), net, mount, dirs),
		"env val":  Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"A": "2"} }), net, mount, dirs),
		"cwd":      Key(parent, with(func(p *containertypes.Process) { p.Cwd = "/tmp" }), net, mount, dirs),
		"uid":      Key(parent, with(func(p *containertypes.Process) { p.User.UID = 2 }), net, mount, dirs),
		"gid":      Key(parent, with(func(p *containertypes.Process) { p.User.GID = 2 }), net, mount, dirs),
		"network":  Key(parent, proc, containertypes.NetworkEgress, mount, dirs),
		"mount":    Key(parent, proc, net, []MountDigest{{Destination: "/src", Digest: imagetypes.Digest{Algorithm: "sha256", Encoded: "m2"}}}, dirs),
		"mount at": Key(parent, proc, net, []MountDigest{{Destination: "/other", Digest: mount[0].Digest}}, dirs),
		"no mount": Key(parent, proc, net, nil, dirs),
		"dir name": Key(parent, proc, net, mount, []containertypes.PersistentDir{{Name: "other", Destination: "/cache"}}),
		"dir at":   Key(parent, proc, net, mount, []containertypes.PersistentDir{{Name: "cache", Destination: "/elsewhere"}}),
		"no dir":   Key(parent, proc, net, mount, nil),
	}
	seen := map[string]string{base: "base"}
	for name, key := range variants {
		s.NotEqual(base, key, name)
		prior, dup := seen[key]
		s.False(dup, "%s collides with %s", name, prior)
		seen[key] = name
	}

	s.Equal(Key(parent, with(func(p *containertypes.Process) { p.Env = nil }), net, nil, nil),
		Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{} }), net, []MountDigest{}, []containertypes.PersistentDir{}),
		"a nil list and an empty one hash alike")
	s.Equal(Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"A": "1", "B": "2"} }), net, nil, nil),
		Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"B": "2", "A": "1"} }), net, nil, nil))
}

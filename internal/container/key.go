package container

import (
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

// MountDigest is one mount as the key holds it: its destination and the digest of
// its source tree's paths, modes and bytes.
type MountDigest struct {
	Destination string
	Digest      imagetypes.Digest
}

// Key is the cache key of a process layer, under the salt container.layer/v1alpha1.
// It hashes parent, the process, the network, each mount's digest, and each
// persistent directory's name and destination. The tool, the host and the clock are
// not in it.
//
// The first slice has not built it: it answers "", which no store holds.
func Key(parent imagetypes.Digest, process containertypes.Process, network containertypes.Network, mounts []MountDigest, dirs []containertypes.PersistentDir) string {
	return ""
}

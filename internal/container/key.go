package container

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/egladman/magus/libs/codec/json"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

const keySalt = "container.layer/v1alpha1"

// keyInputs is what Key hashes. The codec writes fields in declaration order
// and map keys sorted, so this order is the documented one.
type keyInputs struct {
	Salt           string                 `json:"salt"`
	Parent         string                 `json:"parent"`
	Args           []string               `json:"args"`
	Env            map[string]string      `json:"env"`
	Cwd            string                 `json:"cwd"`
	User           keyUser                `json:"user"`
	Network        containertypes.Network `json:"network"`
	Mounts         []keyMount             `json:"mounts"`
	PersistentDirs []keyDir               `json:"persistent_dirs"`
}

type keyUser struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

type keyMount struct {
	Destination string `json:"destination"`
	Digest      string `json:"digest"`
}

type keyDir struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
}

// MountDigest is one mount as the key holds it: its destination and the digest of
// its source tree's paths, modes and bytes.
type MountDigest struct {
	Destination string
	Digest      imagetypes.Digest
}

// Key is the hex sha256 of one JSON object under the salt container.layer/v1alpha1.
// Its inputs, in order: parent digest, args, env, cwd, user, network, mounts,
// persistent directories. Mounts and directories keep the order given.
// A nil list hashes like an empty one. The tool, host and clock are not inputs.
func Key(parent imagetypes.Digest, process containertypes.Process, network containertypes.Network, mounts []MountDigest, dirs []containertypes.PersistentDir) string {
	in := keyInputs{
		Salt:           keySalt,
		Parent:         parent.String(),
		Args:           append([]string{}, process.Args...),
		Env:            process.Env,
		Cwd:            process.Cwd,
		User:           keyUser{UID: process.User.UID, GID: process.User.GID},
		Network:        network,
		Mounts:         make([]keyMount, 0, len(mounts)),
		PersistentDirs: make([]keyDir, 0, len(dirs)),
	}
	if in.Env == nil {
		in.Env = map[string]string{}
	}
	for _, m := range mounts {
		in.Mounts = append(in.Mounts, keyMount{Destination: m.Destination, Digest: m.Digest.String()})
	}
	for _, d := range dirs {
		in.PersistentDirs = append(in.PersistentDirs, keyDir{Name: d.Name, Destination: d.Destination})
	}
	data, err := json.Marshal(in)
	if err != nil {
		// Unreachable for strings, ints and string maps; "" is a key no store holds.
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

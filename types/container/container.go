package container

import (
	"errors"
	"fmt"
	"slices"
)

// User is the runtime-spec's process user. 0 is root.
type User struct {
	UID int `buzz:"uid"`
	GID int `buzz:"gid"`
}

// Process is the one program a container runs. Args is an argv: no shell runs
// unless it names one. Env merges over the layout's config Env. Cwd and User are
// never read from the image config.
type Process struct {
	Args []string
	Env  map[string]string
	Cwd  string
	User User
}

// Mount is a read-only host directory a process sees. Source is
// workspace-relative; Destination is absolute in the container.
type Mount struct {
	Source      string
	Destination string
}

// PersistentDir is a named directory kept between processes. It is never part
// of a layer or a key, so what an earlier process left in it is invisible to
// the cache.
type PersistentDir struct {
	Name        string
	Destination string
}

// Network is what a process can reach. NetworkUnset is refused: neither value
// is a default.
type Network string

const (
	NetworkUnset  Network = ""
	NetworkNone   Network = "none"
	NetworkEgress Network = "egress"
)

// ErrNetworkUnset is the refusal [Network.Check] returns for the unset value.
var ErrNetworkUnset = errors.New("container: network is required: name none or egress")

// Values lists the networks a call may name, excluding the unset value.
func (Network) Values() []string { return []string{string(NetworkNone), string(NetworkEgress)} }

// Check refuses the unset value with [ErrNetworkUnset] and any name outside
// [Network.Values].
func (n Network) Check() error {
	switch {
	case n == NetworkUnset:
		return ErrNetworkUnset
	case !slices.Contains(n.Values(), string(n)):
		return fmt.Errorf("container: network %q is not one of %v", string(n), n.Values())
	}
	return nil
}

// Dialect is the shell family a [Shell] belongs to, which picks its strict flags.
// DialectUnset is refused: no dialect is a default. The names copy the guard's
// dialects minus bats, since types imports nothing under internal/.
type Dialect string

const (
	DialectUnset Dialect = ""
	DialectPosix Dialect = "posix"
	DialectBash  Dialect = "bash"
	DialectMksh  Dialect = "mksh"
	DialectZsh   Dialect = "zsh"
)

// ErrDialectUnset is the refusal [Dialect.Check] returns for the unset value.
var ErrDialectUnset = errors.New("container: dialect is required: name posix, bash, mksh or zsh")

// Values lists the dialects a shell may name, excluding the unset value.
func (Dialect) Values() []string {
	return []string{string(DialectPosix), string(DialectBash), string(DialectMksh), string(DialectZsh)}
}

// Check refuses the unset value with [ErrDialectUnset] and any name outside
// [Dialect.Values].
func (d Dialect) Check() error {
	switch {
	case d == DialectUnset:
		return ErrDialectUnset
	case !slices.Contains(d.Values(), string(d)):
		return fmt.Errorf("container: dialect %q is not one of %v", string(d), d.Values())
	}
	return nil
}

// Shell is the interpreter container\wrap runs a line in: its path in the
// image and its dialect. Both are required.
type Shell struct {
	Path    string
	Dialect Dialect
}

// Call is one container\layer call's arguments besides its two layouts.
type Call struct {
	Process        Process
	Network        Network
	Mounts         []Mount
	PersistentDirs []PersistentDir
}

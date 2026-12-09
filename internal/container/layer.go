package container

import (
	"context"

	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

// Layer runs call's process in a container made from the layout at from. It writes
// a layout at to holding one more layer: the paths that process changed. A key the
// store holds links the kept layer into to and starts no process.
//
// The first slice has not built it: it refuses before reading from or the store.
func Layer(ctx context.Context, client *Client, store *Store, from, to string, call containertypes.Call) (imagetypes.Layout, error) {
	if err := call.Network.Check(); err != nil {
		return imagetypes.Layout{}, err
	}
	return imagetypes.Layout{}, notBuilt("layer")
}

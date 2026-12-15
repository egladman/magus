package buzz

import (
	"context"

	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
)


// ExecBytecode deserializes a Chunk from data and executes it in this session.
func (s *Session) ExecBytecode(ctx context.Context, data []byte) error {
	c, err := vmpackage.UnmarshalChunk(data)
	if err != nil {
		return err
	}
	return s.ExecChunk(ctx, c)
}

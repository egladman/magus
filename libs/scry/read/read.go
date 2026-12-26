package read

import (
	"context"
	"fmt"

	"github.com/egladman/magus/libs/scry/reason"
	"github.com/egladman/magus/libs/scry/record"
)

type Option func(*options)

type options struct {
	root string
}

// WithRoot reads the machine under dir instead of this machine's kernel.
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// Open returns the reader for this platform. A root from WithRoot is refused:
// the reader over a root is not built.
func Open(opts ...Option) (Source, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.root != "" {
		return nil, fmt.Errorf("scry: the reader over a root (%s) is not built", o.root)
	}
	return open()
}

func command(p *record.Process, argv []string, err error) {
	if err != nil {
		p.Unread = append(p.Unread, record.Unread{Field: "command", Reason: err.Error()})
		return
	}
	p.Args, p.ArgsMasked = reason.Mask(argv)
}

// Filter selects rows before collecting memory and arguments. A nil filter selects all.
type Filter func(record.ID) bool

type Source interface {
	Machine(context.Context) (record.Machine, error)
	Processes(context.Context, Filter) (record.Listing, error)
	Process(context.Context, record.ID) (record.Process, error)
	Rights(context.Context) record.Rights
}

type reader struct {
	machine func() record.Machine
	table   func(context.Context) (record.Listing, error)
	sample  func(*record.Process) error
}

func (r reader) Machine(ctx context.Context) (record.Machine, error) {
	if err := ctx.Err(); err != nil {
		return record.Machine{}, err
	}
	return r.machine(), nil
}

func (r reader) Processes(ctx context.Context, selectID Filter) (record.Listing, error) {
	if err := ctx.Err(); err != nil {
		return record.Listing{}, err
	}
	list, err := r.table(ctx)
	if err != nil {
		return record.Listing{}, err
	}
	rows := list.Rows[:0]
	for _, p := range list.Rows {
		if err := ctx.Err(); err != nil {
			return record.Listing{}, err
		}
		if selectID != nil && !selectID(p.ID) {
			continue
		}
		if err := r.sample(&p); err != nil {
			list.Unread = append(list.Unread, record.Unread{Field: fmt.Sprintf("process %d", p.ID.PID), Reason: err.Error()})
			continue
		}
		rows = append(rows, p)
	}
	list.Rows = rows
	return list, nil
}

func (r reader) Process(ctx context.Context, id record.ID) (record.Process, error) {
	list, err := r.Processes(ctx, func(candidate record.ID) bool {
		return candidate.PID == id.PID && candidate.Started.Equal(id.Started)
	})
	if err != nil {
		return record.Process{}, err
	}
	if len(list.Rows) == 0 {
		return record.Process{}, fmt.Errorf("process %d started %v absent or unreadable: %v", id.PID, id.Started, list.Unread)
	}
	return list.Rows[0], nil
}

func (r reader) Rights(ctx context.Context) record.Rights {
	rights := record.Rights{Version: record.RightsVersion}
	m, err := r.Machine(ctx)
	rights.Machine = err == nil && len(m.Memory) != 0
	rights.Unread = append(rights.Unread, m.Unread...)
	if err != nil {
		rights.Unread = append(rights.Unread, record.Unread{Field: "machine", Reason: err.Error()})
	}
	list, err := r.Processes(ctx, func(record.ID) bool { return false })
	rights.Processes = err == nil
	rights.Unread = append(rights.Unread, list.Unread...)
	if err != nil {
		rights.Unread = append(rights.Unread, record.Unread{Field: "processes", Reason: err.Error()})
	}
	return rights
}

func measure(memory *[]record.Memory, unread *[]record.Unread, name record.Measure, source string, bytes uint64, err error) {
	if err != nil {
		*unread = append(*unread, record.Unread{Field: string(name), Reason: source + ": " + err.Error()})
		return
	}
	*memory = append(*memory, record.Memory{Measure: name, Source: source, Bytes: bytes})
}

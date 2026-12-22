package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/scry/engine"
	"github.com/egladman/magus/libs/scry/read"
	"github.com/egladman/magus/libs/scry/record"
)

const limit = 8

func (a *answer) lookup(ctx context.Context, args []string, all bool, open func() (read.Source, error), getenv func(string) string) error {
	if a.Kind == "scry" {
		a.Kind = "machine"
		if len(args) != 0 {
			a.Kind = "show"
		}
	}
	var pid int
	switch a.Kind {
	case "explain":
		return a.explain(args)
	case "show":
		if len(args) != 1 {
			return exit.Usagef("supply one process ID")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n <= 0 {
			return exit.Usagef("expected a positive process ID")
		}
		pid = n
	default:
		if len(args) != 0 {
			return exit.Usagef("unexpected operands")
		}
	}
	r, err := open()
	if err != nil {
		return err
	}
	switch a.Kind {
	case "machine":
		m, err := r.Machine(ctx)
		a.Data = m
		a.Unread = append(a.Unread, m.Unread...)
		a.Next = next("scry ps")
		return err
	case "doctor":
		rights := r.Rights(ctx)
		a.Data = rights
		a.Unread = append(a.Unread, rights.Unread...)
		a.Unread = append(a.Unread, record.Unread{Field: "engine", Reason: engineReason(getenv("DOCKER_HOST"))})
		a.Next = next("scry explain defaults")
		return nil
	case "show", "ps":
		return a.processes(ctx, r, pid, all)
	default:
		return errors.New("unknown command")
	}
}

// engineReason says which socket DOCKER_HOST selects, or why it selects none.
// Every answer is unread here: no build reads containers yet.
func engineReason(host string) string {
	src, err := engine.Select(host)
	if err != nil {
		return err.Error()
	}
	_, err = engine.Open(src)
	if err != nil {
		return err.Error()
	}
	return "selected socket " + src.Socket + ", from " + src.From
}

func (a *answer) processes(ctx context.Context, r read.Source, pid int, all bool) error {
	var filter read.Filter
	if pid != 0 {
		filter = func(id record.ID) bool { return id.PID == pid }
	}
	list, err := r.Processes(ctx, filter)
	a.Unread = append(a.Unread, list.Unread...)
	if err != nil {
		return err
	}
	if pid != 0 {
		if len(list.Rows) != 1 {
			return fmt.Errorf("process %d absent or unreadable", pid)
		}
		p := list.Rows[0]
		a.Data = p
		a.Unread = append(a.Unread, p.Unread...)
		a.Next = next("scry explain footprint")
		return nil
	}
	slices.SortStableFunc(list.Rows, func(x, y record.Process) int {
		return cmp.Compare(footprint(y), footprint(x))
	})
	if len(list.Rows) != 0 {
		a.Next = next(fmt.Sprintf("scry show %d", list.Rows[0].ID.PID))
	}
	if !all && len(list.Rows) > limit {
		a.Next = next("scry ps --all")
		a.Elided = &record.Elided{Shown: limit, Total: len(list.Rows), Next: "scry ps --all"}
		list.Rows = list.Rows[:limit]
	}
	for _, p := range list.Rows {
		for _, u := range p.Unread {
			u.Field = fmt.Sprintf("%d %s", p.ID.PID, u.Field)
			a.Unread = append(a.Unread, u)
		}
	}
	a.Data = list
	return nil
}

func footprint(p record.Process) uint64 {
	for _, m := range p.Memory {
		if m.Measure == record.MeasureFootprint || m.Measure == record.MeasureFootprintEstimate {
			return m.Bytes
		}
	}
	return 0
}

func (a *answer) explain(args []string) error {
	if len(args) != 1 {
		return exit.Usagef("supply one term")
	}
	a.Next = next("scry ps")
	switch args[0] {
	case "footprint":
		a.Data = "Memory charged to a process. macOS reports physical footprint. Linux adds proportional anonymous, shared and swapped memory. A ~ marks an estimate from process status."
		a.Next = next("scry explain resident")
	case "resident":
		a.Data = "Memory currently in RAM. Shared pages can count toward several processes. Swapped pages do not count."
	case "defaults":
		a.Data = fmt.Sprintf("Text output. Show up to %d visible processes by descending footprint. Mask likely credentials in arguments. Other sensitive text may remain.", limit)
	default:
		return exit.Usagef("choose footprint, resident or defaults")
	}
	return nil
}

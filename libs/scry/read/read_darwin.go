package read

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"time"

	"golang.org/x/sys/unix"

	"github.com/egladman/magus/libs/scry/record"
)

func open() (Reader, error) {
	return reader{machine: machine, table: table, sample: sample}, nil
}

func machine() record.Machine {
	m := record.Machine{Version: record.MachineVersion, OS: "darwin"}
	total, err := unix.SysctlUint64("hw.memsize")
	measure(&m.Memory, &m.Unread, record.MeasureTotal, "hw.memsize", total, err)
	available, err := availableBytes()
	measure(&m.Memory, &m.Unread, record.MeasureAvailable, "host_statistics64", available, err)
	return m
}

func identity(k *unix.KinfoProc) record.ID {
	start := k.Proc.P_starttime
	return record.ID{PID: int(k.Proc.P_pid), Started: time.Unix(start.Sec, int64(start.Usec)*1000).UTC()}
}

func table(ctx context.Context) (record.Listing, error) {
	list := record.Listing{Version: record.ListingVersion}
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return list, err
	}
	for i := range all {
		if err := ctx.Err(); err != nil {
			return list, err
		}
		k := &all[i]
		list.Rows = append(list.Rows, record.Process{
			Version: record.ProcessVersion,
			ID:      identity(k),
			PPID:    int(k.Eproc.Ppid),
			Name:    unix.ByteSliceToString(k.Proc.P_comm[:]),
		})
	}
	return list, nil
}

// rusage_info_v0 starts with a UUID and six counters before resident size.
// proc_taskinfo has twelve 64-bit words of storage, resident in word two.
type usage struct {
	_         [8]uint64
	resident  uint64
	footprint uint64
	_         [2]uint64
}

type task [12]uint64

// KERN_PROCARGS2 returns argc, the executable path, NUL padding, argv
// and then the environment. Never turn the trailing environment into strings.
func arguments(pid int) ([]string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	if len(data) < 4 {
		return nil, fmt.Errorf("missing argument count")
	}
	count := int(binary.NativeEndian.Uint32(data))
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || count > len(rest) {
		return nil, fmt.Errorf("invalid argument block")
	}
	rest = bytes.TrimLeft(rest, "\x00")
	var argv []string
	for range count {
		var word []byte
		word, rest, ok = bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, fmt.Errorf("truncated argument list")
		}
		argv = append(argv, string(word))
	}
	return argv, nil
}

func sample(p *record.Process) error {
	argv, readErr := arguments(p.ID.PID)
	command(p, argv, readErr)
	var u usage
	err := readUsage(p.ID, &u)
	measure(&p.Memory, &p.Unread, record.MeasureFootprint, "proc_pid_rusage", u.footprint, err)
	if err == nil {
		measure(&p.Memory, &p.Unread, record.MeasureResident, "proc_pid_rusage", u.resident, nil)
	} else {
		var t task
		err = readTask(p.ID, &t)
		measure(&p.Memory, &p.Unread, record.MeasureResident, "proc_pidinfo", t[1], err)
	}
	current, err := unix.SysctlKinfoProc("kern.proc.pid", p.ID.PID)
	if err != nil {
		return err
	}
	if current == nil || identity(current) != p.ID {
		return fmt.Errorf("process changed during memory read")
	}
	return nil
}

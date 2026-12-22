package read

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/scry/record"
)

func open() (Reader, error) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(data)) {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return nil, err
			}
			boot := linuxBoot(time.Unix(seconds, 0).UTC())
			return reader{machine: machine, table: boot.table, sample: boot.sample}, nil
		}
	}
	return nil, fmt.Errorf("missing btime in /proc/stat")
}

type linuxBoot time.Time

func (boot linuxBoot) table(ctx context.Context) (record.Listing, error) {
	list := record.Listing{Version: record.ListingVersion}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return list, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return list, err
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		path := filepath.Join("/proc", entry.Name(), "stat")
		p, err := boot.stat(path)
		if err != nil {
			list.Unread = append(list.Unread, record.Unread{Field: path, Reason: err.Error()})
			continue
		}
		list.Rows = append(list.Rows, p)
	}
	return list, nil
}

func (boot linuxBoot) stat(path string) (record.Process, error) {
	var p record.Process
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	// comm can itself contain closing parentheses, spaces and newlines.
	prefix, rest, ok := strings.Cut(string(data), " (")
	end := strings.LastIndex(rest, ")")
	if !ok || end < 0 {
		return p, fmt.Errorf("malformed comm in %s", path)
	}
	fields := strings.Fields(rest[end+1:])
	if len(fields) < 20 {
		return p, fmt.Errorf("short stat in %s", path)
	}
	p.ID.PID, err = strconv.Atoi(prefix)
	if err != nil {
		return p, err
	}
	p.PPID, err = strconv.Atoi(fields[1])
	if err != nil {
		return p, err
	}
	// Field 22 counts hundredths of a second since boot.
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return p, err
	}
	p.ID.Started = time.Time(boot).Add(time.Duration(ticks) * (time.Second / 100))
	p.Version = record.ProcessVersion
	p.Name = rest[:end]
	return p, nil
}

func (boot linuxBoot) sample(p *record.Process) error {
	dir := fmt.Sprintf("/proc/%d/", p.ID.PID)
	data, readErr := os.ReadFile(dir + "cmdline")
	command(p, strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), readErr)
	status := counters(dir + "status")
	rollup := counters(dir + "smaps_rollup")
	size, err := rollup("Pss_Anon", "Pss_Shmem", "SwapPss")
	measure(&p.Memory, &p.Unread, record.MeasureFootprint, "smaps_rollup", size, err)
	if err != nil {
		size, err = status("RssAnon", "RssShmem", "VmSwap")
		measure(&p.Memory, &p.Unread, record.MeasureFootprintEstimate, "status", size, err)
	}
	size, err = status("VmRSS")
	measure(&p.Memory, &p.Unread, record.MeasureResident, "status", size, err)
	after, err := boot.stat(dir + "stat")
	if err != nil {
		return err
	}
	if after.ID != p.ID {
		return fmt.Errorf("PID reused during memory read")
	}
	return nil
}

// counters adds KiB fields only when all of them were measured.
func counters(path string) func(...string) (uint64, error) {
	data, err := os.ReadFile(path)
	values := make(map[string]uint64)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[2] == "kB" {
			if n, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				values[strings.TrimSuffix(fields[0], ":")] = n * 1024
			}
		}
	}
	return func(keys ...string) (uint64, error) {
		if err != nil {
			return 0, err
		}
		var sum uint64
		for _, key := range keys {
			v, ok := values[key]
			if !ok {
				return 0, fmt.Errorf("missing or malformed %s in %s", key, path)
			}
			sum += v
		}
		return sum, nil
	}
}

func machine() record.Machine {
	m := record.Machine{Version: record.MachineVersion, OS: "linux"}
	mem := counters("/proc/meminfo")
	total, err := mem("MemTotal")
	measure(&m.Memory, &m.Unread, record.MeasureTotal, "/proc/meminfo", total, err)
	available, err := mem("MemAvailable")
	measure(&m.Memory, &m.Unread, record.MeasureAvailable, "/proc/meminfo", available, err)
	dir, err := cgroup()
	if err != nil {
		m.Unread = append(m.Unread, record.Unread{Field: "cgroup", Reason: err.Error()})
		return m
	}
	for _, key := range []record.Measure{record.MeasureGroupCurrent, record.MeasureGroupMax} {
		path := filepath.Join(dir, string(key))
		data, err := os.ReadFile(path)
		var n uint64
		if err == nil {
			value := strings.TrimSpace(string(data))
			if value == "max" {
				err = fmt.Errorf("unlimited")
			} else {
				n, err = strconv.ParseUint(value, 10, 64)
			}
		}
		measure(&m.Memory, &m.Unread, key, path, n, err)
	}
	return m
}

func cgroup() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if path, ok := strings.CutPrefix(line, "0::/"); ok {
			return filepath.Join("/sys/fs/cgroup", filepath.Clean("/"+strings.TrimSuffix(path, "\n"))), nil
		}
	}
	return "", fmt.Errorf("no unified hierarchy in /proc/self/cgroup")
}

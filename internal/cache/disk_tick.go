package cache

import (
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/types"
)

// diskTickSnippet is the tick every Go trigger starts. The rate limit is the
// store's, so a kick that loses a race does nothing.
const diskTickSnippet = `import "magus/io" as disk; fun main() > void !> any { final tick = disk\tick(); if (tick.error -> e) { throw e.message; } }`

// ReclaimNowSnippet runs a tick in the foreground and prints its result.
const ReclaimNowSnippet = types.ReclaimDiskSnippet

// DiskFullFloorBytes is disk.critical_free_mb's default. config imports this
// package, so the print seat cannot read it; doctor's test holds them equal.
const DiskFullFloorBytes int64 = 10240 << 20

// diskFullFloor is a var so a test can stand in for a really low disk.
var diskFullFloor = DiskFullFloorBytes

// diskTickFloor is the minimum sampling interval.
const diskTickFloor = time.Minute

// failureLogTail is how much of a failed run's log the ENOSPC check reads.
const failureLogTail = 64 << 10

const noSpaceText = "no space left on device"

// DiskHistory reads the tick's samples and names any retired store beside
// them. Only the current store contributes to the trend.
func DiskHistory() ([]types.DiskSample, string, error) {
	path, err := disk.StorePath()
	if err != nil {
		return nil, "", fmt.Errorf("no state directory to read disk samples from: %w", err)
	}
	samples, err := disk.Read(path)
	if err != nil {
		return nil, "", err
	}

	// An inaccessible retired store has no bearing on the trend.
	retired := filepath.Join(filepath.Dir(path), "samples.jsonl")
	if _, err := os.Stat(retired); err == nil {
		return samples, retired, nil
	}
	return samples, "", nil
}

// KickDiskTick starts the disk tick detached when the store is stale, at the
// cost of one stat. A binary not named magus is a test's, and starts nothing.
func KickDiskTick(exe, dir string, every time.Duration) {
	if every <= 0 || filepath.Base(exe) != "magus" {
		return
	}
	path, err := disk.StorePath()
	if err != nil {
		return
	}
	info, err := os.Stat(path)
	if err == nil && time.Since(info.ModTime()) < max(every, diskTickFloor) {
		return
	}
	cmd := osexec.Command(exe, "buzz", "-C", dir, "-e", diskTickSnippet)
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

// DiskBelow reports what the filesystem holding dir has free, and whether that
// is under floorBytes. A floor of zero is off and reads nothing. A disk it
// cannot read is an error, never a verdict.
func DiskBelow(dir string, floorBytes int64) (free int64, below bool, err error) {
	if floorBytes <= 0 {
		return 0, false, nil
	}
	_, free, err = StatDisk(dir)
	if err != nil {
		return 0, false, err
	}
	return free, free < floorBytes, nil
}

// DiskFull reports whether output says the disk is full and the filesystem
// holding dir has less than floorBytes free. Output without the text, or a
// floor of zero, is not full; a disk it cannot read is an error.
func DiskFull(output, dir string, floorBytes int64) (free int64, full bool, err error) {
	if !strings.Contains(strings.ToLower(output), noSpaceText) {
		return 0, false, nil
	}
	return DiskBelow(dir, floorBytes)
}

// DiskFullCause is the line naming the fix when output says the disk is full
// and the filesystem holding dir agrees, "" otherwise. Text alone cannot tell
// a fixture printing the string from a real failure.
func DiskFullCause(output, dir string, floorBytes int64) string {
	free, full, err := DiskFull(output, dir, floorBytes)
	if err != nil {
		return fmt.Sprintf("the output says the disk is full, but this could not check: %v", err)
	}
	if !full {
		return ""
	}
	return fmt.Sprintf("[%s] the disk is full: %d MiB free where this ran. Run `%s`, which trims caches and says what it did and what it leaves for you",
		types.DiskFull, free>>20, types.ReclaimDiskCommand)
}

// fileTail is the last n bytes of the file at path, "" when it cannot be read.
func fileTail(path string, n int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > n {
		if _, err := f.Seek(-n, io.SeekEnd); err != nil {
			return ""
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return string(data)
}

package lock

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"

	"github.com/egladman/magus/internal/cache"
)

const (
	// maxWaitLines keeps a run with hundreds of parked steps readable in a CI log.
	maxWaitLines = 40
	// maxInlineStacks bounds the grouped stacks printed in the diagnostic. The file
	// holds the rest.
	maxInlineStacks = 16 << 10
)

// stallEvidence is what a stalled run can show about itself: which steps wait on which,
// and where every goroutine is.
type stallEvidence struct {
	waiting    []string
	goroutines int
	grouped    string
	file       string
	fileNote   string
}

// stackFilePath is where a stalled process writes its full goroutine dump. It sits in
// the cache's logs directory, which CI already uploads when a job fails.
func stackFilePath(logsDir string) string {
	return filepath.Join(logsDir, fmt.Sprintf("stall-goroutines-%d.txt", os.Getpid()))
}

// gatherStallEvidence captures the waits and the goroutine stacks now. c may be nil, in
// which case there is no directory to write the full dump into and the report says so.
func gatherStallEvidence(c *cache.Cache) stallEvidence {
	ev := stallEvidence{waiting: c.WaitingSteps()}
	profile := pprof.Lookup("goroutine")
	ev.goroutines = profile.Count()

	var grouped bytes.Buffer
	if err := profile.WriteTo(&grouped, 1); err != nil {
		ev.fileNote = fmt.Sprintf("goroutine stacks unavailable: %v", err)
		return ev
	}
	ev.grouped = grouped.String()

	if c == nil {
		ev.fileNote = "full goroutine dump not written: no cache directory"
		return ev
	}
	var full bytes.Buffer
	if err := profile.WriteTo(&full, 2); err != nil {
		ev.fileNote = fmt.Sprintf("full goroutine dump unavailable: %v", err)
		return ev
	}
	logs := filepath.Join(c.Dir(), "logs")
	path := stackFilePath(logs)
	if err := os.MkdirAll(logs, 0o755); err != nil {
		ev.fileNote = fmt.Sprintf("full goroutine dump not written: %v", err)
		return ev
	}
	if err := os.WriteFile(path, full.Bytes(), 0o644); err != nil {
		ev.fileNote = fmt.Sprintf("full goroutine dump not written: %v", err)
		return ev
	}
	ev.file = path
	return ev
}

// render appends to the stall message: the waiting steps, then the stacks.
func (ev stallEvidence) render() string {
	var b strings.Builder
	if len(ev.waiting) == 0 {
		b.WriteString("\n  waiting on an upstream: none")
	} else {
		fmt.Fprintf(&b, "\n  waiting on an upstream (%d):", len(ev.waiting))
		for i, line := range ev.waiting {
			if i == maxWaitLines {
				fmt.Fprintf(&b, "\n    ... and %d more", len(ev.waiting)-maxWaitLines)
				break
			}
			b.WriteString("\n    " + line)
		}
	}
	fmt.Fprintf(&b, "\n  goroutines: %d", ev.goroutines)
	if ev.file != "" {
		b.WriteString("\n  every goroutine's stack: " + ev.file)
	} else if ev.fileNote != "" {
		b.WriteString("\n  " + ev.fileNote)
	}
	if ev.grouped != "" {
		grouped := ev.grouped
		cut := ""
		if len(grouped) > maxInlineStacks {
			grouped = grouped[:maxInlineStacks]
			cut = "\n    ... cut at " + fmt.Sprint(maxInlineStacks) + " bytes"
			if ev.file != "" {
				cut += "; the file above has the rest"
			}
		}
		b.WriteString("\n  goroutine stacks, identical ones grouped:\n    ")
		b.WriteString(strings.ReplaceAll(strings.TrimRight(grouped, "\n"), "\n", "\n    "))
		b.WriteString(cut)
	}
	return b.String()
}

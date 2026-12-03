package guard

import (
	"fmt"
	"strings"
	"time"

	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// holderWait is the bounded run a stopping lease holder waits on.
type holderWait struct {
	Command  string
	Deadline time.Time
}

// stopWait is the `magus job exec --timeout` run raw's agent left running with the
// nearest deadline, false when none runs. Its completion notice resumes the holder,
// so the stop is a wait, subagent or not.
func stopWait(raw, cacheDir string, now time.Time) (holderWait, bool) {
	env, ok := decodeStop(raw)
	if !ok {
		return holderWait{}, false
	}
	transcript := env.TranscriptPath
	if env.AgentID != "" {
		transcript = env.AgentTranscriptPath
	}
	if transcript == "" {
		return holderWait{}, false
	}
	tasks, err := liveBackgroundTasks(transcript, cacheDir, now)
	if err != nil {
		return holderWait{}, false
	}
	return nearestWait(tasks)
}

// nearestWait is the live `magus job exec --timeout` run among tasks with the nearest
// deadline, false when none runs.
func nearestWait(tasks []backgroundTask) (holderWait, bool) {
	var wait holderWait
	found := false
	for _, t := range tasks {
		d, ok := jobExecTimeout(t.Command)
		if !ok {
			continue
		}
		if deadline := t.Started.Add(d); !found || deadline.Before(wait.Deadline) {
			wait, found = holderWait{Command: t.Command, Deadline: deadline}, true
		}
	}
	return wait, found
}

// jobExecTimeout is the --timeout of a line [endsOnItsOwn] reads as bounded by job exec.
func jobExecTimeout(command string) (time.Duration, bool) {
	if !endsOnItsOwn(command) {
		return 0, false
	}
	words := strings.Fields(command)
	for i, w := range words {
		if w == "--" {
			break
		}
		value, joined := strings.CutPrefix(w, "--timeout=")
		if !joined {
			if w != "--timeout" || i+1 >= len(words) {
				continue
			}
			value = words[i+1]
		}
		d, err := time.ParseDuration(value)
		return d, err == nil && d > 0
	}
	return 0, false
}

// HolderState says what the session holding a live row is doing: filed, waiting on its
// own bounded run, stopped with nothing filed, or working. It is derived from the row
// and the holder's transcript, never stored. "" for a row that is not live.
func HolderState(workspace string, row jobtypes.Job, now time.Time) string {
	switch {
	case !row.State.Live():
		return ""
	case row.State == jobtypes.StateExited:
		return "filed"
	}
	if s, ok := newestStamp(row, workspace); ok && s.Transcript != "" {
		if tasks, err := liveBackgroundTasks(s.Transcript, "", now); err == nil {
			if wait, waiting := nearestWait(tasks); waiting {
				return "waiting on " + wait.String()
			}
		}
	}
	if row.HolderStopped != 0 {
		return "stopped at " + time.Unix(row.HolderStopped, 0).UTC().Format(time.RFC3339) + " with nothing filed"
	}
	return "working"
}

func (w holderWait) String() string {
	return fmt.Sprintf("`%s` until %s", w.Command, w.Deadline.UTC().Format(time.RFC3339))
}

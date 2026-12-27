package jobs

import (
	"path/filepath"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/state"
	"github.com/egladman/magus/vcs"
)

// placedMainFile holds each row head a placement read found on a base, beside
// jobs.jsonl. A retention pass reads it: the pass runs under the store's lock
// and reads no version control, yet must not retire work no base holds.
const placedMainFile = "placed-main.jsonl"

// placedMain is one line of placedMainFile. A base never loses content, so an
// answer never goes stale.
type placedMain struct {
	ID   string `json:"id"`
	Head string `json:"head"`
}

// placedMainPath is "" when no state dir answers, which only keeps rows longer.
func placedMainPath(root string) string {
	base, err := xdg.StateDir()
	if err != nil {
		return ""
	}
	id, legacy := vcs.StateKeys(root)
	dir, err := state.Dir(base, "jobs", id, legacy)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, placedMainFile)
}

// readPlacedMain is the row heads a base holds, as read so far. A line that
// does not parse is skipped, which only keeps a row longer.
func readPlacedMain(root string) map[placedMain]bool {
	out := map[placedMain]bool{}
	path := placedMainPath(root)
	if path == "" {
		return out
	}
	read, err := lines.Read(path)
	if err != nil {
		return out
	}
	for _, line := range read.Lines {
		var m placedMain
		if json.Unmarshal(line.Text, &m) == nil && m.ID != "" && m.Head != "" {
			out[m] = true
		}
	}
	return out
}

// recordPlacedMain appends the heads in placed a base holds that the file
// lacks, and returns the write's error.
func recordPlacedMain(root string, placed []workPlace) error {
	path := placedMainPath(root)
	if path == "" {
		return nil
	}
	known := readPlacedMain(root)
	var fresh [][]byte
	for _, p := range placed {
		m := placedMain{ID: p.Job, Head: p.Head}
		if p.Place != placeMain || known[m] {
			continue
		}
		known[m] = true
		if line, err := json.Marshal(m); err == nil {
			fresh = append(fresh, line)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	return lines.Append(path, fresh, 0o644)
}

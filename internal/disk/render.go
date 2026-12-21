package disk

import (
	"fmt"
	"strings"
	"time"

	"github.com/egladman/magus/libs/text/plural"
)

// Size formats KiB, truncating GiB to one decimal place.
func Size(kib int64) string {
	switch {
	case kib < 0:
		return "-"
	case kib < 1024:
		return fmt.Sprintf("%d KiB", kib)
	case kib < 1<<20:
		return fmt.Sprintf("%d MiB", kib/1024)
	default:
		return fmt.Sprintf("%d.%d GiB", kib>>20, kib%(1<<20)*10>>20)
	}
}

func age(idle time.Duration) string {
	switch {
	case idle < 2*time.Hour:
		return fmt.Sprintf("%dm", idle/time.Minute)
	case idle < 48*time.Hour:
		return fmt.Sprintf("%dh", idle/time.Hour)
	default:
		return fmt.Sprintf("%dd", idle/(24*time.Hour))
	}
}

// Totals counts each worktree once, even if more than one reason protects it.
type Totals struct {
	Worktrees          int            `json:"worktrees"`
	RemovableWorktrees int            `json:"removable_worktrees"`
	RemovableKiB       int64          `json:"removable_kib"`
	Branches           int            `json:"branches"`
	Kept               int            `json:"kept"`
	KeptBy             map[string]int `json:"kept_by"`
}

// Summarize counts planned candidates independently of removal results.
func Summarize(items []Item) Totals {
	t := Totals{KeptBy: make(map[string]int)}
	for _, it := range items {
		if it.Kind == "branch" {
			t.Branches++
			continue
		}
		t.Worktrees++
		switch it.Class {
		case "removable":
			t.RemovableWorktrees++
			t.RemovableKiB += max(0, it.KiB)
		case "keep":
			t.Kept++
			for _, key := range it.Keys {
				t.KeptBy[key]++
			}
		}
	}
	return t
}

// KeptLine names the protections the person can address.
func KeptLine(items []Item) string {
	t := Summarize(items)
	if t.Kept == 0 {
		return ""
	}
	var parts []string
	for _, reason := range [][2]string{{"dirty", "uncommitted"}, {"unique", "unpushed"}, {"locked", "locked"}} {
		if n := t.KeptBy[reason[0]]; n != 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, reason[1]))
		}
	}
	line := plural.Count(t.Kept, "worktree", "worktrees")
	if len(parts) != 0 {
		line += fmt.Sprintf(" (%s)", strings.Join(parts, ", "))
	}
	return line
}

// Headline reports only successful removals as freed space.
func Headline(items []Item, applied bool, trimmed string) string {
	t := Summarize(items)
	if trimmed != "" {
		trimmed = "; " + trimmed
	}
	branches := plural.Count(t.Branches, "agent branch", "agent branches")
	if !applied {
		return fmt.Sprintf("dry run: nothing removed; --apply removes %s (%s) and %s%s",
			plural.Count(t.RemovableWorktrees, "worktree", "worktrees"), Size(t.RemovableKiB), branches, trimmed)
	}
	var removed, deleted int
	var kib int64
	for _, it := range items {
		switch it.Result {
		case "removed":
			removed++
			kib += max(0, it.KiB)
		case "deleted":
			deleted++
		}
	}
	return fmt.Sprintf("removed %d of %s (%s) and deleted %d of %s%s", removed,
		plural.Count(t.RemovableWorktrees, "removable worktree", "removable worktrees"), Size(kib), deleted, branches, trimmed)
}

// Render formats the plan, preserving the per-row reasons and outcomes.
func Render(items []Item) []string {
	width := 4
	for _, it := range items {
		if len(it.Name) <= 60 {
			width = max(width, len(it.Name))
		}
	}
	row := func(class, size, name, reason string) string {
		return fmt.Sprintf("%-9s  %-9s  %-*s  %s", class, size, width, name, reason)
	}
	lines := []string{row("CLASS", "SIZE", "ITEM", "REASON")}
	for _, it := range items {
		reason := strings.Join(it.Reasons, "; ")
		if it.Result != "" {
			reason += fmt.Sprintf("  [%s]", it.Result)
		}
		lines = append(lines, row(it.Class, Size(it.KiB), it.Name, reason))
		for _, c := range it.Caches {
			lines = append(lines, fmt.Sprintf("%-9s  %-9s    %s (%s)", "", Size(c.KiB), c.Path, c.Kind))
		}
	}
	t := Summarize(items)
	var by []string
	for _, key := range []string{"dirty", "unique", "lease", "process", "locked", "recent", "own", "foreign", "main", "gone", "quoting"} {
		if n := t.KeptBy[key]; n != 0 {
			by = append(by, fmt.Sprintf("%s %d", key, n))
		}
	}
	return append(lines, "",
		fmt.Sprintf("removable: %s (%s), %s", plural.Count(t.RemovableWorktrees, "worktree", "worktrees"),
			Size(t.RemovableKiB), plural.Count(t.Branches, "agent branch", "agent branches")),
		fmt.Sprintf("kept: %d of %d worktrees, by reason (one worktree can have several): %s",
			t.Kept, t.Worktrees, strings.Join(by, ", ")))
}

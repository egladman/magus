package jobs

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// PathKeyed is the workspace's jobs.path_keyed_files: the files whose rows are keyed by file
// path. An empty list means no file is path-keyed, and a job may re-key nothing.
type PathKeyed []config.PathKeyedFile

// Match returns the entry whose glob matches the workspace-relative path rel.
func (k PathKeyed) Match(rel string) (config.PathKeyedFile, bool) {
	rel = filepath.ToSlash(rel)
	for _, entry := range k {
		if ok, err := doublestar.Match(entry.Glob, rel); err == nil && ok {
			return entry, true
		}
	}
	return config.PathKeyedFile{}, false
}

// rowPrefix is what a row key of file is relative to, as a path prefix.
func rowPrefix(entry config.PathKeyedFile, file string) string {
	if entry.Keys == config.PathKeysWorkspace {
		return ""
	}
	if dir := path.Dir(filepath.ToSlash(file)); dir != "." {
		return dir + "/"
	}
	return ""
}

// fate is what a job's own diff did to one file: left it, deleted it (Gone), or moved it (To).
type fate struct {
	Gone bool
	To   string
}

// fateOf answers for a workspace-relative path.
type fateOf func(path string) fate

// Rekeying is the verdict on a change to a path-keyed file. May names the rows the job's
// diff lets it touch, so a refusal can say where the line is.
type Rekeying struct {
	Allowed bool
	Refusal string
	May     []string
}

// rekeyLine is one line of a path-keyed file. section is the top-level key it sits under, so
// a row moved to another section reads as a change.
type rekeyLine struct {
	section string
	raw     string
	key     string
	shape   string
	isRow   bool
}

var listPath = regexp.MustCompile(`\bpath:\s*([^,}\s]+)`)

// rowShape splits a row line into its file key and the line with the key blanked.
// The Buzz copy, rekeyText in hack/dev/prune-comment-baseline.buzz, exists because the prune script runs outside Go.
func rowShape(line string) (key, shape string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(trimmed)]
	if indent == "" || trimmed == "" || trimmed[0] == '#' {
		return "", "", false
	}
	if strings.HasPrefix(trimmed, "- {") {
		loc := listPath.FindStringSubmatchIndex(line)
		if loc == nil {
			return "", "", false
		}
		return strings.Trim(line[loc[2]:loc[3]], `"'`), fmt.Sprintf("%s\x00%s", line[:loc[2]], line[loc[3]:]), true
	}
	i := strings.Index(trimmed, ": ")
	if i <= 0 || strings.ContainsAny(trimmed[:i], " {[\"'") || trimmed[0] == '-' {
		return "", "", false
	}
	if rest := trimmed[i+2:]; !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, "[") {
		return "", "", false
	}
	return trimmed[:i], fmt.Sprintf("%s\x00%s", indent, trimmed[i:]), true
}

func rekeyLines(text, prefix string) []rekeyLine {
	out := make([]rekeyLine, 0, strings.Count(text, "\n")+1)
	section := ""
	for _, raw := range strings.Split(text, "\n") {
		if raw != "" && raw[0] != ' ' && raw[0] != '#' && raw[0] != '-' {
			section = raw
		}
		l := rekeyLine{section: section, raw: raw}
		if key, shape, ok := rowShape(raw); ok {
			l.key, l.shape, l.isRow = prefix+key, shape, true
		}
		out = append(out, l)
	}
	return out
}

// minus is a without one occurrence of each line of b.
func minus(a, b []rekeyLine) []rekeyLine {
	seen := map[[2]string]int{}
	for _, l := range b {
		seen[[2]string{l.section, l.raw}]++
	}
	var out []rekeyLine
	for _, l := range a {
		k := [2]string{l.section, l.raw}
		if seen[k] > 0 {
			seen[k]--
			continue
		}
		out = append(out, l)
	}
	return out
}

// judgeRekey grades a change of one path-keyed file. Every changed line must drop the row
// of a deleted file, or re-key the row of a moved file. prefix is what row keys are relative to.
func judgeRekey(prefix, before, after string, fates fateOf) Rekeying {
	was, now := rekeyLines(before, prefix), rekeyLines(after, prefix)
	verdict := Rekeying{}
	for _, l := range was {
		if !l.isRow {
			continue
		}
		if f := fates(l.key); f.Gone {
			verdict.May = append(verdict.May, rekeyRow(l.key, f))
		}
	}
	removed, added := minus(was, now), minus(now, was)
	refuse := func(format string, args ...any) Rekeying {
		verdict.Refusal = fmt.Sprintf("%s; a job may re-key the row of a file it moved and drop the row of a file it deleted, %s", fmt.Sprintf(format, args...), mayLine(verdict.May))
		return verdict
	}
	for _, l := range removed {
		f := fates(l.key)
		switch {
		case !l.isRow:
			return refuse("it changes the line %q, which is no row for a file", strings.TrimSpace(l.raw))
		case !f.Gone:
			return refuse("it changes the row for %s, a file this job did not move or delete", l.key)
		case f.To == "":
			continue
		case !strings.HasPrefix(f.To, prefix):
			return refuse("it changes the row for %s, which moved out of this file's keys to %s", l.key, f.To)
		}
		i := slices.IndexFunc(added, func(a rekeyLine) bool {
			return a.isRow && a.section == l.section && a.shape == l.shape && a.key == f.To
		})
		if i < 0 {
			return refuse("it changes the row for %s to something other than the same row keyed %s", l.key, f.To)
		}
		added = slices.Delete(added, i, i+1)
	}
	if len(added) > 0 {
		return refuse("it adds the line %q, which is no moved file's row", strings.TrimSpace(added[0].raw))
	}
	verdict.Allowed = true
	return verdict
}

func rekeyRow(key string, f fate) string {
	if f.To == "" {
		return key + " (deleted)"
	}
	return fmt.Sprintf("%s -> %s", key, f.To)
}

func mayLine(may []string) string {
	if len(may) == 0 {
		return "and this job's diff moves or deletes no file with a row there"
	}
	return "and this job's diff lets it touch: " + strings.Join(may, ", ")
}

// readFates reads what the diff from rev to the tree did to each path. A changed path gone
// from the tree was deleted, or moved to the added file most like what rev held.
func readFates(ctx context.Context, reader types.RevisionFileReader, tree, rev string, changed []string) fateOf {
	var added []string
	for _, p := range changed {
		if _, err := os.Stat(filepath.Join(tree, filepath.FromSlash(p))); err != nil {
			continue
		}
		if _, err := reader.ReadRevisionFile(ctx, tree, rev, p); err != nil {
			added = append(added, p)
		}
	}
	return func(p string) fate {
		if !slices.Contains(changed, p) {
			return fate{}
		}
		if _, err := os.Stat(filepath.Join(tree, filepath.FromSlash(p))); err == nil {
			return fate{}
		}
		old, err := reader.ReadRevisionFile(ctx, tree, rev, p)
		if err != nil {
			return fate{}
		}
		best, bestScore := "", 0.0
		for _, a := range added {
			body, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(a)))
			if err != nil {
				continue
			}
			if score := similarity(old, string(body)); score > bestScore || (score == bestScore && score > 0 && a < best) {
				best, bestScore = a, score
			}
		}
		if bestScore < movedSimilarity {
			return fate{Gone: true}
		}
		return fate{Gone: true, To: best}
	}
}

// movedSimilarity is the share of lines a destination must keep to read as a move.
// It is the threshold git's rename detection starts from.
const movedSimilarity = 0.5

// similarity is the Jaccard overlap of the two files' distinct non-blank lines.
func similarity(a, b string) float64 {
	set := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, l := range strings.Split(s, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				out[l] = true
			}
		}
		return out
	}
	x, y := set(a), set(b)
	if len(x) == 0 && len(y) == 0 {
		return 1
	}
	both := 0
	for l := range x {
		if y[l] {
			both++
		}
	}
	return float64(both) / float64(len(x)+len(y)-both)
}

// RekeyChange grades a write of after to file against the row's own diff. The guard's leased
// write calls it; reap reaches the same rule through rekeyedFiles.
func RekeyChange(ctx context.Context, tree string, row job.Job, keyed PathKeyed, file, after string) Rekeying {
	entry, ok := keyed.Match(file)
	if !ok {
		return Rekeying{Refusal: fmt.Sprintf("no entry of jobs.path_keyed_files matches %s", file)}
	}
	driver, unresolved := resolveDriver(ctx, tree)
	if driver == nil {
		return Rekeying{Refusal: "its diff could not be read, so no move is known: " + unresolved}
	}
	base := diffBase(ctx, driver, tree, row).revision
	if base == "" {
		return Rekeying{Refusal: "the job has no checkpoint, so its diff and its moves are unknown"}
	}
	return rekeyAgainst(ctx, driver, tree, base, entry, file, after)
}

func rekeyAgainst(ctx context.Context, driver types.VCSDriver, tree, base string, entry config.PathKeyedFile, file, after string) Rekeying {
	before, err := driver.ReadRevisionFile(ctx, tree, base, file)
	if err != nil {
		return Rekeying{Refusal: fmt.Sprintf("%s did not exist at %s, so this job has no row of it to re-key: %v", file, base, err)}
	}
	changed, err := driver.ChangedFiles(ctx, tree, base)
	if err != nil {
		return Rekeying{Refusal: fmt.Sprintf("the diff since %s could not be read: %v", base, err)}
	}
	return judgeRekey(rowPrefix(entry, file), before, after, readFates(ctx, driver, tree, base, changed))
}

// rekeyedFiles grades each changed path-keyed file as it stands in the tree, for Observed.
func rekeyedFiles(ctx context.Context, driver types.VCSDriver, tree, base string, keyed PathKeyed, changed []string) map[string]Rekeying {
	var out map[string]Rekeying
	for _, p := range changed {
		entry, ok := keyed.Match(p)
		if !ok {
			continue
		}
		if out == nil {
			out = map[string]Rekeying{}
		}
		body, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(p)))
		if err != nil {
			out[p] = Rekeying{Refusal: fmt.Sprintf("%s is gone from the tree: %v", p, err)}
			continue
		}
		out[p] = rekeyAgainst(ctx, driver, tree, base, entry, p, string(body))
	}
	return out
}

// rekeyAllows says the job's change to p only re-keys or drops rows of files it moved or deleted.
func (o Observed) rekeyAllows(p string) bool { return o.Rekey[p].Allowed }

// rekeyWhy is the sentence a violation about p adds when a rekey was graded and refused.
func (o Observed) rekeyWhy(p string) string {
	if r, ok := o.Rekey[p]; ok && r.Refusal != "" {
		return "; its rows are the one thing a job may change there, and " + r.Refusal
	}
	return ""
}

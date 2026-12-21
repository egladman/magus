package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/xdg"
	"gopkg.in/yaml.v3"

	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/types"
)

// Filename is the canonical config file name magus searches for; DottedFilename is
// the hidden spelling it accepts in its place.
const (
	Filename       = "magus.yaml"
	DottedFilename = ".magus.yaml"
)

// DefaultHistoryPath returns <xdg.StateDir>/magus/history/history.jsonl. The path is
// outside .magus/ so it is never swept into a build-cache GHA step.
func DefaultHistoryPath() (string, error) {
	base, err := xdg.StateDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve the default history_path, set XDG_STATE_HOME to a writable absolute path or history_path: %w", err)
	}
	return filepath.Join(base, "magus", "history", "history.jsonl"), nil
}

// withDefaultHistoryPath is [Defaults] with history_path resolved, the base every
// loader merges files onto. Defaults leaves it empty because resolving it can fail.
func withDefaultHistoryPath() (Config, error) {
	cfg := Defaults()
	path, err := DefaultHistoryPath()
	if err != nil {
		return Config{}, err
	}
	cfg.HistoryPath = path
	return cfg, nil
}

// Load merges defaults → user-global → workspace → cwd. The MAGUS_* tier is NOT
// applied here: callers overlay it with configgen.ApplyEnv, which lives in a
// generated package this one cannot import.
// If explicitPath is non-empty only that file is loaded (missing = hard error).
//
// An unknown key in any tier does not stop the merge: Load returns the config built
// from the known keys together with an MGS1040 wrapping *[UnknownKeysError], which
// names every unknown key across the tiers. A caller that refuses it discards the
// config. Every other error returns a zero Config.
func Load(explicitPath string) (Config, error) {
	return LoadWithRoot(explicitPath, "")
}

// LoadWithRoot is like [Load] but accepts a pre-discovered workspace root.
// When knownRoot is non-empty it is used directly for tier 3 without walking
// up the directory tree, saving redundant stat calls on cold starts where the
// caller has already located the root.
func LoadWithRoot(explicitPath, knownRoot string) (Config, error) {
	cfg, err := withDefaultHistoryPath()
	if err != nil {
		return Config{}, err
	}
	var unknown *UnknownKeysError
	// take merges one tier's result into cfg, setting an unknown-key error aside.
	take := func(loaded Config, err error) error {
		var ue *UnknownKeysError
		if errors.As(err, &ue) {
			unknown = unknown.join(ue)
			err = nil
		}
		if err == nil {
			cfg = loaded
		}
		return err
	}
	finish := func() (Config, error) {
		if err := Validate(cfg); err != nil {
			return Config{}, err
		}
		warnIfConcurrencyHigh(cfg.Concurrency, runtime.NumCPU())
		if unknown != nil {
			return cfg, unknown.diagnostic()
		}
		return cfg, nil
	}

	if explicitPath != "" {
		if err := take(loadFileInto(cfg, explicitPath)); err != nil {
			return Config{}, err
		}
		return finish()
	}

	// Tier 2: user-global ($XDG_CONFIG_HOME/magus/)
	if udc, err := xdg.ConfigDir(); err == nil {
		if err := take(loadDirInto(cfg, filepath.Join(udc, "magus"))); err != nil {
			return Config{}, err
		}
	}

	// Tier 3: workspace root — use caller-supplied root if available, else walk up.
	wsRoot := knownRoot
	if wsRoot == "" {
		wsRoot = findWorkspaceRoot()
	}
	if wsRoot != "" {
		if err := take(loadRepositoryDirInto(cfg, wsRoot)); err != nil {
			return Config{}, err
		}
	}

	// Tier 4: cwd project-local, below the workspace root. A cwd outside the workspace is
	// another tree, such as the checkout a `--root` run was started from.
	cwd, err := os.Getwd()
	if err == nil && (wsRoot == "" || below(wsRoot, cwd)) {
		if err := take(loadRepositoryDirInto(cfg, cwd)); err != nil {
			return Config{}, err
		}
	}
	return finish()
}

// below reports whether dir lies strictly beneath root, comparing the paths with their
// symlinks resolved.
func below(root, dir string) bool {
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// warnIfConcurrencyHigh emits a single warning when the configured concurrency
// is more than 2× the local CPU count. This is informational only; magus
// honors the explicit value because the planning host's NumCPU may not
// match the executor's (e.g. a CI shard running on a different runner).
func warnIfConcurrencyHigh(concurrency, numCPU int) {
	if concurrency <= 0 || numCPU <= 0 {
		return
	}
	if concurrency > 2*numCPU {
		slog.Warn(
			"config.concurrency_high",
			slog.Int("concurrency", concurrency),
			slog.Int("num_cpu", numCPU),
			slog.String("msg", fmt.Sprintf("concurrency=%d exceeds 2xNumCPU=%d; expect contention", concurrency, 2*numCPU)),
		)
	}
}

// LoadWorkspaceOnly loads the defaults plus ONLY the workspace's own magus.yaml, skipping
// the user-global, cwd, and environment tiers.
//
// It answers "what did THIS repository opt into" rather than [Load]'s "what is in effect
// here". The distinction matters to any rule that ENFORCES something: a value set once in
// user-global config is in effect in every workspace on the machine, so acting on the
// merged value would impose one repository's policy on repositories that never adopted it.
func LoadWorkspaceOnly(root string) (Config, error) {
	if root == "" {
		return withDefaultHistoryPath()
	}
	cfg, err := withDefaultHistoryPath()
	if err != nil {
		return Config{}, err
	}
	return loadRepositoryDirInto(cfg, root)
}

// loadDirInto looks for magus.yaml or .magus.yaml in dir and, if found,
// merges it on top of cfg. Returns cfg unchanged when neither file exists.
// Returns an error when both files exist in the same directory.
func loadDirInto(cfg Config, dir string) (Config, error) {
	path, err := configFileIn(dir)
	if err != nil || path == "" {
		return cfg, err
	}
	return loadFileInto(cfg, path)
}

// loadRepositoryDirInto is [loadDirInto] for a tier a repository can carry.
// It refuses any key under user:, by prefix.
// The user directory is exempt: a cwd inside it reads it as this tier.
func loadRepositoryDirInto(cfg Config, dir string) (Config, error) {
	path, err := configFileIn(dir)
	if err != nil || path == "" {
		return cfg, err
	}
	if !isUserConfigDir(dir) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := userSectionError(path, raw); err != nil {
			return Config{}, err
		}
	}
	return mergeDecoded(cfg, path)
}

// mergeDecoded decodes path and merges it on top of cfg. An unknown-key error returns
// with the merge of the known keys, as [Load] documents; any other error returns zero.
func mergeDecoded(cfg Config, path string) (Config, error) {
	data, overlay, err := decodeFile(path)
	var unknown *UnknownKeysError
	if err != nil && !errors.As(err, &unknown) {
		return Config{}, err
	}
	return mergeOverlay(cfg, overlay, data), err
}

// userSectionError refuses the first key under the top-level user: section.
func userSectionError(path string, data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("config: parse %s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	top := doc.Content[0]
	if top.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		section := top.Content[i+1]
		if top.Content[i].Value != "user" || section.Kind != yaml.MappingNode || len(section.Content) == 0 {
			continue
		}
		key := section.Content[0]
		msg := fmt.Sprintf("config: %s:%d sets user.%s, which belongs in $XDG_CONFIG_HOME/magus/%s", path, key.Line, key.Value, Filename)
		if key.Value == "knowledge_workspaces" {
			return types.DiagnosticErrorf(types.WorkspacesCommitted, "%s", msg)
		}
		return errors.New(msg)
	}
	return nil
}

// isUserConfigDir compares by file so a symlinked config dir still matches.
func isUserConfigDir(dir string) bool {
	base, err := xdg.ConfigDir()
	if err != nil {
		return false
	}
	user, err := os.Stat(filepath.Join(base, "magus"))
	if err != nil {
		return false
	}
	here, err := os.Stat(dir)
	return err == nil && os.SameFile(user, here)
}

// configFileIn names the config file in dir, "" when there is none.
// Both spellings in one directory is an error.
func configFileIn(dir string) (string, error) {
	plain := filepath.Join(dir, Filename)
	dotted := filepath.Join(dir, DottedFilename)

	_, plainErr := os.Stat(plain)
	_, dottedErr := os.Stat(dotted)

	plainExists := plainErr == nil
	dottedExists := dottedErr == nil

	if plainExists && dottedExists {
		return "", fmt.Errorf("config: %s contains both magus.yaml and .magus.yaml, pick one", dir)
	}
	if dottedExists {
		return dotted, nil
	}
	if plainExists {
		return plain, nil
	}
	return "", nil
}

// loadFileInto parses the YAML at path and merges its values on top of cfg.
func loadFileInto(cfg Config, path string) (Config, error) {
	return mergeDecoded(cfg, path)
}

// decodeFile reads path and decodes it with unknown keys rejected, returning the
// document bytes mergeOverlay needs alongside the decoded overlay. Every tier and
// [LoadFile] decode here, so what magus doctor rejects is what loading rejects.
//
// An unknown key is an error because magus will not honor it, and a value the
// tool drops must never look like one it applied. io.EOF is an EMPTY document,
// not a malformed one; an empty or comment-only magus.yaml declares nothing,
// which is valid.
func decodeFile(path string) ([]byte, Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}
	var overlay Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var unknown error
	if err := dec.Decode(&overlay); err != nil && !errors.Is(err, io.EOF) {
		// yaml.v3 decodes every field it can before reporting, so overlay already holds
		// the known keys when the only rejections are unknown ones.
		if unknown = unknownKeyError(path, data, err); unknown == nil {
			return nil, Config{}, fmt.Errorf("config: %s: %w", path, err)
		}
	}
	if overlay.IgnoreUnknownKeys {
		return nil, Config{}, fmt.Errorf("config: %s sets ignore_unknown_keys, which is per run: pass --ignore-unknown-keys or set MAGUS_IGNORE_UNKNOWN_KEYS", path)
	}
	// A decoder reads one document; a second would be dropped without a word.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, Config{}, fmt.Errorf("config: %s: expected a single document in the stream", path)
	}
	for i := range overlay.User.KnowledgeWorkspaces {
		overlay.User.KnowledgeWorkspaces[i].File = path
	}
	return data, overlay, unknown
}

// unknownFieldIssue matches yaml.v3's own wording for a key KnownFields rejected,
// capturing the line, the key, and the Go type it was decoding into.
var unknownFieldIssue = regexp.MustCompile(`^line (\d+): field (.+) not found in type (\S+)$`)

// configTypeName is how yaml.v3 names [Config] in a rejection, so a top-level key can be
// told apart from a same-named key nested deeper.
var configTypeName = reflect.TypeOf(Config{}).String()

// UnknownKeysError is MGS1040 as data: every key a magus.yaml carries that this magus
// does not know, with its file and every line it appears on. Load returns it as the
// cause of a [types.DiagnosticError], so errors.As reaches it for a caller that skips
// the keys or renders structured output; the diagnostic's message is
// [UnknownKeysError.Error].
type UnknownKeysError struct {
	// Keys holds one entry per file and dotted key path, in order of first appearance.
	Keys []UnknownKey `json:"keys"`
	// Build carries the version gap. Its Running is "" as the loader returns it, since
	// the loader is never told the binary's version; [WithRunningVersion] fills it in.
	Build ward.StaleBuild `json:"build"`
	// Commit is the revision of the build that read the files, "" when unknown.
	Commit string `json:"commit,omitempty"`
}

// UnknownKey is one unknown key and every line it appears on. At most one of
// Suggestion, RenamedTo and MovedTo is set; with none, the key reads as one this build
// predates. MovedTo is the user: path of a user-only key.
type UnknownKey struct {
	// File is the magus.yaml path, relative to the workspace root while inside one.
	File       string `json:"file"`
	Key        string `json:"key"`
	Lines      []int  `json:"lines"`
	Suggestion string `json:"suggestion,omitempty"`
	RenamedTo  string `json:"renamed_to,omitempty"`
	MovedTo    string `json:"moved_to,omitempty"`
}

// join returns e with o's keys appended, and o alone when e is nil.
func (e *UnknownKeysError) join(o *UnknownKeysError) *UnknownKeysError {
	if e == nil {
		return o
	}
	joined := *e
	joined.Keys = append(slices.Clone(e.Keys), o.Keys...)
	joined.Build.Floor = cmp.Or(e.Build.Floor, o.Build.Floor)
	if len(joined.Build.Scripts) == 0 {
		joined.Build.Scripts = o.Build.Scripts
	}
	return &joined
}

// Error lists each file's keys, one line per key with all of its lines, then names the
// build that read them and the fixes. Nothing is truncated: the list is as long as Keys.
func (e *UnknownKeysError) Error() string {
	var files []string
	for _, k := range e.Keys {
		if !slices.Contains(files, k.File) {
			files = append(files, k.File)
		}
	}
	var b strings.Builder
	stale, edit := false, false
	for i, file := range files {
		var keys []UnknownKey
		width := 0
		for _, k := range e.Keys {
			if k.File == file {
				keys = append(keys, k)
				width = max(width, len(k.Key))
			}
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		if len(keys) == 1 {
			fmt.Fprintf(&b, "%s has a key this magus does not know:", file)
		} else {
			fmt.Fprintf(&b, "%s has keys this magus does not know:", file)
		}
		for _, k := range keys {
			where := k.where()
			switch {
			case k.MovedTo != "":
				where += "; moved to " + k.MovedTo
				edit = true
			case k.RenamedTo != "":
				where += fmt.Sprintf("; renamed to %q", k.RenamedTo)
				edit = true
			case k.Suggestion != "":
				where += fmt.Sprintf("; did you mean %q?", k.Suggestion)
				edit = true
			default:
				stale = true
			}
			fmt.Fprintf(&b, "\n  - %-*s  (%s)", width, k.Key, where)
		}
	}
	b.WriteString("\n\n")
	b.WriteString(e.buildLine())
	b.WriteString("\n")
	if stale {
		b.WriteString(e.Build.Advice())
	} else {
		b.WriteString("Fix it:")
	}
	if edit {
		b.WriteString("\n  - change the key as the list says")
	}
	if stale {
		b.WriteString("\n  - comment out or delete the key")
	}
	b.WriteString("\n  - load once with the key skipped: magus --ignore-unknown-keys <command>, or MAGUS_IGNORE_UNKNOWN_KEYS=1")
	return b.String()
}

// buildLine names the magus build that read the files, so a binary older than the
// config is plain from the message alone.
func (e *UnknownKeysError) buildLine() string {
	running := cmp.Or(strings.TrimSpace(e.Build.Running), "version unknown")
	commit := cmp.Or(e.Commit, "unknown")
	if len(commit) > 12 {
		commit = commit[:12]
	}
	return fmt.Sprintf("Read by magus %s (commit %s).", running, commit)
}

// where is "line 3" or "lines 3, 5".
func (k UnknownKey) where() string {
	nums := make([]string, len(k.Lines))
	for i, n := range k.Lines {
		nums[i] = strconv.Itoa(n)
	}
	if len(nums) > 1 {
		return "lines " + strings.Join(nums, ", ")
	}
	return "line " + nums[0]
}

// Warnings is one line per key, naming its file, line and key, for a caller that
// skips them instead of refusing the load.
func (e *UnknownKeysError) Warnings() []string {
	out := make([]string, len(e.Keys))
	for i, k := range e.Keys {
		out[i] = fmt.Sprintf("%s %s: skipped unknown key %q", k.File, k.where(), k.Key)
		switch {
		case k.MovedTo != "":
			out[i] += "; moved to " + k.MovedTo
		case k.RenamedTo != "":
			out[i] += fmt.Sprintf("; renamed to %q", k.RenamedTo)
		case k.Suggestion != "":
			out[i] += fmt.Sprintf("; did you mean %q?", k.Suggestion)
		}
	}
	return out
}

// diagnostic wraps e as MGS1040, the form the loader returns.
func (e *UnknownKeysError) diagnostic() *types.DiagnosticError {
	return types.WrapDiagnostic(types.UnknownConfigKey, e, "%s", e.Error())
}

// WithRunningVersion returns err with an MGS1040 at its top re-rendered to name running
// as the binary's version, and any other err unchanged. The config loader runs before
// the version reaches it, so a caller that holds the version applies it here.
func WithRunningVersion(err error, running string) error {
	var ue *UnknownKeysError
	if !errors.Is(err, types.UnknownConfigKey) || !errors.As(err, &ue) {
		return err
	}
	stamped := *ue
	stamped.Build.Running = running
	return stamped.diagnostic()
}

// unknownKeyError re-renders yaml.v3's rejection as an [UnknownKeysError] wrapped as
// MGS1040. It returns nil when err is not a rejection this can restate, leaving the
// caller's wrap in place.
//
// The Go type name yaml.v3 reports is a fact about magus's source, not about the
// file the reader wrote, so it never reaches the message. A TypeError carrying
// anything else (a type mismatch, say) is left alone whole rather than rewritten
// in part: that detail has no place in this shape, and half a message is worse
// than yaml's.
//
// A key with no near match reads as one this build predates, which is exactly what a
// magus older than the workspace prints; a near miss is a typo, and telling someone
// their binary might be old when they wrote "vcs" for "vsc" is noise. Keys are grouped
// by dotted path, so the version gap is stated once however often a key repeats.
func unknownKeyError(path string, data []byte, err error) error {
	var terr *yaml.TypeError
	if !errors.As(err, &terr) || len(terr.Errors) == 0 {
		return nil
	}
	// The workspace holding the file, not the cwd's: --root may name another tree, and a
	// user-global file belongs to no workspace at all.
	root := ""
	if abs, err := filepath.Abs(path); err == nil {
		root = workspaceRoot(filepath.Dir(abs))
	}
	commit, _ := buildinfo.Commit()
	ue := &UnknownKeysError{Commit: commit}
	file := relToRoot(root, path)
	var doc yaml.Node
	_ = yaml.Unmarshal(data, &doc)
	at := map[string]int{}
	for _, issue := range terr.Errors {
		m := unknownFieldIssue.FindStringSubmatch(issue)
		if m == nil {
			return nil
		}
		line, _ := strconv.Atoi(m[1])
		key, goType := m[2], m[3]
		dotted := keyPath(&doc, key, line)
		if dotted == "" {
			dotted = key
		}
		if i, ok := at[dotted]; ok {
			ue.Keys[i].Lines = append(ue.Keys[i].Lines, line)
			continue
		}
		if goType == configTypeName {
			moved, others := movedUnder(&doc, key, line)
			for _, m := range moved {
				at[m.Key] = len(ue.Keys)
				ue.Keys = append(ue.Keys, m)
			}
			if len(moved) > 0 && !others {
				continue
			}
		}
		k := UnknownKey{Key: dotted, Lines: []int{line}}
		if to, ok := movedKeys[dotted]; ok {
			k.MovedTo = to
		} else if renamed, ok := retiredKeys[key]; ok && goType == configTypeName {
			k.RenamedTo = renamed
		} else {
			k.Suggestion = hint.Nearest(key, knownKeysIn(goType))
		}
		at[dotted] = len(ue.Keys)
		ue.Keys = append(ue.Keys, k)
	}
	// The strict decode that produced this error never completed, so the floor is
	// re-read leniently from the same bytes; unknown keys are ignored here on purpose.
	for i := range ue.Keys {
		ue.Keys[i].File = file
	}
	ue.Build.Floor = requiredVersion(data)
	if root != "" {
		ue.Build.Scripts = StaleBinaryScripts(root, data)
	}
	return ue.diagnostic()
}

// StaleBinaryScripts are the run lines of the scripts the workspace at root declares for
// MGS1021, read from the scripts index a newer magus wrote. data is the workspace's
// magus.yaml, read leniently for cache.dir, since the binary asking may not decode the
// rest of it.
func StaleBinaryScripts(root string, data []byte) []string {
	var head struct {
		Cache struct {
			Dir string `yaml:"dir"`
		} `yaml:"cache"`
	}
	_ = yaml.Unmarshal(data, &head)
	var cfg Config
	cfg.Cache.Dir = head.Cache.Dir
	next, err := hint.MatchScripts(CacheDir(root, cfg), hint.SituationCode+string(types.WorkspaceNeedsNewerMagus), map[string]string{"checkout": root})
	if err != nil {
		return nil
	}
	var runs []string
	for _, n := range next {
		runs = append(runs, n.Run)
	}
	return runs
}

// movedKeys maps each user-only key's old path to its path under user:. Only the
// key's name is read, never its value.
var movedKeys = map[string]string{
	"sources":                "user.sources",
	"work.local_only":        "user.local_only",
	"jobs.model_tier_matrix": "user.model_tier_matrix",
	"knowledge.workspaces":   "user.knowledge_workspaces",
}

// movedUnder lists the children of the unknown top-level mapping key on line that
// movedKeys names, and whether it has any other child. The strict decoder reports
// the parent alone, so a moved child of a removed section is found here.
func movedUnder(doc *yaml.Node, key string, line int) (moved []UnknownKey, others bool) {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != key || top.Content[i].Line != line || top.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		sub := top.Content[i+1]
		for j := 0; j+1 < len(sub.Content); j += 2 {
			child := sub.Content[j]
			path := fmt.Sprintf("%s.%s", key, child.Value)
			if to, ok := movedKeys[path]; ok {
				moved = append(moved, UnknownKey{Key: path, Lines: []int{child.Line}, MovedTo: to})
			} else {
				others = true
			}
		}
	}
	return moved, others
}

// keyPath is the dotted path of the mapping key named key on line in doc, such as
// "watch.env", or "" when no such key is found. Sequence items add no segment.
func keyPath(doc *yaml.Node, key string, line int) string {
	var walk func(n *yaml.Node, prefix []string) []string
	walk = func(n *yaml.Node, prefix []string) []string {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				here := append(slices.Clone(prefix), k.Value)
				if k.Value == key && k.Line == line {
					return here
				}
				if found := walk(v, here); found != nil {
					return found
				}
			}
			return nil
		}
		for _, c := range n.Content {
			if found := walk(c, prefix); found != nil {
				return found
			}
		}
		return nil
	}
	return strings.Join(walk(doc, nil), ".")
}

// knownKeysIn returns the document keys accepted by the struct type yaml.v3 named
// goType, or nil when Config's type graph holds no type by that name.
//
// Derived from the struct rather than listed: a hand-kept list drifts the moment a
// field lands, and the generated inventory in schema/gen covers only the fields
// carrying an env var or a flag, not every key the decoder takes.
func knownKeysIn(goType string) []string {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type) []string
	walk = func(t reflect.Type) []string {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] {
			return nil
		}
		seen[t] = true
		if t.String() == goType {
			keys := make([]string, 0, t.NumField())
			for i := range t.NumField() {
				f := t.Field(i)
				if k := yamlKey(f); k != "" && f.IsExported() {
					keys = append(keys, k)
				}
			}
			return keys
		}
		for i := range t.NumField() {
			if keys := walk(t.Field(i).Type); keys != nil {
				return keys
			}
		}
		return nil
	}
	return walk(reflect.TypeOf(Config{}))
}

// relToRoot renders path the way the reader would type it: relative to the workspace
// root while it is inside one, absolute otherwise.
func relToRoot(root, path string) string {
	if root == "" {
		return path
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return rel
}

// mergeConfig returns dst with every non-zero field from src applied on top,
// recursing into nested structs so a partial overlay (e.g. only server.idle_ttl)
// merges field-by-field over the defaults. The rule is "non-zero wins": a field
// left at its zero value means "inherit", never "force zero", so an absent YAML
// key (which decodes to a zero value) cannot clobber an upstream tier. Pointer
// fields (tri-state *bool) override only when non-nil; slices and maps when
// non-empty. Driving this by reflection keeps it exhaustive — it can never drift
// from the Config struct, which the previous hand-written merge repeatedly did
// (it silently dropped server.idle_ttl, vcs.*, mcp.*, health.*, strict, …).
func mergeConfig(dst, src Config) Config {
	mergeStruct(reflect.ValueOf(&dst).Elem(), reflect.ValueOf(src), nil)
	return dst
}

// mergeOverlay is mergeConfig for an overlay decoded from the YAML in data,
// settling the one thing non-zero-wins cannot express: a plain bool written as
// `false`. Absent and false both decode to false, so without the document's own
// key set every bool defaulting true (server.enabled, ci.record_runs,
// volatility.enabled, volatility.annotate_gha) is impossible to turn off from
// magus.yaml, however plainly it is written there. Only bools, and a field
// tagged `merge:"written"` whose zero means something (jobs.stale_after: 0 is
// never), consult the key set; every other kind keeps non-zero-wins, which is
// what lets a partial overlay inherit the tier beneath it.
func mergeOverlay(dst, src Config, data []byte) Config {
	var written map[string]any
	if err := yaml.Unmarshal(data, &written); err != nil {
		written = nil
	}
	src.Agents.Models = dst.Agents.overlayModels(src.Agents.Models)
	mergeStruct(reflect.ValueOf(&dst).Elem(), reflect.ValueOf(src), written)
	return dst
}

// mergeStruct applies mergeConfig's non-zero-wins rule field-by-field, recursing
// into nested structs. dst must be addressable; unsettable fields are skipped.
// written is the matching level of the source YAML document's key tree, or nil
// when the caller has no document to consult (a nil map reads as "no key was
// written", so every field falls back to non-zero-wins).
func mergeStruct(dst, src reflect.Value, written map[string]any) {
	t := src.Type()
	for i := 0; i < src.NumField(); i++ {
		df, sf := dst.Field(i), src.Field(i)
		if !df.CanSet() {
			continue
		}
		key := yamlKey(t.Field(i))
		if sf.Kind() == reflect.Struct {
			sub, _ := written[key].(map[string]any)
			mergeStruct(df, sf, sub)
			continue
		}
		if _, ok := written[key]; ok && (sf.Kind() == reflect.Bool || t.Field(i).Tag.Get("merge") == "written") {
			df.Set(sf)
			continue
		}
		if !sf.IsZero() {
			df.Set(sf)
		}
	}
}

// yamlKey returns the document key a field decodes from: the yaml tag's name, or
// yaml.v3's default of the lowercased field name. Returns "" for a field the
// decoder never fills, so no document key can match it.
func yamlKey(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	switch name {
	case "-":
		return ""
	case "":
		return strings.ToLower(f.Name)
	}
	return name
}

// LoadFile parses the config file at path on top of the defaults and returns the
// merged Config. A YAML syntax error and an unknown key are rejected either way;
// strict additionally runs [Validate] on the result and returns its
// *ValidationError. A caller holding a partial or foreign file passes false to
// read the values without grading them.
func LoadFile(path string, strict bool) (Config, error) {
	data, overlay, err := decodeFile(path)
	if err != nil {
		return Config{}, err
	}
	base, err := withDefaultHistoryPath()
	if err != nil {
		return Config{}, err
	}
	merged := mergeOverlay(base, overlay, data)
	if strict {
		if err := Validate(merged); err != nil {
			return Config{}, err
		}
	}
	return merged, nil
}

// findWorkspaceRoot walks up from cwd until it finds a directory containing
// go.mod, which magus treats as the workspace root. Returns "" on failure.
func findWorkspaceRoot() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return workspaceRoot(cwd)
}

// workspaceRoot is [findWorkspaceRoot] walking up from dir instead of cwd.
func workspaceRoot(dir string) string {
	cur := dir
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// ExtractFlag pre-scans args for -config/--config (and its -c/--c short form) so the
// config file can be loaded before each subcommand registers its real flag set. -c is
// case-sensitive and distinct from -C (short for --root, bound in cmd/magus/main.go);
// matching is exact, so -C is never read as config here. Scanning stops at "--": past
// that separator the tokens belong to a forwarded tool, not to magus.
func ExtractFlag(args []string) string {
	for i, a := range args {
		if a == "--" {
			return ""
		}
		switch {
		case a == "-config" || a == "--config" || a == "-c" || a == "--c":
			if i+1 < len(args) {
				return args[i+1]
			}
		case strings.HasPrefix(a, "-config="):
			return strings.TrimPrefix(a, "-config=")
		case strings.HasPrefix(a, "--config="):
			return strings.TrimPrefix(a, "--config=")
		case strings.HasPrefix(a, "-c="):
			return strings.TrimPrefix(a, "-c=")
		case strings.HasPrefix(a, "--c="):
			return strings.TrimPrefix(a, "--c=")
		}
	}
	return ""
}

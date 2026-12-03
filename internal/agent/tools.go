package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
)

// ToolRowsVersion is the layout of a tool rows directory this build writes and reads, kept in
// the directory's version file. Bump it when the layout changes, so a directory written for
// another layout is reported rather than misread.
const ToolRowsVersion types.APIVersion = "magus.tool-rows/v1alpha1"

// ModelFacts is what the guard prices and tiers a call by: the model rows the harness
// publishes through mgs_listModels, and the workspace's model-tier declaration, nil when it
// declares none or turned tiers off.
type ModelFacts struct {
	Rows  []model.Row
	Tiers *tier.Set
}

func validateHarnessTools(t types.HarnessTools) error {
	if t.Dir == "" || filepath.IsAbs(t.Dir) || !isSafeRelativePath(t.Dir) {
		return errors.New("dir must be a workspace-relative path")
	}
	seen := map[string]bool{}
	for i, r := range t.Tools {
		switch {
		case r.Name == "" || strings.ContainsAny(r.Name, "\n\r"):
			return fmt.Errorf("row %d: name must be one non-empty line", i+1)
		case r.Capability == "" || !r.Capability.Valid():
			return fmt.Errorf("row %d (%s): capability %q is none of %s", i+1, r.Name, string(r.Capability), strings.Join(r.Capability.Values(), ", "))
		case seen[r.Name]:
			return fmt.Errorf("row %d: %s is declared twice", i+1, r.Name)
		}
		seen[r.Name] = true
	}
	return nil
}

// ToolFiles renders t as the files a tool rows directory holds. Each capability with a row
// gets a file naming its tools one per line, sorted. models adds the model rows and tiers
// install writes beside them, so a hook prices and tiers a call without loading the
// workspace; nil writes neither. The version file tells an installed directory from none.
func ToolFiles(t types.HarnessTools, models *ModelFacts) []types.AgentFile {
	byCapability := map[types.ToolCapability][]string{}
	for _, r := range t.Tools {
		byCapability[r.Capability] = append(byCapability[r.Capability], r.Name)
	}
	capabilities := types.ToolCapabilities()
	files := make([]types.AgentFile, 0, len(capabilities)+3)
	for _, c := range capabilities {
		names := byCapability[c]
		if len(names) == 0 {
			continue
		}
		slices.Sort(names)
		var b strings.Builder
		for _, n := range names {
			b.WriteString(n + "\n")
		}
		files = append(files, types.AgentFile{Path: path.Join(t.Dir, string(c)), Content: b.String()})
	}
	if models != nil {
		files = append(files,
			types.AgentFile{Path: path.Join(t.Dir, types.ToolModelsFile), Content: encodeModelRows(models.Rows)},
			types.AgentFile{Path: path.Join(t.Dir, types.ToolTiersFile), Content: encodeTiers(models.Tiers)})
	}
	return append(files, types.AgentFile{Path: path.Join(t.Dir, types.ToolVersionFile), Content: string(ToolRowsVersion) + "\n"})
}

// hostFiles are the files that tell a hook which host a tool rows directory in dir belongs
// to and what that host's limits are, so the hook glue names only the host.
func hostFiles(dir, host string, limits types.Limits) []types.AgentFile {
	var b strings.Builder
	writeJSONLine(&b, limits)
	return []types.AgentFile{
		{Path: path.Join(dir, types.ToolHostFile), Content: host + "\n"},
		{Path: path.Join(dir, types.ToolLimitsFile), Content: b.String()},
	}
}

// toolFiles is d's tool rows directory as files, nil when d declares no tools.
func (d HarnessDescriptor) toolFiles() []types.AgentFile {
	if d.Tools == nil {
		return nil
	}
	return append(ToolFiles(*d.Tools, nil), hostFiles(d.Tools.Dir, d.ID, d.Limits)...)
}

// InstallHarnessTools writes the tool rows directory harness id declares under root, with
// the harness's model rows and the model tiers of the workspace ctx carries, and returns the
// paths it changed. A harness that declares no tools writes nothing. A ctx carrying no
// workspace is an error: its tiers are unknown, and an empty tiers file would say none.
func InstallHarnessTools(ctx context.Context, root, id string, dryRun bool) ([]string, error) {
	d, _, err := LoadHarness(ctx, root, id)
	if err != nil {
		return nil, err
	}
	if d.Tools == nil {
		return nil, nil
	}
	ws, ok := types.WorkspaceFromContext(ctx).(interface {
		ModelTiers(ctx context.Context) *tier.Set
	})
	if !ok {
		return nil, fmt.Errorf("agent: harness %s: no workspace is loaded, so its model tiers are unknown", id)
	}
	var changed []string
	files := append(ToolFiles(*d.Tools, &ModelFacts{Rows: d.Models, Tiers: ws.ModelTiers(ctx)}), hostFiles(d.Tools.Dir, d.ID, d.Limits)...)
	for _, f := range files {
		planned, err := planWholeFile(root, f.Path, f.Content)
		if err != nil {
			return changed, err
		}
		if len(planned.Changes) == 0 {
			continue
		}
		changed = append(changed, f.Path)
		if dryRun {
			continue
		}
		abs := filepath.Join(root, f.Path)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return changed, fmt.Errorf("agent: %w", err)
		}
		if err := file.WriteFileAtomic(abs, []byte(f.Content), 0o644); err != nil {
			return changed, fmt.Errorf("agent: %w", err)
		}
	}
	return changed, nil
}

// ToolRows is a tool rows directory as read back: each tool's capability, or Err saying why
// there is no table. The zero value is a table that was never asked for.
type ToolRows struct {
	// Dir is the directory as the wiring named it, "" when it named none.
	Dir string
	// Host is the host the rows were looked up for, "" when no lookup named one.
	Host string
	// FellBackTo is the primary checkout whose installed rows stand in for root's own, ""
	// when the rows are root's. A linked worktree is made fresh, so it holds none until
	// the install runs there.
	FellBackTo   string
	abs          string
	capabilities map[string]types.ToolCapability
	Err          error
}

// readToolRows reads the tool rows directory dir, relative to root unless absolute. A
// capability file that is absent has no rows. A dir of "", a missing version file, an
// unreadable file and a version other than ToolRowsVersion are each an Err naming the
// command that writes the directory.
func readToolRows(root, dir string) ToolRows {
	rows := ToolRows{Dir: dir}
	if dir == "" {
		rows.Err = errors.New("no tool rows directory was named, so write one with `magus agent harness install`")
		return rows
	}
	abs := dir
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, dir)
	}
	reinstall := "write it with `magus agent harness install`"
	version, err := os.ReadFile(filepath.Join(abs, types.ToolVersionFile))
	if err != nil {
		rows.Err = fmt.Errorf("no tool rows at %s, %s: %w", dir, reinstall, err)
		return rows
	}
	got := types.APIVersion(strings.TrimSpace(string(version)))
	if err := types.RefuseVersion(ToolRowsVersion, got, "the tool rows at "+dir, reinstall); err != nil {
		rows.Err = err
		return rows
	}
	rows.abs = abs
	rows.capabilities = map[string]types.ToolCapability{}
	for _, c := range types.ToolCapabilities() {
		body, err := os.ReadFile(filepath.Join(abs, string(c)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			rows.capabilities, rows.Err = nil, fmt.Errorf("no tool rows at %s, %s: %w", dir, reinstall, err)
			return rows
		}
		for _, name := range strings.Split(string(body), "\n") {
			if name = strings.TrimSpace(name); name != "" {
				rows.capabilities[name] = c
			}
		}
	}
	return rows
}

// Capability is tool's capability, "" for a tool the rows do not list or when there are none.
func (r ToolRows) Capability(tool string) types.ToolCapability {
	return r.capabilities[tool]
}

// Models reads the model facts installed beside the rows. It reads on each call rather than
// in ReadToolRows, so a call the inert fast path answers never pays for them. The error says
// why there are none: the rows did not read, or a file is missing or malformed, each naming
// the install that rewrites it.
func (r ToolRows) Models() (ModelFacts, error) {
	if r.Err != nil {
		return ModelFacts{}, r.Err
	}
	if r.capabilities == nil {
		return ModelFacts{}, errors.New("no tool rows were read")
	}
	reinstall := "rewrite it with `magus agent harness install`"
	body, err := os.ReadFile(filepath.Join(r.abs, types.ToolModelsFile))
	if err != nil {
		return ModelFacts{}, fmt.Errorf("no model rows at %s, %s: %w", r.Dir, reinstall, err)
	}
	rows, err := decodeModelRows(body)
	if err != nil {
		return ModelFacts{}, fmt.Errorf("the model rows at %s do not read, %s: %w", r.Dir, reinstall, err)
	}
	body, err = os.ReadFile(filepath.Join(r.abs, types.ToolTiersFile))
	if err != nil {
		return ModelFacts{}, fmt.Errorf("no model tiers at %s, %s: %w", r.Dir, reinstall, err)
	}
	var tiers *tier.Set
	if lines := jsonLines(body); len(lines) > 0 {
		if tiers, err = decodeTiers(lines); err != nil {
			return ModelFacts{}, fmt.Errorf("the model tiers at %s do not read, %s: %w", r.Dir, reinstall, err)
		}
	}
	return ModelFacts{Rows: rows, Tiers: tiers}, nil
}

// toolRowsGlob matches the host file of every tool rows directory a harness installs, each
// `.<host config dir>/magus/tools` under the workspace root.
const toolRowsGlob = ".*/magus/tools/" + types.ToolHostFile

// FindToolRows reads the tool rows directory installed for host under root: the one whose
// host file names it. A linked worktree with none installed reads the primary checkout's, and
// the result's FellBackTo names it. None anywhere is an Err naming the install that writes
// them, so the rules that read the rows report the gap rather than judge without them unsaid.
func FindToolRows(root, host string) ToolRows {
	rows := findInstalledRows(root, host)
	if rows.Dir == "" && rows.Err != nil {
		if primary, ok := primaryCheckoutRoot(root); ok {
			if fallback := findInstalledRows(primary, host); fallback.Err == nil {
				fallback.FellBackTo = primary
				rows = fallback
			}
		}
	}
	rows.Host = host
	return rows
}

// findInstalledRows is FindToolRows over root alone.
func findInstalledRows(root, host string) ToolRows {
	matches, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(toolRowsGlob)))
	for _, m := range matches {
		body, err := os.ReadFile(m)
		if err != nil || strings.TrimSpace(string(body)) != host {
			continue
		}
		dir, err := filepath.Rel(root, filepath.Dir(m))
		if err != nil {
			continue
		}
		return readToolRows(root, filepath.ToSlash(dir))
	}
	return ToolRows{Err: fmt.Errorf("no tool rows are installed for %s, so write them with `magus agent harness install`", host)}
}

// primaryCheckoutRoot is the primary checkout of the repository a linked worktree at root
// belongs to. False when root is the primary checkout or no git worktree.
func primaryCheckoutRoot(root string) (string, bool) {
	body, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(root, gitdir)
	}
	i := strings.LastIndex(gitdir, fmt.Sprintf("%[1]cworktrees%[1]c", filepath.Separator))
	if i < 0 {
		return "", false
	}
	common := gitdir[:i]
	if filepath.Base(common) != ".git" {
		return "", false
	}
	return filepath.Dir(common), true
}

// Limits reads the host's limits installed beside the rows; the error says why there are
// none, naming the install that rewrites them.
func (r ToolRows) Limits() (types.Limits, error) {
	if r.Err != nil {
		return types.Limits{}, r.Err
	}
	body, err := os.ReadFile(filepath.Join(r.abs, types.ToolLimitsFile))
	if err != nil {
		return types.Limits{}, fmt.Errorf("no host limits at %s, rewrite them with `magus agent harness install`: %w", r.Dir, err)
	}
	var limits types.Limits
	if err := json.Unmarshal(bytes.TrimSpace(body), &limits); err != nil {
		return types.Limits{}, fmt.Errorf("the host limits at %s do not read, rewrite them with `magus agent harness install`: %w", r.Dir, err)
	}
	return limits, nil
}

type toolRowsKey struct{}

// ContextWithToolRows attaches the tool rows a hook's wiring named, so what the hook loads
// inside its judgment reads the model facts installed beside them.
func ContextWithToolRows(ctx context.Context, rows ToolRows) context.Context {
	return context.WithValue(ctx, toolRowsKey{}, rows)
}

// ToolRowsFromContext is the tool rows ContextWithToolRows attached, false when none were:
// the caller is no hook, so no wiring named a directory.
func ToolRowsFromContext(ctx context.Context) (ToolRows, bool) {
	rows, ok := ctx.Value(toolRowsKey{}).(ToolRows)
	return rows, ok
}

// modelRowLine is one model row as the models file keeps it; model.Row carries no
// wire tags.
type modelRowLine struct {
	ID           string  `json:"id"`
	Tier         string  `json:"tier,omitzero"`
	Alias        string  `json:"alias,omitzero"`
	Window       int64   `json:"window,omitzero"`
	Input        float64 `json:"input,omitzero"`
	CacheWrite5m float64 `json:"cache_write_5m,omitzero"`
	CacheWrite1h float64 `json:"cache_write_1h,omitzero"`
	CacheRead    float64 `json:"cache_read,omitzero"`
	Output       float64 `json:"output,omitzero"`
	PriceStep    int64   `json:"price_step,omitzero"`
	StepFactor   float64 `json:"step_factor,omitzero"`
}

func encodeModelRows(rows []model.Row) string {
	var b strings.Builder
	for _, r := range rows {
		line := modelRowLine{
			ID: r.ID, Tier: r.Tier, Alias: r.Alias, Window: r.Window, Input: float64(r.Input), CacheWrite5m: float64(r.CacheWrite5m),
			CacheWrite1h: float64(r.CacheWrite1h), CacheRead: float64(r.CacheRead), Output: float64(r.Output),
		}
		if r.LongContext != nil {
			line.PriceStep, line.StepFactor = r.LongContext.Above, r.LongContext.Multiplier
		}
		writeJSONLine(&b, line)
	}
	return b.String()
}

func decodeModelRows(body []byte) ([]model.Row, error) {
	var rows []model.Row
	for i, raw := range jsonLines(body) {
		var line modelRowLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		row := model.Row{
			ID: line.ID, Tier: line.Tier, Alias: line.Alias, Window: line.Window, Price: budget.Price{Input: budget.USDPerMTok(line.Input), CacheWrite5m: budget.USDPerMTok(line.CacheWrite5m), CacheWrite1h: budget.USDPerMTok(line.CacheWrite1h), CacheRead: budget.USDPerMTok(line.CacheRead), Output: budget.USDPerMTok(line.Output)},
		}
		if line.PriceStep > 0 {
			row.LongContext = &budget.PriceStep{Above: line.PriceStep, Multiplier: line.StepFactor}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// tierLine is a model-tier declaration as the tiers file keeps it: each list by rank,
// cheapest first, and each host's model alias for every rank.
type tierLine struct {
	Enum    string              `json:"enum"`
	Site    string              `json:"site"`
	Cases   []string            `json:"cases"`
	Default int                 `json:"default"`
	Bounds  []tierBoundsLine    `json:"bounds"`
	Skills  []tier.SkillVariant `json:"skills"`
	Hosts   map[string][]string `json:"hosts,omitempty"`
}

type tierBoundsLine struct {
	MaxLive    int   `json:"max_live,omitzero"`
	MaxContext int64 `json:"max_context,omitzero"`
}

func encodeTiers(set *tier.Set) string {
	if set == nil {
		return ""
	}
	tiers := set.All()
	line := tierLine{Enum: set.Enum(), Site: set.Site(), Default: set.Default().Rank()}
	for _, t := range tiers {
		// Every t comes from set.All, so neither lookup can refuse it as foreign.
		b, _ := set.Bounds(t)
		skills, _ := set.Skills(t)
		line.Cases = append(line.Cases, t.Name())
		line.Bounds = append(line.Bounds, tierBoundsLine{MaxLive: b.MaxLive, MaxContext: b.MaxContext})
		line.Skills = append(line.Skills, skills)
	}
	for _, host := range set.Hosts() {
		if line.Hosts == nil {
			line.Hosts = map[string][]string{}
		}
		for _, t := range tiers {
			// A host the set lists maps every rank, so Alias cannot fail here.
			alias, _ := set.Alias(host, t)
			line.Hosts[host] = append(line.Hosts[host], alias)
		}
	}
	var b strings.Builder
	writeJSONLine(&b, line)
	return b.String()
}

func decodeTiers(lines [][]byte) (*tier.Set, error) {
	if len(lines) != 1 {
		return nil, fmt.Errorf("%d lines, and a declaration is one", len(lines))
	}
	var line tierLine
	if err := json.Unmarshal(lines[0], &line); err != nil {
		return nil, err
	}
	decl := tier.Declaration{Enum: line.Enum, Site: line.Site, Cases: line.Cases, Default: line.Default, Skills: line.Skills}
	for _, b := range line.Bounds {
		decl.Bounds = append(decl.Bounds, tier.Bounds{MaxLive: b.MaxLive, MaxContext: b.MaxContext})
	}
	if len(line.Hosts) > 0 {
		decl.Hosts = line.Hosts
	}
	return tier.NewSet(decl)
}

// writeJSONLine appends v as one line. Each value written holds only strings, numbers and
// lists and maps of them, which always marshal.
func writeJSONLine(b *strings.Builder, v any) {
	raw, _ := json.Marshal(v)
	b.Write(raw)
	b.WriteByte('\n')
}

func jsonLines(body []byte) [][]byte {
	var lines [][]byte
	for line := range bytes.Lines(body) {
		if line = bytes.TrimSpace(line); len(line) > 0 {
			lines = append(lines, line)
		}
	}
	return lines
}

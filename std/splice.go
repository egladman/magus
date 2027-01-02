//go:build !wasm

package std

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/egladman/magus/internal/edit"
	splicev1alpha1 "github.com/egladman/magus/proto/gen/go/magus/splice/v1alpha1"
	"github.com/egladman/magus/types"
)

// Splice is the "splice" host module, the Buzz door to internal/edit
// and the template renderer. No method raises. A change constructor
// only describes: every refusal is a field of the plan. The calls
// that read or write the tree return failures in their Result.
var Splice = Module{
	Name: "splice",
	Doc:  "File changes as values: describe creations, replacements, removals, moves and symbol renames, fill code templates, then plan them under the lease, preview the diff and apply the plan.",
	Methods: []Method{
		{
			Name:    "create",
			Doc:     "A change creating path holding content, the whole body. path must not exist when planned, unless it already holds exactly content. opts is a CreateOptions: mode is regular or executable.",
			Args:    []Arg{{Name: "path"}, {Name: "content"}, {Name: "opts", Optional: true, Object: "CreateOptions"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceCreate,
		},
		{
			Name:    "create_from",
			Doc:     "A change creating path holding template rendered for it. plan renders the template and refuses a render problem, a path named twice and an output with no final newline. opts is a CreateOptions.",
			Args:    []Arg{{Name: "path"}, {Name: "template", Object: "Template"}, {Name: "opts", Optional: true, Object: "CreateOptions"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceTemplatedCreate,
		},
		{
			Name:    "replace",
			Doc:     "A change replacing old with new in path. opts is a ReplaceOptions: count is once (the default: old must occur exactly once) or every (at least once); syntax is literal (the default) or regex, where old is an RE2 pattern and new expands $1 and ${name}. With every, old inside an occurrence of new is not replaced, so `a -> ab` applies once.",
			Args:    []Arg{{Name: "path"}, {Name: "old"}, {Name: "new"}, {Name: "opts", Optional: true, Object: "ReplaceOptions"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceReplace,
		},
		{
			Name:    "replace_from",
			Doc:     "A change replacing the one occurrence of old in path with template rendered for path. plan renders the template and refuses a render problem.",
			Args:    []Arg{{Name: "path"}, {Name: "old"}, {Name: "template", Object: "Template"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceTemplatedReplace,
		},
		{
			Name:    "replace_across",
			Doc:     "A change replacing old with new in every file of paths that holds it. A file with no match is skipped; plan refuses only when nothing matched anywhere. opts is a ReplaceOptions, as replace reads it.",
			Args:    []Arg{{Name: "paths"}, {Name: "old"}, {Name: "new"}, {Name: "opts", Optional: true, Object: "ReplaceOptions"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceReplaceAcross,
		},
		{
			Name:    "remove",
			Doc:     "A change removing the file or directory at path. A directory goes only when the same plan removes or moves away every entry under it and removes each nested directory by name; otherwise plan refuses it with EditDirNotEmpty. An absent path is refused with EditPathMissing. opts is a RemoveOptions: allow_missing accepts an absent path as a change the tree holds; recursive is not built and plan refuses it.",
			Args:    []Arg{{Name: "path"}, {Name: "opts", Optional: true, Object: "RemoveOptions"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceRemove,
		},
		{
			Name:    "move",
			Doc:     "Move the file from path to the destination, keeping its mode. Edits in the same plan can name either path and match the original contents in either order.",
			Args:    []Arg{{Name: "path"}, {Name: "to"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceMove,
		},
		{
			Name:    "fix",
			Doc:     "One atomic change from a magus.splice/v1alpha1 Fix in ProtoJSON. Plan checks each relative path, sha256 digest, exact expected text and half-open range of one-based UTF-8 byte positions. Pass empty expected for insertion or empty replacement for deletion. Preview with diff and publish with apply under the lease.",
			Args:    []Arg{{Name: "json"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceFix,
		},
		{
			Name:    "rename",
			Doc:     "Rename a symbol by ID or unique name at its verified occurrences. Run at the workspace root. Missing or stale indexes, collisions and unverified sites refuse the plan.",
			Args:    []Arg{{Name: "symbol"}, {Name: "to"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceRename,
		},
		{
			Name:    "patch",
			Doc:     "A change applying a unified diff. Each file's hunks match by their context lines; line numbers are hints. Create, delete and rename headers are read.",
			Args:    []Arg{{Name: "diff"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SplicePatch,
		},
		{
			Name:    "json_patch",
			Doc:     "A change applying RFC 6902 operations to the JSON or YAML file at path, in order. Each ValueOp names its op, the JSON Pointer at as a list of tokens, fromAt for move and copy, and a value.",
			Args:    []Arg{{Name: "path"}, {Name: "ops", Object: "[ValueOp]"}},
			Returns: []Ret{{Object: "Change"}},
			Impl:    SpliceJSONPatch,
		},
		{
			Name:    "template",
			Doc:     "Read the template file at path and bind every interpolation to its value. values must name every interpolation and nothing else, and no value may be null. Reads through the fs read policy and writes nothing. The Result's error lists every problem in the file, one per line.",
			Args:    []Arg{{Name: "path"}, {Name: "values"}},
			Returns: []Ret{{Object: `result\Result::<Template>`}},
			Impl:    SpliceTemplate,
		},
		{
			Name:    "template_text",
			Doc:     "A template of static text, with no interpolation.",
			Args:    []Arg{{Name: "text"}},
			Returns: []Ret{{Object: "Template"}},
			Impl:    SpliceTemplateText,
		},
		{
			Name:    "template_value",
			Doc:     "A template of one interpolation, written with the named encoding. An int, a double or a bool is written in its string form, as !s writes it. expression names the interpolation in a refusal.",
			Args:    []Arg{{Name: "value"}, {Name: "encoding"}, {Name: "expression", Optional: true, Default: ""}},
			Returns: []Ret{{Object: "Template"}},
			Impl:    SpliceTemplateValue,
		},
		{
			Name:    "template_join",
			Doc:     "The templates in parts joined with sep between them. sep is static text, and sep \"\" is concatenation.",
			Args:    []Arg{{Name: "parts", Object: "[Template]"}, {Name: "sep"}},
			Returns: []Ret{{Object: "Template"}},
			Impl:    SpliceTemplateJoin,
		},
		{
			Name:    "render",
			Doc:     "The text template becomes as the file at path. path's extension picks the encodings through the workspace's spell languages; no file is read or written.",
			Args:    []Arg{{Name: "template", Object: "Template"}, {Name: "path"}},
			Returns: []Ret{{Object: `result\Result::<str>`}},
			Impl:    SpliceRender,
		},
		{
			Name:    "plan",
			Doc:     "Render every template, resolve the changes against the tree and grade every file under the lease, writing nothing. Paths resolve against the working directory as fs paths do. Refusals, and changes the tree already holds, are fields of the plan.",
			Args:    []Arg{{Name: "changes", Object: "[Change]"}},
			Returns: []Ret{{Object: "Plan"}},
			Impl:    SplicePlan,
		},
		{
			Name:    "diff",
			Doc:     "Render a plan as a unified diff. The Result carries the complete patch or the refusal. A created file diffs against nothing. opts is a DiffOptions: context is the unchanged lines around each hunk, 3 when null; paths limits the patch to those files.",
			Args:    []Arg{{Name: "plan", Object: "Plan"}, {Name: "opts", Optional: true, Object: "DiffOptions"}},
			Returns: []Ret{{Object: `result\Result::<str>`}},
			Impl:    SpliceDiff,
		},
		{
			Name:    "apply",
			Doc:     "Plan the changes again and publish each file. A refusal prevents publication. A write failure triggers restoration of preceding writes and the Result reports any restoration failure. A plan whose every change the tree holds succeeds and writes nothing. A failed apply also fails the magus buzz run, read or not, outside test blocks.",
			Args:    []Arg{{Name: "plan", Object: "Plan"}},
			Returns: []Ret{{Object: `result\Result::<Applied>`}},
			Impl:    SpliceApply,
		},
	},
}

// SpliceCreate is splice\create.
func SpliceCreate(_ context.Context, path, content string, opts types.CreateOptions) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeCreate, Path: path, New: content, Mode: opts.Mode}, nil
}

// SpliceTemplatedCreate is splice\createFrom.
func SpliceTemplatedCreate(_ context.Context, path string, t types.Template, opts types.CreateOptions) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeCreate, Path: path, Template: carried(t), Mode: opts.Mode}, nil
}

// SpliceReplace is splice\replace.
func SpliceReplace(_ context.Context, path, old, repl string, opts types.ReplaceOptions) (types.SpliceChange, error) {
	c := replacement(old, repl, opts)
	c.Path = path
	return c, nil
}

// SpliceTemplatedReplace is splice\replaceFrom.
func SpliceTemplatedReplace(_ context.Context, path, old string, t types.Template) (types.SpliceChange, error) {
	c := replacement(old, "", types.ReplaceOptions{})
	c.Path, c.Template = path, carried(t)
	return c, nil
}

// SpliceReplaceAcross is splice\replaceAcross.
func SpliceReplaceAcross(_ context.Context, paths []string, old, repl string, opts types.ReplaceOptions) (types.SpliceChange, error) {
	c := replacement(old, repl, opts)
	c.Paths = paths
	return c, nil
}

// replacement fills the defaults ReplaceOptions leaves unset. A value
// outside either enum is kept for plan to refuse.
func replacement(old, repl string, opts types.ReplaceOptions) types.SpliceChange {
	c := types.SpliceChange{Kind: types.ChangeReplace, Old: old, New: repl, Count: opts.Count, Syntax: opts.Syntax}
	if c.Count == "" {
		c.Count = types.ReplaceOnce
	}
	if c.Syntax == "" {
		c.Syntax = types.MatchLiteral
	}
	return c
}

// SpliceRemove is splice\remove.
func SpliceRemove(_ context.Context, path string, opts types.RemoveOptions) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeRemove, Path: path, Recursive: opts.Recursive, AllowMissing: opts.AllowMissing}, nil
}

// SpliceMove is splice\move.
func SpliceMove(_ context.Context, path, to string) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeMove, Path: path, To: to}, nil
}

// SpliceFix is splice\fix. As with a patch, only planning interprets the payload.
func SpliceFix(_ context.Context, json string) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeFix, FixJSON: json}, nil
}

// fixSites derives the paths from the proposal on every plan, including
// apply. No caller-supplied list of paths can exempt a site from policy.
func fixSites(ctx context.Context, root, payload string) ([]edit.Site, error) {
	var fix splicev1alpha1.Fix
	if err := protojson.Unmarshal([]byte(payload), &fix); err != nil {
		return nil, fmt.Errorf("decode fix: %w", err)
	}
	if fix.ApiVersion != "magus.splice/v1alpha1" {
		return nil, fmt.Errorf("unsupported fix api_version %q", fix.ApiVersion)
	}
	if len(fix.Edits) == 0 {
		return nil, errors.New("a fix needs at least one edit")
	}
	sites := make([]edit.Site, 0, len(fix.Edits))
	for i, e := range fix.Edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !fs.ValidPath(e.Path) || e.Path == "." || strings.ContainsAny(e.Path, "\\:\x00\r\n") || !filepath.IsLocal(e.Path) {
			return nil, fmt.Errorf("fix edit %d: expected a workspace-relative slash path, got %q", i+1, e.Path)
		}
		if e.Digest == "" || e.Start == nil || e.End == nil || e.Expected == nil || e.Replacement == nil {
			return nil, fmt.Errorf("fix edit %d in %s requires digest, start, end, expected and replacement", i+1, e.Path)
		}
		if *e.Expected == "" && *e.Replacement == "" {
			return nil, fmt.Errorf("fix edit %d in %s has no text to replace or insert", i+1, e.Path)
		}
		if err := checkRead(ctx, filepath.Join(root, filepath.FromSlash(e.Path))); err != nil {
			return nil, fmt.Errorf("fix edit %d in %s: %w", i+1, e.Path, err)
		}
		sites = append(sites, edit.Site{
			Path: e.Path, Digest: e.Digest,
			Start: types.EditPosition{Line: int(e.Start.Line), Column: int(e.Start.Column)},
			End:   types.EditPosition{Line: int(e.End.Line), Column: int(e.End.Column)},
			Old:   *e.Expected, New: *e.Replacement,
		})
	}
	return sites, nil
}

// SplicePatch is splice\patch.
func SplicePatch(_ context.Context, diff string) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangePatch, Diff: diff}, nil
}

// SpliceJSONPatch is splice\jsonPatch.
func SpliceJSONPatch(_ context.Context, path string, ops []types.ValueOp) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeJSONPatch, Path: path, Ops: ops}, nil
}

// editRun is one expansion and resolution of a plan's changes.
type editRun struct {
	root      string
	expansion edit.Expansion
	plan      *edit.Plan
	refused   []types.Refusal
}

// planEdits expands changes against the working directory and
// resolves them with opts. A path the read policy denies is
// refused before anything reads it.
func planEdits(ctx context.Context, changes []types.SpliceChange, opts func(string, []types.Move) []edit.Option) editRun {
	root, err := EffectiveCurrentWorkingDirectory(ctx)
	if err != nil {
		return editRun{plan: edit.Resolve("", edit.Request{}), refused: []types.Refusal{
			{Reason: fmt.Sprintf("no working directory to resolve paths against: %v", err)}}}
	}
	var denied []types.Refusal
	var fixes []edit.Site
	var renamed []edit.Site
	destinations := make(renameDestinations)
	readable := make([]types.SpliceChange, 0, len(changes))
	for _, c := range changes {
		if err := ctx.Err(); err != nil {
			return editRun{refused: []types.Refusal{{Path: c.Path, Reason: err.Error()}}}
		}
		if c.Kind == types.ChangeFix {
			sites, err := fixSites(ctx, root, c.FixJSON)
			if err != nil {
				denied = append(denied, types.Refusal{Reason: err.Error()})
				continue
			}
			fixes = append(fixes, sites...)
			continue
		}
		if c.Kind == types.ChangeRename {
			sites, refused := destinations.renameSites(ctx, root, c.Symbol, c.To)
			if len(refused) > 0 {
				denied = append(denied, refused...)
			} else {
				renamed = append(renamed, sites...)
			}
			continue
		}
		if refusal, ok := unreadable(ctx, root, c); ok {
			denied = append(denied, refusal)
			continue
		}
		readable = append(readable, c)
	}
	tree := edit.Tree{
		Committed: committedFiles(ctx, root),
		Tracked:   trackedFiles(ctx, root),
		Removable: func(rel string) string { return removable(ctx, root, rel) },
	}
	var x edit.Expansion
	if len(readable) > 0 || len(changes) == 0 {
		x = edit.Expand(ctx, root, readable, tree)
	}
	x.Sites = append(x.Sites, fixes...)
	x.Sites = append(x.Sites, renamed...)
	req := edit.Request{Sites: x.Sites, Creates: x.Creates, Removes: x.Removes, RemovesDirs: x.RemovesDirs, Moves: x.Moves, Kept: x.Kept}
	p := edit.Resolve(root, req, opts(root, x.Moves)...)
	return editRun{root: root, expansion: x, plan: p, refused: slices.Concat(denied, x.Refused, p.Refused())}
}

// unreadable is the read policy's refusal of the first path c names
// that it denies.
func unreadable(ctx context.Context, root string, c types.SpliceChange) (types.Refusal, bool) {
	for _, p := range append([]string{c.Path, c.To}, c.Paths...) {
		if p == "" || filepath.IsAbs(p) {
			continue
		}
		if err := checkRead(ctx, filepath.Join(root, filepath.FromSlash(p))); err != nil {
			return types.Refusal{Path: p, Reason: err.Error()}, true
		}
	}
	return types.Refusal{}, false
}

// committedFiles reads files under root at the committed revision
// of the repository holding root, or is nil outside one.
func committedFiles(ctx context.Context, root string) edit.CommittedFile {
	drv, _, err := resolveVCSAt(ctx, root)
	if err != nil {
		return func(string) (string, error) { return "", fmt.Errorf("resolve the VCS holding %s: %w", root, err) }
	}
	if drv == nil {
		return nil
	}
	return func(rel string) (string, error) {
		top, err := drv.Root(ctx, root)
		if err != nil {
			return "", err
		}
		// A driver's paths are relative to the real top level, and
		// root may reach it through a symlink.
		realTop, err := filepath.EvalSymlinks(top)
		if err != nil {
			return "", err
		}
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			return "", err
		}
		path, err := filepath.Rel(realTop, filepath.Join(realRoot, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		return drv.ReadRevisionFile(ctx, top, "", filepath.ToSlash(path))
	}
}

// leaseGrade runs the sandbox write check, then the edit judge on an
// existing file. Resolving grades a preview and spends nothing. Apply
// grades again under ctx once every check passes, spending what the
// write uses, such as a lease entry.
func leaseGrade(ctx context.Context, written map[string][]byte) func(string, []types.Move) []edit.Option {
	preview := context.WithValue(ctx, editPreviewKey{}, true)
	return func(root string, moves []types.Move) []edit.Option {
		sources := make(map[string]bool, len(moves))
		dests := make(map[string]string, len(moves))
		for _, m := range moves {
			sources[m.From], dests[m.To] = true, m.From
		}
		grade := func(ctx context.Context) func(rel string, before, after []byte) (string, string) {
			return func(rel string, before, after []byte) (string, string) {
				abs := filepath.Join(root, filepath.FromSlash(rel))
				if err := checkWrite(ctx, abs); err != nil {
					return "", err.Error()
				}
				// A moved source is removed, so only its name is graded. The destination
				// is graded on its final contents, including any edits.
				_, judged := EditJudgeFromContext(ctx)
				moving := judged && types.ActiveDispatchFromContext(ctx) == nil
				if moving && sources[rel] && after == nil {
					if err := checkNamespaceEdit(WithRemoval(ctx), abs); err != nil {
						return "", err.Error()
					}
					return "", ""
				}
				judging := ctx
				if from, ok := dests[rel]; moving && ok && before == nil {
					if err := checkNamespaceEdit(ctx, abs); err != nil {
						return "", err.Error()
					}
					// Only a destination holding its source's bytes is a rename; any other
					// content is new text and meets the judge as such.
					source := filepath.Join(root, filepath.FromSlash(from))
					if held, err := os.ReadFile(source); err == nil && bytes.Equal(held, after) {
						judging = WithMoveSource(ctx, source)
					}
				}
				if after == nil {
					judging = WithRemoval(judging)
				}
				if err := checkEdit(judging, abs, replacing(after)); err != nil {
					return "", err.Error()
				}
				return "", ""
			}
		}
		graded := grade(preview)
		observed := func(rel string, before, after []byte) (string, string) {
			written[rel] = after
			return graded(rel, before, after)
		}
		return []edit.Option{edit.WithGrade(observed), edit.WithSpend(grade(ctx))}
	}
}

// SplicePlan is splice\plan. Every outcome, a refusal included, is
// the returned plan, and the plan carries each templated change as
// the text it rendered to.
func SplicePlan(ctx context.Context, changes []types.SpliceChange) (types.Plan, error) {
	rendered, refused := renderTemplates(ctx, changes)
	if len(refused) == 0 {
		return planLiteralChanges(ctx, rendered), nil
	}
	if len(rendered) > 0 {
		refused = append(refused, planLiteralChanges(ctx, rendered).Refused...)
	}
	return refusedPlan(rendered, refused), nil
}

func resolveFileChanges(ctx context.Context, changes []types.SpliceChange) types.Plan {
	written := map[string][]byte{}
	run := planEdits(ctx, changes, leaseGrade(ctx, written))
	if len(run.refused) == 0 {
		run.refused = brokenLoads(run, written)
	}
	out := types.Plan{
		Changes: changes,
		Files:   []types.EditedFile{},
		Spans:   []types.EditSpan{},
		Already: run.expansion.Already,
		Refused: run.refused,
	}
	if len(run.refused) > 0 {
		return out
	}
	out.Digest = run.plan.Digest()
	out.Files = run.plan.Files()
	if spans := run.plan.Spans(); spans != nil {
		out.Spans = spans
	}
	out.MakesDirs = run.plan.MakesDirs()
	out.Moves = run.plan.Moves()
	for _, f := range out.Files {
		if f.DigestAfter == "" {
			out.Removes = append(out.Removes, f.Path)
		}
	}
	out.RemovesDirs = run.plan.RemovesDirs()
	out.Kept = run.plan.Kept()
	out.NothingToDo = len(out.Files) == 0 && len(out.RemovesDirs) == 0
	return out
}

// SpliceApply is splice\apply. The error it returns is always nil: a
// failure is the Result's.
func SpliceApply(ctx context.Context, plan types.Plan) (types.Result[types.Applied], error) {
	return applyPlan(ctx, plan), nil
}

func applyPlan(ctx context.Context, plan types.Plan) types.Result[types.Applied] {
	if len(plan.Refused) > 0 {
		return types.Fail[types.Applied](editRefused(plan.Refused))
	}
	written := map[string][]byte{}
	run := planEdits(ctx, plan.Changes, leaseGrade(ctx, written))
	if len(run.refused) == 0 {
		run.refused = brokenLoads(run, written)
	}
	if len(run.refused) > 0 {
		return types.Fail[types.Applied](editRefused(run.refused))
	}
	applied := types.Applied{Written: []types.EditedFile{}, Already: len(run.expansion.Already)}
	if len(run.plan.Files()) == 0 && len(run.plan.RemovesDirs()) == 0 {
		// The tree holds every change, so a plan made before it did
		// is done rather than stale.
		applied.NothingToDo = true
		return types.Ok(applied)
	}
	if now := run.plan.Digest(); now != plan.Digest {
		return types.Fail[types.Applied](editRefused([]types.Refusal{{Reason: fmt.Sprintf(
			"the tree changed since the plan was made (digest %s, now %s): plan again", plan.Digest, now)}}))
	}
	if err := run.plan.Apply(); err != nil {
		if errors.Is(err, edit.ErrRefused) {
			return types.Fail[types.Applied](editRefused(run.plan.Refused()))
		}
		return types.Fail[types.Applied](types.Diagnostic{Message: err.Error()})
	}
	applied.Written = run.plan.Files()
	return types.Ok(applied)
}

// brokenLoads refuses a plan taking away a file a load file still
// imports. Applied, it leaves a workspace splice cannot load, so
// nothing could undo it. written is nil for a removal.
func brokenLoads(run editRun, written map[string][]byte) []types.Refusal {
	var removes []string
	for rel, after := range written {
		if after == nil {
			removes = append(removes, rel)
		}
	}
	return edit.LoadRefusals(run.root, run.plan.Moves(), removes, written)
}

// editRefused joins refused into one diagnostic. Its code is the code
// every refusal shares, so a caller catches it by name, and
// EditPlanRefused when they share none.
func editRefused(refused []types.Refusal) types.Diagnostic {
	lines := make([]string, len(refused))
	shared := ""
	for i, r := range refused {
		lines[i] = edit.FormatRefusal(r)
		switch {
		case i == 0:
			shared = r.Code
		case r.Code != shared:
			shared = ""
		}
	}
	code := types.EditPlanRefused
	if shared != "" {
		code = types.DiagnosticCode(shared)
	}
	return types.Diagnostic{
		Code:    string(code),
		Message: strings.Join(lines, "\n"),
		URL:     types.CodeURL(code),
		Hint:    "fix each refusal, then plan again: nothing was written",
	}
}

// spliceLines preserves CRLF and marks a missing final LF so a preview
// can show a change to line endings alone.
func spliceLines(body []byte) []string {
	lines := splitDiffLines(string(body))
	if len(body) > 0 && body[len(body)-1] != '\n' {
		lines[len(lines)-1] += "\n\\ No newline at end of file\n"
	}
	return lines
}

// SpliceDiff is splice\diff. It renders the tree as it reads now, so
// a file changed since the plan diffs as it would be written.
func SpliceDiff(ctx context.Context, plan types.Plan, opts types.DiffOptions) (types.Result[string], error) {
	if len(plan.Refused) > 0 {
		return types.Fail[string](editRefused(plan.Refused)), nil
	}
	if len(opts.Paths) > 0 {
		// TODO: not built. The preview becomes a summary, with the full
		// patch of each path named here.
		return types.Fail[string](editRefused([]types.Refusal{{
			Path: opts.Paths[0], Reason: "DiffOptions.paths is not built yet; leave paths unset to diff every file"}})), nil
	}
	contextLines := 3
	if opts.Context != nil {
		contextLines = *opts.Context
	}
	type contents struct{ before, after []byte }
	seen := map[string]contents{}
	capture := func(string, []types.Move) []edit.Option {
		return []edit.Option{edit.WithGrade(func(rel string, before, after []byte) (string, string) {
			seen[rel] = contents{before, after}
			return "", ""
		})}
	}
	run := planEdits(ctx, plan.Changes, capture)
	if len(run.refused) > 0 {
		return types.Fail[string](editRefused(run.refused)), nil
	}
	var b strings.Builder
	for _, m := range run.plan.Moves() {
		fmt.Fprintf(&b, "rename from %s\nrename to %s\n", m.From, m.To)
		before, after := seen[m.From].before, seen[m.To].after
		if !bytes.Equal(before, after) {
			patch, err := DiffUnified(ctx, string(before), string(after), m.From, m.To, contextLines)
			if err != nil {
				return types.Fail[string](types.Diagnostic{Message: fmt.Sprintf("%s: no diff: %v", m.To, err)}), nil
			}
			b.WriteString(patch)
		}
		delete(seen, m.From)
		delete(seen, m.To)
	}
	for _, rel := range slices.Sorted(maps.Keys(seen)) {
		c := seen[rel]
		patch, err := unifiedDiff(spliceLines(c.before), spliceLines(c.after), rel, "edited", contextLines)
		if err != nil {
			return types.Fail[string](types.Diagnostic{Message: fmt.Sprintf("%s: no diff: %v", rel, err)}), nil
		}
		b.WriteString(patch)
	}
	return types.Ok(b.String()), nil
}

// removable says why splice may not remove rel under root, or ""
// when it may.
//
// TODO: not built. A file may go when version control holds its
// bytes or this job's write journal shows the job made them: tracked
// and clean; tracked with changes the job's lease wrote; untracked
// and written by this job; ignored and a declared output of a
// target. Anything else is refused, naming why. Until then it refuses
// every file, so a caller built before it removes nothing.
func removable(_ context.Context, _, rel string) string {
	return fmt.Sprintf("%s: removal safety is not built yet; plan one splice\\remove per file", rel)
}

// trackedFiles lists the files the version control holding root
// tracks under a workspace-relative dir.
//
// TODO: not built. It reads the VCS index under dir, so a recursive
// removal never walks untracked files.
func trackedFiles(_ context.Context, _ string) func(dir string) ([]string, error) {
	return func(dir string) ([]string, error) {
		return nil, fmt.Errorf("%s: listing tracked files is not built yet, so plan one splice\\remove per file", dir)
	}
}

// Command magus-spelldocs generates Markdown reference documentation for every
// built-in spell in the internal/spell registry. It mirrors cmd/magus-docs: walk
// the registry, emit one page per spell to docs/spells/<name>.md (injecting a
// per-op example from spells/examples/<name>/<op>.buzz), and refresh the
// built-in-spell table on the /spells/ landing (docs/spells.md) between its marker
// comments.
//
//	go run ./cmd/magus-spelldocs -out ./docs/spells
//
// The output under docs/spells is committed; re-run this (via `magus run
// content-generate docs`) after changing a spell. Spell examples are marked runnable as
// dry-run (<!-- magus-run-recorder -->): the playground's recorder (Eval + WithTracer)
// records the tool invocations a target would trigger instead of executing them,
// so a reader sees the plan without the toolchain installed.
package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/clikit/command"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"

	"github.com/egladman/magus/internal/docs"
	"github.com/egladman/magus/internal/render/md"
	"github.com/egladman/magus/internal/spell"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/patch"
	"github.com/egladman/magus/spells"
)

// spellInfo is the authored, editorial metadata for a built-in spell (purpose,
// intro, tags, source directory) that isn't derivable from the Descriptor. The
// ops table and per-op detail are generated; this only supplies the prose.
type spellInfo struct {
	dir         string   // source directory under spells/ (e.g. "golang" for the "go" spell)
	language    string   // human language/toolchain label, or "" for language-agnostic tools
	description string   // one-sentence frontmatter description
	intro       string   // one-paragraph page intro
	tags        []string // extra frontmatter tags (name + "spell" are always added)
}

// spellMeta is the authored metadata keyed by runtime spell name (Descriptor.Name).
// Every built-in must have an entry; main() exits non-zero on a spell with no
// entry, so a newly added spell can't ship an unlabeled page.
var spellMeta = map[string]spellInfo{
	"buzz": {
		dir: "buzz", language: "Buzz",
		description: "Buzz language identity and symbol index: the .buzz extension, the comment and string syntax magus reads source with, and scip-buzz.",
		intro:       "The `buzz` spell declares what a Buzz file IS and how to index it. It is what lets the knowledge graph tell code from a comment or a string in a `.buzz` source, and what binds the extension to its project. Its one op, `scip-buzz`, builds the project's Buzz symbol index beside any other index the project has, so `magus refs` and renames reach Buzz. Running Buzz needs no spell: `magus buzz -t <file>` executes a file's in-file `test` blocks through magus's own embedded engine.",
		tags:        []string{"buzz", "language"},
	},
	"go": {
		dir: "golang", language: "Go",
		description: "Go toolchain spell: build, test, vet, fmt, mod-tidy, golangci-lint, and govulncheck as magus ops.",
		intro:       "The `go` spell wires the Go toolchain into a magusfile: each op forks a `go` (or `gofmt`) subcommand directly, with no shell. Lint and vulnerability scanning run as `go tool` invocations so they resolve from the module's tool block rather than PATH.",
		tags:        []string{"go", "golang", "build", "test", "lint"},
	},
	"rust": {
		dir: "rust", language: "Rust",
		description: "Rust toolchain spell: cargo build, test, clippy, fmt, and clean as magus ops.",
		intro:       "The `rust` spell wires Cargo into a magusfile. Each op forks a `cargo` subcommand directly; `cargo-build` builds in release mode and `cargo-clippy` denies warnings, matching a CI-gating default.",
		tags:        []string{"rust", "cargo", "build", "test"},
	},
	"typescript": {
		dir: "typescript", language: "TypeScript",
		description: "TypeScript toolchain spell: tsc, eslint, prettier, and vitest run through the project package manager.",
		intro:       "The `typescript` spell wires a TypeScript project's tooling into a magusfile, forking each tool through the project package manager (`pnpm exec`). Each check is its own op; compose them into your own targets, such as `lint` over `tsc` and `eslint`.",
		tags:        []string{"typescript", "node", "eslint", "vitest"},
	},
	"python": {
		dir: "python", language: "Python",
		description: "Python toolchain spell: pytest, ruff check/format, and uv build/clean as magus ops.",
		intro:       "The `python` spell wires a Python project's tooling into a magusfile through `uv`. Tests, linting (ruff), and formatting run as `uv run` subcommands so they resolve from the project's locked environment.",
		tags:        []string{"python", "uv", "pytest", "ruff"},
	},
	"markdown": {
		dir: "markdown", language: "Markdown",
		description: "Markdown docs spell: markdownlint and dprint for linting and formatting prose.",
		intro:       "The `markdown` spell declares the Markdown language (`.md` and `.markdown`, with the HTML comment) and lints and formats it. `markdownlint` enforces style, and `dprint` checks formatting; the `rw` charm turns the check into an in-place rewrite. Markdown has no identifier or string literal, so the spell declares no encodings and a template for a `.md` file uses `raw` and `block`.",
		tags:        []string{"markdown", "docs", "lint"},
	},
	"json": {
		dir: "json", language: "JSON",
		description: "JSON spell: the .json language and the ident and string encodings splice writes it with.",
		intro:       "The `json` spell declares the JSON language and runs no tool. It holds the ident and string encodings `splice` uses for `.json` files; a member name is a quoted identifier.",
		tags:        []string{"json", "language", "splice"},
	},
	"toml": {
		dir: "toml", language: "TOML",
		description: "TOML spell: the .toml language and the ident and string encodings splice writes it with.",
		intro:       "The `toml` spell declares the TOML language and runs no tool. It holds the ident and string encodings `splice` uses for `.toml` files; an ident is a bare key and a string is a basic string.",
		tags:        []string{"toml", "language", "splice"},
	},
	"yaml": {
		dir: "yaml", language: "YAML",
		description: "YAML spell: the .yaml and .yml language and the ident and string encodings splice writes it with.",
		intro:       "The `yaml` spell declares the YAML language and runs no tool. It holds the ident and string encodings `splice` uses for `.yaml` and `.yml` files; an ident is a plain-scalar key that avoids words a reader would take as another type, and a string is double-quoted.",
		tags:        []string{"yaml", "language", "splice"},
	},
	"latex": {
		dir: "latex", language: "LaTeX",
		description: "LaTeX spell: tectonic builds the PDF, chktex lints, and latexindent formats.",
		intro:       "The `latex` spell builds a LaTeX project to a PDF with `tectonic`, lints it with `chktex`, and formats it with `latexindent`; the `rw` charm turns the format check into an in-place rewrite. The first build on a machine fetches the TeX bundle its `Tectonic.toml` names over the network, and later builds run from tectonic's cache. mise pins tectonic and latexindent; chktex has no mise backend and no Homebrew formula, so install it from a TeX distribution. chktex exits 2 on any warning, so `lint` fails on one.",
		tags:        []string{"latex", "tex", "pdf", "lint"},
	},
	"podman": {
		dir: "podman", language: "OCI containers",
		description: "Podman spell: image build, push, manifest assembly, and run for the podman runtime.",
		intro:       "The `podman` spell forks the `podman` CLI. It is separate from `docker` rather than a bin substitution because podman has no `buildx`: multi-platform images are `podman build --platform` plus `podman manifest`, so the two runtimes need different ops rather than the same ops with a different binary.",
		tags:        []string{"podman", "container", "image", "oci", "buildah"},
	},
	"docker": {
		dir: "docker", language: "Docker",
		description: "Docker spell: image build, build-check, buildx, and hadolint Dockerfile linting.",
		intro:       "The `docker` spell forks the `docker` CLI (and `hadolint`) to build images and lint Dockerfiles. `docker-build-check` runs the builder's `--check` preflight without producing an image.",
		tags:        []string{"docker", "container", "image", "hadolint"},
	},
	"buf": {
		dir: "buf", language: "Protobuf",
		description: "Buf spell: protobuf build, lint, format, and code generation.",
		intro:       "The `buf` spell forks the `buf` CLI to build, lint, format, and generate from Protobuf sources. It declares no outputs of its own: the target that runs `buf-generate` declares where buf writes.",
		tags:        []string{"protobuf", "buf", "codegen", "lint"},
	},
	"cosign": {
		dir: "cosign", language: "",
		description: "Cosign spell: keyless sign, attest, and verify for container artifacts.",
		intro:       "The `cosign` spell forks the Sigstore `cosign` CLI to sign, attest, and verify artifacts. Signing and attestation pass `--yes` for non-interactive (CI) use.",
		tags:        []string{"cosign", "sigstore", "signing", "supply-chain"},
	},
	"bash": {
		dir: "bash", language: "Shell",
		description: "Bash spell: shellcheck linting for shell scripts.",
		intro:       "The `bash` spell lints shell scripts. Its single op finds every `.sh`/`.bash` file and runs `shellcheck` over the set.",
		tags:        []string{"bash", "shell", "shellcheck", "lint"},
	},
}

// spellOptsSource is the file whose spellOptionsFromBuzz parses each op options-map key.
const spellOptsSource = "internal/interp/bindings/spell_object.go"

// spellsDir is the path to the repo's spells/ directory, relative to the caller's
// cwd. It is explicit (the -spells flag) rather than discovered by walking up to a
// module root: the caller knows where spells live in its own context and says so,
// which keeps resolution contextual instead of imposing a global root.
var spellsDir = "spells"

func main() {
	var outDir string
	command.Main(command.Command{
		Name:  "magus-spelldocs",
		Short: "Render a page per built-in spell and the spell list on its concept page.",
		Flags: []command.Flag{
			{Name: "out", Kind: command.String, Default: "docs/spells", Doc: "output directory for spell docs", Target: &outDir},
			{Name: "spells", Kind: command.String, Default: "spells", Doc: "path to the repo's spells/ directory, relative to cwd", Target: &spellsDir},
		},
		Run: func(_ context.Context, inv command.Invocation) error {
			return write(outDir, inv.Stderr)
		},
	})
}

func write(outDir string, log io.Writer) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}

	builtins := spell.Builtins()
	names := make([]string, 0, len(builtins))
	for name := range builtins {
		if _, ok := spellMeta[name]; !ok {
			return fmt.Errorf("built-in spell %q has no spellMeta entry, so add one", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		d := builtins[name]
		if err := os.WriteFile(filepath.Join(outDir, name+".md"), []byte(renderSpell(d)), 0o644); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	// Renaming a spell used to leave its page behind, because this walked the registry
	// and only ever wrote. `ts` became `typescript` (with py/rs/md) and the four stale
	// pages stayed committed and still linked, so nothing looked wrong until a
	// `magus clean docs` swept them (they are declared outputs) and the site's link
	// gate then failed on pages every checkout still had. Prune here so the rename in
	// the registry is the only edit a rename needs.
	if err := pruneUnregistered(outDir, names); err != nil {
		return err
	}
	// The at-a-glance list of all spells lives on the concept page (docs/spells.md,
	// the /spells/ landing) rather than a separate index, so /spells/ both explains
	// what a spell is and lists every one. Injected between markers so it stays
	// generated (drift-gated), not hand-maintained. docs/spells.md is the sibling
	// of the per-spell output dir.
	spellsMd := filepath.Join(filepath.Dir(outDir), "spells.md")
	if err := injectSpellList(spellsMd, builtins, names); err != nil {
		return fmt.Errorf("inject spell list: %w", err)
	}

	fmt.Fprintf(log, "magus-spelldocs: wrote %d spell docs to %s\n", len(names), outDir)
	return nil
}

// resolvedArgv renders the argv a target forks on a no-args invocation, the one this
// page documents, as a command a reader can paste into a POSIX shell
// (`uv run pytest -m '(not integration) and (not e2e)'`). spell.BareArgs assembles it
// as the runner does. A bare $NAME token stays unquoted: the runner substitutes it,
// and a shell reads it as the same variable. A NeedsArgs op has no runnable bare form,
// so it ends in the <args> placeholder for the caller's part. Empty for a marker op
// with no command (an opaque spell's aggregate target).
func resolvedArgv(op spells.Op) string {
	if op.Bin == "" {
		return ""
	}
	argv := slices.Concat([]string{op.Bin}, spell.BareArgs(op.Command, op.Args))
	words := make([]string, 0, len(argv)+1)
	for _, a := range argv {
		words = append(words, shellWord(a))
	}
	if op.NeedsArgs != "" {
		words = append(words, "<args>")
	}
	return strings.Join(words, " ")
}

// runnerRef matches a token that is one bare $NAME, which the runner substitutes.
var runnerRef = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`)

// shellWord is a as one POSIX shell word. A copy of internal/job's shellQuote, which
// is unexported in a package this generator has no other reason to import.
func shellWord(a string) string {
	if runnerRef.MatchString(a) {
		return a
	}
	if a != "" && strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@:,=") == "" {
		return a
	}
	return fmt.Sprintf("'%s'", strings.ReplaceAll(a, "'", `'\''`))
}

// pruneUnregistered removes page files in dir that no spell in keep claims, so a
// renamed or deleted spell cannot leave a reachable page behind. It removes only *.md,
// and dir is content-generate's declared output rather than a place anything is
// authored by hand, so there is nothing else there to lose.
func pruneUnregistered(dir string, keep []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}
		if slices.Contains(keep, strings.TrimSuffix(name, ".md")) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("prune %s: %w", name, err)
		}
	}
	return nil
}

func renderSpell(d spells.Descriptor) string {
	meta := spellMeta[d.Name]
	var b strings.Builder

	tags := append([]string{d.Name, "spell"}, meta.tags...)
	tags = append(tags, "tools")
	docs.WriteFrontmatter(&b, docs.Frontmatter{
		Title:         d.Name + " spell",
		Description:   meta.description,
		GeneratedFrom: fmt.Sprintf("spells/%s/spell.buzz", meta.dir),
		Tags:          dedupe(tags),
	})

	fmt.Fprintf(&b, "# %s\n\n", d.Name)
	fmt.Fprintf(&b, "%s\n\n", meta.intro)

	// Facts derivable from the Descriptor, as a short definition list.
	fmt.Fprintf(&b, "**Runtime name:** `%s` (source `spells/%s/`)\n\n", d.Name, meta.dir)
	// A tool declared only with an observe probe (scip-buzz) keys its own op and has no
	// version probe, so a spell whose tools are all observed still reads as none.
	probed := false
	for _, name := range slices.Sorted(maps.Keys(d.Tools)) {
		t := d.Tools[name]
		if t.Probe.Bin == "" {
			continue
		}
		probed = true
		fmt.Fprintf(&b, "**Version probe (%s):** `%s`\n\n", name, strings.Join(append([]string{t.Probe.Bin}, t.Probe.Args...), " "))
	}
	if !probed {
		fmt.Fprintf(&b, "**Version probe:** none\n\n")
	}
	if len(d.Provides) > 0 {
		fmt.Fprintf(&b, "**Provides:** %s\n\n", codeList(d.Provides))
	}
	if d.Opaque {
		fmt.Fprintf(&b, "**Opaque:** yes (its outputs are not enumerable, so magus treats the whole workspace as the cache input).\n\n")
	}

	opDocs := parseOpDocs(meta.dir)
	if op := d.SymbolIndexer.OpName(); op != "" && op != spells.DefaultSymbolIndexOp {
		if doc, ok := opDocs[spells.DefaultSymbolIndexOp]; ok {
			opDocs[op] = doc
			delete(opDocs, spells.DefaultSymbolIndexOp)
		}
	}
	ops := d.OpNames()

	writeArgsSection(&b, d.Name)

	// Per-op detail sections (each op is its own h2, so they land in the page TOC).
	for _, name := range ops {
		op := d.Ops[name]
		fmt.Fprintf(&b, "## %s\n\n", name)
		if doc := opDocs[name]; doc != "" {
			fmt.Fprintf(&b, "%s\n\n", doc)
		}
		if cmd := resolvedArgv(op); cmd != "" {
			fmt.Fprintf(&b, "**Command:** `%s`\n\n", cmd)
		} else {
			fmt.Fprintf(&b, "**Command:** none; this op composes the spell's other ops (see the intro).\n\n")
		}
		// Each charm gets its own subheading (### <name>) with a plain-English
		// summary of what it does to the argv, then a collapsible block with the
		// exact JSON Patch for readers who want the raw notation.
		for _, cn := range sortedCharmNames(op.Charms) {
			charm := op.Charms[cn]
			fmt.Fprintf(&b, "### %s\n\n", cn)
			fmt.Fprintf(&b, "%s\n\n", describeCharm(charm, op.Args))
			fmt.Fprintln(&b, "<details class=\"charm-patch\">")
			fmt.Fprintln(&b, "<summary>JSON Patch</summary>")
			fmt.Fprintln(&b)
			fmt.Fprintln(&b, "```json")
			fmt.Fprintln(&b, charmPatchJSON(charm))
			fmt.Fprintln(&b, "```")
			fmt.Fprintln(&b)
			fmt.Fprintln(&b, "</details>")
			fmt.Fprintln(&b)
		}
		if ex := readExample(d.Name, name); ex != "" {
			fmt.Fprintln(&b, "### Example")
			fmt.Fprintln(&b)
			// The recorder marker turns this block into a Run button that dry-runs
			// the example under the playground's recording host (see
			// dry.Eval + WithTracer), tracing the ops the target would
			// fork rather than executing them.
			fmt.Fprintln(&b, "<!-- magus-run-recorder -->")
			fmt.Fprintln(&b, "```buzz")
			b.WriteString(ex)
			if !strings.HasSuffix(ex, "\n") {
				b.WriteByte('\n')
			}
			fmt.Fprintln(&b, "```")
			fmt.Fprintln(&b)
		}
	}

	return b.String()
}

// writeArgsSection emits the "Passing arguments to ops" reference: the options
// map every op invocation accepts, keyed by type. invoker is the binding a caller
// writes before the op index: a spell's own name on its page (`go["<op>"]`), or
// the generic `spell` on the index. One helper keeps the per-spell pages and the
// index identical, mirroring the real contract in
// internal/interp/bindings.spellOptionsFromBuzz.
func writeArgsSection(b *strings.Builder, invoker string) {
	// src links each key to spell_object.go, where it is parsed. The file and not the line:
	// a line anchor would rewrite these committed docs whenever the parse moved.
	src := fmt.Sprintf("[source](%s)", docs.SourceURL(spellOptsSource))
	fmt.Fprintf(b, "## Passing arguments to ops\n\n")
	fmt.Fprintf(b, "Every op is invoked as `%s[\"<op>\"](ctx, opts?)`. The first argument is the target's context, which is what carries the execution environment; the optional options map shapes the command itself:\n\n", invoker)
	b.WriteString(md.Table([]string{"Key", "Type", "Description", "Source"}, nil, [][]string{
		{md.Code("args"), md.Code("[str]"), fmt.Sprintf("Extra arguments appended to the resolved command, replacing any trailing defaults the op declares (go-test's `./...`), so passing args also states the scope. Omit it and a bare `%s[\"<op>\"]()` keeps the defaults and forwards `magus run <target> -- <extra>` to the tool automatically; pass it to set the arguments explicitly, which replaces that passthrough. To keep the passthrough too, append the target's own `args` parameter: `{\"args\": [\"-race\", \"./...\"] + args}`.", invoker), src},
		{md.Code("stdin"), md.Code("str"), "Data written to the command's standard input.", src},
	}))
	fmt.Fprintln(b)
	fmt.Fprintf(b, "Working directory and environment are NOT options: they ride the context, as `%s[\"<op>\"](ctx.withCwd(\"sub\"))` and `%s[\"<op>\"](ctx.withEnv({\"CGO_ENABLED\": \"0\"}))`. Only the context reaches the cache key, so an option-table cwd or env would change what the tool did while the key said otherwise; passing either as an option is an error.\n\n", invoker, invoker)
	fmt.Fprintf(b, "Charms (the `:charm` suffix, e.g. `magus run test:rw`) are orthogonal: they patch the base argv, while these options add to it. See [Charms](../charms.md).\n\n")
}

// Markers bounding the generated built-in-spell table inside docs/spells.md. The
// generator rewrites everything between them; the hand-written concept prose around
// them is untouched.
const (
	spellListBegin = "<!-- BEGIN SPELL LIST"
	spellListEnd   = "<!-- END SPELL LIST -->"
)

// injectSpellList rewrites the generated spell table between the marker comments in
// docs/spells.md (the /spells/ landing), so that page both explains the spell
// concept and lists every built-in with a link to its reference page. It preserves
// the marker lines and everything outside them, so re-running is idempotent.
func injectSpellList(path string, builtins map[string]spells.Descriptor, names []string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	src := string(data)

	bi := strings.Index(src, spellListBegin)
	if bi < 0 {
		return fmt.Errorf("%s: missing %q marker", path, spellListBegin)
	}
	// Keep the whole BEGIN marker line (up to and including its newline).
	afterBegin := strings.IndexByte(src[bi:], '\n')
	if afterBegin < 0 {
		return fmt.Errorf("%s: malformed begin marker", path)
	}
	headEnd := bi + afterBegin + 1
	ei := strings.Index(src, spellListEnd)
	if ei < 0 || ei < headEnd {
		return fmt.Errorf("%s: missing %q marker after begin", path, spellListEnd)
	}

	rows := make([][]string, 0, len(names))
	for _, name := range names {
		d := builtins[name]
		meta := spellMeta[name]
		lang := meta.language
		if lang == "" {
			lang = "-"
		}
		// Link is relative to docs/spells.md: spells/<name>.md -> /spells/<name>/.
		rows = append(rows, []string{
			md.Link(md.Code(name), fmt.Sprintf("spells/%s.md", name)), lang, strconv.Itoa(len(d.Ops)), meta.description,
		})
	}
	table := strings.Join(md.TableLines([]string{"Spell", "Language", "Ops", "Purpose"}, nil, rows), "\n") + "\n"

	rebuilt := fmt.Sprintf("%s%s%s", src[:headEnd], table, src[ei:])
	if rebuilt == src {
		return nil // already up to date; avoid a needless write
	}
	return os.WriteFile(path, []byte(rebuilt), 0o644)
}

// parseOpDocs reads spells/<dir>/spell.buzz and returns op-name -> doc-comment,
// recovered from the source AST. Built-in Descriptors carry no per-op Doc (the
// bytecode strips it), so the source is the only place the handler comments
// survive. It maps each op key to its handler via the mgs_listTargets and
// mgs_listServices return maps, then reads that handler's FunDecl.Doc. Any read/parse miss yields an empty map,
// so a spell with no source-side docs renders no op descriptions. The symbol indexer's
// doc is keyed under spells.DefaultSymbolIndexOp, since an indexer that declares no op
// runs under it; the caller moves it to the op the descriptor declares.
func parseOpDocs(dir string) map[string]string {
	src, err := os.ReadFile(filepath.Join(spellsDir, dir, "spell.buzz"))
	if err != nil {
		return nil
	}
	prog, err := buzz.ParseEmbedded(string(src))
	if err != nil {
		return nil
	}

	funcDoc := map[string]string{}     // handler function name -> its doc comment
	opToHandler := map[string]string{} // op key -> handler function name
	for _, stmt := range prog.Stmts {
		fd, ok := stmt.(*ast.FunDecl)
		if !ok {
			continue
		}
		if fd.Doc != "" {
			funcDoc[fd.Name] = cleanDoc(fd.Doc)
		}
		if fd.Name == "mgs_listTargets" || fd.Name == "mgs_listServices" {
			collectOpHandlers(fd, opToHandler)
		}
	}

	out := make(map[string]string, len(opToHandler))
	for op, handler := range opToHandler {
		if doc := funcDoc[handler]; doc != "" {
			out[op] = doc
		}
	}
	// The symbol indexer has no entry in either list to walk: magus synthesizes its
	// op from mgs_getSymbolIndexer, so that export's own comment is the prose describing
	// it, and without this the page renders the indexer's argv with nothing said about it.
	if doc := funcDoc["mgs_getSymbolIndexer"]; doc != "" {
		out[spells.DefaultSymbolIndexOp] = doc
	}
	return out
}

// collectOpHandlers walks a list export's body for its `return {"op": handler}`
// map and records each op key -> handler function name. Non-identifier values
// (none exist in the built-ins) are skipped.
func collectOpHandlers(fd *ast.FunDecl, out map[string]string) {
	if fd.Body == nil {
		return
	}
	for _, stmt := range fd.Body.Stmts {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok {
			continue
		}
		m, ok := ret.Value.(*ast.MapExpr)
		if !ok {
			continue
		}
		for i := range m.Keys {
			key, ok := m.Keys[i].(*ast.StringLit)
			if !ok {
				continue
			}
			ident, ok := m.Values[i].(*ast.IdentExpr)
			if !ok {
				continue
			}
			out[key.Val] = ident.Name
		}
	}
}

// cleanDoc normalizes a Buzz doc comment (already stripped of // markers by the
// lexer) into a single flowed paragraph: it joins wrapped lines and collapses
// blank-line-separated paragraphs into one, so it drops cleanly into a Markdown
// sentence. Plain ASCII in, plain ASCII out.
func cleanDoc(doc string) string {
	fields := strings.Fields(strings.ReplaceAll(doc, "\n", " "))
	return strings.Join(fields, " ")
}

// describeCharm renders a one-sentence, human summary of a charm's JSON-Patch ops
// against the op's base argv (args), so a reader sees what the charm does without
// reading JSON Patch. It resolves each patch's target index back to the original
// argument (e.g. "replaces `-l` with `-w`") when it can. It handles only the shapes
// the built-ins use (add/remove/replace on argv indices); anything unusual falls
// back to naming the op count.
func describeCharm(c spells.Charm, args []string) string {
	parts := make([]string, 0, len(c.Ops))
	for _, p := range c.Ops {
		switch p.Op {
		case "add":
			if strings.HasSuffix(p.Path, "/-") {
				parts = append(parts, fmt.Sprintf("appends `%s`", p.Value))
			} else {
				parts = append(parts, fmt.Sprintf("inserts `%s`", p.Value))
			}
		case "remove":
			if orig := argAt(args, p.Path); orig != "" {
				parts = append(parts, fmt.Sprintf("drops `%s`", orig))
			} else {
				parts = append(parts, "drops an argument")
			}
		case "replace":
			if orig := argAt(args, p.Path); orig != "" {
				parts = append(parts, fmt.Sprintf("replaces `%s` with `%s`", orig, p.Value))
			} else {
				parts = append(parts, fmt.Sprintf("sets an argument to `%s`", p.Value))
			}
		case "move":
			parts = append(parts, "moves an argument")
		case "copy":
			parts = append(parts, "copies an argument")
		case patch.OpNone, patch.OpTest:
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("A %d-op argv patch.", len(c.Ops))
	}
	return capitalize(strings.Join(parts, ", ")) + "."
}

// argAt resolves a JSON Pointer path ("/1") to the base argv element it targets, or
// "" when the path is not a plain in-range index (e.g. "/-" append, or out of
// range). Used to name the argument a replace/remove charm acts on.
func argAt(args []string, path string) string {
	if !strings.HasPrefix(path, "/") {
		return ""
	}
	i, err := strconv.Atoi(path[1:])
	if err != nil || i < 0 || i >= len(args) {
		return ""
	}
	return args[i]
}

// charmPatchJSON renders a charm's ops as indented JSON (RFC 6902), the exact
// notation the docs expose behind a details dropdown.
func charmPatchJSON(c spells.Charm) string {
	data, err := codecjson.MarshalIndent(c.Ops, "", "  ")
	if err != nil {
		return "[]"
	}
	return string(data)
}

// capitalize upper-cases the first byte of s (ASCII), leaving the rest unchanged.
func capitalize(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

func sortedCharmNames(charms map[string]spells.Charm) []string {
	names := make([]string, 0, len(charms))
	for n := range charms {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// readExample reads spells/examples/<name>/<op>.buzz, or "" when absent so a
// missing example skips the Example section (same contract as
// cmd/magus-docs.readExample).
func readExample(spell, op string) string {
	data, err := os.ReadFile(filepath.Join(spellsDir, "examples", spell, op+".buzz"))
	if err != nil {
		return ""
	}
	return string(data)
}

// codeList renders a slice as comma-separated code spans.
func codeList(items []string) string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = fmt.Sprintf("`%s`", s)
	}
	return strings.Join(out, ", ")
}

func dedupe(items []string) []string {
	seen := map[string]bool{}
	out := items[:0:0]
	for _, s := range items {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

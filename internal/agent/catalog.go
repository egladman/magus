package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"

	"github.com/egladman/magus/internal/docs"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/hostmodules"
	"github.com/egladman/magus/internal/render/md"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// skillStampFormat versions the stamp line's shape, never skill content: each
// installed copy is graded by its own skill-content digest.
const skillStampFormat types.APIVersion = "magus.skill-stamp/v1alpha1"

const skillLicense = "GPL-3.0-or-later"

// unreadableDigest is what SkillDigest and computeContentDigest report when
// this binary could not read or hash its own embedded source. It is a failure
// marker, not a content fingerprint, so gradeStamp refuses to let it satisfy
// an equality check: two catalogs that both failed to hash their sources would
// otherwise report equal "unreadable" digests and grade each other current.
const unreadableDigest = "unreadable"

const anchorSkillRel = "magus-query/SKILL.md"

// AgentsFile is the repo-root instruction file magus prints a managed block for but never
// writes, and the [Status.Location] CheckStatuses reports that block under, so a caller
// can tell the one location whose remedy magus cannot run.
const AgentsFile = "AGENTS.md"

// LocalSkillName is reserved for a workspace's OWN rules, and magus must never
// ship a skill by that name.
//
// Nothing in the installer or the verifier knows this constant, and that is the
// design rather than an omission: install writes only the names in skillSources,
// and grading skips any file magus did not write, so a name magus does not ship
// is untouchable by structure rather than by exception. The reservation exists so
// it stays that way: a future shipped skill called magus-local-development would,
// on the first --force after the upgrade, silently overwrite every early adopter's
// file.
// TestLocalSkillNameIsReserved is what makes the promise enforceable.
const LocalSkillName = "magus-local-development"

// AgentSkill is Magus's provider-neutral skill contract. Renderers own provider
// metadata and file shape; the Markdown body only explains the workflow.
//
// Command packages provide embedded sources. Rendering and installation stay host-neutral so
// every CLI host installs the same artifact.
type AgentSkill struct {
	Name        string
	Description string
	Body        string
	// Variant selects the level of detail delivered to a reader. Installation
	// always writes the short body and its linked reference.
	Variant   tier.SkillVariant
	Reference string
	// scripts is what the skill ships under script/, named relative to its directory.
	scripts []installedFile
}

// referenceFile is the one reference file a skill may carry beside its SKILL.md, in
// source and installed alike.
const referenceFile = "reference.md"

const scriptDir = "script"

// installedFile is one file an install writes for a skill, relative to the skill's
// directory.
type installedFile struct {
	name string
	body []byte
}

// fullTwinSuffix identifies obsolete side-by-side installs for safe removal.
const fullTwinSuffix = "-full"

// skillFuncs is the template vocabulary a skill body may call.
//
// `cmd` renders a CLI path from the canonical registry rather than from the
// author's memory of it: {{cmd "agent improve"}}. A verb that gets renamed then
// fails the install with the path it could not resolve, instead of shipping a
// sentence that names a command nobody has any more. Skills install into repos
// whose readers cannot check, which is exactly where stale prose survives.
//
// It renders the PATH spelling always. The reader is another process on another
// machine, so this process's own argv0 (./magus in a source checkout) would be a
// path that resolves somewhere else or nowhere.
// magusModule is the host module a skill's Buzz examples call into. The only one they
// name: fs, http and the rest belong to magusfile authoring, which magus-buzz-lang
// covers from the live module list rather than from prose here.
const magusModule = "magus"

// diagnosticCode resolves a registered code, so a skill can cite only one that exists.
func diagnosticCode(code string) (types.DiagnosticCode, error) {
	for _, c := range types.AllDiagnosticCodes() {
		if string(c) == code {
			return c, nil
		}
	}
	return "", fmt.Errorf("no diagnostic %q: a skill may only cite a registered code", code)
}

// buzzMemberName is the identifier a magusfile writes for decl, which is not always
// its declared Name: a declaration may pin a verbatim spelling, and otherwise the Buzz
// member is the camelCase of the snake_case Name.
func buzzMemberName(decl std.Method) string {
	if decl.BuzzName != "" {
		return decl.BuzzName
	}
	return std.CamelCase(decl.Name)
}

// Every function here renders the SAME text in both forms. That is not a style
// preference: the two forms exist to describe one behaviour at two lengths, and
// validateActionPipe permits these calls only on that basis.
var skillFuncs = template.FuncMap{
	"cmd": func(path string) (string, error) {
		c, ok := hint.Lookup(path)
		if !ok {
			return "", fmt.Errorf("no command %q: declare it in internal/hint and register it in AllCommands", path)
		}
		return c.StringAs(hint.DefaultBinaryName), nil
	},
	"tool": func(verb string) (string, error) {
		t, ok := hint.LookupTool(verb)
		if !ok {
			return "", fmt.Errorf("no MCP tool %q: declare it in internal/hint and register it in AllToolNames", verb)
		}
		return t.String(), nil
	},
	"skill": func(topic string) (string, error) {
		for _, s := range skillSources {
			if s.name == "magus-"+topic {
				return s.name, nil
			}
		}
		return "", fmt.Errorf("no shipped skill %q: a cross-reference must name one magus installs", "magus-"+topic)
	},
	// mgs is the bare code, checked against the registry. For the places a code appears
	// as DATA rather than as a citation: inside a graph node id, a URL pattern, a string
	// literal the prose is quoting. A link in any of those would be wrong, so this one
	// buys validation only.
	"mgs": func(code string) (string, error) {
		if _, err := diagnosticCode(code); err != nil {
			return "", err
		}
		return code, nil
	},
	// mgslink is the citation form: a markdown link to the code's documentation. The URL
	// is the half a reader cannot reconstruct, because its category segment comes from
	// the code's range rather than from the digits, so prose that cited a bare code sent
	// its reader to a search box.
	"mgslink": func(code string) (string, error) {
		c, err := diagnosticCode(code)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("[%s](%s)", code, types.CodeURL(c)), nil
	},
	// buzz renders a call into the magus host module: "graph.query" is magus\graph().query, and
	// "harness.provider" is magus\harness.provider. These are the load-bearing lines
	// a skill teaches, so a renamed method fails install rather than teaching a call
	// that errors in the one place a reader cannot check it.
	//
	// The backslash is namespace access and the dot is member access on the object the
	// namespace resolves to. Constructor methods are resolved through their returned object.
	"buzz": func(call string) (string, error) {
		space, method, nested := strings.Cut(call, ".")
		for _, m := range hostmodules.All() {
			if m.Name != magusModule {
				continue
			}
			if !nested {
				for _, decl := range m.Methods {
					if buzzMemberName(decl) == call {
						return fmt.Sprintf(`%s\%s`, magusModule, call), nil
					}
				}
				return "", fmt.Errorf(`no method %q on the %s module`, call, magusModule)
			}
			for _, ns := range m.Namespaces {
				if ns.Name != space {
					continue
				}
				for _, decl := range ns.Methods {
					if buzzMemberName(decl) == method {
						return fmt.Sprintf(`%s\%s`, magusModule, call), nil
					}
				}
				return "", fmt.Errorf(`no method %q on magus\%s`, method, space)
			}
			for _, constructor := range m.Methods {
				if buzzMemberName(constructor) != space || len(constructor.Returns) != 1 {
					continue
				}
				for _, object := range m.Objects {
					if object.Name != constructor.Returns[0].Object {
						continue
					}
					for _, decl := range object.Methods {
						if buzzMemberName(decl) == method {
							return fmt.Sprintf(`%s\%s().%s`, magusModule, space, method), nil
						}
					}
				}
			}
			return "", fmt.Errorf(`no namespace %q on the %s module`, space, magusModule)
		}
		return "", fmt.Errorf("no host module %q", magusModule)
	},
}

// applyVariant renders body for v. The body is a text/template, so a form
// is an ordinary {{if}} branch and a malformed one is a parse or execute error
// rather than text that silently survives into an installed file.
//
// BOTH FORMS ARE CURATED. The short one is not a summary, a truncation, or a
// model-generated paraphrase: there is exactly one human-written body per skill, and
// its author brackets the spans only the full form keeps. So the two can never come
// to describe different behavior, they share one content digest, and they version
// together, which a second hand-maintained file could not give. Short exists because
// a skill is a bet about what the reader cannot infer, and that bet ages: re-asking
// "does this still earn its context?" is the audit, not a rewrite.
//
// A {{if .Full}} branch alone caps how short the short form can get, because it can
// only SUBTRACT: a passage both forms must express sits in the shared text at the
// length the full form needs. The {{else}} arm is the one construct that reaches it:
// full keeps the long wording, short gets the terse one. Measured 2026-07-31 across
// the ten shipped skills, short came out 20.3% smaller than full, on 137 full-only
// branches against only 28 {{else}} arms; the headroom is in the wording of the
// shared text, not in the tables.
//
// A skill body that needs to SHOW template syntax (magus-run documents the
// `-o template` flag, magus-buzz-lang documents mustache) escapes it as a string
// constant: {{"{{.Field}}"}}. That applies inside fenced code blocks too; the
// template engine does not know what Markdown is.
func applyVariant(name, body string, v tier.SkillVariant) (string, error) {
	t, err := template.New(name).Funcs(skillFuncs).Parse(body)
	if err != nil {
		return "", fmt.Errorf("skill %q: %w", name, err)
	}
	return executeSkill(t, v)
}

func executeSkill(t *template.Template, v tier.SkillVariant) (string, error) {
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("skill %q: %w", t.Name(), err)
	}
	return tidyBlankLines(b.String()), nil
}

// tidyBlankLines collapses the blank-line runs a dropped paragraph leaves behind
// and strips trailing whitespace, so an elided body is still well-formed Markdown.
//
// It does not rewrap prose. A paragraph left with ragged line lengths renders
// identically (Markdown folds single newlines inside a paragraph into spaces), and
// a rewrapper would have to understand fenced code, tables and list indentation to
// avoid breaking them, which is a lot of machinery to buy nothing the reader sees.
func tidyBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Status is the verification verdict for one installed skill location.
type Status struct {
	Location  string
	ID        string
	Installed bool
	Stale     bool
	Detail    string
	// Leftovers are the <Location>-relative directories a reinstall cannot clear: not
	// shipped, and without a readable stamp to prove magus wrote them, so install
	// never prunes them. Detail names each one with the command that removes it.
	Leftovers []string
	// OnlyLeftovers is set when Leftovers are the whole finding, so a reinstall would
	// change nothing here.
	OnlyLeftovers bool
}

type skillSource struct {
	name        string
	description string
	bodyPath    string
}

// SkillRef is a checked reference to a skill magus ships: the NAME, and nothing else.
//
// It exists so a prompt or a message can point a reader at a skill without carrying a copy of it.
// A copy would be a second definition free to drift from the installed one, and it would spend the
// reader's context on what their tools already loaded, so what travels is the name, and this type
// is the guarantee that the name resolves.
type SkillRef string

// String returns the skill's name, so a reference drops into prose without unwrapping.
func (r SkillRef) String() string { return string(r) }

// MustSkill returns a reference to the named shipped skill, and PANICS when magus ships no such
// skill.
//
// Panicking is right here for the same reason [regexp.MustCompile] does it: every caller passes a
// literal, the catalog is embedded at build time, so a bad name is a fact about the binary rather
// than about anything that happened at runtime. Failing at init means a renamed skill breaks the
// build's own tests instead of silently leaving a reader pointed at a skill they cannot load,
// which is a failure that renders perfectly and helps nobody.
//
// The name must be the CANONICAL one. A former name still resolves for an already-installed copy
// but reads as a typo to anyone looking it up, so it is refused here.
func MustSkill(name string) SkillRef {
	for _, s := range skillSources {
		if s.name == name {
			return SkillRef(name)
		}
	}
	panic("agent: no shipped skill named " + name)
}

var skillSources = []skillSource{
	{name: "magus-workspace-rules", description: "Load before reviewing a session, tracing a commit to agent decisions, checking test reach, replaying commands or investigating recurring guard denials. Adapt magus's installed agent integration to this workspace. Use when repeated friction is not covered by a shipped skill, when tempted to edit an installed magus-* SKILL.md (they are stamped: `magus doctor` reports the edit as drift and the next `magus agent install --force` erases it), and when deciding whether a workspace instruction should graduate upstream as a pull request or an issue. Workspace-specific instructions belong in a local magus-local-development skill, stamped with their evidence and a retire-when condition.", bodyPath: "skills/magus-workspace-rules/SKILL.md"},
	{name: "magus-architecture-review", description: "Gather architecture evidence from the magus knowledge graph (package imports, layers, symbol callers, churn, ownership) instead of reading files. Use when discussing architecture, seams, boundaries, layering, coupling and cohesion, or domains; when checking imports or import cycles (circular dependencies); when proposing a package or directory layout or a new package; when deciding where code belongs, or whether to fold, extract or move code; when sizing the blast radius of a change or reviewing sprawl; and when judging whether a change fits or respects the existing architecture or patterns. Do NOT use to choose test boundaries (magus-test-design) or to consume magus as a Go library (magus-sdk).", bodyPath: "skills/magus-architecture-review/SKILL.md"},
	{name: "magus-test-design", description: "Choose unit, integration, or end-to-end test boundaries from the magus graph and runtime behavior. Use when designing, writing, or reviewing tests that require a real/fake/stub decision, complete observable assertions, or a coverage-gap assessment. Do not use merely to execute or diagnose tests (magus-run), or to choose package seams (magus-architecture-review).", bodyPath: "skills/magus-test-design/SKILL.md"},
	{name: "magus-buzz-lang", description: "Write, fix and debug Buzz, the statically typed language of magusfile.buzz, spells and `magus buzz` scripts. Use BEFORE writing or editing any .buzz file or a `magus buzz -e` snippet; when a Buzz check or run fails (a BZZ code, `expected '=', got ':'`, `argument 2 must be labeled`, `not allowed at the top level`, `null is not callable`); and for any one-off script in a magus workspace, since Buzz is already installed with the host modules (fs, json, yaml, http, template, vcs). Carries the syntax that differs from TypeScript, Go and Python, every built-in method, a reference script, and the check-fix-run loop. Do NOT use to review existing Buzz (magus-buzz-review).", bodyPath: "skills/magus-buzz-lang/SKILL.md"},
	{name: "magus-buzz-from-shell", description: "Rewrite a shell script as idiomatic Buzz. Use before porting a .sh file or replacing external processes with Buzz host modules. For syntax, use magus-buzz-lang.", bodyPath: "skills/magus-buzz-from-shell/SKILL.md"},
	{name: "magus-buzz-review", description: "Review Buzz code - a magusfile, a spell, or a standalone .buzz script - across three lenses run in parallel: idiom/style, skeptic/correctness, and upstream-Buzz conformance. Use when asked to review, audit, or critique a .buzz file or change, or when a finding needs to say whether it holds anywhere Buzz runs (UPSTREAM), only under gopherbuzz (GOPHERBUZZ), or runs here but not upstream (PORTABILITY). Fans out the three lenses via the Agent tool and merges the results, the same shape go-review-ultra uses for Go. Does NOT cover magusfile/target/spell contracts - caching, ctx.needs, wards, charms; use magus-buzz-lang for those.", bodyPath: "skills/magus-buzz-review/SKILL.md"},
	{name: "magus-diagram", description: "Write, check and view an architecture diagram with magus/diagram, the embedded Buzz module. Boxes come from the knowledge graph's own Dir records, groups from a declared layer or a dirs set, edges from imports and declared calls, and nobody places boxes by hand. Use when a doc or review needs a picture of one subsystem, process or package scope, when a diagram refuses to draw and names the call to change, and when reading the console's Diagrams page. Do NOT use to draw the whole workspace or to place boxes by coordinate; for Buzz syntax itself use magus-buzz-lang.", bodyPath: "skills/magus-diagram/SKILL.md"},
	{name: "magus-change-summary", description: "Summarize what changed in a magus workspace, write it up, or answer a granular diff question. Use for \"what's been merged lately?\", \"catch me up since last week\", \"add this to the CHANGELOG\", and \"what exactly did this branch change?\" Covers three outputs: a short evidence-backed brief, a Keep a Changelog entry in the repo's existing shape, and per-question diff commands. Always answer through magus commands (graph diff, describe file, affected --impact/--explain) rather than reading a raw diff; do not infer features from commit subjects alone.", bodyPath: "skills/magus-change-summary/SKILL.md"},
	{name: "magus-commit-composition", description: "Restructure an UNPUSHED branch so each commit is one reviewable idea, using the workspace's own boundaries (project ownership, declared outputs, blast radius) rather than guessing from paths. Use when a branch has accumulated commits in the order the work occurred, before opening a PR, when asked to reconsolidate/squash/reword/clean up commits, or when a reviewer would meet a rename split across commits and a fix buried in a regeneration. Do NOT use on pushed commits, and do NOT use it to write a single message: this decides what goes IN each commit.", bodyPath: "skills/magus-commit-composition/SKILL.md"},
	{name: "magus-context-audit", description: "Audit the instructions an agent was given for statements that contradict each other or no longer match the tools. Covers the repo instruction file, installed skills, memory, the routing index, hook text and user-level files. Use after changing a guard rule, a denied command, or a documented workflow; before shipping a change to the agent integration; and when an agent has been behaving inconsistently or ignoring a rule. This is a lens over INSTRUCTIONS, not over code: it reports ranked findings for a human to act on and never edits anything itself.", bodyPath: "skills/magus-context-audit/SKILL.md"},
	{name: "magus-multi-agent", description: "Load BEFORE your first subagent spawn in a magus workspace: an Agent or Task tool call, a background worker, parallel workers, fanning out, or delegating part of a task. Covers forking the job row each worker is bound to (magus job fork with FILE or glob write paths, a check, criteria and a model), the spawn description <parent>/<role> <job>, partitioning by WRITE SET from graph evidence (magus refs --occurrences, explain, affected --plan --stdin), proving the jobs cannot collide, and matching each job's model to its work. Do NOT fan out one coherent edit just because it invalidates many projects: a shard plan partitions VALIDATION, not editing.", bodyPath: "skills/magus-multi-agent/SKILL.md"},
	{name: "magus-upstream-docs", description: "Traverse magus's own documentation to answer a \"how does magus do X / what does Y mean / where is Z documented\" question, instead of guessing an answer or a URL. Use when you need authoritative magus behavior (a CLI flag, a spell op, a diagnostic code, a config key, a stdlib module) and the workspace graph cannot give it, or when the docs and your magus binary disagree. Do NOT use for facts about THIS workspace (use magus-query) or to run work (use magus-run).", bodyPath: "skills/magus-upstream-docs/SKILL.md"},
	{name: "magus-upstream-source", description: "Last resort: read magus's OWN source code at the exact commit of the magus binary in use, to trace behavior its docs cannot explain. Use only with a reproduction in hand, after magus crashed with a Go panic or after magus-upstream-docs could not reconcile the docs with what the binary does. Do NOT use to read THIS workspace's code (magus-query), to learn how to use magus (magus-upstream-docs), or before ruling out the workspace as the cause.", bodyPath: "skills/magus-upstream-source/SKILL.md"},
	{name: "magus-query", description: "Query the magus knowledge graph to find and relate entities (projects, targets, spells, ops, charms, modules, diagnostics, docs). Use INSTEAD of Grep or Glob in a repo with magusfile.buzz whenever the question is what exists, what depends on what, where something is used, or how two entities relate - a graph answer is verified against declared sources, a grep hit is a guess.", bodyPath: "skills/magus-query/SKILL.md"},
	{name: "magus-run", description: "Run builds, tests, lints, and codegen through magus targets. Use BEFORE typing go test, go build, npm test, npx, eslint, prettier, pytest, tsc, cargo, or any other raw language tool in a repo with magusfile.buzz at the root - a target covers the work, and the raw tool bypasses the cache, the sandbox, and affected tracking. Also use when a magus target fails and you need its captured output, and for the final pre-commit gate (magus affected ci). Do NOT use to query the graph (magus-query) or to write Buzz (magus-buzz-lang).", bodyPath: "skills/magus-run/SKILL.md"},
	{name: "magus-sdk", description: "Help a Go developer consume magus as a library (import \"github.com/egladman/magus\") instead of shelling out to the CLI, and audit whether the SDK actually serves them. Use when someone wants to call Open/Inspect/Run from their own Go program, embed magus's workspace model in another tool, or asks \"can I use magus without the binary\". Also use to audit the SDK's exported API itself - whether a type is exported, a concept is reachable without the CLI, and whether a package boundary is deliberate or accidental. Do NOT use for CLI usage (magus-run, magus-query) or for editing magus's own source (magus-architecture-review).", bodyPath: "skills/magus-sdk/SKILL.md"},
	{name: "magus-vcs-hygiene", description: "Safe version-control operations in a magus workspace (any repo with magusfile.buzz at the root). magus drives git, Mercurial, Sapling and Jujutsu. Use IMMEDIATELY before git commit, git add, git stash, git reset, git checkout, git clean, or the hg/sl/jj equivalents (shelve, revert --all, update --clean, goto --clean, purge), and when reading status or a diff - especially one touching MAGUS.md, gen/ trees, lockfiles, or other generated files. Classifies every changed path as generated output vs source (magus describe file), gives the commit checklist, and settles merge conflicts in generated files by regenerating. Do NOT stash or reset the whole tree to verify a build; load this skill first.", bodyPath: "skills/magus-vcs-hygiene/SKILL.md"},
}

// Catalog binds the skill source assets embedded by the application to the
// schema version of that application. It contains no CLI parsing or rendering.
type Catalog struct {
	sourceFS      fs.FS
	agentsSection string
	schemaVersion types.APIVersion
	contentDigest string
	skillDigests  map[string]string
	// switches is nil until withHarnessSkills sets it; nil reads the embedded harness spells.
	switches *hostSwitches
}

func NewCatalog(sourceFS fs.FS, agentsSection string, schemaVersion types.APIVersion) *Catalog {
	c := &Catalog{sourceFS: sourceFS, agentsSection: agentsSection, schemaVersion: schemaVersion}
	c.contentDigest = c.computeContentDigest()
	c.skillDigests = c.computeSkillDigests()
	return c
}

// SkillDigest fingerprints ONE skill: its body, name, and description.
//
// A catalog-wide digest restamped all 26 installed files and all 16 reference
// pages whenever any skill changed, so a diff could not show which one moved.
// Both forms of a skill still share this value; see StampSkill. The
// catalog-wide contentDigest survives for the AGENTS.md block, which routes to
// every skill by name and so does depend on the whole set.
func (c *Catalog) SkillDigest(name string) string {
	if d, ok := c.skillDigests[name]; ok {
		return d
	}
	return unreadableDigest
}

func (c *Catalog) computeSkillDigests() map[string]string {
	out := make(map[string]string, len(skillSources))
	for _, source := range skillSources {
		body, err := fs.ReadFile(c.sourceFS, source.bodyPath)
		if err != nil {
			out[source.name] = unreadableDigest
			continue
		}
		h := sha256.New()
		// The name and description are stamped alongside the body and are what a
		// host lists a skill by, so a description edit has to move the digest too.
		if _, err := fmt.Fprintf(h, "%s\n%s\n", source.name, source.description); err != nil {
			out[source.name] = unreadableDigest
			continue
		}
		if _, err := h.Write(body); err != nil {
			out[source.name] = unreadableDigest
			continue
		}
		// The reference is part of what the skill teaches, so editing it must stale the stamp.
		if ref, err := fs.ReadFile(c.sourceFS, source.referencePath()); err == nil {
			if _, err := fmt.Fprintf(h, "\n%s\n", referenceFile); err != nil {
				out[source.name] = unreadableDigest
				continue
			}
			if _, err := h.Write(ref); err != nil {
				out[source.name] = unreadableDigest
				continue
			}
		}
		scripts, err := c.scripts(source)
		if err != nil {
			out[source.name] = unreadableDigest
			continue
		}
		for _, script := range scripts {
			_, _ = fmt.Fprintf(h, "\n%s\n%s", script.name, script.body) // a hash never fails a write
		}
		out[source.name] = hex.EncodeToString(h.Sum(nil))[:12]
	}
	return out
}

// EmbeddedSkills returns every embedded skill's canonical, unrendered
// definition, in name order: Body carries the raw template source, exactly as
// checked in. Variant is meaningless on these entries; render one for a
// specific variant with Render, or get the install-ready list with RenderedSkills.
func (c *Catalog) EmbeddedSkills() ([]AgentSkill, error) {
	sources := append([]skillSource(nil), skillSources...)
	sort.Slice(sources, func(i, j int) bool { return sources[i].name < sources[j].name })
	skills := make([]AgentSkill, 0, len(sources))
	for _, source := range sources {
		body, err := fs.ReadFile(c.sourceFS, source.bodyPath)
		if err != nil {
			return nil, err
		}
		ref, err := fs.ReadFile(c.sourceFS, source.referencePath())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		scripts, err := c.scripts(source)
		if err != nil {
			return nil, err
		}
		skills = append(skills, AgentSkill{Name: source.name, Description: source.description, Body: strings.TrimSpace(string(body)), Reference: strings.TrimSpace(string(ref)), scripts: scripts})
	}
	return skills, nil
}

func (s skillSource) referencePath() string { return path.Join(path.Dir(s.bodyPath), referenceFile) }

// scripts reads every file under source's script/ directory except its tests, in
// path order. A skill without the directory has none.
func (c *Catalog) scripts(source skillSource) ([]installedFile, error) {
	root := path.Dir(source.bodyPath)
	var scripts []installedFile
	err := fs.WalkDir(c.sourceFS, path.Join(root, scriptDir), func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.buzz") {
			return err
		}
		body, err := fs.ReadFile(c.sourceFS, p)
		if err != nil {
			return err
		}
		scripts = append(scripts, installedFile{name: strings.TrimPrefix(p, root+"/"), body: body})
		return nil
	})
	return scripts, err
}

// Render expands one source at the level of detail requested by the reader.
// The installable body links to the longer sections of the same template.
func (c *Catalog) Render(def AgentSkill, v tier.SkillVariant) (AgentSkill, error) {
	t, err := template.New(def.Name).Funcs(skillFuncs).Parse(def.Body)
	if err != nil {
		return AgentSkill{}, fmt.Errorf("skill %q: %w", def.Name, err)
	}
	full, err := executeSkill(t, tier.SkillVariantFull)
	if err != nil {
		return AgentSkill{}, err
	}
	def.Variant = v
	if def.Reference != "" {
		def.Reference, err = applyVariant(path.Join(def.Name, referenceFile), def.Reference, tier.SkillVariantFull)
		if err != nil {
			return AgentSkill{}, err
		}
	}
	if v == tier.SkillVariantFull {
		def.Body = md.WithContents(full)
		def.Reference = md.WithContents(def.Reference)
		return def, nil
	}
	short, err := executeSkill(t, v)
	if err != nil {
		return AgentSkill{}, err
	}
	def.Body, def.Reference, err = linkSkillSections(t, short, full, def.Reference)
	if err != nil {
		return AgentSkill{}, fmt.Errorf("skill %q: %w", def.Name, err)
	}
	return def, nil
}

// Each section includes its nested examples. The Markdown parser distinguishes
// headings from example text and assigns the same anchors as the graph.
type skillSection struct {
	title string
	body  string
	end   int
}

func skillSections(source string) ([]skillSection, error) {
	headings, err := std.MarkdownSections(context.Background(), source)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(source, "\n")
	var sections []skillSection
	for _, h := range headings {
		if h.Level > 2 {
			continue
		}
		end := h.EndLine
		if h.Level == 1 {
			end = h.BodyEndLine
		}
		sections = append(sections, skillSection{
			title: lines[h.StartLine-1],
			body:  strings.TrimSpace(strings.Join(lines[h.StartLine:end], "\n")),
			end:   end,
		})
	}
	return sections, nil
}

// A title can itself have two wordings. Pair those through their shared
// conditional, so a full-only heading cannot shift any later link.
func pairedTitles(t *template.Template) map[string]string {
	pairs := map[string]string{}
	for _, node := range t.Root.Nodes {
		branch, ok := node.(*parse.IfNode)
		if !ok || branch.ElseList == nil || branch.Pipe.String() != ".Full" {
			continue
		}
		full, short := branch.List.String(), branch.ElseList.String()
		if strings.HasPrefix(full, "#") && strings.HasPrefix(short, "#") {
			pairs[full] = short
		}
	}
	return pairs
}

// Keep authored material first so that existing fragment links keep their
// targets. Resolve each added heading against the finished reference.
func linkSkillSections(t *template.Template, short, full, authored string) (string, string, error) {
	if short == full {
		return short, md.WithContents(authored), nil
	}
	lines := strings.Split(short, "\n")
	compact := map[string]skillSection{}
	summary, err := skillSections(short)
	if err != nil {
		return "", "", err
	}
	for _, s := range summary {
		if _, ok := compact[s.title]; ok {
			return "", "", fmt.Errorf("ambiguous short heading %q", s.title)
		}
		compact[s.title] = s
	}
	pairs := pairedTitles(t)
	var detail strings.Builder
	detail.WriteString(authored)
	used := map[string]bool{"## Contents": true}
	original, err := skillSections(authored)
	if err != nil {
		return "", "", err
	}
	for _, s := range original {
		used[s.title] = true
	}
	var links []skillSection
	expanded, err := skillSections(full)
	if err != nil {
		return "", "", err
	}
	for _, section := range expanded {
		title := section.title
		if paired, ok := pairs[title]; ok {
			title = paired
		}
		match, found := compact[title]
		if found && match.body == section.body {
			continue
		}
		heading := "## " + strings.TrimLeft(section.title, "# ")
		if used[heading] {
			heading = "## Details on " + strings.TrimPrefix(heading, "## ")
		}
		if used[heading] {
			return "", "", fmt.Errorf("ambiguous reference heading %q", heading)
		}
		used[heading] = true
		if detail.Len() == 0 {
			fmt.Fprintf(&detail, "# %s reference", t.Name())
		}
		fmt.Fprintf(&detail, "\n\n%s\n\n%s", heading, section.body)
		links = append(links, skillSection{title: heading, end: match.end})
	}
	if len(links) == 0 {
		return "", "", errors.New("expanded guidance needs a named heading")
	}
	ref := md.WithContents(strings.TrimSpace(detail.String()))
	refLines := strings.Split(ref, "\n")
	anchors := map[string]string{}
	headings, err := std.MarkdownSections(context.Background(), ref)
	if err != nil {
		return "", "", err
	}
	for _, h := range headings {
		anchors[refLines[h.StartLine-1]] = h.Anchor
	}
	var extra []string
	for _, link := range links {
		id := anchors[link.title]
		if id == "" {
			return "", "", fmt.Errorf("no reference anchor for %q", link.title)
		}
		if link.end == 0 {
			extra = append(extra, fmt.Sprintf("- [%s](reference.md#%s)", strings.TrimPrefix(link.title, "## "), id))
			continue
		}
		lines[link.end-1] += fmt.Sprintf("\n\n[Details](reference.md#%s)", id)
	}
	if len(extra) > 0 {
		lines = append(lines, "", "## Further reading", "")
		lines = append(lines, extra...)
	}
	return strings.Join(lines, "\n"), ref, nil
}

// RenderedSkills supplies the same canonical entries to installation, planning,
// tar archives and discovery.
func (c *Catalog) RenderedSkills() ([]AgentSkill, error) {
	skills, err := c.EmbeddedSkills()
	if err != nil {
		return nil, err
	}
	for i, def := range skills {
		skills[i], err = c.Render(def, tier.SkillVariantShort)
		if err != nil {
			return nil, err
		}
	}
	return skills, nil
}

// RenderSkill renders the open Agent Skills format. Other provider renderers
// can consume AgentSkill without duplicating the source definitions.
func (c *Catalog) RenderSkill(skill AgentSkill) []byte {
	return []byte(fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", skill.Name, strconv.Quote(skill.Description), skill.Body))
}

// installBytes is the exact SKILL.md an install writes for a rendered entry. Every
// writer and every comparison against an installed copy goes through it, so what
// counts as current cannot drift from what install produces.
func (c *Catalog) installBytes(skill AgentSkill) []byte {
	return c.StampSkill(skill.Name, c.installSwitches().withFrontmatter(c.RenderSkill(skill)), skill.Variant)
}

// installFiles is every file an install writes for skill: SKILL.md, its reference file
// when it has one, its scripts, then each switch file. The reference and each script
// carry the footer too, so a reader sees how to refresh them.
func (c *Catalog) installFiles(skill AgentSkill) []installedFile {
	files := []installedFile{{name: "SKILL.md", body: c.installBytes(skill)}}
	if skill.Reference != "" {
		body := fmt.Sprintf("%s\n%s", strings.TrimRight(skill.Reference, "\n"), c.footer(skill.Name, skill.Variant))
		files = append(files, installedFile{name: referenceFile, body: []byte(body)})
	}
	for _, script := range skill.scripts {
		// The footer trails as a line comment so the file still parses.
		body := fmt.Sprintf("%s\n// %s\n", strings.TrimRight(string(script.body), "\n"), strings.TrimSpace(c.footer(skill.Name, skill.Variant)))
		files = append(files, installedFile{name: filepath.FromSlash(script.name), body: []byte(body)})
	}
	switches := c.installSwitches()
	for _, file := range switches.fileNames() {
		files = append(files, installedFile{name: filepath.FromSlash(file), body: []byte(switches.Files[file])})
	}
	return files
}

// SkillTar returns a tar archive of every embedded skill at the path
// `<dest>/<skill-name>/SKILL.md`. The archive is reproducible: tar headers
// carry a fixed mtime and deterministic mode bits so byte-equal output is
// possible when the binary and skill content are unchanged. Piping the
// result to `tar -xf - -C <dir>` is the supported way to install skills
// outside the workspace root: the shell sees the command, the sandbox sees
// it, and the user gets to choose the destination.
func (c *Catalog) SkillTar(dest string) ([]byte, error) {
	if _, err := c.hostSwitches(); err != nil {
		return nil, fmt.Errorf("agent install: %w", err)
	}
	skills, err := c.RenderedSkills()
	if err != nil {
		return nil, err
	}
	if dest == "" {
		dest = "."
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	epoch := time.Unix(0, 0).UTC()
	for _, skill := range skills {
		for _, f := range c.installFiles(skill) {
			hdr := &tar.Header{
				Name:    filepath.ToSlash(filepath.Join(dest, skill.Name, f.name)),
				Mode:    0o644,
				Size:    int64(len(f.body)),
				ModTime: epoch,
				Uname:   "",
				Gname:   "",
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return nil, fmt.Errorf("agent install: tar header: %w", err)
			}
			if _, err := tw.Write(f.body); err != nil {
				return nil, fmt.Errorf("agent install: tar body: %w", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("agent install: tar close: %w", err)
	}
	return buf.Bytes(), nil
}

// PlanSkillTree returns the paths WriteSkillTree would write, writing nothing.
//
// Shares checkDestination and checkInstalledOurs with the writer, so a plan cannot
// name paths the run would not. The --force conflict check is not repeated: a plan
// reports what a successful run produces.
func (c *Catalog) PlanSkillTree(dir, dest string) ([]string, error) {
	if err := checkDestination(dir, dest); err != nil {
		return nil, err
	}
	skills, err := c.RenderedSkills()
	if err != nil {
		return nil, err
	}
	planned := make([]string, 0, len(skills))
	for _, skill := range skills {
		files := c.installFiles(skill)
		if err := checkInstalledOurs(filepath.Join(dir, dest, skill.Name), files); err != nil {
			return nil, err
		}
		for _, f := range files {
			planned = append(planned, filepath.Join(dest, skill.Name, f.name))
		}
	}
	return planned, nil
}

// checkDestination refuses a destination that lands outside dir. The joined path
// is cleaned and re-checked because "../../outside" is neither absolute nor ~,
// and then walked component by component because cleaning is lexical: a symlink
// mid-path lands a write, and the prune that follows it, outside the tree.
func checkDestination(dir, dest string) error {
	if filepath.IsAbs(dest) || strings.HasPrefix(dest, "~") {
		return fmt.Errorf("agent install: destination %q is outside the working tree, pass --global or use `--tar | tar -xf - -C <dir>`", dest)
	}
	joined := filepath.Clean(filepath.Join(dir, dest))
	rel, err := filepath.Rel(dir, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("agent install: destination %q escapes the working tree", dest)
	}
	link, err := firstSymlinkComponent(dir, rel)
	if err != nil {
		return fmt.Errorf("agent install: %w", err)
	}
	if link != "" {
		return fmt.Errorf("agent install: destination %q contains symlink %q, so a write or a prune through it lands outside the working tree", dest, link)
	}
	return nil
}

// WriteSkillTree renders the standard Agent Skills format into <dir>/<dest>.
// The destination must be a path relative to <dir>; absolute paths are
// refused so magus never silently writes outside the working tree. The
// caller is responsible for that guard at the CLI; this method
// enforces it for safety.
// changed is the SUBSET of written whose bytes this install actually altered, so a
// caller can report what a run did rather than how many files it touched. Without it
// every reinstall reads identically whether it replaced the whole set or confirmed a
// set that was already current, and a line that says the same thing every time is one
// nobody reads on the run where it finally differs.
func (c *Catalog) WriteSkillTree(dir, dest string, force bool) (written, changed []string, err error) {
	if err := checkDestination(dir, dest); err != nil {
		return nil, nil, err
	}
	skills, err := c.RenderedSkills()
	if err != nil {
		return nil, nil, err
	}
	for _, skill := range skills {
		files := c.installFiles(skill)
		for _, file := range files {
			rel := filepath.Join(dest, skill.Name, file.name)
			if err := checkDestination(dir, rel); err != nil {
				return nil, nil, err
			}
			if err := c.checkInstalledNotNewer(filepath.Join(dir, rel)); err != nil {
				return nil, nil, err
			}
		}
		if err := checkInstalledOurs(filepath.Join(dir, dest, skill.Name), files); err != nil {
			return nil, nil, err
		}
	}
	for _, skill := range skills {
		for _, f := range c.installFiles(skill) {
			rel := filepath.Join(skill.Name, f.name)
			outPath := filepath.Join(dir, dest, rel)
			if !force {
				if _, err := os.Stat(outPath); err == nil {
					return nil, nil, fmt.Errorf("agent install: %s already exists (use --force to overwrite)", filepath.Join(dest, rel))
				} else if !os.IsNotExist(err) {
					return nil, nil, fmt.Errorf("agent install: stat %s: %w", outPath, err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return nil, nil, err
			}
			// A read error counts as changed: the install is about to overwrite whatever is
			// there, and claiming "unchanged" for a file magus could not read would be the
			// one answer that stops a reader looking.
			if prev, readError := os.ReadFile(outPath); readError != nil || !bytes.Equal(prev, f.body) {
				changed = append(changed, filepath.Join(dest, rel))
			}
			if err := os.WriteFile(outPath, f.body, 0o644); err != nil {
				return nil, nil, fmt.Errorf("agent install: write %s: %w", outPath, err)
			}
			written = append(written, filepath.Join(dest, rel))
		}
	}
	return written, changed, nil
}

// checkInstalledNotNewer refuses to overwrite a copy whose stamp format or
// schema is newer than this binary's. A digest has no order, so content is
// never compared here. checkInstalledOurs judges unstamped files.
func (c *Catalog) checkInstalledNotNewer(path string) error {
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agent install: read %s: %w", path, err)
	}
	format, schemaVersion := stampVersion(stampFormatRe, body), stampVersion(schemaVersionRe, body)
	if format.Compare(skillStampFormat) <= 0 && schemaVersion.Compare(c.schemaVersion) <= 0 {
		return nil
	}
	return fmt.Errorf("agent install: %s was installed by a newer magus (skill-stamp-format %s, knowledge-api-version %s) than this binary "+
		"(skill-stamp-format %s, knowledge-api-version %s), and replacing it would undo what the newer one wrote: "+
		"update this binary (`%s` for a release, or bring a checkout of magus up to date and rebuild it), "+
		"or rerun this command with a magus at least that new",
		path, format, schemaVersion, skillStampFormat, c.schemaVersion, hint.SelfUpdate)
}

// checkInstalledOurs refuses skillDir, a directory under a shipped name, holding a
// file magus would replace and did not stamp. A stamped skill file vouches for the
// whole directory.
func checkInstalledOurs(skillDir string, files []installedFile) error {
	for _, f := range files {
		path := filepath.Join(skillDir, f.name)
		body, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("agent install: read %s: %w", path, err)
		}
		if !bytes.Contains(body, []byte(generatedSkillMarker)) {
			return fmt.Errorf("agent install: %s is under the name of a skill magus ships, and its %s has no magus stamp, "+
				"so magus will not overwrite it, with or without --force: move your skill to a name of its own, then rerun",
				skillDir, f.name)
		}
		if f.name == "SKILL.md" {
			return nil
		}
	}
	return nil
}

// StaleSkillDirs returns the installed skill directories under <dir>/<dest> that
// magus wrote and this binary no longer ships, as <dest>-relative paths.
//
// Detection is separate from removal, and both halves matter. A generator that owns
// its writes but not its deletions leaves a mess that outlives every reason for it:
// renaming a skill leaves the old directory installed, still stamped, still loaded
// by the host, still teaching whatever it said the day it was orphaned. Nothing
// reported it either: a drift gate compares the files a generator DECLARES against
// what it wrote, and an extra file is in neither set. This is what makes it
// reportable; PruneSkillTree is what acts on it.
//
// The stamp is the authority on what is a candidate at all, and that is the whole
// safety story: magus considers only files it can prove it wrote. A directory with
// no SKILL.md, or a SKILL.md without the generated footer, is someone's
// hand-authored skill sitting in the same folder (magus-skill-authoring and a
// workspace's own magus-local-development both live there) and is never a candidate
// even though the catalog does not name it.
func (c *Catalog) StaleSkillDirs(dir, dest string) ([]string, error) {
	if err := checkDestination(dir, dest); err != nil {
		return nil, err
	}
	root := filepath.Join(dir, dest)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("agent install: read %s: %w", root, err)
	}
	var stale []string
	for _, e := range entries {
		if _, shipped := c.skillDigests[e.Name()]; !e.IsDir() || shipped {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, e.Name(), "SKILL.md"))
		if err != nil || !bytes.Contains(body, []byte(generatedSkillMarker)) {
			continue // not ours to delete
		}
		if base, ok := strings.CutSuffix(e.Name(), fullTwinSuffix); ok {
			if err := c.checkRetiredSkill(filepath.Join(root, e.Name()), base, body); err != nil {
				return nil, err
			}
		}
		stale = append(stale, filepath.Join(dest, e.Name()))
	}
	return stale, nil
}

// A source stamp cannot prove the installed text is unchanged. Verify every
// byte, including authored references, before retiring a second directory.
// A change confined to the short branch may have moved the source digest.
func (c *Catalog) checkRetiredSkill(dir, base string, body []byte) error {
	conflict := fmt.Errorf("agent install: cannot verify %s is unchanged, review it and move it outside the skill directory before reinstalling", dir)
	digest := footerDigestRe.FindSubmatch(body)
	if len(digest) != 2 || len(digest[1]) != 12 || c.SkillDigest(base) == unreadableDigest {
		return conflict
	}
	defs, err := c.EmbeddedSkills()
	if err != nil {
		return err
	}
	for _, def := range defs {
		if def.Name != base {
			continue
		}
		full, err := c.Render(def, tier.SkillVariantFull)
		if err != nil {
			return err
		}
		full.Description = fmt.Sprintf("Full copy of %s with worked examples. Load it when magus names it or when %s left a step underspecified.", base, base)
		// A twin predates the host switches, so it holds no switch key or file.
		want := c.withHarnessSkills(hostSwitches{}).installFiles(full)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != len(want) {
			return conflict
		}
		for i, f := range want {
			if entries[i].Name() != f.name || !entries[i].Type().IsRegular() {
				return conflict
			}
			expected := bytes.Replace(f.body, fmt.Appendf(nil, "name: %s\n", base), fmt.Appendf(nil, "name: %s\n", filepath.Base(dir)), 1)
			expected = bytes.ReplaceAll(expected, []byte("skill-content: "+c.SkillDigest(base)), digest[0])
			got, err := os.ReadFile(filepath.Join(dir, f.name))
			if err != nil || !bytes.Equal(got, expected) {
				return conflict
			}
		}
		return nil
	}
	return conflict
}

// PruneSkillTree removes the stale skill directories under <dir>/<dest> and returns
// what it removed.
//
// Install runs it after writing, and reports every directory it returns: the deletion
// is chosen by a rule inside a binary the caller may have just upgraded, so the
// report is what keeps it from being silent. The stamp makes the deletion safe.
func (c *Catalog) PruneSkillTree(dir, dest string) ([]string, error) {
	stale, err := c.StaleSkillDirs(dir, dest)
	if err != nil {
		return nil, err
	}
	for _, rel := range stale {
		if err := os.RemoveAll(filepath.Join(dir, rel)); err != nil {
			return nil, fmt.Errorf("agent install: remove %s: %w", rel, err)
		}
	}
	return stale, nil
}

// generatedSkillMarker is the substring of the footer that proves magus wrote a
// SKILL.md. Deliberately the version-free prefix: a file this binary is about to
// delete was written by SOME magus, usually an older one, so matching the current
// version would make pruning fail exactly when it is needed.
const generatedSkillMarker = "generated by: magus agent install"

func (c *Catalog) agentsSectionBegin() string {
	// "re-run to update" would be a lie now: re-running install PRINTS this block,
	// it does not rewrite the file. The one line a puzzled reader looks at has to
	// name the step magus cannot do for them.
	return fmt.Sprintf("<!-- magus:skills:begin generated by: magus agent install; skill-stamp-format: %s; knowledge-api-version: %s; skill-content: %s; do not edit; magus never writes this file, so re-run `magus agent install` and replace this block to update -->", skillStampFormat, c.schemaVersion, c.contentDigest)
}

const agentsSectionEnd = "<!-- magus:skills:end -->"

var agentsSectionRe = regexp.MustCompile(`(?s)<!-- magus:skills:begin .*?-->.*?<!-- magus:skills:end -->`)

// routingIndexPlaceholder is the line of agents-section.md that AgentsBlock swaps for
// routingIndexLine or drops. The digest hashes the template, so both renderings carry one
// stamp and a pasted block grades current in either.
const routingIndexPlaceholder = "{{routing-index}}\n"

const routingIndexLine = "Routing index: [MAGUS.md](MAGUS.md), what this workspace holds; each project's own MAGUS.md is linked from it.\n"

// AgentsBlock returns the managed magus guidance wrapped in its begin/end
// markers, ready to paste into a repo's AGENTS.md. routingIndex adds the line
// linking the root MAGUS.md; pass true only when the workspace declares that file
// as an output, since a link to a file the workspace never writes is a dead end.
//
// Magus deliberately has no counterpart that WRITES this into AGENTS.md, and
// the reason is the same one that makes an installer appending to your
// .bashrc a bad neighbor: the file belongs to the developer, the merge logic
// is never as careful as it looks, and re-runs leave cruft nobody wrote and
// nobody can audit. Instruct, do not mutate. Reading AGENTS.md back to grade
// the block's stamp (CheckStatuses) is a different thing and stays.
func (c *Catalog) AgentsBlock(routingIndex bool) string {
	line := ""
	if routingIndex {
		line = routingIndexLine
	}
	section := strings.Replace(c.agentsSection, routingIndexPlaceholder, line, 1)
	return fmt.Sprintf("%s\n\n%s\n\n%s\n", c.agentsSectionBegin(), strings.TrimSpace(section), agentsSectionEnd)
}

func (c *Catalog) provenance(name string, v tier.SkillVariant) string {
	return fmt.Sprintf("license: %s\ncompatibility: any-agent\nmetadata:\n  source: magus\n  skill-stamp-format: %s\n  knowledge-api-version: %s\n  skill-content: %s\n  skill-variant: %s\n", skillLicense, skillStampFormat, c.schemaVersion, c.SkillDigest(name), v)
}

func (c *Catalog) footer(name string, v tier.SkillVariant) string {
	return fmt.Sprintf("\n<!-- generated by: magus agent install; skill-stamp-format: %s; knowledge-api-version: %s; skill-content: %s; skill-variant: %s; do not edit, re-run to update -->\n", skillStampFormat, c.schemaVersion, c.SkillDigest(name), v)
}

// StampSkill injects provenance frontmatter and appends a generated-by footer.
//
// The stamp names the variant but keeps the SOURCE content digest, deliberately:
// both forms come from one body, so they must report the same digest and go
// stale together. A per-variant digest would let a simple install look current
// against a source its full sibling had already outgrown.
func (c *Catalog) StampSkill(name string, body []byte, v tier.SkillVariant) []byte {
	body = c.injectProvenance(name, body, v)
	return append([]byte(strings.TrimRight(string(body), "\n")+"\n"), c.footer(name, v)...)
}

func (c *Catalog) injectProvenance(name string, body []byte, v tier.SkillVariant) []byte {
	s := string(body)
	if !strings.HasPrefix(s, "---\n") {
		return body
	}
	rel := strings.Index(s[len("---\n"):], "\n---")
	if rel < 0 {
		return body
	}
	closeAt := len("---\n") + rel + 1
	return []byte(fmt.Sprintf("%s%s%s", s[:closeAt], c.provenance(name, v), s[closeAt:]))
}

func (c *Catalog) computeContentDigest() string {
	h := sha256.New()
	paths, err := c.skillSourceFiles()
	if err != nil {
		return unreadableDigest
	}
	for _, p := range paths {
		body, err := fs.ReadFile(c.sourceFS, p)
		if err != nil {
			return unreadableDigest
		}
		if _, err := fmt.Fprintf(h, "%d:%s\n", len(p), p); err != nil {
			return unreadableDigest
		}
		if _, err := h.Write(body); err != nil {
			return unreadableDigest
		}
	}
	for _, source := range skillSources {
		if _, err := fmt.Fprintf(h, "%s\n%s\n", source.name, source.description); err != nil {
			return unreadableDigest
		}
	}
	if _, err := fmt.Fprintf(h, "%d:agents-section.md\n", len(c.agentsSection)); err != nil {
		return unreadableDigest
	}
	if _, err := h.Write([]byte(c.agentsSection)); err != nil {
		return unreadableDigest
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func (c *Catalog) skillSourceFiles() ([]string, error) {
	seen := make(map[string]bool, len(skillSources))
	paths := make([]string, 0, len(skillSources))
	for _, source := range skillSources {
		if source.name == "" || source.description == "" || source.bodyPath == "" {
			return nil, fmt.Errorf("invalid embedded skill definition")
		}
		if seen[source.name] {
			return nil, fmt.Errorf("duplicate embedded skill %q", source.name)
		}
		seen[source.name] = true
		if _, err := fs.Stat(c.sourceFS, source.bodyPath); err != nil {
			return nil, err
		}
		paths = append(paths, source.bodyPath)
		if _, err := fs.Stat(c.sourceFS, source.referencePath()); err == nil {
			paths = append(paths, source.referencePath())
		}
		scripts, err := c.scripts(source)
		if err != nil {
			return nil, err
		}
		for _, script := range scripts {
			paths = append(paths, path.Join(path.Dir(source.bodyPath), script.name))
		}
	}
	sort.Strings(paths)
	return paths, nil
}

var (
	stampFormatRe   = regexp.MustCompile(`skill-stamp-format: (magus\.skill-stamp/v[0-9a-z]+)`)
	schemaVersionRe = regexp.MustCompile(`knowledge-api-version: (magus\.knowledge/v[0-9a-z]+)`)
	footerDigestRe  = regexp.MustCompile(`skill-content: ([0-9a-f]+|` + unreadableDigest + `)`)
)

// ReinstallCommand is the ONE remedy for a skill install location CheckStatuses
// grades stale or missing: every location it discovers comes from a harness
// descriptor (see HarnessSkillLocations), whose ID is validated non-empty at
// load, so "harness install --id" always clears the finding. Doctor's
// structured Fix (internal/doctor's checkAgentSkills) calls this directly,
// and the free-text Detail sentences below go through ReinstallHint rather
// than building their own copy, so the two printed remedies are always the
// same command.
func ReinstallCommand(id string) []string {
	return []string{"agent", "harness", "install", "--id", id}
}

// ReinstallHint renders ReinstallCommand as the sentence embedded in a Status
// Detail.
func ReinstallHint(id string) string {
	return "magus " + strings.Join(ReinstallCommand(id), " ")
}

// CheckStatuses inspects descriptor-declared skill locations plus AGENTS.md, returning only
// locations with a Magus install. The result order is deterministic. wired are
// magusfile-selected harness spell names (see HarnessSkillLocations); a caller with none in
// scope gets AGENTS.md grading only, since there is no other source of a skill location.
func (c *Catalog) CheckStatuses(ctx context.Context, dir string, wired ...string) []Status {
	var out []Status
	locations, err := HarnessSkillLocations(ctx, dir, wired...)
	if err != nil {
		out = append(out, Status{Location: "harnesses", Installed: false, Stale: true, Detail: "cannot resolve harness skill locations: " + err.Error()})
	}
	for _, location := range locations {
		// The anchor decides only whether magus is installed HERE; grading is
		// per-skill below, so its contents are not read.
		path := filepath.Join(dir, location.Path, anchorSkillRel)
		_, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				if _, dirErr := os.Stat(filepath.Join(dir, location.Path)); dirErr == nil {
					if !c.hasMagusOwnedSkill(dir, location.Path) {
						continue
					}
					out = append(out, Status{Location: location.Path, ID: location.ID, Installed: true, Stale: true, Detail: fmt.Sprintf("missing %s; re-run: %s", anchorSkillRel, ReinstallHint(location.ID))})
				}
				continue
			}
			out = append(out, Status{Location: location.Path, ID: location.ID, Installed: true, Stale: true, Detail: "cannot read installed skill: " + err.Error()})
			continue
		}
		st := c.gradeDest(dir, location)
		st.ID = location.ID
		out = append(out, st)
	}
	if body, err := os.ReadFile(filepath.Join(dir, AgentsFile)); err == nil {
		if section := agentsSectionRe.Find(body); section != nil {
			// The fix names a PRINTING command, because magus does not write this
			// file: the block is the developer's to paste over the stale one. The
			// string has been wrong before (it once named a flag that does not
			// parse), and a stale stamp whose one job is to hand you the command
			// that fixes it is worth checking against `magus agent -h`.
			out = append(out, c.gradeStamp(AgentsFile, "magus agent starter (prints the current block; magus does not write this file, so replace the stale one between the markers yourself)", string(section), c.contentDigest))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Location < out[j].Location })
	return out
}

// hasMagusOwnedSkill answers whether a descriptor-declared skill directory contains
// anything this catalog should grade. A clean checkout may carry hand-authored
// magus-* skills beside an ignored generated destination; those are not an
// installed Magus skill tree, so a missing anchor is not stale by itself.
func (c *Catalog) hasMagusOwnedSkill(dir, dest string) bool {
	for _, name := range c.installedSkillNames(filepath.Join(dir, dest)) {
		if _, shipped := c.skillDigests[name]; shipped {
			return true
		}
		body, err := os.ReadFile(filepath.Join(dir, dest, name, "SKILL.md"))
		if err == nil && bytes.Contains(body, []byte(generatedSkillMarker)) {
			return true
		}
	}
	return false
}

// HarnessSkillLocation is one descriptor-declared skill tree.
type HarnessSkillLocation struct {
	ID   string
	Path string
}

// HarnessSkillLocations discovers skill locations from wired harness spells. There is no
// compiled fallback list and no compat JSON directory any more: adding a collaborator is
// data (a spell), not a release, and a harness with no id in wired contributes nothing,
// same as it contributing no id at all.
func HarnessSkillLocations(ctx context.Context, root string, wired ...string) ([]HarnessSkillLocation, error) {
	ids, err := KnownHarnesses(ctx, wired...)
	if err != nil {
		return nil, err
	}
	seen := map[string]HarnessSkillLocation{}
	for _, id := range ids {
		d, _, err := LoadHarness(ctx, root, id)
		if err != nil {
			// A wired id that resolves to nothing (spell not registered, e.g. a
			// caller inspecting a different workspace) has no skill paths to
			// report; it is not this function's job to fail the whole listing
			// over one unresolvable entry.
			continue
		}
		for _, path := range d.Skills.Paths {
			// Use a stable harness ID in doctor's fix when hosts share a path.
			if prior, exists := seen[path]; !exists || d.ID < prior.ID {
				seen[path] = HarnessSkillLocation{ID: d.ID, Path: path}
			}
		}
	}
	locations := make([]HarnessSkillLocation, 0, len(seen))
	for _, location := range seen {
		locations = append(locations, location)
	}
	slices.SortFunc(locations, func(a, b HarnessSkillLocation) int {
		return strings.Compare(a.Path, b.Path)
	})
	return locations, nil
}

// HarnessSkillDirs returns wired-harness-declared locations for display-only callers.
func HarnessSkillDirs(ctx context.Context, root string, wired ...string) ([]string, error) {
	locations, err := HarnessSkillLocations(ctx, root, wired...)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(locations))
	for _, location := range locations {
		paths = append(paths, location.Path)
	}
	return paths, nil
}

// gradeDest grades every magus skill installed under dest, not just the anchor.
//
// Reading one skill worked only while the digest covered the whole catalog. With
// a per-skill digest that shortcut goes blind: a stale magus-run reads as current
// when magus-query happens not to have changed.
//
// Every problem found is collected, not just the first. A cosmetic finding on
// an earlier name must not hide a later skill's stale stamp. sortReasons keeps
// a stamp mismatch first.
func (c *Catalog) gradeDest(dir string, location HarnessSkillLocation) Status {
	reinstall := ReinstallHint(location.ID)
	dest := location.Path
	skills, err := c.RenderedSkills()
	if err != nil {
		return Status{Location: dest, Installed: true, Stale: true, Detail: err.Error()}
	}
	switches, err := c.hostSwitches()
	if err != nil {
		return Status{Location: dest, Installed: true, Stale: true, Detail: err.Error()}
	}
	expected := make(map[string]AgentSkill, len(skills))
	for _, skill := range skills {
		expected[skill.Name] = skill
	}
	var reasons, leftovers []string
	seen := make(map[string]bool, len(expected))
	for _, name := range c.installedSkillNames(filepath.Join(dir, dest)) {
		body, err := os.ReadFile(filepath.Join(dir, dest, name, "SKILL.md"))
		skill, shipped := expected[name]
		if err != nil && !shipped {
			// Install prunes what it can prove it wrote, and no stamp can be read here, so
			// the reinstall the other reasons name would leave this directory as it is.
			leftover := filepath.Join(dest, name)
			leftovers = append(leftovers, leftover)
			reasons = append(reasons, fmt.Sprintf("%s: %s", name, leftoverReason(filepath.Join(dir, leftover), leftover, err)))
			continue
		}
		if err != nil {
			// A skill magus cannot READ is not a skill magus can vouch for; record it and
			// move on rather than silently dropping it, which is the one answer that stops
			// a reader looking. The anchor path already reports this; the per-skill loop
			// was the half that stayed quiet.
			reasons = append(reasons, fmt.Sprintf("%s: cannot read it (%v), so its provenance cannot be checked; %s", name, err, reinstall))
			continue
		}
		// Not ours to grade: a workspace's own skill sits here by design, and grading it
		// reported drift no reinstall could clear, since install writes only the names
		// magus ships.
		//
		// BOTH conditions, and neither alone is the test. A missing marker also
		// describes an install PREDATING versioning, which must still read as stale; an
		// unshipped name also describes a skill a rename orphaned, which magus wrote.
		if !shipped && !bytes.Contains(body, []byte(generatedSkillMarker)) {
			continue
		}
		if !shipped {
			reasons = append(reasons, fmt.Sprintf("%s is no longer shipped; re-run: %s", name, reinstall))
			continue
		}
		seen[name] = true
		if st := c.gradeStamp(dest, reinstall, string(body), c.SkillDigest(name)); st.Stale {
			reasons = append(reasons, fmt.Sprintf("%s: %s", name, st.Detail))
		} else if lacks := switches.missing(filepath.Join(dir, dest, name), body); len(lacks) > 0 {
			reasons = append(reasons, fmt.Sprintf("%s lacks %s, so a host may load it when its description matches; re-run: %s",
				name, strings.Join(lacks, " and "), reinstall))
		} else if file := c.driftedFile(filepath.Join(dir, dest, name), skill); file != "" {
			reasons = append(reasons, fmt.Sprintf("%s/%s is missing or differs; re-run: %s", name, file, reinstall))
		}
	}
	var missing []string
	for name := range expected {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing) // map iteration order would otherwise make Detail nondeterministic
	for _, name := range missing {
		reasons = append(reasons, fmt.Sprintf("missing %s; re-run: %s", name, reinstall))
	}
	if len(reasons) == 0 {
		return Status{Location: dest, Installed: true, Detail: fmt.Sprintf("up to date (stamp format %s, knowledge %s)", skillStampFormat, c.schemaVersion)}
	}
	sortReasons(reasons)
	return Status{
		Location:      dest,
		Installed:     true,
		Stale:         true,
		Detail:        strings.Join(reasons, "; "),
		Leftovers:     leftovers,
		OnlyLeftovers: len(leftovers) == len(reasons),
	}
}

// leftoverReason names a directory install cannot prune and the command that removes
// it. An empty one has nothing in it to lose; one whose SKILL.md cannot be read may
// hold someone's files, so it is removed by the person after a look.
func leftoverReason(abs, rel string, readError error) string {
	if entries, err := os.ReadDir(abs); err == nil && len(entries) == 0 {
		return "empty directory left behind by a skill this magus does not ship; a reinstall leaves it, so remove it: rmdir " + rel
	}
	return fmt.Sprintf("cannot read its SKILL.md (%v), so magus cannot tell it wrote it and a reinstall leaves it; after a look, remove it: rm -r %s", readError, rel)
}

// sortReasons orders gradeDest's collected reasons so a stamp this magus cannot
// read at its schema (gradeStamp's "stale stamp (...)" wording) is never buried
// behind a lesser finding like an unreadable file or an orphaned name. Stable,
// so reasons that are equally severe keep the order they were found in.
func sortReasons(reasons []string) {
	sort.SliceStable(reasons, func(i, j int) bool {
		return strings.Contains(reasons[i], "stale stamp (") && !strings.Contains(reasons[j], "stale stamp (")
	})
}

// installedSkillNames lists the magus skill directories under path, sorted. One
// magus no longer ships is included: the host still loads it.
func (c *Catalog) installedSkillNames(path string) []string {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "magus-") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// gradeStamp judges one copy by its own stamp. The format and schema decide
// whether the line can be read. The skill-content digest decides currency.
func (c *Catalog) gradeStamp(location, reinstall, body, wantDigest string) Status {
	stale := func(detail string) Status {
		return Status{Location: location, Installed: true, Stale: true, Detail: fmt.Sprintf("%s; re-run: %s", detail, reinstall)}
	}
	format := stampVersion(stampFormatRe, []byte(body))
	if format == "" {
		return stale("installed skill has no skill-stamp-format, so this magus cannot read its stamp")
	}
	if format != skillStampFormat {
		return stale(fmt.Sprintf("stale stamp (format %s; this magus reads format %s)", format, skillStampFormat))
	}
	schemaVersion := stampVersion(schemaVersionRe, []byte(body))
	if schemaVersion == "" {
		return stale("installed skill has no knowledge-api-version")
	}
	if schemaVersion.Compare(c.schemaVersion) < 0 {
		return stale(fmt.Sprintf("stale stamp (knowledge %s; binary knowledge %s)", schemaVersion, c.schemaVersion))
	}
	d := footerDigestRe.FindStringSubmatch(body)
	if d == nil {
		return stale("installed skill has no skill-content digest")
	}
	// unreadableDigest marks a hash this binary (or the one that stamped the
	// installed file) could not compute; it is a failure, not a content value, so
	// it must never satisfy the equality check below. Without this, two catalogs
	// that both failed to hash their sources would produce equal "unreadable"
	// digests and grade the pair current, each vouching for content it never read.
	if d[1] == unreadableDigest || wantDigest == unreadableDigest {
		return stale(fmt.Sprintf("content fingerprint unreadable (installed %s, binary %s)", d[1], wantDigest))
	}
	if d[1] != wantDigest {
		return stale(fmt.Sprintf("content differs from this binary's embedded skills (installed %s, binary %s)", d[1], wantDigest))
	}
	return Status{Location: location, Installed: true, Detail: fmt.Sprintf("up to date (knowledge %s, content %s)", schemaVersion, wantDigest)}
}

// stampVersion is the version re captures from a stamp, or "" when absent.
func stampVersion(re *regexp.Regexp, body []byte) types.APIVersion {
	m := re.FindSubmatch(body)
	if m == nil {
		return ""
	}
	return types.APIVersion(m[1])
}

// Section returns the provider-neutral always-on AGENTS.md guidance as embedded, with the
// routing-index placeholder line unrendered; AgentsBlock is what a caller pastes.
func (c *Catalog) Section() string { return c.agentsSection }

// VariantSize returns the total rendered size of every skill's PRIMARY entry
// in v, stamp included, so a caller can state the context cost of an install
// without performing one. Reference files are opened separately.
func (c *Catalog) VariantSize(v tier.SkillVariant) (int64, error) {
	defs, err := c.EmbeddedSkills()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, def := range defs {
		rendered, err := c.Render(def, v)
		if err != nil {
			return 0, err
		}
		total += int64(len(c.StampSkill(rendered.Name, c.RenderSkill(rendered), v)))
	}
	return total, nil
}

// The values types.Skill.Source carries.
const (
	skillSourceShipped = "shipped"
	skillSourceLocal   = "local"
)

// SkillQuery narrows the catalog by canonical name.
type SkillQuery struct {
	Name string
}

// Offered lists each shipped and workspace-authored skill once, sorted by name.
// Current requires both files to match in every installed location.
func (c *Catalog) Offered(ctx context.Context, root string, wired []string, q SkillQuery) ([]types.Skill, error) {
	locations, err := HarnessSkillLocations(ctx, root, wired...)
	if err != nil {
		return nil, err
	}
	shipped, err := c.offeredShipped(root, locations)
	if err != nil {
		return nil, err
	}
	local, err := c.offeredLocal(root, locations)
	if err != nil {
		return nil, err
	}
	all := slices.Concat(shipped, local)
	slices.SortStableFunc(all, func(a, b types.Skill) int {
		return strings.Compare(a.Name, b.Name)
	})
	if q.Name == "" {
		return all, nil
	}
	var picked []types.Skill
	for _, s := range all {
		if s.Name == q.Name {
			picked = append(picked, s)
		}
	}
	if len(picked) == 0 {
		return nil, unknownSkillError(q.Name, all)
	}
	return picked, nil
}

func (c *Catalog) offeredShipped(root string, locations []HarnessSkillLocation) ([]types.Skill, error) {
	skills, err := c.RenderedSkills()
	if err != nil {
		return nil, err
	}
	var installed []string
	for _, loc := range locations {
		if c.hasMagusOwnedSkill(root, loc.Path) {
			installed = append(installed, filepath.Join(root, loc.Path))
		}
	}
	out := make([]types.Skill, 0, len(skills))
	for _, skill := range skills {
		current := len(installed) > 0
		for _, dir := range installed {
			if c.driftedFile(filepath.Join(dir, skill.Name), skill) != "" {
				current = false
				break
			}
		}
		out = append(out, types.Skill{
			Name:        skill.Name,
			Description: skill.Description,
			Source:      skillSourceShipped,
			Body:        strings.TrimLeft(docs.StripFrontmatter(string(c.installBytes(skill))), "\n"),
			Current:     current,
		})
	}
	return out, nil
}

func (c *Catalog) driftedFile(dir string, skill AgentSkill) string {
	for _, f := range c.installFiles(skill) {
		got, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil || !bytes.Equal(got, f.body) {
			return f.name
		}
	}
	return ""
}

func (c *Catalog) offeredLocal(root string, locations []HarnessSkillLocation) ([]types.Skill, error) {
	seen := map[string]bool{}
	var out []types.Skill
	// locations is sorted by path, so the copy a name resolves to is stable when two
	// harness directories carry the same local skill.
	for _, loc := range locations {
		entries, err := os.ReadDir(filepath.Join(root, loc.Path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("agent: read %s: %w", loc.Path, err)
		}
		for _, e := range entries {
			name := e.Name()
			if _, shipped := c.skillDigests[name]; !e.IsDir() || shipped || seen[name] {
				continue
			}
			rel := filepath.Join(loc.Path, name, "SKILL.md")
			raw, err := os.ReadFile(filepath.Join(root, rel))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("agent: read %s: %w", rel, err)
			}
			if bytes.Contains(raw, []byte(generatedSkillMarker)) {
				continue
			}
			fm, ok := docs.ParseFrontmatter(string(raw))
			if !ok || fm.Description == "" {
				return nil, fmt.Errorf("agent: %s has no frontmatter description, so no host can list it", rel)
			}
			seen[name] = true
			out = append(out, types.Skill{
				Name:        name,
				Description: fm.Description,
				Source:      skillSourceLocal,
				Body:        strings.TrimLeft(docs.StripFrontmatter(string(raw)), "\n"),
				Current:     true,
			})
		}
	}
	return out, nil
}

func unknownSkillError(name string, offered []types.Skill) error {
	folded := strings.ToLower(name)
	type candidate struct {
		name string
		dist int
	}
	var near []candidate
	seen := map[string]bool{}
	for _, s := range offered {
		if seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		other := strings.ToLower(s.Name)
		d := hint.Distance(folded, other)
		if d <= hint.Threshold(name) || strings.Contains(other, folded) || strings.Contains(folded, other) {
			near = append(near, candidate{s.Name, d})
		}
	}
	if len(near) == 0 {
		return fmt.Errorf("agent: no skill named %q, and none of the %d offered is near it", name, len(seen))
	}
	slices.SortFunc(near, func(a, b candidate) int {
		if a.dist != b.dist {
			return a.dist - b.dist
		}
		return strings.Compare(a.name, b.name)
	})
	names := make([]string, len(near))
	for i, n := range near {
		names[i] = n.name
	}
	return fmt.Errorf("agent: no skill named %q, near matches: %s", name, strings.Join(names, ", "))
}

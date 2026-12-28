---
title: Conventions
description: "How to read the magus docs: placeholders, shell commands, runnable examples, admonitions, code-block titles, and auto-generated pages."
tags: [conventions, documentation, placeholders, examples, style, reference]
---

# Conventions

A few conventions run through every page on this site. This page is the key.

## Placeholders

Angle brackets mark a value you replace with your own; never type the brackets:

```sh
magus run <target>
magus self completion <shell>    # e.g. bash, zsh, fish
```

`<target>`, `<path>`, `<shell>`, `<name>` and the like are stand-ins, not literal text.

## Command synopsis notation

Every synopsis on this site and in `magus <verb> -h` and the manpages uses the
same five marks. This is the whole vocabulary:

| notation     | means                                     | example                                               |
| ------------ | ----------------------------------------- | ----------------------------------------------------- |
| `<value>`    | required; replace it                      | `magus run <target>`                                  |
| `[thing]`    | optional; omit the brackets if you use it | `magus ls [flags]`                                    |
| `<a\|b\|c>`  | required, and one of these exact words    | `magus self completion <bash\|zsh\|fish\|powershell>` |
| `<value>...` | repeatable; one or more, space separated  | `magus describe file <path> [<path>...]`              |
| `word[s]`    | the `s` is optional; both spellings work  | `magus describe spell[s]`                             |

The last one is the only place square brackets do NOT mean "optional argument":
`spell[s]` means `magus describe spell` and `magus describe spells` are the same
command, not that `s` is a separate thing you can pass.

Combining them reads left to right, so `[<path>...]` is "optional, and if you give
it, one or more paths":

```sh
magus run <target> [flags] [project...]
magus describe file <path> [<path>...] [flags]
```

`[flags]` and `[args]` are categories rather than placeholders: there is nothing
called "flags" to substitute. Run the command with `-h` to see which it accepts.

A bare `--` ends magus's own arguments; everything after it is passed through
untouched to whatever the target runs:

```sh
magus run test libs/foo -- -run TestX
```

Values are written `--flag <value>` in synopses, but every magus flag also accepts
`--flag=<value>`, `-flag <value>` and `-flag=<value>`. Pick whichever reads
better; they parse identically.

Some flags take a comma-separated list, which is written as one value. Spaces
around the commas are trimmed and empty entries are ignored:

```sh
magus server status --probe=mcp,liveness
```

A few take a structured value spelled `key=<value>` pairs, comma separated. Where
a pattern is accepted it is always the same three types:

```sh
magus watch --ignore type=glob,pattern='**/node_modules/**'
magus where --filter type=regex,pattern='^libs/'
```

## Shell commands

Two tags, and the difference is whether you are meant to copy the block or read it.

A `` ```sh `` block is a **command block**. It omits the shell prompt, so you can copy the
whole thing as-is with no leading `$` or `>` to strip. A `#` comment on or after a line
shows expected output or an aside:

```sh
magus version
# magus <version> (<commit>) built <date>
```

Where the real output carries a value that changes between builds or between machines
(a version, a commit, a duration, a cache key), the comment shows the SHAPE with
placeholders in it, not one machine's answer. A pasted-in literal goes stale silently;
a shape does not.

A `` ```console `` block is a **session transcript**: a command and the output it actually
produced, with the `$` prompt kept because that is what separates the two. You read these
rather than copy them. Several are captured from real runs against a fixture workspace and
re-injected on every build, so they cannot drift from what the command prints
([`cmd/magus-examples`](https://github.com/egladman/magus/blob/main/cmd/magus-examples/main.go)).

Both rules are enforced by `magus run conventions docs`, so a prompt cannot creep into a
copyable block and a pinned version cannot creep into example output
([`docs/lib/conventions.buzz`](https://github.com/egladman/magus/blob/main/docs/lib/conventions.buzz)).

Windows examples are shown in PowerShell and labeled as such.

## Reading Buzz: the backslash

Buzz code on this site is full of names like `fs\readFile` and `magus\project`. The
backslash is namespace access: it reaches into a module. Most languages spell this
with a dot, so it is the one piece of syntax worth knowing before you read anything
else here.

Buzz uses both separators, and the distinction is what they reach into:

```buzz
final body = fs\readFile("VERSION");   // backslash: a function IN the fs module
ctx.needs(build);                      // dot: a method ON the ctx value
```

Backslash reaches into a **module**; dot reaches into a **value** you already have.
So `proc\exec` is the `exec` function the `os` module provides, while `site.docPages`
is a field on the `site` object. A module name never appears on the left of a dot,
and a variable never appears on the left of a backslash.

The full module list is the [standard library reference](reference/buzz/index.md).

## Runnable examples

Some Buzz code blocks are live. They carry a bar above (**Open in Playground**, and a
copy button) and a **Run** button below; Run executes the snippet in your browser via
the same WebAssembly build of Buzz the [playground](playground.html) uses, and the output
lands in a panel under the block. Nothing is sent anywhere; there is no server in this
loop, and no install. Blocks without the bars are illustrative only. (With JavaScript
off, every block is plain, copyable text.)

This one is live. Press Run:

<!-- magus-run -->

```buzz
import "std";
import "strings";

// Target names are written in snake_case and exposed in kebab-case, so the target
// `go_build` is the one you invoke as `magus run go-build`.
std\print(strings\kebabCase("go_build"));
std\print(strings\kebabCase("buildPlayground"));
```

An author opts a block in with an HTML comment on the line directly above the fence:

````md
<!-- magus-run -->

```buzz
std\print("hello");
```
````

There are two markers. `<!-- magus-run -->` evaluates the snippet and shows what it
printed, which suits standard-library examples. `<!-- magus-run-recorder -->` is for
magusfile and spell examples: those fork real tools, which a browser cannot do, so it
runs the snippet in dry-run and reports the tool invocations it WOULD have triggered as
a trace. Both are wired in
[`libs/ssg/rewrite.buzz`](https://github.com/egladman/magus/blob/main/libs/ssg/rewrite.buzz) (the
marker becomes a `data-magus-run` attribute at build time) and driven by
[`docs/src/site/run-example.ts`](https://github.com/egladman/magus/blob/main/docs/src/site/run-example.ts).

## Admonitions

Call-outs are rendered from GitHub-style alert blockquotes and carry a colored accent
per type:

> [!NOTE]
> Context worth knowing, but not a warning.

<!-- -->

> [!WARNING]
> Something that can bite you if ignored.

The types are `NOTE`, `TIP`, `IMPORTANT`, `WARNING`, and `CAUTION`.

### Author's notes

Every other sentence on this site speaks for magus: it says what magus does, and a reader
can hold magus to it. An author's note is the one exception. In it Eli, who writes magus,
describes a personal setup or habit in the first person, and it promises nothing about the
product:

> [!AUTHOR]
> I keep a second checkout of magus that never leaves main, so the repositories I connect
> to it lint against what has merged, not what I am in the middle of.

Write one as an alert of type `AUTHOR`:

```markdown
> [!AUTHOR]
> I keep a second checkout of magus that never leaves main.
```

- **What it renders as.** An aside with a dashed frame, titled "Author's note", with a
  byline saying it is personal practice. Its body is set in italics. GitHub has no
  `AUTHOR` alert, so there it shows as a plain blockquote with the marker visible.
- **What proofread allows in it.** The `first-person` rule
  ([PRF1005](reference/proofread/first-person.md)) reports `I`, `me` and `my` on a reference
  page or a guide, and leaves the lines of an author's note alone. Quoted words and code
  are mentions, so a reader's question in quotes passes anywhere. Every other rule still
  judges the note.
- **When to write one.** When a page is better for knowing what its author does: a setup
  run every day, or the habit behind a choice. Not for a recommendation: a step the
  reader should take belongs in the page's own voice, where magus stands behind it.
- **Where it is not needed.** The design pages and blog posts argue in the author's voice
  throughout, and neither is held to `first-person`.

## Footnotes

An aside that would break the flow inline is written as a footnote: a bracketed
superscript like this[^example] links to a short note at the foot of the page, which
links back. The generated module reference uses them to flag methods that also exist
in Buzz's own standard library without cluttering each signature.

Reach for a footnote when a sentence needs a source, a caveat, or a pointer that
would derail it inline: a citation or external reference, an edge case that qualifies
the claim, or a "see also" that is worth keeping but not worth interrupting the
thought. Prefer a footnote over a parenthetical that runs long, and over dropping the
detail entirely.

[^example]: Authored as `text[^label]` in the prose, with a matching `[^label]: note`
    line anywhere in the file.

## Cross-links

Nobody hand-maintains the links between these pages. Three passes add them while the
site is built:

- **Glossary terms.** The first linkable occurrence of each term from the
  [glossary](glossary.md) on a page becomes a link to its entry. First occurrence only,
  so a page that leans on a term gets one quiet link rather than a field of them, and
  never inside a code block or an existing link.
- **Code entities.** Inline code that names a diagnostic code, a CLI command, a config
  key, or a stdlib method (`` `MGS1002` ``, `` `magus affected` ``, `` `fs\glob` ``)
  links to its reference page.
- **Convention hints.** Each rendered convention marker (an admonition title, a
  code-block caption, the first angle-bracket placeholder) grows a small `?` that links
  back to the matching section of this page.

All three bake the target's one-line definition into the link as a `data-def` attribute.
That is what the hover popover reads: it never fetches anything, it reads the text
already in the page. On a touch device, where there is no hover, the same content opens
as a panel below the paragraph instead. With JavaScript off, every one of them is still
an ordinary link to the page that defines the thing, so nothing is lost but the
shortcut.

The whole-docs view runs the other direction: the glossary page lists, per term, every
page that references it. That is an aggregate over every page, so it is computed
after every page has been walked.

## What runs when

Almost everything on these pages is decided at build time and shipped as plain HTML:
footnotes and their back-links, all three kinds of cross-link and their definitions, the
table of contents, breadcrumbs, reading time, the auto-generated chip, and the
`Last updated` provenance line. There is no client-side rendering step and no API behind
this site; it is a static tree of files.

A few things are deliberately left to the browser, each for its own reason:

| feature             | why it is not precomputed                                                                                                                                                                                                           |
| ------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| syntax highlighting | highlight.js colors the fenced blocks on load so they track your light/dark theme; the markup ships uncolored and legible                                                                                                           |
| runnable examples   | the Buzz WebAssembly module is a large download, so it loads only if you press **Run**                                                                                                                                              |
| relative timestamps | `Last updated` ships as an absolute date and is swapped to "3 days ago" in the browser. A build-time relative date would change every day, which would make the rendered site differ from the committed one and trip the drift gate |

Each is additive. With JavaScript off you get uncolored code, plain fenced text where a
diagram would be, an absolute date instead of a relative one, and no Run button, but never a
blank page.

## Code-block titles

A fenced block can carry a filename or label in a small caption bar above it, so you
know which file a snippet belongs in (for example a `magusfile.buzz`).

## Diffs

A `` ```diff `` block shows a change: added lines (leading `+`) render as a green band,
removed lines (leading `-`) as a red one.

```diff
 export fun ci(ctx: magus\Context, args: [str]) > void {
-    ctx.needs(lint);
+    ctx.needs(lint, test);
 }
```

## Auto-generated pages

Pages built from source (the [module reference](reference/buzz/index.md), the
[spell reference](concepts/spells.md), the [man pages](reference/manpage/magus.md), and the
[configuration reference](reference/config.md)) lead their tag row with this chip:

<div class="post-tags" aria-label="Example chip">
  <span class="tag generated" data-tooltip="Auto-generated from source; edit the generator, not this page" title="Auto-generated from source; edit the generator, not this page">auto-generated</span>
</div>

It is filled rather than outlined so it reads as a status, not a topic, next to the
topical tags beside it. Edit the generator, not the page; a hand edit is overwritten on
the next build.

## Page shape

Every hand-written page opens the same way, so a reader and a script each find the same
thing in the same place. `magus run lint docs` refuses a page that departs from it:

```md
---
title: <the page's name>
order: <a number, optional; or page_type: overview>
description: <one or two sentences, ending with a period.>
tags: [<topics>]
aliases: [<old paths>, optional]
---

# <the title, word for word>
```

- **Keys in that order.** The description sits where every other page keeps it, and
  `aliases` trails because only a page that moved has any.
- **The description ends with a period.** Search results and link previews show it as a
  sentence.
- **The H1 is the title.** The title names the page in the browser tab, search and every
  index; the H1 names it on the page. A reader who followed one should land on the other.
- **Pages link pages by relative `.md` path**, never by their published URL. A relative
  link is checked by this lint and the build, works in a local preview and on GitHub, and
  points at the same version of the docs the reader is on. The hosted console is an app,
  not a page, so a link to it stays absolute.

Generated pages are their generator's to fix, and skip these checks.

## Prose punctuation and headings

Hand-written Markdown anywhere in the repository keeps to plain punctuation, and
`magus run conventions .` refuses a file that departs from it
([`hack/lint/markdown-proofread.buzz`](https://github.com/egladman/magus/blob/main/hack/lint/markdown-proofread.buzz)):

- **No typographic characters outside code.** No em or en dash, curly quote or ellipsis
  character: each has a plain spelling anyone can type and search for.
- **No hyphen standing in for a dash.** A hyphen spaced between words (`a - b`), or a
  doubled one (`a -- b`), leaves the reader to guess how the two halves relate. Name it: a
  colon before an explanation or a list, a semicolon between two related clauses, commas
  or parentheses around an aside, or two sentences. A list marker, a table cell holding
  only `-`, and anything in code are not dashes, so a command's `--` goes in a code span.
- **Headings in sentence case.** After the first word, only proper nouns, acronyms and
  identifiers are capitalized.

Generated Markdown is its generator's to fix, and skips these checks too.

## Architecture decision records

Every page in `docs/decisions/` named `NNNN-<slug>.md` is an ADR, and every ADR follows
one template, so a reader finds the same thing in the same place on each:

```md
---
title: "ADR NNNN: <lowercase title>"
order: <NNNN as a number>
description: <one paragraph>
tags: [adr, decision, <topics>]
status: <draft, accepted, rejected or superseded (ADR NNNN)>
date: <YYYY-MM-DD>
supersedes: <what this replaces, optional>
---

# ADR NNNN: <lowercase title>

## Context

## Decision

## Alternatives

## Consequences

## Open questions

## Amendments

### <YYYY-MM-DD>: <what changed>
```

- The front matter's `title` carries the file's number and a title that starts lowercase;
  `order` is that number, so the pages sort as they were written; `tags` include `adr`.
- The H1 repeats the title.
- `status`, `date` and `supersedes` follow `tags`, before `aliases`. `status` is one of
  _draft_, _accepted_, _rejected_ and _superseded (ADR NNNN)_, which names the record that
  replaces it, optionally followed by a parenthetical, such as `accepted (partly
  implemented)`. A draft is edited in place. A stable release refuses while any record is
  draft, and once a record ships in one, `pr-decisions` holds its text: it changes only by a
  dated H3 under Amendments or by a superseded status. A page that already says _proposed_
  reads as draft. `date` is the day the ADR was written, as a real `YYYY-MM-DD`. `supersedes` is there only when the ADR replaces
  something, and names it the way a sentence would. The site prints all three under the
  title, so the page body carries no Status, Date or Supersedes bullet.
- The H2 sections are exactly Context, Decision, Alternatives and Consequences, in that
  order, then Open questions if any remain, then Amendments last. Any further structure is
  an H3 under one of them (numbered parts of a decision, each option weighed, when to
  revisit), so the H2 list is the same on every page.
- Each amendment is an H3 under Amendments that opens with its date:
  `### 2026-09-29: <what changed>`.
- A table whose last column is `State` uses only _done_, _in progress_, _planned_,
  _proposed_ and _not built_, each optionally followed by a parenthetical, such as
  `in progress (#550)`.

`magus run conventions docs` enforces all of it as the `adr-template` rule
([`docs/lib/adr.buzz`](https://github.com/egladman/magus/blob/main/docs/lib/adr.buzz)).

## Design pages

Every page in `docs/design/principles/` and `docs/design/judgment/` states one design
principle or judgment call, and every one follows one template, so a person or an agent
checking a change against them finds the rule, its enforcement and its examples in the
same place:

````md
---
title: <the principle, sentence case>
order: <position in its group>
description: <the rule in one sentence>
tags: [design, <principle or judgment>, <topics>]
---

# <the principle, sentence case>

<the argument: why the rule exists and the failure it prevents>

## Enforced by

## Good

```<lang>
<a real example>
```

## Bad

```<lang>
<a real example>
```

<why it is bad>

## See also
````

- `order` sorts the page within its group, and `description` is the line the index in
  `docs/design.md` prints beside the title. `design-index-generate` rewrites that index
  from the front matter, so a new page appears there on the next `magus run generate docs`.
- The argument comes before Enforced by and may carry H2s of its own, not H3s.
- The H2 sections are exactly Enforced by, Good, Bad and See also, in that order.
  Enforced by names the test, lint, guard rule or review step that holds the rule; a rule
  with nothing yet says so and is listed in `docs/design/strained.md`.
- Good and Bad each hold at least one fenced example, taken from this repository or from
  the tool the page argues against, and Bad ends with a sentence saying why.
- An example stays inline and short: the page is the unit a person or an agent
  loads, and the example is the contract. Name where it came from and link the
  package or directory that holds the rest
  (`https://github.com/egladman/magus/tree/main/<dir>`), never a line number that
  drifts.
- The pages are opinionated and may speak in the first person.

`magus run conventions docs` enforces the shape as the `design-template` rule
([`docs/lib/design.buzz`](https://github.com/egladman/magus/blob/main/docs/lib/design.buzz)).

## Glossary term pages

Every term in the [glossary](glossary.md) has its own page, `docs/glossary/<slug>.md`, so a
diagnostic, a review comment or another page can cite one definition at a stable address.
Every term page follows one template:

```md
---
title: <Term>
order: <its place in its group, as a number>
description: "<the definition in one or two sentences, ending with a period>"
tags: [glossary, <group>]
---

# <Term>

<what the word means in magus>

## Elsewhere

<what the word means in the wider industry, and how magus's meaning differs>

## Example

<one real command or code block>

## Used in

<!-- BEGIN GLOSSARY USAGE ... -->
<!-- END GLOSSARY USAGE -->

## See also

- <links>
```

- The file name is the title's heading slug (`Output reference` is `output-reference.md`,
  `MAGUS.md` is `magusmd.md`), which is also the anchor the term had when the glossary was
  one page. The index in `glossary.md` keeps that anchor on each term's heading, so an old
  `glossary.md#<slug>` link still lands on the term.
- `tags` open with `glossary`, then one group: `core-model`, `execution-and-caching`,
  `telemetry-and-health`, `insight-and-knowledge`, `design-and-scope`, `agents`,
  `sessions-and-leases` or `console`. The index lists each group in `order`.
- The definition comes first and is magus's own. Elsewhere is there only when the word
  means something different outside magus: name the source (a tool, a vendor, a spec), say
  what it means there, and say how magus differs. It clarifies the other meaning and never
  adopts it.
- Example holds at least one fenced block that runs today.
- Used in is generated: `magus run glossary-usage-generate:rw docs` fills it from the
  knowledge graph with the docs sections and code types that carry the term. Edit the
  generator, not the block.
- The description is what the glossary index and every term link's popover show.

`magus run glossary-index-generate:rw docs` rewrites the index from the pages' front matter,
and `magus run conventions docs` enforces the template as the `glossary-term` rule
([`docs/lib/dictionary.buzz`](https://github.com/egladman/magus/blob/main/docs/lib/dictionary.buzz)).

## Library introductions

Open a library README with what a caller uses the library for. Keep the first
paragraph within 60 words. Follow it with a concrete example or a link to the
test that shows how to make a change. Leave full API lists in the source.

The Markdown check applies the opening paragraph rule to `libs/*/README.md`.
Nested examples and benchmark reports keep their own format.

## Writing rules

Hand-written Markdown, every pull request's title and description, review replies, doc
comments and the text an agent loads read as plain technical writing: a reader
understands each sentence without the request, the conversation or the tool behind it.
The checks are a Go package, proofread, in
[`libs/proofread`](https://github.com/egladman/magus/blob/main/libs/proofread);
the `proofread` command runs it. The guard's `pull-request-text` rule runs it on a
pull request description and on a reply an agent posts, and the `pr-description` check
runs it on every pull request, so the two cannot disagree. A person runs it on a draft
before posting. [ADR 0008](decisions/0008-plain-writing.md) holds the
design.

[Each rule has a page](reference/proofread/index.md): what it catches, why, its default
decision on each kind of text, and its `PRF` code. A finding names the rule and the code
and links to that page.

### Kinds

A rule judges text by what the text is for.

| Kind                 | Text                                                         |
| -------------------- | ------------------------------------------------------------ |
| `reference`          | a hand-written page a reader looks things up in              |
| `guide`              | a procedural page, under `docs/guides/`                      |
| `change-description` | a pull request: its title on the first line, its description |
| `review-reply`       | a review comment, a review's body or a reply in a thread     |
| `agent-brief`        | Markdown an agent loads as written, such as AGENTS.md        |
| `agent-compact`      | grammar-free text only an agent reads: a skill's short form  |
| `skill-template`     | a template that renders a short and a full form of a skill   |
| `doc-comment`        | one symbol's doc comment, read from the symbol index         |

### Decisions

Each rule ships a default decision per kind, `deny` or `advise`, the two words a guard
rule's default takes. A caller refuses text on a `deny`, reports an `advise` once and
lets the text through, and never sees a rule that is `off`.

A repository changes any of them with a decisions table: a file that sets a rule
`off`, `advise` or `deny` for everything judged, or for the files a glob matches, the
way `magus\guard.builtins` sets a built-in guard rule. A glob entry is an exemption and
carries its reason, as a guard override does. There are no named profiles; a table is
the one spelling.

House style ships `off`. It is the set of rules that encode one repository's
conventions rather than plain writing: the glossary (`terms`), the present
tense with no author (`tense`), no credit to a tool (`attribution`), plain ASCII
typography (`dash`, `ascii`), the doc-comment budgets, and the agent-instruction budgets.
This repository turns them on in `hack/policy/proofread.buzz`, with a reason beside every
entry. With no table, proofread holds text to shape, tone, claims and the
generated-writing tells alone, which suits a repository that has not chosen a house
style.

The findings are a contract: `{source, kind, rule, code, decision, message, match, url}`.
Any command that writes the same array, such as a team's own style checker, feeds the
same guard rule and the same decisions table.

### The shape of a description

A change description is read by a reviewer now and by whoever follows the squash commit
to it later, a teammate or contributor who was not there, so it opens with what the
change set out to do and why, then what it changes, then what a reviewer should weigh.
It stays short and in the author's own words.

| Part              | Required                            | What it holds                                                                                              |
| ----------------- | ----------------------------------- | ---------------------------------------------------------------------------------------------------------- |
| Lead (no heading) | yes                                 | The intent: what the change set out to do and why, and how the work came up, in one to three sentences.    |
| What changes      | yes                                 | One bullet per theme of what the code does, present tense, each backed by an output ref, a test or a path. |
| Considerations    | when a reviewer needs more to weigh | One bullet each: the alternative set aside, a constraint, a risk, unfinished work; never what was run.     |

Unfinished work under Considerations is an unchecked GitHub task that opens with what is
missing, so a draft's next steps stay legible and cannot read as done:
`- [ ] Not done: the Windows path.`

The lead is at least 12 words and states the intent. A lead that opens on the defect
names a purpose within two sentences (`lead-context`). A change in a series names the
destination and its own place in it. Headings after the lead are sentence case. The
stock labels a reply generator emits
(`Summary`, `Test plan`, `Overview`), a bold label opening a bullet, an opener that
answers a request (`This PR`, `Here's`, `I've`) and a reference to a conversation
(`as discussed`) stay refused, because they answer a prompt the reader never saw
(`reply-voice`). The word budget applies to everything after the lead, so cutting words
never removes the origin or the reason.

### Claims and evidence

A sentence that states a measurement (`410ms to 260ms`, `7 of 50`), a comparison
(`faster`, `fewer`), a completion (`fixes`, `no longer flakes`) or an absolute about
behavior carries its evidence in the same sentence or bullet: a code span naming the
command, test or benchmark, a link, or an output ref (`claim`). A claim covers exactly
what was measured. A judgment call is labeled as one, with its reason. A sentence opening
`Not measured`, `Not tested` or `Untested` states what is not known, beside the claim it
limits and never under Considerations.

A softener on a claim (`might fix`, `may help`, `probably`, `aims to`) stays refused
(`hedge`): it lets a claim stand with no evidence. A `may` that grants a permission or
states a contract (`a workspace may declare`) is not a hedge. In this repository the
guard also resolves every output ref a description cites, and refuses one that does not
exist or names a failed run.

### Tone

The tone rules describe a situation, never a person or the earlier code's character:
"the cache kept the old key after a rename", not "the cache was broken". Each names the
posture it catches and how to say the same fact.

- `condescension`: no word that tells the reader how hard a step should feel or what
  they should already know (`obviously`, `of course`, `simply`, `easy`).
- `blame`: no person or past work as the subject of a fault (`should have`, `forgot to`,
  `sloppy`).
- `verdict`, `absolute`, `intent` and `credit` advise: a judgment word standing in for
  the behavior (`messy`), `never` or `nobody` about the past, a motive given to a tool
  (`pretends`), and a removal that names nothing the old design was for.

`blame` denies and the other four advise, because the words they catch also state
contracts elsewhere ("never returns nil"); each moves to `deny` only after it has fired
on real text and every firing was right.

### Review replies

A reply takes the tone rules and four of its own. A reply does not open by
contradicting (`No,`, `Actually,`, `As I said`; `reply-opener`), labels a
recommendation as a judgment and gives its reason (`judgment-as-fact`), states a doubt
once instead of stacking softeners or apologizing before a valid point
(`stacked-hedge`), and offers a call by the fourth reply of one author in a thread
(`long-thread`, which needs the thread length the caller passes in). Reading a thread is
provider I/O, so the guard passes none and `long-thread` stays silent there.

### Generated-writing tells

The deterministic checks of the `stop-slop` and `humanizer` skills run in proofread, so
a skill spends no tokens on them. They refuse chatbot residue (`leak`, `chatbot`),
announcements standing where the point should be (`signpost`, `closer`), weight asserted
with nothing named (`vague`), words chosen to sound significant (`buzzword`, with
`buzzword-weak` advising on those that have an ordinary sense), throat-clearing and
filler (`filler`, `wordy`), a claim made by denying its opposite (`contrast`), runs of
sentences of six words or fewer (`staccato`) and a participle clause that claims significance
(`ing-tail`). What stays in a skill is the judgment no rule sees: a claim with no
specific behind it, and padding.

### Other rules

- `terms`: one spelling per glossary term, such as `subagent`.
- `attribution`: no credit to a tool and no account of how the work was made
  (`Co-Authored-By`, `Generated with`, `after several iterations`). Agents, subagents,
  prompts and sessions are what magus is about, so a page names them freely; in a pull
  request an agent that found or fixed something, or `this session`, is the story of the
  work and is refused.
- `tense`: the present tense, describing the code after the change, with no `will`. A page
  may speak as the project (`we believe`), but no author is the actor of a change
  (`we added`), and a pull request names no author at all.
- `third-person`: a pull request, commit, issue, changelog entry or review is published as
  its author, who is `I` there. It names neither the author nor `the person` or `the user`
  stating a decision (`the person ruled`, `per the person`); it gives the reason, or links
  the decision record. The guard and the `pr-description` check pass the head commit's
  author name, and `hack/policy/proofread.buzz` holds the designators.

Hand-written text an agent loads, such as AGENTS.md, is `agent-brief` and meets three
more rules: no sentence over 25 words (`terse-sentence`), no paragraph or list item over
60 (`terse-paragraph`), and no phrase with a shorter equivalent (`wordy`, such as
`in order to` for `to`). What a skill's short form shows is `agent-compact`: only an agent
reads it, so it needs no grammar, and its rules ask for fewer tokens instead (one fact
per line, no articles or filler, no bold or tables, negation spelled as a word). In a skill body
under `internal/agent/skills/`, text inside an `{{if .Full}}` arm is in the full form only
and meets the rules above alone, plus `bare-rule`. In a skill a rule is only what magus
enforces (a guard, workspace or lint rule, a diagnostic, or a rule id) and everything
else a skill asks of an agent is an instruction, so `bare-rule` refuses `rule` in either
form unless a qualifier or a rule id in code names the mechanism.

A guide is a procedure the reader follows with a terminal open: every page under
`docs/guides/`, which holds the setup and migrating pages too. The `guide` kind holds it
to rules on top of the reference ones: it addresses the reader as you, with no `we`,
`us` or `our` (`second-person`); each step of a numbered procedure opens with its verb,
never an article, a pronoun, `You` or a bare code span (`step-verb`), while a numbered
list with no imperative step is ordered facts and is left alone; and no word tells the
reader a step is easy (`condescension`: `easy`, `simple`, `obviously`, `of course`,
`clearly`, `please`, and `just` before a verb).

The `banned-words` lint rule holds hand-written Go, Buzz, Markdown, TypeScript, CSS,
HTML, YAML, proto and txtar files to four bans: `surface` as a noun, where the verb in
`surfaces an error` passes, `lane`, `corpus`, and `recipe`. Each finding names what to write
instead: what the thing is, `write paths`, `the cases`, or a Spec, target, or the steps.

Quoted text and code are mentions, not use, so a page can name the words a rule refuses.
The guard and the check also ask, as advice that fails nothing, why a pull request touches
a project or top-level package its description never names.

## Reading time

Longer pages show an estimated reading time near the top. Nothing is measured about you:
it is computed from the Markdown source at build time and baked into the page, so it is
the same number for every reader.

It is not a raw word count. Prose is counted at 220 words per minute, a line of code at
two seconds (code is read deliberately, not skimmed), and an image or diagram at ten
seconds, so a code-heavy page gets a truer estimate than its word count would suggest.
Pages under about 45 seconds get no chip at all. The whole calculation is
[`readingTime` in `docs/engine/meta.buzz`](https://github.com/egladman/magus/blob/main/docs/engine/meta.buzz#L49).

## Recovering a checkout binary

If the host requests trust for a checkout, review that checkout and resolve
the host's trust prompt first. For a missing checkout binary, follow the
bootstrap command in the guard denial. For a binary that cannot load the
working tree, use the command the denial names. A binary that loads the tree
but was built from another contract is refused nothing by the guard; the job
store refuses its writes with MGS1021, so rebuild it before writing a job.

If the guard says the binary matches the working tree but names a different
job authority, a human can recover in a terminal. Change to the checkout in
the denial and replace the example job ID below with the ID it names.

```sh
job=example-job
git status --short
git diff --cached --name-status
git rev-parse HEAD
./magus describe job "$job" -o json
```

Confirm HEAD is the intended checkpoint. If the generated contract is still
staged, replace the two example paths with the exact generated paths under
review. Identify their generating sources and review the staged patch.

```sh
set -- path/to/first-output path/to/second-output
./magus describe file "$@"
git diff --cached -- "$@"
git diff -- "$@"
```

The last command must print nothing because a path-scoped commit uses the
working copies. Stop for conflicts, uncertain provenance, or failed checks.
When the outputs match the intended committed sources and the checks pass,
commit the reviewed paths. Skip this step if HEAD already carries the contract.

```sh
git commit --only -m "regenerate the checkout contract" -- "$@"
```

Once the intended checkpoint is committed, advance the job from that checkout.
Run each command after the preceding one succeeds.

```sh
./magus job advance "$job"
./magus describe job "$job" -o 'template={{.job.authority}}'
git rev-parse HEAD
```

The two revisions must match before the worker retries the refused call.
Review each affected job before advancing it.

A job that records no checkout, such as a read-only job forked without
`--checkout`, is judged in the checkout it was forked in, which its job store
names. When the session's binary cannot load the job's authority, the hook
hands each call to that checkout's `./magus` while a live job pins it, as it
does for a call that lands in a job checkout. When that binary is unpinned or
gone, the denial says so. Give the job a checkout of its own with
`./magus job fork <job> --checkout <dir>`, or end it.

When this repository's binary cannot load its sources or current store schema,
run `./magus buzz hack/dev/bootstrap-checkout.buzz -- --recover`.
Recovery stops the daemon and relinks the binary from the current working tree.
It permits uncommitted changes and leaves installed skills and hooks untouched.
Resolve any local installation conflicts, then run `./magus run go-build .`
to install and verify the harnesses. Commit and
validate the source and generated outputs before relying on a clean build.

For a guard change spanning Go and Buzz, land the Go implementation first,
regenerate its outputs through the declared targets, commit them, and rebuild
the checkout binary. Then change the Buzz policy that calls the new behavior,
check it, and commit it. Restart the daemon after placing the new binary.

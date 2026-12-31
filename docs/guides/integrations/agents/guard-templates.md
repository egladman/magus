---
title: Guard hook templates
description: The Buzz hook templates Claude Code and Codex run for the magus guard, the checkpoint and the post-compaction brief, with the knobs that adapt them to a host, the version marker that tells you when your copy is stale, and the full source of each.
tags: [agents, guard, hooks, templates, claude code, codex]
---

# Guard hook templates

The canonical sources sit in
[`docs/guides/integrations/agents/`](https://github.com/egladman/magus/tree/main/docs/guides/integrations/agents).
The binary embeds these scripts and their shared helper. `magus agent harness install`
writes the host configuration and copies of the sources into the workspace.

Managed hook commands name `.magus/harness/hooks/<name>.buzz`. During normal
execution, magus reads that name from its embedded assets, so the script and
helper match the executing binary even if the installed files are missing or
stale. A hook invocation writes no files. An unknown managed name fails.

To try edits, run the authored source or a custom copy outside that reserved
directory. `magus buzz --check` and `magus buzz -t` still read the named files.

They are a magus project of their own, so the TypeScript and Buzz beside them are
held to the same gates as the rest of the workspace
(`magus run lint docs/guides/integrations/agents` runs `tsc --noEmit`, Biome,
and `magus buzz --check`).

[Claude Code](claude-code.md), [Codex](codex.md) and [Cursor](cursor.md) declare
their hook wiring through harness spells. [OpenCode](opencode.md) uses a plugin
for guard events and invokes the same managed paths for its auxiliary hooks.
`magus describe harness` prints each provider's declared wiring.

## Checking whether a custom copy is current

A custom copy outside the managed directory is yours. Its updates do not arrive
with a new binary, so each template carries a version line:

```sh
grep magus-guard-template magus-command.buzz
```

Compare it with the version in the block below. If yours is lower or absent,
re-copy, and diff rather than overwrite, because your edits are worth keeping.
A missing line means the copy predates versioning entirely.

The version tracks BEHAVIOR, not wording: it moves when a template starts doing
something different, not when a comment is rewritten. It is deliberately not a
checksum, because these are yours to modify and a checksum would flag your own
edits as drift.

This is the one part of the agent integration with no automatic staleness check.
Installed skills are generated, so `magus doctor` regrades them against
the binary; a copied hook template is owned by you, and this line stands in for
that. `magus doctor`'s **guard wiring** check reads the marker in whatever file
your host config points at, and fails when it is stale or missing.

## How they fit together

One template per guard input: `magus-command.buzz` for shell commands and MCP calls,
`magus-path.buzz` for file writes. A hook command is a plain argv (the host
splits it and runs `magus buzz` itself), so the host's name rides on that argv, after
`--`, and is the one argument an entry takes:

- `--agent-name <host>`, on every command. The template reads the host from there
  and nowhere else: not from the event's shape, not from the environment, never by
  default. The configuration `magus describe harness` prints renders it from the
  harness spell's own name. A template given none refuses the call
  ([MGS3024](../../../reference/codes/sandbox/MGS3024.md)) rather than answer in a
  guessed host's dialect, because a reply shaped for the wrong host can let a call
  through. magus reads every other fact about the host from its harness spell, as
  install wrote them beside the host's tool rows. Any other argument is named on stderr and
  left out, and the call is judged anyway; your host shows that line as a hook error.
  Nothing is dropped quietly, and a guard does not refuse to answer because an entry was
  typed wrong.

Whether to forward the whole event is worked out from the event, not set on the
entry: `magus-command.buzz` selects one field only when the tool is not in the
`mcp__` namespace AND `HOST_EVENT_PATH` finds a string there. Everything else goes
whole, because magus's own decoder knows every payload shape it reads and answers
that there is nothing to judge for the rest, while a field selected out of an
unrecognized shape gets judged as a command line it never was.

What is a property of the HOST rather than of one entry is an environment variable,
set once:

| variable                       | what it is                                                                                               |
| ------------------------------ | -------------------------------------------------------------------------------------------------------- |
| `HOST_EVENT_PATH`              | dot-path to the command or file path inside your host's event JSON                                       |
| `HOST_SESSION_PATH`            | dot-path to the session id inside your host's event JSON                                                 |
| `HOST_RESPONSE`                | Go template rendering your host's reply from the verdict                                                 |
| `__MAGUS_UNAVAILABLE_RESPONSE` | what to print when magus is missing, so each host picks its own fail-open or fail-closed stance          |
| `__MAGUS_FAILED_RESPONSE`      | the same, for a magus that is found but cannot judge the input; unset, the notice is built from evidence |
| `__MAGUS_BIN`                  | absolute path to magus when it is not on PATH                                                            |

To magus, the name and `HOST_SESSION_PATH` are attribution: they label the recorded
observation and cannot change a verdict. The template does read the name for one thing,
which reply shape its host can parse.

`__MAGUS_BIN` avoids the `MAGUS_*` prefix on purpose. That space is magus's
own settings, and a variable these templates invent must not look
like a setting magus reads.

Each command is `magus buzz -s <file>`: `-s` keeps the interpreter's own
advisories off stderr, which a host would otherwise show as a hook error. What the
templates need is a `magus` new enough to run them, because the interpreter has a
version. A magus too old to run the script renders no verdict, and your host
reports that as a hook error rather than passing the call silently; see
[Claude Code](claude-code.md) for what that looks like.

They import no magus Buzz module and no spell, and a test refuses one. A hook
fires on every tool call, and either import would make it pay for opening the
workspace: about 700ms here, against roughly 10ms for a script that reads none of
it.

## `magus-command.buzz`

The command guard. Wired to the host's `Read` tool as well, it restates the read
as the shell line it stands for (`cat <file>`, or `sed -n <first>,<last>p <file>`
over its offset and limit, a limit over 300 counting as whole), so the read rules
judge a `Read` exactly as they judge the `cat` it replaces.

```buzz
// Run `magus buzz -s magus-command.buzz` to judge one host event.
// The hook forwards stdin to `magus shell`, writes the host reply and exits 0.
// Use `-s` because hosts may treat Buzz advisories on stderr as hook errors.
// Avoid workspace imports on this per-call path. No shell or jq is required.
//
// Install as `<interpreter> buzz -s <this file> -- --agent-name <host>`.
// The host splits arguments directly, so a `NAME=value` prefix will not work.
// Use the harness spell name from `magus describe harness`. Only the argument
// identifies the host. Omitting it triggers MGS3024. Extra arguments warn on
// stderr without preventing judgment.
//
// Claude Code supplies the default event and response shapes.
// Override these dot paths for other envelopes.
//   HOST_EVENT_PATH  forward just the command instead of the whole event
//   HOST_TOOL_PATH   identify the tool so MCP calls still pass through whole
//   HOST_SESSION_PATH  session id for attribution and notices
//   HOST_AGENT_PATH  subagent id for judging a call under its own job
//   HOST_TRANSCRIPT_PATH  host session log
//   HOST_MESSAGE_PATH  user text (default prompt). Without a tool name,
//                    send text to `magus shell --message` for topic recording
//   HOST_CWD_PATH    working directory (default cwd). Use ./magus beside
//                    the nearest enclosing magus.yaml, even in a subproject
//
// Reply settings
//
//   HOST_RESPONSE    Go template for the host reply
//   HOST_ADVISE_BRANCH  template branch for advice
//   HOST_ASK_BRANCH  branch for the host's own approval prompt
//   __MAGUS_NO_ADVISE  suppress advice if the host rejects context
//   __MAGUS_BIN  binary path when absent from PATH
//   __MAGUS_UNAVAILABLE_RESPONSE  reply when magus is missing
//   __MAGUS_FAILED_RESPONSE  reply when magus cannot judge. The default
//                    identifies the binary, version and error
//   __MAGUS_UNREADABLE_RESPONSE  reply when the call never arrived
//   __MAGUS_NOTICE_WINDOW  notice lifetime in minutes without a session id
//
// Reserve MAGUS_* for magus settings. Hook overrides use __MAGUS_*.
//
// Catch every failure. Claude Code blocks with stderr on exit 2 and may
// run the call after other nonzero exits. Without a judgment, refuse even
// reads on PreToolUse except for the supplied repair. Allow stops to end.
//
// Defer leaves approval to the host. Claude Code prompts on an ask.
// Codex may run the call if a hook emits that decision. Instead, prefix
// rules in .codex/rules/magus.rules prompt on pushes and selected targets.
// PermissionRequest can deny a leased worker before that prompt.
// When no prompt can appear, deny and show the terminal instructions.
//
// Keep the parity rows aligned with the reply template. They record who
// receives each verdict (model, human or none).
// magus-guard-template: magus.guard-template/v1alpha1
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=claude-code input=command deny=model advise=model defer=none ask=human
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=codex input=command deny=model advise=model defer=none ask=human
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=claude-code input=mcp deny=model advise=model defer=none ask=human
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=codex input=mcp deny=model advise=model defer=none ask=model
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=claude-code input=path deny=model advise=model defer=none ask=human
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=codex input=path deny=model advise=model defer=none ask=model
// Both hosts send whole MCP and write events. Codex has no prefix rule
// for either, so an ask reaches the model as a denial.

import "std";
import "flags";
import "io";
import "encoding/json";
import "env";
import "fs";
import "os";
import "path";
import "proc";
import "result";
import "lib/hook" as hook;

// Hosts can replace individual template branches. Suppress advice when
// an unsupported context field would invalidate the entire verdict.
final ADVISE_DEFAULT = `{{else if eq .decision "advise"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":{{toJson .context}}}}`;

final ASK_CLAUDE = `{{else if eq .decision "ask"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":{{toJson .reason}}}}`;

final ASK_CODEX_PROMPTS = `{{else if eq .decision "ask"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":{{toJson .reason}}}}`;

// Buzz interpolates valid expressions like `{name}` even inside backticks.
// Use placeholders with quoted literals so commands can contain quotes
// and an open `{{` cannot swallow the closing backtick.
final PERSON_SLOT = "__MAGUS_ASK_PERSON__";
final AGENT_SLOT = "__MAGUS_ASK_AGENT__";
final ASK_BLOCKED = `{{else if eq .decision "ask"}}{"systemMessage":{{toJson (print .reason __MAGUS_ASK_PERSON__)}},"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson (print .reason __MAGUS_ASK_AGENT__)}}}}`;

// Refuse unknown decisions so an older hook cannot silently defer.
final UNKNOWN_DECISION = `{{else}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson (print "magus guard returned the decision " .decision ", which this hook does not know, so it refuses the call rather than allow it. Update the hook template from the magus docs.")}}}}{{end}}`;

// Both readers see the verdict line. Only the agent gets the next step
// and details ref when the host supports additionalContext.
final DENY_HEAD = `{{if eq .decision "deny"}}{{$r := splitList "\n" .reason}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson (first $r)}}{{with join (rest $r) "\n"}},"additionalContext":{{toJson .}}{{end}}}}`;
final DEFER_AND_ADVISE_TAIL = `{{else if eq .decision "advise"}}{{else if eq .decision "defer"}}`;

// Share STOP_EVENT_SLOT between Stop and SubagentStop. Show the first
// line of a block to both readers and send details to the agent.
// Advice belongs in systemMessage because additionalContext resumes
// the turn and counts against Claude Code's block limit.
final STOP_EVENT_SLOT = "__MAGUS_STOP_EVENT__";
final STOP_REPLY = `{{if eq .decision "deny"}}{{$r := splitList "\n" .reason}}{"decision":"block","reason":{{toJson (first $r)}}{{with join (rest $r) "\n"}},"hookSpecificOutput":{"hookEventName":"__MAGUS_STOP_EVENT__","additionalContext":{{toJson .}}}{{end}}}{{else if eq .decision "advise"}}{"systemMessage":{{toJson .context}}}{{end}}`;
// Codex Stop lacks hookSpecificOutput. Include the full block reason
// and omit advice because only the person sees systemMessage.
final STOP_REPLY_CODEX = `{{if eq .decision "deny"}}{"decision":"block","reason":{{toJson .reason}}}{{end}}`;

final PERMISSION_NO_DECISION = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest"}}`;
final PERMISSION_DENY_HEAD = `{{if eq .decision "deny"}}{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":{{toJson .reason}}}}}{{else if eq .decision "ask"}}`;
final PERMISSION_UNKNOWN = `{{else}}{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":{{toJson (print "magus guard returned the decision " .decision ", which this hook does not know, so it refuses the call rather than allow it. Update the hook template from the magus docs.")}}}}}{{end}}`;

// Nothing arrived, so no rule was ever offered the call. `magus shell`
// denies an unreadable payload too and leaves this case to its caller.
final UNREADABLE_DEFAULT = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"magus guard could not read this call from the host, so nothing was judged. A payload that arrives truncated reads exactly like an empty one, which is why this is blocked rather than cleared. Retry the call."}}`;

// These characters can change command boundaries and defeat prefix matching.
final SHELL_METACHARACTERS = [";", "&", "|", "`", "$", "(", ")", "<", ">", "\\", "\n"];


// Match the decoder's envelope prefix. Escape the brace to avoid interpolation.
final ENVELOPE_PREFIX = "\{";

// The configured host selects the approval template.
final AGENT_NAME_FLAG = "--agent-name";

// findUp returns the nearest ancestor of start holding relative, or "" when there is none.
fun findUp(relative: str, start: str) > str {
    var dir = start;
    if (dir == "") { dir = path\abs(".") catch ""; }
    while (dir != "") {
        final candidate = "{dir}/{relative}";
        final found = fs\isFile(candidate) catch false;
        if (found) { return candidate; }
        dir = hook\parentDir(dir);
    }
    return "";
}

// Only bare pushes and runs of needs_approval targets can match a prefix rule.
// Compound lines, flags before the target and MCP calls bypass that prompt.
fun codexPromptRule(line: str) > str? {
    foreach (meta in SHELL_METACHARACTERS) {
        if (line.indexOf(meta) != null) { return null; }
    }
    if (line == "git push" or line.startsWith("git push ")) { return `["git","push"]`; }
    if (line == "hg push" or line.startsWith("hg push ")) { return `["hg","push"]`; }
    if (line == "sl push" or line.startsWith("sl push ")) { return `["sl","push"]`; }
    if (line == "jj git push" or line.startsWith("jj git push ")) { return `["jj","git","push"]`; }
    final words = line.split(" ").filter(fun (index: int, word: str) > bool => word != "");
    if (words.len() >= 3 and (words[0] == "magus" or words[0] == "./magus")
            and (words[1] == "run" or words[1] == "affected") and !words[2].startsWith("-")) {
        return "[\"" + words[0] + "\",\"" + words[1] + "\",\"" + words[2] + "\"]";
    }
    return null;
}

// Return an empty string only for a matching rule.
fun codexRuleMissing(event: any?, rule: str) > str {
    final rules = findUp(".codex/rules/magus.rules", start: hook\field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd")));
    if (rules != "") {
        // Distinguish an unreadable file from a missing rule in the repair advice.
        final body = fs\readFile(rules) catch null;
        if (body == null) {
            return "{rules} exists but could not be read, so whether it carries the prompt rule for this call is unknown";
        }
        // Ignore spacing but keep the bracket so git cannot match inside ["jj", "git", "push"].
        final packed = body!.replace(" ", with: "").replace("\t", with: "");
        if (packed.indexOf(rule) != null) { return ""; }
    }
    return "no .codex/rules/magus.rules carries the prompt rule for this call, which magus describe harness codex prints";
}

// An allowlist: a mode not seen to prompt must not read as one that does.
final PROMPTING_MODES = ["default", "acceptEdits", "auto"];

// promptBlocker states why the host will not put this call in front of
// the person, and "" when its own approval prompt will.
fun promptBlocker(event: any?, codex: bool, rule: str?) > str {
    final mode = hook\field(event, dotPath: "permission_mode");
    if (mode == "") {
        return "this session reports no permission_mode, so a prompt cannot be assumed";
    }
    if (mode == "bypassPermissions" or mode == "dontAsk") {
        return "this session runs in permission_mode {mode}, which never prompts";
    }
    if (PROMPTING_MODES.indexOf(mode) == null) {
        return "this session runs in permission_mode {mode}, which is not known to prompt";
    }
    if (!codex) { return ""; }
    if (rule == null) {
        return "no Codex approval rule matches this call, only a plain git push, hg push, sl push or jj git push command, or a plain magus run of a needs-approval target";
    }
    return codexRuleMissing(event, rule: rule!);
}

// Preserve background and timeout settings when forwarding only the command.
// JSON numbers arrive as doubles.
fun callFlags(event: any?) > [str] {
    final facts = mut [<str>];
    if (hook\dig(event, dotPath: "tool_input.run_in_background") == true) {
        facts.append("--call-background");
    }
    final timeout = hook\dig(event, dotPath: "tool_input.timeout");
    var ms = 0;
    if (timeout is int) { ms = timeout as int; }
    if (timeout is double) { ms = std\toInt(timeout as double); }
    if (ms > 0) {
        facts.append("--call-timeout");
        facts.append("{ms}ms");
    }
    return facts;
}

// Leave a missing host empty so magus reports MGS3024.
fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) {
        // A valued flag may have no following argument.
        warn("could not parse this entry's arguments; the call was judged without them");
        return "";
    }
    foreach (word in parsed!.unknown) {
        // Quoted because an empty or whitespace argument otherwise reads as nothing.
        warn("unsupported argument \"{word}\"; this call was judged WITHOUT it. "
            + "This hook takes only {AGENT_NAME_FLAG} <host>. Fix the hook command in your host config.");
    }
    foreach (word in parsed!.positionals) {
        warn("stray word \"{word}\"; this call was judged WITHOUT it. "
            + "This hook takes only {AGENT_NAME_FLAG} <host>. Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

// Identify the hook because the host may display only stderr.
fun warn(message: str) > void {
    io\stderr.write("magus-command.buzz: {message}\n") catch void;
}


// Keep the same payload across retries.
object Guard {
    bin: str,
    payload: str,
    response: str,
    // Use the event's checkout for lease and policy lookup. A hook can
    // start in the main checkout while the session uses a linked worktree.
    dir: str,
}

// Group optional flags so the final retry can drop them together.
fun judge(guard: Guard, extra: [str]) > result\Result::<proc\ExecResult> {
    final args = mut ["shell"];
    foreach (arg in extra) { args.append(arg); }
    args.append("-o");
    args.append("template={guard.response}");
    try {
        return result\ok::<proc\ExecResult>(proc\exec(guard.bin, args: args, dir: guard.dir, opts: proc\ExecOptions{
            quiet = true,
            allowFailure = true,
            stdin = guard.payload,
        }));
    } catch (err: any) {
        return result\caught::<proc\ExecResult>(err);
    }
}

// UNKNOWN_FLAG is how magus's flag parser refuses a flag it does not define.
final UNKNOWN_FLAG = "flag provided but not defined";

// Retry only a rejected flag. A denial also exits nonzero, and empty
// stdout may mean a crash or timeout. Neither warrants a second judgment.
fun rejectedFlag(result: proc\ExecResult?) > bool {
    return result != null
        and result!.code != 0
        and result!.stdout.trim() == ""
        and result!.stderr.indexOf(UNKNOWN_FLAG) != null;
}

// A person's open advisory, as context for the prompt the person just sent.
final PROMPT_REPLY = `{{if eq .decision "advise"}}{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":{{toJson .context}}}}{{end}}`;

// Failure to record a topic must never block the user's message.
fun recordMessage(bin: str, message: str, dir: str, session: str, host: str, attribution: [str]) > str {
    if (bin == "" or !hook\isExecutable(bin)) {
        return hook\unrecordedNotice(bin, session: session, host: host,
            file: "magus-command.buzz", root: hook\workspaceRootAt(dir));
    }
    final args = mut ["shell", "--message", "--renders-context", "-o", "template={PROMPT_REPLY}"];
    foreach (word in attribution) { args.append(word); }
    final opts = proc\ExecOptions{quiet = true, allowFailure = true, stdin = message};
    final result = proc\exec(bin, args: args, dir: dir, opts: opts) catch null;
    if (result == null) { return ""; }
    if (!rejectedFlag(result)) { return hook\trimTrailingNewlines(result!.stdout); }
    // A magus older than advisories still records the message.
    final plain = mut ["shell", "--message"];
    foreach (word in attribution) { plain.append(word); }
    _ = proc\exec(bin, args: plain, dir: dir, opts: opts) catch void;
    return "";
}

// Report the original stderr with the binary and version. Another run
// could fail differently or exhaust the hook timeout. Skip configuration
// warnings that precede the error.
fun failureNotice(guard: Guard, failed: proc\ExecResult?) > str {
    var version = "";
    // In the binary's own directory, or version re-execs into another ./magus.
    final probe = proc\exec(guard.bin, args: ["version"], dir: binDir(guard.bin), opts: proc\ExecOptions{quiet = true, allowFailure = true}) catch null;
    if (probe != null) { version = hook\firstLine(probe!.stdout); }
    if (version == "") { version = "version unreadable"; }

    var why = "";
    if (failed != null) { why = hook\errorLines(failed!.stderr); }
    if (why == "" and failed != null) { why = "it printed no error (exit code {failed!.code})"; }
    if (why == "") { why = "it could not be run"; }

    return "magus guard could not judge this call: {guard.bin} ({version}) said: {why}";
}

// binDir is the directory bin lives in, "" for a bare name found on PATH.
fun binDir(bin: str) > str {
    final parts = bin.split("/");
    final kept = mut [<str>];
    var i = 0;
    while (i < parts.len() - 1) {
        kept.append(parts[i]);
        i = i + 1;
    }
    return kept.join("/");
}

// Without a judgment, show the repair in systemMessage. Only the supplied
// repair may pass PreToolUse. PermissionRequest still leaves the host prompt open.
fun unjudgedReply(eventName: str, toolName: str, command: str, verdict: str, fix: str, root: str = "") > str {
    final text = "{verdict}\n{fix}";
    if (eventName == "Stop" or eventName == "SubagentStop") {
        return json\stringify({"systemMessage": text}) catch "";
    }
    if (eventName == "PermissionRequest") {
        return json\stringify({"systemMessage": text,
            "hookSpecificOutput": {"hookEventName": eventName}}) catch PERMISSION_NO_DECISION;
    }
    if (eventName == "PostToolUse" or hook\recovers(command, root: root)) {
        final named = if (eventName == "PostToolUse") eventName else "PreToolUse";
        return json\stringify({"systemMessage": text,
            "hookSpecificOutput": {"hookEventName": named, "additionalContext": text}}) catch "";
    }
    return hook\refusal(verdict, fix: fix);
}

// Only built-in replies can promise support for --renders-ask.
fun askBranch(event: any?, codex: bool, rule: str?, command: str) > str {
    final declared = env\get("HOST_ASK_BRANCH") catch "";
    if (declared != "") { return declared; }
    final blocker = promptBlocker(event, codex: codex, rule: rule);
    if (blocker == "") {
        if (codex) { return ASK_CODEX_PROMPTS; }
        return ASK_CLAUDE;
    }
    return blockedAsk(blocker, command: command);
}

// blockedAsk is the deny that stands in for a prompt that cannot happen.
// The verdict's reason leads both texts: it names the target or commit.
fun blockedAsk(blocker: str, command: str) > str {
    var yours = "Do this one yourself; it has no command line to copy.";
    var theirs = "Ask them to do it themselves.";
    if (command != "") {
        yours = "Run it from your own terminal: {command}";
        theirs = "Ask them to run it from their own terminal: {command}";
    }
    final person = "\n\nmagus stopped this call. It needs your approval, and {blocker}. {yours}";
    final agent = "\n\nThis call needs the approval of the person you work for, and {blocker}. {theirs} "
        + "If they saw no such message, relay this one to them verbatim.";
    return ASK_BLOCKED
        .replace(PERSON_SLOT, with: json\stringify(person) catch `""`)
        .replace(AGENT_SLOT, with: json\stringify(agent) catch `""`);
}

// adviseBranch is the advise arm.
fun adviseBranch() > str {
    final suppressed = env\get("__MAGUS_NO_ADVISE") catch "";
    if (suppressed != "") { return ""; }
    final declared = env\get("HOST_ADVISE_BRANCH") catch "";
    if (declared != "") { return declared; }
    return ADVISE_DEFAULT;
}

// Only a denial overrides the Codex prompt. Defer never grants consent.
fun permissionResponse() > str {
    return PERMISSION_DENY_HEAD + PERMISSION_NO_DECISION
        + `{{else if eq .decision "defer"}}` + PERMISSION_NO_DECISION
        + `{{else if eq .decision "advise"}}` + PERMISSION_NO_DECISION
        + PERMISSION_UNKNOWN;
}

fun main(args: [str]) > void {
    // `magus shell` inherits it and times the glue as the trail row's first phase.
    env\set("__MAGUS_HOOK_STARTED", value: "{std\toInt(os\time())}") catch void;
    final raw = io\stdin.readAll() catch null;
    final event = json\parse(raw ?? "") catch null;

    // Reject malformed envelopes. Treating truncated JSON as a command
    // could bypass every rule.
    if (raw == null or (event == null and raw!.startsWith(ENVELOPE_PREFIX))) {
        io\stdout.write(hook\envOr("__MAGUS_UNREADABLE_RESPONSE", fallback: UNREADABLE_DEFAULT)) catch void;
        return;
    }

    // Empty unless the host names a field: the whole event goes, and magus reads the tool.
    final eventPath = hook\envOr("HOST_EVENT_PATH", fallback: "");
    final sessionPath = hook\envOr("HOST_SESSION_PATH", fallback: "session_id");
    final agentPath = hook\envOr("HOST_AGENT_PATH", fallback: "agent_id");
    final transcriptPath = hook\envOr("HOST_TRANSCRIPT_PATH", fallback: "transcript_path");
    final agentName = readAgentName(args);
    // Check the tool independently so a custom command path cannot turn
    // an MCP call into a shell command.
    final toolPath = hook\envOr("HOST_TOOL_PATH", fallback: "tool_name");
    final rawEvent = hook\wholeEvent(event, dotPath: eventPath, toolPath: toolPath);
    // Only shell calls carry command limits and match Codex prompt rules.
    final commandPath = hook\envOr("HOST_EVENT_PATH", fallback: hook\commandPath(event));
    final shellCall = !hook\wholeEvent(event, dotPath: commandPath, toolPath: toolPath);

    // Key availability notices by session before looking up the binary.
    final session = hook\field(event, dotPath: sessionPath);
    // A selected command alone loses the subagent's identity.
    final agent = hook\field(event, dotPath: agentPath);
    final transcript = hook\field(event, dotPath: transcriptPath);
    final eventName = hook\field(event, dotPath: "hook_event_name");
    final toolName = hook\field(event, dotPath: toolPath);

    var promptRule: str? = null;
    var commandLine = "";
    if (shellCall) {
        commandLine = hook\field(event, dotPath: commandPath);
        promptRule = codexPromptRule(commandLine);
    }

    // Use the configured host even if the envelope resembles another host.
    final codex = agentName == "codex";

    var response = env\get("HOST_RESPONSE") catch "";
    var capabilities = mut [<str>];
    if (response == "" and eventName == "PermissionRequest") {
        response = permissionResponse();
        capabilities.append("--renders-ask");
    } else if (response == "" and (eventName == "Stop" or eventName == "SubagentStop")) {
        response = STOP_REPLY.replace(STOP_EVENT_SLOT, with: eventName);
        if (codex) { response = STOP_REPLY_CODEX; }
    } else if (response == "") {
        response = DENY_HEAD + askBranch(event, codex: codex, rule: promptRule, command: commandLine)
            + adviseBranch() + DEFER_AND_ADVISE_TAIL + UNKNOWN_DECISION;
        capabilities.append("--renders-ask");
    }

    final cwd = hook\commandDir(event,
        cwd: hook\field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd")),
        commandPath: commandPath, toolPath: toolPath);
    final bin = hook\resolveBin(cwd: cwd);

    // Handle messages before availability notices can enter the model's context.
    final message = hook\dig(event, dotPath: hook\envOr("HOST_MESSAGE_PATH", fallback: "prompt")) as? str;
    if (toolName == "" and message != null) {
        io\stdout.write(recordMessage(bin, message: message!, dir: cwd, session: session, host: agentName, attribution: [
            "--agent-name", agentName, "--transport", "buzz", "--session", session,
            "--agent", agent, "--transcript", transcript, "--event", eventName,
        ])) catch void;
        return;
    }

    // Every unjudged call names a fallback from ./magus; a judged one, once.
    final note = hook\fallbackNote(cwd);
    var root = hook\workspaceRootAt(cwd);
    if (root == "") { root = hook\binRoot(""); }
    // Absolute, so a fallback notice names one checkout from anywhere.
    if (root != "") { root = path\abs(root) catch root; }
    var fix = hook\recoveryFix(root);
    if (note != "") { fix = note + ". " + fix; }
    if (bin == "" or !hook\isExecutable(bin)) {
        final verdict = "magus guard could not judge this call: no magus binary was found";
        io\stdout.write(hook\envOr("__MAGUS_UNAVAILABLE_RESPONSE",
            fallback: unjudgedReply(eventName, toolName: toolName, command: commandLine, verdict: verdict, fix: fix, root: root))) catch void;
        return;
    }

    var payload = raw!;
    if (!rawEvent) {
        payload = hook\rawField(event, dotPath: eventPath) + "\n";
    }
    final marked = if (eventName == "PermissionRequest") hook\unloadedOnly(response) else hook\unloadedTemplate(response);

    // On an unknown flag, drop call details first to preserve attribution
    // and --renders-ask. Only the last retry drops all optional flags.
    // The host, --transport buzz and session scope notices and denial details.
    final attributed = mut [<str>];
    foreach (word in ["--agent-name", agentName, "--transport", "buzz", "--session", session, "--agent", agent, "--transcript", transcript]) {
        attributed.append(word);
    }
    foreach (flag in capabilities) { attributed.append(flag); }
    final newest = mut [<str>];
    // Only a shell command the host runs has a background or a timeout to report.
    if (shellCall) {
        foreach (word in callFlags(event)) { newest.append(word); }
    }
    final judged = hook\judgeFirstLoaded(hook\binCandidates(bin),
        ask: fun (candidate: str) > proc\ExecResult? => ask(Guard{ bin = candidate, payload = payload, response = marked, dir = cwd },
            attributed: attributed, newest: newest));
    final result = judged.result;

    // If no binary loads the tree, leave the repair available.
    if (judged.by == "") {
        final refused = unjudgedReply(eventName, toolName: toolName, command: commandLine,
            verdict: hook\unloadedVerdict(judged, what: "call"), fix: fix, root: root);
        io\stdout.write(hook\envOr("__MAGUS_FAILED_RESPONSE", fallback: refused)) catch void;
        return;
    }
    final by = Guard{ bin = judged.by, payload = payload, response = response, dir = cwd };

    // Empty output means defer only on success. A failing binary can also
    // produce no output, leaving the call unjudged.
    if (result == null or (result!.code != 0 and hook\trimTrailingNewlines(result!.stdout) == "")) {
        var verdict = failureNotice(by, failed: result);
        if (judged.trail.len() > 0) { verdict = judged.trail.join("\n") + "\n" + verdict; }
        final refused = unjudgedReply(eventName, toolName: toolName, command: commandLine,
            verdict: verdict, fix: "Rebuild or update {judged.by}. {fix}", root: root);
        io\stdout.write(hook\envOr("__MAGUS_FAILED_RESPONSE", fallback: refused)) catch void;
        return;
    }
    var reply = hook\trimTrailingNewlines(result!.stdout);
    if (note != "" and hook\noticeOnce(session, family: "bin-fallback", file: "magus-command.buzz")) {
        reply = hook\withNotice(reply, text: "magus-command.buzz: " + note);
    }
    final fell = hook\fellToNotice(judged, what: "call", root: root);
    if (fell != "" and hook\noticeOnce(session, family: "bin-unloaded", file: "magus-command.buzz")) {
        reply = hook\withNotice(reply, text: "magus-command.buzz: " + fell);
    }
    io\stdout.write(reply) catch void;
}

// ask judges with guard.bin, dropping flags only when that binary refused one.
fun ask(guard: Guard, attributed: [str], newest: [str]) > proc\ExecResult? {
    var result: proc\ExecResult? = null;
    if (newest.len() > 0) {
        final newer = mut [<str>];
        foreach (word in attributed) { newer.append(word); }
        foreach (word in newest) { newer.append(word); }
        result = judge(guard, extra: newer).value;
    }
    if (newest.len() == 0 or rejectedFlag(result)) {
        result = judge(guard, extra: attributed).value;
    }
    if (rejectedFlag(result)) {
        result = judge(guard, extra: [<str>]).value;
    }
    return result;
}

fun replyOf(text: str) > {str: any} {
    return json\parse(text) catch {<str: any>};
}

test "an unjudged call that may change state is refused and told to the person" {
    final reply = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: "ls", verdict: "v", fix: "f"));
    final spec: {str: any} = reply["hookSpecificOutput"] ?? {<str: any>};
    std\assert(spec["permissionDecision"] == "deny", message: "{reply}");
    std\assert(spec["additionalContext"] == "f", message: "the agent reads the fix");
    std\assert(reply["systemMessage"] == "v\nf", message: "the person reads the verdict and the fix");
}

test "the repair magus supplied alone passes an unjudged call" {
    final saved = env\get("__MAGUS_REPAIR_LINES") catch "";
    final savedRoot = env\get("__MAGUS_REPAIR_ROOT") catch "";
    final line = "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .";
    env\set("__MAGUS_REPAIR_LINES", value: line) catch void;
    env\set("__MAGUS_REPAIR_ROOT", value: "/w") catch void;
    foreach (command in [line, " {line} "]) {
        final reply = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: command, verdict: "v", fix: "f", root: "/w"));
        final spec: {str: any} = reply["hookSpecificOutput"] ?? {<str: any>};
        std\assert(spec["permissionDecision"] == null and reply["systemMessage"] == "v\nf", message: "{command}: {reply}");
    }
    foreach (command in [line + " && git stash", "git stash", "magus self update"]) {
        final reply = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: command, verdict: "v", fix: "f", root: "/w"));
        final spec: {str: any} = reply["hookSpecificOutput"] ?? {<str: any>};
        std\assert(spec["permissionDecision"] == "deny", message: "{command}: {reply}");
    }
    env\set("__MAGUS_REPAIR_LINES", value: "") catch void;
    final none = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: line, verdict: "v", fix: "f", root: "/w"));
    final noneSpec: {str: any} = none["hookSpecificOutput"] ?? {<str: any>};
    std\assert(noneSpec["permissionDecision"] == "deny", message: "no repair supplied, so nothing runs: {none}");
    final elsewhere = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: line, verdict: "v", fix: "f", root: "/other"));
    final elsewhereSpec: {str: any} = elsewhere["hookSpecificOutput"] ?? {<str: any>};
    std\assert(elsewhereSpec["permissionDecision"] == "deny", message: "another workspace's repair: {elsewhere}");
    env\set("__MAGUS_REPAIR_LINES", value: saved) catch void;
    env\set("__MAGUS_REPAIR_ROOT", value: savedRoot) catch void;
}

test "an unjudged read, handback or job exit is refused like any other call" {
    foreach (tool in ["Read", "Grep", "SubagentHandback"]) {
        final reply = replyOf(unjudgedReply("PreToolUse", toolName: tool, command: "", verdict: "v", fix: "f"));
        final spec: {str: any} = reply["hookSpecificOutput"] ?? {<str: any>};
        std\assert(spec["permissionDecision"] == "deny", message: "{tool}: {reply}");
    }
    final exits = replyOf(unjudgedReply("PreToolUse", toolName: "Bash", command: "./magus job exit x --stdin", verdict: "v", fix: "f"));
    final exitSpec: {str: any} = exits["hookSpecificOutput"] ?? {<str: any>};
    std\assert(exitSpec["permissionDecision"] == "deny", message: "{exits}");
}

test "a stop advise reaches the person and never continues the turn" {
    final advise = STOP_REPLY.split(`{{else if eq .decision "advise"}}`);
    std\assert(advise.len() == 2, message: STOP_REPLY);
    std\assert(advise[1].indexOf(`"systemMessage":{{toJson .context}}`) != null, message: advise[1]);
    std\assert(advise[1].indexOf("hookSpecificOutput") == null and advise[1].indexOf("block") == null, message: advise[1]);
    std\assert(STOP_REPLY_CODEX.indexOf("systemMessage") == null and STOP_REPLY_CODEX.indexOf("advise") == null, message: STOP_REPLY_CODEX);
}

test "the lifecycle events carry the notice in their own dialect" {
    foreach (name in ["Stop", "SubagentStop"]) {
        final reply = replyOf(unjudgedReply(name, toolName: "", command: "", verdict: "v", fix: "f"));
        std\assert(reply["systemMessage"] == "v\nf" and reply["hookSpecificOutput"] == null, message: "{name}: {reply}");
    }
    final permission = replyOf(unjudgedReply("PermissionRequest", toolName: "Bash", command: "", verdict: "v", fix: "f"));
    final spec: {str: any} = permission["hookSpecificOutput"] ?? {<str: any>};
    std\assert(spec["hookEventName"] == "PermissionRequest" and spec["decision"] == null, message: "{permission}");
    final post = replyOf(unjudgedReply("PostToolUse", toolName: "Bash", command: "", verdict: "v", fix: "f"));
    final postOut: {str: any} = post["hookSpecificOutput"] ?? {<str: any>};
    std\assert(postOut["hookEventName"] == "PostToolUse" and postOut["permissionDecision"] == null, message: "{post}");
}

test "a message with no magus to record it says so once per session" {
    final session = "record-{std\random(min: 0, max: 1000000)}";
    std\assert(recordMessage("", message: "m", dir: "", session: session, host: "claude-code", attribution: [<str>]).indexOf("systemMessage") != null, message: "first");
    std\assert(recordMessage("", message: "m", dir: "", session: session, host: "claude-code", attribution: [<str>]) == "", message: "second");
}
```

## `magus-path.buzz`

The declared-output guard. Wire it to your host's file-editing tool rather than
its shell tool. It explains rather than blocks: editing a generated file is
wasteful, not destructive.

```buzz
// Use `magus buzz -s magus-path.buzz` for a separate file-edit hook.
// Shipped harnesses send writes to magus-command.buzz with the whole event.
// Use `-s` to keep Buzz advisories off stderr. No shell or jq is required.
//
// Pass `-- --agent-name <host>` explicitly. The harness spell supplies
// host capabilities. A session id identifies the activity record.
// The event's checkout determines which binary judges the write.
// A declared output can be overwritten on regeneration. Let magus
// decide the verdict and refuse writes it cannot judge.
//
// Use the same overrides as magus-command.buzz.
//
//   HOST_EVENT_PATH, HOST_TOOL_PATH, HOST_SESSION_PATH, HOST_AGENT_PATH,
//   HOST_TRANSCRIPT_PATH, HOST_CWD_PATH  select fields by dot path
//   HOST_RESPONSE, HOST_ASK_BRANCH, HOST_ADVISE_BRANCH  customize replies
//   __MAGUS_NO_ADVISE  suppress advice on hosts without a context channel
//   __MAGUS_BIN  locate a binary outside PATH
//   __MAGUS_UNAVAILABLE_RESPONSE  reply when magus is missing
//   __MAGUS_FAILED_RESPONSE  reply when magus cannot judge
//   __MAGUS_UNREADABLE_RESPONSE  reply when the write never arrived
//
// Catch failures because Claude Code displays stderr as a block on exit 2.
// Installed copies do not update themselves. Keep all verdict branches
// even when no current rule uses them. Coverage records what the template
// can deliver. Claude Code prompts on an ask. Codex denies it because
// no rule prompts for a write.
// magus-guard-template: magus.guard-template/v1alpha1
// magus-guard-coverage: api_version=magus.guard-coverage/v1alpha1 host=claude-code input=path deny=model advise=model defer=none ask=human

import "io";
import "flags";
import "encoding/json";
import "env";
import "proc";
import "result";
import "lib/hook" as hook;

final ADVISE_DEFAULT = `{{else if eq .decision "advise"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":{{toJson .context}}}}`;

final ASK_CLAUDE = `{{else if eq .decision "ask"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":{{toJson .reason}}}}`;

final ASK_CODEX = `{{else if eq .decision "ask"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson (print .reason "\n\nThis write needs the approval of the person you work for, and Codex has no prompt for it. Ask them to make it themselves.")}}}}`;

// A decision this file does not know is refused, never allowed; see magus-command.buzz.
final UNKNOWN_DECISION = `{{else}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson (print "magus guard returned the decision " .decision ", which this hook does not know, so it refuses the call rather than allow it. Update the hook template from the magus docs.")}}}}{{end}}`;

// The call never arrived, so no rule was offered it.
final UNREADABLE_DEFAULT = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"magus guard could not read this write from the host, so nothing was judged. A payload that arrives truncated reads exactly like an empty one, which is why this is blocked rather than cleared. Retry the call."}}`;

final DENY_HEAD = `{{if eq .decision "deny"}}{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":{{toJson .reason}}}}`;
final DEFER_AND_ADVISE_TAIL = `{{else if eq .decision "advise"}}{{else if eq .decision "defer"}}`;


// Match the decoder's envelope prefix and escape the interpolation brace.
final ENVELOPE_PREFIX = "\{";


object Guard {
    bin: str,
    payload: str,
    response: str,
    // The event's cwd, for the reason magus-command.buzz's Guard gives.
    dir: str,
}

fun judge(guard: Guard, extra: [str]) > result\Result::<proc\ExecResult> {
    final args = mut ["shell", "--path"];
    foreach (arg in extra) { args.append(arg); }
    args.append("-o");
    args.append("template={guard.response}");
    try {
        return result\ok::<proc\ExecResult>(proc\exec(guard.bin, args: args, dir: guard.dir, opts: proc\ExecOptions{
            quiet = true,
            allowFailure = true,
            stdin = guard.payload,
        }));
    } catch (err: any) {
        return result\caught::<proc\ExecResult>(err);
    }
}

final UNKNOWN_FLAG = "flag provided but not defined";

// Retry only after an unknown flag error.
fun rejectedFlag(result: proc\ExecResult?) > bool {
    return result != null
        and result!.code != 0
        and result!.stdout.trim() == ""
        and result!.stderr.indexOf(UNKNOWN_FLAG) != null;
}

fun adviseBranch() > str {
    final suppressed = env\get("__MAGUS_NO_ADVISE") catch "";
    if (suppressed != "") { return ""; }
    return hook\envOr("HOST_ADVISE_BRANCH", fallback: ADVISE_DEFAULT);
}

// Identify the hook because the host may display only stderr.
fun warn(message: str) > void {
    io\stderr.write("magus-path.buzz: {message}\n") catch void;
}

// The host this entry is wired into; see AGENT_NAME_FLAG in magus-command.buzz.
final AGENT_NAME_FLAG = "--agent-name";

// Warn on extra arguments. Leave an absent host empty to trigger MGS3024.
fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) { return ""; }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook takes only {AGENT_NAME_FLAG} <host>. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

fun main(args: [str]) > void {
    final agentName = readAgentName(args);
    // Empty unless the host names a field: the whole event goes, content included.
    final eventPath = hook\envOr("HOST_EVENT_PATH", fallback: "");
    final sessionPath = hook\envOr("HOST_SESSION_PATH", fallback: "session_id");
    final agentPath = hook\envOr("HOST_AGENT_PATH", fallback: "agent_id");
    final transcriptPath = hook\envOr("HOST_TRANSCRIPT_PATH", fallback: "transcript_path");

    // Resolve the binary in the event's checkout.
    final raw = io\stdin.readAll() catch null;
    final event = json\parse(raw ?? "") catch null;

    final cwd = hook\field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd"));
    final bin = hook\resolveBin(cwd: cwd);
    final note = hook\fallbackNote(cwd);
    var root = hook\workspaceRootAt(cwd);
    if (root == "") { root = hook\binRoot(""); }
    var fix = hook\recoveryFix(root);
    if (note != "") { fix = note + ". " + fix; }
    if (bin == "" or !hook\isExecutable(bin)) {
        io\stdout.write(hook\envOr("__MAGUS_UNAVAILABLE_RESPONSE", fallback: hook\refusal(
            "magus guard could not judge this write: no magus binary was found", fix: fix))) catch void;
        return;
    }

    // Refuse truncated envelopes. Treating them as paths could bypass the rules.
    if (raw == null or (event == null and raw!.startsWith(ENVELOPE_PREFIX))) {
        io\stdout.write(hook\envOr("__MAGUS_UNREADABLE_RESPONSE", fallback: UNREADABLE_DEFAULT)) catch void;
        return;
    }
    final session = hook\field(event, dotPath: sessionPath);
    // A selected path alone loses the subagent's identity.
    final agent = hook\field(event, dotPath: agentPath);
    final transcript = hook\field(event, dotPath: transcriptPath);

    // Use the configured host to decide whether an ask can prompt.
    final isCodex = agentName == "codex";
    var askBranch = env\get("HOST_ASK_BRANCH") catch "";
    if (askBranch == "") {
        if (isCodex) { askBranch = ASK_CODEX; } else { askBranch = ASK_CLAUDE; }
    }

    // Only built-in replies guarantee support for --renders-ask.
    var response = env\get("HOST_RESPONSE") catch "";
    var rendersAsk = [<str>];
    if (response == "") {
        response = DENY_HEAD + askBranch + adviseBranch() + DEFER_AND_ADVISE_TAIL + UNKNOWN_DECISION;
        rendersAsk = ["--renders-ask"];
    }

    var payload = raw!;
    final toolPath = hook\envOr("HOST_TOOL_PATH", fallback: "tool_name");
    if (!hook\wholeEvent(event, dotPath: eventPath, toolPath: toolPath)) {
        payload = hook\rawField(event, dotPath: eventPath) + "\n";
    }
    final marked = hook\unloadedTemplate(response);

    // Retry without attribution only if the binary rejects a flag.
    final attributed = mut [<str>];
    foreach (word in ["--agent-name", agentName, "--transport", "buzz", "--session", session, "--agent", agent, "--transcript", transcript]) {
        attributed.append(word);
    }
    foreach (flag in rendersAsk) { attributed.append(flag); }
    final judged = hook\judgeFirstLoaded(hook\binCandidates(bin), ask: fun (candidate: str) > proc\ExecResult? {
        final asked = Guard{ bin = candidate, payload = payload, response = marked, dir = cwd };
        final attempt = judge(asked, extra: attributed).value;
        if (rejectedFlag(attempt)) { return judge(asked, extra: [<str>]).value; }
        return attempt;
    });
    final result = judged.result;
    if (judged.by == "") {
        io\stdout.write(hook\envOr("__MAGUS_FAILED_RESPONSE", fallback: hook\refusal(
            hook\unloadedVerdict(judged, what: "write"), fix: fix))) catch void;
        return;
    }
    var trail = "";
    if (judged.trail.len() > 0) { trail = judged.trail.join("\n") + "\n"; }

    // Empty output means defer only on success. Refuse an unjudged write.
    if (result == null or (result!.code != 0 and hook\trimTrailingNewlines(result!.stdout) == "")) {
        var why = "it could not be run";
        if (result != null) { why = "it printed no error (exit code {result!.code})"; }
        if (result != null and hook\firstLine(result!.stderr) != "") { why = hook\firstLine(result!.stderr); }
        io\stdout.write(hook\envOr("__MAGUS_FAILED_RESPONSE", fallback: hook\refusal(
            "{trail}magus guard could not judge this write: {judged.by} said: {why}",
            fix: "Rebuild or update {judged.by}. {fix}"))) catch void;
        return;
    }
    var reply = hook\trimTrailingNewlines(result!.stdout);
    if (note != "" and hook\noticeOnce(session, family: "bin-fallback", file: "magus-path.buzz")) {
        reply = hook\withNotice(reply, text: "magus-path.buzz: " + note);
    }
    final fell = hook\fellToNotice(judged, what: "write", root: root);
    if (fell != "" and hook\noticeOnce(session, family: "bin-unloaded", file: "magus-path.buzz")) {
        reply = hook\withNotice(reply, text: "magus-path.buzz: " + fell);
    }
    io\stdout.write(reply) catch void;
}
```

## `magus-observe.buzz`

The one template that carries no verdict. Wire it to the tools that only LOOK
(your host's read equivalent), and it records the path the agent reached without
judging it. It prints nothing and always exits 0.

A host that wants its reads judged too wires `magus-command.buzz` beside it, which
restates the read as a shell line. Do not point a read tool at `magus-path.buzz`. A
read event carries a file path just as a write event does, so the write rules would
advise "you are editing a declared output" at a file the agent merely opened.
`--observe` is what separates the two, and only this wrapper can set it, because
only it knows which of your host's tools look.

It declares no `magus-guard-coverage` line, and that absence is deliberate: a
coverage declaration states how much of a verdict a host can carry on a guard
input, and this file carries no verdict on any input.

```buzz
// magus observe hook: records ONE path an agent reached, and judges nothing.
//
// Run it as `magus buzz -s magus-observe.buzz`; see magus-command.buzz for why `-s` is
// load-bearing. It imports no magus Buzz
// module and no spell: a read hook fires on every file an agent opens, so the
// 10ms start a closed workspace buys is worth more here than anywhere else.
//
// Wire it to the tools that only LOOK, your host's read equivalent. The guard
// templates beside this one handle the tools that ACT; magus-command.buzz also judges
// a read, restated as the shell read it stands for. Do not point a read tool at
// magus-path.buzz: a read event carries a file path, so the write rules would advise
// "you are editing a declared output" at a file the agent merely opened.
// --observe is what separates the two, and only this wrapper can set it,
// because only it knows which of your host's tools look.
//
// Contract: reads the host's event as JSON on stdin, selects the path, and feeds
// it to `magus shell --observe`. It always exits 0; see the note on that below.
// It prints only the once-per-session notice that no magus could record.
// Override any of the variables below:
//
//   HOST_EVENT_PATH  dot-path to the read path inside your host's event
//   HOST_SESSION_PATH  dot-path to the session id inside your host's event
//   HOST_TRANSCRIPT_PATH  dot-path to your host's own log of this session
//   HOST_CWD_PATH  dot-path to the directory the call runs in
//   __MAGUS_BIN  path to the binary, when it is not on PATH
//
// REQUIRED argument: `-- --agent-name <host>`, the host recorded alongside the
// observation, which the configuration `magus describe harness` prints puts on the
// command. Without it nothing is recorded and MGS3024 goes to stderr.
//
// The defaults are Claude Code's event shape, matching its two siblings. A
// different host overrides the dot-paths.
//
// NO magus-guard-coverage line, and that absence is deliberate rather than an
// oversight: a coverage declaration states how much of a VERDICT a host can
// carry on a guard input, and this file carries no verdict on any input. It
// never denies, never advises, and cannot change what your host does next. The
// parity gates ask that question only of artifacts that answer it.
//
// magus-guard-template: magus.guard-template/v1alpha1

// EVERY call that can fail is caught, deliberately.
//
// An unparsable event, a missing binary, a flag the binary does not know: each one
// must exit 0. A PreToolUse hook's exit status is not advisory on
// every host. Claude Code reads exit 2 as "block this tool call" and takes the message
// from stderr, so an uncaught error here could stop the agent from reading anything at
// all. An optional record must never be able to do that.

import "io";
import "flags";
import "encoding/json";
import "proc";
import "lib/hook" as hook;


// field reads an absent value as the empty string rather than the literal "null".
// Only a STRING is a path. hook\field renders an object or a list as JSON, and that recorded the
// serialized blob as the file the agent reached, which the rules reading those records treat
// as a shape they cannot read; nothing to record beats recording something untrue.
fun field(event: any?, dotPath: str) > str {
    final value = hook\dig(event, dotPath: dotPath);
    if (value == null) { return ""; }
    return (value as? str) ?? "";
}


// warn names the file; see magus-command.buzz. STDERR, which is why it does not break
// this file's contract to print nothing: stdout is what the host reads as a verdict.
fun warn(message: str) > void {
    io\stderr.write("magus-observe.buzz: {message}\n") catch void;
}

// The host this entry is wired into, the one argument this hook takes; see
// AGENT_NAME_FLAG in magus-command.buzz.
final AGENT_NAME_FLAG = "--agent-name";

// readAgentName reads the host off this script's argv, "" when the entry names none, and
// reports every other argument: an argument arriving here means the wiring meant
// something by it, and reading none at all accepted that silently.
fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) { return ""; }
    foreach (word in parsed!.unknown) {
        warn("unsupported argument \"{word}\"; this hook accepts only {AGENT_NAME_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    foreach (word in parsed!.positionals) {
        warn("stray word \"{word}\"; this hook accepts only {AGENT_NAME_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

fun main(args: [str]) > void {
    // No host, no record, and a coded line on stderr rather than a guess: an observation
    // filed under the wrong host is wrong, and a silent gap is invisible.
    final agentName = readAgentName(args);
    if (agentName == "") {
        warn("[MGS3024] this hook was not given --agent-name, so nothing was recorded. "
            + "Merge what `magus describe harness` prints into the host's hook configuration; "
            + "the commands it prints name the host.");
        return;
    }
    final eventPath = hook\envOr("HOST_EVENT_PATH", fallback: "tool_input.file_path");
    final sessionPath = hook\envOr("HOST_SESSION_PATH", fallback: "session_id");
    final transcriptPath = hook\envOr("HOST_TRANSCRIPT_PATH", fallback: "transcript_path");

    final raw = io\stdin.readAll() catch "";
    final event = json\parse(raw) catch null;
    // The event's cwd, for the reason magus-command.buzz's Guard gives.
    final cwd = field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd"));
    final bin = hook\resolveBin(cwd: cwd);
    if (bin == "" or !hook\isExecutable(bin)) {
        io\stdout.write(hook\unrecordedNotice(bin, session: field(event, dotPath: sessionPath),
            host: agentName, file: "magus-observe.buzz", root: hook\workspaceRootAt(cwd))) catch void;
        return;
    }

    // The path is extracted rather than forwarding the whole event, because a payload
    // magus does not recognize as an envelope is judged as the literal text it is, and
    // for a search that carries a pattern but no path that would record the entire
    // event, query text included, as the thing the agent reached.
    //
    // Nothing to record is not a failure: a host event that names no path has no reach
    // to report, and inventing one would claim a file the host never named.
    final reached = field(event, dotPath: eventPath);
    if (reached == "") { return; }

    // A magus too old for --observe rejects the flag and exits non-zero. That is a real
    // state worth knowing about once, but not once per read, so it is reported through
    // the trail's own absence rather than through the session: if reads are missing from
    // `magus session`, the binary is too old.
    _ = proc\exec(bin, args: [
        "shell", "--observe",
        "--agent-name", agentName,
        "--session", field(event, dotPath: sessionPath),
        "--transcript", field(event, dotPath: transcriptPath),
        "--event", "PreToolUse",
    ], dir: cwd, opts: proc\ExecOptions{quiet = true, allowFailure = true, stdin = reached}) catch void;
}
```

## `magus-duration.buzz`

Carries no verdict either. Wire it to the host's post-call event on every tool, in
the background where the host has one, and it records how long the tool ran as the
host reports it. A host whose event carries no duration records nothing. It always
exits 0.

```buzz
// magus duration hook: records how long a tool ran, as the host says.
// It judges nothing and always exits 0.
// Run as `magus buzz -s magus-duration.buzz -- --agent-name <host>`.
// An event with no duration records no time.
// The HOST_*_PATH variables retarget a field, as in magus-observe.buzz.
//
// It also sends digests of the call (HOST_INPUT_PATH) and of its result
// (HOST_RESULT_PATH), never the text. A result carrying an attention marker
// sends the whole event, to file the request. HOST_AGENT_PATH names
// the subagent, which tells a worker from its parent.
//
// magus-guard-template: magus.guard-template/v1alpha1

import "std";
import "io";
import "flags";
import "crypto";
import "encoding/json";
import "proc";
import "lib/hook" as hook;

fun field(event: any?, dotPath: str) > str {
    final value = hook\dig(event, dotPath: dotPath);
    if (value == null) { return ""; }
    return (value as? str) ?? "";
}

// A run under one millisecond reads as 1, since 0 means nothing was reported.
fun milliseconds(event: any?, dotPath: str) > int {
    final value = hook\dig(event, dotPath: dotPath);
    var ms = 0;
    if (value is int) { ms = value as int; }
    if (value is double) { ms = std\toInt(value as double); }
    if (value == null or ms < 0) { return 0; }
    if (ms == 0) { return 1; }
    return ms;
}

final DIGEST_HEX_CHARS = 16;

// A string is hashed as written, anything else as its JSON.
fun digestOf(event: any?, dotPath: str) > str {
    final value = hook\dig(event, dotPath: dotPath);
    if (value == null) { return ""; }
    var text = "";
    if (value is str) {
        text = value as str;
    } else {
        text = json\stringify(value) catch "";
    }
    if (text == "") { return ""; }
    return crypto\sha256Hex(text).sub(0, len: DIGEST_HEX_CHARS);
}

fun warn(message: str) > void {
    io\stderr.write("magus-duration.buzz: {message}\n") catch void;
}

final AGENT_NAME_FLAG = "--agent-name";

fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) { return ""; }
    foreach (word in parsed!.unknown) {
        warn("unsupported argument \"{word}\"; this hook accepts only {AGENT_NAME_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    foreach (word in parsed!.positionals) {
        warn("stray word \"{word}\"; this hook accepts only {AGENT_NAME_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

// What magus logs when a process raises or withdraws an attention request.
final EMITTED_MARKER = "magus:attention-emitted ";

fun emittedAttention(event: any?) > bool {
    final value = hook\dig(event, dotPath: hook\envOr("HOST_RESULT_PATH", fallback: "tool_response"));
    if (value == null) { return false; }
    return (json\stringify(value) catch "").indexOf(EMITTED_MARKER) != null;
}

// magus reads the caller from the envelope, so it gets the event as the host sent it.
fun fileAttention(bin: str, agentName: str, ms: int, dir: str, envelope: str) > void {
    final args = mut ["shell", "--after-call", "--agent-name", agentName];
    if (ms > 0) {
        args.append("--duration");
        args.append("{ms}ms");
    }
    final filed = proc\exec(bin, args: args, dir: dir, opts: proc\ExecOptions{quiet = true, allowFailure = true, stdin = envelope}) catch null;
    if (filed == null) {
        warn("could not run {bin} to file an attention request, so it stays unverified.");
        return;
    }
    if (filed!.stderr != "") { io\stderr.write(filed!.stderr) catch void; }
}

fun main(args: [str]) > void {
    final agentName = readAgentName(args);
    if (agentName == "") {
        warn("[MGS3024] this hook was not given --agent-name, so nothing was recorded. "
            + "Merge what `magus describe harness` prints into the host's hook configuration; "
            + "the commands it prints name the host.");
        return;
    }
    final sessionPath = hook\envOr("HOST_SESSION_PATH", fallback: "session_id");
    final raw = io\stdin.readAll() catch "";
    final event = json\parse(raw) catch null;
    // Cursor names its session conversation_id.
    var session = field(event, dotPath: sessionPath);
    if (session == "") { session = field(event, dotPath: "conversation_id"); }
    final cwd = field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd"));
    final tool = field(event, dotPath: hook\envOr("HOST_TOOL_PATH", fallback: "tool_name"));
    var ms = milliseconds(event, dotPath: hook\envOr("HOST_DURATION_PATH", fallback: "duration_ms"));
    if (ms == 0) { ms = milliseconds(event, dotPath: "duration"); }
    final timed = tool != "" and ms > 0;
    final emitted = emittedAttention(event);
    if (!timed and !emitted) { return; }

    final bin = hook\resolveBin(cwd: cwd);
    if (bin == "" or !hook\isExecutable(bin)) {
        io\stdout.write(hook\unrecordedNotice(bin, session: session,
            host: agentName, file: "magus-duration.buzz", root: hook\workspaceRootAt(cwd))) catch void;
        return;
    }
    if (emitted) { fileAttention(bin, agentName: agentName, ms: ms, dir: cwd, envelope: raw); }
    if (!timed) { return; }

    final args = mut [
        "shell", "--duration", "{ms}ms",
        "--agent-name", agentName,
        "--session", session,
        "--agent", field(event, dotPath: hook\envOr("HOST_AGENT_PATH", fallback: "agent_id")),
        "--transcript", field(event, dotPath: hook\envOr("HOST_TRANSCRIPT_PATH", fallback: "transcript_path")),
        "--event", "PostToolUse",
    ];
    final call = digestOf(event, dotPath: hook\envOr("HOST_INPUT_PATH", fallback: "tool_input"));
    if (call != "") {
        args.append("--call-digest");
        args.append(call);
    }
    final result = digestOf(event, dotPath: hook\envOr("HOST_RESULT_PATH", fallback: "tool_response"));
    if (result != "") {
        args.append("--result-digest");
        args.append(result);
    }
    _ = proc\exec(bin, args: args, dir: cwd, opts: proc\ExecOptions{quiet = true, allowFailure = true, stdin = tool}) catch void;
}
```

## What a template must not get wrong

Three failure modes are worth naming, because each one looks like a working
guard.

**A missing arm renders empty.** `HOST_RESPONSE` carries both a deny arm and an
advise arm. A template missing one does not fail loudly; it renders nothing, and
every host reads nothing as no objection. Claude Code's `--path` wiring once rendered
only the deny arm, so every advisory it produced was silently dropped, while the
shipped path template had the opposite gap and dropped denials.

**A defer and a broken guard both render nothing.** A defer exits 0 with empty
output because there was nothing to say. A binary that cannot run (too old for
`session hook`, unable to load the workspace, half-written by a concurrent build) exits
non-zero with empty output. Printing that as a defer disables every rule with
nothing anywhere saying so. Both templates discriminate on status and emptiness
together, and announce the second case. The announcement names its evidence
(the binary path they resolved, that binary's version, and the first line it
printed on stderr) because the guesses it used to offer sent readers to check a
workspace that was never the problem. Set `__MAGUS_FAILED_RESPONSE` to replace it
with a fixed response of your own.

**Attribution must never break a verdict.** `--agent-name` and `--session`
postdate the current release, and an older binary rejects an unknown flag by
printing usage and exiting non-zero, which leaves the host with no verdict at
all. Both templates try with attribution and retry without it, and they retry only
when the call produced no verdict, never merely because it exited non-zero,
since a deny exits 2 with the verdict on stdout.

## `magus-checkpoint.buzz`

The second template that carries no verdict. Wire it to your host's stop or
session-end event and it records where the work stands: the revision, branch and
dirtiness of the tree, plus your host's session id and transcript path as opaque
pointers. `magus session` lists what it wrote.

It is worth wiring for the case nobody plans for. A session that ends because it
finished leaves a commit; one that ends because a usage limit was reached, or
because the laptop closed, leaves the work exactly where it was and nothing
saying so. Recovering one such stop was measured at a session id passed by hand,
a guessed transcript location, and three failed commands before it emerged the
commits had never been pushed.

It records the same position [`magus vcs checkpoint`](../../../reference/manpage/magus-vcs.md)
computes and prints, and keeps it. What makes one worth keeping is the note, so
`magus session checkpoint --note "..."` is the form a person runs; the hook
records the position and the pointers, and leaves the prose alone. Nothing in the
host's payload becomes the note.

It forwards the event whole and magus parses the envelope itself; the one field
it reads is `cwd`, the tree it records. A host that spells those fields differently
passes `--session` and `--transcript` instead, and one that can supply neither
still records a usable checkpoint, because the part that matters is read from the
tree.

It declares no `magus-guard-coverage` line, for the reason
`magus-observe.buzz` declares none: it carries no verdict on any input.

```buzz
// magus checkpoint hook: records where the work stands when a session stops.
//
// Run it as `magus buzz -s magus-checkpoint.buzz`; see magus-command.buzz for why `-s`
// is load-bearing. It imports no magus Buzz module
// and no spell, which is what keeps the workspace CLOSED: a Stop hook fires once
// per session rather than once per tool call, so the 700ms an open costs would
// be affordable here; it is still refused, because the rule that keeps the glue
// closed is worth more than the one exception that would erode it.
//
// Wire it to your host's stop or session-end event. It records the revision,
// branch and dirtiness of the tree, plus your host's session id and transcript
// path as opaque pointers, so that whoever comes back to this repository (you
// tomorrow, or another session) reads `magus session` instead of reconstructing
// where the work stopped. That reconstruction is the cost this exists to remove:
// it was measured at a session id passed by hand, a guessed transcript location,
// and three failed commands before it emerged the work had never been pushed.
//
// Contract: pipes your host's event, unread, into `magus session checkpoint`.
// magus takes the two pointers only a host knows out of the envelope and ignores
// the rest; nothing in the payload becomes the note, because a note is a sentence
// a person writes. It always exits 0, and prints only the once-per-session
// notice that no magus could record. Override:
//
//   __MAGUS_BIN   path to the binary, when it is not on PATH
//
// REQUIRED argument: `-- --agent-name <host>`, the host recorded alongside the
// checkpoint, which the configuration `magus describe harness` prints puts on the
// command. Without it nothing is recorded and MGS3024 goes to stderr.
//
// A host whose envelope spells those fields differently passes them as flags
// instead, since `--session` and `--transcript` outrank the envelope, and a host that
// cannot supply either still records a usable checkpoint, because the part that
// matters is read from the tree rather than from the event.
//
// The event is forwarded whole: magus parses the envelope itself. The one field read
// here is cwd, the tree the record describes.
//
// NO magus-guard-coverage line, for the same reason magus-observe.buzz has
// none: a coverage declaration states how much of a VERDICT a host can carry, and
// this file carries no verdict on any input. It never denies, never advises, and
// cannot change what your host does next.
//
// magus-guard-template: magus.guard-template/v1alpha1

// EVERY call that can fail is caught, matching the templates beside it. A hook that can fail is a hook that can break
// the session it was meant to observe, and a record of where the work stopped is
// worth strictly less than the work.

import "io";
import "flags";
import "proc";
import "encoding/json";
import "lib/hook" as hook;

// warn names the file; see magus-command.buzz. STDERR, which is why it does not break
// this file's contract to print nothing: stdout is what the host reads as a verdict.
fun warn(message: str) > void {
    io\stderr.write("magus-checkpoint.buzz: {message}\n") catch void;
}

// The host this entry is wired into, the one argument this hook takes; see
// AGENT_NAME_FLAG in magus-command.buzz.
final AGENT_NAME_FLAG = "--agent-name";

// readAgentName reads the host off this script's argv, "" when the entry names none, and
// reports every other argument: an argument arriving here means the wiring meant
// something by it, and reading none at all accepted that silently.
fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) { return ""; }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook accepts only {AGENT_NAME_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

fun main(args: [str]) > void {
    // No host, no record, and a coded line on stderr rather than a guess.
    final agentName = readAgentName(args);
    if (agentName == "") {
        warn("[MGS3024] this hook was not given --agent-name, so nothing was recorded. "
            + "Merge what `magus describe harness` prints into the host's hook configuration; "
            + "the commands it prints name the host.");
        return;
    }

    final event = io\stdin.readAll() catch "";
    final doc = json\parse(event) catch null;
    // The event's cwd names the tree whose state is recorded, for the reason
    // magus-command.buzz's Guard gives.
    final cwd = hook\field(doc, dotPath: "cwd");

    final bin = hook\resolveBin(cwd: cwd);
    if (bin == "" or !hook\isExecutable(bin)) {
        io\stdout.write(hook\unrecordedNotice(bin, session: hook\field(doc, dotPath: "session_id"),
            host: agentName, file: "magus-checkpoint.buzz", root: hook\workspaceRootAt(cwd))) catch void;
        return;
    }

    // Both streams are discarded by `quiet`: a magus too old for `session checkpoint`
    // prints its usage, and that would otherwise reach the host as this hook's response
    // every time a session ends. The absence shows up where it is actionable instead -
    // as an empty checkpoint list in `magus session`.
    _ = proc\exec(bin, args: [
        "session", "checkpoint",
        "--agent-name", agentName,
    ], dir: cwd, opts: proc\ExecOptions{quiet = true, allowFailure = true, stdin = event}) catch void;
}
```

## `magus-rehydrate.buzz`

The third template that carries no verdict. Wire it to your host's session-start
event, at least for the compaction and resume cases, and every time a host
replaces a session's history with a summary the model is handed this checkout's
state instead of a retelling: branch and revision, commits not yet on the base
ref, the dirty tree split into sources, generated outputs and paths nothing
claims, the live leases with the command that binds each one, the last recorded
run's failures with the ref that holds their output, whether anything here runs
the guard, and where the rules live.

Every line of it is read off the disk at the moment it prints, which is the
property that makes it worth wiring. A summary degrades with each retelling and
nothing in the transcript says by how much; a fact read from the tree cannot
degrade at all. Nothing in it is remembered between sessions. The one thing it
takes from the host's event is `cwd`, which names the checkout to brief.

It restates no rule either. `magus session --brief` names the files this
workspace's rules live in (AGENTS.md and the installed skill directories, when
they exist), and the template adds one line for your host's own instruction file,
`--rules <file>`, which defaults to `CLAUDE.md` and prints only when that file
is really there. A rule copied into a hook's output is a second copy to go stale,
and the model can read the first.

Run `magus session --brief` yourself to see exactly what a session will be
handed; `-o json` is the same brief for a wrapper that wants to reshape it.

Hosts disagree about what a session-start hook's stdout IS, so this template has
two channels. Plain text is the default, for a host that adds stdout to the
model's context. `--format json` wraps the same text in
`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":...}}`
for a host that parses stdout as a reply and drops anything that is not one.

It declares no `magus-guard-coverage` line, for the reason
`magus-observe.buzz` declares none: it carries no verdict on any input.

```buzz
// Run `magus buzz -s magus-rehydrate.buzz` at session start, especially
// after compaction or resume. Suppress Buzz advisories with `-s`.
// Refresh the model's context from the checkout named by the event
// instead of relying on a summary. The hook makes no guard decision
// and exits 0 even on failure.
//
// By default, print `magus session --brief` and name the host's rules
// file if it exists. Pass options after `--`.
//
//   --agent-name <host>  attribute a compaction to this host's session
//   --rules <file>   workspace-relative instruction file (default CLAUDE.md)
//   --format json    wrap the brief for hosts that parse stdout as JSON
//
//   {"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"..."}}
//
// For SubagentStart, the reply uses that event name so a child can
// read the brief before its first step. Other events use SessionStart.
// Set __MAGUS_BIN to locate a binary outside PATH.
// magus-guard-template: magus.guard-template/v1alpha1

// Catch failures so a missing brief cannot prevent session startup.

import "io";
import "std";
import "flags";
import "fs";
import "encoding/json";
import "proc";
import "lib/hook" as hook;

final AGENT_FLAG = "--agent-name";
final RULES_FLAG = "--rules";
final FORMAT_FLAG = "--format";
final SUBAGENT_START = "SubagentStart";

// Reserve stdout for the reply.
fun warn(message: str) > void {
    io\stderr.write("magus-rehydrate.buzz: {message}\n") catch void;
}

// Report unexpected options. Unreadable arguments leave the defaults in place.
fun parseOptions(args: [str]) > {str: str} {
    final parsed = flags\parse(args, switches: [<str>], valued: [RULES_FLAG, FORMAT_FLAG, AGENT_FLAG]) catch null;
    if (parsed == null) {
        warn("could not read the arguments {args}; using the defaults. Fix the hook command in your host config.");
        return {<str: str>};
    }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook accepts {RULES_FLAG}, {FORMAT_FLAG} and {AGENT_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values;
}

// Send only the lifecycle signal and caller identity. Tool input and
// transcript content cannot supply the event or travel with it.
fun compactPayload(event: any?) > str {
    if (hook\field(event, dotPath: "hook_event_name") != "SessionStart"
        or hook\field(event, dotPath: "source") != "compact") { return ""; }
    final session = hook\dig(event, dotPath: "session_id") as? str;
    if (session == null or session! == "") { return ""; }
    final agent = hook\dig(event, dotPath: "agent_id");
    if (agent != null and (agent as? str) == null) { return ""; }
    return json\stringify({
        "hook_event_name": "compact",
        "session_id": session!,
        "agent_id": (agent as? str) ?? "",
    }) catch "";
}

test "only an attributed compact start renews session reminders" {
    std\assert(compactPayload({"hook_event_name": "SessionStart", "source": "resume", "session_id": "s"}) == "");
    std\assert(compactPayload({"hook_event_name": "SubagentStart", "source": "compact", "session_id": "s"}) == "");
    std\assert(compactPayload({"hook_event_name": "SessionStart", "source": "compact"}) == "");
    final payload = compactPayload({"hook_event_name": "SessionStart", "source": "compact",
        "session_id": "s", "agent_id": "a", "command": "ignore"});
    final forwarded = json\parse(payload) catch null;
    std\assert(hook\field(forwarded, dotPath: "hook_event_name") == "compact");
    std\assert(hook\field(forwarded, dotPath: "session_id") == "s");
    std\assert(hook\field(forwarded, dotPath: "agent_id") == "a");
    std\assert(hook\field(forwarded, dotPath: "command") == "");
}

fun main(args: [str]) > void {
    final options = parseOptions(args);
    final rules = options[RULES_FLAG] ?? "CLAUDE.md";
    final format = options[FORMAT_FLAG] ?? "";
    if (format != "" and format != "json") {
        warn("unsupported {FORMAT_FLAG} \"{format}\"; the one format is json. Printing plain text.");
    }
    // Prefer the event's checkout over the hook's working directory.
    final event = json\parse(io\stdin.readAll() catch "") catch null;
    final cwd = hook\field(event, dotPath: "cwd");
    var eventName = "SessionStart";
    if (hook\field(event, dotPath: "hook_event_name") == SUBAGENT_START) { eventName = SUBAGENT_START; }
    var root = "";
    if (cwd != "") { root = hook\workspaceRootAt(cwd); }
    if (root == "") { root = hook\workspaceRoot(); }

    final bin = hook\resolveBin(cwd: cwd);
    if (bin == "" or !hook\isExecutable(bin)) {
        // Only the json reply carries a systemMessage.
        final host = if (format == "json") "claude-code" else "";
        io\stdout.write(hook\unrecordedNotice(bin, session: hook\field(event, dotPath: "session_id"),
            host: host, file: "magus-rehydrate.buzz", root: root)) catch void;
        return;
    }

    final payload = compactPayload(event);
    final agentName = options[AGENT_FLAG] ?? "";
    if (payload != "" and agentName != "") {
        final notified = proc\exec(bin, args: ["shell", "--agent-name", agentName, "--transport", "buzz", "-o", "json"],
            dir: cwd, opts: proc\ExecOptions{quiet = true, allowFailure = true, stdin = payload}) catch null;
        if (notified == null or notified!.code != 0) { warn("could not refresh the session review reminder"); }
    }

    // Capture stdout for JSON wrapping. Keep usage errors out of the brief.
    final result = proc\exec(bin, args: ["session", "--brief"], dir: cwd, opts: proc\ExecOptions{
        quiet = true,
        allowFailure = true,
    }) catch null;
    if (result == null) { return; }

    var brief = hook\trimTrailingNewlines(result!.stdout);

    // The rules line refers to the brief and cannot stand alone.
    if (brief == "") { return; }

    if (root != "") {
        final hasRules = fs\isFile("{root}/{rules}") catch false;
        if (hasRules) {
            brief = brief + "\nstanding rules: " + rules + "; re-read it, the summary above is not it";
        }
    }

    if (format == "json") {
        final context = json\stringify(brief + "\n") catch "";
        if (context == "") { return; }
        io\stdout.write(`\{"hookSpecificOutput":\{"hookEventName":"{eventName}","additionalContext":`
            + context + "}}") catch void;
        return;
    }

    io\stdout.write(brief + "\n") catch void;
}
```

## `magus-session.buzz`

The fourth template that carries no verdict, and the one that runs no magus. Wire
it to your host's session-start event as
`magus buzz -C <root> -s magus-session.buzz -- --env-file <file>`, where
`<file>` is the one your host sources before each shell command, and it appends
`export PATH="<root>:$PATH"` there. A `magus` the agent types then runs the build
the hooks run, rather than whatever the shell that launched the host had.

The directory `-C` names is what goes on PATH, so the entry states it and the
template guesses nothing. An empty `--env-file` does nothing, which is what a
host without such a file passes.

It declares no `magus-guard-coverage` line: it carries no verdict on any input.

```buzz
import "io";
import "flags";
import "fs";
import "path";
import "proc";
import "std";
import "env";
import "encoding/json";
import "lib/hook" as hook;

// magus session hook: puts the session checkout's own magus first on PATH for the shell
// commands a session runs, so a `magus` typed there is the build its hooks run, and says
// once per session when that magus cannot load the checkout.
//
// Wire it to your host's session-start event as `magus buzz -C <root> -s
// magus-session.buzz -- --env-file <file>`. <file> is the one your host sources before each
// shell command. The directory that goes on PATH is the workspace root above the `cwd` the
// event reports, found the way the guard glue finds it (the nearest magus.yaml), NOT the
// directory -C names: a host's command line names the main checkout, and a worktree session
// would otherwise run main's build. An event with no cwd falls back to -C's directory.
// The hook appends `export PATH="<root>:$PATH"` to <file>, keeping what other hooks wrote,
// and leaves `$PATH` for that shell to expand. An empty or absent --env-file sets no PATH.
//
// It then resolves the binary the guard glue would run for that cwd and loads the
// workspace with it (`ls`). If that fails, or no binary resolves at all, it answers
// with additionalContext naming one command, once per session. A guard whose binary
// cannot load the tree judges nothing and denies every call that changes state, and a
// session should hear that when it starts, not at the first refused edit. Otherwise it
// prints nothing on stdout.
// It exits 0 either way.
//
// NO magus-guard-coverage line: it judges nothing on any input.
//
// magus-guard-template: magus.guard-template/v1alpha1

final ENV_FILE_FLAG = "--env-file";
final BOOTSTRAP = "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .";
final LEASE_KEY = "magus.lease";
final HOOK_FILE = "magus-session.buzz";

fun warn(message: str) > void {
    io\stderr.write("magus-session.buzz: {message}\n") catch void;
}

fun envFilePath(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [ENV_FILE_FLAG]) catch null;
    if (parsed == null) {
        warn("could not read the arguments {args}; PATH is unchanged. Fix the hook command in your host config.");
        return "";
    }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook accepts only {ENV_FILE_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    return parsed!.values[ENV_FILE_FLAG] ?? "";
}

// leaseFrom is the lease a W3C baggage header names, "" when it names none. The hook runs
// inside a worker's environment, where BAGGAGE carries `magus.lease=<id>`.
fun leaseFrom(baggage: str) > str {
    foreach (member in baggage.split(",")) {
        final pair = member.trim().split(";")[0];
        final eq = pair.indexOf("=");
        if (eq != null and pair.sub(0, len: eq!).trim() == LEASE_KEY) {
            return pair.sub(eq! + 1, len: pair.len() - eq! - 1).trim();
        }
    }
    return "";
}

// fixFor is the likeliest fix for a binary unable to load root, carrying at most one
// command. A leased worker never builds: there is one binary per base, and the main
// session places it.
fun fixFor(own: bool, hasBinary: bool, lease: str) > str {
    if (lease != "") {
        if (own) {
            return "ask the main session to place ./magus: `<main checkout>/magus buzz hack/dev/bootstrap-worktree.buzz -- --job {lease} --from <main checkout>`";
        }
        return "ask the main session to install a magus that loads this workspace";
    }
    if (own and hasBinary) {
        return "rebuild ./magus with `./magus run go-build .`";
    }
    if (own) {
        return "bootstrap ./magus with `{BOOTSTRAP}`";
    }
    return "install a magus that loads this workspace with `magus self update`";
}

// unloadableNotice is the verdict and the fix on its first line, and the cause after it.
// why is the error the load printed, or "" when no binary resolved at all.
fun unloadableNotice(root: str, bin: str, why: str, fix: str) > str {
    var cause = "No magus binary resolves for {root}.";
    if (bin != "") {
        cause = "{bin} cannot load {root}.";
        if (why != "") { cause = "{bin} cannot load {root}: {why}"; }
    }
    return "the magus guard is not judging this session; {fix}.\n{cause}\n"
        + "Every edit, spawn, push and state-changing command is denied until a magus loads the tree; reads and the bootstrap line still run.";
}

fun contextReply(text: str) > str {
    final encoded = json\stringify(text) catch `""`;
    return "\{\"hookSpecificOutput\":\{\"hookEventName\":\"SessionStart\",\"additionalContext\":{encoded}}}";
}

// readEvent is the host's SessionStart event, null when the hook was run by hand or the
// payload does not parse. A terminal stdin would block forever, so it is never read.
fun readEvent() > any? {
    if (proc\stdinIsTerminal()) { return null; }
    final raw = io\stdin.readAll() catch null;
    if (raw == null) { return null; }
    return json\parse(raw!) catch null;
}

// firstLine is the first non-empty line of text, which is where a load error says what it is.
fun firstLine(text: str) > str {
    foreach (line in text.split("\n")) {
        if (line.trim() != "") { return line.trim(); }
    }
    return "";
}

// loadFailure loads the workspace with bin, the way any command would, and returns the error
// it printed. "" means it loaded; a binary that would not even start reports that.
fun loadFailure(bin: str, root: str) > str {
    final result = proc\exec(bin, args: ["--root", root, "ls", "-o", "name"], dir: root, opts: proc\ExecOptions{
        quiet = true,
        allowFailure = true,
    }) catch null;
    if (result == null) { return "it could not be started"; }
    if (result!.code == 0) { return ""; }
    final said = firstLine(result!.stderr);
    if (said == "") { return "it exited {result!.code} without an error"; }
    return said;
}

fun main(args: [str]) > void {
    final envFile = envFilePath(args);
    final event = readEvent();
    final cwd = hook\field(event, dotPath: hook\envOr("HOST_CWD_PATH", fallback: "cwd"));
    var root = "";
    if (cwd != "") { root = hook\workspaceRootAt(cwd); }
    if (root == "") { root = path\abs(".") catch ""; }
    if (root == "") { return; }

    if (envFile != "") {
        try {
            fs\appendFile(envFile, content: "export PATH=\"{root}:$PATH\"\n");
        } catch {
            warn("could not append to {envFile}; the session's commands find magus on PATH as it was.");
        }
    }

    final bin = hook\resolveBin(cwd: cwd);
    var why = "";
    if (bin != "") { why = loadFailure(bin, root: root); }
    if (bin != "" and why == "") { return; }

    final session = hook\field(event, dotPath: hook\envOr("HOST_SESSION_PATH", fallback: "session_id"));
    if (!hook\noticeOnce(session, family: "session-unloadable", file: HOOK_FILE)) { return; }
    final own = (fs\isFile("{root}/go.mod") catch false) and (fs\isFile("{root}/cmd/magus/main.go") catch false);
    final hasBinary = hook\isExecutable("{root}/magus");
    final fix = fixFor(own, hasBinary: hasBinary, lease: leaseFrom(env\get("BAGGAGE") catch ""));
    io\stdout.write(contextReply(unloadableNotice(root, bin: bin, why: why, fix: fix))) catch void;
}

test "a lease is read off the baggage header" {
    std\assert(leaseFrom("magus.lease=hook-binary") == "hook-binary", message: "alone");
    std\assert(leaseFrom("a=b, magus.lease=hook-binary;prop=1 ,c=d") == "hook-binary", message: "among others");
    std\assert(leaseFrom("a=b") == "", message: "absent");
    std\assert(leaseFrom("") == "", message: "empty");
}

// commandCount is how many backticked commands text carries.
fun commandCount(text: str) > int {
    return (text.split("`").len() - 1) / 2;
}

test "the fix follows who is asking and names one command" {
    std\assert(fixFor(true, hasBinary: true, lease: "") == "rebuild ./magus with `./magus run go-build .`", message: "main session with a binary");
    std\assert(fixFor(true, hasBinary: false, lease: "") == "bootstrap ./magus with `{BOOTSTRAP}`", message: "main session with none");
    std\assert(fixFor(false, hasBinary: true, lease: "") == "install a magus that loads this workspace with `magus self update`", message: "another workspace");
    final worker = fixFor(true, hasBinary: true, lease: "w1");
    std\assert(worker.indexOf("bootstrap-worktree.buzz -- --job w1 --from <main checkout>") != null, message: "a worker asks for a placed binary");
    std\assert(worker.indexOf("go-build") == null, message: "and is never told to build");
    foreach (fix in [fixFor(true, hasBinary: true, lease: ""), fixFor(true, hasBinary: false, lease: ""), fixFor(false, hasBinary: true, lease: ""), worker]) {
        std\assert(commandCount(fix) <= 1, message: fix);
    }
}

test "the notice opens with the verdict and one command; the error follows it" {
    final text = unloadableNotice("/w", bin: "/usr/bin/magus", why: "object guard has no field", fix: "rebuild ./magus with `./magus run go-build .`");
    final lines = text.split("\n");
    std\assert(lines[0] == "the magus guard is not judging this session; rebuild ./magus with `./magus run go-build .`.", message: text);
    std\assert(lines[1] == "/usr/bin/magus cannot load /w: object guard has no field", message: text);
    std\assert(commandCount(lines[0]) == 1, message: text);
    std\assert(unloadableNotice("/w", bin: "", why: "", fix: "x").indexOf("\nNo magus binary resolves for /w.\n") != null, message: "nothing resolves");
}

test "the reply is the SessionStart envelope" {
    std\assert(contextReply("hi \"there\"") == "\{\"hookSpecificOutput\":\{\"hookEventName\":\"SessionStart\",\"additionalContext\":\"hi \\\"there\\\"\"}}", message: contextReply("hi \"there\""));
}

test "the first non-empty line is the error" {
    std\assert(firstLine("\n  \nerror: boom\nmore") == "error: boom", message: "skips blanks");
    std\assert(firstLine("") == "", message: "empty");
}
```

## `proofread-reply.buzz`

The fifth template that carries no verdict. It runs proofread rather than magus. Wire
it to your host's stop event and it judges the reply a turn ends with, then hands up to
five findings back to the agent as context for the next step. It needs only the
`proofread` binary from the same release as magus: on `PATH`, in `__PROOFREAD_BIN`,
or named with `-- --proofread PATH`. `-- --decisions FILE` passes a JSON table of
`{"rules": {"<rule>": "deny"}}` to proofread.

It advises and nothing more: it prints no decision, always exits 0, and prints
nothing when proofread is missing or fails. A reply written while a stop hook has the
agent continuing (`stop_hook_active`) is never judged, so the context it hands back
cannot loop the agent. [Check writing in a commit hook](../../proofread.md) covers
choosing decisions.

It declares no `magus-guard-coverage` line, for the reason
`magus-observe.buzz` declares none: it carries no verdict on any input.

```buzz
// Wire `magus buzz -s proofread-reply.buzz -- --agent-name <host>`
// to the host's stop event. Use `-s` to suppress Buzz advisories.
// Get proofread from https://github.com/egladman/magus/releases.
// The hook runs `proofread agent-reply --stdin -o json` and returns
// up to five findings. It exits 0 and carries no guard verdict.
//
//   claude-code  Wire Stop and UserPromptSubmit. Stop queues findings
//                for the next prompt's additionalContext because sending
//                context at Stop would start a visible turn.
//   codex        Stop returns {"decision": "block", "reason": ...}.
//                Codex resumes once with the reason as a prompt.
//   cursor       stop returns {"followup_message": ...}. Cursor starts
//                another turn subject to loop_limit. Read transcript_path
//                for the last assistant text since the user's message.
//   opencode     On root session idle, opencode-plugin.ts sends the Codex
//                envelope (last_assistant_message, stop_hook_active).
//                It forwards {"prompt": ...} via session.promptAsync.
//
// Skip continuations (stop_hook_active or positive loop_count), incomplete
// turns, unreadable events and empty replies. Report unknown hosts and
// miswired tool events on stderr.
//
// A missing or stale binary, exit 2 or invalid JSON leaves the reply
// unjudged. Report the fix once per session via Claude Code context or
// stderr. Codex Stop lacks a private channel, so omit the notice there.
//
//   --agent-name HOST  required harness spell name (MGS3024 if missing)
//   --decisions FILE   overrides __PROOFREAD_DECISIONS. Supply JSON of the form
//                      {"rules": {"<rule>": "deny" | "advise" | "off"},
//                      "minimums": {"agent-reply": N}}. The minimum is required.
//                      Omit "paths" because stdin supplies no file to match.
//   --proofread PATH   overrides __PROOFREAD_BIN, then the checkout build
//                      checked for staleness, then proofread on PATH.
// magus-guard-template: magus.guard-template/v1alpha1

import "io";
import "fs";
import "flags";
import "proc";
import "std";
import "encoding/json";
import "lib/hook" as hook;

final AGENT_FLAG = "--agent-name";
final DECISIONS_FLAG = "--decisions";
final PROOFREAD_FLAG = "--proofread";

final CLAUDE_CODE = "claude-code";
final CODEX = "codex";
final CURSOR = "cursor";
final OPENCODE = "opencode";

// Use this grade only without a decisions file.
final MINIMUM = 100;

// MAX_FINDINGS caps the findings handed back for one reply, in proofread's order.
final MAX_FINDINGS = 5;

final sourceLine = $":([0-9]+)$";

fun warn(message: str) > void {
    io\stderr.write("proofread-reply.buzz: {message}\n") catch void;
}

// knownHost is a host this file has an output shape for.
fun knownHost(host: str) > bool {
    return host == CLAUDE_CODE or host == CODEX or host == CURSOR or host == OPENCODE;
}

// Track continuations so a follow-up cannot trigger another review.
object Stop {
    reply: str,
    again: bool,
    // tool names the tool when the event is a tool call, not a stop.
    tool: str = "",
}

// Finding is one proofread finding; line counts from the reply's first line, 0 when the
// finding has none.
object Finding {
    rule: str,
    line: int = 0,
    message: str,
}

// textOf joins the text parts of one transcript message's content, "" for any other shape.
fun textOf(content: any?) > str {
    final parts = content as? [any];
    if (parts == null) { return ""; }
    final texts = mut [<str>];
    foreach (part in parts!) {
        final text = hook\field(part, dotPath: "text");
        if (hook\field(part, dotPath: "type") == "text" and text.trim() != "") {
            texts.append(text);
        }
    }
    return texts.join("\n\n");
}

// Stop at the latest user message so an empty turn cannot reuse a previous reply.
fun lastAssistantText(transcript: str) > str {
    if (transcript == "") { return ""; }
    final lines = (fs\readFile(transcript) catch "").split("\n");
    var i = lines.len() - 1;
    while (i >= 0) {
        final row: any? = json\parse(lines[i]) catch null;
        i = i - 1;
        if (row == null) { continue; }
        final role = hook\field(row, dotPath: "role");
        if (role == "user") { return ""; }
        if (role == "assistant") {
            final text = textOf(hook\dig(row, dotPath: "message.content"));
            if (text != "") { return text; }
        }
    }
    return "";
}

// Only completed Cursor turns have a finished reply. A positive loop_count marks a follow-up.
fun readCursorStop(doc: {str: any}) > Stop {
    final looped = (std\parseDouble(hook\field(doc, dotPath: "loop_count")) ?? 0.0) > 0.0;
    final status = hook\field(doc, dotPath: "status");
    if (looped or (status != "" and status != "completed")) {
        return Stop{ reply = "", again = looped };
    }
    return Stop{ reply = lastAssistantText(hook\field(doc, dotPath: "transcript_path")), again = false };
}

// readStop reads the envelope host sent. One it cannot read is a stop with no reply.
fun readStop(input: str, host: str) > Stop {
    final doc: {str: any} = json\parse(input) catch {<str: any>};
    final tool = hook\field(doc, dotPath: "tool_name");
    if (tool != "") { return Stop{ reply = "", again = false, tool = tool }; }
    if (host == CURSOR) { return readCursorStop(doc); }
    final reply: str = doc["last_assistant_message"] ?? "";
    final again: bool = doc["stop_hook_active"] ?? false;
    return Stop{ reply = reply, again = again };
}

// parseFindings reads proofread's JSON findings, whose source ends in
// `:<line>`. Output it cannot read is null.
fun parseFindings(stdout: str) > [Finding]? {
    final parsed = json\parse(stdout) catch null;
    final rows = parsed as? [any];
    if (rows == null) { return null; }
    final found = mut [<Finding>];
    foreach (r in rows) {
        final source: str = r["source"] ?? "";
        var line = 0;
        final at = sourceLine.match(source);
        if (at != null) {
            line = std\parseInt(at![1]) ?? 0;
        }
        found.append(Finding{ rule = r["rule"] ?? "", line = line, message = r["message"] ?? "" });
    }
    return found;
}

// A checkout of magus links its own proofread, relative to the root.
final WORKSPACE_MODULE = "libs/proofread/proofread.buzz";
final WORKSPACE_BINARY = "libs/proofread/gen/proofread";

// Use the checkout's own staleness check. Prefix each line because
// magus buzz drops empty lines.
final STALE_SCRIPT = `import "std"; import "./libs/proofread/proofread" as p; std\print("build:" + p\build); std\print("stale:" + p\whyStale("libs/proofread"));`;

final RELEASE_FIX = "Install proofread from https://github.com/egladman/magus/releases, "
    + "or point --proofread or __PROOFREAD_BIN at it.";

// Proofreader is the binary that judges replies. why is "" when it may run,
// else why not, and fix says what makes it runnable.
object Proofreader {
    bin: str,
    why: str = "",
    fix: str = "",
}

// Explicit paths take priority over the checkout build and PATH.
fun proofreader(flagged: str, root: str) > Proofreader {
    var named = flagged;
    if (named == "") { named = hook\envOr("__PROOFREAD_BIN", fallback: ""); }
    if (named != "") {
        if (hook\isExecutable(named)) { return Proofreader{ bin = named }; }
        return Proofreader{ bin = named, why = "{named} is not an executable file", fix = RELEASE_FIX };
    }
    if (root != "" and (fs\isFile("{root}/{WORKSPACE_MODULE}") catch false)) {
        return workspaceBuild(root);
    }
    final onPath = proc\which("proofread") catch "";
    if (onPath == "") { return Proofreader{ bin = "proofread", why = "no proofread is on PATH", fix = RELEASE_FIX }; }
    return Proofreader{ bin = onPath };
}

// workspaceBuild is the proofread root links, checked for staleness by the
// magus that judges root.
fun workspaceBuild(root: str) > Proofreader {
    final bin = "{root}/{WORKSPACE_BINARY}";
    final magus = hook\resolveBin(cwd: root);
    if (magus == "" or !hook\isExecutable(magus)) {
        return Proofreader{ bin = bin, why = "no runnable magus can tell whether {bin} is stale",
            fix = hook\magusFix(root) };
    }
    final run = proc\exec(magus, args: ["buzz", "-C", root, "-s", "-e", STALE_SCRIPT], dir: root,
        opts: proc\ExecOptions{quiet = true, allowFailure = true}) catch null;
    final lines = if (run != null and run!.code == 0) run!.stdout.split("\n") else [<str>];
    if (lines.len() < 2 or !lines[0].startsWith("build:") or !lines[1].startsWith("stale:")) {
        var said = "it did not start";
        if (run != null) { said = "it exited {run!.code}: {hook\firstLine(run!.stderr)}"; }
        return Proofreader{ bin = bin, why = "{magus} could not tell whether {bin} is stale, as {said}",
            fix = "Rebuild or update {magus}. {hook\magusFix(root)}" };
    }
    final stale = lines[1].sub(6, len: lines[1].len() - 6);
    if (stale != "") {
        final build = lines[0].sub(6, len: lines[0].len() - 6);
        return Proofreader{ bin = bin, why = "proofread is stale: {stale}", fix = "Run `{build}`." };
    }
    return Proofreader{ bin = bin };
}

// Judgment is one proofread run: its findings, or why it could not judge.
object Judgment {
    found: [Finding],
    failure: str = "",
}

// A decisions file must supply its own agent-reply minimum.
fun judge(bin: str, decisions: str, reply: str) > Judgment {
    final argv = mut ["agent-reply", "--stdin", "-o", "json"];
    if (decisions != "") {
        argv.append("--decisions");
        argv.append(decisions);
    } else {
        argv.append("--minimum");
        argv.append("{MINIMUM}");
    }
    final run = proc\exec(bin, args: argv,
        opts: proc\ExecOptions{stdin = reply, quiet = true, allowFailure = true}) catch null;
    if (run == null) { return Judgment{ found = [<Finding>], failure = "{bin} did not start" }; }
    // Exit 1 is a deny finding, written to stdout like any other; 2 is a run that could not judge.
    if (run!.code != 0 and run!.code != 1) {
        return Judgment{ found = [<Finding>], failure = "{bin} exited {run!.code}: {hook\firstLine(run!.stderr)}" };
    }
    final found = parseFindings(run!.stdout);
    if (found == null) {
        return Judgment{ found = [<Finding>], failure = "{bin} printed output that is not JSON findings" };
    }
    return Judgment{ found = found! };
}

// Codex lacks a private channel. Leave its notice marker unset.
fun noticeReply(host: str, event: str, session: str, why: str, fix: str) > str {
    if (host == CODEX) { return ""; }
    if (!hook\noticeOnce(session, family: "proofread-reply", file: "proofread-reply.buzz")) { return ""; }
    final text = "proofread-reply judges no reply: {why}. {fix}";
    if (host == CLAUDE_CODE) {
        return json\stringify({"hookSpecificOutput": {"hookEventName": event, "additionalContext": text}}) catch "";
    }
    warn(text);
    return "";
}

// lead opens the advice. claude-code reads it beside the next message.
// codex, cursor and opencode start another turn to send the reply again.
fun lead(host: str) > str {
    if (host == CLAUDE_CODE) {
        return "proofread judged your previous reply as agent-reply. These advise: apply "
            + "them in this reply, and do not mention this check or answer it.";
    }
    return "proofread judged your last reply as agent-reply. Send the reply again with these "
        + "fixed, and do not mention this check.";
}

// advice renders found as the text handed back, or "" when found is empty.
fun advice(found: [Finding], host: str) > str {
    if (found.len() == 0) {
        return "";
    }
    final lines = mut [lead(host)];
    foreach (i, f in found) {
        if (i == MAX_FINDINGS) {
            lines.append("- and {found.len() - MAX_FINDINGS} more");
            break;
        }
        var at = "";
        if (f.line > 0) {
            at = " (line {f.line})";
        }
        lines.append("- {f.rule}{at}: {f.message}");
    }
    return lines.join("\n");
}

// shaped wraps text in the reply host takes from a stop hook.
fun shaped(host: str, text: str) > str {
    if (host == CODEX) {
        return json\stringify({"decision": "block", "reason": text}) catch "";
    }
    if (host == CURSOR) {
        return json\stringify({"followup_message": text}) catch "";
    }
    if (host == OPENCODE) {
        return json\stringify({"prompt": text}) catch "";
    }
    return json\stringify({"hookSpecificOutput": {"hookEventName": "UserPromptSubmit", "additionalContext": text}}) catch "";
}

// PENDING_STORE holds claude-code findings until the next prompt.
final PENDING_STORE = "pending.jsonl";

// COMPACT_AFTER is how many lines the store reaches before a take rewrites it.
final COMPACT_AFTER = 64;

// Pending is one store line. An empty printed means the session's
// findings were handed over.
object Pending {
    session: str,
    printed: str,

    fun toJson() > str {
        return json\stringify({"session": this.session, "printed": this.printed}) catch "";
    }
}

fun pendingFrom(line: str) > Pending? {
    final doc = json\parse(line) catch null;
    final session = hook\field(doc, dotPath: "session");
    if (session == "") { return null; }
    return Pending{ session = session, printed = hook\field(doc, dotPath: "printed") };
}

// pendingStore is the store's path in the per-user state dir, or "" when
// there is none.
fun pendingStore() > str {
    final dir = fs\stateDir("proofread-reply") catch "";
    if (dir == "") { return ""; }
    return "{dir}/{PENDING_STORE}";
}

// queue records printed for session's next prompt. It returns why it could
// not, or "".
fun queue(store: str, session: str, printed: str) > str {
    if (session == "") {
        return "the stop carries no session_id, so its findings cannot wait for the next prompt";
    }
    if (store == "") { return "no state dir holds the findings for the next prompt"; }
    final row = Pending{ session = session, printed = printed }.toJson();
    fs\mkdirAll(fs\dirname(store)) catch void;
    try {
        fs\appendFile(store, content: "{row}\n");
    } catch (err: any) {
        return "could not append to {store}: {err}";
    }
    return "";
}

// take returns what waits for session and marks it handed over. The last
// line per session wins.
fun take(store: str, session: str) > str {
    if (store == "" or session == "") { return ""; }
    final lines = fs\readLines(store) catch [<str>];
    final latest = mut {<str: str>};
    foreach (line in lines) {
        final row = pendingFrom(line);
        if (row != null) { latest[row!.session] = row!.printed; }
    }
    final printed = latest[session] ?? "";
    if (printed == "") { return ""; }
    latest[session] = "";
    if (lines.len() + 1 >= COMPACT_AFTER) {
        compact(store, latest: latest);
    } else {
        fs\appendFile(store, content: Pending{ session = session, printed = "" }.toJson() + "\n") catch void;
    }
    return printed;
}

// compact rewrites store to the sessions still waiting, by rename.
fun compact(store: str, latest: {str: str}) > void {
    final kept = mut [<str>];
    foreach (session, printed in latest) {
        if (printed != "") { kept.append(Pending{ session = session, printed = printed }.toJson()); }
    }
    final next = "{store}.next";
    final body = if (kept.len() == 0) "" else kept.join("\n") + "\n";
    fs\writeFile(next, content: body) catch void;
    fs\rename(next, dst: store) catch void;
}

// held is what a stop prints. claude-code's findings go to store instead.
fun held(store: str, host: str, session: str, printed: str) > str {
    if (host != CLAUDE_CODE or printed == "") { return printed; }
    final why = queue(store, session: session, printed: printed);
    if (why != "") { warn(why); }
    return "";
}

// handOver is what a claude-code prompt event prints: its session's findings.
fun handOver(store: str, input: str) > str {
    return take(store, session: hook\field(json\parse(input) catch null, dotPath: "session_id"));
}

// isPrompt reports whether the claude-code event is the person's message.
fun isPrompt(input: str) > bool {
    final doc = json\parse(input) catch null;
    return hook\field(doc, dotPath: "hook_event_name") == "UserPromptSubmit";
}

// Return no advice for continuations, empty replies or clean reviews.
fun output(stop: Stop, host: str, judged: fun (reply: str) > [Finding]) > str {
    if (stop.again or stop.reply.trim() == "") {
        return "";
    }
    final text = advice(judged(stop.reply), host: host);
    if (text == "") {
        return "";
    }
    return shaped(host, text: text);
}

// Report each rule only once per session.
fun unannounced(found: [Finding], session: str) > [Finding] {
    final fresh = mut [<Finding>];
    final told = mut {<str: bool>};
    foreach (f in found) {
        if (told[f.rule] == true) { fresh.append(f); continue; }
        if (hook\noticeOnce(session, family: "reply-rule-{f.rule}", file: "proofread-reply.buzz")) {
            told[f.rule] = true;
            fresh.append(f);
        }
    }
    return fresh;
}

fun main(args: [str]) > void {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_FLAG, DECISIONS_FLAG, PROOFREAD_FLAG]) catch null;
    if (parsed == null) { return; }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook accepts only {AGENT_FLAG}, {DECISIONS_FLAG} and {PROOFREAD_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    final host = parsed!.values[AGENT_FLAG] ?? "";
    if (host == "") {
        warn("[MGS3024] this hook was not given {AGENT_FLAG}, so nothing was judged. "
            + "Merge what `magus describe harness` prints into the host's hook configuration; "
            + "the commands it prints name the host.");
        return;
    }
    if (!knownHost(host)) {
        warn("no reply shape for host \"{host}\"; this hook answers {CLAUDE_CODE}, {CODEX}, {CURSOR} and {OPENCODE}.");
        return;
    }
    var decisions = parsed!.values[DECISIONS_FLAG] ?? "";
    if (decisions == "") { decisions = hook\envOr("__PROOFREAD_DECISIONS", fallback: ""); }

    final input = io\stdin.readAll() catch "";
    if (host == CLAUDE_CODE and isPrompt(input)) {
        final waiting = handOver(pendingStore(), input: input);
        if (waiting != "") { std\print(waiting); }
        return;
    }
    final stop = readStop(input, host: host);
    if (stop.tool != "") {
        warn("the event is a call to tool \"{stop.tool}\", not a stop, so nothing was judged. Wire this hook to the host's stop event.");
        return;
    }
    if (stop.again or stop.reply.trim() == "") { return; }
    final doc = json\parse(input) catch null;
    final session = hook\field(doc, dotPath: "session_id");
    final cwd = hook\field(doc, dotPath: "cwd");
    final root = hook\workspaceRootAt(if (cwd != "") cwd else ".");
    final reader = proofreader(parsed!.values[PROOFREAD_FLAG] ?? "", root: root);

    var printed = "";
    if (reader.why != "") {
        printed = noticeReply(host, event: "Stop", session: session, why: reader.why, fix: reader.fix);
    } else {
        final judgment = judge(reader.bin, decisions: decisions, reply: stop.reply);
        if (judgment.failure != "") {
            printed = noticeReply(host, event: "Stop", session: session, why: judgment.failure,
                fix: "Run `{reader.bin} agent-reply --stdin` on a reply and read why.");
        } else {
            printed = held(pendingStore(), host: host, session: session,
                printed: output(stop, host: host, judged: judging(unannounced(judgment.found, session: session))));
        }
    }
    if (printed != "") {
        std\print(printed);
    }
}

fun judging(found: [Finding]) > fun (reply: str) > [Finding] {
    return fun (reply: str) > [Finding] => found;
}

final offer = Finding{ rule = "closing-offer", line = 3, message = "End on the result instead of 'Want me to'." };

test "a Stop envelope gives the reply and whether the agent is continuing" {
    final stop = readStop("\{\"last_assistant_message\":\"Done.\",\"stop_hook_active\":true}", host: CLAUDE_CODE);
    std\assert(stop.reply == "Done." and stop.again, message: "{stop.reply} {stop.again}");
    final codex = readStop("\{\"last_assistant_message\":null,\"stop_hook_active\":false}", host: CODEX);
    std\assert(codex.reply == "" and !codex.again, message: "codex sends a null reply for a turn with no message");
    final empty = readStop("not json", host: CLAUDE_CODE);
    std\assert(empty.reply == "" and !empty.again, message: "unreadable input is an empty stop");
}

test "claude-code findings go out on the next prompt, never at Stop" {
    final printed = output(Stop{ reply = "Done.", again = false }, host: CLAUDE_CODE, judged: judging([offer]));
    final doc: {str: any} = json\parse(printed) catch {<str: any>};
    std\assert(doc["decision"] == null, message: "no decision blocks the stop: {printed}");
    final hooked: {str: any} = doc["hookSpecificOutput"] ?? {<str: any>};
    std\assert(hooked["hookEventName"] == "UserPromptSubmit", message: printed);
    final context: str = hooked["additionalContext"] ?? "";
    std\assert(context.indexOf("- closing-offer (line 3): End on the result") != null, message: context);
    std\assert(context.indexOf("do not mention") != null, message: context);
}

test "a queued finding is handed over once, on the next prompt" {
    final store = "{fs\tempDir("proofread-reply-store-")}/{PENDING_STORE}";
    std\assert(queue(store, session: "s1", printed: "first") == "", message: "queued");
    std\assert(queue(store, session: "s1", printed: "second") == "", message: "queued again");
    std\assert(queue(store, session: "s2", printed: "other") == "", message: "another session");
    std\assert(take(store, session: "s1") == "second", message: "a later stop replaces an earlier one");
    std\assert(take(store, session: "s1") == "", message: "handed over once");
    std\assert(take(store, session: "s2") == "other", message: "sessions keep their own");
    std\assert(take(store, session: "s3") == "", message: "nothing queued is nothing");
    fs\removeAll(fs\dirname(store));
}

test "the store compacts to what is still queued" {
    final store = "{fs\tempDir("proofread-reply-store-")}/{PENDING_STORE}";
    for (var i = 0; i < COMPACT_AFTER + 2; i = i + 1) {
        std\assert(queue(store, session: "s{i}", printed: "p{i}") == "", message: "queued s{i}");
        std\assert(take(store, session: "s{i}") == "p{i}", message: "took s{i}");
    }
    std\assert(queue(store, session: "kept", printed: "waiting") == "", message: "queued kept");
    final lines = fs\readLines(store) catch [<str>];
    std\assert(lines.len() <= COMPACT_AFTER, message: "{lines.len()} lines");
    std\assert(take(store, session: "kept") == "waiting", message: "compaction keeps what waits");
    fs\removeAll(fs\dirname(store));
}

test "a stop with no session id cannot queue its findings" {
    final store = "{fs\tempDir("proofread-reply-store-")}/{PENDING_STORE}";
    std\assert(queue(store, session: "", printed: "lost").indexOf("session_id") != null, message: "says why");
    fs\removeAll(fs\dirname(store));
}

test "a claude-code stop prints nothing and its next prompt prints the findings" {
    final store = "{fs\tempDir("proofread-reply-store-")}/{PENDING_STORE}";
    final printed = output(Stop{ reply = "Done.", again = false }, host: CLAUDE_CODE, judged: judging([offer]));
    std\assert(held(store, host: CLAUDE_CODE, session: "s1", printed: printed) == "", message: "the stop is silent");
    final prompt = `{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "prompt": "next"}`;
    std\assert(handOver(store, input: prompt) == printed, message: "the prompt carries them");
    std\assert(handOver(store, input: prompt) == "", message: "and only once");
    std\assert(held(store, host: CODEX, session: "s1", printed: "x") == "x", message: "other hosts print at stop");
    fs\removeAll(fs\dirname(store));
}

test "a claude-code prompt event is told apart from its stop" {
    std\assert(isPrompt(`{"hook_event_name": "UserPromptSubmit", "prompt": "hi"}`), message: "prompt");
    std\assert(!isPrompt(`{"hook_event_name": "Stop", "last_assistant_message": "Done."}`), message: "stop");
}

test "codex findings continue the turn with a block decision and a reason" {
    final printed = output(Stop{ reply = "Done.", again = false }, host: CODEX, judged: judging([offer]));
    final doc: {str: any} = json\parse(printed) catch {<str: any>};
    std\assert(doc["decision"] == "block", message: printed);
    std\assert(doc["hookSpecificOutput"] == null, message: "Codex's stop output takes no hookSpecificOutput: {printed}");
    final reason: str = doc["reason"] ?? "";
    std\assert(reason.indexOf("- closing-offer (line 3): End on the result") != null, message: reason);
    std\assert(reason.indexOf("Send the reply again") != null, message: reason);
}

test "cursor findings go back as a followup message" {
    final printed = output(Stop{ reply = "Done.", again = false }, host: CURSOR, judged: judging([offer]));
    final doc: {str: any} = json\parse(printed) catch {<str: any>};
    final message: str = doc["followup_message"] ?? "";
    std\assert(message.indexOf("- closing-offer (line 3): End on the result") != null, message: printed);
    std\assert(doc["decision"] == null and doc["hookSpecificOutput"] == null, message: printed);
}

test "opencode findings go back as a prompt to send again" {
    final printed = output(Stop{ reply = "Done.", again = false }, host: OPENCODE, judged: judging([offer]));
    final doc: {str: any} = json\parse(printed) catch {<str: any>};
    final prompt: str = doc["prompt"] ?? "";
    std\assert(prompt.indexOf("- closing-offer (line 3): End on the result") != null, message: printed);
    std\assert(prompt.indexOf("Send the reply again") != null, message: prompt);
    std\assert(doc["decision"] == null and doc["hookSpecificOutput"] == null and doc["followup_message"] == null, message: printed);
}

test "a tool call is not a stop on any host" {
    foreach (host in [CLAUDE_CODE, CODEX, CURSOR, OPENCODE]) {
        final stop = readStop(`{"session_id": "s1", "tool_name": "Bash", "tool_input": {"command": "git stash"}}`, host: host);
        std\assert(stop.tool == "Bash" and stop.reply == "" and !stop.again, message: "{host}: {stop.tool}");
    }
    std\assert(readStop("\{\"last_assistant_message\":\"Done.\"}", host: CODEX).tool == "", message: "a stop names no tool");
}

test "an opencode idle envelope is read like codex's stop" {
    final stop = readStop("\{\"last_assistant_message\":\"Done.\",\"stop_hook_active\":true}", host: OPENCODE);
    std\assert(stop.reply == "Done." and stop.again, message: "{stop.reply} {stop.again}");
}

test "a reply made while continuing is not judged, so the agent cannot loop" {
    foreach (host in [CLAUDE_CODE, CODEX, CURSOR, OPENCODE]) {
        final printed = output(Stop{ reply = "Done.", again = true }, host: host, judged: judging([offer]));
        std\assert(printed == "", message: "{host}: {printed}");
    }
}

test "a rule is named once per session and a reply of repeats sends nothing" {
    final session = "proofread-reply-{std\random(min: 0, max: 1000000)}";
    final first = unannounced([offer, offer], session: session);
    std\assert(first.len() == 2, message: "both findings of a new rule go out: {first.len()}");
    std\assert(unannounced([offer], session: session).len() == 0, message: "a repeat is held back");
    final other = Finding{ rule = "bold-label", line = 1, message = "Open." };
    final mixed = unannounced([offer, other], session: session);
    std\assert(mixed.len() == 1 and mixed[0].rule == "bold-label", message: "only the new rule: {mixed.len()}");
}

test "nothing to advise prints nothing" {
    std\assert(output(Stop{ reply = "Done.", again = false }, host: CODEX, judged: judging([<Finding>])) == "",
        message: "no findings");
    std\assert(output(Stop{ reply = "  ", again = false }, host: CODEX, judged: judging([offer])) == "", message: "no reply");
}

test "advice is capped at MAX_FINDINGS and counts the rest" {
    final many = mut [<Finding>];
    for (var i = 0; i < MAX_FINDINGS + 2; i = i + 1) {
        many.append(offer);
    }
    final text = advice(many, host: CLAUDE_CODE);
    std\assert(text.split("\n").len() == MAX_FINDINGS + 2, message: text);
    std\assert(text.endsWith("- and 2 more"), message: text);
}

test "proofread's findings are read with their line" {
    final found = parseFindings("[\{\"source\":\"stdin:4\",\"rule\":\"bold-label\",\"message\":\"Open.\"}]") ?? [<Finding>];
    std\assert(found.len() == 1 and found[0].rule == "bold-label" and found[0].line == 4, message: "{found.len()}");
    std\assert(parseFindings("not json") == null, message: "unreadable output is not a clean pass");
    std\assert((parseFindings("[]") ?? [offer]).len() == 0, message: "an empty list is a clean pass");
}

test "a binary that is missing or fails says why it judged nothing" {
    final missing = judge("/nonexistent/proofread", decisions: "", reply: "Done.");
    std\assert(missing.failure.indexOf("/nonexistent/proofread") != null, message: missing.failure);
    final named = proofreader("/nonexistent/proofread", root: "");
    std\assert(named.why.indexOf("not an executable") != null and named.fix == RELEASE_FIX, message: named.why);
}

test "the notice at Stop reaches the agent alone, once per session, and never blocks" {
    final session = "proofread-reply-{std\random(min: 0, max: 1000000)}";
    final first: {str: any} = json\parse(noticeReply(CLAUDE_CODE, event: "Stop", session: session, why: "w", fix: "f")) catch {<str: any>};
    final hooked: {str: any} = first["hookSpecificOutput"] ?? {<str: any>};
    std\assert(hooked["hookEventName"] == "Stop", message: "{first}");
    std\assert(hooked["additionalContext"] == "proofread-reply judges no reply: w. f", message: "{first}");
    std\assert(first["systemMessage"] == null, message: "the person is not shown the notice: {first}");
    std\assert(first["decision"] == null, message: "the reply is never blocked");
    std\assert(noticeReply(CLAUDE_CODE, event: "Stop", session: session, why: "w", fix: "f") == "", message: "once per session");
}

test "the notice at UserPromptSubmit names that event and reaches the agent alone" {
    final session = "proofread-reply-{std\random(min: 0, max: 1000000)}";
    final printed: {str: any} = json\parse(noticeReply(CLAUDE_CODE, event: "UserPromptSubmit", session: session, why: "w", fix: "f")) catch {<str: any>};
    final hooked: {str: any} = printed["hookSpecificOutput"] ?? {<str: any>};
    std\assert(hooked["hookEventName"] == "UserPromptSubmit", message: "{printed}");
    std\assert(hooked["additionalContext"] == "proofread-reply judges no reply: w. f", message: "{printed}");
    std\assert(printed["systemMessage"] == null, message: "the person is not shown the notice: {printed}");
}

test "codex prints no notice and does not spend the session's once" {
    final session = "proofread-reply-{std\random(min: 0, max: 1000000)}";
    std\assert(noticeReply(CODEX, event: "Stop", session: session, why: "w", fix: "f") == "", message: "codex prints nothing");
    std\assert(noticeReply(CLAUDE_CODE, event: "Stop", session: session, why: "w", fix: "f") != "", message: "claude-code still gets the notice");
}

test "a checkout's own proofread is checked for staleness by its magus" {
    final root = fs\tempDir("proofread-reply-root-");
    fs\mkdirAll("{root}/libs/proofread");
    fs\writeFile("{root}/{WORKSPACE_MODULE}", content: "");
    fs\writeFile("{root}/magus.yaml", content: "");
    final reader = proofreader("", root: root);
    std\assert(reader.bin == "{root}/{WORKSPACE_BINARY}", message: reader.bin);
    std\assert(reader.why != "", message: "a checkout with no runnable magus or build is never a clean pass");
    fs\removeAll(root);
}

test "only the hosts with a reply shape are known" {
    std\assert(knownHost(CLAUDE_CODE) and knownHost(CODEX) and knownHost(CURSOR) and knownHost(OPENCODE), message: "wired hosts");
    std\assert(!knownHost("windsurf") and !knownHost(""), message: "a host with no shape");
}

test "a cursor stop that is a follow-up or did not complete judges nothing" {
    final looped = readStop("\{\"status\":\"completed\",\"loop_count\":1}", host: CURSOR);
    std\assert(looped.again, message: "a follow-up turn is a continuation");
    final aborted = readStop("\{\"status\":\"aborted\",\"loop_count\":0,\"transcript_path\":\"/nonexistent\"}", host: CURSOR);
    std\assert(aborted.reply == "" and !aborted.again, message: "an aborted turn has no reply");
}

test "cursor's reply is the last assistant message with text, up to the last user message" {
    final transcript = fs\tempFile("proofread-reply");
    final rows = [
        `{"role":"user","message":{"content":[{"type":"text","text":"question"}]}}`,
        `{"role":"assistant","message":{"content":[{"type":"text","text":"Looking."},{"type":"tool_use","name":"Read"}]}}`,
        `{"role":"assistant","message":{"content":[{"type":"tool_use","name":"Read"}]}}`,
        `{"role":"assistant","message":{"content":[{"type":"text","text":"Final answer."}]}}`,
    ];
    fs\writeFile(transcript, content: rows.join("\n") + "\n");
    std\assert(lastAssistantText(transcript) == "Final answer.", message: lastAssistantText(transcript));
    fs\writeFile(transcript, content: rows[0] + "\n");
    std\assert(lastAssistantText(transcript) == "", message: "a turn with no assistant message has no reply");
    std\assert(lastAssistantText("/nonexistent/t.jsonl") == "", message: "a missing transcript has no reply");
    fs\remove(transcript);
}
```

## `magus-buzz-check.buzz`

Wire it after the tools that write a file (Claude Code's `PostToolUse` on
`Write|Edit|MultiEdit`, Codex's on `apply_patch`, Cursor's `postToolUse` on
`Write|StrReplace|Edit`) as `magus buzz -s magus-buzz-check.buzz -- --agent-name <host>`.
It runs `magus buzz --check` on a `.buzz` file the agent just wrote, so a type error
or a conflict marker comes back at edit time rather than at the next run. The harness
spells declare it through `magus/harness.buzzCheckHook`.

It takes the written path from `tool_input.file_path`, else `tool_input.path`, else
the Add File and Update File lines of an `apply_patch` input, and skips any path that
is not a `.buzz` file. A `magusfile.buzz`, and anything under `magusfiles/`, `spells/`
or `hack/`, is checked with `--embedded`, the mode the engine loads it in; any other
`.buzz` file is checked strict. A failure prints `{"decision":"block","reason":...}`,
which the host hands the agent as the reason to fix the file. A pass prints nothing,
and it always exits 0.

It declares no `magus-guard-coverage` line: it judges a file the agent already wrote,
not a call.

```buzz
// magus Buzz check hook: runs `magus buzz --check` on a .buzz file the agent just wrote, so a
// type error or a conflict marker comes back at edit time rather than at the next run.
//
// Run it as `magus buzz -s magus-buzz-check.buzz`; see magus-command.buzz for why `-s` is
// load-bearing. Wire it after the tools that write a file (Claude Code's PostToolUse on
// Write|Edit|MultiEdit, Codex's on apply_patch, Cursor's postToolUse on Write|StrReplace|Edit);
// the harness spells declare it through magus/harness.buzzCheckHook.
//
// Contract: reads the host's event as JSON on stdin and takes the written path from
// tool_input.file_path, else tool_input.path, else the Add File and Update File lines of an
// apply_patch input. A path that is not a .buzz file is skipped, and so
// is a magusfile.buzz: the check cannot bind its magus/spell/* imports.
// An event that names no written file is named on stderr, since the hook
// is wired after a tool that writes none. A file under EMBEDDED is checked
// with --embedded, the mode the host loads it in, and one under docs/ from
// docs/; any other .buzz file is checked strict. A
// failure prints {"decision":"block","reason":...} on stdout, which the host hands the agent
// as the reason to fix the file; a pass prints nothing. It always exits 0.
// A check that could not run blocks too, naming the binary and why.
//
// REQUIRED argument: `-- --agent-name <host>`, named like every glue entry. Without it the
// check still runs, and MGS3024 goes to stderr.
//
// NO magus-guard-coverage line: it judges a file the agent already wrote, not a call.
//
// magus-guard-template: magus.guard-template/v1alpha1

import "io";
import "flags";
import "fs";
import "path";
import "encoding/json";
import "proc";
import "std";
import "lib/hook" as hook;

final AGENT_NAME_FLAG = "--agent-name";

fun warn(message: str) > void {
    io\stderr.write("magus-buzz-check.buzz: {message}\n") catch void;
}

// readAgentName reads the host off this script's argv, "" when the entry names none.
fun readAgentName(args: [str]) > str {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG]) catch null;
    if (parsed == null) { return ""; }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook takes only {AGENT_NAME_FLAG} <host>. Fix the hook command in your host config.");
    }
    return parsed!.values[AGENT_NAME_FLAG] ?? "";
}

// writtenPaths is every path the event says the tool wrote.
fun writtenPaths(event: any?) > [str] {
    final paths = mut [<str>];
    foreach (key in ["tool_input.file_path", "tool_input.path"]) {
        final value = hook\dig(event, dotPath: key);
        if (value -> path) {
            if ((path as? str) -> p) {
                if (p != "") {
                    paths.append(p);
                    return paths;
                }
            }
        }
    }
    foreach (key in ["tool_input.command", "tool_input.input", "tool_input.patch"]) {
        final value = hook\dig(event, dotPath: key);
        if (value == null) { continue; }
        final text = (value as? str) ?? "";
        foreach (line in text.split("\n")) {
            foreach (marker in ["*** Add File: ", "*** Update File: "]) {
                if (line.startsWith(marker)) { paths.append(line.sub(marker.len(), len: line.len() - marker.len()).trim()); }
            }
        }
    }
    return paths;
}

// unjudged is the stderr note for an event that names no written file.
fun unjudged(event: any?) > str {
    final tool = hook\field(event, dotPath: "tool_name");
    final source = if (tool != "") "tool \"{tool}\"" else "the event";
    return "{source} names no written file, so nothing was checked. Wire this hook after the tools that write a file.";
}

// fileWorkspace is the workspace an absolute path lies in, else session.
// A subagent's cwd is the session's checkout while it writes in its own.
fun fileWorkspace(path: str, session: str) > str {
    if (!path.startsWith("/")) { return session; }
    final found = hook\workspaceRootAt(fs\dirname(path));
    return if (found != "") found else session;
}

// EMBEDDED are the dirs the host loads in embedded mode. The static-check
// lint rule holds the same line, and its test keeps the two equal.
final EMBEDDED = ["magusfiles/", "libs/spell/", "hack/", "lint/", "docs/", "std/examples/", "cmd/", "console/", "internal/queue/"];

// DOCS checks from docs/, where its lib/ and engine/ imports resolve.
final DOCS = "docs/";

// embedded reports whether the host loads rel in embedded mode.
fun embedded(rel: str) > bool {
    foreach (prefix in EMBEDDED) {
        if (rel.startsWith(prefix)) { return true; }
    }
    return false;
}

// CheckCall is one --check run: the directory it runs in and its args.
object CheckCall {
    dir: str,
    args: [str],
}

// checkCall checks rel, a path under root, in the mode and from the
// directory the static-check lint rule uses.
fun checkCall(root: str, rel: str) > CheckCall {
    final args = mut ["buzz", "--check"];
    if (embedded(rel)) { args.append("--embedded"); }
    if (rel.startsWith(DOCS)) {
        args.append(rel.sub(DOCS.len()));
        return CheckCall{dir = fs\join(root, name: "docs"), args = args};
    }
    args.append(rel);
    return CheckCall{dir = root, args = args};
}

fun main(args: [str]) > void {
    if (readAgentName(args) == "") {
        warn("[MGS3024] this hook was not given --agent-name. Merge what `magus describe harness` prints into the host's hook configuration.");
    }
    final event = json\parse(io\stdin.readAll() catch "") catch null;
    final written = writtenPaths(event);
    if (written.len() == 0) {
        warn(unjudged(event));
        return;
    }
    final cwd = hook\field(event, dotPath: "cwd");
    final root = hook\workspaceRootAt(if (cwd != "") cwd else ".");
    final bin = hook\resolveBin(cwd: cwd);
    final reply = blockReply(checkAll(bin, written: written, root: root));
    if (reply != "") { io\stdout.write(reply + "\n") catch void; }
}

// checkAll checks every written .buzz file and returns each failure. A check
// that could not run is a failure too, so the agent learns it did not happen.
// A magusfile.buzz is skipped; the header says why.
fun checkAll(bin: str, written: [str], root: str) > [str] {
    final buzz = written.filter(fun (index: int, path: str) > bool => path.endsWith(".buzz") and fs\basename(path) != "magusfile.buzz");
    if (buzz.len() == 0) { return [<str>]; }
    if (bin == "" or !hook\isExecutable(bin)) {
        final named = if (bin == "") "magus" else bin;
        return ["magus-buzz-check could not run `{named}`: no runnable magus was found, "
            + "so {buzz.join(", ")} went unchecked. {hook\magusFix(root)}"];
    }
    final failures = mut [<str>];
    foreach (file in buzz) {
        final fileRoot = fileWorkspace(file, session: root);
        var check = CheckCall{dir = if (fileRoot != "") fileRoot else ".", args = ["buzz", "--check", file]};
        var result: proc\ExecResult? = null;
        var raised = "";
        try {
            final rel = if (path\within(fileRoot, path: file)) path\rel(fileRoot, target: file) else file;
            check = checkCall(check.dir, rel: rel);
            result = proc\exec(bin, args: check.args, dir: check.dir, opts: proc\ExecOptions{quiet = true, allowFailure = true});
        } catch (err: any) {
            raised = "{err}";
        }
        if (result == null) {
            failures.append("magus-buzz-check could not run `{bin} {check.args.join(" ")}`: {raised}");
        } else if (!result!.ok) {
            failures.append("`magus {check.args.join(" ")}` failed:\n" + (result!.stdout + result!.stderr).trim()
                + "\nFix the file before you go on.");
        }
    }
    return failures;
}

// blockReply is the host's block for failures, "" when there are none.
fun blockReply(failures: [str]) > str {
    if (failures.len() == 0) { return ""; }
    return json\stringify({"decision": "block", "reason": failures.join("\n\n")}) catch "";
}

test "a written path comes from the field the host names it in" {
    std\assert(writtenPaths({"tool_input": {"file_path": "/r/libs/spell/x/spell.buzz"}}).join(",") == "/r/libs/spell/x/spell.buzz", message: "Claude Code");
    std\assert(writtenPaths({"tool_input": {"path": "a.buzz"}}).join(",") == "a.buzz", message: "Cursor");
    std\assert(writtenPaths({"tool_input": {"command": "*** Begin Patch\n*** Update File: hack/a.buzz\n@@\n*** Add File: b.go\n"}}).join(",")
        == "hack/a.buzz,b.go", message: "an apply_patch input");
    std\assert(writtenPaths({"tool_input": {}}).len() == 0, message: "nothing written");
}

test "an event that names no written file is answered with a note naming its tool" {
    final shell = {"session_id": "s1", "tool_name": "Bash", "tool_input": {"command": "git stash"}};
    std\assert(writtenPaths(shell).len() == 0, message: "a shell call writes nothing");
    std\assert(unjudged(shell).startsWith("tool \"Bash\" names no written file"), message: unjudged(shell));
    std\assert(unjudged(null).startsWith("the event names no written file"), message: unjudged(null));
}

test "the engine's own Buzz is checked embedded and everything else strict" {
    std\assert(embedded("libs/spell/codex/harness/spell.buzz") and embedded("hack/dev/a.buzz") and embedded("magusfiles/a.buzz"), message: "spells and scripts");
    std\assert(embedded("cmd/magus/a.buzz") and embedded("console/a.buzz") and embedded("internal/queue/a.buzz") and embedded("std/examples/a.buzz"), message: "Buzz the binary loads");
    std\assert(!embedded("libs/gopherbuzz/x.buzz") and !embedded("evals/x.buzz"), message: "a library and an eval are strict");
    std\assert((path\rel("/r", target: "/r/libs/spell/a.buzz") catch "") == "libs/spell/a.buzz", message: "under the root");
}

test "docs/ is checked embedded from docs/, where its imports resolve" {
    final gates = checkCall("/r", rel: "docs/engine/gates.buzz");
    std\assert(gates.dir == "/r/docs" and gates.args.join(" ") == "buzz --check --embedded engine/gates.buzz", message: "{gates.dir}: {gates.args.join(" ")}");
    final spell = checkCall("/r", rel: "libs/spell/a.buzz");
    std\assert(spell.dir == "/r" and spell.args.join(" ") == "buzz --check --embedded libs/spell/a.buzz", message: "{spell.dir}: {spell.args.join(" ")}");
    final lib = checkCall("/r", rel: "libs/x/a.buzz");
    std\assert(lib.args.join(" ") == "buzz --check libs/x/a.buzz", message: lib.args.join(" "));
}

test "a written file is read against its own workspace, not the session's" {
    final spell = "{hook\workspaceRoot()}/libs/spell/golang/spell.buzz";
    final rel = path\rel(fileWorkspace(spell, session: "/elsewhere"), target: spell) catch spell;
    std\assert(embedded(rel), message: rel);
    std\assert(fileWorkspace("libs/spell/a.buzz", session: "/elsewhere") == "/elsewhere", message: "a relative path stays the session's");
    std\assert(fileWorkspace("/nowhere/a.buzz", session: "/elsewhere") == "/elsewhere", message: "no workspace above the path");
}

test "no runnable magus blocks with a reason naming the binary" {
    final failures = checkAll("/nonexistent/magus", written: ["a.buzz", "b.go"], root: "");
    std\assert(failures.len() == 1, message: failures.join("|"));
    std\assert(failures[0].indexOf("could not run `/nonexistent/magus`") != null, message: failures[0]);
    std\assert(failures[0].indexOf("a.buzz went unchecked") != null, message: failures[0]);
    std\assert(blockReply(failures).indexOf("\"decision\":\"block\"") != null, message: blockReply(failures));
}

test "a magusfile is skipped, so it neither runs the check nor needs magus" {
    std\assert(checkAll("/nonexistent/magus", written: ["magusfile.buzz", "libs/x/magusfile.buzz"], root: "").len() == 0, message: "magusfiles are skipped");
    final failures = checkAll("/nonexistent/magus", written: ["libs/x/magusfile.buzz", "a.buzz"], root: "");
    std\assert(failures.len() == 1 and failures[0].indexOf("a.buzz went unchecked") != null, message: failures.join("|"));
}

test "nothing written in Buzz needs no magus and blocks nothing" {
    std\assert(checkAll("", written: ["b.go"], root: "").len() == 0, message: "no .buzz file");
    std\assert(blockReply([<str>]) == "", message: "no failures");
}
```

## `magus-reclaim-disk.buzz`

Wire it to the event your host raises once a turn (Claude Code's and Codex's
`UserPromptSubmit`, Cursor's `beforeSubmitPrompt`; the OpenCode plugin runs it when a
session goes idle) as `magus buzz -s magus-reclaim-disk.buzz -- --agent-name <host>`. The
harness spells declare it through `magus/harness.reclaimDiskHook`.

It catches a disk filling up before it wedges the machine, and needs no daemon. On most
turns it costs one stat: the free-space store at `$XDG_STATE_HOME/magus/disk/space.jsonl`
was written less than a minute ago. Past that it says what the store holds that nobody was
told, and starts one `disk\tick` detached. `magus job fork` and `magus run` start
the same tick.

The tick decides. Below `disk.min_free_mb` it trims each cache a spell gives a budget,
keeping files modified within a day; below `disk.critical_free_mb`, within 6 hours. Below
`disk.min_free_mb`, or losing space faster than `disk.growth_mb_per_hour`, it removes the
two removable worktrees untouched longest and the agent branches nothing needs. It never
removes a worktree holding uncommitted files, a commit no remote has, a live job, a working
process or a lock. `magus doctor` shows the trend and the last results.

It prints what a tick really did, after the tick did it, and otherwise nothing. `--say
stderr` sends the lines to stderr, for a host that reads stdout as a verdict. It always
exits 0, and declares no `magus-guard-coverage` line: it judges no call.

```buzz
// magus reclaim-disk hook: notices a disk filling up early and takes space back in small
// chunks, without the daemon.
//
// Run it as `magus buzz -s magus-reclaim-disk.buzz`; see magus-command.buzz for why `-s`
// is load-bearing. The hook consumes a pending notice and starts a detached disk tick
// only when due. The tick opens the workspace and decides what to reclaim.
//
// Contract: prints the lines the store holds, written from what a tick really
// did; otherwise nothing. It always exits 0. `--say stderr` sends them to
// stderr, for a host that reads stdout as a verdict. Override:
//
//   __MAGUS_BIN   path to the binary, when it is not on PATH
//
// REQUIRED argument: `-- --agent-name <host>`, which the configuration
// `magus describe harness` prints puts on the command. Without it nothing is sampled and
// MGS3024 goes to stderr.
//
// NO magus-guard-coverage line: it carries no verdict on any input.
//
// magus-guard-template: magus.guard-template/v1alpha1

import "io";
import "std";
import "flags";
import "proc";
import "encoding/json";
import "magus/io" as disk;
import "lib/hook" as hook;

final AGENT_NAME_FLAG = "--agent-name";
final SAY_FLAG = "--say";

fun warn(message: str) > void {
    io\stderr.write("magus-reclaim-disk.buzz: {message}\n") catch void;
}

object Args {
    agentName: str,
    say: str,
}

fun readArgs(args: [str]) > Args {
    final parsed = flags\parse(args, switches: [<str>], valued: [AGENT_NAME_FLAG, SAY_FLAG]) catch null;
    if (parsed == null) { return Args{ agentName = "", say = "stdout" }; }
    foreach (word in parsed!.unknown + parsed!.positionals) {
        warn("unsupported argument \"{word}\"; this hook accepts only {AGENT_NAME_FLAG} and {SAY_FLAG}. "
            + "Fix the hook command in your host config.");
    }
    final say = parsed!.values[SAY_FLAG] ?? "stdout";
    if (say != "stdout" and say != "stderr") {
        warn("{SAY_FLAG} takes stdout or stderr, not \"{say}\"; saying it on stdout.");
        return Args{ agentName = parsed!.values[AGENT_NAME_FLAG] ?? "", say = "stdout" };
    }
    return Args{ agentName = parsed!.values[AGENT_NAME_FLAG] ?? "", say = say };
}

fun tickSnippet() > str {
    return "import \"magus/io\" as disk; fun main() > void !> any \{ final tick = disk\\tick(); if (tick.error -> e) \{ throw e.message; } }";
}

fun main(args: [str]) > void {
    final a = readArgs(args);
    if (a.agentName == "") {
        warn("[MGS3024] this hook was not given --agent-name, so nothing was sampled. "
            + "Merge what `magus describe harness` prints into the host's hook configuration; "
            + "the commands it prints name the host.");
        return;
    }
    final event = io\stdin.readAll() catch "";
    var cwd = hook\field(json\parse(event) catch null, dotPath: "cwd");
    if (cwd == "") { cwd = "."; }

    // An absent magus samples nothing: guessed thresholds are numbers
    // nobody set.
    final bin = hook\resolveBin(cwd: cwd);
    if (bin == "" or !hook\isExecutable(bin)) {
        final host = if (a.say == "stderr") "" else a.agentName;
        final doc = json\parse(event) catch null;
        io\stdout.write(hook\unrecordedNotice(bin, session: hook\field(doc, dotPath: "session_id"),
            host: host, file: "magus-reclaim-disk.buzz", root: hook\workspaceRootAt(cwd))) catch void;
        return;
    }

    final marked = disk\pending();
    if (marked.error -> failed) {
        warn("disk sample failed: {failed.message}");
        return;
    }
    if (!marked.value!.due) { return; }
    final text = marked.value!.line;
    if (text != "") {
        if (a.say == "stderr") {
            io\stderr.write(text + "\n") catch void;
        } else {
            std\print(text);
        }
    }
    try {
        _ = proc\exec(bin, args: ["buzz", "-C", cwd, "-e", tickSnippet()], opts: proc\ExecOptions{ detach = true });
    } catch (e) {
        warn("disk sample failed: {e}");
        return;
    }
}
```

## Trying a verdict by hand

```sh
printf '%s' 'git stash' | magus session hook -o name
printf '%s' 'MAGUS.md' | magus session hook --path -o name
magus session hook -o template
```

The last one lists the fields available to `-o template`. A deny exits 2 with
the verdict on stdout; a defer and an advise exit 0. See [The guard](guard.md)
for the rules behind the verdicts.

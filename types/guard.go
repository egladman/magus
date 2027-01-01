package types

import (
	"fmt"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// AgentRole is where the calling agent stands, computed from the job store and the
// caller's spawn record rather than declared by the caller.
type AgentRole string

const (
	// AgentRoleRoot is a session no lease binds: the orchestrator, or a person.
	AgentRoleRoot AgentRole = "root"
	// AgentRoleWorker is a session a lease binds in this checkout.
	AgentRoleWorker AgentRole = "worker"
	// AgentRoleIntegrator is the worker that integrates this checkout: a subagent spawned
	// `<parent>/integrate <job>` for a lease whose job was taken here.
	// It builds, regenerates and gates, where any other worker
	// runs only its check.
	AgentRoleIntegrator AgentRole = "integrator"
)

// Values lists the roles a caller may name, excluding the zero value.
func (r AgentRole) Values() []string {
	return []string{string(AgentRoleRoot), string(AgentRoleWorker), string(AgentRoleIntegrator)}
}

// Valid reports whether r is a declared role or unset.
func (r AgentRole) Valid() bool {
	switch r {
	case "", AgentRoleRoot, AgentRoleWorker, AgentRoleIntegrator:
		return true
	}
	return false
}

// String renders r for an error message: the value, or "unset" when empty.
func (r AgentRole) String() string {
	if r == "" {
		return "unset"
	}
	return string(r)
}

// MarshalText writes the name as given.
func (r AgentRole) MarshalText() ([]byte, error) { return []byte(r), nil }

// UnmarshalText sets r from a name, refusing one outside Values.
func (r *AgentRole) UnmarshalText(text []byte) error {
	v := AgentRole(text)
	if !v.Valid() {
		return fmt.Errorf("unknown agent role %q (want one of %v)", text, v.Values())
	}
	*r = v
	return nil
}

// CommandRequest is what a magus\guard.command rule is handed: one shell command an agent
// is about to run, with the facts magus parsed from it and recorded about its caller.
//
// Every field is a fact the host reported or magus computed. A host that does not report
// a field leaves it empty; nothing here is inferred from a host's name.
type CommandRequest struct {
	// Host is the agent host the hook wiring named itself as.
	Host string
	// Session is the host's session id for the caller, empty when it reported none.
	Session string
	// Command is the shell line as the host sent it.
	Command string
	// Description is the label the caller wrote for the command, empty when its host
	// has no such field or the caller left it blank.
	Description string
	// Commands are the programs the line runs, resolved through wrappers (env, timeout,
	// sh -c, ...) the way the built-in rules see them. Empty when the line does not parse,
	// which is also a line the shell would refuse to run.
	Commands []CommandInvocation
	// Agent is the subagent id the host reported for the caller, empty for the session's
	// main agent and for a host that reports none. It is set whether or not magus saw the
	// subagent spawned, so a rule can tell a subagent from the main agent of one Session
	// even when Parent and Lease are empty.
	Agent string
	// Parent is the description the calling subagent was itself spawned with, empty for a
	// root session or one whose spawn magus never saw finish.
	Parent string
	// Role is worker when a lease binds the calling session in this checkout, and
	// integrator when that worker integrates it.
	Role AgentRole
	// Lease is the job a worker acts under, nil for root.
	// A bound id the job store does not carry comes back with only its ID set.
	Lease *Job
	// Thread is which thread of its session the caller is. Role says whether a lease binds
	// it, which an unleased subagent and a person share; Thread says main or sub. It is
	// never empty: a caller magus cannot place is AgentThreadUnknown.
	Thread AgentThread
	// ThreadFrom is what Thread rests on: the host's report, or magus's inference.
	ThreadFrom ThreadSource
	// Orchestration is how surely the caller's session hands its work to workers, empty
	// when magus recorded no evidence that it does.
	Orchestration Orchestration
	// Window is the caller's context window as its host last reported it, nil when the
	// host reports none.
	Window *ContextWindow
	// Checkout is the state of the checkout a push leaves from or, on a line that pushes
	// nothing, the one its first commit records into (jj describe counts). It is read only
	// for such a line, since reading it costs processes. Nil otherwise, and when the
	// checkout's version control cannot report it: a rule reads nil as unknown.
	Checkout *CheckoutState
	// Push is what the line publishes with a push or `gh pr create`, read before the line
	// runs. Nil only when no call on the line publishes: a deletion publishes nothing. Every
	// other case that magus cannot settle carries Unknown, so a rule never reads nil as a
	// line that is safe to let through.
	Push *CommandPush
	// Dir is the directory the line runs in, as the host reported it; empty when it
	// reported none.
	Dir string
	// Workspace is the root of the workspace holding Dir, empty when none does.
	Workspace string
	// Unplaced marks a first push, pull request call or relink
	// whose directory only running the line reveals, as after
	// `cd "$X"`. Dir then names where the line starts.
	Unplaced bool
	// OwnedCheckouts are the cleaned roots of the checkouts `magus job fork
	// --checkout` made for jobs the caller may work in. An unreadable job
	// store leaves it empty, owning none.
	OwnedCheckouts []string
	// Spawns are the calls the line's agent Buzz programs make to proc\exec, proc\shell,
	// magus\cmd, vcs\cmd and os\execute. A program counts when the line carries it inline
	// or runs it from outside the workspace.
	Spawns []CommandSpawn
	// Writes are the destinations those programs' fs writers name: the fs members that
	// create, change, move or remove a path.
	Writes []CommandWrite
}

// CommandSpawn is one call an agent's Buzz program makes to start a command.
type CommandSpawn struct {
	// Call is the Buzz member, such as `proc\exec`.
	Call string
	// Line is the command as it would be typed, empty when Computed. vcs\cmd picks its
	// backend at run time and is spelled as git.
	Line string
	// Computed marks an argv built at run time, which magus cannot spell.
	Computed bool
	// Writes are the absolute paths the line's redirects, patches and writing commands
	// name, in or out of a workspace.
	Writes []string
	// Unplaced are the destination words only running the line places, such as
	// `$TMPDIR/out.txt`.
	Unplaced []string
	// Unclassified marks a program magus knows neither to only read nor to grade its own
	// writes, or a patch whose destinations do not parse.
	Unclassified bool
}

// CommandWrite is one destination an fs writer in an agent's Buzz program names.
type CommandWrite struct {
	// Call is the Buzz member, such as `fs\writeFile`.
	Call string
	// Path is the absolute destination, empty when Computed.
	Path string
	// Computed marks a destination built at run time, which magus cannot place.
	Computed bool
}

// CommandPush is what a shell line publishes, as magus reads it before the line runs.
type CommandPush struct {
	// Tool is the program that publishes: git, hg, sl, jj or gh.
	Tool string
	// Dir is the checkout the push runs in, absolute: the hook's directory, moved by a cd
	// earlier on the line and by git -C, hg -R, sl -R or jj -R. Empty when Unknown says
	// the line's directory is known only by running it.
	Dir string
	// Source is the one revision the line names as what it publishes, as typed: a git
	// refspec's source, the -r of hg, sl and jj, the -c or -b of jj, the --head of gh.
	// Empty when it names none and publishes the checkout's current revision.
	Source string
	// Revision is the full id of the commit Source names, or of the checkout's current
	// revision when Source is empty. Empty when Unknown says why.
	Revision string
	// OpensPullRequest is true for `gh pr create`.
	OpensPullRequest bool
	// Unknown says why Revision is empty: where the line runs, what it publishes or which
	// commit that is cannot be read before the line runs. Empty when Revision is set.
	Unknown string
}

// GuardBinary is the magus binary answering a guard hook, as magus\guard.binary() reports
// it to a rule.
type GuardBinary struct {
	// Path is the running executable, absolute with symlinks resolved; empty when the
	// operating system cannot say.
	Path string
	// Stamp is the text the build passed through the linker (`-X
	// github.com/egladman/magus/internal/interp/bindings.buildStamp=<text>`), empty for a
	// build that passed none. magus never reads it: its format is whatever the build that
	// wrote it and the rule that reads it agree on.
	Stamp string
}

// WriteRequest is what a magus\guard.write rule is handed: one file an agent is about to
// write through its host's edit tools, with the text the host said it writes.
type WriteRequest struct {
	// Host, Session, Agent, Parent, Role, Lease, Thread, ThreadFrom, Orchestration and
	// Window are the caller's, as on CommandRequest.
	Host          string
	Session       string
	Agent         string
	Parent        string
	Role          AgentRole
	Lease         *Job
	Thread        AgentThread
	ThreadFrom    ThreadSource
	Orchestration Orchestration
	Window        *ContextWindow
	// Path is the file as the host named it.
	Path string
	// Workspace is the root of the workspace holding Path, empty when none does.
	Workspace string
	// Content is the whole new content of a write that replaces the file, empty for an
	// edit.
	Content string
	// OldText and NewText are an edit's replaced text and its replacement, empty for a
	// write that replaces the file. A host edit shape magus does not read leaves all
	// three empty, which a rule reads as "unknown", never as "empty file".
	OldText string
	NewText string
	// MovedFrom is the absolute path a splice move takes this file's bytes from.
	// It is set when this write is the destination of a move whose bytes equal the
	// source's, and empty otherwise. Only magus's own edit grading sets it, never a
	// host envelope.
	MovedFrom string
}

// SessionRequest is what a magus\guard.session rule is handed: one shell command or one
// file write of this workspace's session, wherever it lands. Exactly one field is set.
type SessionRequest struct {
	// Command is the shell command, nil for a write. Its Workspace is the session's, or
	// another checkout of its repository the line moves to.
	Command *CommandRequest
	// Write is the file write, nil for a command. Its Path may lie in another repository,
	// and its Workspace is then the session's.
	Write *WriteRequest
}

// StopRequest is what a magus\guard.stop rule is handed: an agent ending its turn, as its
// host reported the stop event.
type StopRequest struct {
	// Host, Session, Agent, Parent, Role, Lease, Thread, ThreadFrom, Orchestration and
	// Window are the caller's, as on CommandRequest.
	Host          string
	Session       string
	Agent         string
	Parent        string
	Role          AgentRole
	Lease         *Job
	Thread        AgentThread
	ThreadFrom    ThreadSource
	Orchestration Orchestration
	Window        *ContextWindow
	// Event is the host's name for the hook event, such as Stop or SubagentStop.
	Event string
	// StopHookActive is the host's report that this stop follows one a hook already
	// refused, so a rule that refuses once per stop lets the second through.
	StopHookActive bool
	// Background are the jobs, sorted, whose running try the stopping agent spawned in the
	// host's background mode. The host tracks each child and wakes the agent when it ends,
	// so a stop over one waits for it rather than abandons it. Empty for none.
	Background []string
	// Transcript is the path of the stopping agent's transcript as the host reported it,
	// empty when it reported none.
	Transcript string
	// Checkout is the state of the checkout the stop happens in, nil when its version
	// control cannot report it: a rule reads nil as unknown.
	Checkout *CheckoutState
	// Dir is the directory the host reported for the stopping agent, empty when it reported
	// none.
	Dir string
	// Workspace is the root of the workspace holding Dir, empty when none does.
	Workspace string
	// ShellBlocks are the runnable shell blocks the stopping reply hands the person, in
	// order, each with the built-in verdict for it. A block a line forbidding it introduces
	// is left out. Empty when the reply hands none.
	ShellBlocks []ShellBlock
	// ShellBlocksPending is true when this session's previous stop also handed the person a
	// shell block and the person has sent no message since. Always false for a subagent,
	// whose replies never reach the person.
	ShellBlocksPending bool
}

// ShellBlock is one fenced shell block a stopping reply hands the person.
type ShellBlock struct {
	// Text is the block's commands, as the person would paste them.
	Text string
	// Decision is the built-in verdict for Text judged as the person's own call.
	Decision verdict.Decision
	// Rule is the built-in rule that decided, empty when none did.
	Rule string
}

// CommandInvocation is one program a shell line runs.
type CommandInvocation struct {
	// Program is the program's base name as the line spells it.
	Program string
	// Path is the program's file when the line names it by a path (`./magus`,
	// `/opt/bin/magus`): absolute against the request's Dir and cleaned, symlinks left
	// as spelled. Empty for a program found on PATH, and whenever the file is not known
	// before the line runs: a word holding a variable or substitution, a relative path
	// after a `cd` on the same line, or no Dir to resolve it against.
	Path string
	// Args are its arguments, each rendered to the literal text the shell would pass; a
	// word whose value is known only at run time (a variable, a substitution) renders empty.
	Args []string
	// Repeats is true when the program runs inside a while or until loop on the line, which
	// runs it again until a condition changes. A for loop walks a fixed list and does not
	// count.
	Repeats bool
	// VCS is the program read as a command of a version-control tool magus drives (git,
	// hg, sl, jj), nil for any other program.
	VCS *VCSInvocation
}

// VCSInvocation is a version-control command split where its tool splits it, so a rule
// reads the subcommand and its arguments without knowing any tool's global options.
type VCSInvocation struct {
	// Tool is the version-control tool: git, hg, sl or jj.
	Tool string
	// Subcommand is the first word the tool reads as its command, "" when the line names
	// none. git's `--help` and `--version` read as the help and version commands, as git
	// rewrites them.
	Subcommand string
	// Args are the words after Subcommand with the tool's global options and their values
	// taken out. git reads those only before its subcommand; hg, sl and jj read them
	// anywhere on the line.
	Args []string
}

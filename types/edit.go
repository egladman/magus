package types

import "github.com/egladman/magus/libs/reagent/enum"

// KnowledgeRenameDefinition is the human-readable description of the rename view.
const KnowledgeRenameDefinition = "refs --rename replaces a symbol's name at every site its verified occurrences " +
	"name, after grading every file under the acting lease: every file is written or none is. " +
	"Its inverse is the same verb with the two names swapped."

// KnowledgeRenameOutput is the result of `magus refs <symbol> --rename <new>`. A refused
// rename carries Refused and wrote nothing; a dry run carries the sites it would
// change and Applied false.
type KnowledgeRenameOutput struct {
	Definition string     `json:"definition"     yaml:"definition"`
	APIVersion APIVersion `json:"api_version" yaml:"api_version"`
	Symbol     string     `json:"symbol"         yaml:"symbol"`
	Label      string     `json:"label"          yaml:"label"`
	// From is the spelling every site held; To replaces it.
	From      string       `json:"from"                yaml:"from"`
	To        string       `json:"to"                  yaml:"to"`
	Applied   bool         `json:"applied"             yaml:"applied"`
	FileCount int          `json:"file_count"          yaml:"file_count"`
	SiteCount int          `json:"site_count"          yaml:"site_count"`
	Files     []EditedFile `json:"files,omitempty"     yaml:"files,omitempty"`
	Sites     []EditSpan   `json:"sites,omitempty"     yaml:"sites,omitempty"`
	Refused   []Refusal    `json:"refused,omitempty"   yaml:"refused,omitempty"`
}

// EditedFile is one file an edit rewrites, with its digest before and after.
// DigestBefore is empty for a created file, DigestAfter for a removed one.
// Mode is a created file's mode as its change set it, and empty for any
// other file.
type EditedFile struct {
	Path         string   `json:"path"           yaml:"path"`
	DigestBefore string   `json:"digest_before"  yaml:"digest_before"`
	DigestAfter  string   `json:"digest_after"   yaml:"digest_after"`
	Mode         FileMode `json:"mode,omitempty" yaml:"mode,omitempty"`
}

// EditSpan is one replaced range in the file as it was read.
type EditSpan struct {
	Path  string       `json:"path"  yaml:"path"`
	Start EditPosition `json:"start" yaml:"start"`
	// End is exclusive.
	End EditPosition `json:"end" yaml:"end"`
}

// EditPosition is a 1-based line and a 1-based byte column.
type EditPosition struct {
	Line   int `json:"line"   yaml:"line"`
	Column int `json:"column" yaml:"column"`
}

// Refusal is one reason a change was not applied. Line is 0 for a reason that belongs
// to the whole file; Rule names the guard rule behind a lease refusal. Code is the
// diagnostic code a caller catches the refusal by, such as EditDirNotEmpty, and
// empty for a refusal with no code of its own.
type Refusal struct {
	Path   string `json:"path,omitempty"   yaml:"path,omitempty"`
	Line   int    `json:"line,omitempty"   yaml:"line,omitempty"`
	Column int    `json:"column,omitempty" yaml:"column,omitempty"`
	Rule   string `json:"rule,omitempty"   yaml:"rule,omitempty"`
	Code   string `json:"code,omitempty"   yaml:"code,omitempty"`
	Reason string `json:"reason"           yaml:"reason"`
}

// ChangeKind names what one change does. The zero value is no kind,
// and a plan refuses it.
type ChangeKind string

const (
	ChangeCreate    ChangeKind = "create"
	ChangeReplace   ChangeKind = "replace"
	ChangeRemove    ChangeKind = "remove"
	ChangeMove      ChangeKind = "move"
	ChangePatch     ChangeKind = "patch"
	ChangeFix       ChangeKind = "fix"
	ChangeJSONPatch ChangeKind = "json-patch"
)

// ReplaceCount is how many matches a replacement must find. The zero
// value in options is once.
type ReplaceCount string

const (
	// ReplaceOnce refuses a file holding more than one match.
	ReplaceOnce ReplaceCount = "once"
	// ReplaceEvery replaces every match and needs at least one.
	ReplaceEvery ReplaceCount = "every"
)

// MatchSyntax is how a replacement reads its old text. The zero value
// in options is literal.
type MatchSyntax string

const (
	MatchLiteral MatchSyntax = "literal"
	// MatchRegex reads old as an RE2 pattern and new as its expansion,
	// with $1 and ${name}.
	MatchRegex MatchSyntax = "regex"
)

// FileMode is the permission class of a created file. The zero value
// in options is regular.
type FileMode string

const (
	FileRegular    FileMode = "regular"
	FileExecutable FileMode = "executable"
)

// PatchOpKind is an RFC 6902 operation name on a document. The Buzz mirror keeps
// the name it had before the codec's own kind existed; the host converts.
type PatchOpKind string

const (
	PatchOpNone    PatchOpKind = ""
	PatchOpAdd     PatchOpKind = "add"
	PatchOpRemove  PatchOpKind = "remove"
	PatchOpReplace PatchOpKind = "replace"
	PatchOpMove    PatchOpKind = "move"
	PatchOpCopy    PatchOpKind = "copy"
	PatchOpTest    PatchOpKind = "test"
)

var patchOpKinds = enum.Set[PatchOpKind]{PatchOpAdd, PatchOpRemove, PatchOpReplace, PatchOpMove, PatchOpCopy, PatchOpTest}

func (v PatchOpKind) Values() []string { return patchOpKinds.Strings() }
func (v PatchOpKind) Valid() bool      { return patchOpKinds.Valid(v) }
func (v PatchOpKind) String() string   { return enum.String(v) }

// ValueOp is one RFC 6902 operation on a JSON or YAML document. At
// and FromAt are JSON Pointers as their tokens, unescaped; a last
// token "-" appends to a list.
type ValueOp struct {
	Op     PatchOpKind `json:"op"                yaml:"op"`
	At     []string    `json:"at"                yaml:"at"`
	FromAt []string    `json:"from_at,omitempty" yaml:"from_at,omitempty"`
	Value  any         `json:"value,omitempty"   yaml:"value,omitempty"`
}

// SpliceChange is one change a plan makes; Kind says which fields it
// reads. Paths are workspace-relative. Buzz names it splice\Change:
// this package's Change is magus\change's.
type SpliceChange struct {
	Kind ChangeKind `json:"kind"            yaml:"kind"`
	Path string     `json:"path,omitempty"  yaml:"path,omitempty"`
	// Paths are the files a replacement across files reads, in place
	// of Path.
	Paths []string `json:"paths,omitempty" yaml:"paths,omitempty"`
	// To is where a move puts Path.
	To string `json:"to,omitempty" yaml:"to,omitempty"`
	// Old is the text or pattern a replacement finds.
	Old string `json:"old,omitempty" yaml:"old,omitempty"`
	// New is a replacement's text, or a created file's whole content.
	New    string       `json:"new,omitempty"    yaml:"new,omitempty"`
	Count  ReplaceCount `json:"count,omitempty"  yaml:"count,omitempty"`
	Syntax MatchSyntax  `json:"syntax,omitempty" yaml:"syntax,omitempty"`
	// Template renders New for Path when it holds any string; a plan
	// carries the rendered change.
	Template Template `json:"template,omitzero" yaml:"template,omitempty"`
	// Diff is a patch change's unified diff.
	Diff string `json:"diff,omitempty" yaml:"diff,omitempty"`
	// FixJSON is a single magus.splice/v1alpha1 Fix in ProtoJSON.
	FixJSON string `json:"fix_json,omitempty" yaml:"fix_json,omitempty"`
	// Ops are a JSON patch's operations, applied in order.
	Ops  []ValueOp `json:"ops,omitempty"  yaml:"ops,omitempty"`
	Mode FileMode  `json:"mode,omitempty" yaml:"mode,omitempty"`
	// Recursive asks a removal to take a directory and everything under it.
	Recursive bool `json:"recursive,omitempty" yaml:"recursive,omitempty"`
	// AllowMissing lets the removal of an absent path stand as already held.
	AllowMissing bool `json:"allow_missing,omitempty" yaml:"allow_missing,omitempty"`
}

// CreateOptions are the options of splice\create and splice\createFrom.
type CreateOptions struct {
	Mode FileMode `json:"mode,omitempty" yaml:"mode,omitempty"`
}

// RemoveOptions are the options of splice\remove.
type RemoveOptions struct {
	// Recursive removes a directory and everything under it. It is not
	// built, so a plan refuses it. Without it a directory goes only when
	// the same plan removes or moves away every entry under it.
	Recursive bool `json:"recursive,omitempty" yaml:"recursive,omitempty"`
	// AllowMissing accepts a path already absent, which the plan reports
	// in already. Without it an absent path is refused with EditPathMissing.
	AllowMissing bool `json:"allow_missing,omitempty" yaml:"allow_missing,omitempty"`
}

// ReplaceOptions are the options of splice\replace and splice\replaceAcross.
type ReplaceOptions struct {
	Count  ReplaceCount `json:"count,omitempty"  yaml:"count,omitempty"`
	Syntax MatchSyntax  `json:"syntax,omitempty" yaml:"syntax,omitempty"`
}

// DiffOptions are the options of splice\diff.
type DiffOptions struct {
	// Context is the unchanged lines around each hunk; null is 3.
	Context *int `json:"context,omitempty" yaml:"context,omitempty"`
	// Paths limits the patch to these files; empty is every file.
	Paths []string `json:"paths,omitempty" yaml:"paths,omitempty"`
}

// EditDocument is the changes a block document carries. A
// document with refusals carries no changes, so none of it is
// planned by accident.
type EditDocument struct {
	Changes []SpliceChange `json:"changes"           yaml:"changes"`
	Refused []Refusal      `json:"refused,omitempty" yaml:"refused,omitempty"`
}

// Move is one file a plan renames, workspace-relative.
type Move struct {
	From string `json:"from" yaml:"from"`
	To   string `json:"to"   yaml:"to"`
}

// Plan is a set of changes resolved against the tree, before
// anything is written. A plan whose every change is already
// applied has NothingToDo set and is applicable.
type Plan struct {
	Digest    string         `json:"digest"               yaml:"digest"`
	Changes   []SpliceChange `json:"changes"              yaml:"changes"`
	Files     []EditedFile   `json:"files"                yaml:"files"`
	Spans     []EditSpan     `json:"spans"                yaml:"spans"`
	MakesDirs []string       `json:"makes_dirs,omitempty" yaml:"makes_dirs,omitempty"`
	Moves     []Move         `json:"moves,omitempty"      yaml:"moves,omitempty"`
	Removes   []string       `json:"removes,omitempty"    yaml:"removes,omitempty"`
	// RemovesDirs are the directories the plan removes, deepest first.
	// The same plan empties each one.
	RemovesDirs []string `json:"removes_dirs,omitempty" yaml:"removes_dirs,omitempty"`
	// Kept are the files a recursive removal leaves, each with why.
	Kept        []Refusal      `json:"kept,omitempty"       yaml:"kept,omitempty"`
	Already     []SpliceChange `json:"already,omitempty"    yaml:"already,omitempty"`
	Refused     []Refusal      `json:"refused,omitempty"    yaml:"refused,omitempty"`
	NothingToDo bool           `json:"nothing_to_do"        yaml:"nothing_to_do"`
}

// Applied is what applying a plan wrote. Already counts the changes
// the tree held before the apply.
type Applied struct {
	Written     []EditedFile `json:"written"       yaml:"written"`
	Already     int          `json:"already"       yaml:"already"`
	NothingToDo bool         `json:"nothing_to_do" yaml:"nothing_to_do"`
}

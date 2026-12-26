package command

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/reagent/object"
)

// CommandSpec is the spec of a Command record, a program's command tree:
// the Command it embeds is the root, which names the program.
type CommandSpec struct { //nolint:stutter // the Kubernetes JobSpec shape: a Kind's spec is <Kind>Spec
	Command `yaml:",inline"`
}

// Kind names the record object.NewObject stamps around a CommandSpec.
func (CommandSpec) Kind() object.Kind { return "Command" }

// Version names the format group clikit owns for a command tree.
func (CommandSpec) Version() object.Version { return "clikit.command/v1alpha1" }

// Command is one node of a command tree. The root names the program; its Flags are
// the global flags, and its Files fill the root man page.
type Command struct {
	Name  string // command word
	Short string // one-line summary for SYNOPSIS, help and cross-references
	Long  string // DESCRIPTION body; plain text, paragraphs split on blank lines
	Usage string // SYNOPSIS line, e.g. "magus run <target> [flags] [project...]"

	// UnstructuredOutput means stdout belongs to a script, protocol, or terminal
	// rather than the -o renderer. Each child declares its own value.
	UnstructuredOutput bool

	// Effect is what running the command does outside its process. Each
	// child declares its own value; a Flag may override it.
	Effect Effect

	// Description is the docs page's meta description; empty falls back to Short.
	Description string
	// Tags are the docs page's search keywords; empty falls back to "cli, <program>
	// <name>, <name>".
	Tags []string

	// Group is the heading top-level help files this command under.
	Group string

	// Flags are declared as data rather than as a closure that registers them, so a
	// generator can read the names ahead of time and emit them as constants.
	Flags []Flag

	Examples []Example
	Children []Command
	Operands []Operand // the words the command dispatches, such as `run`'s targets

	// Closed means Children are the only words the command takes. Resolve
	// refuses any other word rather than reading it as an operand, and Invoke
	// refuses it even when the command has a Run. Check holds a Usage `<a|b>`
	// alternation to exactly the children help lists.
	Closed bool

	// Hidden leaves the command out of help, a Usage alternation, man pages and
	// completions: a worker another command starts. It still resolves and runs.
	Hidden bool

	// ExitStatus documents codes a reader would otherwise guess wrong. Empty renders
	// no section: a command that follows the 0/1/2 contract needs none.
	ExitStatus []ExitCode

	Files []File // FILES section of the root page

	// Run is what Execute calls once the command line names this command. A
	// command with Children and no Run only dispatches to them. It is behavior,
	// not part of the record.
	Run Func `yaml:"-" json:"-"`
}

// ExitCode is one documented exit status. One code may carry two meanings; say both
// in Meaning rather than listing the code twice.
type ExitCode struct {
	Code    int
	Meaning string // plain text
}

// Kind is the value type a flag binds, and so which flag.FlagSet method registers it.
type Kind string

const (
	Bool     Kind = "bool"
	String   Kind = "string"
	Int      Kind = "int"
	Duration Kind = "duration"
	Float    Kind = "float"

	// OptionalBool is a three-state setting: unset, true or false.
	// No flag binds it, since a flag cannot say unset.
	OptionalBool Kind = "optional-bool"

	// StringList is a repeatable flag: each occurrence appends its value whole,
	// commas included, so a caller that splits a value decides how. It starts
	// empty and declares no Default.
	StringList Kind = "string-list"

	// Text is a setting whose type reads its own value as an
	// encoding.TextUnmarshaler. No command Flag declares it.
	Text Kind = "text"

	// StringMap is a string-to-string map only a config file sets. No
	// command Flag declares it.
	StringMap Kind = "string-map"

	// Custom is a flag declared here and bound by hand: a repeatable flag.Value, or
	// a mode selector read from argv before any FlagSet exists. The generator emits
	// only its name constant, since a second binding would panic as redefined.
	Custom Kind = "custom"
)

// Effect classifies what a command does outside its own process, so a
// reader can judge an argv without running it. The zero value is undeclared.
type Effect string

const (
	// EffectRead reads state and changes none.
	EffectRead Effect = "read"
	// EffectLocalWrite writes state only this checkout or user reads, such
	// as a job store entry, a config file or an installed skill.
	EffectLocalWrite Effect = "local-write"
	// EffectSharedWrite writes state others read, such as a remote branch,
	// a pull request, a queue or a running server.
	EffectSharedWrite Effect = "shared-write"
	// EffectRun executes workspace code, such as a target or a script,
	// whose own effects the tree cannot see.
	EffectRun Effect = "run"
	// EffectStream follows a source and prints until interrupted.
	EffectStream Effect = "stream"
	// EffectWait blocks until something outside the command finishes.
	EffectWait Effect = "wait"
)

// Effects lists every declared Effect, in the order above.
var Effects = []Effect{EffectRead, EffectLocalWrite, EffectSharedWrite, EffectRun, EffectStream, EffectWait}

// Flag is one command-specific flag.
type Flag struct {
	Name string // without leading dashes, e.g. "no-cache"
	Kind Kind
	Doc  string // one-line help; a `quoted` word names the value in the man page

	// Default is the value the flag takes when unset, of the Go type its Kind binds:
	// bool, string, int or time.Duration. nil is the kind's zero value, except for a
	// Bool, which must declare true or false.
	Default any

	// DefaultAtBind means the real default is a runtime value, such as a config
	// setting, and Default is only what the docs show. The generated binder takes a
	// <Command>Defaults argument, so the caller cannot forget to supply it.
	DefaultAtBind bool

	// Modes lists the sub-modes that accept this flag; empty means the command's
	// base invocation. The generator emits one binder per mode, so a flag only one
	// mode honors is a parse error in the others rather than ignored.
	Modes []string

	// AliasOf names the flag this one is a second spelling of (-t for --test). Both
	// keep their help line, and the generated binder binds them to one variable.
	AliasOf string

	// Group is the heading -h prints this flag under, such as a mode's usage
	// line. Empty prints it first, under no heading.
	Group string

	// Unit is what a bare number means on a Duration flag (ms, s, m, h). Required
	// there so help can name it; empty on every other Kind.
	Unit string

	// Effect replaces the command's Effect when the flag holds a value
	// other than its Default. Empty keeps the command's Effect. An alias
	// takes the Effect of the flag it spells.
	Effect Effect

	// Target is where BindFlags stores the parsed value: a *bool, *string, *int,
	// *time.Duration or *[]string, matching Kind. BindFlags first sets it to
	// Default. nil binds a variable nobody reads, as rendering does. An alias
	// stores into the Target of the flag it spells. It is behavior, not part of
	// the record.
	Target any `yaml:"-" json:"-"`
}

// Operand is a word a command dispatches on, such as a target name.
type Operand struct {
	Name  string
	Short string
}

// Example is one entry of a man page's EXAMPLES section.
type Example struct {
	Comment string // e.g. "Build all Go projects"
	Command string // e.g. "magus run build"
}

// File documents one file or directory the program reads or writes.
type File struct {
	Name string
	Doc  string
}

// Visible is c with every Hidden descendant left out: the tree help, man pages
// and completions show.
func (c Command) Visible() Command {
	var kept []Command
	for _, child := range c.Children {
		if !child.Hidden {
			kept = append(kept, child.Visible())
		}
	}
	c.Children = kept
	return c
}

// Walk calls visit for every descendant of root, depth first, with its path below
// root ("config cache prune").
func Walk(root Command, visit func(path string, c Command)) {
	for _, c := range root.Children {
		walk(c.Name, c, visit)
	}
}

func walk(path string, c Command, visit func(string, Command)) {
	visit(path, c)
	for _, child := range c.Children {
		walk(fmt.Sprintf("%s %s", path, child.Name), child, visit)
	}
}

// BindFlags registers c's flags on fs, each storing into its Target. The
// generated binders parse magus itself; Execute parses through BindFlags. It
// fails on an unknown Kind, on a Default or Target whose type does not match its
// Kind, and on what Check refuses.
//
// Each bool also gets its --no-<name> form, as the generated binders do.
func (c Command) BindFlags(fs *flag.FlagSet) error {
	if err := checkFlags(c.Name, c.Flags); err != nil {
		return err
	}
	for _, f := range c.Flags {
		spelled := f
		if f.AliasOf != "" {
			if i := slices.IndexFunc(c.Flags, func(p Flag) bool { return p.Name == f.AliasOf }); i >= 0 {
				spelled = c.Flags[i]
			}
		}
		if err := bindFlag(fs, f, spelled); err != nil {
			return err
		}
	}
	return nil
}

// bindFlag registers f, storing into the Target of spelled: f itself, or the
// flag f is an alias of.
func bindFlag(fs *flag.FlagSet, f, spelled Flag) error {
	switch f.Kind {
	case Bool:
		p, err := target[bool](f, spelled)
		if err != nil {
			return err
		}
		fs.BoolVar(p, f.Name, *p, f.Doc)
		if f.AliasOf == "" {
			NegatedBoolVar(fs, p, f.Name)
		}
		return nil
	case String, Custom:
		p, err := target[string](f, spelled)
		if err != nil {
			return err
		}
		fs.StringVar(p, f.Name, *p, f.Doc)
		return nil
	case Int:
		p, err := target[int](f, spelled)
		if err != nil {
			return err
		}
		fs.IntVar(p, f.Name, *p, f.Doc)
		return nil
	case Duration:
		p, err := target[time.Duration](f, spelled)
		if err != nil {
			return err
		}
		unit, usage := f.Unit, f.Doc
		if f.AliasOf == "" {
			usage = DurationUsage(f)
		} else if unit == "" {
			unit = spelled.Unit
		}
		DurationVar(fs, p, f.Name, *p, unit, usage)
		return nil
	case StringList:
		p, err := target[[]string](f, spelled)
		if err != nil {
			return err
		}
		StringListVar(fs, p, f.Name, f.Doc)
		return nil
	case Float, OptionalBool, StringMap, Text:
	}
	return fmt.Errorf("flag --%s has unknown kind %s", f.Name, string(f.Kind))
}

// target is the variable f stores into. With no Target it is a fresh one
// holding f's Default. A Target takes the Default of the flag it belongs to,
// and an alias leaves it as that flag set it.
func target[T any](f, spelled Flag) (*T, error) {
	def, err := TypedDefault[T](f)
	if err != nil {
		return nil, err
	}
	if spelled.Target == nil {
		p := new(T)
		*p = def
		return p, nil
	}
	p, ok := spelled.Target.(*T)
	if !ok {
		return nil, fmt.Errorf("flag --%s is %s but its Target is a %T, want a %T", f.Name, f.Kind, spelled.Target, p)
	}
	if f.AliasOf == "" {
		*p = def
	}
	return p, nil
}

// Check reports every declaration in root's tree the generators refuse. A bool
// may not be named no-<name>: the generator adds negations. A bool needs a
// Default, and its --no-<name> form must be free. An Effect must be one of
// Effects. A Closed command needs Children, and its Usage alternation must list
// exactly them.
func Check(root Command) error {
	errs := errors.Join(checkFlags(root.Name, root.Flags), checkEffects(root.Name, root), checkClosed(root.Name, root))
	Walk(root, func(path string, c Command) {
		errs = errors.Join(errs, checkFlags(path, c.Flags), checkEffects(path, c), checkClosed(path, c))
	})
	return errs
}

func checkEffects(command string, c Command) error {
	var errs error
	if c.Effect != "" && !slices.Contains(Effects, c.Effect) {
		errs = errors.Join(errs, fmt.Errorf("command:%s declares Effect %q, which is none of %v", command, c.Effect, Effects))
	}
	for _, f := range c.Flags {
		if f.Effect != "" && !slices.Contains(Effects, f.Effect) {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s declares Effect %q, which is none of %v", command, f.Name, f.Effect, Effects))
		}
	}
	return errs
}

func checkFlags(command string, flags []Flag) error {
	declared := make(map[string]bool, len(flags))
	for _, f := range flags {
		declared[f.Name] = true
	}
	var errs error
	for _, f := range flags {
		if f.Kind == Duration && f.AliasOf == "" && f.Unit == "" {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s is a Duration with no Unit: declare the unit bare numbers take (ms, s, m, h), so help can name it", command, f.Name))
		}
		if f.Kind != Duration && f.Unit != "" {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s sets Unit %q on a %s flag: Unit is only for Duration", command, f.Name, f.Unit, f.Kind))
		}
		if f.Kind == Duration && f.Unit != "" && unitPhrase[f.Unit] == "" {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s Unit %q is not one of ns, us, µs, ms, s, m, h", command, f.Name, f.Unit))
		}
		if f.Kind == StringList && f.Default != nil {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s is a StringList with a Default: a repeatable flag starts empty", command, f.Name))
		}
		if f.Kind != Bool {
			continue
		}
		if strings.HasPrefix(f.Name, NegationPrefix) {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s is a bool named with %q: declare the positive name and let the generator emit the negation", command, f.Name, NegationPrefix))
		}
		if f.Default == nil && f.AliasOf == "" && negatable(f.Name) {
			errs = errors.Join(errs, fmt.Errorf("command:%s --%s is a bool with no Default: declare true or false", command, f.Name))
		}
		if f.AliasOf == "" && negatable(f.Name) && declared[NegationPrefix+f.Name] {
			errs = errors.Join(errs, fmt.Errorf("command:%s declares --%s, which is the negation of bool --%s", command, NegationPrefix+f.Name, f.Name))
		}
	}
	return errs
}

// NegationPrefix turns a bool's positive name into its off spelling.
const NegationPrefix = "no-"

// negatable reports whether a bool named name has a --no- form. A one-character
// name is a short flag (-v, -q); --no-v reads as nothing.
func negatable(name string) bool { return len(name) > 1 }

// NegatedBoolVar registers --no-<name> on fs so that it clears *p. It takes no
// value: --no-<name>=false is refused, because "not not" is a second way to say
// --<name> and the two readings disagree about which the caller meant.
// A one-character name registers nothing.
func NegatedBoolVar(fs *flag.FlagSet, p *bool, name string) {
	if !negatable(name) {
		return
	}
	fs.Var(&negation{dst: p, name: name}, NegationPrefix+name, "Turn off --"+name)
}

type negation struct {
	dst  *bool
	name string
}

func (n *negation) IsBoolFlag() bool { return true }

// String is the value --no-<name> would leave in the flag, which flag reads on a
// zero negation to decide whether to print a default.
func (n *negation) String() string {
	if n == nil || n.dst == nil {
		return ""
	}
	return strconv.FormatBool(!*n.dst)
}

func (n *negation) Set(s string) error {
	if s != "true" {
		return fmt.Errorf("--%s%s takes no value: write --%s to turn it on", NegationPrefix, n.name, n.name)
	}
	*n.dst = false
	return nil
}

// StringListVar registers name on fs as a [StringList] flag that appends each
// occurrence's value to *p. An empty or blank value is refused.
func StringListVar(fs *flag.FlagSet, p *[]string, name, usage string) {
	fs.Var(stringListValue{p: p}, name, usage)
}

type stringListValue struct{ p *[]string }

func (v stringListValue) String() string {
	if v.p == nil {
		return ""
	}
	return strings.Join(*v.p, ",")
}

func (v stringListValue) Set(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("empty entry")
	}
	*v.p = append(*v.p, s)
	return nil
}

// Help is one flag as help, man and markdown print it.
type Help struct {
	Name    string // as typed, such as "--[no-]cache" or "-c"
	Value   string // the value's placeholder; empty for a bool
	Usage   string
	Default string // "on" or "off" for a negatable bool; the declared value otherwise; empty when zero
}

// FlagHelp describes the flags on fs in name order, skipping those skip names and
// folding each --no-<name> into its positive flag as "--[no-]<name>".
func FlagHelp(fs *flag.FlagSet, skip func(name string) bool) []Help {
	var out []Help
	fs.VisitAll(func(f *flag.Flag) {
		if _, isNegation := f.Value.(*negation); isNegation || (skip != nil && skip(f.Name)) {
			return
		}
		h := Help{Name: dashes(f.Name) + f.Name}
		if isBool(f) {
			h.Usage = strings.ReplaceAll(f.Usage, "`", "")
			if g := fs.Lookup(NegationPrefix + f.Name); g != nil {
				if _, ok := g.Value.(*negation); ok {
					h.Name = "--[no-]" + f.Name
					h.Default = "off"
					if f.DefValue == "true" {
						h.Default = "on"
					}
				}
			}
		} else {
			h.Value, h.Usage = flag.UnquoteUsage(f)
			switch f.DefValue {
			case "", "0", "0s", "false":
			default:
				h.Default = f.DefValue
			}
		}
		out = append(out, h)
	})
	return out
}

func dashes(name string) string {
	if len(name) == 1 {
		return "-"
	}
	return "--"
}

func isBool(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// TypedDefault returns f.Default as T, or T's zero value when it is nil. A Default of
// another type is an error; see BindFlags.
func TypedDefault[T any](f Flag) (T, error) {
	var zero T
	if f.Default == nil {
		return zero, nil
	}
	v, ok := f.Default.(T)
	if !ok {
		return zero, fmt.Errorf("flag --%s is %s but its default %v is a %T", f.Name, f.Kind, f.Default, f.Default)
	}
	return v, nil
}

// Parse parses args into fs. -h still prints the full help; any other failure
// returns one error naming the nearest flag and the command's -h instead of
// dumping the whole usage, which an agent reads as context.
//
// The -h it names is magus's: fs is named for a magus subcommand, such as
// "config set". Execute names any program's.
func Parse(fs *flag.FlagSet, args []string) error {
	cmd := strings.TrimSpace(strings.TrimPrefix("magus "+fs.Name(), "magus magus"))
	if cmd == "" {
		cmd = "magus"
	}
	return parse(fs, args, cmd)
}

// parse is Parse naming path's -h.
func parse(fs *flag.FlagSet, args []string, path string) error {
	usage, out := fs.Usage, fs.Output()
	fs.Usage = func() {}
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	fs.Usage = usage
	fs.SetOutput(out)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		if usage != nil {
			usage()
		} else {
			fmt.Fprintf(out, "Usage of %s:\n", fs.Name())
			fs.PrintDefaults()
		}
		return err
	}
	suggestion := ""
	if name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -"); ok {
		if near := nearestFlag(fs, name); near != "" {
			suggestion = "did you mean -" + near + "? "
		}
	}
	return fmt.Errorf("%w: %s`%s -h` lists the flags", err, suggestion, path)
}

// nearestFlag is the registered flag closest to name by edit distance, or ""
// when none is near enough to be a typo.
func nearestFlag(fs *flag.FlagSet, name string) string {
	best, bestDist := "", 3
	fs.VisitAll(func(f *flag.Flag) {
		if d := editDistance(name, f.Name); d < bestDist {
			best, bestDist = f.Name, d
		}
	})
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

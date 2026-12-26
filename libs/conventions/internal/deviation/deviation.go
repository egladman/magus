package deviation

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/libs/conventions/internal/source"
	"golang.org/x/tools/go/analysis"
)

// analyzersFile is the analyzers file at the root of each module: YAML a person
// edits, one top-level key per analyzer.
const analyzersFile = "analyzers.yaml"

// Exit is one departure a person keeps. A rule reading exits takes no
// //nolint, so they are its only way out.
type Exit struct {
	// Path is the slash-separated path of the declaring file inside the module.
	Path string `yaml:"path"`

	Symbol string `yaml:"symbol"`
	Reason string `yaml:"reason"`
}

// Row is one baseline row: a departure the tree already held, which waits for
// an owner's fix. It carries no reason, and the baseline only shrinks: a row
// that absorbs nothing is a finding.
type Row struct {
	// Path is the slash-separated path of the declaring file inside the module.
	Path string `yaml:"path"`

	Symbol string `yaml:"symbol"`
}

type section struct {
	Baseline []Row  `yaml:"baseline"`
	Exits    []Exit `yaml:"exits"`
}

// Ledger holds one analyzer's exits and baseline rows for one project.
type Ledger struct {
	exits    map[string]Exit
	baseline map[string]Row
}

// load reads rule's key from dir's analyzers file; none holds no rows. An
// unknown field, an unnamed row, a reasonless exit or a duplicate is an error.
// With check, so is a row naming a file not under dir.
func load(rule, dir string, check bool) (*Ledger, error) {
	path := filepath.Join(dir, analyzersFile)
	display := path
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, path); err == nil {
			display = filepath.ToSlash(rel)
		}
	}
	var s section
	if err := source.PolicyKey(path, rule, &s); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", rule, display, err)
	}
	onDisk := func(kind, p, symbol string) error {
		if !check {
			return nil
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			return fmt.Errorf("%s: %s: the %s for %s names %s, which is not a file under %s: delete or fix the row", rule, display, kind, symbol, p, dir)
		}
		return nil
	}
	l := &Ledger{exits: map[string]Exit{}, baseline: map[string]Row{}}
	for _, x := range s.Exits {
		if x.Path == "" || x.Symbol == "" {
			return nil, fmt.Errorf("%s: %s: an exit needs a path and a symbol", rule, display)
		}
		if strings.TrimSpace(x.Reason) == "" {
			return nil, fmt.Errorf("%s: %s: the exit for %s in %s gives no reason: a person writes why it stays", rule, display, x.Symbol, x.Path)
		}
		k := x.Path + "#" + x.Symbol
		if _, dup := l.exits[k]; dup {
			return nil, fmt.Errorf("%s: %s: %s in %s is listed twice", rule, display, x.Symbol, x.Path)
		}
		if err := onDisk("exit", x.Path, x.Symbol); err != nil {
			return nil, err
		}
		l.exits[k] = x
	}
	for _, r := range s.Baseline {
		if r.Path == "" || r.Symbol == "" {
			return nil, fmt.Errorf("%s: %s: a baseline row needs a path and a symbol", rule, display)
		}
		k := r.Path + "#" + r.Symbol
		if _, dup := l.baseline[k]; dup {
			return nil, fmt.Errorf("%s: %s: %s in %s is listed twice", rule, display, r.Symbol, r.Path)
		}
		if _, dup := l.exits[k]; dup {
			return nil, fmt.Errorf("%s: %s: %s in %s is both an exit and a baseline row: keep one", rule, display, r.Symbol, r.Path)
		}
		if err := onDisk("baseline row", r.Path, r.Symbol); err != nil {
			return nil, err
		}
		l.baseline[k] = r
	}
	return l, nil
}

// Accepts reports whether an exit or a baseline row names symbol declared in
// path.
func (l *Ledger) Accepts(path, symbol string) bool {
	k := path + "#" + symbol
	_, exit := l.exits[k]
	_, row := l.baseline[k]
	return exit || row
}

// In returns the exits naming a function declared in path, by symbol.
func (l *Ledger) In(path string) []Exit {
	var out []Exit
	for _, x := range l.exits {
		if x.Path == path {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b Exit) int { return strings.Compare(a.Symbol, b.Symbol) })
	return out
}

// Baseline returns the baseline rows naming a function declared in path, by
// symbol.
func (l *Ledger) Baseline(path string) []Row {
	var out []Row
	for _, r := range l.baseline {
		if r.Path == path {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Row) int { return strings.Compare(a.Symbol, b.Symbol) })
	return out
}

// Ledgers reads each project's file once. It is safe for concurrent use, since
// golangci-lint runs packages in parallel.
type Ledgers struct {
	rule   string
	module string

	mu    sync.Mutex
	byDir map[string]loaded
}

type loaded struct {
	ledger *Ledger
	err    error
}

// NewLedgers reads rule's exits and baseline rows for files of module. An
// empty module reads the one analyzers file in the working directory, with
// paths taken from the package import path.
func NewLedgers(rule, module string) *Ledgers {
	return &Ledgers{rule: rule, module: module, byDir: map[string]loaded{}}
}

// Place returns the ledger of the project holding f, the nearest directory at
// or above f with a go.mod, and f's slash path inside it. It reports false for
// a file outside the module or outside any project, which no row can name.
func (ls *Ledgers) Place(pass *analysis.Pass, f *ast.File) (*Ledger, string, bool, error) {
	if ls.module == "" {
		rel, ok := source.Rel(pass, "", f)
		l, err := ls.at(".")
		return l, rel, ok, err
	}
	if _, ok := source.Rel(pass, ls.module, f); !ok {
		return nil, "", false, nil
	}
	name := source.Name(pass, f)
	dir, ok := Owner(name)
	if !ok {
		return nil, "", false, nil
	}
	rel, err := filepath.Rel(dir, name)
	if err != nil {
		return nil, "", false, nil
	}
	l, err := ls.at(dir)
	return l, filepath.ToSlash(rel), true, err
}

func (ls *Ledgers) at(dir string) (*Ledger, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if l, ok := ls.byDir[dir]; ok {
		return l.ledger, l.err
	}
	ledger, err := load(ls.rule, dir, ls.module != "")
	ls.byDir[dir] = loaded{ledger: ledger, err: err}
	return ledger, err
}

// Tally records which rows one pass's findings meet, so a row that meets none
// is reported as stale. One pass owns it; it is not safe for concurrent use.
type Tally struct {
	ledgers *Ledgers
	pass    *analysis.Pass
	met     map[string]bool
}

// Tally starts the record of pass's findings against ls.
func (ls *Ledgers) Tally(pass *analysis.Pass) *Tally {
	return &Tally{ledgers: ls, pass: pass, met: map[string]bool{}}
}

// Keeps reports whether an exit or a baseline row of f's project names symbol.
// A row it finds counts as met.
func (t *Tally) Keeps(f *ast.File, symbol string) (bool, error) {
	ledger, rel, ok, err := t.ledgers.Place(t.pass, f)
	if err != nil || !ok || !ledger.Accepts(rel, symbol) {
		return false, err
	}
	t.met[rel+"#"+symbol] = true
	return true, nil
}

// ReportStale reports each row no [Tally.Keeps] met, at the package clause of
// the file it names. A row for a file this build excludes is left to the
// platform that compiles it.
func (t *Tally) ReportStale(hint string) error {
	for _, f := range t.pass.Files {
		ledger, rel, ok, err := t.ledgers.Place(t.pass, f)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		for _, x := range ledger.In(rel) {
			if !t.met[rel+"#"+x.Symbol] {
				t.pass.Reportf(f.Package, "%s", source.Hint(fmt.Sprintf(
					"the exit for %s in %s names nothing this rule reports: delete it", x.Symbol, rel), hint))
			}
		}
		for _, r := range ledger.Baseline(rel) {
			if !t.met[rel+"#"+r.Symbol] {
				t.pass.Reportf(f.Package, "%s", source.Hint(fmt.Sprintf(
					"the baseline row for %s in %s names nothing this rule reports: delete it, since the baseline only shrinks", r.Symbol, rel), hint))
			}
		}
	}
	return nil
}

// Owner returns the directory at or above file that holds a go.mod: the root
// that policy paths are relative to.
func Owner(file string) (string, bool) {
	for d := filepath.Dir(file); ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

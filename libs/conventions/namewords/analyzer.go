package namewords

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/egladman/magus/libs/conventions/internal/deviation"
	"github.com/egladman/magus/libs/conventions/internal/source"
	"golang.org/x/tools/go/analysis"
	"gopkg.in/yaml.v3"
)

const (
	suffixMessage = "%s ends in the word %q: %s"
	shortMessage  = "%s uses the short form %q: spell the word out"
	staleMessage  = "the baseline lists %s, which no longer ends in a refused word: " +
		"delete it from namewords.baseline in %s so the list only shrinks"
)

//go:embed refused-words.yaml
var refusedWords []byte

// refusal is one row of refused-words.yaml.
type refusal struct {
	Word   string `yaml:"word"`
	Reason string `yaml:"reason"`
}

// Options configures the analyzer returned by [New]. Words match a name's
// camel-case or underscore-separated words regardless of case. The refused
// trailing words are no option: refused-words.yaml, embedded here and read by
// the Buzz rule too, lists them.
type Options struct {
	// Module is the module whose own interfaces are judged like any method and
	// whose projects hold the baselines. A method is exempt only when an
	// interface outside Module requires its name. A plugin run fills it from the
	// tree's go.mod. Empty, only the standard library is outside, and the
	// working directory holds the policy file.
	Module string `json:"module"`

	// ShortForms are the abbreviations a name must not use as any of its words.
	ShortForms []string `json:"short-forms"`

	// Banned are the words some packages may not use in any declared name.
	Banned []Banned `json:"banned"`
}

// New returns the analyzer configured by opts, erroring when refused-words.yaml
// is malformed or a banned rule is incomplete. A project's baseline is read the
// first time one of its files is judged, and a malformed one fails that run.
func New(opts Options) (*analysis.Analyzer, error) {
	refused, err := parseRefused(refusedWords)
	if err != nil {
		return nil, fmt.Errorf("reading refused-words.yaml: %w", err)
	}
	if err := validateBanned(opts.Banned); err != nil {
		return nil, fmt.Errorf("checking the banned rules: %w", err)
	}
	bl := newBaselines(opts.Module)
	return &analysis.Analyzer{
		Name: "namewords",
		Doc:  "report function and method names ending in a refused word or using a short form, and names carrying a word their package bans",
		Run: func(pass *analysis.Pass) (any, error) {
			return nil, run(pass, opts, refused, bl)
		},
	}, nil
}

func parseRefused(data []byte) ([]refusal, error) {
	var table struct {
		Refused []refusal `yaml:"refused"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&table); err != nil {
		return nil, err
	}
	if len(table.Refused) == 0 {
		return nil, errors.New("refused lists no word")
	}
	seen := map[string]bool{}
	for i, r := range table.Refused {
		switch {
		case r.Word == "" || strings.ContainsFunc(r.Word, func(c rune) bool { return !unicode.IsLetter(c) }):
			return nil, fmt.Errorf("refused[%d]: word %q is not one word of letters", i, r.Word)
		case strings.TrimSpace(r.Reason) == "":
			return nil, fmt.Errorf("refused[%d]: %s gives no reason", i, r.Word)
		case seen[strings.ToLower(r.Word)]:
			return nil, fmt.Errorf("refused[%d]: %s is listed twice", i, r.Word)
		}
		seen[strings.ToLower(r.Word)] = true
	}
	return table.Refused, nil
}

func run(pass *analysis.Pass, opts Options, refused []refusal, bl *baselines) error {
	files, err := source.Files(pass)
	if err != nil {
		return err
	}
	var outside map[string][]*types.Interface
	banned := applicable(opts.Banned, pass.Pkg.Path())
	for _, f := range files {
		if ast.IsGenerated(f) {
			continue
		}
		test := source.IsTest(pass, f)
		if len(banned) > 0 {
			checkBanned(pass, f, banned, test)
		}
		place, err := bl.place(pass, f)
		if err != nil {
			return err
		}
		offending := map[string]bool{}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || test && fn.Recv == nil && isEntryPoint(fn.Name.Name) {
				continue
			}
			suffix, short := judge(fn.Name.Name, refused, opts.ShortForms)
			if suffix != nil && fn.Recv != nil {
				if outside == nil {
					outside = outsideMethods(pass.Pkg, opts.Module)
				}
				if satisfiesAny(pass, fn, outside[fn.Name.Name]) {
					suffix = nil
				}
			}
			if suffix != nil {
				symbol := funcKey(fn)
				offending[symbol] = true
				if !place.excuses(symbol) {
					pass.Reportf(fn.Name.Pos(), suffixMessage, fn.Name.Name, lastWord(fn.Name.Name), suffix.Reason)
				}
			}
			if short != "" {
				pass.Reportf(fn.Name.Pos(), shortMessage, fn.Name.Name, short)
			}
		}
		for _, symbol := range place.listed() {
			if !offending[symbol] {
				pass.Reportf(f.Name.Pos(), staleMessage, symbol, place.policy)
			}
		}
	}
	return nil
}

// judge returns the refused word name ends in, or nil, and the first short
// form it uses, spelled as the name spells it, or "".
func judge(name string, refused []refusal, shortForms []string) (*refusal, string) {
	words := splitWords(name)
	var suffix *refusal
	if len(words) > 1 {
		last := words[len(words)-1]
		for i := range refused {
			if strings.EqualFold(last, refused[i].Word) {
				suffix = &refused[i]
				break
			}
		}
	}
	for _, w := range words {
		for _, s := range shortForms {
			if strings.EqualFold(w, s) {
				return suffix, w
			}
		}
	}
	return suffix, ""
}

func lastWord(name string) string {
	words := splitWords(name)
	return words[len(words)-1]
}

// funcKey names a declaration "Recv.Name" or "Name", as a baseline lists it.
func funcKey(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	t := d.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name + "." + d.Name.Name
		default:
			return d.Name.Name
		}
	}
}

// splitWords splits name at underscores, camel-case boundaries and runs of
// digits. An acronym stays one word up to the capital that opens the next:
// URLFor is URL, For.
func splitWords(name string) []string {
	var words []string
	for _, part := range strings.Split(name, "_") {
		runes := []rune(part)
		start := 0
		for i := 1; i < len(runes); i++ {
			prev, cur := runes[i-1], runes[i]
			lowerToUpper := !unicode.IsUpper(prev) && unicode.IsUpper(cur)
			acronymEnd := unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(runes) && unicode.IsLower(runes[i+1])
			digits := unicode.IsDigit(prev) != unicode.IsDigit(cur)
			if lowerToUpper || acronymEnd || digits {
				words = append(words, string(runes[start:i]))
				start = i
			}
		}
		if start < len(runes) {
			words = append(words, string(runes[start:]))
		}
	}
	return words
}

// isEntryPoint reports whether name is one the go tool runs from a test file:
// the prefix alone, or followed by anything but a lowercase letter.
func isEntryPoint(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLower(r) {
			return true
		}
	}
	return false
}

// outsideMethods maps a method name to the exported interfaces declaring it.
// It reads each package pkg reaches through its imports that lies outside
// module: code whose names this tree cannot change.
func outsideMethods(pkg *types.Package, module string) map[string][]*types.Interface {
	methods := map[string][]*types.Interface{}
	seen := map[*types.Package]bool{}
	var visit func(p *types.Package)
	visit = func(p *types.Package) {
		if seen[p] {
			return
		}
		seen[p] = true
		for _, imp := range p.Imports() {
			visit(imp)
		}
		if p == pkg || !isOutside(p.Path(), module) {
			return
		}
		scope := p.Scope()
		for _, name := range scope.Names() {
			obj, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || !obj.Exported() {
				continue
			}
			iface, ok := obj.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			for i := range iface.NumMethods() {
				m := iface.Method(i).Name()
				methods[m] = append(methods[m], iface)
			}
		}
	}
	visit(pkg)
	return methods
}

func isOutside(path, module string) bool {
	if module == "" {
		return isStdlib(path)
	}
	return path != module && !strings.HasPrefix(path, module+"/")
}

const bannedMessage = "%s carries the word %q: %s"

// Banned keeps a word out of every declared name in some packages, so a word
// reserved for one layer cannot leak into the types above it.
type Banned struct {
	// Packages are import paths. One ending in /... covers every package below
	// it too, and an external test package counts as the package it tests.
	Packages []string `json:"packages"`

	// Words are matched like [Options] words.
	Words []string `json:"words"`

	// Why is shown with each report: what to name the thing instead.
	Why string `json:"why"`
}

func (b Banned) validate() error {
	var errs []error
	if len(b.Packages) == 0 {
		errs = append(errs, errors.New("packages is empty"))
	}
	if len(b.Words) == 0 {
		errs = append(errs, errors.New("words is empty"))
	}
	if b.Why == "" {
		errs = append(errs, errors.New("why is empty: say what to name instead"))
	}
	return errors.Join(errs...)
}

func validateBanned(rules []Banned) error {
	var errs []error
	for i, r := range rules {
		if err := r.validate(); err != nil {
			errs = append(errs, fmt.Errorf("banned[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func (b Banned) covers(path string) bool {
	path = strings.TrimSuffix(path, "_test")
	for _, p := range b.Packages {
		if base, below := strings.CutSuffix(p, "/..."); below {
			if path == base || strings.HasPrefix(path, base+"/") {
				return true
			}
		} else if path == p {
			return true
		}
	}
	return false
}

func applicable(rules []Banned, path string) []Banned {
	var out []Banned
	for _, r := range rules {
		if r.covers(path) {
			out = append(out, r)
		}
	}
	return out
}

// bannedWord is the first word of name that b bans, spelled as name spells it.
func (b Banned) bannedWord(name string) string {
	for _, w := range splitWords(name) {
		for _, banned := range b.Words {
			if strings.EqualFold(w, banned) {
				return w
			}
		}
	}
	return ""
}

// checkBanned judges each top-level name of file, each struct field and each
// interface method. A parameter, a local and an embedded field are not judged:
// an embedded field takes its type's name.
func checkBanned(pass *analysis.Pass, file *ast.File, rules []Banned, test bool) {
	report := func(id *ast.Ident) {
		for _, rule := range rules {
			if w := rule.bannedWord(id.Name); w != "" {
				pass.Reportf(id.Pos(), bannedMessage, id.Name, w, rule.Why)
				return
			}
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !test || d.Recv != nil || !isEntryPoint(d.Name.Name) {
				report(d.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					report(s.Name)
					reportMembers(s.Type, report)
				case *ast.ValueSpec:
					for _, name := range s.Names {
						report(name)
					}
				}
			}
		}
	}
}

func reportMembers(expr ast.Expr, report func(*ast.Ident)) {
	ast.Inspect(expr, func(n ast.Node) bool {
		if field, ok := n.(*ast.Field); ok {
			for _, name := range field.Names {
				report(name)
			}
		}
		return true
	})
}

// isStdlib reports whether path names a standard library package: its first
// element has no dot, as every module path's host does.
func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// satisfiesAny reports whether fn's receiver type, or a pointer to it,
// implements one of ifaces.
func satisfiesAny(pass *analysis.Pass, fn *ast.FuncDecl, ifaces []*types.Interface) bool {
	if len(ifaces) == 0 {
		return false
	}
	obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func)
	if !ok {
		// A file this platform's build excludes has no types, so the method
		// name alone decides; the platform that compiles it checks the rest.
		return true
	}
	recv := obj.Type().(*types.Signature).Recv().Type()
	candidates := []types.Type{recv}
	if _, ptr := recv.(*types.Pointer); !ptr {
		candidates = append(candidates, types.NewPointer(recv))
	}
	for _, iface := range ifaces {
		for _, t := range candidates {
			if types.Implements(t, iface) {
				return true
			}
		}
	}
	return false
}

// policyFile sits at each project root, the nearest directory holding a go.mod.
const policyFile = "analyzers.yaml"

// policy is the namewords key of a project's analyzers.yaml. A .go path is
// this analyzer's; a .buzz path belongs to the Buzz rule reading the same
// table.
//
//	namewords:
//	  baseline:
//	    <file>: [<Recv.Name or Name>, ...]
type policy struct {
	Baseline map[string][]string `yaml:"baseline"`
}

// baselines reads each project's policy once. It is safe for concurrent use,
// since golangci-lint runs packages in parallel.
type baselines struct {
	module string

	mu    sync.Mutex
	byDir map[string]loadedBaseline
}

type loadedBaseline struct {
	policy string
	files  map[string][]string
	err    error
}

// filePlace is one file's share of its project's baseline.
type filePlace struct {
	policy  string
	symbols []string
}

func (p filePlace) excuses(symbol string) bool { return slices.Contains(p.symbols, symbol) }

func (p filePlace) listed() []string { return p.symbols }

func newBaselines(module string) *baselines {
	return &baselines{module: module, byDir: map[string]loadedBaseline{}}
}

// place returns f's share of the baseline of the project holding it. A file
// outside the module, or outside any project, has none.
func (b *baselines) place(pass *analysis.Pass, f *ast.File) (filePlace, error) {
	if b.module == "" {
		rel, _ := source.Rel(pass, "", f)
		l := b.at(".")
		return filePlace{policy: l.policy, symbols: l.files[rel]}, l.err
	}
	if _, ok := source.Rel(pass, b.module, f); !ok {
		return filePlace{}, nil
	}
	name := source.Name(pass, f)
	dir, ok := deviation.Owner(name)
	if !ok {
		return filePlace{}, nil
	}
	rel, err := filepath.Rel(dir, name)
	if err != nil {
		return filePlace{}, nil
	}
	l := b.at(dir)
	return filePlace{policy: l.policy, symbols: l.files[filepath.ToSlash(rel)]}, l.err
}

func (b *baselines) at(dir string) loadedBaseline {
	b.mu.Lock()
	defer b.mu.Unlock()
	if l, ok := b.byDir[dir]; ok {
		return l
	}
	l := loadBaseline(dir, b.module != "")
	b.byDir[dir] = l
	return l
}

// loadBaseline reads dir's policy. A missing file or key excuses nothing. With
// check, an entry naming no file under dir is an error, as is an empty or
// repeated symbol.
func loadBaseline(dir string, check bool) loadedBaseline {
	path := filepath.Join(dir, policyFile)
	l := loadedBaseline{policy: path, files: map[string][]string{}}
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, path); err == nil {
			l.policy = filepath.ToSlash(rel)
		}
	}
	var p policy
	if err := source.PolicyKey(path, "namewords", &p); err != nil {
		l.err = fmt.Errorf("namewords: %s: %w", l.policy, err)
		return l
	}
	var errs []error
	for file, symbols := range p.Baseline {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		if len(symbols) == 0 {
			errs = append(errs, fmt.Errorf("namewords: %s: namewords.baseline lists %s with no symbol: delete the entry", l.policy, file))
		}
		seen := map[string]bool{}
		for _, s := range symbols {
			if s == "" || seen[s] {
				errs = append(errs, fmt.Errorf("namewords: %s: namewords.baseline lists %q twice or empty under %s", l.policy, s, file))
			}
			seen[s] = true
		}
		if check {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(file))); err != nil {
				errs = append(errs, fmt.Errorf("namewords: %s: namewords.baseline names %s, which is not a file under %s: delete or fix the entry", l.policy, file, dir))
			}
		}
		l.files[file] = symbols
	}
	l.err = errors.Join(errs...)
	return l
}

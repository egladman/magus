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
	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/analysis"
	"gopkg.in/yaml.v3"
)

const (
	suffixMessage = "%s ends in the word %q: %s"
	shortMessage  = "%s uses the short form %q: spell the word out"
	staleMessage  = "namewords lists %s, which no longer ends in a refused word: " +
		"delete it from %s so the list only shrinks"
)

//go:embed refused-words.yaml
var refusedWords []byte

// refusal is one row of refused-words.yaml.
type refusal struct {
	Word   string `yaml:"word"`
	Reason string `yaml:"reason"`
}

// split is one splits row of refused-words.yaml: how a name reads as words.
type split struct {
	Name  string   `yaml:"name"`
	Words []string `yaml:"words"`
}

// Options configures the analyzer returned by [New]. Words match a name's
// words in any casing, regardless of case. The refused
// trailing words are no option: refused-words.yaml, embedded here and read by
// the Buzz rule too, lists them.
type Options struct {
	// Module is the tree's module: a method is exempt only when an interface
	// outside it requires its name. A package outside Module is judged the same
	// way against the module its own go.mod declares. A plugin run fills it from
	// the tree's go.mod; [New] refuses it empty.
	Module string `json:"module"`

	// ShortForms are the abbreviations a name must not use as any of its words.
	ShortForms []string `json:"short-forms"`

	// Banned are the words some packages may not use in any declared name.
	Banned []Banned `json:"banned"`
}

// New returns the analyzer configured by opts, erroring when opts names no
// module, refused-words.yaml is malformed or a banned rule is incomplete. A
// project's baseline is read the first time one of its files is judged, and a
// malformed one fails that run.
func New(opts Options) (*analysis.Analyzer, error) {
	if opts.Module == "" {
		return nil, errors.New("module is empty: name the module whose interfaces are judged")
	}
	refused, err := parseRefused(refusedWords)
	if err != nil {
		return nil, fmt.Errorf("reading refused-words.yaml: %w", err)
	}
	if err := validateBanned(opts.Banned); err != nil {
		return nil, fmt.Errorf("checking the banned rules: %w", err)
	}
	bl := newBaselines()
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
		Splits  []split   `yaml:"splits"`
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
	for i, s := range table.Splits {
		if got := splitWords(s.Name); !slices.Equal(got, s.Words) {
			return nil, fmt.Errorf("splits[%d]: %s splits into %q, not %q", i, s.Name, got, s.Words)
		}
	}
	return table.Refused, nil
}

func run(pass *analysis.Pass, opts Options, refused []refusal, bl *baselines) error {
	// The go command writes a test binary's main package into its cache, so
	// it declares no name of this tree. golangci-lint drops it the same way.
	if pass.Pkg.Name() == "main" && strings.HasSuffix(pass.Pkg.Path(), ".test") {
		return nil
	}
	files, err := source.Files(pass)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	module, err := ownModule(pass.Pkg.Path(), source.Name(pass, files[0]), opts.Module)
	if err != nil {
		return err
	}
	var outside map[string][]*types.Interface
	banned := applicable(opts.Banned, pass.Pkg.Path())
	outsideOf := func() map[string][]*types.Interface {
		if outside == nil {
			outside = outsideMethods(pass.Pkg, module)
		}
		return outside
	}
	for _, f := range files {
		place, err := bl.place(pass, f)
		if err != nil {
			return err
		}
		generated := ast.IsGenerated(f)
		if generated && place.foreign(generator(f)) {
			continue
		}
		test := source.IsTest(pass, f)
		typed := slices.Contains(pass.Files, f)
		if len(banned) > 0 && !generated {
			checkBanned(pass, f, banned, test)
		}
		offending := map[string]bool{}
		judgeName := func(id *ast.Ident, symbol string, exempt func() (bool, error)) error {
			suffix, short := judge(id.Name, refused, opts.ShortForms)
			if suffix != nil {
				skip, err := exempt()
				if err != nil {
					return err
				}
				if !skip {
					offending[symbol] = true
					if !place.excuses(symbol) {
						pass.Reportf(id.Pos(), suffixMessage, id.Name, lastWord(id.Name), suffix.Reason)
					}
				}
			}
			if short != "" && !generated {
				pass.Reportf(id.Pos(), shortMessage, id.Name, short)
			}
			return nil
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if test && d.Recv == nil && isEntryPoint(d.Name.Name) {
					continue
				}
				err := judgeName(d.Name, source.FuncKey(d), func() (bool, error) {
					if d.Recv == nil {
						return false, nil
					}
					return satisfiesAny(pass, d, outsideOf()[d.Name.Name], typed)
				})
				if err != nil {
					return err
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					iface, ok := ts.Type.(*ast.InterfaceType)
					if !ok {
						continue
					}
					for _, m := range iface.Methods.List {
						for _, name := range m.Names {
							err := judgeName(name, ts.Name.Name+"."+name.Name, func() (bool, error) {
								return requiredOutside(pass, ts, outsideOf()[name.Name], typed)
							})
							if err != nil {
								return err
							}
						}
					}
				}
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

// ownModule is the module whose names the package at path may change. That is
// tree when it holds the package, else the one the go.mod owning file declares.
func ownModule(path, file, tree string) (string, error) {
	if !isOutside(strings.TrimSuffix(path, "_test"), tree) {
		return tree, nil
	}
	dir, ok := deviation.Owner(file)
	if !ok {
		return "", fmt.Errorf("namewords: no go.mod at or above %s, so package %s has no module", file, path)
	}
	gomod := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(gomod)
	if err != nil {
		return "", fmt.Errorf("namewords: %w", err)
	}
	module := modfile.ModulePath(data)
	if module == "" {
		return "", fmt.Errorf("namewords: %s declares no module", gomod)
	}
	return module, nil
}

// generator is the tool a generated file's header names. It is the text after
// "Code generated by", up to a space or a semicolon, less a trailing period.
func generator(f *ast.File) string {
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			_, rest, ok := strings.Cut(c.Text, "Code generated by ")
			if !ok {
				continue
			}
			if i := strings.IndexAny(rest, " ;"); i >= 0 {
				rest = rest[:i]
			}
			return strings.TrimSuffix(rest, ".")
		}
	}
	return ""
}

// requiredOutside reports whether the interface ts declares implements one of
// ifaces. Then an interface outside the module chose the method's name. An
// untyped file is one this platform's build excludes: see [satisfiesAny].
func requiredOutside(pass *analysis.Pass, ts *ast.TypeSpec, ifaces []*types.Interface, typed bool) (bool, error) {
	if len(ifaces) == 0 {
		return false, nil
	}
	if !typed {
		return true, nil
	}
	obj, ok := pass.TypesInfo.Defs[ts.Name].(*types.TypeName)
	if !ok {
		return false, fmt.Errorf("namewords: %s has no type information in %s", ts.Name.Name, pass.Fset.Position(ts.Pos()))
	}
	for _, iface := range ifaces {
		if types.Implements(obj.Type(), iface) {
			return true, nil
		}
	}
	return false, nil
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

// splitWords splits name at underscores, hyphens, camel-case boundaries and
// digit runs. An acronym ends at the capital opening the next word: URLFor is
// URL, For. The table's splits rows hold the Buzz copy to the same answer.
func splitWords(name string) []string {
	var words []string
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '-' }) {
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

// satisfiesAny reports whether fn's receiver type, or a pointer to it,
// implements one of ifaces. A file this build excludes is untyped, so the name
// alone decides; the platform that compiles it checks the types.
func satisfiesAny(pass *analysis.Pass, fn *ast.FuncDecl, ifaces []*types.Interface, typed bool) (bool, error) {
	if len(ifaces) == 0 {
		return false, nil
	}
	if !typed {
		return true, nil
	}
	obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func)
	if !ok {
		return false, fmt.Errorf("namewords: %s has no type information in %s", fn.Name.Name, pass.Fset.Position(fn.Pos()))
	}
	recv := obj.Type().(*types.Signature).Recv().Type()
	candidates := []types.Type{recv}
	if _, ptr := recv.(*types.Pointer); !ptr {
		candidates = append(candidates, types.NewPointer(recv))
	}
	for _, iface := range ifaces {
		for _, t := range candidates {
			if types.Implements(t, iface) {
				return true, nil
			}
		}
	}
	return false, nil
}

// policyFile sits at each project root, the nearest directory holding a go.mod.
const policyFile = "analyzers.yaml"

// policy is the namewords key of a project's analyzers.yaml. A .go path is
// this analyzer's; a .buzz path belongs to the Buzz rule.
type policy struct {
	Settings struct {
		ShortForms        []string           `yaml:"short-forms"`
		Banned            []Banned           `yaml:"banned"`
		ForeignGenerators []foreignGenerator `yaml:"foreign-generators"`
	} `yaml:"settings"`
	Baseline map[string][]string `yaml:"baseline"`
	Exits    []exit              `yaml:"exits"`
}

// foreignGenerator names a generator this tree does not own, as a generated
// file's header gives it. Its output's names are not this tree's to choose.
type foreignGenerator struct {
	Generator string `yaml:"generator"`
	Reason    string `yaml:"reason"`
}

// exit keeps a name a wire or an op binds, which a reader outside the
// declaration looks up.
type exit struct {
	Path   string `yaml:"path"`
	Symbol string `yaml:"symbol"`
	Reason string `yaml:"reason"`
}

// baselines reads each project's policy once. It is safe for concurrent use,
// since golangci-lint runs packages in parallel.
type baselines struct {
	mu    sync.Mutex
	byDir map[string]loadedBaseline
}

type loadedBaseline struct {
	policy  string
	files   map[string][]string
	foreign map[string]bool
	err     error
}

// filePlace is one file's share of its project's baseline and exits.
type filePlace struct {
	policy     string
	symbols    []string
	generators map[string]bool
}

func (p filePlace) excuses(symbol string) bool { return slices.Contains(p.symbols, symbol) }

func (p filePlace) listed() []string { return p.symbols }

// foreign reports whether the project declares gen a generator it does not own.
func (p filePlace) foreign(gen string) bool { return p.generators[gen] }

func newBaselines() *baselines {
	return &baselines{byDir: map[string]loadedBaseline{}}
}

// place returns f's share of the baseline of the project holding it, the
// nearest directory at or above f with a go.mod. A file in no project is an
// error: no baseline could excuse its names.
func (b *baselines) place(pass *analysis.Pass, f *ast.File) (filePlace, error) {
	name := source.Name(pass, f)
	dir, ok := deviation.Owner(name)
	if !ok {
		return filePlace{}, fmt.Errorf("namewords: no go.mod at or above %s, so no project holds its baseline", name)
	}
	rel, err := filepath.Rel(dir, name)
	if err != nil {
		return filePlace{}, fmt.Errorf("namewords: %s: %w", name, err)
	}
	l := b.at(dir)
	return filePlace{policy: l.policy, symbols: l.files[filepath.ToSlash(rel)], generators: l.foreign}, l.err
}

func (b *baselines) at(dir string) loadedBaseline {
	b.mu.Lock()
	defer b.mu.Unlock()
	if l, ok := b.byDir[dir]; ok {
		return l
	}
	l := loadBaseline(dir)
	b.byDir[dir] = l
	return l
}

// loadBaseline reads dir's policy. A missing file or key excuses nothing. An
// entry naming no file under dir is an error, as is an empty or repeated
// symbol. Messages name the policy relative to the working directory, where
// golangci-lint runs.
func loadBaseline(dir string) loadedBaseline {
	path := filepath.Join(dir, policyFile)
	l := loadedBaseline{policy: path, files: map[string][]string{}}
	wd, err := os.Getwd()
	if err != nil {
		l.err = fmt.Errorf("namewords: naming %s: %w", path, err)
		return l
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil {
		l.err = fmt.Errorf("namewords: naming %s: %w", path, err)
		return l
	}
	l.policy = filepath.ToSlash(rel)
	var p policy
	if err := source.PolicyKey(path, "namewords", &p); err != nil {
		l.err = fmt.Errorf("namewords: %s: %w", l.policy, err)
		return l
	}
	var errs []error
	if err := validateBanned(p.Settings.Banned); err != nil {
		errs = append(errs, fmt.Errorf("validating banned words in %s: %w", l.policy, err))
	}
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
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(file))); err != nil {
			errs = append(errs, fmt.Errorf("namewords: %s: namewords.baseline names %s, which is not a file under %s: delete or fix the entry", l.policy, file, dir))
		}
		l.files[file] = symbols
	}
	for _, x := range p.Exits {
		if !strings.HasSuffix(x.Path, ".go") {
			continue
		}
		switch {
		case x.Symbol == "":
			errs = append(errs, fmt.Errorf("namewords: %s: an exit for %s names no symbol", l.policy, x.Path))
		case strings.TrimSpace(x.Reason) == "":
			errs = append(errs, fmt.Errorf("namewords: %s: the exit for %s in %s gives no reason: say what binds the name", l.policy, x.Symbol, x.Path))
		case slices.Contains(l.files[x.Path], x.Symbol):
			errs = append(errs, fmt.Errorf("namewords: %s: %s in %s is listed in both namewords.baseline and namewords.exits", l.policy, x.Symbol, x.Path))
		}
		l.files[x.Path] = append(l.files[x.Path], x.Symbol)
	}
	l.foreign = map[string]bool{}
	for _, g := range p.Settings.ForeignGenerators {
		if g.Generator == "" || strings.TrimSpace(g.Reason) == "" {
			errs = append(errs, fmt.Errorf("namewords: %s: a foreign generator needs a generator and a reason", l.policy))
			continue
		}
		l.foreign[g.Generator] = true
	}
	l.err = errors.Join(errs...)
	return l
}

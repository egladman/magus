package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// maxClaimCommand bounds the `job apply` line the guard serves, so a refusal carrying
// it stays under a kilobyte.
const maxClaimCommand = 640

// maxClaimSource is the largest file a proof reads; a larger one proves nothing.
const maxClaimSource = 1 << 20

// TODO: move these to types/job.go beside ClaimRefs and into claimKinds in types/enums.go.
// Until then ClaimKind.Valid refuses them, so ProposeClaim skips them and the store
// records neither.
const (
	// claimCalls is a direct caller of a function or method whose signature the job's diff
	// changed.
	claimCalls job.ClaimKind = "calls"
	// claimDefines is the file declaring a name a Go file the job changed uses.
	claimDefines job.ClaimKind = "defines"
)

// claimLimit is the cap on an attempt's proved claims and where it came from.
type claimLimit struct {
	Max    int
	Source string
}

// claimCap is the cap row's attempt takes: its max_claims, or jobs.max_claims when it
// names none. A row's cap above jobs.max_claims is an error naming both values, and so
// is a jobs.max_claims that was never read.
func claimCap(row job.Job, limits config.Jobs) (claimLimit, error) {
	if limits.MaxClaims <= 0 {
		return claimLimit{}, fmt.Errorf("jobs.max_claims is %d, so nothing caps the claims of job %s: magus read no jobs config", limits.MaxClaims, row.ID)
	}
	limit := claimLimit{Max: limits.MaxClaims, Source: workspaceClaimSource(row, limits)}
	if row.MaxClaims > 0 {
		limit = claimLimit{Max: row.MaxClaims, Source: fmt.Sprintf("max_claims on job %s; raise it up to jobs.max_claims, %d", row.ID, limits.MaxClaims)}
	}
	if limit.Max > limits.MaxClaims {
		return limit, fmt.Errorf("%d claims (max_claims on job %s) is past the ceiling of %d (jobs.max_claims in magus.yaml)", limit.Max, row.ID, limits.MaxClaims)
	}
	return limit, nil
}

// workspaceClaimSource names jobs.max_claims as the cap of row, which names none, and
// says whether the value is magus's own default.
func workspaceClaimSource(row job.Job, limits config.Jobs) string {
	if limits.MaxClaims == config.Defaults().Jobs.MaxClaims {
		return fmt.Sprintf("jobs.max_claims, magus's default of %d, since %s sets no max_claims; raise it in magus.yaml", limits.MaxClaims, row.ID)
	}
	return fmt.Sprintf("jobs.max_claims, since %s sets no max_claims; raise it in magus.yaml", row.ID)
}

// claimFacts is what the tree says about one job's change, read before the store's lock
// so the proof under it reads nothing. Build it with [ObserveClaim].
type claimFacts struct {
	seen     Observed
	files    map[string]sourceFacts
	packages map[string]goPackage
	// held is each file the job holds beside an asked test, which a test proof may name.
	held        []string
	regenerated []RegeneratedOutput
	// outputsKnown says a workspace answered for the outputs: none read proves no output.
	outputsKnown bool
	// dead is each live job whose holder the guard judged dead, by id: the only proof that
	// takes a path another job holds.
	dead map[string]DeadHolder
}

// sourceFacts is one file as a proof reads it. pkg is empty for a file that is not Go,
// which a proof then reads as text. sigs holds each function's and method's signature
// lines, several for a method name more than one type declares; calls holds every name
// called, `Name(` or `x.Name(` alike, since a method's receiver type is unknown without
// type checking.
type sourceFacts struct {
	read     bool
	pkg      string
	imports  []string
	decls    map[string][2]int
	sigs     map[string][][2]int
	uses     map[string]bool
	calls    map[string]bool
	literals []string
	text     string
}

// goPackage is a Go package the job changed inside its write paths: its name and each
// top-level declaration's and each signature's file and lines.
type goPackage struct {
	dir, name string
	decls     map[string]declSite
	sigs      map[string][]declSite
}

type declSite struct {
	file  string
	lines [2]int
}

// ObserveClaim reads the facts a proof of asked needs: the job's diff since its
// checkpoint, the asked files, every file the job changed inside its write paths and every
// file it holds beside an asked test, the Go
// packages those sit in, and the outputs projects regenerate from them. Nil projects leaves
// every output proof unproved. A diff that cannot be read leaves the refs, test and output
// proofs unproved too.
func ObserveClaim(ctx context.Context, root string, row job.Job, asked []string, projects []*types.Project) claimFacts {
	seen, _ := CheckpointObserver(root, nil)(ctx, row)
	tree := WorkTree(root, row)
	if tree == "" {
		return claimFacts{seen: seen}
	}
	return readClaimFacts(tree, row, seen, asked, projects)
}

func readClaimFacts(tree string, row job.Job, seen Observed, asked []string, projects []*types.Project) claimFacts {
	facts := claimFacts{seen: seen, files: map[string]sourceFacts{}, packages: map[string]goPackage{}}
	changed := changedInside(row, seen)
	for _, rel := range append(slices.Clone(asked), changed...) {
		rel, _ = job.SplitClaim(rel)
		rel = path.Clean(rel)
		if _, ok := facts.files[rel]; !ok {
			facts.files[rel] = readSource(tree, rel)
		}
	}
	for _, rel := range heldBeside(tree, row, asked) {
		if _, ok := facts.files[rel]; !ok {
			facts.files[rel] = readSource(tree, rel)
		}
		facts.held = append(facts.held, rel)
	}
	for _, rel := range changed {
		if dir := path.Dir(rel); path.Ext(rel) == ".go" {
			if _, ok := facts.packages[dir]; !ok {
				facts.packages[dir] = readPackage(tree, dir)
			}
		}
	}
	if projects != nil && seen.ChangedKnown {
		facts.outputsKnown = true
		facts.regenerated = RegeneratedOutside(tree, job.Job{Paths: job.Paths{Write: changed}}, projects, nil)
	}
	return facts
}

// heldBeside is each file other than a test that row's write paths cover in the directory
// an asked test sits beside: its own for a _test file, the one holding testdata for a
// file under it. Sorted.
func heldBeside(tree string, row job.Job, asked []string) []string {
	var out []string
	for _, rel := range asked {
		rel = path.Clean(rel)
		dir, _, under := strings.Cut(rel, "/testdata/")
		if !under {
			if !types.IsTestPath(rel) {
				continue
			}
			dir = path.Dir(rel)
		}
		entries, _ := os.ReadDir(filepath.Join(tree, filepath.FromSlash(dir)))
		for _, e := range entries {
			f := path.Join(dir, e.Name())
			if !e.IsDir() && !types.IsTestPath(f) && slices.ContainsFunc(row.Paths.Write, func(w string) bool { return job.Covers(w, f) }) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// changedInside is what the job's diff changed inside its write paths, sorted.
func changedInside(row job.Job, seen Observed) []string {
	var out []string
	for _, f := range seen.Changed {
		if slices.ContainsFunc(row.Paths.Write, func(w string) bool { return job.Covers(w, f) }) {
			out = append(out, path.Clean(f))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func readSource(tree, rel string) sourceFacts {
	full := filepath.Join(tree, filepath.FromSlash(rel))
	if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() || info.Size() > maxClaimSource {
		return sourceFacts{}
	}
	body, err := os.ReadFile(full)
	if err != nil {
		return sourceFacts{}
	}
	if path.Ext(rel) != ".go" {
		return sourceFacts{read: true, text: string(body)}
	}
	return parseGo(rel, body)
}

// parseGo reads a Go file's package, imports, top-level declarations and signatures, and
// what [sourceFacts.readUses] records. A file that does not parse is read as text.
func parseGo(rel string, body []byte) sourceFacts {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, body, parser.SkipObjectResolution)
	if err != nil || f == nil {
		return sourceFacts{read: true, text: string(body)}
	}
	s := sourceFacts{read: true, pkg: f.Name.Name, decls: map[string][2]int{}, sigs: map[string][][2]int{}, uses: map[string]bool{}, calls: map[string]bool{}}
	lines := func(n ast.Node) [2]int { return [2]int{fset.Position(n.Pos()).Line, fset.Position(n.End()).Line} }
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil {
			s.imports = append(s.imports, p)
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			s.decls[d.Name.Name] = lines(d)
			s.sigs[d.Name.Name] = append(s.sigs[d.Name.Name], [2]int{fset.Position(d.Pos()).Line, fset.Position(d.Type.End()).Line})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					s.decls[spec.Name.Name] = lines(spec)
				case *ast.ValueSpec:
					for _, n := range spec.Names {
						s.decls[n.Name] = lines(spec)
					}
				}
			}
		}
	}
	s.readUses(f)
	return s
}

// readUses records what f calls, the identifiers and `x.Name` selectors it uses, and its
// string literals.
func (s *sourceFacts) readUses(f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				s.calls[fun.Name] = true
			case *ast.SelectorExpr:
				s.calls[fun.Sel.Name] = true
			}
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok {
				s.uses[fmt.Sprintf("%s.%s", x.Name, n.Sel.Name)] = true
			}
		case *ast.Ident:
			s.uses[n.Name] = true
		case *ast.BasicLit:
			if lit, err := strconv.Unquote(n.Value); err == nil && n.Kind == token.STRING {
				s.literals = append(s.literals, lit)
			}
		}
		return true
	})
}

// readPackage is the Go package in dir as its non-test files declare it. A directory the
// diff emptied keeps its base name, the name its callers import it by.
func readPackage(tree, dir string) goPackage {
	p := goPackage{dir: dir, name: path.Base(dir), decls: map[string]declSite{}, sigs: map[string][]declSite{}}
	entries, err := os.ReadDir(filepath.Join(tree, filepath.FromSlash(dir)))
	if err != nil {
		return p
	}
	named := false
	for _, e := range entries {
		rel := path.Join(dir, e.Name())
		if e.IsDir() || path.Ext(rel) != ".go" || types.IsTestPath(rel) {
			continue
		}
		src := readSource(tree, rel)
		if src.pkg == "" {
			continue
		}
		if !named {
			p.name, named = src.pkg, true
		}
		for name, at := range src.decls {
			p.decls[name] = declSite{file: rel, lines: at}
		}
		for name, sigs := range src.sigs {
			for _, at := range sigs {
				p.sigs[name] = append(p.sigs[name], declSite{file: rel, lines: at})
			}
		}
	}
	return p
}

// proveClaim is the sentence that proves rel in scope of row by e, or why e does not.
// It reads only facts, so the store calls it under its lock against the row it holds.
func proveClaim(row job.Job, rel string, e job.ClaimEvidence, facts claimFacts) (string, error) {
	rel = path.Clean(strings.TrimSpace(rel))
	if e.Kind != job.ClaimReleased && !facts.seen.ChangedKnown {
		return "", fmt.Errorf("magus could not read what the job changed (%s), so nothing it changed proves %s",
			cmp.Or(facts.seen.RegionsReason, "no diff was read"), rel)
	}
	// A `#declaration` claim is proved by what its file reads, and facts key files by path.
	file, _ := job.SplitClaim(rel)
	file = path.Clean(file)
	switch e.Kind {
	case job.ClaimRefs:
		return proveRefs(file, e.Subject, facts)
	case job.ClaimTest:
		return proveTest(row, file, path.Clean(e.Subject), facts)
	case claimCalls:
		return proveCalls(file, e.Subject, facts)
	case claimDefines:
		return proveDefines(row, file, e.Subject, facts)
	case job.ClaimOutput:
		return proveOutput(file, e.Subject, facts)
	case job.ClaimReleased:
		return proveReleased(row, rel)
	case job.ClaimDeadHolder:
		return proveDeadHolder(rel, e.Subject, facts)
	}
	return "", fmt.Errorf("%q is not a proof", e.String())
}

// proveDeadHolder proves rel a write path of live job id, whose holder the guard judged
// dead. The claim takes the whole write path, since the store tracks ownership by entry.
func proveDeadHolder(rel, id string, facts claimFacts) (string, error) {
	d, ok := facts.dead[id]
	switch {
	case !ok:
		return "", fmt.Errorf("magus has not judged the holder of job %s dead", id)
	case !slices.Contains(d.Row.HardPaths(), rel):
		return "", fmt.Errorf("%s is not a write path of job %s", rel, id)
	}
	return fmt.Sprintf("job %s held %s, and its holder is dead: %s, at %s", id, rel, d.Why, time.Unix(d.Since, 0).UTC().Format(time.RFC3339)), nil
}

func proveRefs(rel, subject string, facts claimFacts) (string, error) {
	asked := facts.files[rel]
	switch {
	case !asked.read:
		return "", fmt.Errorf("%s could not be read", rel)
	case asked.pkg == "":
		return "", fmt.Errorf("a refs proof reads Go source, and %s is not Go", rel)
	}
	pkg, name, qualified := strings.Cut(subject, ".")
	if !qualified {
		pkg, name = "", subject
	}
	for _, dir := range slices.Sorted(maps.Keys(facts.packages)) {
		p := facts.packages[dir]
		if qualified {
			if p.name != pkg || !asked.uses[subject] || !importsDir(asked, dir) {
				continue
			}
		} else if dir != path.Dir(rel) || !asked.uses[name] {
			continue
		}
		if how, ok := p.changed(name, facts.seen); ok {
			return fmt.Sprintf("%s references %s, which %s", rel, subject, how), nil
		}
	}
	return "", fmt.Errorf("no package the job changed inside its write paths declares %s where %s uses it, or the job's diff left it alone", subject, rel)
}

// changed says how the job's diff changed name in p: removed it from the package, or
// touched the lines that declare it.
func (p goPackage) changed(name string, seen Observed) (string, bool) {
	site, declared := p.decls[name]
	if !declared {
		return fmt.Sprintf("the job's diff removed from package %s (%s)", p.name, p.dir), true
	}
	if !seen.RegionsKnown {
		return "", false
	}
	for _, r := range seen.Regions {
		if path.Clean(r.File.Path) != site.file {
			continue
		}
		overlaps := r.Side == job.RegionNew && r.Lines[0] <= site.lines[1] && r.Lines[1] >= site.lines[0]
		if overlaps || declaredName(r.Declaration) == name {
			return "the job's diff changes in " + site.file, true
		}
	}
	return "", false
}

// proveCalls proves rel a direct caller of name, a function or method whose signature the
// job's diff changed in a package rel sits in or imports. A body-only change proves
// nothing: a caller compiles against the signature alone.
func proveCalls(rel, name string, facts claimFacts) (string, error) {
	asked := facts.files[rel]
	switch {
	case !asked.read:
		return "", fmt.Errorf("%s could not be read", rel)
	case asked.pkg == "":
		return "", fmt.Errorf("a calls proof reads Go source, and %s is not Go", rel)
	case !asked.calls[name]:
		return "", fmt.Errorf("%s calls nothing named %s", rel, name)
	}
	for _, dir := range slices.Sorted(maps.Keys(facts.packages)) {
		if dir != path.Dir(rel) && !importsDir(asked, dir) {
			continue
		}
		if file, ok := facts.packages[dir].signatureChanged(name, facts.seen); ok {
			return fmt.Sprintf("%s calls %s, whose signature the job's diff changes in %s", rel, name, file), nil
		}
	}
	return "", fmt.Errorf("the job's diff changes no signature of %s in a package %s sits in or imports", name, rel)
}

// signatureChanged is the file where the job's diff touches the signature lines of a
// function or method p declares as name.
func (p goPackage) signatureChanged(name string, seen Observed) (string, bool) {
	if !seen.RegionsKnown {
		return "", false
	}
	for _, site := range p.sigs[name] {
		for _, r := range seen.Regions {
			if r.Side == job.RegionNew && path.Clean(r.File.Path) == site.file && r.Lines[0] <= site.lines[1] && r.Lines[1] >= site.lines[0] {
				return site.file, true
			}
		}
	}
	return "", false
}

// proveDefines proves rel the declaration of subject, a name a Go file the job changed
// inside its write paths uses: `pkg.Name` from a file importing rel's package, or a bare
// Name from a file in rel's package. A _test file's declarations prove only to a test.
func proveDefines(row job.Job, rel, subject string, facts claimFacts) (string, error) {
	asked := facts.files[rel]
	switch {
	case !asked.read:
		return "", fmt.Errorf("%s could not be read", rel)
	case asked.pkg == "":
		return "", fmt.Errorf("a defines proof reads Go source, and %s is not Go", rel)
	}
	pkg, name, qualified := strings.Cut(subject, ".")
	if !qualified {
		pkg, name = asked.pkg, subject
	}
	if _, ok := asked.decls[name]; !ok || name == "_" || pkg != asked.pkg {
		return "", fmt.Errorf("%s declares no %s", rel, subject)
	}
	dir := path.Dir(rel)
	for _, f := range changedInside(row, facts.seen) {
		user := facts.files[f]
		if f == rel || !user.uses[subject] || types.IsTestPath(rel) && !types.IsTestPath(f) {
			continue
		}
		if qualified && importsDir(user, dir) || !qualified && path.Dir(f) == dir && user.pkg == asked.pkg {
			return fmt.Sprintf("%s declares %s, which %s, a file the job changed, uses", rel, name, f), nil
		}
	}
	return "", fmt.Errorf("no Go file the job changed inside its write paths uses %s from %s", subject, rel)
}

// importsDir says src imports the package in dir, matched by import path suffix since the
// module path is not read.
func importsDir(src sourceFacts, dir string) bool {
	return slices.ContainsFunc(src.imports, func(i string) bool { return i == dir || strings.HasSuffix(i, "/"+dir) })
}

var declaredNamePattern = regexp.MustCompile(`^(?:func\s*(?:\([^)]*\)\s*)?|type\s+|var\s+|const\s+)([A-Za-z_][A-Za-z0-9_]*)`)

// declaredName is the name a diff driver's declaration line declares, "" for a block
// opener or a line naming none.
func declaredName(decl string) string {
	m := declaredNamePattern.FindStringSubmatch(strings.TrimSpace(decl))
	if m == nil {
		return ""
	}
	return m[1]
}

func proveTest(row job.Job, rel, subject string, facts claimFacts) (string, error) {
	if types.IsTestPath(subject) || !slices.ContainsFunc(row.Paths.Write, func(w string) bool { return job.Covers(w, subject) }) {
		return "", fmt.Errorf("%s is not a file the job holds or claimed, other than a test", subject)
	}
	dir := path.Dir(subject)
	beside := types.IsTestPath(rel) && path.Dir(rel) == dir || strings.HasPrefix(rel, dir+"/testdata/")
	if !beside {
		return "", fmt.Errorf("%s is not a test beside %s: a _test file in %s or a file under %s/testdata", rel, subject, dir, dir)
	}
	asked := facts.files[rel]
	if !asked.read {
		return "", fmt.Errorf("%s could not be read", rel)
	}
	if named, ok := mentions(asked, facts.files[subject]); ok {
		return fmt.Sprintf("%s tests %s: it names %s", rel, subject, named), nil
	}
	return "", fmt.Errorf("%s names nothing %s defines", rel, subject)
}

// mentions is the first thing src defines that asked names: a declaration, or for a test
// that is not Go, a string literal of at least five characters holding a letter.
func mentions(asked, src sourceFacts) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(src.decls)) {
		if asked.pkg != "" && asked.uses[name] || asked.pkg == "" && containsWord(asked.text, name) {
			return name, true
		}
	}
	if asked.pkg != "" {
		return "", false
	}
	for _, lit := range slices.Sorted(slices.Values(src.literals)) {
		if len(lit) >= 5 && strings.ContainsFunc(lit, unicode.IsLetter) && strings.Contains(asked.text, lit) {
			return strconv.Quote(lit), true
		}
	}
	return "", false
}

func containsWord(text, word string) bool {
	for i := strings.Index(text, word); i >= 0; {
		end := i + len(word)
		if (i == 0 || !isIdentRune(rune(text[i-1]))) && (end == len(text) || !isIdentRune(rune(text[end]))) {
			return true
		}
		next := strings.Index(text[i+1:], word)
		if next < 0 {
			return false
		}
		i += next + 1
	}
	return false
}

func isIdentRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func proveOutput(rel, target string, facts claimFacts) (string, error) {
	if !facts.outputsKnown {
		return "", errors.New("no workspace answered for its targets' outputs, so no output is proved")
	}
	for _, o := range facts.regenerated {
		parts := strings.Split(o.Output, " !")
		if o.Target == target && (types.Glob{Pattern: parts[0], Except: parts[1:]}).Match(rel) {
			return fmt.Sprintf("%s is an output of %s, which reads %s, a source the job changed", rel, target, o.Source), nil
		}
	}
	return "", fmt.Errorf("%s is not an output %s regenerates from what the job changed", rel, target)
}

func proveReleased(row job.Job, rel string) (string, error) {
	for _, r := range slices.Backward(row.Releases) {
		if !job.CoversPath(path.Clean(r.Path), rel) || r.ReleasedAt < row.Registered {
			continue
		}
		if r.Revoked {
			return "", fmt.Errorf("the orchestrator revoked %s, and a holder never takes back a revoked path", r.Path)
		}
		return fmt.Sprintf("this attempt's holder released it at %s", time.Unix(r.ReleasedAt, 0).UTC().Format(time.RFC3339)), nil
	}
	return "", fmt.Errorf("this attempt's holder never released %s", rel)
}

// checkClaimPath refuses rel to row whatever proves it: a path it holds already, one
// its deny paths cover, and one another live job holds.
func checkClaimPath(row job.Job, rel string, rows []job.Job) error {
	return checkClaimPathPast(row, rel, rows, "")
}

// checkClaimPathPast is [checkClaimPath] that lets live job dead hold rel: a dead holder's
// path is the one a dead proof takes.
func checkClaimPathPast(row job.Job, rel string, rows []job.Job, dead string) error {
	switch {
	case slices.ContainsFunc(row.Paths.Write, func(w string) bool { return job.Covers(w, rel) }):
		return fmt.Errorf("%s is already a write path of %s", rel, row.ID)
	case slices.ContainsFunc(row.Paths.Deny, func(d string) bool { return job.Covers(d, rel) }):
		return fmt.Errorf("%s is a deny path of %s, and only whoever forked the job lifts one", rel, row.ID)
	}
	ancestors := job.Ancestors(rows, row.ID)
	for _, other := range rows {
		if other.ID == row.ID || other.ID == dead || !Editing(other) || slices.ContainsFunc(ancestors, func(a job.Job) bool { return a.ID == other.ID }) {
			continue
		}
		if slices.ContainsFunc(other.Paths.Write, func(w string) bool { return job.Covers(w, rel) }) {
			return fmt.Errorf("[%s] %s is held by live job %s, and a proof never takes a path another job holds", string(types.WritePathFileShared), rel, other.ID)
		}
	}
	return nil
}

// ProposeClaim is the first proof of rel for row the facts hold, and false when rel is no
// path a proof may add or none proves it. A write path of a job whose holder is dead
// covering rel comes first, claimed whole; then refs, test, calls, defines, output and
// released, each kind's subjects in sorted order.
func ProposeClaim(row job.Job, rel string, facts claimFacts, rows []job.Job) (job.ClaimRequest, string, bool) {
	rel = path.Clean(rel)
	if req, proof, ok := proposeDeadHolder(row, rel, facts); ok {
		return req, proof, true
	}
	if checkClaimPath(row, rel, rows) != nil {
		return job.ClaimRequest{}, "", false
	}
	var tries []job.ClaimEvidence
	asked := facts.files[rel]
	for _, use := range slices.Sorted(maps.Keys(asked.uses)) {
		if strings.Contains(use, ".") || facts.packages[path.Dir(rel)].decls[use].file != "" {
			tries = append(tries, job.ClaimEvidence{Kind: job.ClaimRefs, Subject: use})
		}
	}
	for _, f := range slices.Compact(slices.Sorted(slices.Values(append(changedInside(row, facts.seen), facts.held...)))) {
		tries = append(tries, job.ClaimEvidence{Kind: job.ClaimTest, Subject: f})
	}
	for _, name := range slices.Sorted(maps.Keys(asked.calls)) {
		tries = append(tries, job.ClaimEvidence{Kind: claimCalls, Subject: name})
	}
	for _, name := range slices.Sorted(maps.Keys(asked.decls)) {
		tries = append(tries, job.ClaimEvidence{Kind: claimDefines, Subject: fmt.Sprintf("%s.%s", asked.pkg, name)}, job.ClaimEvidence{Kind: claimDefines, Subject: name})
	}
	for _, o := range facts.regenerated {
		tries = append(tries, job.ClaimEvidence{Kind: job.ClaimOutput, Subject: o.Target})
	}
	tries = append(tries, job.ClaimEvidence{Kind: job.ClaimReleased})
	for _, e := range tries {
		if !e.Kind.Valid() {
			continue
		}
		if proof, err := proveClaim(row, rel, e, facts); err == nil {
			return job.ClaimRequest{Path: rel, Because: e.String()}, proof, true
		}
	}
	return job.ClaimRequest{}, "", false
}

// proposeDeadHolder is the dead proof of the first write path covering rel of a job whose
// holder the facts hold dead, by job id.
func proposeDeadHolder(row job.Job, rel string, facts claimFacts) (job.ClaimRequest, string, bool) {
	for _, id := range slices.Sorted(maps.Keys(facts.dead)) {
		for _, entry := range facts.dead[id].Row.HardPaths() {
			if !job.Covers(entry, rel) || checkClaimPath(row, entry, nil) != nil {
				continue
			}
			if proof, err := proveDeadHolder(entry, id, facts); err == nil {
				return job.ClaimRequest{Path: entry, Because: job.ClaimEvidence{Kind: job.ClaimDeadHolder, Subject: id}.String()}, proof, true
			}
		}
	}
	return job.ClaimRequest{}, "", false
}

// ClaimCommand is the one `magus job apply` line that claims job id by reqs, and false
// when it would run past [maxClaimCommand].
func ClaimCommand(id string, reqs []job.ClaimRequest) (string, bool) {
	record, err := json.Marshal(job.Declaration{Schema: job.Schema{Version: job.APIVersion}, ID: id, Claim: reqs})
	if err != nil {
		return "", false
	}
	line := fmt.Sprintf("%s <<<%s", hint.JobApply.With("--stdin"), shellQuote(string(record)))
	return line, len(line) <= maxClaimCommand
}

// Claim adds reqs to job id's write paths, each proved from facts against the row the
// store holds under its lock, and records each proof on the row. Nothing is written
// unless every path is proved: see [authorizeClaim] for who may claim and what no
// proof adds.
// dryRun proves and authorizes against the store as read, and writes nothing.
func (s *Store) Claim(ctx context.Context, id string, reqs []job.ClaimRequest, facts claimFacts, limits config.Jobs, dryRun bool) (job.Job, error) {
	actor := s.Actor()
	if err := holderClaims(actor, id); err != nil {
		return job.Job{}, err
	}
	if len(reqs) == 0 {
		return job.Job{}, claimRefusal(actor, id, "the record claims nothing")
	}
	by := recorder.StampOrigin(ctx, job.Origin{})
	if slices.ContainsFunc(reqs, takesFromDeadHolder) {
		return s.claimFromDeadHolders(ctx, actor, id, reqs, facts, limits, dryRun, by)
	}
	if !dryRun {
		return s.Mutate(ctx, id, job.AsClaim, func(cur *job.Job, exists bool, now int64) error {
			if !exists {
				return claimRefusal(actor, id, "nothing declares that job")
			}
			return grantClaim(actor, cur, reqs, facts, limits, now, by)
		})
	}
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return job.Job{}, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
	if i < 0 {
		return job.Job{}, claimRefusal(actor, id, "nothing declares that job")
	}
	next := rows[i].Clone()
	if err := grantClaim(actor, &next, reqs, facts, limits, time.Now().Unix(), by); err != nil {
		return job.Job{}, err
	}
	return next, authorizeRow(actor, id, job.AsClaim, rows[i], next, true, rows)
}

func takesFromDeadHolder(req job.ClaimRequest) bool {
	e, err := job.ParseClaimEvidence(req.Because)
	return err == nil && e.Kind == job.ClaimDeadHolder
}

// claimFromDeadHolders is [Store.Claim] for reqs holding a dead proof, which writes two
// rows under one lock: id gains each path with its proof, and the dead holder drops it,
// recording the release with who took it and why its holder was dead. A holder whose row
// changed since the guard judged it dead is refused: its holder may be back.
func (s *Store) claimFromDeadHolders(ctx context.Context, actor job.Actor, id string, reqs []job.ClaimRequest, facts claimFacts, limits config.Jobs, dryRun bool, by job.Origin) (job.Job, error) {
	var out job.Job
	err := s.Rewrite(ctx, func(f *job.Rows) error {
		i := slices.IndexFunc(f.Jobs, func(r job.Job) bool { return r.ID == id })
		if i < 0 {
			return claimRefusal(actor, id, "nothing declares that job")
		}
		prev := f.Jobs[i]
		if err := readOnly(prev); err != nil {
			return err
		}
		if prev.State != job.StateRunning && prev.State != job.StateExited {
			return claimRefusal(actor, id, fmt.Sprintf("%s is %s, and only a running or exited job claims", id, cmp.Or(string(prev.State), "unstated")))
		}
		now := s.now().Unix()
		next := prev.Clone()
		if err := grantClaim(actor, &next, reqs, facts, limits, now, by); err != nil {
			return err
		}
		for _, req := range reqs {
			rel := path.Clean(strings.TrimSpace(req.Path))
			e, _ := job.ParseClaimEvidence(req.Because)
			if e.Kind != job.ClaimDeadHolder {
				if err := checkClaimPath(prev, rel, f.Jobs); err != nil {
					return claimRefusal(actor, id, err.Error())
				}
				continue
			}
			if err := takeFromDeadHolder(ctx, s, f.Jobs, id, rel, facts.dead[e.Subject], now); err != nil {
				return claimRefusal(actor, id, err.Error())
			}
		}
		next.Updated = now
		next.Widenings++
		f.Jobs[i] = next
		out = next.Clone()
		if dryRun {
			return job.ErrSkipWrite
		}
		return nil
	})
	if err != nil {
		return job.Job{}, err
	}
	return out, nil
}

// takeFromDeadHolder drops rel from the dead holder d judged in rows, recording that taker
// took it. The holder's Updated stays: it moves only on the holder's own writes.
func takeFromDeadHolder(ctx context.Context, s *Store, rows []job.Job, taker, rel string, d DeadHolder, now int64) error {
	j := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == d.Row.ID })
	switch {
	case j < 0 || !Editing(rows[j]):
		return fmt.Errorf("job %s no longer holds %s", d.Row.ID, rel)
	case rows[j].Updated != d.Row.Updated:
		return fmt.Errorf("job %s was written after magus judged its holder dead, so its holder may be back", d.Row.ID)
	case !slices.Contains(rows[j].HardPaths(), rel):
		return fmt.Errorf("%s is not a write path of job %s", rel, d.Row.ID)
	}
	if err := readOnly(rows[j]); err != nil {
		return err
	}
	held, _ := job.SplitClaim(rel)
	if err := checkClaimPathPast(job.Job{ID: taker}, held, rows, d.Row.ID); err != nil {
		return err
	}
	holder := &rows[j]
	holder.Paths.Write = slices.DeleteFunc(holder.Paths.Write, func(p string) bool { return p == rel })
	holder.Releases = append(holder.Releases, job.Release{
		Path: rel, Digest: s.Digest(ctx, rel), ReleasedAt: now, Revoked: true, TakenBy: taker, DeadBecause: d.Why,
	})
	return nil
}

// grantClaim proves each of reqs against cur and appends the path and its proof, or
// refuses the first that is past the cap claimCap gives, outside the checkout, held or denied by cur, or
// unproved. Another job's hold is authorizeClaim's, which reads the rows.
func grantClaim(actor job.Actor, cur *job.Job, reqs []job.ClaimRequest, facts claimFacts, limits config.Jobs, now int64, by job.Origin) error {
	limit, err := claimCap(*cur, limits)
	if err != nil {
		return claimRefusal(actor, cur.ID, err.Error())
	}
	if len(cur.Claims)+len(reqs) > limit.Max {
		return claimRefusal(actor, cur.ID, fmt.Sprintf("%s holds %d proved claim(s) and this adds %d, past max_claims, %d (%s)",
			cur.ID, len(cur.Claims), len(reqs), limit.Max, limit.Source))
	}
	for _, req := range reqs {
		e, err := job.ParseClaimEvidence(req.Because)
		if err != nil {
			return claimRefusal(actor, cur.ID, err.Error())
		}
		rel := path.Clean(strings.TrimSpace(req.Path))
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return claimRefusal(actor, cur.ID, rel+" is outside the job's checkout")
		}
		if err := checkClaimPath(*cur, rel, nil); err != nil {
			return claimRefusal(actor, cur.ID, err.Error())
		}
		proof, err := proveClaim(*cur, rel, e, facts)
		if err != nil {
			return claimRefusal(actor, cur.ID, err.Error())
		}
		cur.Paths.Write = append(cur.Paths.Write, rel)
		cur.Claims = append(cur.Claims, job.Claim{Path: rel, Evidence: e, Proof: proof, At: now, By: by})
	}
	return nil
}

// authorizeClaim grades a proved claim: the holder's own running or exited job, its
// write paths extended by exactly the paths a proof was recorded for, and none of them a
// path [checkClaimPath] refuses. An unbound actor is held to the same paths.
func authorizeClaim(actor job.Actor, id string, prev, next job.Job, exists bool, rows []job.Job) error {
	if err := holderClaims(actor, id); err != nil {
		return err
	}
	switch {
	case !exists:
		return claimRefusal(actor, id, "nothing declares that job")
	case prev.State != job.StateRunning && prev.State != job.StateExited:
		return claimRefusal(actor, id, fmt.Sprintf("%s is %s, and only a running or exited job claims", id, cmp.Or(string(prev.State), "unstated")))
	}
	fields, err := job.ChangedFields(prev, next, leaseChecks{})
	if err != nil {
		return err
	}
	if !slices.Equal(fields, []string{"paths.write"}) {
		return claimRefusal(actor, id, "a claim adds write paths and changes nothing else, and this one changes "+strings.Join(fields, ", "))
	}
	n, w := len(prev.Paths.Write), len(prev.Claims)
	if len(next.Paths.Write) < n || !slices.Equal(next.Paths.Write[:n], prev.Paths.Write) ||
		len(next.Claims) < w || !slices.Equal(next.Claims[:w], prev.Claims) || len(next.Claims)-w != len(next.Paths.Write)-n {
		return claimRefusal(actor, id, "a claim appends one proved write path per proof and drops none")
	}
	for k, p := range next.Paths.Write[n:] {
		if next.Claims[w+k].Path != p {
			return claimRefusal(actor, id, p+" carries no proof")
		}
		if err := checkClaimPath(prev, p, rows); err != nil {
			return claimRefusal(actor, id, err.Error())
		}
	}
	return nil
}

// holderClaims refuses a bound actor claim any job but the one it holds.
func holderClaims(actor job.Actor, id string) error {
	switch {
	case actor.Unstamped:
		return refuse(actor, id, "a caller magus cannot name claims no job")
	case actor.Bound() && id != actor.Lease:
		return refuse(actor, id, "a holder claims only its own job, never a child's, a sibling's or an ancestor's")
	}
	return nil
}

func claimRefusal(actor job.Actor, id, rule string) error {
	if actor.Bound() {
		return job.NewRefusedError(id, actor, rule, "ask whoever forked the job to claim it")
	}
	return fmt.Errorf("jobs: %s: %s", id, rule)
}

// claimCeilingProblems judges a fork's own max_claims against jobs.max_claims. With no
// jobs config read it judges nothing: the fork claims nothing, and [claimCap] refuses
// the first claim instead.
func claimCeilingProblems(row job.Job, limits config.Jobs) types.JobProblems {
	if limits.MaxClaims <= 0 {
		return nil
	}
	if _, err := claimCap(row, limits); err != nil {
		return types.JobProblems{{
			Code: types.JobForkLimitExceeded, Field: "max_claims", Message: err.Error(),
			Hint: "name a smaller max_claims, or raise jobs.max_claims in magus.yaml",
		}}
	}
	return nil
}

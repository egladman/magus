package knowledge

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// The guard index is what a guard hook asks the graph, written where the graph is built so
// the hook never builds it. A hook runs before every agent command and a graph load costs
// seconds, so the hook reads this one file and stats the sources it was built from instead.
//
// It holds the ids of the kinds the guard's rules translate a search into, and a stamp of
// every source those ids were derived from: a file's mtime and size, and a digest of each
// directory's relevant entries so an added or removed file shows too. Any stamp that no
// longer matches makes that kind non-definitive, which keeps the rule silent until the next
// build. That errs one way only: a rewrite with identical bytes silences a rule for a while,
// and nothing makes it deny on a stale answer.
//
// Stamps describe files, so the index answers per shard of sources, not per revision: a
// commit that moves no indexed file leaves it current. It also records the revision and
// any merge or rebase underway when built; built during or since such an operation, it
// answers for no kind, since stamps taken mid-rebase can still match.

// GuardSymbol is the pseudo-kind the index lists symbol NAMES under, the spelling a search
// pattern and `magus refs <name>` use, rather than the full symbol ids.
const GuardSymbol = "symbol"

// guardIndexKinds are the node kinds the index lists by id.
var guardIndexKinds = []string{types.KindDiagnostic, types.KindDocSection, types.KindTarget, types.KindFile}

const guardIndexHeader = "magus.guard-index/v1alpha2"

// GuardIndexPath is the index file under a workspace cache dir.
func GuardIndexPath(cacheDir string) string { return filepath.Join(StoreDir(cacheDir), "guard.idx") }

// guardRefsPath is the reference-site file beside the index: one line per symbol name and
// file, sorted by name, kept apart because it is several times the index's size and a
// hook reads it only for a search it has already found a symbol in.
func guardRefsPath(cacheDir string) string {
	return filepath.Join(StoreDir(cacheDir), "guard-refs.idx")
}

// guardSkipDirs are never walked and never counted in a directory digest: VCS internals,
// the cache, and dependency or build trees no index reads.
var guardSkipDirs = map[string]bool{".git": true, ".magus": true, "node_modules": true, "vendor": true, "target": true, "dist": true}

// guardSymbolExt are the source files a symbol index can be built from. A superset is
// safe: an extra stamp can only silence a rule.
var guardSymbolExt = map[string]bool{
	".go": true, ".buzz": true, ".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".js": true, ".jsx": true,
	".mjs": true, ".cjs": true, ".rs": true, ".py": true, ".c": true, ".h": true, ".cc": true, ".cpp": true,
	".java": true, ".kt": true, ".swift": true, ".rb": true, ".cs": true, ".zig": true,
}

// guardClasses names which kinds a file's content feeds.
func guardClasses(name string) string {
	var c string
	if guardSymbolExt[path.Ext(name)] {
		c += "s"
	}
	if path.Ext(name) == ".md" {
		c += "d"
	}
	if name == "magusfile.buzz" {
		c += "t"
	}
	return c
}

func kindClass(kind string) byte {
	switch kind {
	case GuardSymbol:
		return 's'
	case types.KindDocSection:
		return 'd'
	case types.KindTarget:
		return 't'
	}
	return 0
}

type guardFileStamp struct {
	rel     string
	classes string
	mtime   int64
	size    int64
}

type guardDirStamp struct {
	rel    string
	digest uint64
}

// GuardIndex is a read guard index. Safe for concurrent use.
type GuardIndex struct {
	root         string
	refsPath     string
	symbolsFresh bool
	symbolCount  int
	built        GuardCheckout
	ids          map[string][]string // sorted
	symbolIDs    map[string][]string // symbol name to the ids that carry it
	examples     map[string]guardExample
	files        []guardFileStamp
	dirs         []guardDirStamp

	staleOnce sync.Once
	stale     string

	mu    sync.Mutex
	fresh map[string]bool
	refs  []byte // the refs file, read on the first RefSites
	refsE error
}

// GuardCheckout is where a checkout stands: the revision it is at, and the history
// rewrite it is in the middle of.
type GuardCheckout struct {
	// Revision is the current revision's full id, "" where no version control answers.
	Revision string
	// Operation names the merge, rebase, cherry-pick or revert underway, "" when none is.
	Operation string
}

// ReadGuardCheckout reads the checkout at root, starting one version control process for
// the revision. A read that fails leaves its field empty.
func ReadGuardCheckout(ctx context.Context, root string) GuardCheckout {
	res, err := vcs.Resolve(ctx, root, "", types.VCSOptions{})
	if err != nil || res.VCS == nil {
		return GuardCheckout{}
	}
	c := GuardCheckout{Operation: operationUnderway(ctx, res.VCS, root)}
	if commit, err := res.VCS.FindCommit(ctx, root, ""); err == nil {
		c.Revision = commit.ID
	}
	return c
}

// ReadGuardOperation is ReadGuardCheckout's Operation alone, which starts no process on a
// backend that keeps its operation state in files.
func ReadGuardOperation(ctx context.Context, root string) string {
	res, err := vcs.Resolve(ctx, root, "", types.VCSOptions{})
	if err != nil || res.VCS == nil {
		return ""
	}
	return operationUnderway(ctx, res.VCS, root)
}

func operationUnderway(ctx context.Context, v types.OperationReporter, root string) string {
	op, err := v.OperationInProgress(ctx, root)
	if err != nil {
		return ""
	}
	return op
}

// StaleAt says why an index built at c cannot answer for the checkout now as a whole, or
// "" when it can. A revision in now may be abbreviated; an empty one is not compared, which
// is how GuardIndex.Stale asks about operations alone.
func (c GuardCheckout) StaleAt(now GuardCheckout) string {
	switch {
	case now.Operation != "":
		return fmt.Sprintf("a %s is in progress", now.Operation)
	case c.Operation != "":
		return "the index was built during a " + c.Operation
	case now.Revision == "", c.Revision == now.Revision, strings.HasPrefix(c.Revision, now.Revision):
		return ""
	}
	return fmt.Sprintf("the index was built at %s and the checkout is at %s", shortRevision(c.Revision), shortRevision(now.Revision))
}

func shortRevision(id string) string {
	switch {
	case id == "":
		return "no recorded revision"
	case len(id) > 12:
		return id[:12]
	}
	return id
}

// WriteGuardIndex atomically writes the index for g, built from the workspace at root.
// The caller reads at before building g, so a checkout that moves meanwhile reads as
// stale. symbolsFresh false keeps symbol lookups non-definitive whatever the stamps say.
func WriteGuardIndex(cacheDir, root string, g *Graph, symbolsFresh bool, at GuardCheckout) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	ids := map[string][]string{}
	symbols := map[string]types.KnowledgeNode{}
	symbolIDs := map[string][]string{}
	for _, n := range g.Nodes() {
		switch {
		case n.Kind == types.KindSymbol:
			if n.Label != "" && !strings.ContainsAny(n.Label, " \n\t") {
				ids[GuardSymbol] = append(ids[GuardSymbol], n.Label)
				symbols[n.ID] = n
				symbolIDs[n.Label] = append(symbolIDs[n.Label], n.ID)
			}
		case slices.Contains(guardIndexKinds, n.Kind):
			ids[n.Kind] = append(ids[n.Kind], n.ID)
		}
	}
	examples := guardExamples(g, ids[types.KindFile])
	files, err := guardSourceFiles(absRoot)
	if err != nil {
		return err
	}
	if err := writeGuardRefs(guardRefsPath(cacheDir), g, symbols); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nroot %s\nsymbols-fresh %t\nsymbol-count %d\n", guardIndexHeader, absRoot, symbolsFresh, len(symbolIDs))
	if at.Revision != "" {
		fmt.Fprintf(&b, "revision %s\n", at.Revision)
	}
	if at.Operation != "" {
		fmt.Fprintf(&b, "operation %s\n", at.Operation)
	}
	dirs := map[string]bool{".": true}
	for _, rel := range files {
		info, err := os.Lstat(filepath.Join(absRoot, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "f %s %d %d %s\n", guardClasses(path.Base(rel)), info.ModTime().UnixNano(), info.Size(), rel)
		for d := path.Dir(rel); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		digest, err := guardDirDigest(filepath.Join(absRoot, filepath.FromSlash(d)))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "d %x %s\n", digest, d)
	}
	for _, dir := range slices.Sorted(maps.Keys(examples)) {
		row, err := json.Marshal(examples[dir])
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "p %s\n", row)
	}
	for _, kind := range slices.Sorted(maps.Keys(ids)) {
		list := slices.Compact(slices.Sorted(slices.Values(ids[kind])))
		for _, id := range list {
			fmt.Fprintf(&b, "i %s %s\n", kind, id)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(symbolIDs)) {
		for _, id := range slices.Compact(slices.Sorted(slices.Values(symbolIDs[name]))) {
			fmt.Fprintf(&b, "y %s %s\n", name, id)
		}
	}
	return file.ReplaceFile(GuardIndexPath(cacheDir), []byte(b.String()), 0o600)
}

// guardExample describes an existing file, never a claim on a proposed one.
type guardExample struct {
	File  string `json:"file"`
	Owner string `json:"owner,omitempty"`
	Test  string `json:"test,omitempty"`
}

// Select at build time so a write checks only its ancestors. Prefer an
// explicit test relationship, then a declared owner, then file ID order.
func guardExamples(g *Graph, files []string) map[string]guardExample {
	owners, tests := map[string]string{}, map[string]string{}
	for _, e := range g.edges {
		if e.Relation == types.RelationOwns && strings.HasPrefix(e.Source, types.KindOwner+":") {
			if prev := owners[e.Target]; prev == "" || e.Source < prev {
				owners[e.Target] = e.Source
			}
		}
		if e.Relation == types.RelationSplits && e.Attrs[attrSplitClass] == splitTest {
			if n, ok := g.node(e.Source); ok && n.Kind == types.KindFile && n.Attrs[attrGenerated] != "true" {
				if prev := tests[e.Target]; prev == "" || e.Source < prev {
					tests[e.Target] = e.Source
				}
			}
		}
	}
	examples := map[string]guardExample{}
	for _, id := range files {
		n, _ := g.node(id)
		if n.Attrs[attrGenerated] == "true" {
			continue
		}
		file := strings.TrimPrefix(id, types.KindFile+":")
		dir := path.Dir(file)
		candidate := guardExample{
			File:  file,
			Owner: strings.TrimPrefix(owners[id], types.KindOwner+":"),
			Test:  strings.TrimPrefix(tests[id], types.KindFile+":"),
		}
		if prev, ok := examples[dir]; !ok || candidate.strongerThan(prev) {
			examples[dir] = candidate
		}
	}
	return examples
}

func (e guardExample) strongerThan(prev guardExample) bool {
	if (e.Test == "") != (prev.Test == "") {
		return e.Test != ""
	}
	return e.Owner != "" && prev.Owner == ""
}

// Nearby returns one example under the closest indexed ancestor, with
// its declared owner and test split if present. A snapshot cannot prove
// that a test exercises the proposed behavior.
func (x *GuardIndex) Nearby(dir string) (file, owner, test string) {
	for {
		if e, ok := x.examples[dir]; ok {
			return e.File, e.Owner, e.Test
		}
		parent := path.Dir(dir)
		if parent == dir {
			return "", "", ""
		}
		dir = parent
	}
}

// writeGuardRefs writes every file that defines or references a symbol, keyed by the
// symbol's NAME since that is what a search pattern spells: `name\tfile\tcount\tlines`,
// sorted, with lines capped as the graph's own reference edges cap them. A definition
// contributes its declaring line.
func writeGuardRefs(dst string, g *Graph, symbols map[string]types.KnowledgeNode) error {
	var lines []string
	for _, e := range g.Edges() {
		sym, ok := symbols[e.Target]
		if !ok || !strings.HasPrefix(e.Source, types.KindFile+":") {
			continue
		}
		file := strings.TrimPrefix(e.Source, types.KindFile+":")
		var count int
		var at []int
		switch e.Relation {
		case types.RelationReferences:
			count, at, ok = parseRefProvenance(e.Provenance)
			if !ok {
				continue
			}
		case types.RelationDefines:
			count = 1
			if p, l, found := strings.Cut(sym.Source, ":"); found && p == file {
				if n, err := strconv.Atoi(l); err == nil {
					at = []int{n}
				}
			}
		case types.RelationAnnotates, types.RelationAuthored, types.RelationCalls, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationImports, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationSplits, types.RelationUses:
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\t%s\t%s\t", sym.Label, file, strconv.Itoa(count))
		for i, l := range at {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(l))
		}
		lines = append(lines, b.String())
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	return file.ReplaceFile(dst, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// guardSourceFiles lists the workspace-relative files any indexed kind is derived from,
// minus what version control ignores.
func guardSourceFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil
		}
		if d.IsDir() {
			if p != root && (guardSkipDirs[d.Name()] || vcs.IsSecondaryCheckout(p)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || guardClasses(d.Name()) == "" {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return dropVCSIgnored(root, files), nil
}

// guardDirDigest hashes the names in dir that could change an indexed kind: its
// subdirectories and its files of an indexed class. Other files come and go (a rebuilt
// binary, an editor's swap file) without saying anything about the index.
func guardDirDigest(dir string) (uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	h := fnv.New64a()
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.IsDir():
			if guardSkipDirs[name] {
				continue
			}
			name += "/"
		case guardClasses(name) == "":
			continue
		}
		_, _ = h.Write([]byte(name)) // hash.Hash never returns an error
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64(), nil
}

// ReadGuardIndex reads the index for the workspace at root, and reports an error when
// there is none or it was written for another root.
func ReadGuardIndex(cacheDir, root string) (*GuardIndex, error) {
	return readGuardIndex(cacheDir, root, false)
}

// ReadGuardIndexCheckout reads only where the checkout stood when the index for the
// workspace at root was built, with ReadGuardIndex's errors.
func ReadGuardIndexCheckout(cacheDir, root string) (GuardCheckout, error) {
	x, err := readGuardIndex(cacheDir, root, true)
	if err != nil {
		return GuardCheckout{}, err
	}
	return x.built, nil
}

// GuardIndexHasSymbols reports whether the index for the workspace at root was built from a
// graph that held a symbol, with ReadGuardIndexCheckout's errors. An index without one
// cannot answer `magus refs`, whatever else it holds.
func GuardIndexHasSymbols(cacheDir, root string) (bool, error) {
	x, err := readGuardIndex(cacheDir, root, true)
	if err != nil {
		return false, err
	}
	return x.HasSymbols(), nil
}

// HasSymbols reports whether the graph the index was built from held a symbol.
func (x *GuardIndex) HasSymbols() bool { return x.symbolCount > 0 }

func readGuardIndex(cacheDir, root string, headerOnly bool) (*GuardIndex, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(GuardIndexPath(cacheDir))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &GuardIndex{refsPath: guardRefsPath(cacheDir), ids: map[string][]string{}, symbolIDs: map[string][]string{}, fresh: map[string]bool{}, examples: map[string]guardExample{}}
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	if !s.Scan() || s.Text() != guardIndexHeader {
		return nil, fmt.Errorf("knowledge: %s is not a guard index this magus reads", GuardIndexPath(cacheDir))
	}
	for s.Scan() {
		line := s.Text()
		tag, rest, _ := strings.Cut(line, " ")
		if headerOnly && len(tag) == 1 {
			break
		}
		switch tag {
		case "root":
			x.root = rest
		case "symbols-fresh":
			x.symbolsFresh = rest == "true"
		case "symbol-count":
			x.symbolCount, _ = strconv.Atoi(rest)
		case "revision":
			x.built.Revision = rest
		case "operation":
			x.built.Operation = rest
		case "f":
			fields := strings.SplitN(rest, " ", 4)
			if len(fields) != 4 {
				continue
			}
			mtime, _ := strconv.ParseInt(fields[1], 10, 64)
			size, _ := strconv.ParseInt(fields[2], 10, 64)
			x.files = append(x.files, guardFileStamp{rel: fields[3], classes: fields[0], mtime: mtime, size: size})
		case "d":
			digest, rel, ok := strings.Cut(rest, " ")
			if !ok {
				continue
			}
			v, err := strconv.ParseUint(digest, 16, 64)
			if err != nil {
				continue
			}
			x.dirs = append(x.dirs, guardDirStamp{rel: rel, digest: v})
		case "p":
			var e guardExample
			if err := json.Unmarshal([]byte(rest), &e); err != nil {
				return nil, err
			}
			x.examples[path.Dir(e.File)] = e
		case "y":
			name, id, ok := strings.Cut(rest, " ")
			if ok {
				x.symbolIDs[name] = append(x.symbolIDs[name], id)
			}
		case "i":
			kind, id, ok := strings.Cut(rest, " ")
			if ok {
				x.ids[kind] = append(x.ids[kind], id)
			}
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if !sameDir(x.root, absRoot) {
		return nil, fmt.Errorf("knowledge: the guard index was written for %s, not %s", x.root, absRoot)
	}
	return x, nil
}

// sameDir reports whether a and b name one directory, either spelled through a symlink.
func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// IDs are the ids of kind, sorted; for GuardSymbol, the symbol names.
func (x *GuardIndex) IDs(kind string) []string { return x.ids[kind] }

// SymbolIDs lists the ids of every symbol labelled name, sorted. More than one means the
// name is ambiguous and `magus refs` needs an id to pick a definition.
func (x *GuardIndex) SymbolIDs(name string) []string { return x.symbolIDs[name] }

// Has reports whether id is listed under kind.
func (x *GuardIndex) Has(kind, id string) bool {
	_, ok := slices.BinarySearch(x.ids[kind], id)
	return ok
}

// RefSites lists every file that defines or references a symbol named name, one entry per
// file, with its occurrence count and the first lines. Every symbol of that name counts,
// since a text search cannot tell them apart. Whether the answer is current is
// Fresh(GuardSymbol)'s to say. The refs file is read whole on the first call: a name lookup
// is one substring scan of it, cheaper than seeking, and the file is a few megabytes.
func (x *GuardIndex) RefSites(name string) ([]types.KnowledgeRefSite, error) {
	x.mu.Lock()
	if x.refs == nil && x.refsE == nil {
		x.refs, x.refsE = os.ReadFile(x.refsPath)
	}
	data, err := x.refs, x.refsE
	x.mu.Unlock()
	if err != nil {
		return nil, err
	}
	key := []byte(name + "\t")
	pos := 0
	if !bytes.HasPrefix(data, key) {
		i := bytes.Index(data, append([]byte{'\n'}, key...))
		if i < 0 {
			return nil, nil
		}
		pos = i + 1
	}
	byFile := map[string]*types.KnowledgeRefSite{}
	var order []string
	for pos < len(data) && bytes.HasPrefix(data[pos:], key) {
		end := bytes.IndexByte(data[pos:], '\n')
		if end < 0 {
			end = len(data) - pos
		}
		fields := strings.Split(string(data[pos+len(key):pos+end]), "\t")
		pos += end + 1
		if len(fields) != 3 {
			continue
		}
		count, _ := strconv.Atoi(fields[1])
		site := byFile[fields[0]]
		if site == nil {
			site = &types.KnowledgeRefSite{File: fields[0]}
			byFile[fields[0]] = site
			order = append(order, fields[0])
		}
		site.Count += count
		for _, l := range strings.Split(fields[2], ",") {
			if n, err := strconv.Atoi(l); err == nil {
				site.Lines = append(site.Lines, n)
			}
		}
	}
	out := make([]types.KnowledgeRefSite, 0, len(order))
	for _, f := range order {
		s := byFile[f]
		slices.Sort(s.Lines)
		out = append(out, *s)
	}
	return out, nil
}

// Stale says why the index cannot answer for the checkout, "" when it can: a history
// rewrite underway now or when it was built. Which shards a commit moved is the stamps'
// question (Fresh), so a commit touching no indexed file leaves the index current.
func (x *GuardIndex) Stale() string {
	x.staleOnce.Do(func() {
		x.stale = x.built.StaleAt(GuardCheckout{Operation: ReadGuardOperation(context.Background(), x.root)})
	})
	return x.stale
}

// Fresh reports whether the index still describes the checkout (see Stale) and kind's
// sources are unchanged since it was written. A diagnostic counts every stamp: its ids are
// compiled in, but its node links come from every source. It stats once per kind.
func (x *GuardIndex) Fresh(kind string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if v, ok := x.fresh[kind]; ok {
		return v
	}
	v := x.computeFresh(kind)
	x.fresh[kind] = v
	return v
}

func (x *GuardIndex) computeFresh(kind string) bool {
	if kind == GuardSymbol && !x.symbolsFresh {
		return false
	}
	// A file node comes from whichever index read the file, so every stamp counts for it.
	class := kindClass(kind)
	if class == 0 && kind != types.KindFile && kind != types.KindDiagnostic {
		return false
	}
	checks := make([]func() bool, 0, 1+len(x.dirs)+len(x.files))
	checks = append(checks, func() bool { return x.Stale() == "" })
	for _, d := range x.dirs {
		checks = append(checks, func() bool {
			digest, err := guardDirDigest(filepath.Join(x.root, filepath.FromSlash(d.rel)))
			return err == nil && digest == d.digest
		})
	}
	for _, f := range x.files {
		if class != 0 && strings.IndexByte(f.classes, class) < 0 {
			continue
		}
		checks = append(checks, func() bool {
			info, err := os.Lstat(filepath.Join(x.root, filepath.FromSlash(f.rel)))
			return err == nil && info.ModTime().UnixNano() == f.mtime && info.Size() == f.size
		})
	}
	return allHold(checks)
}

// allHold runs checks across a few goroutines, since each is a syscall that mostly waits,
// and stops early once one fails.
func allHold(checks []func() bool) bool {
	const workers = 8
	var failed atomic.Bool
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(checks) && !failed.Load(); i += workers {
				if !checks[i]() {
					failed.Store(true)
				}
			}
		}()
	}
	wg.Wait()
	return !failed.Load()
}

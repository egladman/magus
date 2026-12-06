package guard

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// buzzSpawnCalls are the host calls that start a process, each as module\member.
var buzzSpawnCalls = []string{`proc\exec`, `proc\shell`, `magus\cmd`, `vcs\cmd`, `os\execute`}

// buzzFsWriters are the fs members that create, change or remove a path, each with the
// positions of its destination arguments.
var buzzFsWriters = map[string][]int{
	"writeFileAtomic": {0}, "writeFile": {0}, "writeLines": {0}, "appendFile": {0},
	"mkdirAll": {0}, "removeAll": {0}, "remove": {0}, "chmod": {0}, "trimOldest": {0},
	"copyFile": {1}, "copyDir": {1}, "symlink": {1},
	"rename": {0, 1},
}

// programSpawn is one process a Buzz program starts: the call, as module\member, and the
// shell line it runs. Computed is set when the command or its arguments are computed at
// run time, and Line is then empty.
type programSpawn struct {
	call     string
	line     string
	computed bool
}

// programWrite is one destination an fs writer in a Buzz program names: the literal path
// as written, or computed when it is not a literal.
type programWrite struct {
	call     string
	dest     string
	computed bool
}

// programRead is what a Buzz program starts and writes, read from its parse.
type programRead struct {
	spawns []programSpawn
	writes []programWrite
}

// readBuzzProgram reads what program starts and writes from its parse. A call matches
// under whatever name the program imported its module by. A program that does not parse
// runs nothing, so it reads as starting and writing nothing.
func readBuzzProgram(program string) programRead {
	prog, err := buzz.ParseEmbedded(program)
	if err != nil {
		return programRead{}
	}
	r := newBuzzNames(prog)
	var out programRead
	for _, stmt := range prog.Stmts {
		ast.Inspect(stmt, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			module, member, ok := r.member(call.Callee)
			if !ok {
				return true
			}
			name := fmt.Sprintf(`%s\%s`, module, member)
			switch {
			case module == "fs":
				if at, ok := buzzFsWriters[member]; ok {
					out.writes = append(out.writes, r.writes(name, call, at)...)
				}
			case slices.Contains(buzzSpawnCalls, name):
				line, ok := r.spawnLine(name, call)
				out.spawns = append(out.spawns, programSpawn{call: name, line: line, computed: !ok})
			}
			return true
		})
	}
	return out
}

// buzzNames is how a program names the modules the guard reads and the constants it
// spells their arguments from.
type buzzNames struct {
	// modules maps a namespace a call is prefixed with to the module it names. Each read
	// module answers to its own name even unimported, so a missing import never hides a
	// call.
	modules map[string]string
	// flat maps an unprefixed member name to its module, from a flat or selective import.
	flat map[string]string
	// consts holds each name declared once with a value and never assigned again.
	consts map[string]ast.Node
}

func newBuzzNames(prog *ast.Program) buzzNames {
	r := buzzNames{modules: map[string]string{"fs": "fs"}, flat: map[string]string{}, consts: map[string]ast.Node{}}
	for _, call := range buzzSpawnCalls {
		module, _, _ := strings.Cut(call, `\`)
		r.modules[module] = module
	}
	declared := map[string]int{}
	assigned := map[string]bool{}
	for _, stmt := range prog.Stmts {
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.ImportStmt:
				r.bindImport(s)
			case *ast.DeclStmt:
				declared[s.Name]++
				r.consts[s.Name] = s.Value
			case *ast.AssignStmt:
				if id, ok := s.Target.(*ast.IdentExpr); ok {
					assigned[id.Name] = true
				}
			}
			return true
		})
	}
	for name := range r.consts {
		if declared[name] != 1 || assigned[name] {
			delete(r.consts, name)
		}
	}
	return r
}

func (r buzzNames) bindImport(s *ast.ImportStmt) {
	module := path.Base(s.Path)
	if _, read := r.modules[module]; !read {
		return
	}
	switch {
	case len(s.Only) > 0:
		for _, name := range s.Only {
			r.flat[name] = module
		}
	case s.Alias == "_":
		for _, member := range buzzMembers(module) {
			r.flat[member] = module
		}
	case s.Alias != "":
		r.modules[s.Alias] = module
	}
}

// buzzMembers are the members of module the guard reads.
func buzzMembers(module string) []string {
	var members []string
	if module != "fs" {
		for _, call := range buzzSpawnCalls {
			if owner, member, _ := strings.Cut(call, `\`); owner == module {
				members = append(members, member)
			}
		}
		return members
	}
	for m := range buzzFsWriters {
		members = append(members, m)
	}
	return members
}

// member names the module and member callee calls, when it is one the guard reads.
func (r buzzNames) member(callee ast.Node) (module, member string, ok bool) {
	switch c := callee.(type) {
	case *ast.MemberExpr:
		id, isIdent := c.Object.(*ast.IdentExpr)
		if !c.Namespaced || !isIdent {
			return "", "", false
		}
		module, ok = r.modules[id.Name]
		return module, c.Name, ok
	case *ast.IdentExpr:
		module, ok = r.flat[c.Name]
		return module, c.Name, ok
	}
	return "", "", false
}

// constDepth bounds how many constants one literal is followed through.
const constDepth = 8

// literal is n's value when it is a string literal, or a constant holding one.
func (r buzzNames) literal(n ast.Node) (string, bool) {
	for range constDepth {
		switch v := n.(type) {
		case *ast.StringLit:
			return v.Val, true
		case *ast.IdentExpr:
			next, ok := r.consts[v.Name]
			if !ok {
				return "", false
			}
			n = next
		default:
			return "", false
		}
	}
	return "", false
}

// literals is n's values when it is a list of string literals, or a constant holding one.
func (r buzzNames) literals(n ast.Node) ([]string, bool) {
	for range constDepth {
		switch v := n.(type) {
		case *ast.ListExpr:
			out := make([]string, 0, len(v.Items))
			for _, item := range v.Items {
				s, ok := r.literal(item)
				if !ok {
					return nil, false
				}
				out = append(out, s)
			}
			return out, true
		case *ast.IdentExpr:
			next, ok := r.consts[v.Name]
			if !ok {
				return nil, false
			}
			n = next
		default:
			return nil, false
		}
	}
	return nil, false
}

// argv is the argument list call passes: the argument labeled args, else the positional
// one at index. A call that passes neither passes no arguments.
func (r buzzNames) argv(call *ast.CallExpr, index int) ([]string, bool) {
	for i, a := range call.Args {
		if label(call, i) == "args" {
			return r.literals(a)
		}
	}
	if index < len(call.Args) && label(call, index) == "" {
		return r.literals(call.Args[index])
	}
	return nil, true
}

func label(call *ast.CallExpr, i int) string {
	if i < len(call.ArgNames) {
		return call.ArgNames[i]
	}
	return ""
}

// spawnLine is the shell line call starts: proc\shell's line, or the argv of proc\exec,
// magus\cmd, vcs\cmd or os\execute quoted into one. vcs\cmd picks its backend at run
// time and is read as git, the backend whose verbs the rules know.
func (r buzzNames) spawnLine(name string, call *ast.CallExpr) (string, bool) {
	if len(call.Args) == 0 {
		return "", false
	}
	var argv []string
	switch name {
	case `proc\shell`:
		return r.literal(call.Args[0])
	case `proc\exec`, `magus\cmd`:
		first, ok := r.literal(call.Args[0])
		if !ok {
			return "", false
		}
		words, ok := r.argv(call, 1)
		if !ok {
			return "", false
		}
		argv = append([]string{first}, words...)
		if name == `magus\cmd` {
			argv = append([]string{"magus"}, argv...)
		}
	case `vcs\cmd`:
		words, ok := r.argv(call, 0)
		if !ok {
			return "", false
		}
		argv = append([]string{"git"}, words...)
	default:
		words, ok := r.literals(call.Args[0])
		if !ok || len(words) == 0 {
			return "", false
		}
		argv = words
	}
	return quoteArgv(argv)
}

// writes are the destinations an fs writer names at the argument positions at.
func (r buzzNames) writes(name string, call *ast.CallExpr, at []int) []programWrite {
	out := make([]programWrite, 0, len(at))
	for _, i := range at {
		w := programWrite{call: name}
		if i < len(call.Args) {
			w.dest, _ = r.literal(call.Args[i])
		}
		w.computed = w.dest == ""
		out = append(out, w)
	}
	return out
}

// reviewedScript reports whether file is tracked and unchanged in its checkout, so the
// diff that committed it is where it was reviewed. A file no checkout tracks, one with
// uncommitted changes, or one the checkout cannot answer for, is not.
func reviewedScript(ctx context.Context, file string) bool {
	dir, name := filepath.Split(file)
	res, err := vcs.Resolve(ctx, dir, "", types.VCSOptions{})
	if err != nil || res.VCS == nil {
		return false
	}
	tracked, err := res.VCS.TrackedFiles(ctx, dir, []string{name})
	if err != nil || len(tracked) == 0 {
		return false
	}
	dirty, err := res.VCS.Dirty(ctx, dir, []string{name})
	return err == nil && !dirty
}

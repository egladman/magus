package buzz

import (
	"fmt"
	"io/fs"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// SourceFile pairs a parsed program with the path used for diagnostics.
type SourceFile struct {
	Path    string
	Program *ast.Program
}

// ParseFiles reads and parses concurrently, returning files or the first error
// in input order. Both fsys and parse must allow concurrent calls. Parsing
// neither resolves imports nor runs a VM.
func ParseFiles(fsys fs.FS, names []string, parse func(string) (*ast.Program, error)) ([]SourceFile, error) {
	if parse == nil {
		return nil, fmt.Errorf("missing parser")
	}
	files := make([]SourceFile, len(names))
	errs := make([]error, len(names))
	read := func(i int) {
		name := names[i]
		src, err := fs.ReadFile(fsys, name)
		if err != nil {
			errs[i] = err
			return
		}
		prog, err := parse(string(src))
		if err != nil {
			errs[i] = fmt.Errorf("%s: %w", name, err)
			return
		}
		files[i] = SourceFile{Path: name, Program: prog}
	}
	workers := min(len(names), 8, 2*runtime.GOMAXPROCS(0))
	if workers <= 1 {
		for i := range names {
			read(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		work := func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(names) {
					return
				}
				read(i)
			}
		}
		for i := 1; i < workers; i++ {
			wg.Go(work)
		}
		work()
		wg.Wait()
	}
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

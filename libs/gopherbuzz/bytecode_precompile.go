package buzz

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
)

// Precompile compiles code and every source module it imports into the
// session's bytecode store. It runs none of them and calls no native. A later
// Exec in a session set up the same way finds each chunk. This session cannot
// run a program afterwards: a placeholder stands for each global.
func (s *Session) Precompile(ctx context.Context, code string) error {
	if s.bytecodeStore == nil {
		return errors.New("buzz: precompile: the session has no bytecode store")
	}
	if s.repl || s.lineCover != nil {
		return errors.New("buzz: precompile: a REPL or a coverage session stores no chunk")
	}
	s.precompiling, s.precompiled = true, true
	defer func() { s.precompiling = false }()
	s.ownNamespace = s.declaredNamespace(code)
	_, err := s.exec(ctx, code)
	return err
}

// precompileChunk is execCached with the run left out.
func (s *Session) precompileChunk(ctx context.Context, code string, compiled func() error) ([]string, error) {
	s.importFrames = append(s.importFrames, bytecodeFrame{})
	chunk, err := s.compileShared(ctx, code)
	frame := s.importFrames[len(s.importFrames)-1]
	s.importFrames = s.importFrames[:len(s.importFrames)-1]
	if err != nil {
		// declareObjectTypes tolerates this failure, and a run then looks the key
		// up. The marker tells a read-only store the absence is expected.
		_ = s.bytecodeStore.Store(s.bytecodeKey(code), uncompiledChunk)
		return nil, err
	}
	if err := compiled(); err != nil {
		return nil, err
	}
	if err := s.saveCachedChunk(code, frame, chunk); err != nil {
		return nil, fmt.Errorf("buzz: precompile: %w", err)
	}
	s.declareChunk(code, chunk)
	s.lastClosure = importClosure(frame.imports)
	return s.noteChunk(chunk), nil
}

// typePlaceholder is bound where a run would bind an object definition. Buzz
// source cannot spell a NUL in a string, so no program's own value equals it.
const typePlaceholder = "\x00buzz: precompiled object"

// isObjectDef reports whether v is an object definition, or stands for one in
// a precompile.
func (s *Session) isObjectDef(v vmpackage.Value) bool {
	if v.IsObjectDef() {
		return true
	}
	return s.precompiling && v.IsString() && v.AsString() == typePlaceholder
}

// declareChunk binds a placeholder under every global a run of chunk would
// define. An object's placeholder is distinct: the compiler asks whether a
// name holds an object definition.
func (s *Session) declareChunk(code string, chunk *vmpackage.Chunk) {
	objects := map[string]bool{}
	if prog, err := s.parse(code); err == nil {
		for _, stmt := range prog.Stmts {
			if d, ok := stmt.(*ast.ObjectDecl); ok {
				objects[d.Name] = true
			}
		}
	}
	placeholder := func(name string) vmpackage.Value {
		if objects[name] {
			return vmpackage.StringValue(typePlaceholder)
		}
		return vmpackage.Null
	}
	qualified := entryQualifiedIn(chunk)
	for name := range qualified {
		s.env.Define(entryKeyPrefix+name, placeholder(name))
	}
	for _, names := range [][]string{chunk.Exports, chunk.Private} {
		for _, name := range names {
			if !qualified[name] {
				s.env.Define(name, placeholder(name))
			}
		}
	}
}

// uncompiledChunk is stored under the key of a source that did not compile.
var uncompiledChunk = []byte("BZGX")

const precompiledFormatFile = "FORMAT"

// BytecodeFormat names the chunk encoding this gopherbuzz reads and writes.
// Chunks written under another name are never decoded.
func BytecodeFormat() string {
	return fmt.Sprintf("gopherbuzz bytecode %d record %d", vmpackage.BytecodeVersion, bytecodeRecordVersion)
}

// ErrBytecodeFormat reports precompiled chunks written by a gopherbuzz with
// another BytecodeFormat.
var ErrBytecodeFormat = errors.New("buzz: precompiled chunks are in another bytecode format")

// ErrReadOnlyStore is what a PrecompiledStore answers every Store with.
var ErrReadOnlyStore = errors.New("buzz: the precompiled store is read-only")

// CreatePrecompiledDir stamps dir with BytecodeFormat and returns the store a
// Precompile writes it through. It removes nothing already in dir.
func CreatePrecompiledDir(dir string) (*DiskBytecodeStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("buzz: precompiled chunks: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, precompiledFormatFile), []byte(BytecodeFormat()+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("buzz: precompiled chunks: %w", err)
	}
	return NewDiskBytecodeStore(dir), nil
}

// PrecompiledStore is a read-only BytecodeStore over a directory a Precompile
// filled, such as an embedded file system. The build promised a chunk for every source a
// run looks up. A missing chunk, or one that does not decode, is reported to
// miss before the session compiles that source.
type PrecompiledStore struct {
	fsys fs.FS
	miss func(key string, err error)
}

// OpenPrecompiledStore reads the chunks under fsys. The error wraps
// ErrBytecodeFormat when another bytecode format wrote them. A nil miss is
// refused.
func OpenPrecompiledStore(fsys fs.FS, miss func(key string, err error)) (*PrecompiledStore, error) {
	if miss == nil {
		return nil, errors.New("buzz: precompiled chunks: nothing would hear of a missing chunk")
	}
	stamp, err := fs.ReadFile(fsys, precompiledFormatFile)
	if err != nil {
		return nil, fmt.Errorf("buzz: precompiled chunks: %w", err)
	}
	if got := strings.TrimSpace(string(stamp)); got != BytecodeFormat() {
		return nil, fmt.Errorf("%w: they are %q, and this is %q", ErrBytecodeFormat, got, BytecodeFormat())
	}
	return &PrecompiledStore{fsys: fsys, miss: miss}, nil
}

func (p *PrecompiledStore) Load(key string) ([]byte, error) {
	blob, err := fs.ReadFile(p.fsys, key)
	if err != nil {
		p.miss(key, err)
		return nil, err
	}
	if bytes.Equal(blob, uncompiledChunk) {
		return nil, &fs.PathError{Op: "load", Path: key, Err: fs.ErrNotExist}
	}
	return blob, nil
}

func (p *PrecompiledStore) Store(string, []byte) error { return ErrReadOnlyStore }

// Unusable implements UnusableChunkReporter.
func (p *PrecompiledStore) Unusable(key string, err error) { p.miss(key, err) }

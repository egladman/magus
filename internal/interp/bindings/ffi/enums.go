package ffi

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"weak"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// EnumCases hands a generated encoder the case a session's own enum definition
// interned for a Go value, so a field the magus declarations type as an enum crosses
// as that case. A case compares by identity, so a str in its place equals no case a
// magusfile names and has no .value.
type EnumCases interface {
	// Case returns the case of enum whose value is value, and null for an empty
	// value. It panics on any other value outside the enum: a Go value the
	// declaration does not list is a bug on the Go side, and the VM reports the
	// panic as an internal error.
	Case(enum, value string) vm.Value
	// Instance returns an instance of the module's object, fields in declaration order
	// and named by names. A mirror that declares methods crosses as one, since a map has
	// no methods to dispatch. It panics when the module declares no such object.
	Instance(object string, names []string, fields []vm.Value) vm.Value
}

// SessionEnums resolves cases through sess from the enums the module imported as
// module declares; a boundary type's mirror is bundled into the module that returns
// it. It reads each enum the first time an encoder asks for it. Build one per
// session: the cases belong to that session's definitions. ctx bounds the reads,
// past the cancellation of the call that built it.
func SessionEnums(ctx context.Context, sess *buzz.Session, module string) *sessionEnums {
	return &sessionEnums{
		// An encoder builds one call's arguments over several constructor calls.
		ctx:    vm.WithBuiltResults(context.WithoutCancel(ctx)),
		sess:   sess,
		module: module,
		cases:  map[string]map[string]vm.Value{},
	}
}

// EnumBacking writes each enum field as its backing str. It is only for a value Go
// decodes back by value and no Buzz code compares, such as a spell handle magus.project
// re-reads; a value Buzz code reads takes SessionEnums.
var EnumBacking EnumCases = enumBacking{}

type enumBacking struct{}

func (enumBacking) Case(_, value string) vm.Value { return vm.StringValue(value) }

// Instance writes the fields as a map: a value Go decodes back by value calls no method.
func (enumBacking) Instance(_ string, names []string, fields []vm.Value) vm.Value {
	m := vm.NewMap()
	for i, name := range names {
		m.MapSet(name, fields[i])
	}
	return m
}

// compileLocks holds a mutex per session that sessionEnums compiles into. A
// Session compiles for one goroutine at a time, and a guard rule's session
// judges calls that run at once. An entry goes when its session is collected.
var compileLocks sync.Map // weak.Pointer[buzz.Session] -> *sync.Mutex

// compiling runs f holding sess's entry in compileLocks.
func compiling(sess *buzz.Session, f func() error) error {
	key := weak.Make(sess)
	v, loaded := compileLocks.LoadOrStore(key, new(sync.Mutex))
	if !loaded {
		runtime.AddCleanup(sess, func(k weak.Pointer[buzz.Session]) { compileLocks.Delete(k) }, key)
	}
	mu, _ := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	return f()
}

type sessionEnums struct {
	ctx    context.Context //nolint:containedctx // class b: EnumCases is called by 420 generated encoder sites with no ctx; no benchmark or optimization: comment (29d8b3deb)
	sess   *buzz.Session
	module string

	mu    sync.Mutex
	cases map[string]map[string]vm.Value
	defs  map[string]vm.Value
}

// Instance builds the object through a constructor function declared in the session:
// a module's object type is not a value a host can reach (`image\Digest` reads null),
// but a literal of it is.
func (s *sessionEnums) Instance(object string, names []string, fields []vm.Value) vm.Value {
	s.mu.Lock()
	ctor, ok := s.defs[object]
	s.mu.Unlock()
	if !ok {
		params := make([]string, len(names))
		inits := make([]string, len(names))
		for i, name := range names {
			params[i] = fmt.Sprintf("f%d: any", i)
			// Match buzzgen.FieldName when a member like Session.until needs a free identifier.
			if buzz.IsReservedIdent(name) || token.IsKeyword(name) {
				name = fmt.Sprintf("@%q", name)
			}
			inits[i] = fmt.Sprintf("%s = f%d", name, i)
		}
		fn := "__object_" + strings.ReplaceAll(object, `\`, "_")
		decl := fmt.Sprintf("import %q; fun %s(%s) > any { return %s{ %s }; }",
			s.importPath(object), fn, strings.Join(params, ", "), s.qualify(object), strings.Join(inits, ", "))
		err := compiling(s.sess, func() error {
			if _, err := s.sess.Eval(s.ctx, decl); err != nil {
				return err
			}
			ctor = s.sess.GetGlobal(fn)
			return nil
		})
		if err != nil {
			panic(fmt.Sprintf("declaring %s's constructor: %v", s.qualify(object), err))
		}
		s.mu.Lock()
		if s.defs == nil {
			s.defs = map[string]vm.Value{}
		}
		s.defs[object] = ctor
		s.mu.Unlock()
	}
	inst, err := s.sess.CallValue(s.ctx, ctor, fields)
	if err != nil {
		panic(fmt.Sprintf("%s: %v", s.qualify(object), err))
	}
	return inst
}

func (s *sessionEnums) Case(enum, value string) vm.Value {
	if value == "" {
		return vm.Null
	}
	s.mu.Lock()
	cases, ok := s.cases[enum]
	s.mu.Unlock()
	if !ok {
		err := compiling(s.sess, func() error {
			var err error
			cases, err = s.read(enum)
			return err
		})
		if err != nil {
			panic(fmt.Sprintf("reading %s: %v", s.qualify(enum), err))
		}
		s.mu.Lock()
		s.cases[enum] = cases
		s.mu.Unlock()
	}
	c, ok := cases[value]
	if !ok {
		panic(fmt.Sprintf("%q is not a case value of %s", value, s.qualify(enum)))
	}
	return c
}

// qualify spells enum as a call site does: Buzz binds a slash-path import under its
// last segment. A nested namespace's enum comes qualified.
func (s *sessionEnums) qualify(enum string) string {
	if strings.Contains(enum, `\`) {
		return enum
	}
	return fmt.Sprintf(`%s\%s`, s.module[strings.LastIndex(s.module, "/")+1:], enum)
}

// importPath is the module the expression qualify spells is read from.
func (s *sessionEnums) importPath(enum string) string {
	if i := strings.LastIndex(enum, `\`); i >= 0 {
		return strings.ReplaceAll(enum[:i], `\`, "/")
	}
	return s.module
}

// definition is the enum's definition on the module value the session registered.
// An import puts it there, so a session that has not imported the module yet imports
// it here, compiling once; every later read, and every session that imported it
// already, compiles nothing.
func (s *sessionEnums) definition(enum string) (vm.Value, error) {
	if mod, ok := s.sess.NativeModule(s.module); ok {
		if def, found := mod.MapGet(enum); found {
			return def, nil
		}
	}
	return s.value("def", enum, s.qualify(enum))
}

// read takes the enum's cases from its definition: the cases a Buzz `Enum.case` in
// the session evaluates to.
func (s *sessionEnums) read(enum string) (map[string]vm.Value, error) {
	def, err := s.definition(enum)
	if err != nil {
		return nil, err
	}
	cases, ok := def.EnumCases()
	if !ok {
		return nil, fmt.Errorf("it is a %s, not an enum", def.Kind())
	}
	out := make(map[string]vm.Value, len(cases))
	for _, c := range cases {
		backing, _ := c.EnumValue()
		if !backing.IsString() {
			return nil, fmt.Errorf("case %s is not str-backed", describeCase(c))
		}
		out[backing.AsString()] = c
	}
	return out, nil
}

// value evaluates expr after importing the module and returns what it is. It goes
// through a function because a strict session, the kind `magus buzz` runs a script in,
// rejects a top-level return. Redeclaring the function for a second reader of the same
// session replaces the first, which is what the same expression asks for.
func (s *sessionEnums) value(part, enum, expr string) (vm.Value, error) {
	name := fmt.Sprintf("__enum_%s_%s", part, strings.ReplaceAll(enum, `\`, "_"))
	decl := fmt.Sprintf("import %q; fun %s() > any { return %s; }", s.importPath(enum), name, expr)
	if _, err := s.sess.Eval(s.ctx, decl); err != nil {
		return vm.Null, err
	}
	return s.sess.CallValue(s.ctx, s.sess.GetGlobal(name), nil)
}

func describeCase(v vm.Value) string {
	enum, name, _ := v.EnumCase()
	return fmt.Sprintf("%s.%s", enum, name)
}

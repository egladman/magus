package buzzgen

import (
	"os"
	"path/filepath"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/stretchr/testify/suite"
)

type InterfacesSuite struct{ lowering }

func TestInterfaces(t *testing.T) { suite.Run(t, new(InterfacesSuite)) }

const repositorySource = `package probe

import (
	"errors"
	"strconv"
)

type Repository interface {
	Put(id string, name string)
	Get(id string) (string, error)
	Find(id string) (string, bool)
	Count(min int) (int, bool, error)
}

type Mem struct{ names map[string]string }

func (m *Mem) Put(id string, name string) { m.names[id] = name }

func (m *Mem) Get(id string) (string, error) {
	name, ok := m.names[id]
	if !ok {
		return "", errors.New("no " + id)
	}
	return name, nil
}

func (m *Mem) Find(id string) (string, bool) {
	name, ok := m.names[id]
	return name, ok
}

func (m *Mem) Count(min int) (int, bool, error) {
	if min < 0 {
		return 0, false, errors.New("negative")
	}
	return len(m.names), len(m.names) >= min, nil
}

type Book struct{ repo Repository }

func NewBook(repo Repository) *Book { return &Book{repo: repo} }

func (b *Book) Add(id, name string) { b.repo.Put(id, name) }

func (b *Book) Name(id string) string {
	name, err := b.repo.Get(id)
	if err != nil {
		return err.Error()
	}
	return name
}

func (b *Book) Size(min int) string {
	n, enough, err := b.repo.Count(min)
	if err != nil {
		return err.Error()
	}
	if !enough {
		return "few"
	}
	return strconv.Itoa(n)
}

func Probe() string {
	mem := &Mem{names: map[string]string{}}
	b := NewBook(mem)
	b.Add("a1", "Ada")
	b.Add("a2", "Alan")
	out := b.Name("a1") + " " + b.Name("zz") + " " + strconv.Itoa(len(mem.names))
	if name, ok := b.repo.Find("a2"); ok {
		out += " " + name
	}
	return out + " " + b.Size(2) + " " + b.Size(3) + " " + b.Size(-1)
}
`

func (s *InterfacesSuite) TestFieldHeldPointerImplementerAgrees() {
	s.agree(repositorySource)
}

func (s *InterfacesSuite) TestInterfaceLowersToProtocolWithDeclaredConformance() {
	src := s.generate(map[string]string{"probe/probe.go": repositorySource}, "probe")["probe"].Source
	s.Contains(src, "export protocol Repository {\n")
	s.Contains(src, "    fun Get(id: str) > str !> any;\n")
	s.Contains(src, "    fun Count(min: int) > obj{ r0: int, r1: bool } !> any;\n")
	s.Contains(src, "export object<Repository> Mem {\n")
	s.Contains(src, "    repo: Repository? = null,\n")
}

func (s *InterfacesSuite) TestPointerReceiverInterfaceCallAgrees() {
	s.agree(`package probe

type Renamer interface{ Name() string }

type Person struct{ name string }

func (p *Person) Name() string { return p.name }

func Probe() string {
	var r Renamer = &Person{name: "Ada"}
	return r.Name()
}
`)
}

func (s *InterfacesSuite) TestTwoImplementersInASliceAgree() {
	s.agree(`package probe

import "strconv"

type Shape interface {
	Area() int
	Name() string
}

type Rect struct{ w, h int }

func (r *Rect) Area() int    { return r.w * r.h }
func (r *Rect) Name() string { return "rect" }

type Square struct{ side int }

func (q *Square) Area() int    { return q.side * q.side }
func (q *Square) Name() string { return "square" }

func Bigger(a, b Shape) Shape {
	if a.Area() >= b.Area() {
		return a
	}
	return b
}

func Probe() string {
	shapes := []Shape{}
	shapes = append(shapes, &Rect{w: 2, h: 3})
	shapes = append(shapes, &Square{side: 2})
	total := 0
	for _, s := range shapes {
		total += s.Area()
	}
	return Bigger(shapes[1], shapes[0]).Name() + " " + strconv.Itoa(total)
}
`)
}

func (s *InterfacesSuite) TestMutationThroughInterfaceIsSeenByTheOriginal() {
	s.agree(`package probe

import "strconv"

type Counter interface{ Bump(by int) }

type Tally struct{ n int }

func (t *Tally) Bump(by int) { t.n += by }

func bumpTwice(c Counter) {
	c.Bump(1)
	c.Bump(2)
}

func Probe() string {
	t := &Tally{}
	bumpTwice(t)
	return strconv.Itoa(t.n)
}
`)
}

func (s *InterfacesSuite) TestCrossPackageImplementerOfSameNamedInterfacesAgrees() {
	s.agreeAcross(map[string]string{
		"app/app.go": `package app

type Repository interface{ Name(id int) string }

type Service struct{ repo Repository }

func New(repo Repository) *Service { return &Service{repo: repo} }

func (s *Service) Hello(id int) string { return "hello " + s.repo.Name(id) }
`,
		"store/store.go": `package store

type Repository interface{ Size() int }

type Names struct{ List []string }

func (n *Names) Name(id int) string { return n.List[id] }

func (n *Names) Size() int { return len(n.List) }
`,
		"probe/probe.go": `package probe

import (
	"strconv"

	"example.com/m/app"
	"example.com/m/store"
)

func Probe() string {
	names := &store.Names{List: []string{"Ada", "Alan"}}
	svc := app.New(names)
	var r store.Repository = names
	return svc.Hello(1) + " " + strconv.Itoa(r.Size())
}
`,
	}, "probe", "app", "store")
}

func (s *InterfacesSuite) TestNilInterfaceCallStopsBoth() {
	src := `package probe

type Namer interface{ Name() string }

type Holder struct{ n Namer }

func Probe() string {
	h := &Holder{}
	return h.n.Name()
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	out, err := s.goRun(map[string]string{"probe/probe.go": src})
	s.Require().Error(err)
	s.Contains(out, "nil pointer dereference")
	s.Error(s.runErr(modules, probeDriver))
}

// Go evaluates the arguments of a call through a nil interface before it
// panics, so their side effects happen first.
func (s *InterfacesSuite) TestNilInterfaceCallEvaluatesArgumentsFirst() {
	src := `package probe

type Taker interface{ Take(n int) string }

type Holder struct{ t Taker }

type Trace struct{ Lines string }

func NewTrace() *Trace { return &Trace{} }

func (t *Trace) arg(n int) int {
	t.Lines += "arg;"
	return n
}

func Probe(t *Trace) string {
	h := &Holder{}
	t.Lines += "before;"
	return h.t.Take(t.arg(1))
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	main := "package main\n\nimport (\n\t\"os\"\n\n\t\"example.com/m/probe\"\n)\n\n" +
		"func main() {\n\tt := probe.NewTrace()\n\tdefer func() {\n\t\tif recover() != nil {\n\t\t\tos.Stdout.WriteString(t.Lines)\n\t\t}\n\t}()\n\tprobe.Probe(t)\n}\n"
	want, err := s.goRun(map[string]string{"probe/probe.go": src, "main.go": main})
	s.Require().NoError(err, "%s", want)
	s.Equal("before;arg;", want)

	sess := s.session(modules)
	driver := "import \"probe/gen/probe\";\nexport final trace = probe\\NewTrace();\nexport final got = probe\\Probe(trace);\n"
	s.Require().Error(sess.Exec(s.T().Context(), driver))
	s.Require().NoError(sess.Exec(s.T().Context(), "export final lines = trace!.lines;\n"))
	s.Equal(want, sess.Exports()["lines"].String(), "%s", modules["probe"].Source)
}

func (s *InterfacesSuite) TestInterfaceCallWithActingArgumentsAgrees() {
	s.agree(`package probe

import (
	"errors"
	"strconv"
)

type Store interface {
	Put(key string, n int)
	Sum(a, b int) int
	Check(n int) (string, error)
}

type Mem struct{ total int }

func (m *Mem) Put(key string, n int) { m.total += n }

func (m *Mem) Sum(a, b int) int { return a + b + m.total }

func (m *Mem) Check(n int) (string, error) {
	if n < 0 {
		return "", errors.New("negative")
	}
	return strconv.Itoa(n), nil
}

type Trace struct{ lines string }

func (t *Trace) at(n int) int {
	t.lines += strconv.Itoa(n) + ";"
	return n
}

func check(s Store, t *Trace, n int) string {
	got, err := s.Check(t.at(n))
	if err != nil {
		return err.Error()
	}
	return got
}

func Probe() string {
	t := &Trace{}
	var s Store = &Mem{}
	s.Put(strconv.Itoa(t.at(1)), t.at(2))
	sum := s.Sum(t.at(3), t.at(4))
	return strconv.Itoa(sum) + " " + check(s, t, 5) + " " + check(s, t, -6) + " " + t.lines
}
`)
}

// runErr is run for a driver expected to stop: it returns how it ended.
func (s *InterfacesSuite) runErr(modules map[string]Module, driver string) error {
	return s.session(modules).Exec(s.T().Context(), driver)
}

// session writes modules to a folder and opens a session that imports them.
func (s *InterfacesSuite) session(modules map[string]Module) *buzz.Session {
	dir := s.T().TempDir()
	for _, m := range modules {
		path := filepath.Join(dir, m.Path+".buzz")
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(m.Source), 0o644))
	}
	sess := buzz.NewSession(s.T().Context())
	s.T().Cleanup(func() { s.Require().NoError(sess.Close()) })
	buzzstd.Register(sess)
	sess.SetIncludeDirs([]string{dir})
	return sess
}

func (s *InterfacesSuite) TestEmbeddedInterfaceRefuses() {
	s.refuses(`type Shape interface{ Area() int }
type Solid interface {
	Shape
	Volume() int
}`, gapInterfaceType, "interface Solid embeds")
}

func (s *InterfacesSuite) TestValueReceiverInterfaceCallRefuses() {
	s.refuses(`type Greeter interface { Greet() string }
type Person struct { name string }
func (p Person) Greet() string { return p.name }
func Probe() string {
	var g Greeter = Person{name: "Ada"}
	return g.Greet()
}`, gapInterfaceType, "interface Greeter: a example.com/m/p.Person implements it by value")
}

func (s *InterfacesSuite) TestTypedNilInterfaceCallRefuses() {
	s.refuses(`type Coder interface { Code() string }
type Fault struct {}
func (f *Fault) Code() string {
	if f == nil { return "nil" }
	return "fault"
}
func Probe() string {
	var c Coder = (*Fault)(nil)
	return c.Code()
}`, gapInterfaceType, "interface Coder: a *Fault that may be nil makes a non-nil Coder holding a nil pointer")
}

func (s *InterfacesSuite) TestReassignedLocalPointerRefusesAsTypedNil() {
	s.refuses(`type Coder interface { Code() string }
type Fault struct {}
func (f *Fault) Code() string { return "fault" }
func Probe(skip bool) string {
	f := &Fault{}
	if skip { f = nil }
	var c Coder = f
	return c.Code()
}`, gapInterfaceType, "a *Fault that may be nil")
}

func (s *InterfacesSuite) TestLibraryValueToLibraryInterfaceRefusesAsTheInterfacesPackage() {
	s.refuses(`import (
	"bytes"
	"io"
)

func Sink() io.Writer { return &bytes.Buffer{} }`, libraryGap("io"), "io.Writer")
}

func (s *InterfacesSuite) TestLibraryInterfaceToLibraryInterfaceRefusesAsTheSourcesPackage() {
	s.refuses(`import (
	"io"
	"net/http"
)

func Body(w http.ResponseWriter) io.Writer { return w }`, libraryGap("net/http"), "net/http.ResponseWriter")
}

func (s *InterfacesSuite) TestLibraryInterfaceComparisonRefusesAsItsPackage() {
	s.refuses(`import "io"

func Has(w io.Writer) bool { return w != nil }`, libraryGap("io"), "io.Writer")
}

func (s *InterfacesSuite) TestNonStructImplementerRefusesAsNamedMethods() {
	s.refuses(`type Namer interface { Name() string }
type Names []string
func (n Names) Name() string { return n[0] }
func First() Namer { return Names{"Ada"} }`, gapNamedMethods, "Names implements it with methods on a non-struct type")
}

func (s *InterfacesSuite) TestNilComparisonRefuses() {
	s.refuses(`type Coder interface { Code() string }
func Has(c Coder) bool { return c != nil }`, gapInterfaceType, "interface example.com/m/p.Coder: comparing one is not lowered")
}

func (s *InterfacesSuite) TestTypeSwitchRefuses() {
	s.refuses(`type Coder interface { Code() string }
type Fault struct {}
func (f *Fault) Code() string { return "fault" }
func Kind(c Coder) string {
	switch c.(type) {
	case *Fault:
		return "fault"
	}
	return "other"
}`, gapInterfaceType, "a type switch on one is not lowered")
}

func (s *InterfacesSuite) TestTypeAssertionRefuses() {
	s.refuses(`type Coder interface { Code() string }
type Fault struct {}
func (f *Fault) Code() string { return "fault" }
func IsFault(c Coder) bool {
	_, ok := c.(*Fault)
	return ok
}`, gapInterfaceType, "a type assertion on one is not lowered")
}

func (s *InterfacesSuite) TestLiteralOfInterfaceElementsAgrees() {
	s.agree(`package probe

type Shape interface{ Name() string }

type Rect struct{}

func (r *Rect) Name() string { return "rect" }

type Square struct{}

func (q *Square) Name() string { return "square" }

func Probe() string {
	shapes := []Shape{&Rect{}, &Square{}}
	byKey := map[string]Shape{"a": &Square{}, "b": &Rect{}}
	out := ""
	for _, s := range shapes {
		out += s.Name() + " "
	}
	return out + byKey["a"].Name() + " " + byKey["b"].Name()
}
`)
}

func (s *InterfacesSuite) TestMethodValueRefuses() {
	s.refuses(`type Coder interface { Code() string }
func Later(c Coder) func() string { return c.Code }`, gapInterfaceType, "method value Code is not lowered")
}

func (s *InterfacesSuite) TestInterfaceToInterfaceRefuses() {
	s.refuses(`type Coder interface { Code() string }
type Namer interface { Code() string }
func Rename(c Coder) Namer { return c }`, gapInterfaceType, "interface Namer: converting a example.com/m/p.Coder to it")
}

func (s *InterfacesSuite) TestPromotedMethodImplementerRefuses() {
	s.refuses(`type Coder interface { Code() string }
type Base struct {}
func (b *Base) Code() string { return "base" }
type Fault struct { Base }
func Wrap() Coder { return &Fault{} }`, gapInterfaceType, "*Fault gets Code from an embedded field")
}

func (s *InterfacesSuite) TestConformanceThatWouldCycleRefuses() {
	modules := s.generate(map[string]string{
		"store/store.go": `package store

type Names struct{}

func (n *Names) Name() string { return "Ada" }
`,
		"app/app.go": `package app

import "example.com/m/store"

type Namer interface{ Name() string }

func Make() Namer { return &store.Names{} }
`,
	}, "app", "store")
	s.Require().Len(modules["app"].Refusals, 1)
	s.Contains(modules["app"].Refusals[0].Message, "store's module would import app's, which already reaches it")
}

func (s *InterfacesSuite) TestValueReceiverWriteRefusesValueCopy() {
	s.refuses(`type Counter struct { n int }
func (c Counter) Bump() { c.n++ }
func Probe(c Counter) int {
	c.Bump()
	return c.n
}`, gapValueCopy, "a value receiver writes its own copy")
}

func (s *InterfacesSuite) TestPointerReceiverCallOnValueRefusesValueCopy() {
	s.refuses(`type Counter struct { n int }
func (c *Counter) Bump() { c.n++ }
func Probe(c Counter) int {
	c.Bump()
	return c.n
}`, gapValueCopy, "calling pointer method Bump on a struct value that is a copy in Go")
}

package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type InterfacesSuite struct{ lowering }

func TestInterfaces(t *testing.T) { suite.Run(t, new(InterfacesSuite)) }

func (s *InterfacesSuite) TestInterfaceDeclarationRefuses() {
	s.refuses("type Shape interface{ Area() int }", gapInterfaceType, "interface Shape")
}

func (s *InterfacesSuite) TestValueReceiverInterfaceCallRefuses() {
	s.refuses(`type Greeter interface { Greet() string }
type Person struct { name string }
func (p Person) Greet() string { return p.name }
func Probe() string {
	var g Greeter = Person{name: "Ada"}
	return g.Greet()
}`, gapInterfaceType, "interface Greeter")
}

func (s *InterfacesSuite) TestPointerReceiverInterfaceCallRefuses() {
	s.refuses(`type Renamer interface { Name() string }
type Person struct { name string }
func (p *Person) Name() string { return p.name }
func Probe() string {
	var r Renamer = &Person{name: "Ada"}
	return r.Name()
}`, gapInterfaceType, "interface Renamer")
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
}`, gapInterfaceType, "interface Coder")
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

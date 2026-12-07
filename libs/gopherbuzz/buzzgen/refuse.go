package buzzgen

import (
	"errors"
	"fmt"
	"go/token"
)

// Lack says who must change before a gap closes.
type Lack string

const (
	// LackBuzzgen is a gap buzzgen can close alone.
	LackBuzzgen Lack = "buzzgen"
	// LackBuzz is a gap the Buzz language must close first.
	LackBuzz Lack = "buzz"
	// LackLibrary is a gap a Buzz library must close first.
	LackLibrary Lack = "library"
)

// Gap names one kind of Go that buzzgen does not lower.
type Gap struct {
	Name  string
	Lacks Lack
}

var (
	gapSignature     = Gap{"signature", LackBuzzgen}
	gapStatement     = Gap{"statement", LackBuzzgen}
	gapExpression    = Gap{"expression", LackBuzzgen}
	gapAddress       = Gap{"address-of", LackBuzz}
	gapInterfaceType = Gap{"interface type", LackBuzz}
	gapChannel       = Gap{"channel", LackBuzz}
	gapGoroutine     = Gap{"goroutine", LackBuzz}
	gapSelect        = Gap{"select", LackBuzz}
	gapDefer         = Gap{"defer", LackBuzz}
	gapVariadic      = Gap{"variadic parameter", LackBuzz}
	gapGeneric       = Gap{"generic function", LackBuzzgen}
	gapMapKey        = Gap{"map key", LackBuzz}
	gapEmbedded      = Gap{"embedded field", LackBuzzgen}
	gapNamedMethods  = Gap{"methods on a non-struct type", LackBuzz}
	gapEnumValue     = Gap{"str to enum conversion", LackBuzz}
	gapValueCopy     = Gap{"struct value copy", LackBuzz}
	gapNilParam      = Gap{"nil pointer parameter", LackBuzz}
	gapNilFunc       = Gap{"nil function value", LackBuzz}
	gapRefusedCallee = Gap{"call of a refused declaration", LackBuzzgen}
	gapMultiResult   = Gap{"multiple results", LackBuzz}
	gapConversion    = Gap{"type conversion", LackBuzzgen}
	gapPanic         = Gap{"panic and recover", LackBuzz}
	gapGoto          = Gap{"goto and labels", LackBuzz}
	gapIntRange      = Gap{"integer out of range", LackBuzz}
	gapRuneRange     = Gap{"range over a string", LackBuzz}
	gapInit          = Gap{"package init", LackBuzzgen}
)

// libraryGap names a Go package whose calls have no Buzz library to go to.
func libraryGap(pkg string) Gap { return Gap{"calls into " + pkg, LackLibrary} }

// languageGap names a Go package whose calls need the Buzz language itself.
func languageGap(pkg string) Gap { return Gap{"calls into " + pkg, LackBuzz} }

// stdGap names a call into a Go package buzzgen has no rule for yet.
func stdGap(pkg string) Gap { return Gap{"calls into " + pkg, LackBuzzgen} }

// Refusal is one declaration buzzgen did not lower, and why.
type Refusal struct {
	// Decl names it: Open, Log.Close, type Item.
	Decl string
	Pos  token.Position
	Gap  Gap
	// Message says precisely what was met.
	Message string
}

func (r Refusal) String() string {
	return fmt.Sprintf("%s: %s: %s (%s; lacks %s)", r.Pos, r.Decl, r.Message, r.Gap.Name, r.Gap.Lacks)
}

// refusal is the error a lowering step returns for Go it does not lower.
type refusal struct {
	gap Gap
	pos token.Pos
	msg string
}

func (r *refusal) Error() string { return r.msg }

func refusef(gap Gap, format string, args ...any) error {
	return &refusal{gap: gap, msg: fmt.Sprintf(format, args...)}
}

func refuseAt(pos token.Pos, gap Gap, format string, args ...any) error {
	return &refusal{gap: gap, pos: pos, msg: fmt.Sprintf(format, args...)}
}

// asRefusal reads err as a Refusal of decl; any error that is not a
// refusal is a buzzgen bug and stays an error.
func asRefusal(err error, fset *token.FileSet, decl string, at token.Pos) (Refusal, bool) {
	var r *refusal
	if !errors.As(err, &r) {
		return Refusal{}, false
	}
	pos := r.pos
	if !pos.IsValid() {
		pos = at
	}
	return Refusal{Decl: decl, Pos: fset.Position(pos), Gap: r.gap, Message: err.Error()}, true
}

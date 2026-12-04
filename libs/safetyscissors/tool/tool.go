package tool

import (
	"context"

	"github.com/egladman/magus/libs/codec/json"
)

// Schema is JSON Schema metadata for a tool's input.
type Schema = json.RawMessage

// Effect describes a kind of operation a tool can perform. The host defines
// which effects its authorizer recognizes.
type Effect string

type Spec struct {
	Name        string
	Description string
	Input       Schema
	Effects     []Effect
}

// Call carries the Go input expected by a Handler.
type Call struct {
	Input any
}

// Result leaves Output nil for an operation with no return value.
type Result struct {
	Output any
}

// Handler describes and executes a tool. Its host owns call authorization
// and recording.
type Handler interface {
	Spec() Spec
	Handle(context.Context, Call) (Result, error)
}

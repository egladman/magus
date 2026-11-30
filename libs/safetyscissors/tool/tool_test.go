package tool

import (
	"context"
	"fmt"

)

type upperBound struct{}

func (upperBound) Spec() Spec {
	return Spec{
		Name:        "limit",
		Description: "Check that an integer falls within the allowed range.",
		Input:       Schema(`{"type":"integer","maximum":10}`),
	}
}

func (upperBound) Handle(_ context.Context, call Call) (Result, error) {
	value, ok := call.Input.(int)
	if !ok {
		return Result{}, fmt.Errorf("expected an integer, received %T", call.Input)
	}
	return Result{Output: value <= 10}, nil
}

func ExampleHandler() {
	var handler Handler = upperBound{}
	result, err := handler.Handle(context.Background(), Call{Input: 7})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(handler.Spec().Name, result.Output)
	// Output: limit true
}

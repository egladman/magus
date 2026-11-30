package tool_test

import (
	"context"
	"fmt"

	"github.com/egladman/magus/libs/safetyscissors/tool"
)

type upperBound struct{}

func (upperBound) Spec() tool.Spec {
	return tool.Spec{
		Name:        "limit",
		Description: "Check that an integer falls within the allowed range.",
		Input:       tool.Schema(`{"type":"integer","maximum":10}`),
	}
}

func (upperBound) Handle(_ context.Context, call tool.Call) (tool.Result, error) {
	value, ok := call.Input.(int)
	if !ok {
		return tool.Result{}, fmt.Errorf("expected an integer, received %T", call.Input)
	}
	return tool.Result{Output: value <= 10}, nil
}

func ExampleHandler() {
	var handler tool.Handler = upperBound{}
	result, err := handler.Handle(context.Background(), tool.Call{Input: 7})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(handler.Spec().Name, result.Output)
	// Output: limit true
}

//go:build !darwin && !linux

package pack

import "context"

// writeOutput is never reached: Validate refuses every other platform first.
func (a *App) writeOutput(context.Context, tools, *contents, string, string) (Result, error) {
	return Result{}, Refusal{Field: "target", Reason: "buzzpack packages for darwin and linux"}
}

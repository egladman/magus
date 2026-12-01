package code

import (
	"context"
	"errors"
	"fmt"
)

// Target identifies where content will be placed. The planner interprets Path
// relative to the destination it controls.
type Target struct {
	Path string
}

// Content can use the target path to select the destination's language.
type Content interface {
	Text(context.Context, Target) (string, error)
}

// Text is literal content independent of its destination.
type Text string

func (text Text) Text(context.Context, Target) (string, error) {
	return string(text), nil
}

// Render produces complete text without changing the destination.
func Render(ctx context.Context, target Target, content Content) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if target.Path == "" {
		return "", errors.New("target path is empty")
	}
	if content == nil {
		return "", fmt.Errorf("%s: content is required", target.Path)
	}
	output, err := content.Text(ctx, target)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return output, nil
}

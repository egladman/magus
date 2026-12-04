//go:build wasm

package main

import (
	"context"
	"fmt"
	"io"
	"os"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
)

// TinyGo needs its default scheduler because interpreter fibers use goroutines.
func main() {
	src, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "buzz-wasm: read stdin:", err)
		os.Exit(1)
	}

	ctx := context.Background()
	s := buzz.NewSession(ctx, buzz.WithEmbedded())
	v, err := s.Eval(ctx, string(src))
	if err != nil {
		fmt.Fprintln(os.Stderr, "buzz-wasm:", err)
		os.Exit(1)
	}
	fmt.Println(v.String())
}

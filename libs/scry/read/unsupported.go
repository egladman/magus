//go:build !linux && !darwin

package read

import (
	"fmt"
	"runtime"
)

func open() (Reader, error) {
	return nil, fmt.Errorf("scry: unsupported platform %s", runtime.GOOS)
}

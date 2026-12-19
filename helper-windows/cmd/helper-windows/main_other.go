//go:build !windows

// helper-windows runs only on Windows. On other systems this stub keeps `go build ./...` and `go vet ./...` of the
// module working (its portable packages are tested everywhere).
package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() {
	fmt.Fprintf(os.Stderr, "helper-windows runs only on Windows (built for %s/%s)\n", runtime.GOOS, runtime.GOARCH)
	os.Exit(2)
}

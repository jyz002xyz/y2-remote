// helper-windows is the Windows helper (skeleton; design: docs/HELPER-WINDOWS.md). It is not implemented yet: it only
// checks that the module builds and its tests run on the Windows CI runner.
package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() {
	fmt.Fprintf(os.Stderr, "helper-windows: not implemented yet (design: docs/HELPER-WINDOWS.md; built for %s/%s)\n",
		runtime.GOOS, runtime.GOARCH)
	os.Exit(2)
}

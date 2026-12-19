// Command gen writes web/keychars.js from ipc/keychars/keychars.json.
//
// Run in the ipc module directory: go run ./keychars/gen   (or with -o to write elsewhere)
// The test of package keychars fails when web/keychars.js differs from what this program writes.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

func main() {
	out := flag.String("o", "../web/keychars.js", "output file")
	flag.Parse()
	if err := os.WriteFile(*out, keychars.GenerateJS(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// Command fixture writes a fixture database at each path given, for
// scripts/test-locked.sh.
package main

import (
	"fmt"
	"os"

	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

func main() {
	for _, path := range os.Args[1:] {
		if err := testdb.Write(path); err != nil {
			fmt.Fprintln(os.Stderr, "fixture:", err)
			os.Exit(1)
		}
	}
}

// Command cli-surface prints the command line this checkout takes, one command, subcommand
// or flag per line: the cli.txt of testdata/compat/v<X.Y.Z>. scripts/freeze-release runs it.
//
// usage: go run ./scripts/cli-surface
package main

import (
	"fmt"
	"strings"

	"berimbau/internal/cli"
)

func main() { fmt.Println(strings.Join(cli.Surface(), "\n")) }

// Command berimbau runs a board of cards moved by events.
package main

import (
	"os"

	"berimbau/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr)) }

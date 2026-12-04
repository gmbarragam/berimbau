// Command berimbau runs a board of cards moved by events.
package main

import (
	"os"

	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, gitrepo.New)) }

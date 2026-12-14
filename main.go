// Command sark is a self-hosted, minimal coding agent with a web panel.
package main

import (
	"os"

	"github.com/sahand363/sark/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }

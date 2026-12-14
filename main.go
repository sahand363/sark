// Command sark is a self-hosted, minimal coding agent with a web panel.
package main

import (
	_ "embed"
	"os"

	"github.com/sahand363/sark/internal/cli"
	"github.com/sahand363/sark/internal/proxyserver"
)

// proxy-install.sh lives at the repository root (so it can be fetched from
// GitHub); the panel also serves a filled-in copy of it.
//
//go:embed proxy-install.sh
var proxyInstall []byte

func main() {
	proxyserver.InstallScript = proxyInstall
	os.Exit(cli.Main(os.Args[1:]))
}

// Command deploy-release-file runs the reference release-ledger deployment verifier extension over stdio.
//
//persona:layer application
package main

import (
	"github.com/nwverse/persona/sdk/go/ext"
	deployreleasefile "github.com/nwverse/persona/server/extensions/deploy-release-file"
)

func main() {
	ext.Main(deployreleasefile.Program(nil))
}

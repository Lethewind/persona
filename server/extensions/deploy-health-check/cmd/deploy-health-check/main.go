// Command deploy-health-check runs the reference HTTP health deployment verifier extension over stdio.
//
//persona:layer application
package main

import (
	"github.com/nwverse/persona/sdk/go/ext"
	deployhealthcheck "github.com/nwverse/persona/server/extensions/deploy-health-check"
)

func main() {
	ext.Main(deployhealthcheck.Program(nil))
}

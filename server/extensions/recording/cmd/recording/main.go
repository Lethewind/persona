// Command recording runs the recording standard extension over the Persona
// extension protocol. It answers the manifest probe and serves the stdio RPC
// loop through the shared recordingext.Program.
//
//persona:layer application
package main

import (
	"github.com/nwverse/persona/sdk/go/ext"
	recordingext "github.com/nwverse/persona/server/extensions/recording"
)

func main() { ext.Main(recordingext.Program()) }

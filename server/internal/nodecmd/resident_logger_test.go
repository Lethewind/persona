package nodecmd

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/errreport"
)

// The resident's own logger writes through the package log's writer, so the report tee nodeerrors.Report puts there
// sees its error lines (a node update that failed, tailcat) as it sees the rest of the node's, and the line still
// reaches the log file underneath.
func TestResidentLoggerWritesThroughTheReportTee(t *testing.T) {
	saved := log.Writer()
	t.Cleanup(func() { log.SetOutput(saved) })
	var file bytes.Buffer
	var got []wire.ErrorReport
	log.SetOutput(&errreport.Tee{W: &file, Build: errreport.Build{Source: wire.ErrorSourceNode, Release: "v1"},
		On: func() bool { return true }, Sink: func(r wire.ErrorReport) { got = append(got, r) }})

	residentLogger().Printf("node update: arm handover deadline: open handover: permission denied (failed)")
	residentLogger().Printf("restarting on the new program")

	if len(got) != 1 || got[0].Source != wire.ErrorSourceNode || !strings.Contains(got[0].Message, "node update: arm handover deadline") {
		t.Fatalf("reports %+v; want the one error line, from source node", got)
	}
	if !strings.Contains(file.String(), "node update: arm handover deadline") || !strings.Contains(file.String(), "restarting on") {
		t.Errorf("the log file has %q; want both lines", file.String())
	}
}

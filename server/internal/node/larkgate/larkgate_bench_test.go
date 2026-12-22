package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkGateWrite(b *testing.B) {
	second := exampleGate("https://api.example.com")
	second.Command, second.Script = "ex2", "example2/scripts/ex2.sh"
	gates := []proto.CommandGate{exampleGate(""), second}
	cmd := `for i in 1 2; do ex GET /messages/$i; done`
	b.ReportAllocs()
	for b.Loop() {
		for _, g := range gates {
			GateWrite([]proto.CommandGate{g}, cmd)
		}
		GateWrite(gates, cmd)
	}
}

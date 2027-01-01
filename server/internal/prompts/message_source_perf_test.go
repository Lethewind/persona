package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTextWithoutSourceAllocatesNothing(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() { sourceMetadata("Please check the build.") }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

func BenchmarkItemSource(b *testing.B) {
	for _, c := range []struct{ name, text string }{
		{"plain", "Please check the build."},
		{"long", strings.Repeat("if (a < b) { return a }\n", 340)},
		{"source", MessageSourceText("Please check the build.", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conversation-1"})},
	} {
		item := proto.Item{Role: "user", Kind: proto.KindText, Text: c.text}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ItemSource(item)
			}
		})
	}
}

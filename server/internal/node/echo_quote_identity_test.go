package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A restored unmatched send must not claim a later comment merely because the
// comments share a quote heading. The wrong tag leaves the actual send pending.
func TestEchoQuoteCommentsKeepTheirSendIdentity(t *testing.T) {
	at := time.Now()
	old := "> Comment 1\n> Selected passage: Review the pending change\n> Comment: Explain the previous result."
	current := "> Comment 1\n> Selected passage: Review the pending change\n> Comment: Verify the deployed result."
	n := &Node{}
	n.restoreEchoes([]transcriptindex.EchoRecord{
		{SessionID: "s", ClientMsgID: "older-comment", Text: old, SentAt: at.Add(-time.Minute), In: transcriptindex.EchoInTranscript},
		{SessionID: "s", ClientMsgID: "current-comment", Text: current, SentAt: at, In: transcriptindex.EchoInTranscript},
	})
	items := echoItems(t, userLine("owner-input", at, current))
	found := n.echoes.Match("s", transcriptindex.EchoInTranscript, items)
	if len(found) != 1 || found[0].ClientMsgID != "current-comment" {
		t.Fatalf("comment bound to wrong send: %+v", found)
	}
	tagged := n.echoes.Tag("s", transcriptindex.EchoInTranscript, items)
	if len(tagged) != 1 || tagged[0].ClientMsgID != "current-comment" {
		t.Fatalf("wrong owner input identity: %+v", tagged)
	}
}

func TestEchoQuoteCommentsDoNotMatchDifferentComments(t *testing.T) {
	r := &transcriptindex.EchoRecord{Text: "> Comment 1\n> Selected passage: A shared passage\n> Comment: Keep the original note."}
	line := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "> Comment 1\n> Selected passage: A shared passage\n> Comment: Check another note."}}
	if transcriptindex.EchoFits(r, line) {
		t.Fatal("a shared quote prefix matched a different comment")
	}
}

func TestEchoQuoteCommentPrefixIsNotAnotherSend(t *testing.T) {
	r := &transcriptindex.EchoRecord{Text: "> Comment 1\n> Selected text: A shared passage\n> Comment: Check this"}
	line := []proto.Item{{Role: "user", Kind: proto.KindText, Text: r.Text + " after deployment"}}
	if transcriptindex.EchoFits(r, line) {
		t.Fatal("an untruncated comment prefix matched a different send")
	}
}

func TestEchoQuoteCommentClippedRecordStillMatches(t *testing.T) {
	text := "> Comment 1\n> Selected text: " + strings.Repeat("A long passage. ", 30) + "\n> Comment: Check the result."
	r := &transcriptindex.EchoRecord{Text: text}
	r.Clip()
	if !transcriptindex.EchoFits(r, []proto.Item{{Role: "user", Kind: proto.KindText, Text: text}}) {
		t.Fatal("a bounded receipt no longer matches its full transcript copy")
	}
}

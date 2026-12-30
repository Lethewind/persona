package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Authoritative IDs reconcile the optimistic send without relying on clients
// stripping model context from their text fallback. The note is not sent text.
func TestEchoInterjectionWithImageAndFollowingMessage(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, photo := range []bool{false, true} {
			for _, coalesced := range []bool{false, true} {
				t.Run(fmt.Sprintf("queued=%v/image=%v/coalesced=%v", queued, photo, coalesced), func(t *testing.T) {
					at := time.Now()
					var log transcriptindex.EchoLog
					images := 0
					if photo {
						images = 1
					}
					log.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "picture-send", Text: "Sketch", Images: images, SentAt: at})
					log.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "followup-send", Text: "Blue", SentAt: at.Add(time.Second)})
					blocks := []map[string]any{{"type": "text", "text": "<persona-context>snapshot</persona-context>"}, nodeassistant.InterjectNote(false)}
					if photo {
						blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}})
					}
					blocks = append(blocks, map[string]any{"type": "text", "text": "Sketch"})
					if coalesced {
						var text []string
						var pictures []map[string]any
						for _, block := range blocks {
							if block["type"] == "text" {
								text = append(text, block["text"].(string))
							} else {
								pictures = append(pictures, block)
							}
						}
						blocks = append([]map[string]any{{"type": "text", "text": strings.Join(text, "\n\n")}}, pictures...)
					}
					entry := map[string]any{"type": "user", "uuid": "picture", "timestamp": at.Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": blocks}}
					if queued {
						entry["type"] = "attachment"
						delete(entry, "message")
						entry["attachment"] = map[string]any{"type": "queued_command", "commandMode": "prompt", "origin": map[string]string{"kind": "human"}, "prompt": blocks}
					}
					raw, _ := json.Marshal(entry)
					items := echoItems(t, string(raw), userLine("followup", at.Add(time.Second), "Blue"))
					found := log.Match("s", transcriptindex.EchoInTranscript, items)
					if len(found) != 2 || found[0].Line != "picture" || found[1].Line != "followup" {
						t.Fatalf("interjection and follow-up must each reconcile in send order: %+v", found)
					}
					tagged := log.Tag("s", transcriptindex.EchoInTranscript, items)
					for _, it := range tagged {
						if it.Seq == 1 && (it.Kind == proto.KindText || it.Kind == proto.KindImage) && it.ClientMsgID != "picture-send" {
							t.Errorf("picture item %s has no authoritative send ID", it.ID)
						}
					}
					if _, waiting := log.WaitingFrom("s", transcriptindex.EchoInTranscript); waiting {
						t.Fatal("delivered interjection still waiting for its transcript echo")
					}
				})
			}
		}
	}
}

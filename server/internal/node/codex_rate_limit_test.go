//go:build !node_shard || node_codex

package node

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestCodex175RateLimitRestingRefusalAndStaleAnswer(t *testing.T) {
	b, err := os.ReadFile("../screen/testdata/codex-0.175-rate-limit-picker.txt")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusUnknown} {
		t.Run(status, func(t *testing.T) {
			n, f, _ := codexNode(t, status)
			f.setScreen(cxPane, text)
			n.sessionList(t.Context(), false)
			n.dialogs.mu.Lock()
			p := n.dialogs.m[cxPane]
			if p != nil {
				p.at = time.Now().Add(-time.Minute)
			}
			n.dialogs.mu.Unlock()
			if p == nil {
				t.Fatal("resting Codex not polled")
			}
			waitFor(t, "rate-limit picker blocked", func() bool {
				for _, row := range n.sessionList(t.Context(), false) {
					if row.SessionID == cxID && row.Status == proto.StatusBlocked && row.AttentionReason == "Approaching rate limits" {
						return true
					}
				}
				return false
			})
			err := n.send(t.Context(), cxID, "Continue checking", nil, sendOpts{})
			code, data := refusalOf(t, err)
			if code != screen.DialogOpen || data["dialog"] != "Approaching rate limits" || data["session_id"] != cxID || data["delivered"] != "none" || !strings.Contains(err.Error(), cxID) {
				t.Fatalf("refusal: %v %v", err, data)
			}
			d := screen.ParseDialog(text)
			for _, o := range d.Options {
				keys, _, err := n.dialogKeys(t.Context(), cxID, d.Rev, o.Key)
				if err != nil || strings.Join(keys, ",") != o.Key {
					t.Fatalf("choice %s: %v %v", o.Key, keys, err)
				}
			}
			f.setScreen(cxPane, strings.ReplaceAll(text, "example-mini", "different-model"))
			if _, _, err := n.dialogKeys(t.Context(), cxID, d.Rev, "3"); refusalCode(err) != screen.PromptChanged {
				t.Fatalf("stale answer: %v", err)
			}
			f.setScreen(cxPane, cxBox(screen.CodexPlaceholder))
			if n.waitsOnUser(t.Context(), cxID) {
				t.Fatal("cleared picker still blocks close")
			}
			if err := n.codexReady(t.Context(), cxPane, true); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, call := range f.log {
				if call.Method == "pane.send_input" || call.Method == "pane.send_keys" {
					t.Fatalf("typed before an explicit fresh answer: %v", call)
				}
			}
		})
	}
}

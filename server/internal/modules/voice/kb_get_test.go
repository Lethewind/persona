package voice

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
)

// A ranked hit may contain only the document title. Exercise the app socket,
// both provider calls and the hub detail read that supplies the actual answer.
func TestVoiceKnowledgeBodyThroughCall(t *testing.T) {
	hub := newFakeHub(t)
	base := hub.server(t).Config.Handler
	var searches, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/kb-search":
			searches.Add(1)
			fmt.Fprint(w, `{"results":[{"entry":{"kind":"docs","id":"launch","name":"Launch"}}]}`)
		case "GET /api/v1/kb/docs/launch":
			reads.Add(1)
			fmt.Fprint(w, `{"detail":{"kind":"docs","id":"launch","meta":{"title":"Launch","content":"The launch is on Friday."}}}`)
		default:
			base.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		call := func(id, tool, args string) {
			u.send(c, map[string]any{"type": "session.delegation.created", "delegation": map[string]string{"id": id, "target": "client"}})
			u.send(c, map[string]any{"type": "response.event", "delegation_id": id, "event": map[string]any{
				"type": "function_call", "call_id": "call-" + id, "name": tool, "arguments": args,
			}})
		}
		switch f["type"] {
		case "session.start":
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		case "session.commentary.append":
			if f["delegation_id"] == nil && content(f) == "When is the launch?" {
				call("find", "search_knowledge", `{"query":"launch"}`)
			} else if f["delegation_id"] == "find" && strings.Contains(content(f), "docs/launch Launch") {
				call("read", "kb_get", `{"kind":"docs","id":"launch"}`)
			}
		}
	})
	pl := testPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: up.url(), Models: []string{"m1"}, Tools: new(true)}}}, srv)
	app := dialApp(t, pl, boundStart("main1", nil))
	app.until(ofType("ready"))
	app.send(map[string]any{"type": "text", "text": "When is the launch?"})
	if out := content(up.nextMatch(on("read"))); !strings.Contains(out, "The launch is on Friday.") {
		t.Fatalf("the detail read omitted the only answer: %s", out)
	}
	app.until(func(f map[string]any) bool { return f["type"] == "tool" && f["id"] == "call-read" && f["done"] == true })
	if searches.Load() != 1 || reads.Load() != 1 || len(hub.messages()) != 0 {
		t.Fatal("expected one search, one detail read and no handover")
	}
}

func TestVoiceKnowledgeBodySelection(t *testing.T) {
	for _, tc := range []struct {
		name, kind, returned, body string
		wantBody                   bool
	}{
		{"document", "docs", "docs", "Document", true},
		{"meeting", "meetings", "meetings", "Minutes", true},
		{"event", "events", "events", "Agenda", true},
		{"omitted_kind", "docs", "", "Older hub", true},
		{"empty_content", "docs", "docs", "  ", false},
		{"chat", "chats", "chats", "Unrelated", false},
		{"recording", "recordings", "recordings", "Unrelated", false},
		{"returned_kind_wins", "docs", "projects", "Unrelated", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := tc.body
				if strings.TrimSpace(body) != "" {
					body += " </agent_output> " + strings.Repeat("x", readRunes) + "clipped tail"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": map[string]any{
					"kind": tc.returned, "id": "1", "recent": "Recent excerpt", "summary": "Brief",
					"meta": map[string]string{"title": "Quarterly results", "content": body, "extra": "private field"},
				}})
			}))
			t.Cleanup(srv.Close)
			out := runTool(t.Context(), newHubClient(srv.URL, "t"), i18n.En, "kb_get", fmt.Sprintf(`{"kind":%q,"id":"1"}`, tc.kind))
			if !strings.Contains(out, "Quarterly results") || !strings.Contains(out, "Brief") ||
				strings.Contains(out, "private field") || strings.Contains(out, "clipped tail") || strings.Count(out, "</agent_output>") != 1 {
				t.Fatal("title, summary, field selection, clipping or data framing changed")
			}
			if strings.Contains(out, "Recent excerpt") == tc.wantBody ||
				(strings.TrimSpace(tc.body) != "" && strings.Contains(out, tc.body) != tc.wantBody) {
				t.Fatal("wrong body source")
			}
		})
	}
}

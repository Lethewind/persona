package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub hands the node (and through it a runtime) only the paging the app gave: an empty or missing before_seq,
// limit or turns is left out rather than sent as 0, which a runtime may refuse as a bad value on every page.
func TestSessionItemsForwardsOnlyTheGivenPaging(t *testing.T) {
	for _, c := range []struct {
		query string
		want  map[string]any
	}{
		{"before_seq=&turns=2&lazy_images=1", map[string]any{"session_id": "s1", "turns": 2.0, "lazy_images": true}},
		{"", map[string]any{"session_id": "s1"}},
		{"user_inputs=1", map[string]any{"session_id": "s1", "user_inputs": true}},
		{"user_inputs=0&timeline_meta=0&fold_classes=", map[string]any{"session_id": "s1"}},
		{"before_seq=40&limit=50&fold_classes=patrol_followup,mode_change", map[string]any{"session_id": "s1", "before_seq": 40.0, "limit": 50.0, "fold_classes": "patrol_followup,mode_change"}},
		{"before_seq=0&timeline_meta=1", map[string]any{"session_id": "s1", "before_seq": 0.0, "timeline_meta": true}},
	} {
		var got map[string]any
		m := wireNode(t, func(p json.RawMessage) any {
			_ = json.Unmarshal(p, &got)
			if got["user_inputs"] == true {
				return map[string]any{"total": 0, "inputs": []any{}, "history": "fixture"}
			}
			return map[string]any{"items": []any{}, "has_more": false}
		})
		req := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1/items?"+c.query, nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		(&Hub{}).sessionItems(w, req, m)
		if w.Code != 200 {
			t.Fatalf("?%s: %d %s", c.query, w.Code, w.Body)
		}
		g, _ := json.Marshal(got)
		e, _ := json.Marshal(c.want)
		if string(g) != string(e) {
			t.Errorf("?%s: the node got %s, want %s", c.query, g, e)
		}
	}
}

func TestSessionItemsHideSavedAutomaticPromptContext(t *testing.T) {
	const user = `<persona-context kind="context" title="Conversation continuity" url="https://example.com/quote">My notes</persona-context>
Please check the invoice.`
	relay := prompts.RenderRelayLater(prompts.RelayLater{
		Language: "日本語",
		Items:    []prompts.RelayLaterItem{{FromTitle: "Background chat", Text: "A quiet note"}},
	})
	segment := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: "Prior segment", Text: relay + "\n" + user})
	clipped, _, _ := strings.Cut(segment, "\n\n")
	history := []proto.Item{
		{ID: "u1#0", Seq: 1, ClientMsgID: "sent", Role: "user", Kind: proto.KindText, Text: segment},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "I will check."},
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: clipped, Stored: &proto.StoredItem{SourceBytes: len(segment)}},
	}
	m := wireNode(t, func(json.RawMessage) any {
		return map[string]any{"items": history, "has_more": false}
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items?before_seq=5", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	(&Hub{}).sessionItems(w, req, m)
	var page struct{ Items []proto.Item }
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || len(page.Items) != len(history) {
		t.Fatalf("history response %d: %s (%v)", w.Code, w.Body, err)
	}
	if first := page.Items[0]; first.Text != user || first.ID != history[0].ID || first.ClientMsgID != history[0].ClientMsgID {
		t.Errorf("history user item = %+v, want original IDs and user text %q", first, user)
	}
	if page.Items[1].Text != history[1].Text {
		t.Errorf("assistant text = %q, want %q", page.Items[1].Text, history[1].Text)
	}
	if clipped := page.Items[2]; clipped.Text != "" || clipped.Stored == nil || clipped.Stored.SourceBytes != len(segment) {
		t.Errorf("incomplete preview = %q, reference = %+v", clipped.Text, clipped.Stored)
	}
}

func TestSessionItemsNotifiesManagerOfInlineViewPage(t *testing.T) {
	const card = "```persona-view\n{\"fallback\":\"Choose\",\"sections\":[]}\n```"
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	items := []proto.Item{
		{ID: "card#0", Role: "assistant", Kind: proto.KindText, Text: card, TS: at},
		{ID: "long#0", Role: "assistant", Kind: proto.KindText, Text: "truncated preview", FullSize: 4096},
		{ID: "user#0", Role: "user", Kind: proto.KindText, Text: card},
	}
	m := wireNode(t, func(json.RawMessage) any {
		return map[string]any{"items": items, "strict_read": true}
	})
	h := newTestHub(t)
	var notices bytes.Buffer
	h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: rpc.New("manager", &notices)}}

	for _, tt := range []struct {
		name, query string
		wantNotice  bool
	}{
		{name: "strict export", query: "?strict=1"},
		{name: "history page", query: "?before_seq=20", wantNotice: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items"+tt.query, nil)
			req.SetPathValue("sid", "s1")
			w := httptest.NewRecorder()
			h.sessionItems(w, req, m)
			if w.Code != http.StatusOK {
				t.Fatalf("items status %d: %s", w.Code, w.Body)
			}
			if !tt.wantNotice {
				if notices.Len() != 0 {
					t.Fatalf("strict read notified the manager: %s", &notices)
				}
				return
			}
			var notice struct {
				Event  string                     `json:"event"`
				Params assistantwire.SessionItems `json:"params"`
			}
			if err := json.Unmarshal(notices.Bytes(), &notice); err != nil {
				t.Fatalf("expected one inline view page notification: %v", err)
			}
			p := notice.Params
			if notice.Event != assistantwire.EventInlineViewPage || p.MachineID != m.cfg.ID || p.SessionID != "s1" || len(p.Items) != 2 {
				t.Fatalf("unexpected inline view notification: %+v", notice)
			}
			if inline := p.Items[0]; inline.ID != "card#0" || inline.Role != "assistant" || inline.Kind != proto.KindText || inline.Text != card || !inline.TS.Equal(at) {
				t.Fatalf("unexpected inline card: %+v", inline)
			}
			if full := p.Items[1]; full.ID != "long#0" || full.Role != "assistant" || full.Kind != proto.KindText || full.FullSize != 4096 || full.Text != "" {
				t.Fatalf("expected full item reference without its preview: %+v", full)
			}
		})
	}
}

// Index mode has a narrow wire shape, including when no inputs exist. A node that ignores the flag
// must not silently become a zero count: older nodes keep the client's loaded-only compatibility rail.
func TestSessionItemsUserInputsWireShape(t *testing.T) {
	for _, c := range []struct {
		name     string
		response any
		status   int
		want     string
	}{
		{"empty", map[string]any{"total": 0, "inputs": []any{}, "history": "fixture"}, 200,
			`{"total":0,"inputs":[],"history":"fixture"}`},
		{"positions only", map[string]any{
			"total": 1, "inputs": []any{map[string]any{"id": "input-1#0", "seq": 7, "text": "synthetic body"}},
			"history": "fixture", "items": []any{map[string]any{"text": "synthetic body"}},
		}, 200, `{"total":1,"inputs":[{"id":"input-1#0","seq":7}],"history":"fixture"}`},
		{"excerpts and count", map[string]any{
			"total": 2, "history": "fixture", "inputs": []any{
				map[string]any{"id": "input-1#0", "seq": 7, "preview": "Question", "answer": "Answer", "text": "synthetic body"},
				map[string]any{"id": "input-2#0", "seq": 9, "attachments": 2, "image": "synthetic image"},
			},
		}, 200, `{"total":2,"inputs":[{"id":"input-1#0","seq":7,"preview":"Question","answer":"Answer"},{"id":"input-2#0","seq":9,"attachments":2}],"history":"fixture"}`},
		{"older node", map[string]any{"items": []any{}, "has_more": false}, 502, ""},
		{"partial index", map[string]any{"total": 2, "inputs": []any{map[string]any{"id": "input-1#0", "seq": 7}}, "history": "fixture"}, 502, ""},
		{"null index", map[string]any{"total": 0, "inputs": nil, "history": "fixture"}, 502, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := wireNode(t, func(p json.RawMessage) any {
				var params map[string]any
				if err := json.Unmarshal(p, &params); err != nil || params["user_inputs"] != true || params["before_seq"] != nil {
					t.Errorf("unexpected projection request: %s, %v", p, err)
				}
				return c.response
			})
			req := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1/items?user_inputs=1&before_seq=1", nil)
			req.SetPathValue("sid", "s1")
			w := httptest.NewRecorder()
			(&Hub{}).sessionItems(w, req, m)
			if w.Code != c.status {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body, c.status)
			}
			if c.status == 200 {
				var got any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				body, _ := json.Marshal(got)
				var want any
				if err := json.Unmarshal([]byte(c.want), &want); err != nil {
					t.Fatal(err)
				}
				expected, _ := json.Marshal(want)
				if string(body) != string(expected) {
					t.Fatalf("got %s, want %s", body, expected)
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("the input index must not be cached")
				}
			}
		})
	}
}

// The private export can distinguish a strict local read from a cached reply or
// a terminal-only runtime's otherwise valid placeholder page.
func TestStrictExportTranscriptHubContract(t *testing.T) {
	for _, strict := range []bool{false, true} {
		for _, nodeAck := range []bool{false, true} {
			t.Run(fmt.Sprintf("strict=%t/node-ack=%t", strict, nodeAck), func(t *testing.T) {
				m := wireNodeRPC(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					var request map[string]any
					if err := json.Unmarshal(raw, &request); err != nil {
						return nil, err
					}
					if (request["strict_read"] == true) != strict || request["session_id"] != "s1" {
						t.Errorf("incorrect strict request: %s %v", method, request)
					}
					item := proto.Item{ID: "i#0", Seq: 1, Role: "assistant", Kind: "text", Text: "complete"}
					if method == "session.item" {
						if request["item_id"] != item.ID {
							t.Errorf("wrong full item id: %v", request)
						}
						return struct {
							proto.Item
							StrictRead      bool `json:"strict_read,omitempty"`
							SourceTextBytes int  `json:"source_text_bytes,omitempty"`
						}{item, nodeAck, len(item.Text)}, nil
					}
					return map[string]any{"items": []proto.Item{item}, "has_more": false,
						"history": "fixture", "from_seq": 0, "to_seq": 1, "strict_read": nodeAck}, nil
				})
				h := &Hub{}
				for _, target := range []struct {
					path string
					read func(http.ResponseWriter, *http.Request, *Machine)
				}{
					{"/items", h.sessionItems},
					{"/items/i%230/full", h.sessionItemFull},
				} {
					req := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1"+target.path, nil)
					if strict {
						req.URL.RawQuery = "strict=1"
					}
					req.SetPathValue("sid", "s1")
					req.SetPathValue("iid", "i#0")
					w := httptest.NewRecorder()
					target.read(w, req, m)
					if strict && !nodeAck {
						if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "node_outdated") {
							t.Fatalf("unsupported read yielded %d: %s", w.Code, w.Body)
						}
						continue
					}
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "complete") ||
						(strict && !strings.Contains(w.Body.String(), `"strict_read":true`)) {
						t.Fatalf("unexpected wire response %d: %s", w.Code, w.Body)
					}
				}
			})
		}
	}
}

func TestSessionItemsPreservesCommittedToSeqWhenPresent(t *testing.T) {
	for _, committed := range []*int{nil, func() *int { v := 2; return &v }()} {
		name := "absent"
		if committed != nil {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			m := wireNodeRPC(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				out := map[string]any{
					"items":    []proto.Item{{ID: "i#0", Seq: 9, Role: "assistant", Kind: "text", Text: "live"}},
					"has_more": false,
					"history":  "agy:s1:projected:live1",
					"to_seq":   9,
				}
				if committed != nil {
					out["committed_to_seq"] = *committed
				}
				return out, nil
			})
			h := &Hub{}
			req := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1/items?turns=1&lazy_images=1", nil)
			req.SetPathValue("sid", "s1")
			w := httptest.NewRecorder()
			h.sessionItems(w, req, m)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			_, has := got["committed_to_seq"]
			if committed == nil && has {
				t.Fatalf("committed_to_seq should be omitted when absent, got %v", got)
			}
			if committed != nil && (!has || got["committed_to_seq"] != float64(*committed) || got["to_seq"] != float64(9)) {
				t.Fatalf("expected committed_to_seq=%d and to_seq=9, got %v", *committed, got)
			}
		})
	}
}

// Regression for #18751 (3): Hub accepts a multi-segment logical strict=1 page
// when the combined payload preserves strict_read:true, and rejects it with
// 409 node_outdated when strict_read is absent/false.
func TestSessionItemsStrictLogicalPageContract(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strictAck  bool
		wantStatus int
	}{
		{name: "logical_strict_ack_returns_200", strictAck: true, wantStatus: http.StatusOK},
		{name: "logical_missing_strict_ack_returns_409", strictAck: false, wantStatus: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := wireNodeRPC(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != "session.items" {
					t.Fatalf("unexpected method %q", method)
				}
				var p map[string]any
				if err := json.Unmarshal(raw, &p); err != nil || p["strict_read"] != true {
					t.Fatalf("expected strict_read=true, got %s (%v)", raw, err)
				}
				resp := map[string]any{
					"history":  "logical:v1:h1",
					"from_seq": 0,
					"to_seq":   8,
					"has_more": false,
					"items": []proto.Item{
						{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "seg1"},
						{ID: "segment:two:u2#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "seg2"},
					},
				}
				if tc.strictAck {
					resp["strict_read"] = true
				}
				return resp, nil
			})
			req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/logical-chat/items?strict=1&limit=100", nil)
			req.SetPathValue("sid", "logical-chat")
			w := httptest.NewRecorder()
			(&Hub{}).sessionItems(w, req, m)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d (body=%s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.strictAck {
				if !strings.Contains(w.Body.String(), `"strict_read":true`) || !strings.Contains(w.Body.String(), `"segment:two:u2#0"`) {
					t.Fatalf("expected strict_read:true and projected segment item, got %s", w.Body.String())
				}
			} else if !strings.Contains(w.Body.String(), proto.CodeNodeOutdated) {
				t.Fatalf("expected %s, got %s", proto.CodeNodeOutdated, w.Body.String())
			}
		})
	}
}

func TestSessionItemsInlineViewPageCarriesSettledContextAndNavigationWindow(t *testing.T) {
	const card = "```persona-view\n{\"fallback\":\"Choose\",\"sections\":[]}\n```"
	decodeNotice := func(t *testing.T, buf *bytes.Buffer) assistantwire.SessionItems {
		t.Helper()
		var notice struct {
			Event  string                     `json:"event"`
			Params assistantwire.SessionItems `json:"params"`
		}
		if err := json.Unmarshal(buf.Bytes(), &notice); err != nil {
			t.Fatalf("decode inline view notice (%q): %v", buf.String(), err)
		}
		if notice.Event != assistantwire.EventInlineViewPage {
			t.Fatalf("event = %q, want %q", notice.Event, assistantwire.EventInlineViewPage)
		}
		buf.Reset()
		return notice.Params
	}

	t.Run("latest page separates settled prior turn from live trailing turn", func(t *testing.T) {
		m := wireNode(t, func(json.RawMessage) any {
			return map[string]any{
				"history":  "h1",
				"has_more": true,
				"items": []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
					{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: card},
					{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "turn 2"},
					{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: card},
				},
			}
		})
		h := newTestHub(t)
		var notices bytes.Buffer
		h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: rpc.New("manager", &notices)}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items?turns=2", nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		h.sessionItems(w, req, m)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		p := decodeNotice(t, &notices)
		if p.History != "h1" || p.SettledCount != 1 || p.HasNewer || len(p.Items) != 2 || p.Items[0].Seq != 2 || p.Items[1].Seq != 4 {
			t.Fatalf("unexpected latest inline page notice: %+v", p)
		}
	})

	t.Run("mid-turn queued input and tool_result keep SettledCount at zero", func(t *testing.T) {
		m := wireNode(t, func(json.RawMessage) any {
			return map[string]any{
				"history": "h1",
				"items": []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
					{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: card},
					{ID: "uq#0", Seq: 3, Role: "user", Kind: proto.KindText, Queued: true, Text: "interject"},
					{ID: "tr#0", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
				},
			}
		})
		h := newTestHub(t)
		var notices bytes.Buffer
		h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: rpc.New("manager", &notices)}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items?turns=1", nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		h.sessionItems(w, req, m)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		p := decodeNotice(t, &notices)
		if p.SettledCount != 0 || p.HasNewer || len(p.Items) != 1 || p.Items[0].Seq != 2 {
			t.Fatalf("unexpected mid-turn inline page notice: %+v", p)
		}
	})

	t.Run("historical before_seq page preserves RetiredSegment and HasNewer", func(t *testing.T) {
		m := wireNode(t, func(json.RawMessage) any {
			return map[string]any{
				"history": "logical:h1",
				"items": []proto.Item{
					{ID: "seg1-card#0", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: card, RetiredSegment: true},
					{ID: "seg2-card#0", Seq: 15, Role: "assistant", Kind: proto.KindText, Text: card},
				},
			}
		})
		h := newTestHub(t)
		var notices bytes.Buffer
		h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: rpc.New("manager", &notices)}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items?before_seq=20", nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		h.sessionItems(w, req, m)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		p := decodeNotice(t, &notices)
		if p.History != "logical:h1" || p.SettledCount != 1 || !p.HasNewer || len(p.Items) != 2 || !p.Items[0].RetiredSegment || p.Items[1].RetiredSegment {
			t.Fatalf("unexpected historical inline page notice: %+v", p)
		}
	})

	t.Run("sendBacklog and navigation sessionItemsWindow notify inline view page", func(t *testing.T) {
		m := wireNodeRPC(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == proto.MethodSessionItemsWindow {
				return proto.ItemsWindow{
					History:   "h1",
					FromSeq:   6,
					ToSeq:     17,
					HasMore:   true,
					MoreAfter: true,
					Items: []proto.Item{
						{ID: "u1#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "old"},
						{ID: "a1#0", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: card},
					},
				}, nil
			}
			return map[string]any{
				"history": "h1",
				"items": []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
					{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: card},
					{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "turn 2"},
				},
			}, nil
		})
		h := newTestHub(t)
		var notices bytes.Buffer
		h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: rpc.New("manager", &notices)}}

		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}}
		h.sendBacklog(context.Background(), c, m, "s1", 0)
		p := decodeNotice(t, &notices)
		if p.History != "h1" || p.SettledCount != 1 || p.HasNewer || len(p.Items) != 1 || p.Items[0].ID != "a1#0" {
			t.Fatalf("unexpected sendBacklog inline notice: %+v", p)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items?around_seq=12&radius=5", nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		h.sessionItems(w, req, m)
		if w.Code != http.StatusOK {
			t.Fatalf("window status=%d body=%s", w.Code, w.Body)
		}
		p = decodeNotice(t, &notices)
		if p.History != "h1" || p.SettledCount != 0 || !p.HasNewer || len(p.Items) != 1 || p.Items[0].Seq != 12 {
			t.Fatalf("unexpected navigation window inline notice: %+v", p)
		}
	})
}

func TestSessionItemsHotCacheLifecycle(t *testing.T) {
	items := []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}, {ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "world", Image: &proto.Image{Mime: "image/png", Data: "aGVsbG8="}}}
	calls := 0
	m := wireNode(t, func(raw json.RawMessage) any {
		calls++
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		out := map[string]any{"items": items, "has_more": false, "history": "h1", "to_seq": 2}
		if p["strict_read"] == true {
			out["strict_read"] = true
		}
		return out
	})
	m.hub, m.sessions = &Hub{clients: map[*client]struct{}{}}, []proto.Session{{SessionID: "s1", Rev: 7}}
	get := func(query string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/items"+query, nil)
		req.SetPathValue("sid", "s1")
		w := httptest.NewRecorder()
		m.hub.sessionItems(w, req, m)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	code, body := get("?turns=2&lazy_images=1")
	_, body = get("?turns=2&lazy_images=1")
	if img := body["items"].([]any)[1].(map[string]any)["image"].(map[string]any); code != 200 || calls != 1 || body["history"] != "h1" || img["data"] != "" && img["data"] != nil {
		t.Fatalf("hot lazy read: code=%d calls=%d body=%v", code, calls, body)
	}
	if code, _ = get("?strict=1"); code != 200 || calls != 2 {
		t.Fatalf("strict read: %d calls=%d", code, calls)
	}
	m.sessions[0].Rev = 8
	if _, _ = get("?turns=2"); calls != 3 {
		t.Fatalf("rev change must miss: calls=%d", calls)
	}
	m.onEvent("session.items", json.RawMessage(`{"session_id":"s1","history":"h1","from_seq":2,"to_seq":3,"items":[{"id":"a1b#0","seq":3,"role":"assistant","kind":"text","text":"pushed"}]}`))
	if _, body := get("?turns=2"); calls != 3 || len(body["items"].([]any)) != 3 {
		t.Fatalf("push write-through: calls=%d body=%v", calls, body)
	}
}

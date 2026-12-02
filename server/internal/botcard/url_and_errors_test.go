package botcard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// RenderAnswer normalizes open_url button targets (encoding unencoded nested "https://" schemes and unsafe query
// bytes while preserving parameter order and valid %XX escapes) and keeps the prose Markdown readable.
func TestNormalizeOpenURLAndRenderAnswerLinks(t *testing.T) {
	t.Run("nested https in query and valueless trailing param", func(t *testing.T) {
		raw := "https://auth.example.com/v3/signin/continue?plt=xxx&continue=https://app.example.com/callback&sarp=1&authuser"
		want := "https://auth.example.com/v3/signin/continue?plt=xxx&continue=https%3A%2F%2Fapp.example.com%2Fcallback&sarp=1&authuser"

		got, ok := normalizeOpenURL(raw)
		if !ok || got != want {
			t.Fatalf("normalizeOpenURL(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
		// Idempotent: must not double-encode valid %XX sequences.
		got2, ok2 := normalizeOpenURL(got)
		if !ok2 || got2 != want {
			t.Fatalf("second normalizeOpenURL(%q) = (%q, %v), want (%q, true)", got, got2, ok2, want)
		}

		// RenderAnswer puts the normalized URL into the open_url button while keeping prose readable.
		in := "Please open " + raw + " to continue."
		_, cards := renderCards(t, in, 6000, 5)
		urls, _ := buttonURLs(cards[0].elements())
		if len(urls) != 1 || urls[0] != want {
			t.Fatalf("button URLs = %v, want [%s]", urls, want)
		}
		if prose := allContent(cards[0].elements()); !strings.Contains(prose, raw) {
			t.Fatalf("prose lost original URL: %q", prose)
		}
	})

	t.Run("deduplicates raw and pre-encoded forms of the same URL", func(t *testing.T) {
		raw := "https://auth.example.com/cb?next=https://app.example.com/home"
		enc := "https://auth.example.com/cb?next=https%3A%2F%2Fapp.example.com%2Fhome"
		_, cards := renderCards(t, raw+"\n"+enc, 6000, 5)
		urls, _ := buttonURLs(cards[0].elements())
		if len(urls) != 1 || urls[0] != enc {
			t.Fatalf("button URLs = %v, want single normalized [%s]", urls, enc)
		}
	})

	t.Run("overly long URL omitted from open_url buttons but preserved in prose", func(t *testing.T) {
		longURL := "https://auth.example.com/verify?token=" + strings.Repeat("a", maxOpenURLLen+100)
		if _, ok := normalizeOpenURL(longURL); ok {
			t.Fatalf("normalizeOpenURL accepted URL longer than %d bytes", maxOpenURLLen)
		}
		_, cards := renderCards(t, "Link: "+longURL, 6000, 5)
		if rows := byTag(cards[0].elements(), "column_set"); len(rows) != 0 {
			t.Fatalf("expected no open_url button row for overly long URL, got %v", rows)
		}
		if prose := allContent(cards[0].elements()); !strings.Contains(prose, longURL) {
			t.Fatalf("prose lost overly long URL")
		}
	})

	t.Run("non-ASCII and stray percent in query are safely encoded", func(t *testing.T) {
		raw := "https://example.invalid/search?q=测试&pct=100%done#节"
		got, ok := normalizeOpenURL(raw)
		if !ok {
			t.Fatalf("normalizeOpenURL(%q) = false, want true", raw)
		}
		if strings.Contains(got, "测试") || strings.Contains(got, "%done") || strings.Contains(got, "节") {
			t.Fatalf("unsafe bytes remained unencoded: %q", got)
		}
		if !strings.Contains(got, "%25done") {
			t.Fatalf("stray percent not encoded: %q", got)
		}
	})

	t.Run("SidebarURL remains unchanged", func(t *testing.T) {
		sb := SidebarURL("https://example.invalid/todos/t1")
		got, ok := normalizeOpenURL(sb)
		if !ok || got != sb {
			t.Fatalf("normalizeOpenURL(SidebarURL) = (%q, %v), want (%q, true)", got, ok, sb)
		}
	})
}

func TestStripLinkButtons(t *testing.T) {
	t.Run("strips pure link row while keeping header, prose, panel, and note", func(t *testing.T) {
		c := NewCard("Summary", Blue, "Summary").
			Collapsible("Tools", "- Read `a.go`").
			Markdown("Visit https://auth.example.com/continue?next=https://app.example.com/cb").
			Link("Open Auth", "https://auth.example.com/continue?next=https://app.example.com/cb").
			Note("Done · 2s")
		stripped, ok := StripLinkButtons(c.JSON())
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if strings.Contains(stripped, `"open_url"`) || strings.Contains(stripped, `"column_set"`) {
			t.Fatalf("stripped card still contains open_url/column_set: %s", stripped)
		}
		for _, want := range []string{"Summary", "collapsible_panel", "Visit https://auth.example.com/continue", "Done · 2s"} {
			if !strings.Contains(stripped, want) {
				t.Fatalf("stripped card lost %q: %s", want, stripped)
			}
		}
		// Second strip is a no-op.
		if again, ok2 := StripLinkButtons(stripped); ok2 || again != stripped {
			t.Fatalf("second StripLinkButtons = (%v), want false", ok2)
		}
	})

	t.Run("preserves callback buttons in mixed column_set", func(t *testing.T) {
		c := NewCard("Approve", Orange, "Approve").
			Buttons(
				Btn("Approve", Primary, map[string]any{"a": "accept", "id": "t1"}),
				LinkBtn("External", "https://example.invalid/doc"),
			)
		stripped, ok := StripLinkButtons(c.JSON())
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false on mixed row")
		}
		if strings.Contains(stripped, `"open_url"`) {
			t.Fatalf("open_url button remained: %s", stripped)
		}
		if !strings.Contains(stripped, `"type":"callback"`) || !strings.Contains(stripped, "Approve") {
			t.Fatalf("callback button was lost: %s", stripped)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(stripped), &doc); err != nil {
			t.Fatalf("stripped JSON invalid: %v", err)
		}
	})

	t.Run("card without open_url buttons is unchanged", func(t *testing.T) {
		raw := NewCard("Plain", Green, "Plain").Markdown("Hello world").JSON()
		out, ok := StripLinkButtons(raw)
		if ok || out != raw {
			t.Fatalf("StripLinkButtons on plain card = ok:%v", ok)
		}
	})
}

func TestCardRejectedAndPostRejected(t *testing.T) {
	cardRejectedCases := []struct {
		name string
		err  error
		want bool
	}{
		{"230099 card content failed", &APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}, true},
		{"230025 too large", &APIError{Op: "send", Code: 230025, Msg: "message exceeds limit"}, true},
		{"200621 bad schema", &APIError{Op: "send", Code: 200621, Msg: "invalid"}, true},
		{"200830 bad element", &APIError{Op: "send", Code: 200830, Msg: "invalid"}, true},
		{"230001 invalid request param", &APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."}, true},
		{"99992402 field validation failed", &APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}, true},
		{"msg mentions card", &APIError{Op: "reply", Code: 230999, Msg: "card element unsupported"}, true},

		// Strictly excluded non-content errors (even when msg happens to mention "card"):
		{"230002 bot not in chat", &APIError{Op: "send", Code: 230002, Msg: "Bot/User can NOT be out of the chat for card"}, false},
		{"232009 chat dissolved", &APIError{Op: "send", Code: 232009, Msg: "chat dissolved card"}, false},
		{"230011 message recalled", &APIError{Op: "update card", Code: 230011, Msg: "card message recalled"}, false},
		{"230110 message deleted", &APIError{Op: "update card", Code: 230110, Msg: "card message deleted"}, false},
		{"230020 rate limited", &APIError{Op: "update card", Code: 230020, Msg: "card updated too often"}, false},
		{"230429 op rate limited", &APIError{Op: "update card", Code: 230429, Msg: "card frequency limit"}, false},
		{"99991400 app rate limited", &APIError{Op: "send", Code: 99991400, Msg: "rate limit for card"}, false},
		{"99991663 token expired", &APIError{Op: "send", Code: 99991663, Msg: "token expired card"}, false},
		{"99991672 missing permission", &APIError{Op: "send", Code: 99991672, Msg: "no card permission"}, false},
		{"230001 non-interactive update target", &APIError{Op: "update card", Code: 230001, Msg: "Only interactive messages can be updated"}, false},
		{"230001 invalid receive_id", &APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"}, false},
		{"230001 invalid message_id", &APIError{Op: "update card", Code: 230001, Msg: "invalid message_id"}, false},
		{"non-APIError transport failure", errors.New("connection reset by peer"), false},
	}
	for _, tc := range cardRejectedCases {
		t.Run("CardRejected/"+tc.name, func(t *testing.T) {
			if got := CardRejected(tc.err); got != tc.want {
				t.Fatalf("CardRejected(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	postRejectedCases := []struct {
		name string
		err  error
		want bool
	}{
		{"230001 invalid param", &APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."}, true},
		{"99992402 field validation failed", &APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}, true},
		{"230025 too large", &APIError{Op: "reply", Code: 230025, Msg: "message exceeds limit"}, true},
		{"230099 card-only code does not trigger plain text", &APIError{Op: "reply", Code: 230099, Msg: "invalid card"}, false},
		{"230002 not in chat", &APIError{Op: "send", Code: 230002, Msg: "not in chat"}, false},
		{"230020 rate limited", &APIError{Op: "send", Code: 230020, Msg: "frequency limit"}, false},
		{"230011 recalled", &APIError{Op: "reply", Code: 230011, Msg: "recalled"}, false},
		{"230001 invalid receive_id", &APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"}, false},
	}
	for _, tc := range postRejectedCases {
		t.Run("PostRejected/"+tc.name, func(t *testing.T) {
			if got := PostRejected(tc.err); got != tc.want {
				t.Fatalf("PostRejected(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

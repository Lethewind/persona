package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBackgroundPlaceholderFoldsOnPageAndIncrementalWatch(t *testing.T) {
	for _, tc := range []struct {
		name, source, answer, wantKind string
		ownerSubscribed, ownerQuoted   bool
	}{
		{"supervision placeholder", proto.SourceSupervision, "No response requested.", proto.KindThinking, false, false},
		{"scheduled placeholder", proto.SourcePatrol, " [no content]。 ", proto.KindThinking, false, false},
		{"relay placeholder", proto.SourceConversation, "no content", proto.KindThinking, false, false},
		{"notice placeholder", proto.SourceNotice, "No response requested.", proto.KindThinking, false, false},
		{"owner card answer placeholder", proto.SourceNotice, "No response requested.", proto.KindText, true, false},
		{"owner quoted relay placeholder", proto.SourceConversation, "No response requested.", proto.KindText, false, true},
		{"substantive notice reply", proto.SourceNotice, "The release needs your approval.", proto.KindText, false, false},
		{"substantive supervision reply", proto.SourceSupervision, "The backup passed verification.", proto.KindText, false, false},
		{"phrase in a substantive reply", proto.SourceSupervision, "No response requested. That is what the log said.", proto.KindText, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := "Check the result."
			if tc.source != "" {
				ask = prompts.MessageSourceText(ask, &proto.MessageSource{Kind: tc.source, ConversationID: "peer",
					OwnerSubscribed: tc.ownerSubscribed, OwnerQuoted: tc.ownerQuoted})
			}
			lines := &tline{}
			lines.user("u1", "", "An earlier question.", 1)
			lines.reply("a1", "u1", "An earlier answer.", 2)
			lines.user("u2", "a1", ask, 3)
			lines.toolUse("t1", "u2", "call", 4)
			lines.toolResult("r1", "t1", "call", "OK", 5)
			lines.reply("a2", "r1", tc.answer, 6)
			f := NewFile(writeLines(t, lines))
			items, err := f.Refresh()
			if err != nil {
				t.Fatal(err)
			}
			tail := items[len(items)-1:]
			got := f.FoldBackgroundPlaceholders(tail)[0] // the watch sends only the new reply
			if got.Kind != tc.wantKind || got.ID != tail[0].ID || tail[0].Kind != proto.KindText {
				t.Fatalf("projected kind %q, want %q with stable ID and original item", got.Kind, tc.wantKind)
			}
			page := f.FoldBackgroundPlaceholders(items)
			if page[len(page)-1].Kind != tc.wantKind || BackgroundReplyMissing(page) != (tc.wantKind == proto.KindThinking) {
				t.Fatalf("page and completion disagree with the incremental projection")
			}
		})
	}
}

func TestBackgroundPlaceholderStopsAtTheNextUserInput(t *testing.T) {
	source := &proto.MessageSource{Kind: proto.SourceSupervision}
	lines := &tline{}
	lines.user("u1", "", prompts.MessageSourceText("Check the result.", source), 1)
	lines.reply("a1", "u1", "No response requested.", 2)
	lines.user("u2", "a1", "Quote the exact result.", 3)
	lines.reply("a2", "u2", "No response requested.", 4)
	f := NewFile(writeLines(t, lines))
	items, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	page := f.FoldBackgroundPlaceholders(items)
	if page[1].Kind != proto.KindThinking || page[3].Kind != proto.KindText || BackgroundReplyMissing(page) {
		t.Fatal("the background source reached past a new direct input")
	}
}

func TestBackgroundReplyMissingDoesNotSuppressAnEarlierDirectTurn(t *testing.T) {
	patrol := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Check the pending work", &proto.MessageSource{Kind: proto.SourcePatrol})}
	direct := proto.Item{Role: "user", Kind: proto.KindText, Text: "Show me the details"}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Here are the details"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "next patrol input has not answered the direct turn", items: []proto.Item{direct, answer, patrol}, want: false},
		{name: "background input with no answer stays quiet", items: []proto.Item{patrol}, want: true},
		{name: "another unanswered background turn stays quiet", items: []proto.Item{patrol, answer, patrol}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BackgroundReplyMissing(tc.items); got != tc.want {
				t.Fatalf("BackgroundReplyMissing = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRoutineConversationReplyKeepsExplicitPromotion(t *testing.T) {
	relayed := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Report the result", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "leader"})}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "The check passed"}
	notify := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "notify_user", ToolUseID: "notify-1"}
	notified := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify-1", Text: "sent"}
	scheduled := proto.Item{Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Run the daily check", &proto.MessageSource{Kind: proto.SourcePatrol})}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{name: "routine relay", items: []proto.Item{relayed, answer}, want: true},
		{name: "unanswered relay after owner answer", items: []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Show the result."}, answer, relayed}, want: false},
		{name: "unanswered relay after public result", items: []proto.Item{relayed, notify, notified, answer, relayed}, want: false},
		{name: "unanswered relay after routine result", items: []proto.Item{relayed, answer, relayed}, want: true},
		{name: "no completed reply yet", items: []proto.Item{relayed}, want: false},
		{name: "successful owner notification", items: []proto.Item{relayed, notify, notified, answer}, want: false},
		{name: "failed owner notification", items: []proto.Item{relayed, notify, proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify-1", Text: "offline", IsError: true}, answer}, want: true},
		{name: "scheduled round", items: []proto.Item{scheduled, answer}, want: false},
		{name: "authoritative folded promotion", items: []proto.Item{relayed, {Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{SupervisionUser: true}}, answer}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RoutineConversationReply(tc.items); got != tc.want {
				t.Fatalf("RoutineConversationReply = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFinishedRelayUsesThePreviousAnswerOnANodePage(t *testing.T) {
	lines := &tline{}
	lines.user("u1", "", "Show the summary.", 1)
	lines.reply("a1", "u1", "Here is the summary.", 2)
	relay := prompts.MessageSourceText("Send a status update.", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"})
	lines.user("r1", "a1", relay, 3)
	f := NewFile(writeLines(t, lines))
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	page, _, _ := f.PageTurns(0, 2, 2000)
	if len(page) != 3 {
		t.Fatalf("completed pair and pending relay: %v", page)
	}
	for _, extra := range [][]proto.Item{
		nil,
		{{Kind: proto.KindNotice, TurnDuration: &proto.TurnDuration{UserItemID: page[0].ID}}},
		{{Kind: proto.KindThinking, Role: "assistant", Text: "Checking the new item."}, {Kind: proto.KindText, Role: "assistant", Text: "Looking it up.", Narration: true}},
	} {
		items := append(append([]proto.Item{}, page...), extra...)
		if BackgroundReplyMissing(items) || RoutineConversationReply(items) {
			t.Fatal("an unanswered relay took the alert for the earlier direct reply")
		}
	}
}

func TestUnansweredRelayKeepsThePreviousFailureOrPromotionVisible(t *testing.T) {
	request := proto.Item{ID: "first", Role: "user", Kind: proto.KindText, Text: "Report the result.", Source: &proto.MessageSource{Kind: proto.SourceConversation}}
	next := request
	next.ID = "next"
	for _, tc := range []struct {
		name    string
		outcome []proto.Item
	}{
		{"runtime error text", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "API Error: 529 overloaded"}}},
		{"interruption notice", []proto.Item{{Kind: proto.KindNotice, Text: InterruptedNotice}}},
		{"model refusal", []proto.Item{{Role: "assistant", Kind: proto.KindNotice, ModelRefusal: &proto.ModelRefusal{}}}},
		{"promoted without further text", []proto.Item{{Kind: proto.KindToolUse, ToolName: "notify_user", ToolUseID: "notice"}, {Role: "user", Kind: proto.KindToolResult, ToolUseID: "notice", Text: "sent"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := append([]proto.Item{request}, tc.outcome...)
			items = append(items, next)
			if BackgroundReplyMissing(items) || RoutineConversationReply(items) {
				t.Fatal("the unfinished relay hid a completed failure or an owner-visible result")
			}
		})
	}
}

func TestBackgroundReplyMultipartAndCoalescedInputs(t *testing.T) {
	direct := proto.Item{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Show the report."}
	answer := proto.Item{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is the report."}
	patrolSrc := &proto.MessageSource{Kind: proto.SourcePatrol}
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}

	t.Run("coalesced_owner_image_not_misclassified_as_background", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Relay check.", Source: convSrc},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: "owner-msg-1"},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("owner image with ClientMsgID coalesced onto background line was misclassified as background")
		}
		items[2].Text = "Here is what the screenshot shows."
		if RoutineConversationReply(items) {
			t.Fatal("owner image with ClientMsgID coalesced onto conversation relay was silenced as routine relay")
		}
	})

	t.Run("unsequenced_owner_image_after_patrol", func(t *testing.T) {
		items := []proto.Item{
			{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "img1", Role: "user", Kind: proto.KindImage},
			{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("unsequenced owner image (Seq=0) must not inherit preceding patrol source")
		}
	})

	t.Run("trailing_multipart_patrol_text_plus_image_preserves_owner_turn", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "p1#1", Seq: 3, Role: "user", Kind: proto.KindImage},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("trailing multipart patrol (text+image) silenced earlier direct owner turn")
		}
	})

	t.Run("trailing_multipart_patrol_image_plus_text_preserves_owner_turn", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "p1#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("trailing multipart patrol (image+text) silenced earlier direct owner turn")
		}
	})

	t.Run("trailing_multipart_patrol_image_plus_text_after_background_stays_quiet", func(t *testing.T) {
		items := []proto.Item{
			{ID: "p1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First patrol.", Source: patrolSrc},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
			{ID: "p2#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "p2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Second patrol.", Source: patrolSrc},
		}
		if !BackgroundReplyMissing(items) {
			t.Fatal("trailing image-first patrol after silent patrol must stay quiet instead of treating orphaned media item as direct turn")
		}
	})

	t.Run("image_first_relay_closed_by_media_user_item_id", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "1@abc#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "1@abc#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Status ping.", Source: convSrc},
			{ID: "2@abc#turn_duration", Seq: 4, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "1@abc#media0"}},
		}
		if !BackgroundReplyMissing(items) {
			t.Fatal("image-first relay closed by media UserItemID should count as completed background turn without reply")
		}
	})

	t.Run("unanswered_image_first_relay_after_routine_reply", func(t *testing.T) {
		items := []proto.Item{
			{ID: "r1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Routine check.", Source: convSrc},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "All green."},
			{ID: "3@abc#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "3@abc#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Follow-up ping.", Source: convSrc},
		}
		if !RoutineConversationReply(items) {
			t.Fatal("unanswered image-first relay must unwind as one group to expose completed routine reply above")
		}
	})

	t.Run("clipped_thinking_not_treated_as_placeholder_outcome", func(t *testing.T) {
		items := []proto.Item{
			direct,
			answer,
			{ID: "r1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check status.", Source: convSrc},
			{ID: "t1#0", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested", FullSize: 500},
		}
		if BackgroundReplyMissing(items) {
			t.Fatal("clipped thinking block (FullSize > 0) must not count as a placeholder relay outcome")
		}
	})

	t.Run("stale_prior_turn_duration_after_trailing_patrol_preserves_owner_turn", func(t *testing.T) {
		base := []proto.Item{
			direct,
			answer,
			{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Check work.", Source: patrolSrc},
			{ID: "p1#1", Seq: 3, Role: "user", Kind: proto.KindImage},
		}
		stale := append(append([]proto.Item{}, base...), proto.Item{
			ID: "td0", Seq: 4, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: direct.ID},
		})
		if BackgroundReplyMissing(stale) {
			t.Fatal("stale prior-turn duration after unanswered trailing patrol silenced direct owner turn")
		}
		closed := append(append([]proto.Item{}, base...), proto.Item{
			ID: "td1", Seq: 4, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: "p1#0"},
		})
		if !BackgroundReplyMissing(closed) {
			t.Fatal("patrol closed by its own duration without reply should remain quiet")
		}
	})

	t.Run("fold_background_placeholders_preserves_echo_identity_on_coalesced_line", func(t *testing.T) {
		relay := prompts.MessageSourceText("Relay check.", convSrc)
		lines := &tline{}
		raw, err := json.Marshal(map[string]any{
			"type": "user", "uuid": "u1", "timestamp": ts(1),
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": relay},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		lines.add(string(raw))
		lines.reply("a1", "u1", "No response requested.", 2)
		f := NewFile(writeLines(t, lines))
		items, err := f.Refresh()
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 3 || items[1].Kind != proto.KindImage || items[2].Kind != proto.KindText {
			t.Fatalf("unexpected parsed items: %+v", items)
		}
		// Control: untagged image belongs to the background relay, so placeholder folds.
		if folded := f.FoldBackgroundPlaceholders(items); folded[2].Kind != proto.KindThinking {
			t.Fatalf("untagged background text+image should fold placeholder, got %q", folded[2].Kind)
		}
		// Page read with echo-tagged owner image on the same coalesced line must stay visible.
		tagged := append([]proto.Item{}, items...)
		tagged[1].ClientMsgID = "owner-img-1"
		if got := f.FoldBackgroundPlaceholders(tagged); got[2].Kind != proto.KindText {
			t.Fatalf("echo-tagged owner image on coalesced line should keep placeholder visible, got %q", got[2].Kind)
		}
		// Incremental watch (reply-only tail) with echo tagger must also keep placeholder visible.
		tagger := func(before []proto.Item) []proto.Item {
			out := append([]proto.Item{}, before...)
			for i := range out {
				if out[i].ID == items[1].ID {
					out[i].ClientMsgID = "owner-img-1"
				}
			}
			return out
		}
		if got := f.FoldBackgroundPlaceholdersWith(items[2:], tagger); got[0].Kind != proto.KindText {
			t.Fatalf("incremental watch with echo tagger should keep owner placeholder visible, got %q", got[0].Kind)
		}
	})
}

// A direct owner turn that did real work (tools, an ask_user card, thoughts) and ends on Claude Code's
// synthetic "No response requested." sentinel must project that sentinel as folded thinking, never as a
// user-visible chat bubble. A bare direct turn with no work keeps the sentinel as text so the existing
// missing-reply / channel recovery still owns it.
func TestForegroundPlaceholderFoldsOnlyAfterWork(t *testing.T) {
	for _, tc := range []struct {
		name     string
		build    func(l *tline)
		wantKind string
	}{
		{
			name: "tools then sentinel folds",
			build: func(l *tline) {
				l.user("u1", "", "Run the check.", 1)
				l.toolUse("t1", "u1", "call-1", 2)
				l.toolResult("r1", "t1", "call-1", "OK", 3)
				l.reply("a1", "r1", "No response requested.", 4)
			},
			wantKind: proto.KindThinking,
		},
		{
			name: "ask_user card then sentinel folds",
			build: func(l *tline) {
				l.user("u1", "", "Decide the scope.", 1)
				l.toolUse("t1", "u1", "ask-1", 2)
				l.toolResult("r1", "t1", "ask-1", "card closed by restart", 3)
				l.reply("a1", "r1", "No response requested.", 4)
			},
			wantKind: proto.KindThinking,
		},
		{
			name: "thoughts and a substantive progress line then sentinel fold",
			build: func(l *tline) {
				l.user("u1", "", "Investigate.", 1)
				l.reply("n1", "u1", "I am checking the log now.", 2)
				l.toolUse("t1", "n1", "call-1", 3)
				l.toolResult("r1", "t1", "call-1", "done", 4)
				l.reply("a1", "r1", "No response requested.", 5)
			},
			wantKind: proto.KindThinking,
		},
		{
			name: "bare direct sentinel stays text",
			build: func(l *tline) {
				l.user("u1", "", "Hello.", 1)
				l.reply("a1", "u1", "No response requested.", 2)
			},
			wantKind: proto.KindText,
		},
		{
			name: "sentinel phrase inside a real reply stays text",
			build: func(l *tline) {
				l.user("u1", "", "What happened?", 1)
				l.toolUse("t1", "u1", "call-1", 2)
				l.toolResult("r1", "t1", "call-1", "done", 3)
				l.reply("a1", "r1", "No response requested. That is what the log said.", 4)
			},
			wantKind: proto.KindText,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := &tline{}
			tc.build(lines)
			f := NewFile(writeLines(t, lines))
			items, err := f.Refresh()
			if err != nil {
				t.Fatal(err)
			}
			var sentinel *proto.Item
			for i := range items {
				if items[i].Role == "assistant" && items[i].Kind == proto.KindText && strings.TrimSpace(items[i].Text) != "" {
					sentinel = &items[i]
				}
			}
			if sentinel == nil {
				t.Fatal("final assistant reply not parsed")
			}
			// Incremental watch sends only the new reply: the projection must still read the preceding turn.
			tail := []proto.Item{*sentinel}
			got := f.FoldBackgroundPlaceholders(tail)[0]
			if got.Kind != tc.wantKind || got.ID != sentinel.ID {
				t.Fatalf("incremental kind=%q want %q with stable ID", got.Kind, tc.wantKind)
			}
			if sentinel.Kind != proto.KindText {
				t.Fatal("the source item must remain untouched for the native transcript")
			}
			page := f.FoldBackgroundPlaceholders(items)
			last := page[len(page)-1]
			if last.Kind != tc.wantKind {
				t.Fatalf("page kind=%q want %q", last.Kind, tc.wantKind)
			}
			// A direct turn is never classified as a background missing-reply/push round.
			if BackgroundReplyMissing(page) {
				t.Fatal("a direct foreground turn must not take the background missing-reply path")
			}
		})
	}
}

func TestQuietBackgroundReplyStrictVetoesFailedAlertAttemptsAndFoldedUrgentCall(t *testing.T) {
	relay := proto.Item{
		ID:     "u1",
		Role:   "user",
		Kind:   proto.KindText,
		Text:   "Worker update",
		Source: &proto.MessageSource{Kind: proto.SourceConversation, Title: "Worker"},
	}
	failedNotify := []proto.Item{
		relay,
		{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "n1", ToolName: "mcp__persona__notify_user"},
		{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "n1", Text: "push failed", IsError: true},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Logged."},
	}
	if !QuietBackgroundReply(failedNotify, true, true, false) {
		t.Fatal("default-off mode should keep existing behavior on failed notify_user")
	}
	if QuietBackgroundReply(failedNotify, true, true, true) {
		t.Fatal("strict mode must never silence a turn with a failed notify_user attempt")
	}

	foldedUrgent := []proto.Item{
		relay,
		{ID: "fold:1", Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 3, SupervisionUser: true, OwnerAlert: proto.FoldOwnerAlertAttempt}},
		{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if QuietBackgroundReply(foldedUrgent, true, true, true) {
		t.Fatal("strict mode must never silence a turn with a folded urgent_call")
	}

	// Legacy node fold lacking owner_alert with potentially owner-facing tool must fail visible,
	// whereas a new node fold with explicit owner_alert="none" may detach.
	legacyFold := []proto.Item{
		relay,
		{ID: "fold:legacy", Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Errors: 1, ToolNames: []string{"mcp__persona__ask_escalate"}}},
		{ID: "a3", Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if QuietBackgroundReply(legacyFold, true, true, true) {
		t.Fatal("strict mode must fail visible on legacy fold with ask_escalate and empty owner_alert")
	}
	verifiedFold := []proto.Item{
		relay,
		{ID: "fold:verified", Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, ToolNames: []string{"mcp__persona__ask_escalate"}, OwnerAlert: proto.FoldOwnerAlertNone}},
		{ID: "a4", Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if !QuietBackgroundReply(verifiedFold, true, true, true) {
		t.Fatal("strict mode should allow fold with explicit owner_alert=none")
	}

	// Failed owner-facing review/escalation/finish receipts must also veto strict silencing.
	for _, tc := range []struct {
		name  string
		tool  string
		input string
	}{
		{"failed task_review needs_user", "mcp__persona__task_review", `{"verdict":"needs_user"}`},
		{"failed task_review accepted user_check", "mcp__persona__task_review", `{"verdict":"accepted","user_check":true}`},
		{"failed ask_escalate", "mcp__persona__ask_escalate", `{}`},
		{"failed supervision_finish user", "mcp__persona__supervision_finish", `{"visibility":"user"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				relay,
				{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)},
				{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "tool failed", IsError: true},
				{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Logged."},
			}
			if QuietBackgroundReply(items, true, true, true) {
				t.Fatalf("strict mode silenced turn with %s", tc.name)
			}
		})
	}
}

func TestStrictMainBackgroundSharedFixtures(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "main-chat-background", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	type fixtureEvidence struct {
		HasItems                  bool     `json:"has_items"`
		SourceKind                string   `json:"source_kind,omitempty"`
		SourceTitle               string   `json:"source_title,omitempty"`
		SourcePush                string   `json:"source_push,omitempty"`
		OwnerSubscribed           bool     `json:"owner_subscribed,omitempty"`
		OwnerQuoted               bool     `json:"owner_quoted,omitempty"`
		OwnerRequestContext       bool     `json:"owner_request_context,omitempty"`
		HistoricalCardAnswer      bool     `json:"historical_card_answer,omitempty"`
		AbsorbedOwnerMessage      bool     `json:"absorbed_owner_message,omitempty"`
		WaitingOnOwner            bool     `json:"waiting_on_owner,omitempty"`
		NeedsAttention            bool     `json:"needs_attention,omitempty"`
		SupervisionUser           bool     `json:"supervision_user,omitempty"`
		HasAskUser                bool     `json:"has_ask_user,omitempty"`
		HasUrgentCall             bool     `json:"has_urgent_call,omitempty"`
		HasNotifyUser             bool     `json:"has_notify_user,omitempty"`
		HasUserFacingTaskReview   bool     `json:"has_user_facing_task_review,omitempty"`
		HasUserFacingAskEscalate  bool     `json:"has_user_facing_ask_escalate,omitempty"`
		HasTerminalErrorOrRefusal bool     `json:"has_terminal_error_or_refusal,omitempty"`
		QuietScheduledRun         bool     `json:"quiet_scheduled_run,omitempty"`
		InjectedKind              string   `json:"injected_kind,omitempty"`
		InjectedState             string   `json:"injected_state,omitempty"`
		SupervisionLevel          string   `json:"supervision_level,omitempty"`
		AskEscalateReceipt        string   `json:"ask_escalate_receipt,omitempty"`
		TaskPlanReceipt           string   `json:"task_plan_receipt,omitempty"`
		TaskReviewVerdict         string   `json:"task_review_verdict,omitempty"`
		TaskReviewReceipt         string   `json:"task_review_receipt,omitempty"`
		LegacyFoldToolNames       []string `json:"legacy_fold_tool_names,omitempty"`
		NoticeErrorText           string   `json:"notice_error_text,omitempty"`
		ReplyText                 string   `json:"reply_text,omitempty"`
	}
	var doc struct {
		Cases []struct {
			Name     string          `json:"name"`
			Evidence fixtureEvidence `json:"evidence"`
			Expect   string          `json:"expect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode shared fixture: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("shared fixture has no cases")
	}
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ev := tc.Evidence
			// WaitingOnOwner / NeedsAttention are session-level guards checked in fleet_push.go before transcript classification.
			if ev.WaitingOnOwner || ev.NeedsAttention {
				return
			}
			input := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Routine update", Queued: ev.AbsorbedOwnerMessage}
			if ev.SourceKind != "" {
				input.Source = &proto.MessageSource{
					Kind:            ev.SourceKind,
					Title:           ev.SourceTitle,
					Push:            ev.SourcePush,
					OwnerSubscribed: ev.OwnerSubscribed,
					OwnerQuoted:     ev.OwnerQuoted,
				}
			}
			if ev.OwnerRequestContext {
				input.Text = "<persona-context kind=\"context\" title=\"来自对话「Lead」\">\n这条消息不是用户本人发的，是 Persona 的另一段对话（lead-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 lead-1；只是确认收到就不要回，免得两段对话来回发。\n</persona-context>\n<persona-context kind=\"owner-request\" message_id=\"m1\">\nOwner asked this\n</persona-context>\nPlease handle"
			}
			if ev.InjectedKind != "" || ev.InjectedState != "" || ev.SupervisionLevel != "" {
				kind := ev.InjectedKind
				if kind == "" {
					kind = proto.InjectedSystem
				}
				state := ev.InjectedState
				if state == "" && ev.SupervisionLevel != "" {
					state = "supervise"
				}
				input.Injected = &proto.Injected{Kind: kind, State: state, Level: ev.SupervisionLevel, Title: ev.SourceTitle}
			}
			turn := []proto.Item{input}
			if ev.SupervisionUser {
				turn = append(turn, proto.Item{ID: "su", Role: "assistant", Kind: proto.KindThinking, SupervisionUser: true})
			}
			if ev.HasAskUser {
				turn = append(turn, proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__ask_user"})
			}
			if ev.HasUrgentCall {
				turn = append(turn, proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__urgent_call"})
			}
			if ev.HasNotifyUser {
				turn = append(turn, proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__notify_user"})
			}
			if ev.HasUserFacingTaskReview {
				turn = append(turn,
					proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
					proto.Item{ID: "tr", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "sent"},
				)
			}
			if ev.HasUserFacingAskEscalate {
				turn = append(turn,
					proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__ask_escalate"},
					proto.Item{ID: "tr", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "escalated"},
				)
			}
			if ev.AskEscalateReceipt != "" {
				turn = append(turn,
					proto.Item{ID: "tu", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__ask_escalate"},
					proto.Item{ID: "tr", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: ev.AskEscalateReceipt},
				)
			}
			if ev.TaskPlanReceipt != "" {
				turn = append(turn,
					proto.Item{ID: "tp_u", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tp1", ToolName: "mcp__persona__task_plan"},
					proto.Item{ID: "tp_r", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tp1", Text: ev.TaskPlanReceipt},
				)
			}
			if ev.TaskReviewVerdict != "" {
				rawIn, _ := json.Marshal(map[string]any{"verdict": ev.TaskReviewVerdict})
				turn = append(turn,
					proto.Item{ID: "tr_u", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tr1", ToolName: "mcp__persona__task_review", ToolInput: rawIn},
					proto.Item{ID: "tr_r", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tr1", Text: ev.TaskReviewReceipt},
				)
			}
			if len(ev.LegacyFoldToolNames) > 0 {
				turn = append(turn, proto.Item{
					ID: "fold:legacy", Role: "assistant", Kind: proto.KindFold,
					Fold: &proto.Fold{Items: 2, Tools: len(ev.LegacyFoldToolNames), Errors: 1, ToolNames: ev.LegacyFoldToolNames},
				})
			}
			if ev.NoticeErrorText != "" {
				turn = append(turn, proto.Item{ID: "n_err", Role: "system", Kind: proto.KindNotice, Text: ev.NoticeErrorText, IsError: true})
			}
			if ev.HasTerminalErrorOrRefusal {
				turn = append(turn, proto.Item{ID: "err", Role: "assistant", Kind: proto.KindNotice, Text: InterruptedNotice})
			}
			if ev.QuietScheduledRun {
				turn = append(turn,
					proto.Item{ID: "q1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "mcp__persona__schedule_run_quiet"},
					proto.Item{ID: "q2", Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
				)
			}
			replyText := "No response requested."
			if ev.ReplyText != "" {
				replyText = ev.ReplyText
			}
			turn = append(turn, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: replyText})
			got := StrictMainBackgroundCategory(turn[:1], turn)
			if got != tc.Expect {
				t.Fatalf("StrictMainBackgroundCategory = %q, want %q", got, tc.Expect)
			}
			wantQuiet := tc.Expect != ""
			if gotQuiet := QuietBackgroundReply(turn, true, true, true); gotQuiet != wantQuiet {
				t.Fatalf("QuietBackgroundReply(strict=true) = %v, want %v (category=%q)", gotQuiet, wantQuiet, got)
			}
		})
	}
}

func TestStrictQuietBackgroundReplyNeverSplitsCoalescedOwnerAndRelayEntry(t *testing.T) {
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, Title: "Peer", ConversationID: "peer-1"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
	}{
		{
			name: "sequenced owner-first plus relay with different client_msg_id and source",
			items: []proto.Item{
				{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "web-1"},
				{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Routine relay", Source: convSrc},
				{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
			},
		},
		{
			name: "unsequenced settled entry prefix owner-first plus relay",
			items: []proto.Item{
				{ID: "entry42#0", Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "web-2"},
				{ID: "entry42#1", Role: "user", Kind: proto.KindText, Text: "Routine relay", Source: convSrc},
				{ID: "entry43#0", Role: "assistant", Kind: proto.KindText, Text: "Substantive reply to owner."},
			},
		},
		{
			name: "sequenced relay-first plus owner text",
			items: []proto.Item{
				{ID: "u2#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "Routine relay", Source: convSrc},
				{ID: "u2#1", Seq: 20, Role: "user", Kind: proto.KindText, Text: "Owner follow-up", ClientMsgID: "web-3"},
				{ID: "a2#0", Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "Substantive reply."},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if QuietBackgroundReply(tc.items, true, true, true) {
				t.Fatalf("strict QuietBackgroundReply silenced coalesced owner+relay entry")
			}
		})
	}

	// A08: unanswered trailing scheduled input after coalesced owner+relay exchange must NOT silence the owner push.
	trailingAfterCoalesced := []proto.Item{
		{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "web-1"},
		{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Routine relay", Source: convSrc},
		{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Substantive reply to owner."},
		{ID: "p1#0", Seq: 12, Role: "user", Kind: proto.KindText, Text: "Scheduled patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Health", Push: "asked"}},
	}
	if QuietBackgroundReply(trailingAfterCoalesced, true, true, true) {
		t.Fatal("A08: unanswered trailing patrol silenced preceding coalesced owner+relay exchange")
	}

	// A03 + A10: JSON task_plan stays outside work folds, and dotted persona.ask_user sets OwnerAlert=attempt.
	planRound := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Plan", Push: "asked"}},
		{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "Read"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
		{ID: "t2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "p1", ToolName: "persona.task_plan"},
		{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "p1", Text: `{"plan_id":"plan-open-99"}`},
		{ID: "t3", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2", ToolName: "Read"},
		{ID: "r3", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "ok"},
		{ID: "a1", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Plan ready."},
	}
	foldedPlan := FoldWork(planRound)
	foundPlan := false
	for _, it := range foldedPlan {
		if it.Kind == proto.KindToolUse && it.ToolUseID == "p1" {
			foundPlan = true
		}
	}
	if !foundPlan {
		t.Fatalf("A03: FoldWork hid JSON task_plan inside work fold: %+v", foldedPlan)
	}

	dottedAlert := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "d1", ToolName: "persona.ask_user"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "d1", Text: "answered"},
		{ID: "t2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "d2", ToolName: "Read"},
		{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "d2", Text: "ok"},
		{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(dottedAlert[:1], dottedAlert); got != "" {
		t.Fatalf("A10: dotted persona.ask_user detached as %q", got)
	}
	foldedDotted := FoldWork(dottedAlert)
	if got := StrictMainBackgroundCategory(foldedDotted[:1], foldedDotted); got != "" {
		t.Fatalf("A10: FoldWork cleared owner alert on dotted persona.ask_user: %+v", foldedDotted)
	}

	// B06: unmarked patrol with array-wrapped or trailing-garbage quiet receipt must stay inline.
	badQuiet := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Reminder"}},
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "q2", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true} trailing`},
		{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(badQuiet[:1], badQuiet); got != "" {
		t.Fatalf("B06: malformed trailing quiet receipt detached unmarked patrol as %q", got)
	}

	// R07: multiple unanswered trailing patrols after an owner exchange must NEVER silence the owner completion push.
	multiTrailing := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner question", ClientMsgID: "web-owner"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Owner answer."},
		{ID: "p1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Patrol 1", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Health 1", Push: "asked"}},
		{ID: "p2#0", Seq: 4, Role: "user", Kind: proto.KindText, Text: "Patrol 2", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Health 2", Push: "asked"}},
	}
	if QuietBackgroundReply(multiTrailing, true, true, true) {
		t.Fatal("R07: multiple unanswered trailing patrols silenced preceding owner completion push")
	}

	// R15: contradictory quiet receipts (error/ok:false/status:error) must NOT detach an unmarked patrol.
	for _, receipt := range []string{
		`{"quiet":true,"error":"failed"}`,
		`{"quiet":true,"error":null}`,
		`{"quiet":true,"ok":false}`,
		`{"quiet":true,"status":"error"}`,
	} {
		contradictory := []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Reminder"}},
			{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
			{ID: "q2", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: receipt},
			{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Done."},
		}
		if got := StrictMainBackgroundCategory(contradictory[:1], contradictory); got != "" {
			t.Fatalf("R15: contradictory quiet receipt %s detached unmarked patrol as %q", receipt, got)
		}
	}

	// R19: failed schedule_run_quiet cannot borrow a later non-quiet tool's result via reused ToolUseID.
	reusedQuiet := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Reminder"}},
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "denied", IsError: true},
		{ID: "q2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
		{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: `{"quiet":true}`},
		{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(reusedQuiet[:1], reusedQuiet); got != "" {
		t.Fatalf("R19: failed schedule_run_quiet borrowed later reused-id receipt, got %q", got)
	}

	// P1-08: truncated page (hasMore=true) containing only unanswered/preliminary background inputs keeps push;
	// preliminary thinking/narration between trailing patrols walks backward to reach owner exchange.
	trailingOnly := []proto.Item{
		{ID: "p1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Patrol 1", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Health 1", Push: "asked"}},
		{ID: "th1", Seq: 11, Role: "assistant", Kind: proto.KindThinking, Text: "checking..."},
		{ID: "p2#0", Seq: 12, Role: "user", Kind: proto.KindText, Text: "Patrol 2", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Health 2", Push: "asked"}},
	}
	if QuietBackgroundReplyWithHistory(trailingOnly, true, true, true, true) {
		t.Fatal("P1-08: truncated page with only preliminary background inputs silenced earlier turn")
	}
	withOwnerAndPrelim := append([]proto.Item{
		{ID: "u-own", Seq: 8, Role: "user", Kind: proto.KindText, Text: "Owner question", ClientMsgID: "owner-1"},
		{ID: "a-own", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "Owner answer."},
	}, trailingOnly...)
	if QuietBackgroundReplyWithHistory(withOwnerAndPrelim, false, true, true, true) {
		t.Fatal("P1-08: preliminary thinking between trailing patrols stopped backward walk before owner exchange")
	}

	// P1-09: duplicate parked task_review receipts and overlapping open tool calls reusing ToolUseID fail visible.
	dupParked := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rv1", ToolName: "mcp__persona__task_review", ToolInput: []byte(`{"verdict":"parked"}`)},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rv1", Text: "The owner was asked whether to postpone it."},
		{ID: "r2", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rv1", Text: "The owner was asked whether to postpone it."},
		{ID: "a1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(dupParked[:1], dupParked); got != "" {
		t.Fatalf("P1-09: duplicate parked task_review receipts detached as %q", got)
	}
	overlapUse := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "dup", ToolName: "mcp__persona__ask_escalate", ToolInput: []byte(`{}`)},
		{ID: "c2", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "dup", ToolName: "Read", ToolInput: []byte(`{}`)},
		{ID: "r1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dup", Text: `{"background":true}`},
		{ID: "a1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(overlapUse[:1], overlapUse); got != "" {
		t.Fatalf("P1-09: overlapping open tool_use IDs detached as %q", got)
	}

	// P1-11 + R9-04: unrecovered failed Bash or unrelated successful Bash stays visible; identical retry recovers.
	failedBash := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: "exit 1", IsError: true},
	}
	if got := StrictMainBackgroundCategory(failedBash[:1], failedBash); got != "" {
		t.Fatalf("P1-11: unrecovered failed Bash detached as %q", got)
	}
	errorFold := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "f1", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Tools: 1, Errors: 1}},
	}
	if got := StrictMainBackgroundCategory(errorFold[:1], errorFold); got != "" {
		t.Fatalf("P1-11: work fold with errors=1 detached as %q", got)
	}
	recoveredBash := append(append([]proto.Item(nil), failedBash...),
		proto.Item{ID: "c2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b2", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		proto.Item{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b2", Text: "ok"},
		proto.Item{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Recovered."},
	)
	if got := StrictMainBackgroundCategory(recoveredBash[:1], recoveredBash); got != "conversation" {
		t.Fatalf("P1-11: recovered Bash failed to detach, got %q", got)
	}

	// P2-10: Fold keeps converted parked task_review strictly in OwnerAlert (not SupervisionUser).
	parkedFoldItems := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rv1", ToolName: "mcp__persona__task_review", ToolInput: []byte(`{"verdict":"parked"}`)},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rv1", Text: "The owner was asked whether to postpone it."},
		{ID: "c2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rd1", ToolName: "Read"},
		{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rd1", Text: "ok"},
		{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	foldedParked := FoldWork(parkedFoldItems)
	var foldItem *proto.Item
	for i := range foldedParked {
		if foldedParked[i].Fold != nil {
			foldItem = &foldedParked[i]
			break
		}
	}
	if foldItem == nil || foldItem.Fold.SupervisionUser || foldItem.Fold.OwnerAlert != proto.FoldOwnerAlertAttempt {
		t.Fatalf("P2-10: expected SupervisionUser=false and OwnerAlert=attempt on parked review fold, got %+v", foldItem)
	}

	// B05: split task_review(parked) + notice + folded escalated receipt must set OwnerAlert=attempt on the fold.
	splitParked := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rv-split", ToolName: "mcp__persona__task_review", ToolInput: []byte(`{"verdict":"parked"}`)},
		{ID: "n1", Seq: 3, Role: "assistant", Kind: proto.KindNotice, Text: "Checkpoint"},
		{ID: "r1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rv-split", Text: "The owner was asked whether to postpone it."},
		{ID: "c2", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rd2", ToolName: "Read"},
		{ID: "r2", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rd2", Text: "ok"},
		{ID: "a1", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	foldedSplit := FoldWork(splitParked)
	if got := StrictMainBackgroundCategory(foldedSplit[:1], foldedSplit); got != "" {
		t.Fatalf("B05: folded split parked review escalation detached as %q", got)
	}

	// B06 + Carbon P2-1: failed Bash followed by unrelated Read stays unrecovered; failed Bash followed by
	// clean Bash sets UnrecoveredError=none on work fold so folded and unfolded agree.
	bashThenRead := append(append([]proto.Item(nil), failedBash...),
		proto.Item{ID: "c2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rd-unrel", ToolName: "Read"},
		proto.Item{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rd-unrel", Text: "log text"},
		proto.Item{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Job failed."},
	)
	if got := StrictMainBackgroundCategory(bashThenRead[:1], bashThenRead); got != "" {
		t.Fatalf("B06: failed Bash followed by unrelated Read detached as %q", got)
	}
	foldedRecoveredBash := FoldWork(recoveredBash)
	if got := StrictMainBackgroundCategory(foldedRecoveredBash[:1], foldedRecoveredBash); got != "conversation" {
		t.Fatalf("Carbon P2-1: folded recovered Bash failed to detach, got %q (folded=%+v)", got, foldedRecoveredBash)
	}

	// B07: contradictory second schedule_run_quiet receipt vetoes quiet detachment.
	twoQuiets := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Check"}},
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
		{ID: "q2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q2", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "qr2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q2", Text: `{"quiet":true,"ok":false}`},
		{ID: "a1", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(twoQuiets[:1], twoQuiets); got != "" {
		t.Fatalf("B07: contradictory second quiet call detached as %q", got)
	}

	// B11: incomplete durable opening input must stay visible.
	incompleteOpen := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Truncated...", Source: convSrc, Stored: &proto.StoredItem{Complete: false}},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(incompleteOpen[:1], incompleteOpen); got != "" {
		t.Fatalf("B11: incomplete opening input detached as %q", got)
	}

	// Carbon P1-1: queued round boundary stops error recovery AND reused ToolUseID does not overwrite earlier failure.
	crossQueued := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay 1", Source: convSrc},
		{ID: "th1", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "deploying"},
		{ID: "c1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "exit 1", IsError: true},
		{ID: "u2", Seq: 5, Role: "user", Kind: proto.KindText, Text: "Queued next ask", Queued: true, ClientMsgID: "own-q"},
		{ID: "c2", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r2", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "ok"},
	}
	foldedCross := FoldWork(crossQueued)
	if len(foldedCross) < 2 || foldedCross[1].Fold == nil || foldedCross[1].Fold.UnrecoveredError != proto.FoldErrorUnrecovered {
		t.Fatalf("Carbon P1-1: queued boundary failed to keep round-1 fold unrecovered: %+v", foldedCross)
	}
	reusedID := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay 1", Source: convSrc},
		{ID: "th1", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "checking"},
		{ID: "c1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "dup-1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dup-1", Text: "exit 1", IsError: true},
		{ID: "c2", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "dup-1", ToolName: "Read", ToolInput: []byte(`{"file_path":"/tmp/x"}`)},
		{ID: "r2", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dup-1", Text: "ok"},
	}
	foldedDup := FoldWork(reusedID)
	if len(foldedDup) < 2 || foldedDup[1].Fold == nil || foldedDup[1].Fold.UnrecoveredError != proto.FoldErrorUnrecovered {
		t.Fatalf("Carbon P1-1: reused ToolUseID overwrote earlier failure: %+v", foldedDup)
	}

	// Carbon P2-2: Claude FoldPage sees same-operation recovery across an intermediate assistant paragraph.
	var claudeFile File
	splitRetry := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "th1", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "first try"},
		{ID: "c1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: "exit 1", IsError: true},
		{ID: "a1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Retrying deploy..."},
		{ID: "c2", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b2", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r2", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b2", Text: "ok"},
		{ID: "a2", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	claudeFolded := claudeFile.FoldPage(splitRetry, false)
	if got := StrictMainBackgroundCategory(claudeFolded[:1], claudeFolded); got != "conversation" {
		t.Fatalf("Carbon P2-2: Claude FoldPage failed to recognize cross-paragraph identical retry, got %q (%+v)", got, claudeFolded)
	}

	// R9-06: FoldWork never folds schedule_run_quiet pairs, so contradictory second quiet calls cannot be hidden.
	foldedTwoQuiets := FoldWork([]proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Check"}},
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
		{ID: "n1", Seq: 4, Role: "assistant", Kind: proto.KindNotice, Text: "Separator"},
		{ID: "th", Seq: 5, Role: "assistant", Kind: proto.KindThinking, Text: "double checking"},
		{ID: "q2", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q2", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "qr2", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q2", Text: `{"quiet":true,"ok":false}`},
		{ID: "a1", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	})
	if got := StrictMainBackgroundCategory(foldedTwoQuiets[:1], foldedTwoQuiets); got != "" {
		t.Fatalf("R9-06: FoldWork hid contradictory second schedule_run_quiet call, detached as %q", got)
	}

	// R9-21: raw failed Bash + Notice + foldable identical retry keeps retry visible so raw and folded agree.
	rawThenFoldRetry := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: "exit 1", IsError: true},
		{ID: "n1", Seq: 4, Role: "assistant", Kind: proto.KindNotice, Text: "Separator"},
		{ID: "th", Seq: 5, Role: "assistant", Kind: proto.KindThinking, Text: "retrying"},
		{ID: "c2", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b2", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "r2", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b2", Text: "ok"},
		{ID: "a1", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Recovered."},
	}
	foldedRawRetry := FoldWork(rawThenFoldRetry)
	if got := StrictMainBackgroundCategory(foldedRawRetry[:1], foldedRawRetry); got != "conversation" {
		t.Fatalf("R9-21: FoldWork hid recovery of earlier raw error, got %q (%+v)", got, foldedRawRetry)
	}

	// R9-03: task_review(rework) ladder receipt ("started on the next model candidate") stays inline.
	reworkLadder := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "rv", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rv-l", ToolName: "mcp__persona__task_review", ToolInput: []byte(`{"verdict":"rework"}`)},
		{ID: "rvr", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rv-l", Text: "Rework round 3 of 3 is started on the next model candidate."},
		{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	if got := StrictMainBackgroundCategory(reworkLadder[:1], reworkLadder); got != "" {
		t.Fatalf("R9-03: ambiguous rework ladder receipt detached as %q", got)
	}

	// R9-16: ordinary Bash output containing {"state":"open"} does not veto background detachment.
	bashOpen := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Relay", Source: convSrc},
		{ID: "b1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b-open", ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr view --json state"}`)},
		{ID: "br1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b-open", Text: `{"state":"open"}`},
		{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "PR open."},
	}
	if got := StrictMainBackgroundCategory(bashOpen[:1], bashOpen); got != "conversation" {
		t.Fatalf("R9-16: ordinary Bash {\"state\":\"open\"} output vetoed detachment, got %q", got)
	}

	// Carbon P1-2: coalesced multipart entry [owner_text, tool_result, conversation_relay] sharing
	// an entry # prefix (or positive Seq) must keep owner provenance instead of splitting at tool_result.
	coalescedBridge := []proto.Item{
		{ID: "line10#0", Seq: 10, Role: "user", Kind: proto.KindText, ClientMsgID: "owner-1", Text: "Check prod"},
		{ID: "line10#1", Seq: 10, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t0", Text: "ok"},
		{ID: "line10#2", Seq: 10, Role: "user", Kind: proto.KindText, Source: convSrc, Text: "Peer status update"},
		{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Prod is healthy."},
	}
	if QuietBackgroundReply(coalescedBridge, true, true, true) {
		t.Fatal("Carbon P1-2: QuietBackgroundReply suppressed owner turn bridged across tool_result in coalesced entry")
	}
	if got := StrictMainBackgroundCategory(coalescedBridge[:3], coalescedBridge); got != "" {
		t.Fatalf("Carbon P1-2: StrictMainBackgroundCategory detached owner+tool_result+relay entry as %q", got)
	}
}

package inboxcontext

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestDecodeDraftAgentRequestValidation(t *testing.T) {
	t.Run("valid trimmed payload", func(t *testing.T) {
		req, err := DecodeDraftAgentRequest(strings.NewReader(`{
			"instruction": "  Keep it concise and confirm timeline  ",
			"tier": " core ",
			"launcher": " claude ",
			"model": " claude-sonnet-4-6 ",
			"effort": " high ",
			"machine_id": " mac-1 "
		}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.Instruction() != "Keep it concise and confirm timeline" ||
			req.Tier() != "core" || req.Launcher() != "claude" ||
			req.Model() != "claude-sonnet-4-6" || req.Effort() != "high" || req.MachineID() != "mac-1" {
			t.Fatalf("unexpected decoded request: %+v", req)
		}
	})

	t.Run("empty json object is valid", func(t *testing.T) {
		req, err := DecodeDraftAgentRequest(strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.Instruction() != "" || req.Tier() != "" || req.Launcher() != "" {
			t.Fatalf("expected empty fields, got %+v", req)
		}
	})

	cases := []struct {
		name string
		body string
	}{
		{"malformed json", `{`},
		{"trailing token", `{}{}`},
		{"control char in launcher", `{"launcher":"claude\nrm"}`},
		{"control char in tier", `{"tier":"core\t1"}`},
		{"control char in machine_id", `{"machine_id":"box\x001"}`},
		{"nul in instruction", `{"instruction":"hello\u0000world"}`},
		{"overlong instruction", `{"instruction":"` + strings.Repeat("a", maxDraftAgentInstructionRunes+1) + `"}`},
		{"overlong model", `{"model":"` + strings.Repeat("m", maxDraftAgentFieldRunes+1) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeDraftAgentRequest(strings.NewReader(tc.body))
			if !errors.Is(err, ErrDraftAgentBadRequest) {
				t.Fatalf("DecodeDraftAgentRequest(%s) err = %v, want ErrDraftAgentBadRequest", tc.name, err)
			}
		})
	}

	t.Run("invalid utf8 instruction rejected by Validate", func(t *testing.T) {
		req := NewDraftAgentRequest(string([]byte{0xff, 0xfe}), "", "", "", "", "")
		if err := req.Validate(); !errors.Is(err, ErrDraftAgentBadRequest) {
			t.Fatalf("Validate invalid UTF-8 err = %v, want ErrDraftAgentBadRequest", err)
		}
	})
}

func TestDraftAgentTrackerConcurrency(t *testing.T) {
	var nilTracker *DraftAgentTracker
	if nilTracker.TryBegin("a") || nilTracker.Active("a") {
		t.Fatal("nil tracker should return false")
	}
	nilTracker.End("a")
	nilTracker.Drop("a")

	var tr DraftAgentTracker
	if tr.TryBegin("") {
		t.Fatal("empty id should not begin")
	}
	const workers = 16
	var wg sync.WaitGroup
	wins := make(chan int, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if tr.TryBegin("item-1") {
				wins <- idx
			}
		}(i)
	}
	wg.Wait()
	close(wins)
	count := 0
	for range wins {
		count++
	}
	if count != 1 {
		t.Fatalf("TryBegin concurrent wins = %d, want 1", count)
	}
	if !tr.Active("item-1") {
		t.Fatal("expected item-1 active")
	}
	tr.End("item-1")
	if tr.Active("item-1") {
		t.Fatal("expected item-1 inactive after End")
	}
	if !tr.TryBegin("item-1") {
		t.Fatal("expected item-1 reusable after End")
	}
	tr.Drop("item-1")
	if tr.Active("item-1") {
		t.Fatal("expected item-1 inactive after Drop")
	}
}

func TestResolveDraftAgentMachine(t *testing.T) {
	devices := map[string]bool{
		"mac-online":  true,
		"mac-offline": false,
		"srv-online":  true,
		"srv-offline": false,
	}
	lookup := func(id string) (bool, bool) {
		online, ok := devices[id]
		return ok, online
	}

	if got, err := ResolveDraftAgentMachine("mac-online", "srv-online", "", lookup); err != nil || got != "mac-online" {
		t.Fatalf("explicit online = (%q, %v), want mac-online", got, err)
	}
	if _, err := ResolveDraftAgentMachine("does-not-exist", "srv-online", "", lookup); !errors.Is(err, ErrDraftAgentUnknownMachine) {
		t.Fatalf("explicit unknown err = %v, want ErrDraftAgentUnknownMachine", err)
	}
	if _, err := ResolveDraftAgentMachine("mac-offline", "srv-online", "", lookup); !errors.Is(err, ErrDraftAgentNoMachine) {
		t.Fatalf("explicit offline err = %v, want ErrDraftAgentNoMachine", err)
	}
	if got, err := ResolveDraftAgentMachine("", "srv-online", "mac-online", lookup); err != nil || got != "mac-online" {
		t.Fatalf("agentCfg priority = (%q, %v), want mac-online", got, err)
	}
	if got, err := ResolveDraftAgentMachine("", "srv-online", "mac-offline", lookup); err != nil || got != "srv-online" {
		t.Fatalf("fallback to settings when agentCfg offline = (%q, %v), want srv-online", got, err)
	}
	if _, err := ResolveDraftAgentMachine("", "srv-offline", "mac-offline", lookup); !errors.Is(err, ErrDraftAgentNoMachine) {
		t.Fatalf("all offline err = %v, want ErrDraftAgentNoMachine", err)
	}
}

func TestResolveDraftAgentSelection(t *testing.T) {
	validEffort := func(e string) bool { return e == "low" || e == "medium" || e == "high" }

	t.Run("invalid effort rejected before tier lookup", func(t *testing.T) {
		req := NewDraftAgentRequest("", "core", "", "", "turbo", "")
		_, err := ResolveDraftAgentSelection("mac", req, validEffort, func(_, _, _ string) (DraftAgentTierPick, error) {
			t.Fatal("pickTier should not be called on invalid effort")
			return DraftAgentTierPick{}, nil
		}, nil)
		if !errors.Is(err, ErrDraftAgentInvalidEffort) {
			t.Fatalf("err = %v, want ErrDraftAgentInvalidEffort", err)
		}
	})

	t.Run("tier applies defaults and resolves launcher", func(t *testing.T) {
		var checked string
		req := NewDraftAgentRequest("", "core", "", "", "", "")
		sel, err := ResolveDraftAgentSelection("mac", req, validEffort,
			func(tier, launcher, model string) (DraftAgentTierPick, error) {
				if tier != "core" || launcher != "" || model != "" {
					t.Fatalf("unexpected tier args: %q %q %q", tier, launcher, model)
				}
				return NewDraftAgentTierPick("core", "claude", "claude-sonnet-4-6", "medium", "", false), nil
			},
			func(launcher string) error {
				checked = launcher
				return nil
			})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if checked != "claude" || sel.Machine() != "mac" || sel.Tier() != "core" || sel.Launcher() != "claude" || sel.Model() != "claude-sonnet-4-6" || sel.Effort() != "medium" {
			t.Fatalf("unexpected selection: %+v checked=%q", sel, checked)
		}
	})

	t.Run("tier with explicit model override drops incompatible tier default effort", func(t *testing.T) {
		req := NewDraftAgentRequest("", "core", "", "custom-fast", "", "")
		sel, err := ResolveDraftAgentSelection("mac", req, validEffort,
			func(_, _, _ string) (DraftAgentTierPick, error) {
				return NewDraftAgentTierPick("core", "codex", "gpt-5.4", "high", "gpt-5.4-mini", false), nil
			}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if sel.Model() != "gpt-5.4-mini" || sel.Effort() != "" {
			t.Fatalf("expected resolved model without mismatched tier effort, got %+v", sel)
		}
	})

	t.Run("tier error maps to ErrDraftAgentInvalidSelection", func(t *testing.T) {
		req := NewDraftAgentRequest("", "missing", "", "", "", "")
		_, err := ResolveDraftAgentSelection("mac", req, validEffort,
			func(_, _, _ string) (DraftAgentTierPick, error) {
				return DraftAgentTierPick{}, errors.New("unknown tier")
			}, nil)
		if !errors.Is(err, ErrDraftAgentInvalidSelection) {
			t.Fatalf("err = %v, want ErrDraftAgentInvalidSelection", err)
		}
	})

	t.Run("launcher refusal error propagates untouched", func(t *testing.T) {
		sentinel := errors.New("launcher incompatible")
		req := NewDraftAgentRequest("", "", "trae_cli", "", "", "")
		_, err := ResolveDraftAgentSelection("mac", req, validEffort, nil, func(string) error { return sentinel })
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want sentinel", err)
		}
	})
}

func TestFormatDraftAgentModelLabelAndChainText(t *testing.T) {
	if got := FormatDraftAgentModelLabel("core", "claude", "anthropic/claude-sonnet-4-6"); got != "core · claude · claude-sonnet-4-6" {
		t.Fatalf("label = %q", got)
	}
	if got := FormatDraftAgentModelLabel("codex", "CODEX", "gpt-5.4"); got != "codex · gpt-5.4" {
		t.Fatalf("deduped label = %q", got)
	}
	if got := FormatDraftAgentModelLabel("", "", ""); got != "" {
		t.Fatalf("empty label = %q", got)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		withModel := DraftAgentChainText(lang, "dev", "codex", "gpt-5.4")
		if !strings.Contains(withModel, "dev · codex · gpt-5.4") {
			t.Fatalf("lang=%s withModel=%q missing label", lang, withModel)
		}
		withoutModel := DraftAgentChainText(lang, "", "", "")
		if withoutModel == "" || strings.Contains(withoutModel, "{{") {
			t.Fatalf("lang=%s withoutModel=%q invalid", lang, withoutModel)
		}
	}
}

func TestDraftAgentHTTPStatus(t *testing.T) {
	if st, code, retry, ok := DraftAgentHTTPStatus(nil, false, false, false, false, false); !ok || st != http.StatusOK || code != "" || retry {
		t.Fatalf("nil = (%d,%q,%v,%v)", st, code, retry, ok)
	}
	if st, _, _, ok := DraftAgentHTTPStatus(ErrDraftAgentBadRequest, false, false, false, false, false); !ok || st != http.StatusBadRequest {
		t.Fatalf("bad req = (%d,%v)", st, ok)
	}
	if st, _, _, ok := DraftAgentHTTPStatus(ErrDraftAgentUnknownMachine, false, false, false, false, false); !ok || st != http.StatusBadRequest {
		t.Fatalf("unknown machine = (%d,%v)", st, ok)
	}
	if st, code, retry, ok := DraftAgentHTTPStatus(ErrDraftAgentInProgress, false, false, false, false, false); !ok || st != http.StatusConflict || code != "draft_agent_in_progress" || !retry {
		t.Fatalf("in progress = (%d,%q,%v,%v)", st, code, retry, ok)
	}
	if st, code, _, ok := DraftAgentHTTPStatus(errors.New("done"), false, true, false, false, false); !ok || st != http.StatusConflict || code != "inbox_item_done" {
		t.Fatalf("done = (%d,%q,%v)", st, code, ok)
	}
	if st, code, _, ok := DraftAgentHTTPStatus(errors.New("blocked"), false, false, true, false, false); !ok || st != http.StatusUnprocessableEntity || code != assistantwire.CodeInboxReplyPolicyBlocked {
		t.Fatalf("blocked = (%d,%q,%v)", st, code, ok)
	}
	if st, _, retry, ok := DraftAgentHTTPStatus(ErrDraftAgentNoMachine, false, false, false, false, false); !ok || st != http.StatusServiceUnavailable || !retry {
		t.Fatalf("no machine = (%d,%v,%v)", st, retry, ok)
	}
	if _, _, _, ok := DraftAgentHTTPStatus(errors.New("other"), false, false, false, false, false); ok {
		t.Fatal("unknown error should return ok=false")
	}
}

func TestAgentSourceRefAndRenderDraftAgentPrompt(t *testing.T) {
	lark := NewLarkAgentSourceRef("oc_1", 2, 1)
	var a prompts.InboxAgent
	lark.ApplyToInboxAgent(&a)
	if a.Lark == nil || a.Lark.FeedID != "oc_1" || a.Lark.Account != 2 {
		t.Fatalf("lark ApplyToInboxAgent = %+v", a.Lark)
	}
	larkDefault := NewLarkAgentSourceRef("oc_1", 1, 1)
	var da prompts.InboxDraftAgent
	larkDefault.ApplyToDraftAgent(&da)
	if da.Lark == nil || da.Lark.Account != 0 {
		t.Fatalf("default account should omit Account, got %+v", da.Lark)
	}

	for _, ref := range []AgentSourceRef{
		NewDocAgentSourceRef("https://docs.example/1", true),
		NewMomentAgentSourceRef("post-1"),
		NewConnectorAgentSourceRef("chatconn", "https://chat.example/1", "Reply to Alice", "ChatConn", "conn", "src"),
		NewMailAgentSourceRef("acc-1", "INBOX", 42),
	} {
		var ia prompts.InboxAgent
		var id prompts.InboxDraftAgent
		ref.ApplyToInboxAgent(&ia)
		ref.ApplyToDraftAgent(&id)
	}

	out := RenderDraftAgentPrompt(
		"en", "Alex", "evt-1", "Project Alpha",
		prompts.InboxItem{Language: "en", Kind: "dm", Context: "Alice: Ready for Friday?"},
		NewConnectorAgentSourceRef("chatconn", "https://chat.example/1", "Reply to Alice", "ChatConn", "", ""),
		&prompts.InboxDraftContext{Now: "2026-12-12 09:00 (Sat)", PersonName: "Alice", PersonInfo: "Alice — Tech Lead"},
		"Prefer direct answers",
		nil,
		"Confirm Friday release",
		"/tmp/kb",
		"chat:alpha",
		[]string{"Sounds good, shipping Friday.", "[Image]"},
		"Short and direct.",
		"Friendly engineering tone",
		nil, nil,
	)
	for _, want := range []string{"Project Alpha", "Alice — Tech Lead", "Confirm Friday release", "Sounds good, shipping Friday.", "Short and direct.", "Friendly engineering tone", "kb_search"} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered prompt missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[Image]") {
		t.Fatalf("placeholder sample should be filtered out:\n%s", out)
	}
	restricted := RenderDraftAgentPrompt("en", "Alex", "evt-1", "Project Alpha",
		prompts.InboxItem{Language: "en", Kind: "dm", Context: "Alice: Ping"},
		AgentSourceRef{}, nil, "", nil, "", "", "", nil, "", "", nil, nil)
	if strings.Contains(restricted, "kb_search") {
		t.Fatalf("restricted prompt without KnowledgeDir must not suggest kb_search:\n%s", restricted)
	}
}

func TestChainHelpers(t *testing.T) {
	chain := []string{"received", "instructed", "handling", "handling", "handling"}
	trimmed := TrimChain(chain, 3, func(s string) string { return s }, "confirmed", "rejected", "instructed")
	if len(trimmed) != 3 || trimmed[0] != "instructed" {
		t.Fatalf("TrimChain preserved instruction = %v", trimmed)
	}
	consumed := []string{"instructed", "confirmed", "handling", "handling", "handling"}
	trimmed2 := TrimChain(consumed, 3, func(s string) string { return s }, "confirmed", "rejected", "instructed")
	if len(trimmed2) != 3 || trimmed2[0] != "handling" {
		t.Fatalf("TrimChain consumed instruction = %v", trimmed2)
	}

	if TierWord(i18n.En, "action") == "" || TierWord(i18n.En, "fyi") == "" || TierWord(i18n.En, "noise") == "" {
		t.Fatal("TierWord returned empty")
	}
	if !strings.Contains(ReceivedText(i18n.En, false, 2, "Alice"), "Alice") || ReceivedText(i18n.En, true, 1, "") == "" {
		t.Fatal("ReceivedText unexpected output")
	}
	if DoneChainKey("user", "manager", "aged", "sup") != "done_user" ||
		DoneChainKey("manager", "manager", "aged", "sup") != "done_manager" ||
		DoneChainKey("superseded", "manager", "aged", "sup") != "sup" ||
		DoneChainKey("unknown", "manager", "aged", "sup") != "" {
		t.Fatal("DoneChainKey mismatch")
	}
	if SentChainKey(true, false, false) != "sent_lark" || SentChainKey(false, true, false) != "sent_mail" ||
		SentChainKey(false, false, true) != "sent_comment" || SentChainKey(false, false, false) != "sent_reply" {
		t.Fatal("SentChainKey mismatch")
	}
	if ItemStatus(false, "action", false, "", false, "", false) != "" ||
		ItemStatus(true, "noise", false, "", false, "", false) != "noise" ||
		ItemStatus(true, "fyi", true, "reply", false, "", false) != "action" ||
		ItemStatus(true, "action", false, "", true, "looking", false) != "working" ||
		ItemStatus(true, "action", false, "", true, "looking", true) != "action" ||
		ItemStatus(true, "fyi", false, "", false, "", false) != "fyi" {
		t.Fatal("ItemStatus mismatch")
	}

	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	batch, nextFails, nextRetry := RuledDueBatch([]time.Time{now.Add(-2 * time.Minute), now.Add(-time.Minute)}, now, time.Time{}, 0, time.Minute, time.Hour, 1, func(ts time.Time) time.Time { return ts })
	if len(batch) != 1 || !batch[0].Equal(now.Add(-time.Minute)) || nextFails != 1 || !nextRetry.Equal(now.Add(time.Minute)) {
		t.Fatalf("RuledDueBatch = (%v, %d, %v)", batch, nextFails, nextRetry)
	}

	st, why, tier, sum, _, urg := TriageOutcome(i18n.En, false, false, false, false, "action", "Summary", "Reason", true, func(s string, _ int) string { return s })
	if st != "" || why != "" || tier != "action" || sum != "Summary" || !urg {
		t.Fatalf("TriageOutcome ok = (%q,%q,%q,%q,%v)", st, why, tier, sum, urg)
	}
	if st, _, _, _, _, _ := TriageOutcome(i18n.En, true, true, false, false, "", "", "", false, nil); st != "paused" {
		t.Fatalf("TriageOutcome paused = %q", st)
	}
	if CleanSourceName(i18n.En, "lark", "") == "" || CleanSourceName(i18n.En, "custom", " My App ") != "My App" || CleanSourceName(i18n.En, "custom", "") != "custom" {
		t.Fatal("CleanSourceName mismatch")
	}
	if got := ClampReceivedAt(now.Add(5*time.Minute), now, now.Add(-time.Minute)); !got.Equal(now) {
		t.Fatalf("ClampReceivedAt future = %v", got)
	}
	if got := ClampReceivedAt(now.Add(-5*time.Minute), now, now.Add(-time.Minute)); !got.Equal(now.Add(-time.Minute)) {
		t.Fatalf("ClampReceivedAt monotonic = %v", got)
	}
	if FirstNewMailUID([]uint32{1, 2, 3}, []uint32{1, 2}) != 3 || FirstNewMailUID([]uint32{1, 2}, []uint32{1, 2}) != 2 || FirstNewMailUID(nil, nil) != 0 {
		t.Fatal("FirstNewMailUID mismatch")
	}
	if got := TailSlice([]int{1, 2, 3, 4}, 2); len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("TailSlice = %v", got)
	}
	if got, added := AppendUniqueCapped([]string{"a"}, 2, func(s string) bool { return s == "a" }, "a"); added || len(got) != 1 {
		t.Fatalf("AppendUniqueCapped dup = (%v,%v)", got, added)
	}
	if seed := ReplySendIDSeed("id1", "hi", "ABC", true, nil, nil); seed != "send\nid1\nabc" {
		t.Fatalf("ReplySendIDSeed = %q", seed)
	}
	if !ShouldRetriageStale(true, "action", 1, 3, "ctx", "m1", "m1", false, false, false, false, false, false, false, false, false) {
		t.Fatal("ShouldRetriageStale should be true")
	}
	if req, err := DecodeRefreshRequest(strings.NewReader("")); err != nil || req.Round != assistantwire.RoundFull {
		t.Fatalf("DecodeRefreshRequest empty = (%+v, %v)", req, err)
	}
	if _, err := DecodeRefreshRequest(strings.NewReader(`{"unknown":1}`)); err == nil {
		t.Fatal("DecodeRefreshRequest should reject unknown field")
	}
	if st, code := DraftQuickHTTPStatus(false, false, false, true, false, false); st != http.StatusServiceUnavailable || code != assistantwire.CodeModelUnavailable {
		t.Fatalf("DraftQuickHTTPStatus = (%d, %q)", st, code)
	}
	if st, code, _, ok := ReplyCodedError(i18n.En, false, false, false, false, true); !ok || st != http.StatusConflict || code != "inbox_item_done" {
		t.Fatalf("ReplyCodedError = (%d, %q, %v)", st, code, ok)
	}
	if text, detail := TriagedEntryCopy(i18n.En, "assistant-inbox_chain.triaged", "action", "needs sign-off"); text == "" || !strings.Contains(detail, "needs sign-off") {
		t.Fatalf("TriagedEntryCopy = (%q, %q)", text, detail)
	}
	if NeedsTriagedEntry([]string{"triaged:A"}, "triaged", "A", func(s string) string { return strings.Split(s, ":")[0] }, func(s string) string { return strings.Split(s, ":")[1] }) {
		t.Fatal("NeedsTriagedEntry should be false for identical text")
	}
	if SourceLinkURL("", "https://doc.example") != "https://doc.example" || SourceLinkURL("https://conn.example", "https://doc.example") != "https://conn.example" {
		t.Fatal("SourceLinkURL mismatch")
	}
	if HandlingChainKey(nil) != "assistant-inbox_chain.handling" || HandlingChainKey([]bool{true}) != "assistant-inbox_chain.handling_reused" {
		t.Fatal("HandlingChainKey mismatch")
	}
	if NormalizeClientOp("  ID-1 ", "seed", func(s string) bool { return s == "id-1" }, func(string) string { return "fallback" }) != "id-1" {
		t.Fatal("NormalizeClientOp mismatch")
	}
	if note := RenderHandoffNote(prompts.NoteSent, "Alex", "id-1", "", "en", "Done", "", "", "", false, false); !strings.Contains(note, "id-1") {
		t.Fatalf("RenderHandoffNote = %q", note)
	}
	if mapped := MapSlice([]int{1, 2}, func(v int) int { return v * 2 }); len(mapped) != 2 || mapped[1] != 4 {
		t.Fatalf("MapSlice = %v", mapped)
	}
	if copied := CloneSanitizedChain([]int{1, 2}, func(v *int) { *v += 10 }); copied[0] != 11 || copied[1] != 12 {
		t.Fatalf("CloneSanitizedChain = %v", copied)
	}
}

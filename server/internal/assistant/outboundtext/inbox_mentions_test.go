package outboundtext_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestInboxMentionRefAndFormatControl(t *testing.T) {
	for _, good := range []string{"101", "ou_synthetic_1", "all", "user-42"} {
		if !outboundtext.ValidInboxMentionRef(good) {
			t.Errorf("ValidInboxMentionRef(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"",
		"   ",
		" 101",
		"101\n",
		"101 202",
		"ou_\u200b1",
		"ou_\x7f1",
		strings.Repeat("a", 129),
	} {
		if outboundtext.ValidInboxMentionRef(bad) {
			t.Errorf("ValidInboxMentionRef(%q) = true, want false", bad)
		}
	}
	if !outboundtext.HasInboxFormatControlRune("Ali\u200bce") {
		t.Error("expected Cf rune to be detected")
	}
	if outboundtext.HasInboxFormatControlRune("Alice Chen") {
		t.Error("unexpected Cf rune in plain name")
	}
}

func TestNormalizeReplyMentionsRejectsInvalidBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		mentions []connectorwire.InboxMention
	}{
		{"missing in text", "Looks good", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}}},
		{"prefix only", "@AliceSmith looks good", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}}},
		{"inline code only", "See `@Alice` in code", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}}},
		{"fenced code only", "```\n@Alice\n```", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}}},
		{"tilde fenced code only", "~~~\n@Alice\n~~~", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"single line triple backtick inline code", "```@Alice```", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"link label only", "[ping @Alice](https://example.com/a)", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}}},
		{"markdown link nested brackets", "[见 [1] @Alice](https://example.com)", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"markdown link balanced URL parens", "[ping @Alice](https://en.wikipedia.org/wiki/Foo_(bar))", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"cc prefix", "cc@Alice please check", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"email address", "mail user@Alice.example.com", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"dot prefix", "1.@Alice please check", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"non-CJK letter prefix", "café@Alice please check", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"NFD combining mark prefix", "cafe\u0301@Alice please check", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"bare URL userinfo", "see https://u@Alice/path", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"bare URL path", "see https://example.com/@Alice", []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}}},
		{"raw at tag alongside mentions", `<at user_id="ou_synthetic_1">Alice</at> @Alice`, []connectorwire.InboxMention{{ID: "ou_synthetic_1", Name: "Alice"}}},
		{"unicode Cf in name", "Hi @Ali\u200bce", []connectorwire.InboxMention{{ID: "ou_synthetic_1", Name: "Ali\u200bce"}}},
		{"duplicate name different id", "@Alice looks good", []connectorwire.InboxMention{{ID: "101", Name: "Alice"}, {ID: "102", Name: "Alice"}}},
		{"all case-fold conflict", "@all @ALL hi", []connectorwire.InboxMention{{ID: "all", Name: "all"}, {ID: "ALL", Name: "ALL"}}},
		{"at in name", "@@Alice looks good", []connectorwire.InboxMention{{ID: "101", Name: "@Alice"}}},
		{"empty id", "@Alice looks good", []connectorwire.InboxMention{{ID: "   ", Name: "Alice"}}},
		{"longer name consumes shorter prefix", "@Alice Chen please check", []connectorwire.InboxMention{{ID: "ou_synthetic_1", Name: "Alice"}, {ID: "ou_synthetic_2", Name: "Alice Chen"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := outboundtext.NormalizeReplyMentions(tc.text, tc.mentions); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}
}

func TestNormalizeAndActiveReplyMentions(t *testing.T) {
	got, err := outboundtext.NormalizeReplyMentions("请@Alice今天看下，抄送@Bob确认", []connectorwire.InboxMention{
		{ID: "101", Name: "Alice"},
		{ID: "101", Name: "Alice"},
		{ID: "202", Name: "Bob"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []connectorwire.InboxMention{{ID: "101", Name: "Alice"}, {ID: "202", Name: "Bob"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !outboundtext.MentionPresentInText("请@Alice今天看下", "Alice") {
		t.Error("expected MentionPresentInText true for CJK boundary")
	}
	if outboundtext.MentionPresentInText("See `@Alice`", "Alice") {
		t.Error("expected MentionPresentInText false inside inline code")
	}

	pruned := outboundtext.ActiveReplyMentions("@Alice Chen only", []connectorwire.InboxMention{
		{ID: "101", Name: "Alice"},
		{ID: "102", Name: "Alice Chen"},
	})
	wantPruned := []connectorwire.InboxMention{{ID: "102", Name: "Alice Chen"}}
	if !slices.Equal(pruned, wantPruned) {
		t.Fatalf("ActiveReplyMentions = %+v, want %+v", pruned, wantPruned)
	}
}

func TestInboxSuggestAndSendBoundaryParity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		mentions []connectorwire.InboxMention
	}{
		{
			name:     "CJK leading and trailing prose with numeric user_id",
			text:     "请@Alice今天看下，抄送@Bob确认",
			mentions: []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}, {ID: "ou_synthetic_2", Name: "Bob"}},
		},
		{
			name:     "CJK punctuation leading boundaries",
			text:     "（@Alice）确认下：@Bob、@all",
			mentions: []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}, {ID: "ou_synthetic_2", Name: "Bob"}, {ID: "all", Name: "all"}},
		},
		{
			name:     "ASCII parens and overlapping names both present",
			text:     "(@Alice Chen) and @Alice please review",
			mentions: []connectorwire.InboxMention{{ID: "ou_synthetic_1", Name: "Alice"}, {ID: "7000000000000000001", Name: "Alice Chen"}},
		},
		{
			name:     "bare URL before Chinese punctuation and comma releases mention",
			text:     "文档看 https://example.com/doc，@Alice看下；另见 https://example.com/doc,@Bob",
			mentions: []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}, {ID: "ou_synthetic_2", Name: "Bob"}},
		},
		{
			name:     "circled digits, single-line triple-backtick code, and non-at tag release prose mentions",
			text:     "①@Alice ②@Bob\n```@Bob```\n<at-foo> @Carol </at-foo>",
			mentions: []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice"}, {ID: "ou_synthetic_2", Name: "Bob"}, {ID: "ou_synthetic_3", Name: "Carol"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			norm, err := outboundtext.NormalizeReplyMentions(tc.text, tc.mentions)
			if err != nil {
				t.Fatalf("NormalizeReplyMentions rejected valid draft %q: %v", tc.text, err)
			}
			validated, err := outboundtext.ValidateInboxMentions(norm)
			if err != nil {
				t.Fatalf("ValidateInboxMentions failed: %v", err)
			}
			plugText, plugMentions, plugErr := outboundtext.ScanInboxProseMentions(tc.text, validated, false)
			if plugErr != nil || plugText != tc.text || len(plugMentions) != len(norm) {
				t.Fatalf("plugin scan dropped mentions: got %+v err=%v", plugMentions, plugErr)
			}
			cliText, cliMentions, cliErr := outboundtext.ScanInboxProseMentions(tc.text, validated, true)
			if cliErr != nil {
				t.Fatalf("larkcli scan err=%v", cliErr)
			}
			for _, m := range norm {
				idStr := string(m.ID)
				if outboundtext.IsNumericMentionUserID(idStr) {
					if gotTag := `<at user_id="` + idStr + `">`; strings.Contains(cliText, gotTag) {
						t.Fatalf("larkcli emitted illegal numeric <at> XML %q in %q", gotTag, cliText)
					}
					if !slices.ContainsFunc(cliMentions, func(cm connectorwire.OutboundMention) bool { return cm.Ref == idStr }) {
						t.Fatalf("larkcli bound mentions dropped numeric Ref %q: %+v", idStr, cliMentions)
					}
				}
			}
		})
	}
}

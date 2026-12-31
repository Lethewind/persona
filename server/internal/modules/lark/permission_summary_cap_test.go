package lark

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func summaryOfRunes(n int) string {
	return strings.Repeat("s", n)
}

func summaryCapNotice(reason string, original int) string {
	return strings.TrimPrefix(i18n.T(i18n.En, "assistant-feishu_cards.message_preview_truncated",
		i18n.Args{"reason": reason, "original": original}), "\n\n")
}

// TestPermissionSummaryCapMetadataAndRendering covers the structured summary-cap
// truncation metadata an outward permission card records when its summary exceeds
// maxPermissionSummaryRunes, across every rendered preview shape and boundary.
func TestPermissionSummaryCapMetadataAndRendering(t *testing.T) {
	view := outwardGateView()
	fullPreview := func() *proto.ApprovalMessagePreview {
		return &proto.ApprovalMessagePreview{
			Channel:       "message_send",
			Operation:     "send",
			TargetName:    "Release chat",
			SenderLabel:   "Persona Bot",
			Body:          "Complete outgoing body",
			OriginalRunes: len([]rune("Complete outgoing body")),
		}
	}

	cases := []struct {
		name string
		ix   func() (proto.Interaction, *proto.ApprovalMessagePreview)
		// wantCapped means the summary-cap metadata applies.
		wantCapped bool
		// wantAllow means the card offers approve controls.
		wantAllow bool
		// wantReason and wantOriginal are the expected truncation notice when the
		// effective preview is truncated.
		wantReason   string
		wantOriginal int
		wantSummary  string
	}{
		{
			name: "outward nil preview over cap synthesizes metadata",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				ix := outwardGateInteraction("message_send", nil, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 1)
				return ix, nil
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationSummary,
			wantOriginal: maxPermissionSummaryRunes + 1,
		},
		{
			name: "outward untruncated preview over cap records summary cap",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				p := fullPreview()
				ix := outwardGateInteraction("message_send", p, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 120)
				return ix, p
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationSummary,
			wantOriginal: maxPermissionSummaryRunes + 120,
		},
		{
			name: "outward truncated preview keeps preview cap reason and original runes",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				p := fullPreview()
				p.Body = "Partial body"
				p.Truncated = true
				p.TruncationReason = proto.MessagePreviewTruncationPreview
				p.OriginalRunes = 8001
				ix := outwardGateInteraction("larkx_send", p, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 50)
				return ix, p
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationPreview,
			wantOriginal: 8001,
		},
		{
			name: "outward truncated preview keeps transport cap reason and original runes",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				p := fullPreview()
				p.Truncated = true
				p.TruncationReason = proto.MessagePreviewTruncationTransport
				p.OriginalRunes = 7200
				ix := outwardGateInteraction("message_send", p, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 1)
				return ix, p
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationTransport,
			wantOriginal: 7200,
		},
		{
			name: "outward truncated preview keeps card cap reason and original runes",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				p := fullPreview()
				p.Body = strings.Repeat("c", 2000)
				p.Truncated = true
				p.TruncationReason = proto.MessagePreviewTruncationCard
				p.OriginalRunes = 5100
				ix := outwardGateInteraction("message_send", p, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 10)
				return ix, p
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationCard,
			wantOriginal: 5100,
		},
		{
			name: "outward truncated preview fills missing reason and original runes",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				p := fullPreview()
				p.Truncated = true
				p.TruncationReason = ""
				p.OriginalRunes = 0
				ix := outwardGateInteraction("message_send", p, "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 7)
				return ix, p
			},
			wantCapped:   true,
			wantReason:   proto.MessagePreviewTruncationSummary,
			wantOriginal: maxPermissionSummaryRunes + 7,
		},
		{
			name: "exactly max summary runes stays unclipped and approvable",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				ix := outwardGateInteraction("message_send", fullPreview(), "", false)
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes)
				return ix, ix.MessagePreview
			},
			wantCapped: false,
			wantAllow:  true,
		},
		{
			name: "non-outward card over cap is unaffected",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				ix := proto.Interaction{
					ID: "ix_bash_long_summary", Kind: proto.IxPermission, ToolName: "Bash",
					Summary: summaryOfRunes(maxPermissionSummaryRunes + 100), CreatedAt: time.Now().UTC(),
				}
				return ix, nil
			},
			wantCapped:  false,
			wantAllow:   true,
			wantSummary: strings.TrimSpace(i18n.T(i18n.En, "assistant-feishu_cards.clipped")),
		},
		{
			name: "exact proposal over cap stays unclipped and approvable",
			ix: func() (proto.Interaction, *proto.ApprovalMessagePreview) {
				ix := outwardGateInteraction("owner_action_item", nil, "", false)
				ix.OutwardWrite = true
				ix.OwnerProposal = true
				ix.ApprovalBatchID = "batch_1"
				ix.ApprovalItemID = "item_1"
				ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 500)
				return ix, nil
			},
			wantCapped: false,
			wantAllow:  true,
			// The view has ExactProposal false on purpose: rendering and the
			// callback share the ix-level exact-proposal predicate.
			wantSummary: summaryOfRunes(maxPermissionSummaryRunes + 500),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix, original := tc.ix()
			var originalCopy proto.ApprovalMessagePreview
			if original != nil {
				originalCopy = *original
			}
			eff := effectivePermissionPreview(ix)
			if tc.wantCapped {
				if eff == nil {
					t.Fatal("effective preview is nil for a capped summary")
				}
				if original != nil && eff == ix.MessagePreview {
					t.Fatal("effective preview must be a copy, not the caller's preview")
				}
				if !eff.Truncated || eff.TruncationReason != tc.wantReason || eff.OriginalRunes != tc.wantOriginal {
					t.Fatalf("effective preview = %+v, want truncated reason=%q original=%d", eff, tc.wantReason, tc.wantOriginal)
				}
				if original != nil && !reflect.DeepEqual(*original, originalCopy) {
					t.Fatalf("caller preview mutated: got %+v, want %+v", *original, originalCopy)
				}
				if original == nil && ix.MessagePreview != nil {
					t.Fatalf("nil caller preview became %+v", ix.MessagePreview)
				}
			} else if eff != ix.MessagePreview {
				t.Fatalf("effective preview changed for a non-capped card: %+v", eff)
			}

			js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
			if got := hasAllowCallback(root); got != tc.wantAllow {
				t.Fatalf("allow present=%v, want %v: %s", got, tc.wantAllow, js)
			}
			if tc.wantAllow {
				for _, key := range []string{"assistant-feishu_cards.outward_body_in_app"} {
					if strings.Contains(js, i18n.T(i18n.En, key)) && ix.IsOutwardCard() && !exactOwnerProposal(ix) {
						t.Fatalf("approvable card must not show %s: %s", key, js)
					}
				}
			} else {
				if findFormElementByName(root, "permission", "permission_allow") != nil ||
					findFormElementByName(root, "permission", "permission_always") != nil {
					t.Fatalf("blocked card still renders form allow submit: %s", js)
				}
				if !strings.Contains(js, `"allow":"0"`) {
					t.Fatalf("blocked card must keep deny: %s", js)
				}
				if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
					t.Fatalf("blocked card missing outward_body_in_app note: %s", js)
				}
			}
			if tc.wantCapped {
				notice := summaryCapNotice(tc.wantReason, tc.wantOriginal)
				if got := strings.Count(js, "truncated: "+tc.wantReason); got != 1 {
					t.Fatalf("truncation notice appears %d times, want 1: %s", got, js)
				}
				if !strings.Contains(js, notice) {
					t.Fatalf("card missing structured truncation notice %q: %s", notice, js)
				}
			} else if strings.Contains(js, "truncated: "+proto.MessagePreviewTruncationSummary) {
				t.Fatalf("non-capped card must not show summary_cap notice: %s", js)
			}
			if tc.wantSummary != "" && !strings.Contains(js, tc.wantSummary) {
				t.Fatalf("card missing expected summary marker %q: %s", tc.wantSummary, js)
			}
		})
	}
}

// TestPermissionSummaryCapRendersInEveryPermissionBranch checks the fields, interactive
// (sender options and editable text) and default rendering branches all show the
// summary-cap notice once and hide every approval control.
func TestPermissionSummaryCapRendersInEveryPermissionBranch(t *testing.T) {
	long := summaryOfRunes(maxPermissionSummaryRunes + 30)
	body := "Complete outgoing body"
	preview := func() *proto.ApprovalMessagePreview {
		return &proto.ApprovalMessagePreview{
			Channel: "message_send", Operation: "send", TargetName: "Release chat",
			Body: body, OriginalRunes: len([]rune(body)),
		}
	}
	view := outwardGateView()
	branches := []struct {
		name   string
		mutate func(*proto.Interaction)
	}{
		{
			name: "default",
			mutate: func(ix *proto.Interaction) {
				ix.MessagePreview = preview()
			},
		},
		{
			name: "sender options",
			mutate: func(ix *proto.Interaction) {
				key := proto.SenderKey("chat:bot")
				ix.SenderOptions = []proto.SenderOption{{Key: key, Label: "Team Bot", Identity: proto.OutboundIdentityBot}}
				ix.DefaultSender = key
				ix.MessagePreview = preview()
			},
		},
		{
			name: "editable text",
			mutate: func(ix *proto.Interaction) {
				ix.EditableText = "Editable draft"
				ix.MessagePreview = preview()
			},
		},
		{
			name: "fields",
			mutate: func(ix *proto.Interaction) {
				ix.Fields = []proto.Field{{Key: "project", Label: "Project", Placeholder: "Name"}}
			},
		},
		{
			name: "fields with preview",
			mutate: func(ix *proto.Interaction) {
				ix.Fields = []proto.Field{{Key: "project", Label: "Project", Placeholder: "Name"}}
				ix.MessagePreview = preview()
			},
		},
	}
	for _, tc := range branches {
		t.Run(tc.name, func(t *testing.T) {
			ix := outwardGateInteraction("message_send", nil, "", false)
			ix.Summary = long
			tc.mutate(&ix)
			js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
			if hasAllowCallback(root) {
				t.Fatalf("branch offered allow: %s", js)
			}
			if findFormElementByName(root, "permission", "permission_allow") != nil ||
				findFormElementByName(root, "permission", "permission_always") != nil {
				t.Fatalf("branch rendered form allow controls: %s", js)
			}
			if strings.Contains(js, `"always":"1"`) {
				t.Fatalf("branch rendered always allow: %s", js)
			}
			if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
				t.Fatalf("branch missing outward_body_in_app note: %s", js)
			}
			if !strings.Contains(js, `"allow":"0"`) {
				t.Fatalf("branch lost deny: %s", js)
			}
			notice := summaryCapNotice(proto.MessagePreviewTruncationSummary, len([]rune(strings.TrimSpace(long))))
			if got := strings.Count(js, "truncated: "+proto.MessagePreviewTruncationSummary); got != 1 {
				t.Fatalf("summary_cap notice count = %d, want 1: %s", got, js)
			}
			if !strings.Contains(js, notice) {
				t.Fatalf("branch missing summary_cap notice %q: %s", notice, js)
			}
		})
	}
}

// TestPermissionSummaryCapCallbackGate verifies the allow callback rejects every
// summary-capped card without recording a decision while deny still succeeds, and
// boundary/non-outward/exact-proposal cards approve normally.
func TestPermissionSummaryCapCallbackGate(t *testing.T) {
	openToast := i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")
	long := summaryOfRunes(maxPermissionSummaryRunes + 1)
	body := "Complete outgoing body"
	preview := func() *proto.ApprovalMessagePreview {
		return &proto.ApprovalMessagePreview{
			Channel: "message_send", Operation: "send", TargetName: "Release chat",
			Body: body, OriginalRunes: len([]rune(body)),
		}
	}

	blocked := map[string]proto.Interaction{
		"outward default branch": func() proto.Interaction {
			ix := outwardGateInteraction("message_send", preview(), "", false)
			ix.Summary = long
			return ix
		}(),
		"outward sender branch": func() proto.Interaction {
			key := proto.SenderKey("chat:bot")
			ix := outwardGateInteraction("message_send", preview(), "", true)
			ix.DefaultSender = key
			ix.Summary = long
			return ix
		}(),
		"outward editable branch": func() proto.Interaction {
			ix := outwardGateInteraction("message_send", preview(), "Editable draft", false)
			ix.Summary = long
			return ix
		}(),
		"outward fields branch": func() proto.Interaction {
			ix := outwardGateInteraction("message_send", nil, "", false)
			ix.Fields = []proto.Field{{Key: "project", Label: "Project"}}
			ix.Summary = long
			return ix
		}(),
		"outward nil preview over cap": func() proto.Interaction {
			ix := outwardGateInteraction("larkx_send", nil, "Editable draft", false)
			ix.Summary = long
			return ix
		}(),
	}
	for name, ix := range blocked {
		t.Run(name, func(t *testing.T) {
			for _, callback := range []map[string]any{
				{"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)},
				{"a": "ix", "id": ix.ID, "allow": "1", "always": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)},
			} {
				s, c := setupCardActionTest(t, i18n.En, ix)
				ev := makeCardActionEvent(t, callback, map[string]any{})
				resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_summary_cap"})
				if err != nil {
					t.Fatalf("allow press error: %v", err)
				}
				if len(s.ch().resolved) != 0 {
					t.Fatalf("allow on summary-capped card resolved %d times: %+v", len(s.ch().resolved), s.ch().resolved)
				}
				if resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != openToast {
					t.Fatalf("allow toast = %+v, want warning %q", resp, openToast)
				}
				b := c.fbot()
				b.mu.Lock()
				_, pending := b.cards[ix.ID]
				b.mu.Unlock()
				if !pending {
					t.Fatal("blocked allow consumed the card; it must stay pending")
				}
			}

			s, c := setupCardActionTest(t, i18n.En, ix)
			denyEv := makeCardActionEvent(t, map[string]any{
				"a": "ix", "id": ix.ID, "allow": "0", "created_at": ix.CreatedAt.Format(time.RFC3339Nano),
			}, map[string]any{})
			denyResp, err := c.FeishuAction(context.Background(), FeishuAction{Event: denyEv, Action: "act_summary_cap_deny"})
			if err != nil {
				t.Fatalf("deny press error: %v", err)
			}
			if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || *s.ch().resolved[0].r.Allow {
				t.Fatalf("deny did not record a rejection: %+v", s.ch().resolved)
			}
			if denyResp == nil || denyResp.Toast == nil || denyResp.Toast.Type != "success" {
				t.Fatalf("deny response = %+v, want success", denyResp)
			}
		})
	}

	allowed := map[string]proto.Interaction{
		"exactly max summary runes": func() proto.Interaction {
			ix := outwardGateInteraction("message_send", preview(), "", false)
			ix.Summary = summaryOfRunes(maxPermissionSummaryRunes)
			return ix
		}(),
		"non-outward over cap": {
			ID: "ix_bash_summary_cap", Kind: proto.IxPermission, ToolName: "Bash",
			Summary: summaryOfRunes(maxPermissionSummaryRunes + 100), CreatedAt: time.Now().UTC(),
		},
		"exact proposal over cap": func() proto.Interaction {
			ix := outwardGateInteraction("owner_action_item", nil, "", false)
			ix.OutwardWrite = true
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_1"
			ix.ApprovalItemID = "item_1"
			ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 500)
			return ix
		}(),
	}
	for name, ix := range allowed {
		t.Run(name, func(t *testing.T) {
			s, c := setupCardActionTest(t, i18n.En, ix)
			ev := makeCardActionEvent(t, map[string]any{
				"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano),
			}, map[string]any{})
			if _, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_summary_cap_allow"}); err != nil {
				t.Fatalf("allow press error: %v", err)
			}
			if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || !*s.ch().resolved[0].r.Allow {
				t.Fatalf("card must still resolve allow: %+v", s.ch().resolved)
			}
		})
	}
}

// TestPermissionSummaryCapDoesNotMutateCallerPreview checks repeated rendering and
// metadata projection leave the caller's preview pointer and contents unchanged.
func TestPermissionSummaryCapDoesNotMutateCallerPreview(t *testing.T) {
	preview := &proto.ApprovalMessagePreview{
		Channel:       "message_send",
		Operation:     "send",
		TargetName:    "Release chat",
		Mentions:      []string{"Alice"},
		Attachments:   []string{"report.pdf"},
		Body:          "Complete outgoing body",
		OriginalRunes: 22,
	}
	snapshot := *preview
	snapshot.Mentions = append([]string(nil), preview.Mentions...)
	snapshot.Attachments = append([]string(nil), preview.Attachments...)
	ix := outwardGateInteraction("message_send", preview, "", false)
	ix.Summary = summaryOfRunes(maxPermissionSummaryRunes + 25)
	view := outwardGateView()

	for i := 0; i < 2; i++ {
		eff := effectivePermissionPreview(ix)
		if eff == nil || eff == preview {
			t.Fatalf("call %d: effective preview must be a non-nil copy", i)
		}
		if !eff.Truncated || eff.TruncationReason != proto.MessagePreviewTruncationSummary || eff.OriginalRunes != maxPermissionSummaryRunes+25 {
			t.Fatalf("call %d: effective preview = %+v", i, eff)
		}
		_, _ = parseCardMap(t, interactionCard(i18n.En, ix, view))
		if !reflect.DeepEqual(*preview, snapshot) {
			t.Fatalf("call %d: caller preview mutated: got %+v, want %+v", i, *preview, snapshot)
		}
		if ix.MessagePreview != preview {
			t.Fatalf("call %d: ix.MessagePreview pointer replaced", i)
		}
	}

	var nilIx = outwardGateInteraction("message_send", nil, "", false)
	nilIx.Summary = summaryOfRunes(maxPermissionSummaryRunes + 1)
	eff := effectivePermissionPreview(nilIx)
	if eff == nil || eff.Truncated != true || eff.TruncationReason != proto.MessagePreviewTruncationSummary ||
		eff.OriginalRunes != maxPermissionSummaryRunes+1 || eff.Body != "" || eff.TargetName != "" {
		t.Fatalf("metadata-only preview = %+v", eff)
	}
	if nilIx.MessagePreview != nil {
		t.Fatalf("nil preview field was populated: %+v", nilIx.MessagePreview)
	}
}

// TestPermissionSummaryCapCompositeBodyOverCardLimit covers a summary-capped outward card
// whose untruncated preview body alone exceeds maxMessagePreviewRunes. The card records
// card_cap with the real body rune count, never the summary length, and the allow callback
// stays blocked while deny still resolves.
func TestPermissionSummaryCapCompositeBodyOverCardLimit(t *testing.T) {
	const (
		summaryLen = maxPermissionSummaryRunes + 500
		bodyLen    = maxMessagePreviewRunes + 100
	)
	body := strings.Repeat("b", bodyLen)
	openToast := i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")
	view := outwardGateView()

	for _, original := range []int{0, bodyLen} {
		t.Run(fmt.Sprintf("original_runes_%d", original), func(t *testing.T) {
			preview := &proto.ApprovalMessagePreview{
				Channel:       "message_send",
				Operation:     "send",
				TargetName:    "Release chat",
				Body:          body,
				OriginalRunes: original,
			}
			snapshot := *preview
			ix := outwardGateInteraction("message_send", preview, "", false)
			ix.Summary = summaryOfRunes(summaryLen)

			eff := effectivePermissionPreview(ix)
			if eff == nil || eff == preview {
				t.Fatalf("effective preview must be a non-nil copy, got %+v", eff)
			}
			if !eff.Truncated || eff.TruncationReason != proto.MessagePreviewTruncationCard || eff.OriginalRunes != bodyLen {
				t.Fatalf("effective preview = %+v, want truncated %s with original %d", eff, proto.MessagePreviewTruncationCard, bodyLen)
			}
			if !reflect.DeepEqual(*preview, snapshot) {
				t.Fatalf("caller preview mutated: got %+v, want %+v", *preview, snapshot)
			}

			js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
			notice := summaryCapNotice(proto.MessagePreviewTruncationCard, bodyLen)
			if !strings.Contains(js, notice) {
				t.Fatalf("card missing %s notice %q: %s", proto.MessagePreviewTruncationCard, notice, js)
			}
			if strings.Contains(js, "truncated: "+proto.MessagePreviewTruncationSummary) {
				t.Fatalf("card_cap card must not show summary_cap notice: %s", js)
			}
			if strings.Contains(js, fmt.Sprintf("%d runes", summaryLen)) {
				t.Fatalf("card displayed summary length %d as body length: %s", summaryLen, js)
			}
			if hasAllowCallback(root) {
				t.Fatalf("card must not offer allow: %s", js)
			}
			if findFormElementByName(root, "permission", "permission_allow") != nil ||
				findFormElementByName(root, "permission", "permission_always") != nil {
				t.Fatalf("card rendered form allow controls: %s", js)
			}
			if !strings.Contains(js, openToast) {
				t.Fatalf("card missing outward_body_in_app note: %s", js)
			}
			if !strings.Contains(js, `"allow":"0"`) {
				t.Fatalf("card lost deny: %s", js)
			}

			s, c := setupCardActionTest(t, i18n.En, ix)
			ev := makeCardActionEvent(t, map[string]any{
				"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano),
			}, map[string]any{})
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_summary_cap_card_cap"})
			if err != nil {
				t.Fatalf("allow press error: %v", err)
			}
			if len(s.ch().resolved) != 0 {
				t.Fatalf("allow on card_cap card resolved %d times: %+v", len(s.ch().resolved), s.ch().resolved)
			}
			if resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != openToast {
				t.Fatalf("allow toast = %+v, want warning %q", resp, openToast)
			}
			b := c.fbot()
			b.mu.Lock()
			_, pending := b.cards[ix.ID]
			b.mu.Unlock()
			if !pending {
				t.Fatal("blocked allow consumed the card; it must stay pending")
			}

			s, c = setupCardActionTest(t, i18n.En, ix)
			denyEv := makeCardActionEvent(t, map[string]any{
				"a": "ix", "id": ix.ID, "allow": "0", "created_at": ix.CreatedAt.Format(time.RFC3339Nano),
			}, map[string]any{})
			denyResp, err := c.FeishuAction(context.Background(), FeishuAction{Event: denyEv, Action: "act_summary_cap_card_cap_deny"})
			if err != nil {
				t.Fatalf("deny press error: %v", err)
			}
			if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || *s.ch().resolved[0].r.Allow {
				t.Fatalf("deny did not record a rejection: %+v", s.ch().resolved)
			}
			if denyResp == nil || denyResp.Toast == nil || denyResp.Toast.Type != "success" {
				t.Fatalf("deny response = %+v, want success", denyResp)
			}
		})
	}
}

// TestPermissionSummaryCapBodyAtCardLimitUsesSummaryCap pins the exact boundary: an
// untruncated body of exactly maxMessagePreviewRunes is not a card-side cut, so the card
// records summary_cap with the summary's rune count.
func TestPermissionSummaryCapBodyAtCardLimitUsesSummaryCap(t *testing.T) {
	const summaryLen = maxPermissionSummaryRunes + 500
	body := strings.Repeat("b", maxMessagePreviewRunes)
	preview := &proto.ApprovalMessagePreview{
		Channel:       "message_send",
		Operation:     "send",
		TargetName:    "Release chat",
		Body:          body,
		OriginalRunes: maxMessagePreviewRunes,
	}
	snapshot := *preview
	ix := outwardGateInteraction("message_send", preview, "", false)
	ix.Summary = summaryOfRunes(summaryLen)

	eff := effectivePermissionPreview(ix)
	if eff == nil || eff == preview {
		t.Fatalf("effective preview must be a non-nil copy, got %+v", eff)
	}
	if !eff.Truncated || eff.TruncationReason != proto.MessagePreviewTruncationSummary || eff.OriginalRunes != summaryLen {
		t.Fatalf("effective preview = %+v, want truncated %s with original %d", eff, proto.MessagePreviewTruncationSummary, summaryLen)
	}
	if !reflect.DeepEqual(*preview, snapshot) {
		t.Fatalf("caller preview mutated: got %+v, want %+v", *preview, snapshot)
	}

	js, root := parseCardMap(t, interactionCard(i18n.En, ix, outwardGateView()))
	notice := summaryCapNotice(proto.MessagePreviewTruncationSummary, summaryLen)
	if !strings.Contains(js, notice) {
		t.Fatalf("card missing summary_cap notice %q: %s", notice, js)
	}
	if strings.Contains(js, "truncated: "+proto.MessagePreviewTruncationCard) {
		t.Fatalf("body at the card limit must not record card_cap: %s", js)
	}
	if hasAllowCallback(root) {
		t.Fatalf("card must not offer allow: %s", js)
	}
}

// TestPermissionSummaryCapUpstreamPreviewCapUnknownLengthKeepsUnknown pins that an upstream
// reason with an unknown original body length stays unknown: the summary length never fills
// OriginalRunes, and the card shows the unknown-length notice.
func TestPermissionSummaryCapUpstreamPreviewCapUnknownLengthKeepsUnknown(t *testing.T) {
	const summaryLen = maxPermissionSummaryRunes + 500
	preview := &proto.ApprovalMessagePreview{
		Channel:          "message_send",
		Operation:        "send",
		TargetName:       "Release chat",
		Body:             "Partial body",
		Truncated:        true,
		TruncationReason: proto.MessagePreviewTruncationPreview,
		OriginalRunes:    0,
	}
	snapshot := *preview
	ix := outwardGateInteraction("message_send", preview, "", false)
	ix.Summary = summaryOfRunes(summaryLen)

	eff := effectivePermissionPreview(ix)
	if eff == nil || eff == preview {
		t.Fatalf("effective preview must be a non-nil copy, got %+v", eff)
	}
	if !eff.Truncated || eff.TruncationReason != proto.MessagePreviewTruncationPreview || eff.OriginalRunes != 0 {
		t.Fatalf("effective preview = %+v, want %s with unknown original runes", eff, proto.MessagePreviewTruncationPreview)
	}
	if !reflect.DeepEqual(*preview, snapshot) {
		t.Fatalf("caller preview mutated: got %+v, want %+v", *preview, snapshot)
	}

	js, root := parseCardMap(t, interactionCard(i18n.En, ix, outwardGateView()))
	unknownNotice := strings.TrimPrefix(i18n.T(i18n.En, "assistant-feishu_cards.message_preview_truncated_unknown_length",
		i18n.Args{"reason": proto.MessagePreviewTruncationPreview}), "\n\n")
	if !strings.Contains(js, unknownNotice) {
		t.Fatalf("card missing unknown-length notice %q: %s", unknownNotice, js)
	}
	if strings.Contains(js, fmt.Sprintf("%d runes", summaryLen)) {
		t.Fatalf("card leaked summary length %d as original runes: %s", summaryLen, js)
	}
	if strings.Contains(js, "truncated: "+proto.MessagePreviewTruncationSummary) {
		t.Fatalf("card must not rewrite preview_cap to summary_cap: %s", js)
	}
	if hasAllowCallback(root) {
		t.Fatalf("card must not offer allow: %s", js)
	}
}

// TestRapidPermissionSummaryCapGateAndMetadata checks the summary-length boundary,
// exact-proposal exemption, preview immutability, rendering and the allow callback
// against the same product rule.
func TestRapidPermissionSummaryCapGateAndMetadata(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		summaryLen := rapid.IntRange(maxPermissionSummaryRunes-1, maxPermissionSummaryRunes+2).Draw(rt, "summary_len")
		if rapid.Bool().Draw(rt, "wide") {
			summaryLen = rapid.IntRange(0, maxPermissionSummaryRunes*2).Draw(rt, "summary_len_wide")
		}
		outward := rapid.Bool().Draw(rt, "outward")
		exact := rapid.Bool().Draw(rt, "exact")
		previewKind := rapid.SampledFrom([]string{"nil", "full", "full_over_cap", "truncated", "preview_unknown"}).Draw(rt, "preview_kind")
		reason := rapid.SampledFrom([]string{"", proto.MessagePreviewTruncationPreview, proto.MessagePreviewTruncationTransport}).Draw(rt, "reason")
		original := rapid.SampledFrom([]int{0, 8001}).Draw(rt, "original")
		overCapOriginal := rapid.SampledFrom([]int{0, maxMessagePreviewRunes + 100}).Draw(rt, "over_cap_original")

		ix := proto.Interaction{
			ID: "ix_summary_rapid", Kind: proto.IxPermission, ToolName: "message_send",
			Summary: summaryOfRunes(summaryLen), CreatedAt: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
		}
		if !outward {
			ix.ToolName = "Bash"
		}
		if exact {
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_rapid"
		}
		var before *proto.ApprovalMessagePreview
		var beforeCopy proto.ApprovalMessagePreview
		switch previewKind {
		case "full":
			ix.MessagePreview = &proto.ApprovalMessagePreview{
				Channel: "message_send", Operation: "send", Body: "Complete outgoing body", OriginalRunes: 22,
			}
		case "full_over_cap":
			ix.MessagePreview = &proto.ApprovalMessagePreview{
				Channel: "message_send", Operation: "send",
				Body: strings.Repeat("b", maxMessagePreviewRunes+100), OriginalRunes: overCapOriginal,
			}
		case "truncated":
			ix.MessagePreview = &proto.ApprovalMessagePreview{
				Channel: "message_send", Operation: "send", Body: "Partial body",
				Truncated: true, TruncationReason: reason, OriginalRunes: original,
			}
		case "preview_unknown":
			ix.MessagePreview = &proto.ApprovalMessagePreview{
				Channel: "message_send", Operation: "send", Body: "Partial body",
				Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 0,
			}
		}
		if ix.MessagePreview != nil {
			before = ix.MessagePreview
			beforeCopy = *before
		}

		outwardCard := ix.IsOutwardCard()
		capped := outwardCard && !exact && summaryLen > maxPermissionSummaryRunes
		eff := effectivePermissionPreview(ix)
		wantReason := proto.MessagePreviewTruncationSummary
		wantOriginal := summaryLen
		if capped {
			if eff == nil || (before != nil && eff == before) {
				rt.Fatalf("capped preview = %+v, want copy", eff)
			}
			if before != nil && before.Truncated {
				wantReason, wantOriginal = before.TruncationReason, before.OriginalRunes
				if wantReason == "" {
					wantReason = proto.MessagePreviewTruncationSummary
				}
				if wantOriginal <= 0 && wantReason == proto.MessagePreviewTruncationSummary {
					wantOriginal = summaryLen
				}
			} else if previewKind == "full_over_cap" {
				wantReason = proto.MessagePreviewTruncationCard
				wantOriginal = maxMessagePreviewRunes + 100
			}
			if !eff.Truncated || eff.TruncationReason != wantReason || eff.OriginalRunes != wantOriginal {
				rt.Fatalf("effective preview = %+v, want reason=%q original=%d", eff, wantReason, wantOriginal)
			}
		} else if eff != ix.MessagePreview {
			rt.Fatalf("non-capped effective preview = %+v, want caller preview", eff)
		}
		if before != nil && !reflect.DeepEqual(*before, beforeCopy) {
			rt.Fatalf("caller preview mutated: got %+v, want %+v", *before, beforeCopy)
		}

		wantAllow := !capped
		if !capped && outwardCard && !exact {
			// Full preview or editable text is required by the existing body gate.
			wantAllow = previewKind == "full"
		}
		view := outwardGateView()
		js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		if got := hasAllowCallback(root); got != wantAllow {
			rt.Fatalf("render allow=%v, want %v; summaryLen=%d outward=%v exact=%v preview=%s: %s",
				got, wantAllow, summaryLen, outward, exact, previewKind, js)
		}
		if capped {
			if strings.Count(js, "truncated: "+wantReason) != 1 {
				rt.Fatalf("truncation notice count != 1 for %+v: %s", eff, js)
			}
			if wantOriginal > 0 {
				if !strings.Contains(js, summaryCapNotice(wantReason, wantOriginal)) {
					rt.Fatalf("card missing truncation notice reason=%q original=%d: %s", wantReason, wantOriginal, js)
				}
				if previewKind == "full_over_cap" && summaryLen != wantOriginal &&
					strings.Contains(js, fmt.Sprintf("%d runes", summaryLen)) {
					rt.Fatalf("card displayed summary length %d instead of body length %d: %s", summaryLen, wantOriginal, js)
				}
			} else {
				unknown := strings.TrimPrefix(i18n.T(i18n.En, "assistant-feishu_cards.message_preview_truncated_unknown_length",
					i18n.Args{"reason": wantReason}), "\n\n")
				if !strings.Contains(js, unknown) {
					rt.Fatalf("card missing unknown-length notice %q: %s", unknown, js)
				}
				if strings.Contains(js, fmt.Sprintf("%d runes", summaryLen)) {
					rt.Fatalf("card leaked summary length %d: %s", summaryLen, js)
				}
			}
		} else if outwardCard && strings.Contains(js, "truncated: "+proto.MessagePreviewTruncationSummary) {
			rt.Fatalf("non-capped outward card showed summary_cap: %s", js)
		}

		s, c := setupCardActionTest(t, i18n.En, ix)
		ev := makeCardActionEvent(t, map[string]any{
			"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano),
		}, map[string]any{})
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "rapid_summary_cap"})
		if err != nil {
			rt.Fatalf("action error: %v", err)
		}
		resolved := len(s.ch().resolved)
		callbackAllow := resolved == 1 && s.ch().resolved[0].r.Allow != nil && *s.ch().resolved[0].r.Allow
		if callbackAllow != wantAllow || (wantAllow && resolved != 1) || (!wantAllow && resolved != 0) {
			rt.Fatalf("callback allow=%v resolved=%d, want %v (summaryLen=%d outward=%v exact=%v preview=%s)",
				callbackAllow, resolved, wantAllow, summaryLen, outward, exact, previewKind)
		}
		if !wantAllow {
			if resp == nil || resp.Toast == nil || resp.Toast.Content != i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app") {
				rt.Fatalf("blocked toast = %+v", resp)
			}
		}
	})
}

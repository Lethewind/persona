package lark

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The cards of what Persona and the agents ask (asks.go), laid out from the interaction and what the core says of it
// (assistantwire.AskView): the card asking it, and the small grey card it becomes once it is over.

const (
	maxFormQuestions            = 6     // more questions than this are answered in the app (keeps the form under ~200 components)
	maxFormOptions              = 20    // options shown per question
	maxQuestionRunes            = 600   // runes of one question's text
	maxQuestionBodyJSONBytes    = 1200  // serialized text budget per question preview
	maxQuestionBodiesJSONBytes  = 3600  // serialized text budget across the form
	maxContextFallbackRunes     = 800   // reserve room in the card for the question and its options
	maxOptionDescRunes          = 150   // runes of one option's description
	maxOptionDescBudget         = 800   // runes of all option descriptions of one question
	maxDialogRunes              = 2000  // runes of a screen dialog's detail and question
	maxDialogOptions            = 8     // option buttons of a screen dialog
	maxScreenRunes              = 2500  // runes of the terminal screen kept in its folded raw panel
	maxMessagePreviewRunes      = 2500  // runes of one outbound message preview shown in a Feishu card
	maxPermissionSummaryRunes   = 2500  // runes of a permission's summary shown in a Feishu card
	maxScreenBytes              = 6000  // JSON bytes the laid-out screen may take before it is shrunk (it shares the card)
	minScreenBytes              = 64    // below this the screen is not what makes the card too big: safeCard's fallback is used
	maxPermissionReason         = 1000  // runes of a permission's reason
	maxEditInputRunes           = 1000  // matches botcard.Input max_length (Feishu Card 2.0 input cap)
	maxCardOutboundMessageBytes = 16000 // matches outboundtext.MaxMessageBytes for message_send edited text
	maxPlanRunes                = 5000  // runes of a plan shown on its card (clipPlan)
	maxAnsweredQuestions        = 3     // questions shown on an answered card
	maxAnsweredQRunes           = 150   // runes per question on an answered card
	maxCardJSONBytes            = 24000 // serialized size above which safeCard falls back (Feishu rejects ~30 KB)
	maxReviewReportRunes        = 4000  // runes of an independent code review shown on its card
	sessionReviewTool           = "persona_session_review"
)

// interactionCard is the card asking ix, with the app's choices; v is what the core says of it (Host.AskView).
func interactionCard(l i18n.Lang, ix proto.Interaction, v assistantwire.AskView) *botcard.Card {
	open, hint := openPage(l, v)
	c := interactionCardBody(l, ix, v, open, hint == "").Note(hint)
	if ix.Delegate != nil {
		for _, link := range ix.Delegate.Links[:min(4, len(ix.Delegate.Links))] {
			if u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(link.URL)); ok {
				c.AppendToLinks(botcard.LinkBtn(clip(strings.Join(strings.Fields(link.Label), " "), 60), u))
			}
		}
	}
	return c
}

func interactionCardBody(l i18n.Lang, ix proto.Interaction, v assistantwire.AskView, open botcard.Button, public bool) *botcard.Card {
	place, secondary := feishuAgentPlace(v)
	place = ixTaskPlace(v, place)
	where := botcard.EscapeMarkdown(place)
	val := func(extra map[string]any) map[string]any {
		v := map[string]any{"a": "ix", "id": ix.ID}
		if !ix.CreatedAt.IsZero() {
			v["created_at"] = ix.CreatedAt.Format(time.RFC3339Nano)
		}
		maps.Copy(v, extra)
		return v
	}
	// Callback-only "more" menu for dismissing a question card. Open-conversation links are always rendered as real
	// open_url buttons (PageBtn), never inside a callback Overflow menu.
	dismissMenu := botcard.Overflow(val(nil),
		botcard.MenuItem{Label: i18n.T(l, "assistant-feishu_cards.dismiss"), Value: map[string]any{"dismiss": "1"}})
	if ix.AnswerIn == proto.AnswerAppOrca { // a card to read: what it asks and where to answer it, no button but the way to it
		asks, tag := channel.ToReadText(ix), map[string]string{proto.IxPlan: "assistant-feishu_cards.tag_plan", proto.IxPermission: "assistant-feishu_cards.tag_permission"}[ix.Kind]
		return safeCard(l, ixCard(l, v, cmp.Or(tag, "assistant-feishu_cards.tag_question"), channel.FirstLine(asks)).Markdown(botcard.EscapeMarkdown(asks)).Note(i18n.T(l, "card-answer_in.orca")).Buttons(open), open)
	}
	switch ix.Kind {
	case proto.IxQuestion:
		if ix.ToolName == sessionReviewTool && len(ix.Questions) == 1 {
			return sessionReviewCard(l, ix, v, open, val)
		}
		c := ixCard(l, v, "assistant-feishu_cards.tag_question", i18n.T(l, "assistant-feishu_cards.question_summary", i18n.Args{"question": firstQuestion(ix)}))
		if fallback := wire.ContextViewFallback(ix.ContextView); fallback != "" {
			c.Markdown(botcard.EscapeMarkdown(clip(fallback, maxContextFallbackRunes)))
		}
		if len(ix.Questions) == 1 && !ix.Questions[0].MultiSelect && len(ix.Questions[0].Options) <= 4 {
			q := ix.Questions[0]
			c.Body.Elements = append(c.Body.Elements, questionBlocks(l, q, maxQuestionBodyJSONBytes)...)
			var bs []botcard.Button
			submit := botcard.Primary // the card's one primary: the recommended option, else the written answer
			for _, o := range q.Options {
				style := botcard.Default
				if o.Label == q.Recommend { // what the asker recommends is the one to press
					style, submit = botcard.Primary, botcard.Default
				}
				bs = append(bs, botcard.Btn(clip(o.Label, 30), style, val(map[string]any{"q": "0", "v": o.Label})))
			}
			c.Buttons(append(bs, dismissMenu)...)
			c.Form("other", []any{botcard.Input("text", "", i18n.T(l, "assistant-feishu_cards.or_write_answer"), false)},
				botcard.Submit(i18n.T(l, "assistant-feishu_cards.answer"), submit, "q_submit", val(map[string]any{"q": "0", "free": "1"})))
			if len(q.Options) > 0 {
				c.Note(i18n.T(l, "assistant-feishu_cards.answer_by_text"))
			}
			c.AppendToLinks(open)
			return safeCard(l, c, open)
		} else if len(ix.Questions) > maxFormQuestions {
			// The submit handler needs an answer to every question, so a form clipped to the first few could never be
			// sent: that many questions are answered in the app.
			c.Note(i18n.T(l, "assistant-feishu_cards.questions_in_app", i18n.Args{"count": len(ix.Questions)}))
			if open != nil && public {
				open["type"] = botcard.Primary
			}
			return safeCard(l, c.Buttons(open, dismissMenu), open)
		} else {
			var fields []any
			for i, q := range ix.Questions {
				fields = append(fields, questionBlocks(l, q, min(maxQuestionBodyJSONBytes, maxQuestionBodiesJSONBytes/len(ix.Questions)))...)
				var opts []botcard.Option
				for j, o := range q.Options {
					if j >= maxFormOptions {
						break
					}
					opts = append(opts, botcard.Option{Label: clip(o.Label, 60), Value: o.Label})
				}
				if len(opts) > 0 {
					fields = append(fields, botcard.Select("q"+strconv.Itoa(i), map[bool]string{false: i18n.T(l, "assistant-feishu_cards.pick_one"), true: i18n.T(l, "assistant-feishu_cards.pick_some")}[q.MultiSelect], opts, q.MultiSelect))
				}
				fields = append(fields, botcard.Input("t"+strconv.Itoa(i), "", i18n.T(l, "assistant-feishu_cards.or_write"), false))
			}
			c.Form("answers", fields, botcard.Submit(i18n.T(l, "assistant-feishu_cards.submit"), botcard.Primary, "qs_submit", val(map[string]any{"form": "1"})))
			// A form of one question with options also takes a plain reply; a form of several is submitted as one (a
			// reply is not split over its questions), and a free-text question has no options.
			if len(ix.Questions) == 1 && len(ix.Questions[0].Options) > 0 {
				c.Note(i18n.T(l, "assistant-feishu_cards.answer_by_text"))
			}
		}
		return safeCard(l, c.Buttons(open, dismissMenu), open)
	case proto.IxPlan:
		c := ixCard(l, v, "assistant-feishu_cards.tag_plan", i18n.T(l, "assistant-feishu_cards.plan_summary"))
		c.Markdown(botcard.CardMarkdown(clipPlan(ix.Plan, i18n.T(l, "assistant-feishu_cards.plan_clipped"))))
		// Approving to run on its own lets the agent go on without asking: Feishu's dialog asks first.
		c.Buttons(
			botcard.Confirm(botcard.Btn(i18n.T(l, "assistant-feishu_cards.approve_run"), botcard.Primary, val(map[string]any{"approve": "1", "mode": "bypassPermissions"})),
				i18n.T(l, "assistant-feishu_cards.confirm_run_title"), i18n.T(l, "assistant-feishu_cards.confirm_run_text")),
			botcard.Btn(i18n.T(l, "assistant-feishu_cards.approve_edits"), botcard.Default, val(map[string]any{"approve": "1", "mode": "acceptEdits"})),
		)
		c.Form("reject", []any{botcard.Input("feedback", "", i18n.T(l, "assistant-feishu_cards.feedback_placeholder"), true)},
			botcard.Submit(i18n.T(l, "assistant-feishu_cards.send_back"), botcard.Danger, "plan_reject", val(map[string]any{"approve": "0"})))
		c.AppendToLinks(open)
		return safeCard(l, c, open)
	case proto.IxPermission:
		c := ixCard(l, v, "assistant-feishu_cards.tag_permission", i18n.T(l, "assistant-feishu_cards.permission_summary", i18n.Args{"tool": v.Tool}))
		effectivePreview := effectivePermissionPreview(ix)
		var b strings.Builder
		fmt.Fprintf(&b, "**%s**", botcard.EscapeMarkdown(v.Tool))
		if ix.Reason != "" {
			fmt.Fprintf(&b, "\n%s", botcard.EscapeMarkdown(clip(ix.Reason, maxPermissionReason)))
		}
		c.Markdown(b.String())
		if warnMD := voiceLintHardBlocksMarkdown(l, ix.LintReport); warnMD != "" {
			c.Markdown(warnMD)
		}
		if sum := strings.TrimSpace(ix.Summary); sum != "" {
			if !exactOwnerProposal(ix) {
				if r := []rune(sum); len(r) > maxPermissionSummaryRunes {
					sum = string(r[:maxPermissionSummaryRunes]) + i18n.T(l, "assistant-feishu_cards.clipped")
				}
			}
			if isProsePermission(ix) {
				c.Markdown(botcard.EscapeMarkdown(sum))
			} else {
				c.Markdown("```\n" + strings.ReplaceAll(sum, "```", "'''") + "\n```")
			}
		} else if in := proto.RedactArgs(ix.ToolInput); in != "" { // a credential's value never goes to the chat (#4734)
			c.Markdown("```json\n" + strings.ReplaceAll(clip(in, 2500), "```", "'''") + "\n```")
		}
		appendVoiceLintSoftCollapsible(l, c, ix.LintReport)
		if len(ix.Fields) > 0 {
			if md := messagePreviewMarkdown(l, effectivePreview); md != "" {
				c.Markdown(md)
			}
			if ix.CanClarify && !ix.Private {
				c.Form("clarify", []any{botcard.Input("question", "", i18n.T(l, "assistant-feishu_cards.question_placeholder"), false)},
					botcard.Submit(i18n.T(l, "assistant-feishu_cards.have_question"), botcard.Default, "permission_clarify", val(map[string]any{"clarify": "1"})))
			}
			blocked := permissionNeedsFullReview(ix)
			if inlinePermissionFields(ix) && !blocked {
				var fields []any
				for i, f := range ix.Fields {
					input := botcard.Input("field"+strconv.Itoa(i), f.Label, f.Placeholder, false)
					input["required"] = !f.Optional
					fields = append(fields, input)
				}
				c.Form("permission", fields, botcard.Submit(i18n.T(l, "assistant-feishu_cards.allow"), botcard.Primary, "permission_allow", val(map[string]any{"allow": "1"})))
			} else {
				if blocked {
					c.Note(permissionReviewNote(l, ix))
				}
				c.Note(i18n.T(l, "assistant-feishu_cards.fields_in_app"))
				if open != nil && public {
					open["type"] = botcard.Primary
				}
			}
			// Denial is independent of form validation, even on the short fallback card.
			deny := botcard.Btn(i18n.T(l, "assistant-feishu_cards.deny"), botcard.Danger, val(map[string]any{"allow": "0"}))
			return safeCard(l, c.Buttons(deny, open), deny, open)
		}
		if len(ix.SenderOptions) > 0 || ix.EditableText != "" || ix.HasVoiceLintHardBlocks() {
			renderInteractivePermission(l, c, ix, val)
			if ix.CanClarify && !ix.Private {
				c.Form("clarify", []any{botcard.Input("question", "", i18n.T(l, "assistant-feishu_cards.question_placeholder"), false)},
					botcard.Submit(i18n.T(l, "assistant-feishu_cards.have_question"), botcard.Default, "permission_clarify", val(map[string]any{"clarify": "1"})))
			}
			c.AppendToLinks(open)
			return safeCard(l, c, open)
		}
		blocked := permissionNeedsFullReview(ix)
		if md := messagePreviewMarkdown(l, effectivePreview); md != "" {
			c.Markdown(md)
		}
		if blocked {
			c.Note(permissionReviewNote(l, ix))
			if open != nil && public {
				open["type"] = botcard.Primary
			}
		}
		if ix.CanClarify && !ix.Private {
			// Question-only form: no Resolution.Values, Allow or Deny travels with it.
			c.Form("clarify", []any{botcard.Input("question", "", i18n.T(l, "assistant-feishu_cards.question_placeholder"), false)},
				botcard.Submit(i18n.T(l, "assistant-feishu_cards.have_question"), botcard.Default, "permission_clarify", val(map[string]any{"clarify": "1"})))
		}
		bs := []botcard.Button{}
		if !blocked {
			bs = append(bs, botcard.Btn(i18n.T(l, "assistant-feishu_cards.allow"), botcard.Primary, val(map[string]any{"allow": "1"})))
		}
		bs = append(bs, botcard.Btn(i18n.T(l, "assistant-feishu_cards.deny"), botcard.Danger, val(map[string]any{"allow": "0"})))
		if label := permissionAlwaysLabel(l, ix); label != "" && !blocked {
			// A permission that stays for the session asks first.
			bs = append(bs, botcard.Confirm(botcard.Btn(clip(label, 20), botcard.Default, val(map[string]any{"allow": "1", "always": "1"})),
				i18n.T(l, "assistant-feishu_cards.confirm_always_title"), i18n.T(l, "assistant-feishu_cards.confirm_always_text")))
		}
		c.Buttons(bs...)
		c.AppendToLinks(open)
		return safeCard(l, c, open)
	case proto.IxScreen:
		summary := i18n.T(l, "assistant-feishu_cards.screen_summary")
		if v.Terminal {
			summary = ix.Dialog.Question + " · " + place
		}
		c := ixCard(l, v, "assistant-feishu_cards.tag_screen", summary)
		if d := ix.Dialog; d != nil {
			q := d.Question
			if d.Detail != "" {
				q = d.Detail + "\n" + q
			}
			if r := []rune(q); len(r) > maxDialogRunes {
				q = string(r[:maxDialogRunes]) + i18n.T(l, "assistant-feishu_cards.clipped")
			}
			c.Markdown(botcard.EscapeMarkdown(q))
			var bs []botcard.Button
			for _, o := range d.Options {
				if o.Kind == "type_something" || o.Kind == "chat" {
					continue
				}
				if len(bs) >= maxDialogOptions {
					break
				}
				bs = append(bs, botcard.Btn(clip(o.Label, 30), botcard.Default, val(map[string]any{"opt": o.Key})))
			}
			c.Buttons(bs...)
			if !ix.Secret {
				c.Form("type", []any{botcard.Input("text", "", i18n.T(l, "assistant-feishu_cards.type_placeholder"), false)},
					botcard.Submit(i18n.T(l, "assistant-feishu_cards.send"), botcard.Primary, "screen_text", val(map[string]any{"typed": "1"})))
			} else {
				c.Note(i18n.T(l, "assistant-feishu_cards.secret_in_app"))
			}
			c.AppendToLinks(open)
			return safeCard(l, c, open)
		}
		// The screen laid out for the card (screen.Reflow): a TUI wraps its rows at the pane's width and the card is
		// another, so the paragraphs are joined back and the card wraps them. It shares the card with the raw screen
		// in a folded panel, a button row and a form, so the card is built again with a smaller screen until it fits —
		// the answer controls must never be dropped by safeCard because the screen was long.
		return screenCard(l, ix, c, open, val)
	case proto.IxElicitation:
		return safeCard(l, elicitationCard(l, ix, v, open, public), open)
	}
	return safeCard(l, botcard.NewCard(where, botcard.Grey, "").Subtitle(secondary).Buttons(open), open)
}

func sessionReviewKindPrefix(l i18n.Lang, kind proto.ReviewKind) string {
	switch kind {
	case proto.ReviewKindPlan:
		return i18n.T(l, "assistant-feishu_cards.review_kind_plan")
	case proto.ReviewKindDecision:
		return i18n.T(l, "assistant-feishu_cards.review_kind_decision")
	default:
		return ""
	}
}

// sessionReviewCard renders an independent review card as pure Markdown + 2 action buttons (no Form, table, or
// collapsible nesting), reusing the existing single-question button callback protocol.
func sessionReviewCard(l i18n.Lang, ix proto.Interaction, v assistantwire.AskView, open botcard.Button, val func(map[string]any) map[string]any) *botcard.Card {
	summary := strings.TrimSpace(ix.Summary)
	if summary == "" {
		summary = firstLine(firstQuestion(ix))
	}
	if summary == "" {
		summary = i18n.T(l, "assistant-feishu_cards.tag_question")
	}
	if prefix := sessionReviewKindPrefix(l, ix.ReviewKind); prefix != "" && !strings.HasPrefix(summary, prefix) {
		summary = prefix + " · " + summary
	}
	c := ixCard(l, v, "assistant-feishu_cards.tag_question", summary)
	var q proto.Question
	if len(ix.Questions) > 0 {
		q = ix.Questions[0]
	}
	if report := strings.TrimSpace(ix.ReviewReport); report != "" {
		body := botcard.CardMarkdown(textfmt.ClipMarkdown(report, maxReviewReportRunes))
		if strings.TrimSpace(ix.Summary) != "" {
			c.Markdown("**" + botcard.EscapeMarkdown(summary) + "**\n\n" + body)
		} else {
			c.Markdown(body)
		}
	} else if qText := strings.TrimSpace(q.Question); qText != "" {
		c.Markdown(botcard.CardMarkdown(textfmt.ClipMarkdown(qText, maxReviewReportRunes)))
	}
	var bs []botcard.Button
	for _, o := range q.Options {
		if len(bs) >= 2 {
			break
		}
		style := botcard.Primary
		if o.Action == proto.QuestionOptionDefer {
			style = botcard.Default
		}
		bs = append(bs, botcard.Btn(clip(o.Label, 30), style, val(map[string]any{"q": "0", "v": o.Label})))
	}
	if len(bs) > 0 {
		c.Buttons(bs...)
	}
	c.AppendToLinks(open)
	return safeCard(l, c, open)
}

// isProsePermission reports whether an IxPermission card carries natural-language outbound content
// whose summary should wrap as escaped Markdown rather than a non-wrapping fenced code block.
func isProsePermission(ix proto.Interaction) bool {
	return ix.ToolName == "message_send" || ix.EditableText != "" || len(ix.SenderOptions) > 0
}

// availableSenderOptions returns the selectable (non-disabled, non-empty key) sender options in order.
func availableSenderOptions(ix proto.Interaction) []proto.SenderOption {
	var out []proto.SenderOption
	for _, o := range ix.SenderOptions {
		if !o.Disabled && strings.TrimSpace(string(o.Key)) != "" {
			out = append(out, o)
		}
	}
	return out
}

// defaultAvailableSender returns the server-recommended default sender ONLY when DefaultSender is set
// and matches an enabled option. Empty, disabled, or unmatched defaults return ok=false (strict non-auto-promotion).
func defaultAvailableSender(ix proto.Interaction) (proto.SenderOption, bool) {
	if strings.TrimSpace(string(ix.DefaultSender)) == "" {
		return proto.SenderOption{}, false
	}
	for _, o := range ix.SenderOptions {
		if !o.Disabled && o.Key == ix.DefaultSender {
			return o, true
		}
	}
	return proto.SenderOption{}, false
}

// A plain form must not bypass sender selection, text editing or a required acknowledgement.
func inlinePermissionFields(ix proto.Interaction) bool {
	return len(ix.Fields) <= maxFormQuestions && len(ix.SenderOptions) == 0 && ix.EditableText == "" &&
		!ix.HasVoiceLintHardBlocks() && channel.CanSubmitPermissionFields(channel.Feishu, ix)
}

// permissionAlwaysLabel returns the "Always allow" button label when the interaction supports it,
// or "" when Always allow must be hidden (including all cards with SenderOptions or voice-lint hard blocks).
func permissionAlwaysLabel(l i18n.Lang, ix proto.Interaction) string {
	if len(ix.SenderOptions) > 0 || ix.HasVoiceLintHardBlocks() {
		return ""
	}
	// As the app's card (InteractionViews.swift's BUIPermissionForm, web's PermissionCard): Always allow for this session for
	// Claude on a conversation, and for another agent only what it says that always allows — a runtime cannot keep
	// Claude's session rule (node/runtimes.go), so the button there would only allow once and ask again.
	label := ix.AlwaysLabel
	if label == "" && (ix.Agent == "" || ix.Agent == "claude") && ix.SessionID != "" {
		label = i18n.T(l, "assistant-feishu_cards.always_allow")
	}
	// The manager's word wins where it gave one (#3590): no button that would only allow once.
	if kept := ix.AlwaysHonored; kept != nil && !*kept {
		label = ""
	} else if kept != nil && label == "" {
		label = i18n.T(l, "assistant-feishu_cards.always_allow")
	}
	return label
}

func senderScopeLabel(l i18n.Lang, scope proto.OutboundChatScope) string {
	switch scope {
	case proto.OutboundChatScopeGroup:
		return i18n.T(l, "assistant-feishu_cards.sender_scope_group")
	case proto.OutboundChatScopeOwnerDM:
		return i18n.T(l, "assistant-feishu_cards.sender_scope_owner_dm")
	case proto.OutboundChatScopeBotDM:
		return i18n.T(l, "assistant-feishu_cards.sender_scope_bot_dm")
	default:
		return ""
	}
}

func senderOptionDisplayLabel(o proto.SenderOption) string {
	if s := strings.TrimSpace(o.Label); s != "" {
		return s
	}
	return strings.TrimSpace(string(o.Key))
}

func senderOptionSelectLabel(l i18n.Lang, o proto.SenderOption) string {
	parts := []string{senderOptionDisplayLabel(o)}
	if scope := senderScopeLabel(l, o.ChatScope); scope != "" {
		parts = append(parts, scope)
	}
	if detail := strings.TrimSpace(o.Detail); detail != "" {
		parts = append(parts, detail)
	}
	return clip(oneLine(strings.Join(parts, " · ")), 60)
}

func senderOptionsMarkdown(l i18n.Lang, ix proto.Interaction) string {
	if len(ix.SenderOptions) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**", botcard.EscapeMarkdown(i18n.T(l, "assistant-feishu_cards.sender_section_title")))
	limit := len(ix.SenderOptions)
	clipped := false
	if limit > maxFormOptions {
		limit = maxFormOptions
		clipped = true
	}
	for _, o := range ix.SenderOptions[:limit] {
		name := botcard.EscapeMarkdown(clip(oneLine(senderOptionDisplayLabel(o)), 60))
		b.WriteString("\n- ")
		if o.Disabled {
			b.WriteString("<font color='grey'>" + name + "</font> ")
			b.WriteString(botcard.InlineTag(i18n.T(l, "assistant-feishu_cards.sender_unavailable_tag"), botcard.Neutral))
		} else {
			b.WriteString("**" + name + "**")
			if ix.DefaultSender != "" && o.Key == ix.DefaultSender {
				b.WriteString(" " + botcard.InlineTag(i18n.T(l, "assistant-feishu_cards.sender_default_tag"), botcard.Blue))
			}
		}
		var meta []string
		if scope := senderScopeLabel(l, o.ChatScope); scope != "" {
			meta = append(meta, botcard.EscapeMarkdown(scope))
		}
		if detail := strings.TrimSpace(o.Detail); detail != "" {
			meta = append(meta, botcard.EscapeMarkdown(clip(oneLine(detail), 120)))
		}
		if len(meta) > 0 {
			b.WriteString(" · " + strings.Join(meta, " · "))
		}
		if o.Disabled {
			if reason := strings.TrimSpace(o.UnavailableReason); reason != "" {
				b.WriteString(" — <font color='grey'>" + botcard.EscapeMarkdown(clip(oneLine(reason), 160)) + "</font>")
			}
		} else if hint := strings.TrimSpace(o.Hint); hint != "" {
			b.WriteString(" — <font color='grey'>" + botcard.EscapeMarkdown(clip(oneLine(hint), 160)) + "</font>")
		}
	}
	if clipped {
		b.WriteString(i18n.T(l, "assistant-feishu_cards.clipped"))
	}
	return b.String()
}

// renderInteractivePermission builds the Feishu Card 2.0 interactive form for permission cards with
// SenderOptions and/or EditableText, keeping strict non-auto-promotion, card nesting rules, and safe edit bounds.
func renderInteractivePermission(l i18n.Lang, c *botcard.Card, ix proto.Interaction, val func(map[string]any) map[string]any) {
	if md := messagePreviewMarkdown(l, effectivePermissionPreview(ix)); md != "" {
		c.Markdown(md)
	}
	blocked := permissionNeedsFullReview(ix)
	if blocked {
		c.Note(permissionReviewNote(l, ix))
	}
	hasSenders := len(ix.SenderOptions) > 0
	avail := availableSenderOptions(ix)
	canAllow := (!hasSenders || len(avail) > 0) && !blocked
	defOpt, defOK := defaultAvailableSender(ix)

	hasUserAvailable := false
	onlyUserAvailable := len(avail) > 0
	for _, o := range avail {
		if o.Identity == proto.OutboundIdentityUser {
			hasUserAvailable = true
		} else {
			onlyUserAvailable = false
		}
	}

	if hasSenders {
		c.Markdown(senderOptionsMarkdown(l, ix))
		if len(avail) == 0 {
			c.Note(i18n.T(l, "assistant-feishu_cards.sender_none_available"))
		} else {
			if !defOK {
				defaultDisabled := ix.DefaultSender != "" && slices.ContainsFunc(ix.SenderOptions, func(o proto.SenderOption) bool {
					return o.Key == ix.DefaultSender && o.Disabled
				})
				if defaultDisabled {
					c.Note(i18n.T(l, "assistant-feishu_cards.sender_pick_available"))
				} else {
					c.Note(i18n.T(l, "assistant-feishu_cards.sender_pick_required"))
				}
			}
			if hasUserAvailable {
				c.Note(i18n.T(l, "assistant-feishu_cards.sender_as_user_warning"))
			}
		}
	}

	var fields []any
	if canAllow && hasSenders && len(avail) > 0 {
		limit := min(len(avail), maxFormOptions)
		selectOpts := make([]botcard.Option, 0, limit)
		hasDefInSelect := false
		for _, o := range avail[:limit] {
			if defOK && o.Key == defOpt.Key {
				hasDefInSelect = true
			}
			selectOpts = append(selectOpts, botcard.Option{
				Label: senderOptionSelectLabel(l, o),
				Value: string(o.Key),
			})
		}
		sel := botcard.Select("sender", i18n.T(l, "assistant-feishu_cards.sender_select_placeholder"), selectOpts, false)
		if defOK && hasDefInSelect {
			sel["initial_option"] = string(defOpt.Key)
		}
		fields = append(fields, sel)
	}

	hasEditInput := false
	if canAllow && ix.EditableText != "" {
		if len([]rune(ix.EditableText)) <= maxEditInputRunes {
			editInput := botcard.Input("edited_text", i18n.T(l, "assistant-feishu_cards.edit_text_label"), i18n.T(l, "assistant-feishu_cards.edit_text_placeholder"), true)
			editInput["default_value"] = ix.EditableText
			fields = append(fields, editInput)
			hasEditInput = true
		} else {
			c.Note(i18n.T(l, "assistant-feishu_cards.edit_text_too_long_in_card"))
		}
	}

	fields = append(fields, botcard.Input("deny_reason", i18n.T(l, "assistant-feishu_cards.deny_reason_label"), i18n.T(l, "assistant-feishu_cards.deny_reason_placeholder"), false))

	if canAllow && ix.HasVoiceLintHardBlocks() {
		ackSel := botcard.Select(
			"ack_hard_blocks",
			i18n.T(l, "assistant-feishu_cards.voice_lint_ack_placeholder"),
			[]botcard.Option{{Label: i18n.T(l, "assistant-feishu_cards.voice_lint_ack_option"), Value: "ack"}},
			false,
		)
		fields = append(fields, ackSel)
	}
	if ix.EditableText != "" || ix.HasVoiceLintHardBlocks() {
		reasonSel := botcard.Select(
			"edit_reason",
			i18n.T(l, "assistant-feishu_cards.edit_reason_placeholder"),
			editReasonSelectOptions(l),
			false,
		)
		fields = append(fields, reasonSel)
	}

	var submits []botcard.Button
	if canAllow {
		allowExtra := map[string]any{"allow": "1"}
		if hasEditInput {
			allowExtra["edit_input"] = "1"
		}
		allowBtn := botcard.Submit(i18n.T(l, "assistant-feishu_cards.allow"), botcard.Primary, "permission_allow", val(allowExtra))
		if ix.HasVoiceLintHardBlocks() {
			allowBtn = botcard.Confirm(allowBtn, i18n.T(l, "assistant-feishu_cards.voice_lint_confirm_title"), i18n.T(l, "assistant-feishu_cards.voice_lint_confirm_text"))
		} else if onlyUserAvailable {
			allowBtn = botcard.Confirm(allowBtn, i18n.T(l, "assistant-feishu_cards.confirm_send_as_user_title"), i18n.T(l, "assistant-feishu_cards.confirm_send_as_user_text"))
		}
		submits = append(submits, allowBtn)
	}
	submits = append(submits, botcard.Submit(i18n.T(l, "assistant-feishu_cards.deny"), botcard.Danger, "permission_deny", val(map[string]any{"allow": "0"})))
	if canAllow {
		if label := permissionAlwaysLabel(l, ix); label != "" {
			alwaysExtra := map[string]any{"allow": "1", "always": "1"}
			if hasEditInput {
				alwaysExtra["edit_input"] = "1"
			}
			alwaysBtn := botcard.Confirm(botcard.Submit(clip(label, 20), botcard.Default, "permission_always", val(alwaysExtra)),
				i18n.T(l, "assistant-feishu_cards.confirm_always_title"), i18n.T(l, "assistant-feishu_cards.confirm_always_text"))
			submits = append(submits, alwaysBtn)
		}
	}

	c.Form("permission", fields, submits...)
}

// exactOwnerProposal reports whether ix is an exact owner-action proposal, which shows its
// complete arguments unclipped in Summary. Card rendering and the allow callback share this
// test so both exempt the same cards.
func exactOwnerProposal(ix proto.Interaction) bool {
	return ix.OwnerProposal && ix.ApprovalBatchID != ""
}

// permissionSummaryRunes is the rune count of the permission summary the card displays.
func permissionSummaryRunes(ix proto.Interaction) int {
	return len([]rune(strings.TrimSpace(ix.Summary)))
}

// permissionSummaryCapped reports whether an outward permission card that is not an exact
// proposal carries a Summary longer than maxPermissionSummaryRunes. Such a card clips the
// summary, records summary-cap truncation metadata on its effective preview, and requires
// full review in the app.
func permissionSummaryCapped(ix proto.Interaction) bool {
	return ix.IsOutwardCard() && !exactOwnerProposal(ix) && permissionSummaryRunes(ix) > maxPermissionSummaryRunes
}

// effectivePermissionPreview returns the preview a permission card renders for ix without
// mutating ix.MessagePreview. When the card clips an over-long outward summary it returns a
// copy carrying truncation metadata: an existing truncation reason and positive original rune
// count are kept, missing fields are filled only for a summary cap, and an absent preview
// becomes a metadata-only copy so the cut is never silent. A body longer than
// maxMessagePreviewRunes is its own card_cap truncation; the summary length never replaces
// the body's original rune count, and an upstream reason with an unknown body length keeps
// OriginalRunes unset so the card shows the unknown-length notice.
func effectivePermissionPreview(ix proto.Interaction) *proto.ApprovalMessagePreview {
	if !permissionSummaryCapped(ix) {
		return ix.MessagePreview
	}
	var preview proto.ApprovalMessagePreview
	if ix.MessagePreview != nil {
		preview = *ix.MessagePreview
	}
	if preview.Truncated {
		if strings.TrimSpace(preview.TruncationReason) == "" {
			preview.TruncationReason = proto.MessagePreviewTruncationSummary
		}
		if preview.OriginalRunes <= 0 && strings.TrimSpace(preview.TruncationReason) == proto.MessagePreviewTruncationSummary {
			preview.OriginalRunes = permissionSummaryRunes(ix)
		}
		return &preview
	}
	if bodyRunes := len([]rune(preview.Body)); bodyRunes > maxMessagePreviewRunes {
		preview.Truncated = true
		preview.TruncationReason = proto.MessagePreviewTruncationCard
		if preview.OriginalRunes < bodyRunes {
			preview.OriginalRunes = bodyRunes
		}
		return &preview
	}
	preview.Truncated = true
	preview.TruncationReason = proto.MessagePreviewTruncationSummary
	preview.OriginalRunes = permissionSummaryRunes(ix)
	return &preview
}

// outwardBodyFullyVisible reports whether the Feishu card can show the complete
// body an outward write will send. Non-outward cards and exact owner proposals
// (which show their complete arguments unclipped in Summary) keep their existing
// behavior. An over-long summary that the card clips, an upstream-truncated
// preview and a preview whose non-empty body exceeds maxMessagePreviewRunes all
// fail; with no usable preview the card must carry editable text within
// maxEditInputRunes. Rendering and the allow callback share this gate so a card
// whose body or summary was cut or missing cannot approve one click.
func outwardBodyFullyVisible(ix proto.Interaction) bool {
	// An exact owner proposal shows its complete arguments in Summary, unclipped;
	// preparation refuses one that cannot be displayed in full.
	if !ix.IsOutwardCard() || exactOwnerProposal(ix) {
		return true
	}
	if permissionSummaryRunes(ix) > maxPermissionSummaryRunes {
		return false
	}
	p := ix.MessagePreview
	if p != nil && p.Truncated {
		return false
	}
	if p != nil && strings.TrimSpace(p.Body) != "" {
		if len([]rune(p.Body)) > maxMessagePreviewRunes {
			return false
		}
		return true
	}
	if strings.TrimSpace(ix.EditableText) == "" {
		return false
	}
	return len([]rune(ix.EditableText)) <= maxEditInputRunes
}

// permissionNeedsFullReview reports an outward permission card that requires full review in the app:
// the manager review floor or a body the card cannot show in full.
func permissionNeedsFullReview(ix proto.Interaction) bool {
	return ix.RequiresReview || !outwardBodyFullyVisible(ix)
}

// permissionReviewNote picks the full-review note: a body the card cannot show uses the outward body note,
// while a manager review floor without truncation points at full review in Persona.
func permissionReviewNote(l i18n.Lang, ix proto.Interaction) string {
	if !outwardBodyFullyVisible(ix) {
		return i18n.T(l, "assistant-feishu_cards.outward_body_in_app")
	}
	return i18n.T(l, "assistant-feishu_cards.permission_review_in_app")
}

// messagePreviewMarkdown renders the canonical additive message preview: target, sender,
// subject, mentions, attachments, quoted reply and the full body or an explicit card_cap notice.
func messagePreviewMarkdown(l i18n.Lang, p *proto.ApprovalMessagePreview) string {
	if p == nil {
		return ""
	}
	var meta []string
	target := strings.TrimSpace(p.TargetName)
	if target == "" {
		target = strings.TrimSpace(string(p.TargetID))
	}
	if target != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_target", i18n.Args{"target": target}))
	}
	sender := strings.TrimSpace(p.SenderLabel)
	if sender == "" {
		sender = strings.TrimSpace(p.SenderIdentity)
	}
	if sender == "" && p.SenderKey != "" {
		sender = string(p.SenderKey)
	}
	if sender != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_sender", i18n.Args{"sender": sender}))
	}
	if subject := strings.TrimSpace(p.Subject); subject != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_subject", i18n.Args{"subject": subject}))
	}
	if len(p.Mentions) > 0 {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_mentions", i18n.Args{"mentions": strings.Join(p.Mentions, ", ")}))
	}
	if len(p.Attachments) > 0 {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_attachments", i18n.Args{"attachments": strings.Join(p.Attachments, ", ")}))
	}
	reply := strings.TrimSpace(p.ReplyPreview)
	if reply == "" {
		reply = strings.TrimSpace(p.ReplyTo)
	}
	if reply != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_reply", i18n.Args{"reply": reply}))
	}
	body := p.Body
	knownLength := p.OriginalRunes
	unknownLength := p.Truncated && knownLength <= 0
	truncated := p.Truncated
	reason := strings.TrimSpace(p.TruncationReason)
	if r := []rune(body); len(r) > maxMessagePreviewRunes {
		body = string(r[:maxMessagePreviewRunes])
		truncated = true
		reason = proto.MessagePreviewTruncationCard
		if knownLength < len(r) {
			knownLength = len(r)
		}
	}
	if truncated && reason == "" {
		reason = proto.MessagePreviewTruncationCard
	}
	var b strings.Builder
	if len(meta) > 0 {
		b.WriteString(botcard.EscapeMarkdown(strings.Join(meta, "\n")))
		if strings.TrimSpace(body) != "" || truncated {
			b.WriteString("\n\n")
		}
	}
	if body != "" {
		b.WriteString(botcard.EscapeMarkdown(body))
	}
	if truncated {
		if knownLength > 0 && !unknownLength {
			b.WriteString(i18n.T(l, "assistant-feishu_cards.message_preview_truncated", i18n.Args{"reason": reason, "original": knownLength}))
		} else {
			b.WriteString(i18n.T(l, "assistant-feishu_cards.message_preview_truncated_unknown_length", i18n.Args{"reason": reason}))
		}
	}
	return b.String()
}

func voiceLintHardBlocksMarkdown(l i18n.Lang, report *proto.VoiceLintReport) string {
	if report == nil || len(report.HardBlocks) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<font color='red'>**%s**</font>",
		botcard.EscapeMarkdown(i18n.T(l, "assistant-feishu_cards.voice_lint_hard_block_title", i18n.Args{"count": len(report.HardBlocks)})))
	limit := min(len(report.HardBlocks), 6)
	for _, hb := range report.HardBlocks[:limit] {
		msg := strings.TrimSpace(hb.Msg)
		if msg == "" {
			msg = string(hb.Code)
		}
		fmt.Fprintf(&b, "\n- <font color='red'>%s</font>", botcard.EscapeMarkdown(clip(oneLine(msg), 220)))
		src := strings.TrimSpace(hb.SourceClause)
		out := strings.TrimSpace(hb.OutClause)
		if src != "" || out != "" {
			var parts []string
			if src != "" {
				parts = append(parts, i18n.T(l, "assistant-feishu_cards.voice_lint_source_clause", i18n.Args{"clause": clip(oneLine(src), 140)}))
			}
			if out != "" {
				parts = append(parts, i18n.T(l, "assistant-feishu_cards.voice_lint_out_clause", i18n.Args{"clause": clip(oneLine(out), 140)}))
			}
			fmt.Fprintf(&b, "\n  <font color='grey'>%s</font>", botcard.EscapeMarkdown(strings.Join(parts, " → ")))
		}
	}
	if len(report.HardBlocks) > limit {
		b.WriteString(i18n.T(l, "assistant-feishu_cards.clipped"))
	}
	return b.String()
}

func appendVoiceLintSoftCollapsible(l i18n.Lang, c *botcard.Card, report *proto.VoiceLintReport) {
	if report == nil || (len(report.SoftHints) == 0 && len(report.AutoFixes) == 0) {
		return
	}
	var lines []string
	limit := min(len(report.SoftHints), 8)
	for _, sh := range report.SoftHints[:limit] {
		msg := strings.TrimSpace(sh.Msg)
		if msg == "" {
			msg = string(sh.Code)
		}
		lines = append(lines, "- "+botcard.EscapeMarkdown(clip(oneLine(msg), 180)))
	}
	if len(report.AutoFixes) > 0 {
		fixLabels := make([]string, 0, len(report.AutoFixes))
		for _, fix := range report.AutoFixes {
			fixLabels = append(fixLabels, botcard.EscapeMarkdown(voiceLintAutoFixLabel(l, fix)))
		}
		lines = append(lines, fmt.Sprintf("**%s**: %s",
			botcard.EscapeMarkdown(i18n.T(l, "assistant-feishu_cards.voice_lint_auto_fixes_heading")),
			strings.Join(fixLabels, "; ")))
	}
	title := i18n.T(l, "assistant-feishu_cards.voice_lint_auto_fixes_heading")
	if len(report.SoftHints) > 0 {
		title = i18n.T(l, "assistant-feishu_cards.voice_lint_soft_hints_title", i18n.Args{"count": len(report.SoftHints)})
	}
	c.Collapsible(title, strings.Join(lines, "\n"))
}

func voiceLintAutoFixLabel(l i18n.Lang, code proto.VoiceAutoFixCode) string {
	switch code {
	case proto.VoiceAutoFixCodeCjkLatinSpace:
		return i18n.T(l, "assistant-feishu_cards.voice_lint_auto_fix_cjk_latin_space")
	case proto.VoiceAutoFixCodeTrailingPeriod:
		return i18n.T(l, "assistant-feishu_cards.voice_lint_auto_fix_trailing_period")
	default:
		return string(code)
	}
}

func editReasonSelectOptions(l i18n.Lang) []botcard.Option {
	return []botcard.Option{
		{Label: i18n.T(l, "assistant-feishu_cards.edit_reason_too_long"), Value: string(proto.VoiceLintEditReasonTooLong)},
		{Label: i18n.T(l, "assistant-feishu_cards.edit_reason_tone"), Value: string(proto.VoiceLintEditReasonTone)},
		{Label: i18n.T(l, "assistant-feishu_cards.edit_reason_fact_error"), Value: string(proto.VoiceLintEditReasonFactError)},
		{Label: i18n.T(l, "assistant-feishu_cards.edit_reason_overstepped"), Value: string(proto.VoiceLintEditReasonOverstepped)},
		{Label: i18n.T(l, "assistant-feishu_cards.edit_reason_other"), Value: string(proto.VoiceLintEditReasonOther)},
	}
}

// clipPlan is a plan longer than maxPlanRunes cut to its first channel.Split piece, then note. The piece ends at a line
// break where it can and closes a code block it cuts into, so the note reads as text, not as the code's last line.
func clipPlan(plan, note string) string {
	if len([]rune(plan)) <= maxPlanRunes {
		return plan
	}
	head := channel.Split(plan, maxPlanRunes)[0]
	if r := []rune(head); len(r) > maxPlanRunes { // Split hands back a plan of only line breaks whole
		head = string(r[:maxPlanRunes])
	}
	return head + note
}

// screenCard is the screen card, laid out and measured: the header and summary of c, its buttons, the screen and the
// raw panel, and the typed-answer form. The screen with the rest of the card has no size the caller can know ahead
// (a URL in a button, a long agent name), so it is laid out again with a smaller budget until the whole card fits;
// below minScreenBytes the card is what safeCard makes of it, and the screen is not what took the room.
func screenCard(l i18n.Lang, ix proto.Interaction, header *botcard.Card, open botcard.Button, val func(map[string]any) map[string]any) *botcard.Card {
	rawLimit := 2500 // screen.RawScreen // the folded panel shrinks too: a screen of control runes costs 6 bytes a rune in JSON
	for budget := maxScreenBytes; ; budget /= 2 {
		c := rebuildCard(header)
		c.Buttons(
			botcard.Btn(i18n.T(l, "assistant-feishu_cards.enter"), botcard.Default, val(map[string]any{"keys": "enter"})),
			botcard.Btn("Esc", botcard.Default, val(map[string]any{"keys": "esc"})),
			botcard.Btn("1", botcard.Default, val(map[string]any{"keys": "1"})),
			botcard.Btn("2", botcard.Default, val(map[string]any{"keys": "2"})),
		)
		md, kept := screenMarkdown(ix.Screen, budget)
		if kept && md != "" {
			md = i18n.T(l, "assistant-feishu_cards.clipped") + "\n\n" + md
		}
		c.Markdown(md)
		c.Collapsible(i18n.T(l, "assistant-feishu_cards.screen_raw"), rawPanel(ix.Screen, rawLimit))
		if !ix.Secret {
			c.Form("type", []any{botcard.Input("text", "", i18n.T(l, "assistant-feishu_cards.type_placeholder"), false)},
				botcard.Submit(i18n.T(l, "assistant-feishu_cards.send"), botcard.Primary, "screen_text", val(map[string]any{"typed": "1"})))
		} else {
			c.Note(i18n.T(l, "assistant-feishu_cards.secret_in_app"))
		}
		c.AppendToLinks(open)
		if len(c.JSON()) <= maxCardJSONBytes {
			return safeCard(l, c, open)
		}
		if budget <= minScreenBytes {
			// The screen is not what took the room (a button's URL, a long name): one last try with the raw panel cut
			// to a few lines, then whatever safeCard makes of it.
			if rawLimit > 120 {
				rawLimit = 120
				continue
			}
			return safeCard(l, c, open)
		}
		rawLimit /= 2
	}
}

// rawPanel is the whole screen in the folded panel, its tail limited to the last limit runes, fenced; the screen's
// own backticks cannot end the fence.
func rawPanel(text string, limit int) string {
	r := []rune(text)
	if limit > 0 && len(r) > limit {
		text = "…\n" + string(r[len(r)-limit:])
	}
	return "```\n" + strings.ReplaceAll(text, "```", "'''") + "\n```"
}

// rebuildCard is a fresh card carrying header's header, summary and any subtitle, but none of its elements: the
// screen card is built again at a smaller budget without appending to the one it replaces.
func rebuildCard(header *botcard.Card) *botcard.Card {
	c := botcard.NewCard("", "", "")
	if header.Header != nil {
		h := *header.Header
		c.Header = &h
	}
	c.Config = header.Config // the summary the chat list shows
	return c
}

// safeCard returns c, or, when it would still be too big for Feishu after the clipping above, a short card that sends
// the owner to the app and keeps only actions that are safe without the full request.
func safeCard(l i18n.Lang, c *botcard.Card, fallbackButtons ...botcard.Button) *botcard.Card {
	if len(c.JSON()) <= maxCardJSONBytes {
		return c
	}
	title := ""
	if c.Header != nil {
		title = c.Header.Title.Content
	}
	fallback := botcard.NewCard(title, botcard.Orange, "")
	fallback.Note(i18n.T(l, "assistant-feishu_cards.too_long_in_app"))
	return fallback.Buttons(fallbackButtons...)
}

// elicitationTarget is the link an elicitation may open and its host: an absolute http(s) URL with a host and no
// user or password (like the apps' urlTarget, web/src/lib/elicitation.ts), exactly as given; "" otherwise. A link
// such as https://github.com@evil.example/ reads as one site and opens another.
func elicitationTarget(raw string) (string, string) {
	target := strings.TrimSpace(raw)
	if !elicitationURLRe.MatchString(target) {
		return "", ""
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", ""
	}
	return target, u.Hostname()
}

// elicitationURLRe: http(s):// and then a host at once (not https:///host or https:host, which parsers forgive).
var elicitationURLRe = lazyre.New(`(?i)^https?://[^/\\?#@]`)

// elicitationCard is an MCP server asking to authorize (a link) or to fill in a form: what it asks on the card, its
// link as a button; a form is filled in the app (its values may be secrets), so only its fields' names are shown.
func elicitationCard(l i18n.Lang, ix proto.Interaction, v assistantwire.AskView, open botcard.Button, public bool) *botcard.Card {
	var msg, link, host string
	var fields []string
	if e := ix.Elicitation; e != nil {
		msg = strings.TrimSpace(e.Message)
		link, host = elicitationTarget(e.URL)
		var schema struct {
			Properties map[string]struct {
				Title string `json:"title"`
			} `json:"properties"`
		}
		if json.Unmarshal(e.RequestedSchema, &schema) == nil {
			for k, p := range schema.Properties {
				if t := strings.TrimSpace(p.Title); t != "" {
					k = t
				}
				fields = append(fields, k)
			}
			slices.Sort(fields)
		}
	}
	c := ixCard(l, v, "assistant-feishu_cards.tag_elicitation",
		i18n.T(l, "assistant-feishu_cards.elicitation_summary", i18n.Args{"message": clip(oneLine(msg), 60)}))
	if msg != "" {
		c.Markdown(botcard.EscapeMarkdown(clip(msg, 2000)))
	}
	if link != "" {
		// The host on its own line: the link's text could look like another site's (as the apps show it).
		c.Markdown(i18n.T(l, "assistant-feishu_cards.elicitation_host", i18n.Args{"host": botcard.Code(host)}))
		c.Note(i18n.T(l, "assistant-feishu_cards.elicitation_confirm_in_app"))
		authorize := botcard.LinkBtn(i18n.T(l, "assistant-feishu_cards.elicitation_open"), link)
		authorize["type"] = botcard.Primary
		return c.Buttons(authorize, open)
	}
	if len(fields) > 0 {
		c.Note(i18n.T(l, "assistant-feishu_cards.elicitation_fields", i18n.Args{"fields": clip(strings.Join(fields, "、"), 200)}))
	}
	c.Note(i18n.T(l, "assistant-feishu_cards.elicitation_in_app"))
	if open != nil && public {
		open["type"] = botcard.Primary
	}
	return c.Buttons(open)
}

func firstQuestion(ix proto.Interaction) string {
	if len(ix.Questions) > 0 {
		return ix.Questions[0].Question
	}
	return ""
}

func questionBlocks(l i18n.Lang, q proto.Question, bodyBudget int) []any {
	s := ""
	if q.Header != "" {
		s = "**" + botcard.EscapeMarkdown(clip(q.Header, 60)) + "**\n"
	}
	s += botcard.EscapeMarkdown(clip(q.Question, maxQuestionRunes))
	var blocks []any
	if body := questionBodyText(q, bodyBudget); body != "" {
		blocks = append(blocks, botcard.MarkdownBlock(s), map[string]any{
			"tag":  "div",
			"text": map[string]any{"tag": "plain_text", "content": body},
		})
		s = ""
	}
	descBudget := maxOptionDescBudget
	clippedOptions := 0
	for i, o := range q.Options {
		if i >= maxFormOptions {
			clippedOptions = len(q.Options) - i
			break
		}
		if o.Description != "" && descBudget > 0 {
			desc := clip(o.Description, maxOptionDescRunes)
			if len([]rune(desc)) > descBudget {
				desc = clip(desc, descBudget)
			}
			descBudget -= len([]rune(desc))
			s += "\n- " + botcard.EscapeMarkdown(clip(o.Label, 40)) + "：" + botcard.EscapeMarkdown(desc)
		}
	}
	if clippedOptions > 0 {
		s += i18n.T(l, "assistant-feishu_cards.clipped")
	}
	if len(blocks) > 0 {
		s = strings.TrimPrefix(s, "\n")
	}
	if s != "" {
		blocks = append(blocks, botcard.MarkdownBlock(s))
	}
	return blocks
}

// Feishu receives a plain-text excerpt so the preview cannot create mentions, links or media in a decision card.
func questionBodyText(q proto.Question, budget int) string {
	body := strings.TrimSpace(q.Body)
	if q.BodyFormat == "markdown" {
		body = textfmt.PlainDisplayMarkdown(body)
	}
	if body = textfmt.ClipBytes(body, budget); jsonCost(body) > budget {
		// A byte may need at most six bytes of JSON escaping.
		body = textfmt.ClipBytes(body, budget/6)
	}
	return body
}

// ixKindTags are the tags that say what an interaction's card is.
var ixKindTags = map[string]string{proto.IxQuestion: "assistant-feishu_cards.tag_question", proto.IxPlan: "assistant-feishu_cards.tag_plan",
	proto.IxPermission: "assistant-feishu_cards.tag_permission", proto.IxScreen: "assistant-feishu_cards.tag_screen",
	proto.IxElicitation: "assistant-feishu_cards.tag_elicitation"}

// ixWho is who asks, for a card's header: the task its agent works on, with the task's direction (AskView.Task), or
// else the agent; and under it the agent, its computer and the session's other name, the parts it has.
func ixWho(v assistantwire.AskView) (title, sub string) {
	agent, machine, secondary := v.Agent, v.Machine, v.Secondary
	task, same := v.Task, v.TaskSame
	switch {
	case task == "":
		return agent, dotJoin(machine, secondary)
	case same: // the agent is named after its task: the direction before it
		return task + agent, dotJoin(machine, secondary)
	}
	return task, dotJoin(agent, machine, secondary)
}

// cleanAskTitle makes the header title safe for a folded line. The core falls back to "Persona" when it knows no
// title; that names no specific conversation, so it is treated as absent. Like a card title, it is one line and an
// email address in a task name is masked before it can reach a plain-text notification.
func cleanAskTitle(title string) string {
	title = oneLine(maskEmails(title))
	if title == "Persona" {
		return ""
	}
	return title
}

// askWhere is the bounded task/session title a nudge or summary can add.
func askWhere(v assistantwire.AskView, limit int) string {
	title, _ := ixWho(v)
	return clip(cleanAskTitle(title), limit)
}

// maxAskSummaryRunes is botcard.NewCard's summary limit. When a title is appended, reserve room for it instead of
// letting the card's final clip cut the context off.
const (
	maxAskSummaryRunes = 60
	summaryWhereRunes  = 20
)

// ixSummaryWithWhere keeps the existing action phrase at the start of a card summary and adds the asking task or
// session after it. Room is reserved for the context so the card's final 60-rune clip cannot cut it away.
func ixSummaryWithWhere(l i18n.Lang, summary, where string) string {
	if where == "" {
		return summary
	}
	overhead := len([]rune(i18n.T(l, "assistant-feishu_cards.ask_summary_with_where",
		i18n.Args{"summary": "", "where": where})))
	budget := maxAskSummaryRunes - overhead - 1 // one rune for Clip's ellipsis
	if budget < 8 {
		budget = 8
	}
	summary = clip(oneLine(summary), budget)
	return i18n.T(l, "assistant-feishu_cards.ask_summary_with_where", i18n.Args{"summary": summary, "where": where})
}

// summaryShowsWhere reports whether the identifying prefix of the unclipped title is already inside the part of
// summary the card will display. It must test the title before Clip adds an ellipsis: a longer title's clipped form
// is not a substring of the place that ixTaskPlace wrote into a terminal summary.
func summaryShowsWhere(summary, title string) bool {
	runes := []rune(title)
	if len(runes) > summaryWhereRunes {
		title = string(runes[:summaryWhereRunes])
	}
	if title == "" {
		return true
	}
	runes = []rune(summary)
	if len(runes) > maxAskSummaryRunes {
		runes = runes[:maxAskSummaryRunes]
	}
	return strings.Contains(string(runes), title)
}

// ixCard starts the card asking ix: who asks in the header, orange (the owner is to act), its kind as a tag. The
// chat-list summary carries the same task/session context, because that is all the user sees when the card is folded.
func ixCard(l i18n.Lang, v assistantwire.AskView, kind, summary string) *botcard.Card {
	title, sub := ixWho(v)
	contextTitle := cleanAskTitle(title)
	where := clip(contextTitle, summaryWhereRunes)
	if v.Terminal && summaryShowsWhere(summary, contextTitle) {
		where = "" // a terminal dialog's summary already carries its task, agent and computer place
	}
	summary = ixSummaryWithWhere(l, summary, where)
	return botcard.NewCard(title, botcard.Orange, summary).Subtitle(sub).Tag(i18n.T(l, kind), botcard.Orange)
}

// answeredCard is an interaction's card once it is over: grey and small, what it asked in a line and how it ended,
// its conversation's page as a link in small text; no buttons.
func (s core) answeredCard(ctx context.Context, ix proto.Interaction, how string) *botcard.Card {
	return answeredCardOf(s.botLang(ctx), ix, s.h.AskView(ctx, ix), how)
}

// answeredCardOf is answeredCard from what the core says of ix.
func answeredCardOf(l i18n.Lang, ix proto.Interaction, v assistantwire.AskView, how string) *botcard.Card {
	title, sub := ixWho(v)
	c := botcard.NewCard(title, botcard.Grey, how).Subtitle(sub)
	if kind := ixKindTags[ix.Kind]; kind != "" {
		c.Tag(i18n.T(l, kind), botcard.Neutral)
	}
	var asked []string
	switch ix.Kind {
	case proto.IxQuestion:
		if ix.ToolName == sessionReviewTool && strings.TrimSpace(ix.Summary) != "" {
			asked = append(asked, botcard.EscapeMarkdown(clip(oneLine(ix.Summary), maxAnsweredQRunes)))
			break
		}
		qs := ix.Questions
		more := 0
		if len(qs) > maxAnsweredQuestions {
			more = len(qs) - maxAnsweredQuestions
			qs = qs[:maxAnsweredQuestions]
		}
		for _, q := range qs {
			asked = append(asked, botcard.EscapeMarkdown(clip(oneLine(q.Question), maxAnsweredQRunes)))
		}
		if more > 0 {
			asked = append(asked, strings.TrimSpace(i18n.T(l, "assistant-feishu_cards.clipped")))
		}
	case proto.IxPermission:
		asked = append(asked, botcard.EscapeMarkdown(v.Tool+" "+clip(oneLine(ix.Summary), 200)))
	case proto.IxPlan:
		asked = append(asked, botcard.EscapeMarkdown(clip(textfmt.PlanTitle(ix.Plan), 200)))
	}
	if len(asked) > 0 {
		c.Markdown("<font color='grey'>" + strings.Join(asked, "\n") + "</font>")
	}
	c.Markdown(botcard.ClosedOutcomeMarkdown(l, how))
	// The conversation's page rides on the card as a link, and the button on safeCard's short card, which takes its
	// place when this one would exceed Feishu's size budget.
	open, hint := openPage(l, v)
	if open != nil && v.OpenInline {
		c.Meta("[" + botcard.EscapeMarkdown(v.OpenLabel) + "](" + v.OpenURL + ")")
	}
	out := safeCard(l, c, open)
	if out != c || (open != nil && v.OpenInline) {
		out.Note(hint)
	}
	return out
}

var sharedCarrier = netip.MustParsePrefix("100.64.0.0/10")

// openPage keeps a local network link usable on that network. Loopback would open
// the reader's own device. Neither is a reliable way to reach Persona on a phone.
func openPage(l i18n.Lang, v assistantwire.AskView) (botcard.Button, string) {
	label, raw := strings.TrimSpace(v.OpenLabel), v.OpenURL
	if label == "" || raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip, _ := netip.ParseAddr(host)
	ip = ip.WithZone("").Unmap()
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || ip.IsLoopback() || ip.IsUnspecified() {
		return nil, i18n.T(l, "assistant-feishu_cards.open_app_directly")
	}
	if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || sharedCarrier.Contains(ip) || strings.HasSuffix(host, ".local") {
		return botcard.PageBtn(label, raw), i18n.T(l, "assistant-feishu_cards.local_link")
	}
	return botcard.PageBtn(label, raw), ""
}

func ixWhere(v assistantwire.AskView) string {
	place, _ := feishuAgentPlace(v)
	return ixTaskPlace(v, place)
}

func ixTaskPlace(v assistantwire.AskView, place string) string {
	task, same := v.Task, v.TaskSame
	switch {
	case task == "":
		return place
	case same:
		return task + place
	}
	return task + " · " + place
}

// feishuAgentPlace identifies the session even when the node supplied no title.
func feishuAgentPlace(v assistantwire.AskView) (place, secondary string) {
	agent, machine, secondary := v.Agent, v.Machine, v.Secondary
	if machine == "" {
		return agent, secondary
	}
	return agent + " · " + machine, secondary
}

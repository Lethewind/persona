package pushgrade

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Where a notify_user notice went, from the hub's answer (assistantwire.NotifyResult): the tool tells the model so it
// never assumes the user was alerted when nobody was (#8138), and the north star counts the notice as an interruption
// only when a device took it (northstar/north_star.go).

// Delivery-drop reasons shared with the hub. They are not Held: no grading intercept or briefing entry was created.
const (
	ReasonMuted          = "muted"
	ReasonNotifyCooldown = "ln_notify_cooldown_10m"
)

// Why no device took a notice when it was made (the work event's "missed", the readout's notify_missed).
const (
	MissedNoDevice      = "no_device"      // no phone, computer or browser could take it
	MissedFiltered      = "filtered"       // every device that could turned it off
	MissedKept          = "kept"           // only offline devices keep it for their next connection
	MissedHeld          = "held"           // push grading or attention mode held it back, and no connected device took it
	MissedHubAway       = "hub_away"       // the hub was away: the manager's outbox keeps it until the hub is back
	MissedRequestFailed = "request_failed" // the push request itself returned an error
)

// Copy states of one chat-channel copy, as the tool reports them.
const (
	CopySent    = "sent"    // the first Feishu card landed (or a notifications companion took it); a channel took the text
	CopyFailed  = "failed"  // nothing of it went out
	CopyPending = "pending" // not known yet when the tool answered
	CopySkipped = "skipped" // the channel is not in this hub (its module is left out or switched off): not a failure, not told
)

// Copy is one chat channel a notify_user copy goes to, as the answer needs it: an alias of the anonymous shape, since
// it is the copy report's own words (copies.go) and no concept of its own.
type Copy = struct {
	Channel string // a channel id ("feishu" for the Feishu bot, or an extension channel's id)
	Name    string // an extension channel's name; the Feishu bot is named in the answer's language
	State   string // CopySent, CopyFailed, CopyPending or CopySkipped
}

// IsDecisionGateHeldReason reports whether reason came from the default decision-rights gate (push grading off).
func IsDecisionGateHeldReason(reason string) bool {
	switch reason {
	case assistantwire.PushHeldDecisionGate,
		assistantwire.PushHeldDecisionGateQuoteUnverified,
		assistantwire.PushHeldDecisionGateQuoteUsed:
		return true
	default:
		return false
	}
}

// SuppressesCopies reports whether the hub deliberately suppressed this exact device notice: it was held by push
// grading or the decision-rights gate, muted, or inside the keyless cooldown. Such a notice gets no chat-channel copy,
// because a copy there would interrupt where the phone does not; no_device, filtered, kept and queued outcomes keep
// their existing copy behavior (#8268). A suppression is also no reason to promote a supervision turn to the owner.
func SuppressesCopies(res assistantwire.NotifyResult) bool {
	return res.Held || res.Reason == ReasonMuted || res.Reason == ReasonNotifyCooldown
}

// Missed is why no device took the notice res answers for, "" when one did or the hub did not say (a hub before it
// reported devices: counted as before, an interruption). A notice the hub deliberately suppressed is missed whatever
// its device count says: a hold that still reports devices, or a hold or delivery drop from a hub that reports no
// device count at all, never interrupted the owner (SuppressesCopies), so it is never counted as one.
func Missed(res assistantwire.NotifyResult) string {
	switch {
	case res.Queued:
		return MissedHubAway
	case res.Held:
		return MissedHeld
	case res.Reason == ReasonMuted || res.Reason == ReasonNotifyCooldown:
		return res.Reason
	case res.Devices != nil && *res.Devices > 0:
		return ""
	case res.Devices == nil:
		return ""
	case res.Kept > 0:
		return MissedKept
	case res.Reason == MissedFiltered:
		return MissedFiltered
	}
	return MissedNoDevice
}

// AnswerText is notify_user's result for the model, in the user's language l: dispatched to how many devices
// (asynchronous delivery not yet confirmed), held by push grading or attention mode (not re-pushed or auto-added to
// briefings), kept until a device or the hub is back, or received by nothing, and then where its copies to the chat
// channels went.
func AnswerText(l i18n.Lang, res assistantwire.NotifyResult, copies []Copy) string {
	copies = slices.DeleteFunc(slices.Clone(copies), func(c Copy) bool { return c.State == CopySkipped }) // a channel this hub does not have is not mentioned
	if len(copies) == 0 {
		return gradingAnswer(DevicesText(l, res), res)
	}
	// A copy went to a chat channel (#8268): the devices part no longer says the user was not alerted, since the copy
	// may well have reached them; it says so only when no device took it and every copy failed too.
	var lead string
	switch {
	case res.Queued:
		lead = i18n.T(l, "assistant-notify.hub_away_copied")
	case res.Reason == ReasonMuted || res.Reason == ReasonNotifyCooldown:
		lead = DevicesText(l, res)
	case res.Held, res.Devices == nil, *res.Devices > 0:
		lead = DevicesText(l, res)
	case res.Kept > 0:
		lead = i18n.T(l, "assistant-notify.kept_copied", i18n.Args{"count": res.Kept})
	case res.Reason == MissedFiltered:
		lead = i18n.T(l, "assistant-notify.filtered_copied")
	default:
		lead = i18n.T(l, "assistant-notify.no_device_copied")
	}
	out, reached := lead, false
	for _, c := range copies {
		name := c.Name
		if c.Channel == "feishu" {
			name = i18n.T(l, "assistant-channels_runs.feishu")
		}
		key := "assistant-notify.copy_pending"
		switch c.State {
		case CopySent:
			key = "assistant-notify.copy_sent"
		case CopyFailed:
			key = "assistant-notify.copy_failed"
		}
		out = i18n.T(l, "assistant-notify.then", i18n.Args{"first": out, "second": i18n.T(l, key, i18n.Args{"name": name})})
		reached = reached || c.State != CopyFailed
	}
	if !reached && Missed(res) != "" {
		out = i18n.T(l, "assistant-notify.then", i18n.Args{"first": out, "second": i18n.T(l, "assistant-notify.not_alerted")})
	}
	return gradingAnswer(out, res)
}

func gradingAnswer(text string, res assistantwire.NotifyResult) string {
	if res.GradingBasis != "" {
		return text + " (push_grading=" + res.GradingBasis + ")"
	}
	return text
}

// DevicesText is a notice's answer about the devices alone: what it says when no copy went to a chat channel.
func DevicesText(l i18n.Lang, res assistantwire.NotifyResult) string {
	switch {
	case res.Queued:
		return i18n.T(l, "assistant-notify.hub_away_notice")
	case res.Reason == ReasonMuted:
		return i18n.T(l, "assistant-notify.muted_notice")
	case res.Reason == ReasonNotifyCooldown:
		return i18n.T(l, "assistant-notify.cooldown_notice")
	case res.Held:
		if IsDecisionGateHeldReason(res.Reason) {
			return DecisionGateText(l, res.Reason)
		}
		// ln mode kept it off the phone (a non-main conversation's ordinary notice): say so, so the model does not
		// believe the user was alerted.
		return i18n.T(l, "assistant-notify.ln_held_notice")
	case res.Devices == nil:
		return i18n.T(l, "assistant-notify.dispatched_notice")
	case *res.Devices > 0:
		return i18n.T(l, "assistant-notify.sent_notice", i18n.Args{"count": *res.Devices})
	case res.Kept > 0:
		return i18n.T(l, "assistant-notify.kept_notice", i18n.Args{"count": res.Kept})
	case res.Reason == MissedFiltered:
		return i18n.T(l, "assistant-notify.filtered_notice")
	}
	return i18n.T(l, "assistant-notify.no_device_notice")
}

// DecisionGateText tells the model why the default decision-rights gate held a notice.
func DecisionGateText(l i18n.Lang, reason string) string {
	switch reason {
	case assistantwire.PushHeldDecisionGateQuoteUnverified:
		return i18n.T(l, "assistant-notify.decision_gate_quote_unverified")
	case assistantwire.PushHeldDecisionGateQuoteUsed:
		return i18n.T(l, "assistant-notify.decision_gate_quote_used")
	default:
		return i18n.T(l, "assistant-notify.decision_gate_notice")
	}
}

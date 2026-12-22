package logicalrow

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// HasPendingInput reports whether the row holds input that still blocks idle work.
// Preserve other queues' holds, including entries from peers without a logical reason.
func HasPendingInput(row *proto.Session) bool {
	return row.Undelivered != nil && slices.ContainsFunc(*row.Undelivered, func(m proto.UndeliveredMessage) bool {
		return !m.Reason.Valid() || m.State == proto.UndeliveredWaiting
	})
}

// DeliveryState overlays active logical input on the state derived from the runtime.
func DeliveryState(row *proto.Session) string {
	switch row.State {
	case "", proto.StateOffline:
		if row.Status != proto.StatusInterrupted {
			return row.State
		}
		fallthrough
	case proto.StateIdle, proto.StateUnread, proto.StateUnknown:
		if row.Undelivered != nil && slices.ContainsFunc(*row.Undelivered, func(m proto.UndeliveredMessage) bool {
			return m.Reason.Valid() && m.State == proto.UndeliveredWaiting
		}) {
			return proto.StateWorking
		}
	}
	return row.State
}

// UndeliveredMessages turns queue rows (in queue order per conversation) into the row's messages.
func UndeliveredMessages(lang i18n.Lang, rows []db.ConversationUndeliveredInput, deadline time.Duration) map[[2]string][]proto.UndeliveredMessage {
	out := map[[2]string][]proto.UndeliveredMessage{}
	for start := 0; start < len(rows); {
		key := [2]string{rows[start].LogicalMachine, rows[start].LogicalSession}
		end := start
		for end < len(rows) && rows[end].LogicalMachine == key[0] && rows[end].LogicalSession == key[1] {
			end++
		}
		group := rows[start:end]
		start = end
		head, queued := "", 0
		for _, r := range group {
			switch r.Input.State {
			case "sending", "in_doubt":
				if head == "" {
					head = r.Input.ClientMsgID
				}
			case "queued":
				queued++
			}
		}
		ahead := 0
		list := make([]proto.UndeliveredMessage, 0, len(group))
		for _, r := range group {
			m := proto.UndeliveredMessage{ID: r.Input.ClientMsgID, Text: r.Text, Images: r.Images, At: r.CreatedAt.UTC(), State: proto.UndeliveredWaiting}
			switch r.Input.State {
			case db.ConversationInputExpired:
				m.State, m.Reason, m.Since = proto.UndeliveredFailed, proto.UndeliveredReceiptExpired, r.ExpiredAt.UTC()
			case "sending", "in_doubt":
				m.Reason, m.Since, m.Deadline, m.Behind = proto.UndeliveredAwaitingReceipt, r.Input.ClaimedAt.UTC(), r.Input.ClaimedAt.Add(deadline).UTC(), queued
				ahead++
			default:
				m.Since, m.Ahead = r.CreatedAt.UTC(), ahead
				switch {
				case head != "":
					m.Reason, m.BlockedBy = proto.UndeliveredBehindUnconfirmed, wireids.ClientMsgID(head)
				case r.SwitchPending:
					m.Reason = proto.UndeliveredSwitchPending
				default:
					m.Reason = proto.UndeliveredQueued
				}
				ahead++
			}
			m.Error = UndeliveredLine(lang, m.Reason)
			if r.Input.State == db.ConversationInputExpired && r.Input.BlockedReason == db.ConversationDeliveryStartupRefused {
				m.Error = i18n.T(lang, "assistant-undelivered.not_started")
			}
			list = append(list, m)
		}
		out[key] = list
	}
	return out
}

// UndeliveredLine is the line under the bubble, in the owner's language.
func UndeliveredLine(lang i18n.Lang, reason proto.UndeliveredReason) string {
	switch reason {
	case proto.UndeliveredAwaitingReceipt:
		return i18n.T(lang, "assistant-undelivered.awaiting_receipt")
	case proto.UndeliveredBehindUnconfirmed:
		return i18n.T(lang, "assistant-undelivered.behind_unconfirmed")
	case proto.UndeliveredSwitchPending:
		return i18n.T(lang, "assistant-undelivered.switch_pending")
	case proto.UndeliveredReceiptExpired:
		return i18n.T(lang, "assistant-undelivered.receipt_expired")
	}
	return i18n.T(lang, "assistant-undelivered.queued")
}

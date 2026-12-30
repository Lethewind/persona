package externalsources

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	watchAckPrepareTimeout = 5 * time.Second
	watchAckSendTimeout    = 10 * time.Second
	watchAckSettleTimeout  = 5 * time.Second
	watchAckFreshness      = 15 * time.Minute
	watchAckKind           = "watch_auto_reply"
)

type watchAckStore interface {
	LoadExternalInboxItem(context.Context, w.ExternalInboxItemID) (json.RawMessage, error)
	ClaimExternalWatchAck(context.Context, w.ExternalWatchID, string, time.Time) (bool, error)
	RecordSentAsUser(context.Context, db.SentAsUser) (int64, error)
	SetSentAsUserOutcome(context.Context, int64, string) error
}

type watchAckResultStore interface {
	SetSentAsUserResult(context.Context, int64, string, string) error
}

type watchAckIntentStore interface {
	RecordSentAsUserIntent(context.Context, db.SentAsUser) (int64, bool, error)
}

type watchAckSettlementSeqStore interface {
	SetSentAsUserSettlementSeq(context.Context, int64, string, string, string, map[string]string) (int64, bool, error)
}

type watchAckItem struct {
	ID            string                       `json:"id"`
	Source        string                       `json:"source"`
	Kind          string                       `json:"kind"`
	Last          string                       `json:"last"`
	DoneAt        time.Time                    `json:"done_at"`
	MergedInto    string                       `json:"merged_into"`
	RepliedOf     string                       `json:"replied_of"`
	OwnerResponse *connectorwire.OwnerResponse `json:"owner_response"`
	Agent         *watchAckAgent               `json:"agent"`
	Lark          *w.InboxLark                 `json:"lark"`
	Connector     *w.InboxConnector            `json:"connector"`
}

type watchAckAgent struct {
	SentOf string `json:"sent_of"`
}

type watchAckSend struct {
	store   watchAckStore
	watchID w.ExternalWatchID
	inboxID string
	auditID int64
	row     db.SentAsUser
	params  map[string]any
}

func (c *Component) AcknowledgeWatchMatch(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) {
	if watch.AckText == "" {
		return
	}
	prepareCtx, cancel := context.WithTimeout(ctx, watchAckPrepareTimeout)
	defer cancel()
	send, ok := c.prepareWatchAck(prepareCtx, watch, work, now)
	if !ok {
		return
	}
	go c.sendWatchAck(context.WithoutCancel(ctx), send)
}

func (c *Component) prepareWatchAck(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) (watchAckSend, bool) {
	inboxID := string(work.InboxID)
	skip := func(why string) (watchAckSend, bool) {
		c.host.Logf("watch auto-reply %s: skipped for inbox item %s: %s", watch.ID, inboxID, why)
		return watchAckSend{}, false
	}
	switch {
	case work.Ref.Provider != "lark":
		return skip("the event is not from Lark")
	case inboxID == "":
		return skip("the event has no inbox item to reply to")
	case !slices.ContainsFunc(work.Senders, func(s string) bool { return strings.TrimSpace(s) != "" }):
		return skip("the message has no sender")
	case work.ReceivedAt.IsZero() || now.Sub(work.ReceivedAt) > watchAckFreshness:
		return skip("the message arrived more than 15 minutes ago")
	}
	store, ok := c.host.Store().(watchAckStore)
	if !ok {
		return skip("the store cannot read inbox items or record sends")
	}
	raw, err := store.LoadExternalInboxItem(ctx, work.InboxID)
	if err != nil {
		return skip("reading the inbox item failed: " + err.Error())
	}
	if len(raw) == 0 {
		return skip("the inbox item no longer exists")
	}
	var item watchAckItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return skip("the inbox item could not be decoded: " + err.Error())
	}
	thread, replyable := watchAckThread(item)
	switch {
	case item.Source == "":
		return skip("the inbox item has no source")
	case !item.DoneAt.IsZero() || item.MergedInto != "":
		return skip("the item is closed")
	case item.Kind == "bot_handoff":
		return skip("the item is a bot handoff")
	case item.Kind == string(w.InboxItemKindBot):
		return skip("the item is a chat with a bot or app")
	case item.OwnerResponse != nil && item.OwnerResponse.Kind == connectorwire.OwnerResponseReply,
		item.RepliedOf != "" && (item.RepliedOf == item.Last || item.RepliedOf == work.Cursor),
		item.Agent != nil && item.Agent.SentOf != "" && (item.Agent.SentOf == item.Last || item.Agent.SentOf == work.Cursor):
		return skip("the owner or Persona already replied after the newest message")
	case !replyable:
		return skip("its source cannot reply to it")
	case c.requiresChosenSender(item.Source):
		return skip("this source needs a chosen sender identity, which automatic replies do not support")
	}
	claimed, err := store.ClaimExternalWatchAck(ctx, watch.ID, item.Source+"\n"+thread, now)
	if err != nil {
		c.host.Logf("watch auto-reply %s: not sent to inbox item %s: reserving the reply failed: %v", watch.ID, inboxID, err)
		return watchAckSend{}, false
	}
	if !claimed {
		return skip("a rule already replied in this chat or topic within the last hour, or this rule already sent 10 replies in the last hour")
	}
	chat, ok := outboundvoice.LarkChatFeed(thread)
	if !ok {
		chat, _, _ = strings.Cut(thread, ":")
	}
	sum := sha256.Sum256([]byte(string(watch.ID) + "\n" + work.Key))
	u := sum[16:]
	u[6], u[8] = u[6]&0x0f|0x50, u[8]&0x3f|0x80
	clientID := fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
	sendID := "watch-ack:" + hex.EncodeToString(sum[:16])
	itemID := cmp.Or(item.ID, inboxID)
	accountScope := ""
	if item.Lark != nil && item.Lark.AccountID > 0 {
		accountScope = strconv.Itoa(item.Lark.AccountID)
	}
	targetMap := outboundvoice.AuditTarget(item.Source, chat, string(connectorwire.OutboundIdentityUser), "", thread, "", "", false)
	if accountScope != "" {
		targetMap["account_scope"] = accountScope
	}
	switch strings.ToLower(strings.TrimSpace(item.Kind)) {
	case "group":
		targetMap["target_kind"] = string(connectorwire.TargetKindGroup)
	case "dm":
		targetMap["target_kind"] = string(connectorwire.TargetKindUserP2P)
	}
	if item.Lark != nil && (item.Lark.IsTopic || item.Lark.ThreadKind == "topic" || item.Lark.ThreadKind == "thread") && strings.TrimSpace(item.Lark.ReplyTo) != "" {
		targetMap["reply_to"] = strings.TrimSpace(item.Lark.ReplyTo)
		targetMap["reply_in_thread"] = "true"
		targetMap["thread_id"] = strings.TrimSpace(item.Lark.ReplyTo)
	}
	target, _ := json.Marshal(targetMap)
	origin, _ := json.Marshal(map[string]string{"watch_id": string(watch.ID)})
	eventID := outboundvoice.NewOutboundEventID()
	throughMap := outboundvoice.AuditThrough(watchAckKind, string(watch.ID), "", watchAckKind, "", "", "", "")
	throughMap["outbound_event_id"] = eventID
	throughMap["boot_epoch"] = outboundvoice.ProcessBootEpoch()
	throughMap["claim_key"] = "inbox:" + sendID
	if itemID != "" {
		throughMap["inbox_item_id"] = itemID
	}
	through, _ := json.Marshal(throughMap)
	row := db.SentAsUser{
		At:              time.Now(),
		Connector:       item.Source,
		Action:          "message_send",
		Text:            watch.AckText,
		Summary:         watch.AckText,
		Target:          target,
		Origin:          origin,
		LetThrough:      through,
		OutboundEventID: connectorwire.OutboundEventID(eventID),
	}
	var (
		auditID  int64
		existing bool
	)
	if is, ok := store.(watchAckIntentStore); ok {
		auditID, existing, err = is.RecordSentAsUserIntent(ctx, row)
	} else {
		auditID, err = store.RecordSentAsUser(ctx, row)
	}
	if err != nil {
		c.host.Logf("watch auto-reply %s: not sent to inbox item %s: recording the send failed: %v", watch.ID, inboxID, err)
		return watchAckSend{}, false
	}
	if existing {
		return skip("outbound_event_id already recorded")
	}
	row.ID = auditID
	params := map[string]any{
		"source":            item.Source,
		"reply":             connectorwire.InboxReply{Thread: thread, ItemID: itemID, Last: item.Last, Text: watch.AckText, ClientID: clientID},
		"send_id":           sendID,
		"outbound_event_id": eventID,
		"pre_recorded":      true,
		"inbox_item_id":     itemID,
	}
	if accountScope != "" {
		params["account_scope"] = accountScope
	}
	return watchAckSend{
		store:   store,
		watchID: watch.ID,
		inboxID: inboxID,
		auditID: auditID,
		row:     row,
		params:  params,
	}, true
}

func watchAckThread(item watchAckItem) (string, bool) {
	switch {
	case item.Connector != nil:
		return item.Connector.Thread, item.Connector.CanReply && item.Connector.Thread != ""
	case item.Source == "lark" && item.Lark != nil && strings.TrimSpace(item.Lark.FeedID) != "":
		return string(inboxview.AppendMigratedThread(nil, true, item.Lark.AccountID, item.Lark.FeedID, false, 0, "", "", false, "")), true
	default:
		return "", false
	}
}

func (c *Component) sendWatchAck(ctx context.Context, send watchAckSend) {
	releaseInFlight := outboundvoice.TrackInFlightSend(send.auditID)
	defer releaseInFlight()
	sendCtx, cancelSend := context.WithTimeout(ctx, watchAckSendTimeout)
	stop := context.AfterFunc(c.host.RunCtx(), cancelSend)
	var sent w.InboxSent
	err := c.host.AppCall(sendCtx, w.AppInbox, w.InboxReply, send.params, &sent)
	stop()
	cancelSend()
	outcome, ref := string(connectorwire.SendFactOutcomeSent), proto.CleanMessageRef(sent.MessageRef)
	switch {
	case err != nil:
		outcome, ref = string(connectorwire.SendFactOutcomeOutcomeUnknown), ""
	case sent.Already:
		outcome = string(connectorwire.SendFactOutcomeAlreadyDelivered)
	}
	settleCtx, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), watchAckSettleTimeout)
	defer cancelSettle()
	var (
		saveErr      error
		settledSeq   int64
		transitioned = true
	)
	if ss, ok := send.store.(watchAckSettlementSeqStore); ok {
		settledSeq, transitioned, saveErr = ss.SetSentAsUserSettlementSeq(settleCtx, send.auditID, outcome, ref, "", nil)
	} else if rs, ok := send.store.(watchAckResultStore); ok {
		saveErr = rs.SetSentAsUserResult(settleCtx, send.auditID, outcome, ref)
		settledSeq = send.auditID
	} else {
		saveErr = send.store.SetSentAsUserOutcome(settleCtx, send.auditID, outcome)
		settledSeq = send.auditID
	}
	releaseInFlight()
	if saveErr == nil && transitioned {
		row := send.row
		row.MessageRef = ref
		row.SettledSeq = settledSeq
		var lt map[string]any
		if len(row.LetThrough) > 0 && json.Unmarshal(row.LetThrough, &lt) == nil && lt != nil {
			lt["outcome"] = outcome
			if b, mErr := json.Marshal(lt); mErr == nil {
				row.LetThrough = b
			}
		}
		c.notifySendFact(row, settledSeq)
	}
	switch {
	case err != nil && saveErr != nil:
		c.host.Logf("watch auto-reply %s: sending to inbox item %s failed: %v; saving outcome %s of audit %d also failed: %v", send.watchID, send.inboxID, err, outcome, send.auditID, saveErr)
	case err != nil:
		c.host.Logf("watch auto-reply %s: sending to inbox item %s failed, audit %d marked %s: %v", send.watchID, send.inboxID, send.auditID, outcome, err)
	case saveErr != nil:
		c.host.Logf("watch auto-reply %s: replied to inbox item %s, but saving outcome %s of audit %d failed: %v", send.watchID, send.inboxID, outcome, send.auditID, saveErr)
	default:
		c.host.Logf("watch auto-reply %s: replied to inbox item %s, audit %d marked %s", send.watchID, send.inboxID, send.auditID, outcome)
	}
}

package turnresume

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// channelState is the narrow slice of the assistant's persisted channels.state
// the interruption notice needs: the live runs and the durable reply anchors
// (latest plus previous). It is read through the platform Store so this
// component stays in its own package and the assistant root package keeps its
// line ratchet.
type channelState struct {
	Runs          []channelRun             `json:"runs,omitempty"`
	ChannelAnchor map[string]channelAnchor `json:"channel_anchor,omitempty"`
}

type channelRun struct {
	MachineID      string           `json:"machine_id"`
	SessionID      string           `json:"session_id"`
	Channel        string           `json:"channel,omitempty"`
	ReplyTo        string           `json:"reply_to,omitempty"`
	MsgIDs         []string         `json:"msg_ids,omitempty"`
	Folded         []channel.Folded `json:"folded,omitempty"`
	Recalled       bool             `json:"recalled,omitempty"`
	ReceiptPending bool             `json:"receipt_pending,omitempty"`
	Held           bool             `json:"held,omitempty"`
}

type channelAnchor struct {
	Contribution string          `json:"contribution"`
	ReplyTo      string          `json:"reply_to"`
	ChatID       string          `json:"chat_id,omitempty"`
	TopicID      string          `json:"topic_id,omitempty"`
	Private      bool            `json:"private,omitempty"`
	Sequence     int64           `json:"sequence,omitempty"`
	Previous     []channelAnchor `json:"previous,omitempty"`
	Shared       bool            `json:"shared,omitempty"`
}

// notifyInterruptedChannel posts one short visible notice to the originating
// channel topic when a turn can never be auto-resumed. It is best-effort and a
// no-op for turns that did not originate from a durable channel anchor: an
// App/Web/CLI/system turn (or an empty client message id) never matches an
// anchor's channel client_msg_id, so it can never leak into a historical DM or
// group anchor.
func (c *Component) notifyInterruptedChannel(ctx context.Context, t db.TurnExecution) {
	store := c.host.Store()
	if store == nil {
		return
	}
	var state channelState
	if _, err := store.Setting(ctx, "channels.state", &state); err != nil {
		c.host.Logf("turn resume %s: read channel anchors: %v", shortID(t.Session), err)
		return
	}
	anchor, ok := interruptedChannelNotice(state, t)
	if !ok {
		return
	}
	lang := i18n.Lang(c.host.Lang(ctx).Name())
	text := i18n.T(lang, "assistant-channels_runs.interrupted_notice")
	params := map[string]any{
		"channel":  anchor.Contribution,
		"ref":      "turn-interrupted-" + anchor.Contribution + "-" + anchor.ReplyTo,
		"text":     text,
		"kind":     "answer",
		"reply_to": anchor.ReplyTo,
	}
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := c.host.AppCall(sendCtx, assistantwire.AppChannels, assistantwire.ChannelsSend, params, nil); err != nil {
		c.host.Logf("turn resume %s: interrupted notice to %s failed: %v", shortID(t.Session), anchor.Contribution, err)
	}
}

// interruptedChannelNotice decides whether t is a channel-origin turn and
// returns its anchor. The turn must carry the exact channel client_msg_id the
// anchor wrote, the anchor may be the latest or any previous one, and a live
// non-recalled run on the same (machine, session) that still owns the message
// suppresses the notice because it posts its own ending.
func interruptedChannelNotice(state channelState, t db.TurnExecution) (channelAnchor, bool) {
	if t.ClientMsgID == "" || t.Machine == "" || t.Session == "" {
		return channelAnchor{}, false
	}
	var target channelAnchor
	found := false
	for _, anchor := range anchorsFor(state.ChannelAnchor, t.Machine, t.Session) {
		if anchor.Contribution == "" || anchor.ReplyTo == "" {
			continue
		}
		if channel.ClientMsgID(anchor.Contribution, anchor.ReplyTo) != t.ClientMsgID {
			continue
		}
		target, found = anchor, true
		break
	}
	if !found {
		return channelAnchor{}, false
	}
	for _, r := range state.Runs {
		if r.MachineID != t.Machine || r.SessionID != t.Session || r.Recalled {
			continue
		}
		if runOwnsChannelTurn(r, target, t.ClientMsgID) {
			return channelAnchor{}, false
		}
	}
	return target, true
}

func runOwnsChannelTurn(r channelRun, anchor channelAnchor, clientMsgID string) bool {
	if r.Channel != "" && r.Channel != anchor.Contribution {
		return false
	}
	if r.ReplyTo != "" && r.ReplyTo == anchor.ReplyTo {
		return true
	}
	if slices.Contains(r.MsgIDs, clientMsgID) {
		return true
	}
	for _, f := range r.Folded {
		if f.ReplyTo != "" && f.ReplyTo == anchor.ReplyTo {
			return true
		}
	}
	return false
}

func anchorsFor(anchors map[string]channelAnchor, machine, session string) []channelAnchor {
	latest, ok := lookupChannelAnchor(anchors, machine, session)
	if !ok {
		return nil
	}
	out := make([]channelAnchor, 0, 1+len(latest.Previous))
	out = append(out, latest)
	out = append(out, latest.Previous...)
	return out
}

func lookupChannelAnchor(anchors map[string]channelAnchor, machine, session string) (channelAnchor, bool) {
	if len(anchors) == 0 || machine == "" || session == "" {
		return channelAnchor{}, false
	}
	if a, ok := anchors[anchorKey(machine, session)]; ok {
		return a, true
	}
	// Older persisted state could carry the raw unescaped key.
	if raw := machine + "/" + session; raw != anchorKey(machine, session) {
		if a, ok := anchors[raw]; ok {
			return a, true
		}
	}
	for key, a := range anchors {
		if km, ks, ok := splitAnchorKey(key); ok && km == machine && ks == session {
			return a, true
		}
	}
	return channelAnchor{}, false
}

func anchorKey(machine, session string) string {
	return url.PathEscape(machine) + "/" + url.PathEscape(session)
}

func splitAnchorKey(key string) (machine, session string, ok bool) {
	machine, session, ok = strings.Cut(key, "/")
	if !ok {
		return "", "", false
	}
	if decoded, err := url.PathUnescape(machine); err == nil {
		machine = decoded
	}
	if decoded, err := url.PathUnescape(session); err == nil {
		session = decoded
	}
	return machine, session, true
}

// AdoptChannelStart returns the session-binding fields a newly started channel
// run assigns and asynchronously vouches its first message in the recovery
// ledger. The assistant root package replaces its original one-line assignment
// with this one call, keeping the root line ratchet flat; all coordination lives
// in this subpackage.
func (c *Component) AdoptChannelStart(machine, session, contribution, replyTo, text string, owner bool) (m, s, probe string, head bool) {
	if owner {
		go c.RecordChannelFirstTurn(context.Background(), machine, session, channel.ClientMsgID(contribution, replyTo), text)
	}
	return machine, session, "", true
}

// RecordChannelFirstTurn vouches a channel conversation's first message in the
// recovery ledger. Start can return before the node lists the new session, so the
// idempotent RecordOwner/adopt path is retried briefly and the durable row is
// verified before stopping. It runs detached so dispatch is not delayed.
func (c *Component) RecordChannelFirstTurn(ctx context.Context, machine, session, clientID, text string) {
	c.recordFirstTurn(ctx, machine, session, clientID, text, db.TurnExecutionConfig{}, false)
}

func (c *Component) recordFirstTurn(ctx context.Context, machine, session, clientID, text string, config db.TurnExecutionConfig, system bool) {
	if c.ledger() == nil || machine == "" || session == "" || clientID == "" {
		return
	}
	record := Ledger.RecordFirstOwnerTurnInput
	if system {
		record = Ledger.RecordSystemTurnInput
	}
	deadline := time.Now().Add(20 * time.Second)
	delay := 500 * time.Millisecond
	for {
		recordCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		c.recordTurn(recordCtx, machine, session, clientID, text, config, record)
		cancel()
		store, ok := c.host.Store().(turnExecutionExistence)
		if ok {
			if exists, err := store.TurnExecutionExists(ctx, machine, session, clientID); err == nil && exists {
				return
			}
		}
		if time.Now().After(deadline) {
			c.host.Logf("turn resume %s: first-turn ledger record not confirmed for %s", shortID(session), clientID)
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > 4*time.Second {
			delay = 4 * time.Second
		}
	}
}

// turnExecutionExistence is the durable-row check the first-turn registration
// retries against. *db.DB implements it.
type turnExecutionExistence interface {
	TurnExecutionExists(context.Context, string, string, string) (bool, error)
}

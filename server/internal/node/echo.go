package node

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Which transcript line is the message an app sent (docs/protocol/protocol.md "Matching pending messages"). The app sends with a
// client_msg_id and shows a pending bubble until the transcript has the message, but Claude Code, Codex and the
// runtimes give that line ids of their own. After a send that reached the pane (or may have), the node expects its
// copy: in the order sent, the first user line written after the transcript's end at the time it was typed whose words
// fit what was typed. Every item of that line (its words, its pictures; the notice a /compact became) goes out with
// the client_msg_id, in pushes and pages alike. The hub keeps what the node expects and found (sent_messages.echo,
// told with session.echo) and hands it back to a node that started again (session.echoes): the link outlives the node
// process, and a message the node was still waiting for is found after the restart too.
// A session.start input uses the same matching protocol without claiming a send (session_start_echoes).
//
// A session's items can come from somewhere else than when the message was sent (#8358). A runtime's session reads its
// runtime's own items until its row names a Claude transcript here (a new session before its first turn, a takeover
// answered without one, a list that left it out), then the transcript, with ids and seqs of its own. A record counts
// where it was sent or found (In): one still expected, or found among the runtime's items, is looked for again where
// the items come from now, by its words and its time from the start, since its seq counted elsewhere. A line found in
// the transcript stays the record's: the runtime's items stand in for the transcript only until it is named. Before,
// the id stayed on the runtime's line, and the app's bubble stayed pending or the message showed twice.

// transcriptindex.EchoRecord is one send the node ties to the transcript: expected while Line is "", found after.

func (n *Node) runtimeEchoOrigin(id string) (key string, serial int, gen uint64, isRuntime bool) {
	if n.runtimes != nil && n.runtimeTranscript(id) == "" {
		if h, g, ok := n.runtimes.ownerConnGen(id); ok {
			return n.runtimeTrackKey(h, g, id), h.serial, g, true
		}
		if h, g, _, ok := n.runtimes.belongsGen(id); ok && h != nil {
			return n.runtimeTrackKey(h, g, id), h.serial, g, true
		}
	}
	return id, 0, 0, false
}

func recordEchoStart(n *Node, record *transcriptindex.EchoRecord, id, text string) {
	record.SessionID, record.Text, record.StartInput = id, text, true
	key, serial, gen, ok := n.runtimeEchoOrigin(id)
	if ok {
		record.In, record.AfterSeq, record.OwnerSerial, record.OwnerGen = transcriptindex.EchoInRuntime, 0, serial, gen
	}
	if n.echoes.ExpectKey(key, *record) {
		n.notifyEcho(*record)
	}
}

type echoAfter struct {
	seq     int
	in      string
	history string
}

// echoBase is where the session's transcript ends before a send is typed (what it has so far is read, and pushed to
// a watching hub, first); seq 0 when there is none yet (a session still starting).
func (n *Node) echoBase(id string) echoAfter {
	f, err := n.file(id)
	if err != nil {
		return echoAfter{in: transcriptindex.EchoInTranscript}
	}
	if err := n.refresh(id, f); err != nil {
		return echoAfter{seq: f.LastSeq(), in: transcriptindex.EchoInTranscript}
	}
	end := f.End()
	return echoAfter{seq: end.To, in: transcriptindex.EchoInTranscript, history: end.History}
}

// sendEchoed runs send and records it to tie; once it reached the pane, or may have, the hub is told (it hands the
// record back after a restart), and a send that surely did not is forgotten.
//
// The record is expected before the words are typed: Claude Code writes the line as soon as it takes the message, and
// a watch that pushed it before the send returned sent it without its client_msg_id, never to carry it in a push
// again (the app's bubble then waited for a page).
func (n *Node) sendEchoed(id, clientMsgID, text string, images int, after echoAfter, send func() error) error {
	return n.sendWithEcho(id, clientMsgID, text, images, after, nil, nil, send)
}

func (n *Node) sendWithEcho(id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *transcriptindex.EchoRecord, send func() error) error {
	return n.sendWithEchoKey(id, id, clientMsgID, text, images, after, source, retry, send)
}

func (n *Node) sendWithEchoKey(storeKey, id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *transcriptindex.EchoRecord, send func() error) error {
	return n.sendWithEchoKeyOwned(storeKey, 0, 0, id, clientMsgID, text, images, after, source, retry, send)
}

func (n *Node) sendWithEchoKeyOwned(storeKey string, OwnerSerial int, OwnerGen uint64, id, clientMsgID, text string, images int, after echoAfter, source *proto.MessageSource, retry *transcriptindex.EchoRecord, send func() error) error {
	if clientMsgID == "" {
		return send()
	}
	if strings.HasPrefix(clientMsgID, "model-retry:") {
		if r, known := n.echoes.RecordOwned(storeKey, OwnerSerial, OwnerGen, clientMsgID); known && r.Line != "" {
			return nil // a restored transcript receipt proves this continuation arrived
		}
	}
	if retry != nil && source == nil {
		source = retry.Source
	}
	r := transcriptindex.EchoRecord{SessionID: id, ClientMsgID: clientMsgID, Text: text, Source: source, Images: images, SentAt: time.Now(), AfterSeq: after.seq, In: after.in, History: after.history, OwnerSerial: OwnerSerial, OwnerGen: OwnerGen}
	fresh := true
	if retry == nil {
		fresh = n.echoes.ExpectKey(storeKey, r)
	} else {
		switch n.echoes.RetryKey(storeKey, *retry, r) {
		case proto.EchoSeen:
			return nil
		case proto.EchoKnownUnseen:
		default:
			return echoUnconfirmed()
		}
	}
	err := send()
	if err == nil {
		n.echoes.AcceptOwned(storeKey, OwnerSerial, OwnerGen, clientMsgID)
	}
	if err == nil || fresh && maybeDelivered(err) {
		if cur, ok := n.echoes.RecordOwned(storeKey, OwnerSerial, OwnerGen, clientMsgID); ok {
			n.notifyEcho(cur) // found already (a push ran meanwhile): the hub hears the line too
		}
	} else if fresh {
		n.echoes.ForgetOwned(storeKey, OwnerSerial, OwnerGen, clientMsgID)
	}
	return err
}

func (n *Node) expectFirstLine(id, clientMsgID, text string, images int, at time.Time) {
	r := transcriptindex.EchoRecord{SessionID: id, ClientMsgID: clientMsgID, Text: text, Images: images, SentAt: at}
	key, serial, gen, ok := n.runtimeEchoOrigin(id)
	if ok {
		r.In, r.AfterSeq, r.OwnerSerial, r.OwnerGen = transcriptindex.EchoInRuntime, 0, serial, gen
	}
	if !n.echoes.ExpectKey(key, r) {
		return
	}
	if cur, ok := n.echoes.RecordOwned(key, r.OwnerSerial, r.OwnerGen, clientMsgID); ok {
		n.notifyEcho(cur)
	}
}

func (n *Node) notifyEcho(r transcriptindex.EchoRecord) {
	if n.peer == nil {
		return
	}
	r.Clip()
	_ = n.peer.Notify("session.echo", r)
}

type echoCheck struct {
	state    proto.SessionEchoState
	record   transcriptindex.EchoRecord
	previous *sessionexec.Receipt
	after    echoAfter
}

// checkEcho reads the evidence for a send and checks that its RPC attempt is no longer in flight.
func (n *Node) checkEcho(ctx context.Context, id, clientMsgID string) echoCheck {
	k, s, g, _ := n.runtimeEchoOrigin(id)
	return n.checkEchoOwned(ctx, id, clientMsgID, k, s, g)
}
func (n *Node) checkEchoOwned(ctx context.Context, id, clientMsgID, lookupKey string, serial int, gen uint64) echoCheck {
	check := n.readEchoOwned(ctx, id, clientMsgID, lookupKey, serial, gen)
	if check.state == proto.EchoKnownUnseen {
		previous, canRetry := n.execution().Deliveries().Completed(clientMsgID)
		if !canRetry {
			return echoCheck{state: proto.EchoUnknown}
		}
		check.previous = previous
	}
	return check
}

// readEcho requires a live, idle agent and a complete transcript through a turn that ended after the send before
// reporting absence. A queued prompt can be written only when the turn ends.
func (n *Node) readEcho(ctx context.Context, id, clientMsgID string) echoCheck {
	k, s, g, _ := n.runtimeEchoOrigin(id)
	return n.readEchoOwned(ctx, id, clientMsgID, k, s, g)
}
func (n *Node) readEchoOwned(ctx context.Context, id, clientMsgID, lookupKey string, serial int, gen uint64) echoCheck {
	unknown := echoCheck{state: proto.EchoUnknown}
	r, ok := n.echoes.RecordOwned(lookupKey, serial, gen, clientMsgID)
	if !ok || time.Since(r.SentAt) > transcriptindex.EchoKeep {
		return unknown
	}
	if r.Line != "" {
		return echoCheck{state: proto.EchoSeen}
	}
	if r.In != transcriptindex.EchoInTranscript || time.Since(r.SentAt) > transcriptindex.EchoWithin {
		return unknown
	}
	f, err := n.file(id)
	if err != nil || n.refresh(id, f) != nil {
		return unknown
	}
	end := f.End()
	n.echoed(id, f, nil)
	current, ok := n.echoes.RecordOwned(lookupKey, serial, gen, clientMsgID)
	if !ok || !current.SentAt.Equal(r.SentAt) {
		return unknown
	}
	if current.Line != "" {
		return echoCheck{state: proto.EchoSeen}
	}
	if current.StartInput || !current.Withdrawn.IsZero() {
		return unknown
	}
	// Runtime and terminal-only sends can take paths that do not write to this transcript. Commands can succeed
	// without a user line, and an unmatchable input cannot prove its own absence.
	if _, _, runtime := n.runtimes.belongs(id); runtime || isCodexWaitID(id) || n.isAssistantSession(id) ||
		strings.HasPrefix(strings.TrimSpace(r.Text), "/") || len(echomatch.Words(r.Text)) == 0 && r.Images == 0 && r.Literal == "" {
		return unknown
	}
	if _, terminalOnly := n.terminalOnly(id); terminalOnly {
		return unknown
	}
	a, live := n.agent(id)
	if !live || a.AgentStatus != proto.StatusIdle || a.Agent == cursorAgent || a.Agent == agyAgent {
		return unknown
	}
	if current.Accepted || ctx.Err() != nil || !f.CoversClosedTurnAfter(end, r.History, r.AfterSeq, r.SentAt) {
		return unknown
	}
	return echoCheck{
		state: proto.EchoKnownUnseen, record: current,
		after: echoAfter{seq: end.To, in: transcriptindex.EchoInTranscript, history: end.History},
	}
}

// sendUnseen checks the original attempt again after acquiring the input lock. Another send can start a turn while
// this one waits for that lock.
func (n *Node) sendUnseen(ctx context.Context, id, text string, images []proto.Image, opts sendOpts, previous transcriptindex.EchoRecord) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return echoUnconfirmed()
	}
	defer unlock()
	check := n.readEcho(ctx, id, opts.ClientMsgID)
	if check.state == proto.EchoSeen {
		return nil
	}
	if check.state != proto.EchoKnownUnseen || !check.record.SentAt.Equal(previous.SentAt) {
		return echoUnconfirmed()
	}
	return n.sendWithEcho(id, opts.ClientMsgID, text, len(images), check.after, nil, &check.record, func() error {
		return n.sendLocked(ctx, id, text, images, opts)
	})
}

func echoUnconfirmed() error {
	return &rpc.Error{Code: proto.CodeEchoUnconfirmed, Message: "the node could not confirm that the held message was unseen"}
}

// echoed ties the session's expected sends to its transcript (f; nil when it is not open) and returns items with the
// client_msg_ids of the lines found. A record looked for from the start (movesTo) may have its line past the first
// page of a long transcript: the pages go on to its end, each line looked at once (Scanned).
func (n *Node) echoed(id string, f *transcript.File, items []proto.Item) []proto.Item {
	for f != nil {
		from, ok := n.echoes.WaitingFrom(id, transcriptindex.EchoInTranscript)
		if !ok {
			break
		}
		page, more, _ := f.After(from, 2000)
		for _, r := range n.echoes.Match(id, transcriptindex.EchoInTranscript, page) {
			n.notifyEcho(r)
			if n.codexWithdrawals.ClearWithdrawn(id, r.ClientMsgID) {
				n.notifySessionsSoon()
			}
		}
		if !more || len(page) == 0 {
			break
		}
	}
	items = n.echoes.Tag(id, transcriptindex.EchoInTranscript, items)
	items = n.automaticCompactItems(id, f, items)
	if f != nil && n.isAssistantSession(id) {
		items = f.FoldBackgroundPlaceholdersWith(items, func(b []proto.Item) []proto.Item { return n.echoes.Tag(id, transcriptindex.EchoInTranscript, b) })
	}
	markTextLang(items) // the reply's language, for the apps (text_lang.go)
	return items
}

// restoreEchoes takes back the records the hub kept (session.echoes, after the node started).
func (n *Node) restoreEchoes(list []transcriptindex.EchoRecord) {
	for _, r := range list {
		n.echoes.Expect(r)
	}
}

func (n *Node) echoedRuntimeItems(id string, items []proto.Item) ([]proto.Item, bool) {
	return n.echoedRuntimeItemsOwned(id, 0, 0, items, nil)
}
func (n *Node) echoedRuntimeItemsOwned(id string, serial int, gen uint64, items []proto.Item, allow func() bool) ([]proto.Item, bool) {
	if !n.echoes.KnownOwned(id, serial, gen) || len(items) == 0 {
		return items, false
	}
	allowed := allow == nil || allow()
	if !allowed {
		return items, false
	}
	matched := n.echoes.MatchIfOwned(id, serial, gen, transcriptindex.EchoInRuntime, items, allowed)
	if allow != nil && !allow() {
		return items, false
	}
	allowed = allow == nil || allow()
	tagged := n.echoes.TagIfOwned(id, serial, gen, transcriptindex.EchoInRuntime, items, allowed)
	if allow != nil && !allow() {
		return items, false
	}
	for _, r := range matched {
		n.notifyEcho(r)
	}
	if &tagged[0] == &items[0] {
		return items, false
	}
	return tagged, true
}
func (n *Node) echoedRaw(id string, raw json.RawMessage, field string) json.RawMessage {
	return n.echoedRawOwned(id, 0, 0, raw, field, nil)
}
func (n *Node) echoedRawOwned(id string, serial int, gen uint64, raw json.RawMessage, field string, allow func() bool) json.RawMessage {
	if !n.echoes.KnownOwned(id, serial, gen) {
		return raw
	}
	return runtimeextras.TransformRawItemsBatch(raw, field, func(items []proto.Item) ([]proto.Item, bool) {
		return n.echoedRuntimeItemsOwned(id, serial, gen, items, allow)
	})
}

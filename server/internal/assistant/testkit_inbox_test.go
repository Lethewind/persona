package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The inbox's tests (the manager's inbox*.go) run on fakeInbox: the hub's side of the inbox, its sources. Its
// connectors are real connector.Connector test types, read the way the hub reads them (hub/inbox.go readConnectors)
// and asked what the inbox asks of them (replies, settle, the group tools); mail, the hub's settings, the inbox's
// models and what the inbox told the hub are kept here. inboxHub is a Service on it, with the names the hub's inbox
// tests used.

// fakeInbox is the hub's side of the inbox.
type fakeInbox struct {
	mu        sync.Mutex
	svc       *Service
	conns     []connector.Connector
	extension map[string]bool   // the plugins' connectors
	kinds     map[string]string // "<connector>/<kind>" → how a plugin describes it
	off       map[string]bool   // read with nothing: "Send to inbox" off, not signed in, waiting for the triage model
	failing   map[string]error  // Collect fails
	cfg       assistantwire.InboxConfig
	configErr error
	configRaw json.RawMessage
	// configQueue, when nonempty, supplies successive fresh reads instead of cfg. configHook runs after each config response
	// is selected and before it is returned, allowing a test to change state during that RPC.
	configQueue    []assistantwire.InboxConfig
	configHook     func()
	translateReads int // the translation pass's own reads
	// model is every inbox purpose's model (nil: none set up), models by purpose over it: manager.json's "ai" and its
	// triage / judge / kb connections in the hello (models_resolve.go's baselines; translation and drafts are kb's).
	model   *ai.Client
	models  map[string]*ai.Client
	mail    *fakeMail
	changed []assistantwire.InboxChanged
	kicks   int
	asked   []AppCall                       // the inbox methods asked, in order
	drafts  []*assistantwire.InboxDraftSent // the model's drafts the replies (inbox.reply) carried, nil for none (#28305)
	// sent are the send ids of the replies that went out (inbox.reply, inbox.reply_mail): the same one again is
	// answered already, as the hub does; inDoubt makes the next reply's answer cut off after it went out.
	sent    map[string]bool
	inDoubt bool
}

// fakeMail is the hub's mail: accounts with their latest messages, the full texts, the replies sent. fetched runs
// when a text was read, before it is answered (a round's mail step has let the inbox go meanwhile).
type fakeMail struct {
	accounts []assistantwire.InboxMailAccount
	bodies   map[uint32]assistantwire.InboxMailMessage
	bodyAsks []assistantwire.InboxMailRef
	reads    int
	sent     []map[string]any
	fetched  func(uid uint32)
	// box is the mailbox the hub looks mail up in (inbox.mail_flags) by UID: seen or not; a UID not in it is gone.
	// nil: the hub can't say (a hub from before #5993 answers an unknown method). flagAsks are the lookups asked.
	box      map[uint32]bool
	flagAsks []assistantwire.InboxMailFlagsAsk
}

func newFakeInbox() *fakeInbox {
	return &fakeInbox{extension: map[string]bool{}, kinds: map[string]string{}, off: map[string]bool{}, failing: map[string]error{},
		models: map[string]*ai.Client{}, sent: map[string]bool{}}
}

// sendOnce is the hub's send-once guard (hub/inbox.go sendInboxOnce): a send id that went out is already sent.
func (in *fakeInbox) sendOnce(sendID string, send func() error) (assistantwire.InboxSent, error) {
	in.mu.Lock()
	already, cut := sendID != "" && in.sent[sendID], in.inDoubt
	in.inDoubt = false
	in.mu.Unlock()
	if already {
		return assistantwire.InboxSent{Already: true}, nil
	}
	if err := send(); err != nil {
		return assistantwire.InboxSent{}, err
	}
	in.mu.Lock()
	in.sent[sendID] = sendID != ""
	in.mu.Unlock()
	if cut {
		return assistantwire.InboxSent{}, rpc.ErrDropped
	}
	return assistantwire.InboxSent{}, nil
}

// read is one round of the sources as the hub reads them.
func (in *fakeInbox) read(ctx context.Context, round string) assistantwire.InboxRound {
	in.mu.Lock()
	conns := slices.Clone(in.conns)
	in.mu.Unlock()
	r := assistantwire.InboxRound{Round: round, Sources: []assistantwire.InboxSource{}, Names: map[string]string{}}
	for _, c := range conns {
		r.Names[c.ID()] = c.Name()
	}
	if round == assistantwire.RoundFull && in.mail != nil {
		r.Mail = &assistantwire.InboxMailRead{Accounts: slices.Clone(in.mail.accounts)}
	}
	if round == assistantwire.RoundChats {
		return r
	}
	for _, c := range conns {
		inb, ok := connector.As[connector.Inbox](c)
		if !ok {
			continue
		}
		in.mu.Lock()
		src := assistantwire.InboxSource{ID: c.ID(), Name: c.Name(), Extension: in.extension[c.ID()],
			Migrated: slices.Contains(connector.MigratableConnectors, c.ID()), Things: []connector.InboxThing{}}
		off, failing := in.off[c.ID()], in.failing[c.ID()]
		in.mu.Unlock()
		if off {
			src.Off = true
			r.Sources = append(r.Sources, src)
			continue
		}
		if failing != nil {
			continue
		}
		things, err := inb.Collect(ctx)
		if err != nil {
			continue
		}
		things = slices.Clone(things)
		for i := range things { // the hub's vetThings
			things[i].Rules = clip(strings.TrimSpace(things[i].Rules), 4000)
			if things[i].Tier != "" && !things[i].Tier.Known() {
				things[i].Tier = ""
			}
		}
		src.Things = things
		_, src.Group = connector.As[connector.Grouper](c)
		_, src.Meta = connector.As[connector.EventWriter](c)
		src.MetaDescription = strings.TrimSpace(c.Manifest().MetaDescription)
		_, src.Settles = connector.As[connector.InboxSettler](c)
		in.mu.Lock()
		for _, kind := range c.Manifest().Kinds {
			if d := in.kinds[c.ID()+"/"+kind]; d != "" {
				if src.Kinds == nil {
					src.Kinds = map[string]string{}
				}
				src.Kinds[kind] = d
			}
		}
		in.mu.Unlock()
		r.Sources = append(r.Sources, src)
	}
	return r
}

// collect is one round handed to the inbox.
func (in *fakeInbox) collect(ctx context.Context, round string) error {
	return in.svc.InboxCollected(ctx, in.read(ctx, round))
}

func (in *fakeInbox) conn(id string) connector.Connector {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, c := range in.conns {
		if c.ID() == id {
			return c
		}
	}
	return nil
}

// setModel sets every inbox purpose's model; the hello reads it meanwhile (a started task's snapshot).
func (in *fakeInbox) setModel(m *ai.Client) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.model = m
}

func (in *fakeInbox) setPurposeModel(purpose string, m *ai.Client) {
	in.mu.Lock()
	in.models[purpose] = m
	in.mu.Unlock()
}

// hubModels are the hello's models: model as manager.json's "ai", models' as the connections the purposes' categories
// fall back to (models.go legacyModelConfig).
func (in *fakeInbox) hubModels() HubModels {
	in.mu.Lock()
	defer in.mu.Unlock()
	var out HubModels
	if in.model != nil {
		out.AI = in.model.Config()
	}
	over := func(purposes ...string) *ai.Config {
		for _, p := range purposes {
			if m := in.models[p]; m != nil {
				c := m.Config()
				return &c
			}
		}
		return nil
	}
	out.TriageAI, out.JudgeAI = over(purposeTriage), over(purposeJudge)
	out.KBAI = over(purposeDraft, models.PurposeTranslate)
	return out
}

func (in *fakeInbox) prepareOutbound(ctx context.Context, a assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	replyTo := strings.TrimSpace(a.ReplyTo)
	if a.ReplyInThread && replyTo == "" {
		return assistantwire.InboxOutboundPrepareResult{}, errors.New("reply_in_thread requires reply_to")
	}
	var res assistantwire.InboxOutboundPrepareResult
	channel := outboundvoice.ChannelFamily(a.Channel)
	prepCtx := ctx
	if a.DefaultIdentity.Valid() {
		prepCtx = connectorwire.WithPreferredOutboundIdentity(prepCtx, a.DefaultIdentity)
	}
	connectorFilter := strings.TrimSpace(a.Connector)
	type phase1Entry struct {
		conn         connector.Connector
		sender       connector.OutboundSender
		canonical    string
		replyPreview string
		options      []assistantwire.InboxOutboundOption
	}
	var entries []phase1Entry
	for _, c := range in.conns {
		if connectorFilter != "" && c.ID() != connectorFilter {
			continue
		}
		s, ok := connector.OutboundSenderOf(c)
		if !ok {
			continue
		}
		res.HasCapOutboundSend = true
		pr, perr := s.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
			Channel: channel, Target: a.Target, Text: a.Text, Mentions: a.Mentions,
			ReplyTo: replyTo, ReplyInThread: a.ReplyInThread, SourceAccount: a.SourceAccount,
		})
		if perr != nil || !pr.Supported {
			continue
		}
		var opts []assistantwire.InboxOutboundOption
		for _, opt := range pr.Options {
			opts = append(opts, assistantwire.InboxOutboundOption{
				Key:               proto.SenderKey(c.ID() + ":" + opt.OptionKey),
				Connector:         c.ID(),
				OptionKey:         opt.OptionKey,
				Label:             opt.Label,
				Detail:            opt.Detail,
				Identity:          opt.Identity,
				ChatScope:         opt.ChatScope,
				DispatchTarget:    a.Target,
				ResolvedTarget:    opt.ResolvedTarget,
				ResolvedName:      opt.ResolvedName,
				Disabled:          opt.Disabled,
				UnavailableReason: opt.UnavailableReason,
				Hint:              outboundtext.SanitizeDisplay(opt.Hint, 200),
				InlineTags:        pr.InlineTags, PlainMentions: pr.PlainMentions[opt.OptionKey],
			})
		}
		entries = append(entries, phase1Entry{
			conn: c, sender: s, canonical: strings.TrimSpace(pr.CanonicalTarget),
			replyPreview: outboundtext.SanitizeDisplay(pr.ReplyPreview, outboundtext.MaxReplyPreviewRunes),
			options:      opts,
		})
	}
	seenCanon := map[string]bool{}
	for _, e := range entries {
		if e.canonical != "" && !seenCanon[e.canonical] {
			seenCanon[e.canonical] = true
			res.CanonicalTargets = append(res.CanonicalTargets, e.canonical)
		}
	}
	slices.Sort(res.CanonicalTargets)
	if connectorFilter == "" && len(res.CanonicalTargets) == 1 && res.CanonicalTargets[0] != a.Target {
		canonical := res.CanonicalTargets[0]
		for i := range entries {
			hasResolved := false
			for _, opt := range entries[i].options {
				if !opt.Disabled || opt.ResolvedTarget != "" {
					hasResolved = true
					break
				}
			}
			if entries[i].canonical != "" || hasResolved {
				continue
			}
			phase2ReplyTo := replyTo
			if phase2ReplyTo != "" {
				phase2ReplyTo = "cross-channel-reply"
			}
			pr2, perr2 := entries[i].sender.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
				Channel: channel, Target: canonical, Text: a.Text, Mentions: a.Mentions,
				ReplyTo: phase2ReplyTo, ReplyInThread: a.ReplyInThread, SourceAccount: a.SourceAccount,
			})
			if perr2 != nil || !pr2.Supported {
				continue
			}
			var opts2 []assistantwire.InboxOutboundOption
			for _, opt := range pr2.Options {
				disabled := opt.Disabled
				unavail := opt.UnavailableReason
				hint := opt.Hint
				if a.ReplyInThread && !disabled {
					disabled = true
					unavail = "cannot reply inside the original thread across channels"
					hint = ""
				}
				opts2 = append(opts2, assistantwire.InboxOutboundOption{
					Key:               proto.SenderKey(entries[i].conn.ID() + ":" + opt.OptionKey),
					Connector:         entries[i].conn.ID(),
					OptionKey:         opt.OptionKey,
					Label:             opt.Label,
					Detail:            opt.Detail,
					Identity:          opt.Identity,
					ChatScope:         opt.ChatScope,
					DispatchTarget:    canonical,
					ResolvedTarget:    opt.ResolvedTarget,
					ResolvedName:      opt.ResolvedName,
					Disabled:          disabled,
					UnavailableReason: unavail,
					Hint:              hint,
					InlineTags:        pr2.InlineTags, PlainMentions: pr2.PlainMentions[opt.OptionKey],
				})
			}
			entries[i].options = opts2
			entries[i].replyPreview = ""
		}
	}
	for _, e := range entries {
		res.Options = append(res.Options, e.options...)
		if replyTo != "" && res.ReplyPreview == "" && outboundvoice.HasEnabledOption(e.options) {
			res.ReplyPreview = e.replyPreview
		}
	}
	return res, nil
}

// answer answers the inbox's app calls; ok false for any other.
func (in *fakeInbox) answer(ctx context.Context, p AppCall) (json.RawMessage, bool, error) {
	if p.AppID != AppInbox {
		return nil, false, nil
	}
	in.mu.Lock()
	in.asked = append(in.asked, p)
	in.mu.Unlock()
	var out any
	var err error
	switch p.Method {
	case assistantwire.InboxCollect:
		var a struct {
			Round string `json:"round"`
		}
		_ = json.Unmarshal(p.Params, &a)
		err = in.collect(ctx, a.Round)
		out = map[string]any{}
	case assistantwire.InboxKick:
		in.mu.Lock()
		in.kicks++
		in.mu.Unlock()
		out = map[string]any{}
	case assistantwire.InboxConfigMethod:
		in.mu.Lock()
		configHook := in.configHook
		out, err = in.cfg, in.configErr
		switch {
		case strings.Contains(string(p.Params), `"translate":true`): // no hook and no queued answer: it runs beside the test's reads
			configHook, in.translateReads = nil, in.translateReads+1
		case in.configRaw != nil:
			out = append(json.RawMessage(nil), in.configRaw...)
		case len(in.configQueue) > 0:
			out, in.configQueue = in.configQueue[0], in.configQueue[1:]
		}
		in.mu.Unlock()
		if configHook != nil {
			configHook()
		}
		if raw, ok := out.(json.RawMessage); ok {
			return raw, true, nil
		}
	case assistantwire.InboxMailBody:
		var ref assistantwire.InboxMailRef
		_ = json.Unmarshal(p.Params, &ref)
		in.mu.Lock()
		var fetched func(uint32)
		if in.mail == nil {
			err = errors.New("mail is not set up")
		} else if m, ok := in.mail.bodies[ref.UID]; ok {
			in.mail.bodyAsks = append(in.mail.bodyAsks, ref)
			in.mail.reads++
			out, fetched = m, in.mail.fetched
		} else {
			err = fmt.Errorf("no mail %d", ref.UID)
		}
		in.mu.Unlock()
		if fetched != nil {
			fetched(ref.UID)
		}
	case assistantwire.InboxMailFlagsMethod:
		var ask assistantwire.InboxMailFlagsAsk
		_ = json.Unmarshal(p.Params, &ask)
		in.mu.Lock()
		if in.mail == nil || in.mail.box == nil {
			err = errors.New("unknown method inbox.mail_flags")
		} else {
			in.mail.flagAsks = append(in.mail.flagAsks, ask)
			flags := assistantwire.InboxMailFlags{Seen: []uint32{}, Unseen: []uint32{}}
			for _, uid := range ask.UIDs {
				seen, there := in.mail.box[uid]
				switch {
				case !there:
				case seen:
					flags.Seen = append(flags.Seen, uid)
				default:
					flags.Unseen = append(flags.Unseen, uid)
				}
			}
			out = flags
		}
		in.mu.Unlock()
	case assistantwire.InboxReplyMail:
		var a map[string]any
		_ = json.Unmarshal(p.Params, &a)
		sendID, _ := a["send_id"].(string)
		out, err = in.sendOnce(sendID, func() error {
			in.mu.Lock()
			defer in.mu.Unlock()
			if in.mail == nil {
				return errors.New("this item cannot be replied to")
			}
			in.mail.sent = append(in.mail.sent, a)
			return nil
		})
	case assistantwire.InboxReply:
		var a struct {
			Source         string                        `json:"source"`
			Reply          connector.InboxReply          `json:"reply"`
			SendID         string                        `json:"send_id"`
			SenderIdentity string                        `json:"sender_identity"`
			Draft          *assistantwire.InboxDraftSent `json:"draft"`
		}
		_ = json.Unmarshal(p.Params, &a)
		in.mu.Lock()
		in.drafts = append(in.drafts, a.Draft)
		in.mu.Unlock()
		inb, ok := connector.As[connector.Inbox](in.conn(a.Source))
		if !ok {
			return nil, true, errors.New("this item cannot be replied to")
		}
		var messageRef string
		var sent assistantwire.InboxSent
		sent, err = in.sendOnce(a.SendID, func() error {
			rctx := connectorwire.WithSendIdentity(ctx, a.SenderIdentity)
			if ri, ok := inb.(connector.RefInbox); ok {
				var refErr error
				messageRef, refErr = ri.ReplyRef(rctx, a.Reply)
				return refErr
			}
			return inb.Reply(rctx, a.Reply)
		})
		if err == nil && !sent.Already {
			sent.MessageRef = proto.CleanMessageRef(messageRef)
		}
		out = sent
	case assistantwire.InboxMessagePolicy:
		out = map[string]bool{"sender_identity": true}
	case assistantwire.InboxChatTitle:
		var a assistantwire.InboxChatTitleParams
		_ = json.Unmarshal(p.Params, &a)
		var res assistantwire.InboxChatTitleResult
		if reader, ok := connector.ChatTitleReaderOf(in.conn(a.Source)); ok {
			if title, lookupErr := reader.ChatTitle(ctx, a.Target); lookupErr == nil {
				res.Title = strings.TrimSpace(title)
			}
		}
		out = res
	case assistantwire.InboxMessageChat:
		var a assistantwire.InboxMessageChatParams
		_ = json.Unmarshal(p.Params, &a)
		var res assistantwire.InboxMessageChatResult
		if reader, ok := connector.MessageChatReaderOf(in.conn(a.Source)); ok {
			chatTarget, found, lookupErr := reader.MessageChat(ctx, string(a.Identity), a.ReplyTo)
			if lookupErr != nil {
				return nil, true, lookupErr
			}
			chatTarget = strings.TrimSpace(chatTarget)
			if found && chatTarget != "" {
				res = assistantwire.InboxMessageChatResult{Target: chatTarget, Found: true}
			}
		}
		out = res
	case assistantwire.InboxOutboundSend:
		var a assistantwire.InboxOutboundSendParams
		_ = json.Unmarshal(p.Params, &a)
		c := in.conn(a.Connector)
		s, ok := connector.OutboundSenderOf(c)
		if !ok {
			out = assistantwire.InboxOutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeUnavailable,
				Reason:  "sender connector unavailable",
			}
			break
		}
		channel := outboundvoice.ChannelFamily(a.Channel)
		sr, serr := s.SendOutbound(ctx, connectorwire.OutboundSend{
			RequestKey:     a.RequestKey,
			OptionKey:      a.OptionKey,
			Channel:        channel,
			Target:         a.Target,
			ResolvedTarget: a.ResolvedTarget,
			Text:           a.Text,
			Mentions:       a.Mentions,
			ReplyTo:        a.ReplyTo,
			ReplyInThread:  a.ReplyInThread,
		})
		if serr != nil {
			out = assistantwire.InboxOutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeUnknown,
				Reason:  serr.Error(),
			}
			break
		}
		out = assistantwire.InboxOutboundSendResult{
			Outcome:      sr.Outcome,
			MessageRef:   sr.MessageRef,
			RecallAction: sr.RecallAction,
			Target:       sr.Target,
			Reason:       sr.Reason,
		}
	case assistantwire.InboxSettle:
		var a struct {
			Source  string   `json:"source"`
			Threads []string `json:"threads"`
		}
		_ = json.Unmarshal(p.Params, &a)
		over := map[string]string{}
		if st, ok := connector.As[connector.InboxSettler](in.conn(a.Source)); ok {
			over = st.Settle(ctx, a.Threads)
		}
		out = map[string]any{"over": over}
	case assistantwire.InboxGroupTool:
		var a struct {
			Source string                  `json:"source"`
			Call   connector.GroupToolCall `json:"call"`
		}
		_ = json.Unmarshal(p.Params, &a)
		g, ok := connector.As[connector.Grouper](in.conn(a.Source))
		if !ok {
			return nil, true, errors.New("no group")
		}
		var raw json.RawMessage
		if raw, err = g.GroupTool(ctx, a.Call); err == nil {
			var v any
			_ = json.Unmarshal(raw, &v)
			b, _ := json.Marshal(pruneAvatars(v)) // as extmgr cuts it for the model (compactJSON)
			out = map[string]any{"result": string(b)}
		}
	case assistantwire.InboxGroupFallback:
		var a struct {
			Source   string                  `json:"source"`
			Fallback connector.GroupFallback `json:"fallback"`
		}
		_ = json.Unmarshal(p.Params, &a)
		g, ok := connector.As[connector.Grouper](in.conn(a.Source))
		if !ok {
			return nil, true, errors.New("no group")
		}
		out, err = g.GroupFallback(ctx, a.Fallback)
	case assistantwire.InboxGroupAppend:
		var a struct {
			Source string                `json:"source"`
			Append connector.GroupAppend `json:"append"`
		}
		_ = json.Unmarshal(p.Params, &a)
		w, ok := connector.As[connector.EventWriter](in.conn(a.Source))
		if !ok {
			return nil, true, errors.New("no meta")
		}
		if string(a.Append.Meta) == "null" { // a new event's: none
			a.Append.Meta = nil
		}
		var thing connector.InboxThing
		if thing, err = w.GroupAppend(ctx, a.Append); err == nil {
			out = map[string]any{"thing": thing}
		}
	default:
		return nil, true, fmt.Errorf("unexpected inbox method %s", p.Method)
	}
	if err != nil {
		return nil, true, err
	}
	raw, _ := json.Marshal(out)
	return raw, true, nil
}

// changes are the inbox.changed the inbox told the hub, in order.
func (in *fakeInbox) changes() []assistantwire.InboxChanged {
	in.mu.Lock()
	defer in.mu.Unlock()
	return slices.Clone(in.changed)
}

// inboxPushes is how many {"type":"inbox"} the apps would have got (one per inbox.changed).
func (in *fakeInbox) pushes() int { return len(in.changes()) }

// inboxMemStore keeps the inbox's items besides the settings, and which items were written.
type inboxMemStore struct {
	memStore
	imu  sync.Mutex
	rows map[string][]byte
	done map[string]*time.Time
	ids  map[string]int
	fail error // InboxItems fails
	down error // PutInboxItem fails (inboxWriteFails)
	feed []db.FeedRow
}

// The inbox's store keeps the assistant feed too (a hand-off's write-back card, inbox_handoff_card.go).
func (s *inboxMemStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	s.imu.Lock()
	defer s.imu.Unlock()
	s.feed = append(s.feed, r)
	return nil
}

func (s *inboxMemStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	var out []db.FeedRow
	for _, r := range s.feed {
		if r.Conversation == conversation && r.At.After(since) && (limit <= 0 || len(out) < limit) {
			out = append(out, r)
		}
	}
	return out, nil
}

func newInboxMemStore() *inboxMemStore {
	return &inboxMemStore{rows: map[string][]byte{}, done: map[string]*time.Time{}, ids: map[string]int{}}
}

func (s *inboxMemStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.down != nil {
		return s.down
	}
	s.rows[id], s.done[id] = data, doneAt
	s.ids[id]++
	return nil
}

func (s *inboxMemStore) InboxItems(_ context.Context, doneSince time.Time, each func(raw []byte) error) error {
	s.imu.Lock()
	if s.fail != nil {
		s.imu.Unlock()
		return s.fail
	}
	var out [][]byte
	for id, raw := range s.rows {
		if d := s.done[id]; d == nil || d.After(doneSince) {
			out = append(out, raw)
		}
	}
	s.imu.Unlock()
	for _, raw := range out {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *inboxMemStore) StoredInboxSources(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	err := s.InboxItems(ctx, time.Time{}, func(raw []byte) error {
		var it struct {
			Source string `json:"source"`
		}
		if json.Unmarshal(raw, &it) == nil && it.Source != "" {
			seen[it.Source] = true
		}
		return nil
	})
	out := make([]string, 0, len(seen))
	for source := range seen {
		out = append(out, source)
	}
	slices.Sort(out)
	return out, err
}

func (s *inboxMemStore) StoredInboxSourceLabels(ctx context.Context) ([]db.InboxSourceLabel, error) {
	var labels []db.InboxSourceLabel
	err := s.InboxItems(ctx, time.Time{}, func(raw []byte) error {
		var it record.InboxItem
		if json.Unmarshal(raw, &it) == nil && it.SourceLabel != "" {
			labels = append(labels, db.InboxSourceLabel{Source: it.Source, Label: it.SourceLabel})
		}
		return nil
	})
	return labels, err
}

func (s *inboxMemStore) DeleteInboxSource(_ context.Context, source string, ids []string) ([]string, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	var gone []string
	for id, raw := range s.rows {
		var it struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(raw, &it)
		if slices.Contains(ids, id) || it.Source == source {
			delete(s.rows, id)
			delete(s.done, id)
			gone = append(gone, id)
		}
	}
	return gone, nil
}

func (s *inboxMemStore) PurgeInboxItems(_ context.Context, doneBefore time.Time) (int64, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	var n int64
	for id, d := range s.done {
		if d != nil && d.Before(doneBefore) {
			delete(s.rows, id)
			delete(s.done, id)
			n++
		}
	}
	return n, nil
}

func (s *inboxMemStore) DoneInboxItemsByID(_ context.Context, ids []string) ([][]byte, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	var out [][]byte
	for _, id := range ids {
		if raw, ok := s.rows[id]; ok && s.done[id] != nil {
			out = append(out, raw)
		}
	}
	return out, nil
}

// DoneInboxItems pages the done rows as the database does (newest done first by done_at and id), through the order
// memory pages its own in (inboxBook.doneItems).
func (s *inboxMemStore) DoneInboxItems(_ context.Context, q db.InboxDoneQuery) ([]db.InboxRow, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	b := newInbox()
	for id, raw := range s.rows {
		var it record.InboxItem
		if json.Unmarshal(raw, &it) == nil && s.done[id] != nil {
			it.ID, it.DoneAt = id, s.done[id]
			b.look().Items()[id] = &it
		}
	}
	var out []db.InboxRow
	for _, it := range b.DoneItems(q, false, nil, nil) {
		out = append(out, db.InboxRow{ID: it.ID, Data: s.rows[it.ID], UpdatedAt: it.UpdatedAt, DoneAt: it.DoneAt})
	}
	return out, nil
}

// DoneInboxDays counts the done rows per day in zone as the database does, through the count memory makes of its own
// (inboxBook.doneDays).
func (s *inboxMemStore) DoneInboxDays(_ context.Context, zone string, connectors bool) ([]db.InboxDay, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	b := newInbox()
	for id, raw := range s.rows {
		var it record.InboxItem
		if json.Unmarshal(raw, &it) == nil && s.done[id] != nil {
			it.ID, it.DoneAt = id, s.done[id]
			b.look().Items()[id] = &it
		}
	}
	return b.DoneDays(loc, connectors, false, nil, nil), nil
}

// inboxWriteFails makes every row write fail (on) or succeed again.
func inboxWriteFails(s *inboxMemStore, on bool) {
	s.imu.Lock()
	defer s.imu.Unlock()
	s.down = nil
	if on {
		s.down = errMuteStoreDown
	}
}

func (s *inboxMemStore) saved(id string) bool {
	s.imu.Lock()
	defer s.imu.Unlock()
	return s.ids[id] > 0
}

// inboxOver is inboxMemStore with some methods replaced, as fleetOver is fleetMem: a func field set runs instead of
// the method of its name, a nil one runs inboxMemStore's own.
type inboxOver struct {
	*inboxMemStore
	putInboxItem      func(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error
	inboxItems        func(ctx context.Context, doneSince time.Time, each func(raw []byte) error) error
	deleteInboxSource func(ctx context.Context, source string, ids []string) ([]string, error)
	putSetting        func(ctx context.Context, key string, v any) error
}

func (o *inboxOver) PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	if o.putInboxItem != nil {
		return o.putInboxItem(ctx, id, data, updatedAt, doneAt)
	}
	return o.inboxMemStore.PutInboxItem(ctx, id, data, updatedAt, doneAt)
}
func (o *inboxOver) InboxItems(ctx context.Context, doneSince time.Time, each func(raw []byte) error) error {
	if o.inboxItems != nil {
		return o.inboxItems(ctx, doneSince, each)
	}
	return o.inboxMemStore.InboxItems(ctx, doneSince, each)
}
func (o *inboxOver) DeleteInboxSource(ctx context.Context, source string, ids []string) ([]string, error) {
	if o.deleteInboxSource != nil {
		return o.deleteInboxSource(ctx, source, ids)
	}
	return o.inboxMemStore.DeleteInboxSource(ctx, source, ids)
}
func (o *inboxOver) PutSetting(ctx context.Context, key string, v any) error {
	if o.putSetting != nil {
		return o.putSetting(ctx, key, v)
	}
	return o.inboxMemStore.PutSetting(ctx, key, v)
}

// inboxHub is an assistant whose inbox runs on a fakeInbox, under the names the hub's inbox tests used: h.inbox is
// the inbox's state, h.collectInbox a round of the sources. Its knowledge base is its own (newInboxHubKB).
type inboxHub struct {
	Service *Service
	f       *fakeHub
	in      *fakeInbox
	st      *inboxMemStore
}

func (h *inboxHub) putItems(items ...*record.InboxItem) { putItems(h.Service, items...) }

func (h *inboxHub) cacheConfig(cfg assistantwire.InboxConfig) {
	b := &h.Service.inbox
	b.cfgMu.Lock()
	b.cfg, b.cfgAt = cfg, time.Now()
	b.cfgMu.Unlock()
}

// newInboxHub is an assistant with an inbox on a fake hub (the machine "server", no connectors yet), its state in a
// memory store.
func newInboxHub(t *testing.T) *inboxHub {
	t.Helper()
	return newInboxHubWith(t, nil)
}

// newInboxHubKB is newInboxHub with the assistant's knowledge base open in a temp directory.
func newInboxHubKB(t *testing.T) (*inboxHub, *kb.Engine) {
	t.Helper()
	h := newInboxHubWith(t, &knowledge.Options{Dir: t.TempDir()})
	return h, kbEng(t, h.Service)
}

func newInboxHubWith(t *testing.T, kbo *knowledge.Options) *inboxHub {
	t.Helper()
	f := newFakeHub().withMachine()
	if kbo != nil {
		f.hello.KB = &KBSettings{}
	}
	in := newFakeInbox()
	f.inbox = in
	st := newInboxMemStore()
	s := installTokenSyncWaiter(t, newRuled(Options{Hub: f, PrepareOutbound: f.prepareOutbound, Store: func() Store { return st }, Logf: testLogf(t), KB: kbo}))
	if kbo != nil {
		t.Cleanup(s.knowledge.End)
	}
	in.svc = s
	// Keep the synthetic screening connection separate so tests can script drafting and translation through legacy.kb.
	setModel(t, s, purposeTriage, ModelBinding{Provider: "legacy.triage"})
	setModel(t, s, models.PurposeTranslate, ModelBinding{Provider: "legacy.kb"})
	h := &inboxHub{Service: s, f: f, in: in, st: st}
	return h
}

// addConnector gives the hub a connector (a plugin's when extension).
func (h *inboxHub) addConnector(c connector.Connector, extension bool) {
	h.in.mu.Lock()
	defer h.in.mu.Unlock()
	h.in.conns = append(h.in.conns, c)
	h.in.extension[c.ID()] = extension
}

// asExtension makes a connector one a plugin provides (or not), as the next round says.
func (h *inboxHub) asExtension(id string, on bool) {
	h.in.mu.Lock()
	h.in.extension[id] = on
	h.in.mu.Unlock()
	if on {
		h.Service.inbox.sources.Extends([]string{id})
	} else {
		h.Service.inbox.forgetSources() // the next round says the others again
	}
}

// setConfig changes the hub's inbox settings; the inbox reads them again at once.
func (h *inboxHub) setConfig(fn func(*assistantwire.InboxConfig)) {
	h.in.mu.Lock()
	fn(&h.in.cfg)
	h.in.mu.Unlock()
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfgAt = time.Time{}
	h.Service.inbox.cfgMu.Unlock()
}

// enableTwin gives direct queue and start tests the live setting they would have in an enabled handling pass.
func (h *inboxHub) enableTwin() {
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
}

// The hub's rounds, by the names its tests used.
const (
	roundChats = assistantwire.RoundChats
	roundPoll  = assistantwire.RoundPoll
	roundFull  = assistantwire.RoundFull
)

// collectInbox is one round of the hub's sources, handed to the inbox.
func (h *inboxHub) collectInbox(ctx context.Context, round string) { _ = h.in.collect(ctx, round) }

// routes are the inbox's routes as the hub relays them.
func (h *inboxHub) routes() http.Handler { return h.Service }

// inboxCall is a request on the inbox's routes (as a full device; role: the device's role, "" full); the status and
// the JSON object answered.
func inboxCall(t *testing.T, h http.Handler, method, path, body string, role ...string) (int, map[string]any) {
	t.Helper()
	req := asApp(httptest.NewRequest(method, path, strings.NewReader(body)))
	if len(role) > 0 {
		req.Header.Set(RoleHeader, role[0])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	out := map[string]any{}
	raw, _ := io.ReadAll(w.Body)
	_ = json.Unmarshal(raw, &out)
	return w.Code, out
}

// rawJSON is v as JSON.
func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// capturedCall is one request a model got.
type capturedCall struct{ System, User string }

// captureModel is a model that records what it is asked and answers reply.
func captureModel(t *testing.T, reply string) (*ai.Client, func() []capturedCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []capturedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		var in struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		c := capturedCall{System: in.System}
		if len(in.Messages) > 0 {
			c.User = in.Messages[0].Content
		}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}})
	}))
	t.Cleanup(srv.Close)
	return modelAt(t, srv.URL), func() []capturedCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedCall(nil), calls...)
	}
}

// modelAt is a model client on a test server.
func modelAt(t *testing.T, url string) *ai.Client {
	t.Helper()
	key := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(key, []byte("k"), 0o600)
	return ai.New(ai.Config{BaseURL: url, APIKeyFile: key, Model: "m"})
}

// fakeModel answers every Messages API call with reply.
func fakeModel(t *testing.T, reply string) *ai.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}})
	}))
	t.Cleanup(srv.Close)
	return modelAt(t, srv.URL)
}

func onlyCall(t *testing.T, calls []capturedCall) capturedCall {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("%d model calls, want 1", len(calls))
	}
	return calls[0]
}

// isTabNamingCall reports whether a captured call is the detached agent.title naming turn rather than the inbox
// judge. The title call is best-effort and can land after a test swapped in its capture model (#27459), so judge
// assertions count only the real turn.
func isTabNamingCall(c capturedCall) bool {
	return strings.Contains(c.System, "Name the Agent session after what the user is asking it to do")
}

// onlyJudgeCall is onlyCall excluding best-effort agent.title naming calls.
func onlyJudgeCall(t *testing.T, calls []capturedCall) capturedCall {
	t.Helper()
	var judge []capturedCall
	for _, c := range calls {
		if !isTabNamingCall(c) {
			judge = append(judge, c)
		}
	}
	if len(judge) != 1 {
		t.Fatalf("%d judge model calls (of %d total), want 1", len(judge), len(calls))
	}
	return judge[0]
}

// sourceOf is a connector as a round names it (what the inbox may ask of it), without its things.
func sourceOf(c connector.Connector) assistantwire.InboxSource {
	src := assistantwire.InboxSource{ID: c.ID(), Name: c.Name(), MetaDescription: strings.TrimSpace(c.Manifest().MetaDescription)}
	_, src.Group = connector.As[connector.Grouper](c)
	_, src.Meta = connector.As[connector.EventWriter](c)
	_, src.Settles = connector.As[connector.InboxSettler](c)
	return src
}

// pruneAvatars drops what the hub leaves out of a connector tool's answer for the model (its avatars).
func pruneAvatars(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if strings.Contains(strings.ToLower(k), "avatar") {
				delete(t, k)
				continue
			}
			t[k] = pruneAvatars(val)
		}
	case []any:
		for i := range t {
			t[i] = pruneAvatars(t[i])
		}
	}
	return v
}

const researchNoPRCloseout = "<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\n" +
	"artifact: doc docs/research.md\nartifact: url https://github.com/o/r/issues/4\n" +
	"verified: Research findings checked against the original criteria.\n</closeout>"

const researchMarkdown = "### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n" +
	"- Artifact: doc docs/research.md\n- Verified: Research findings checked against the original criteria.\n\n---"

const relatedMemoryFooter = "\n<oai-mem-citation>\n<citation_entries>\n" +
	"notes.md:1-2|note=[related work https://github.com/o/r/pull/10]\n" +
	"</citation_entries>\n</oai-mem-citation>"

// deliveryOn turns assistant.done_needs_delivery on (it is off by default).
func deliveryOn(t *testing.T, s *Service) {
	t.Helper()
	on := true
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.Delivery.SetDoneNeedsDelivery(on); return nil }); err != nil {
		t.Fatal(err)
	}
}

func pageItems(t *testing.T, out map[string]any) []assistantwire.FeedItem {
	t.Helper()
	raw, err := json.Marshal(out["items"])
	if err != nil {
		t.Fatal(err)
	}
	var items []assistantwire.FeedItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

// countingPlans counts the plan reads that reach the database; with failBatch set, the batch read fails.
type countingPlans struct {
	DB         *db.DB
	one, batch atomic.Int64
	failBatch  atomic.Bool
}

func (c *countingPlans) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	c.one.Add(1)
	return c.DB.TaskPlan(ctx, id)
}

func (c *countingPlans) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	c.batch.Add(1)
	if c.failBatch.Load() {
		return nil, errors.New("connection reset")
	}
	return c.DB.TaskPlansByID(ctx, ids)
}

type feedScopeViewsStore struct {
	memStore
	views   []db.AssistantViewRow
	actions []db.AssistantViewActionRow
	blocks  []string
	feed    []db.FeedRow
}

func (f *feedScopeViewsStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	f.feed = append(f.feed, r)
	return nil
}

func (f *feedScopeViewsStore) Feed(_ context.Context, c string, since time.Time, limit int) ([]db.FeedRow, error) {
	out := []db.FeedRow{}
	for _, r := range f.feed {
		if r.Conversation == c && r.At.After(since) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *feedScopeViewsStore) FeedPage(_ context.Context, c string, since, until, afterAt time.Time, afterID string, limit int) ([]db.FeedRow, error) {
	out := []db.FeedRow{}
	for _, r := range f.feed {
		if r.Conversation != c {
			continue
		}
		if !since.IsZero() && !r.At.After(since) {
			continue
		}
		if !until.IsZero() && r.At.After(until) {
			continue
		}
		if !afterAt.IsZero() && !(r.At.After(afterAt) || r.At.Equal(afterAt) && r.ID > afterID) {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *feedScopeViewsStore) CreateAssistantView(context.Context, db.AssistantViewRow, db.FeedRow) error {
	return nil
}

func (f *feedScopeViewsStore) AssistantView(context.Context, string, string) (*db.AssistantViewRow, error) {
	return nil, db.ErrAssistantViewNotFound
}

func (f *feedScopeViewsStore) AssistantViews(_ context.Context, c string) ([]db.AssistantViewRow, error) {
	out := []db.AssistantViewRow{}
	for _, v := range f.views {
		if v.Conversation == c {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *feedScopeViewsStore) UpdateAssistantView(context.Context, string, string, int64, json.RawMessage, time.Time) (*db.AssistantViewRow, error) {
	return nil, db.ErrAssistantViewNotFound
}

func (f *feedScopeViewsStore) AssistantCard(context.Context, string, string) (*db.AssistantViewRow, error) {
	return nil, db.ErrAssistantViewNotFound
}

func (f *feedScopeViewsStore) BeginAssistantViewAction(context.Context, db.AssistantViewActionRow, int64) (*db.AssistantViewActionRow, bool, error) {
	return nil, false, nil
}

func (f *feedScopeViewsStore) AssistantViewAction(context.Context, string, string) (*db.AssistantViewActionRow, error) {
	return nil, nil
}

func (f *feedScopeViewsStore) AssistantViewActions(_ context.Context, c string) ([]db.AssistantViewActionRow, error) {
	out := []db.AssistantViewActionRow{}
	for _, a := range f.actions {
		if a.Conversation == c {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *feedScopeViewsStore) ClaimAssistantViewDelivery(context.Context, string, string, time.Time) (*db.AssistantViewActionRow, error) {
	return nil, nil
}

func (f *feedScopeViewsStore) SettleAssistantViewDelivery(context.Context, string, string, time.Time, string, string) error {
	return nil
}

func (f *feedScopeViewsStore) PendingAssistantViewActions(context.Context, int) ([]db.AssistantViewActionRow, error) {
	return nil, nil
}

func (f *feedScopeViewsStore) RegisterAssistantViewBlock(context.Context, db.AssistantViewBlockRow) (bool, error) {
	return false, nil
}

func (f *feedScopeViewsStore) AssistantViewBlockKeys(context.Context, string) ([]string, error) {
	return slices.Clone(f.blocks), nil
}

func (f *feedScopeViewsStore) RecordAssistantViewErrors(context.Context, string, string, string, []string, time.Time) error {
	return nil
}

// extensionLark is the plugin that took Feishu over (connector lark), on made-up things.
type extensionLark struct {
	things []connector.InboxThing
	got    []connector.InboxReply
}

func (*extensionLark) ID() string { return "lark" }

func (*extensionLark) Name() string { return "飞书" }

func (*extensionLark) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{KindDM, KindDoc}}
}

func (c *extensionLark) Collect(context.Context) ([]connector.InboxThing, error) {
	return c.things, nil
}

func (c *extensionLark) Reply(_ context.Context, r connector.InboxReply) error {
	c.got = append(c.got, r)
	return nil
}

// admitHub is an assistant with an inbox, a store that records writes, a triage model and the given connectors (a
// plugin's each).
func admitHub(t *testing.T, model *ai.Client, cs ...connector.Connector) (*inboxHub, *inboxMemStore) {
	t.Helper()
	h := newInboxHub(t)
	h.in.setModel(model)
	for _, c := range cs {
		h.addConnector(c, true)
	}
	return h, h.st
}

func agentHub(t *testing.T) *inboxHub {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitNeedsYouIdle(t, h.Service)
	return h
}

func actionItem(id string, at time.Time) *record.InboxItem {
	return &record.InboxItem{ID: id, Kind: KindDM, Tier: record.TierAction, Last: "12", TriagedAt: "12", Context: "张三：1013 合了吗？",
		UpdatedAt: at, Lark: &InboxLark{FeedID: "f1"}}
}

// cardHub has a task in conv1 and an inbox item about it (a GitHub-like review thread) whose agent is drafting.
func cardHub(t *testing.T) (*inboxHub, *replierConnector, *record.InboxItem) {
	t.Helper()
	s, f := newTaskService(t)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	h := &inboxHub{Service: s, f: f, in: in}
	h.Service.inboxReady(context.Background())
	rc := &replierConnector{}
	h.addConnector(rc, false)
	todo := startedTask(t, s, f)
	it := &record.InboxItem{ID: "example:1", Source: "example", Last: "m1", UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example-org/example-repo#12", CanReply: true},
		Agent:     &record.InboxAgent{State: record.AgentRunning, SessionID: "s1", TodoID: todo.ID}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	return h, rc, it
}

// cards are the message cards of conv1's feed after since, as the app reads it (not its task's plan and card).
func cards(t *testing.T, h *inboxHub, since time.Time) []assistantwire.FeedItem {
	t.Helper()
	path := "/api/v1/assistant/conversations/conv1/feed"
	if !since.IsZero() {
		path += "?since=" + url.QueryEscape(since.Format(time.RFC3339Nano))
	}
	code, out := inboxCall(t, h.Service, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("feed: %d", code)
	}
	raw, _ := json.Marshal(out["items"])
	var items []assistantwire.FeedItem
	_ = json.Unmarshal(raw, &items)
	var cards []assistantwire.FeedItem
	for _, it := range items {
		if it.Kind == feedMessage {
			cards = append(cards, it)
		}
	}
	return cards
}

func cardBody(t *testing.T, it assistantwire.FeedItem) MessageCard {
	t.Helper()
	var b MessageCard
	if err := json.Unmarshal(it.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// draft is the AI twin in conversation s1 handing in its draft (inbox_draft).
func draft(t *testing.T, h *inboxHub, text string) {
	t.Helper()
	if _, err := runTool(h.Service, "s1", "inbox_draft", map[string]any{"text": text}); err != nil {
		t.Fatalf("inbox_draft: %v", err)
	}
}

// replierConnector records the replies it gets.
type replierConnector struct {
	mu  sync.Mutex
	got []connector.InboxReply
}

func (*replierConnector) ID() string { return "example" }

func (*replierConnector) Name() string { return "Example" }

func (*replierConnector) Collect(context.Context) ([]connector.InboxThing, error) { return nil, nil }

func (*replierConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}}
}

func (c *replierConnector) Reply(_ context.Context, r connector.InboxReply) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, r)
	return nil
}

// inboxConnector is a connector with an inbox, on made-up data.
type inboxConnector struct {
	things  []connector.InboxThing
	replies []string
}

func (*inboxConnector) ID() string { return "example" }

func (*inboxConnector) Name() string { return "Example" }

func (*inboxConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{"review_requested"}}
}

func (c *inboxConnector) Collect(context.Context) ([]connector.InboxThing, error) {
	return c.things, nil
}

func (c *inboxConnector) Reply(_ context.Context, r connector.InboxReply) error {
	c.replies = append(c.replies, r.Thread+": "+r.Text)
	return nil
}

func thing(last string, at time.Time) connector.InboxThing {
	return connector.InboxThing{Thread: "example-org/example-repo#12", Kind: "review_requested", Label: "请你 review",
		Title: "Add the example", Sender: "bob", Preview: "请看一下", Context: "上下文", At: at, Last: last,
		URL: "https://github.com/example-org/example-repo/pull/12", ReplyTo: "评论到 example-org/example-repo#12", CanReply: true, Tier: record.TierAction}
}

func openItems(h *inboxHub) []*record.InboxItem {
	var out []*record.InboxItem
	for _, it := range h.Service.inbox.look().Items() {
		if it.Open() {
			out = append(out, it)
		}
	}
	return out
}

func chainKinds(it *record.InboxItem) []string {
	var out []string
	for _, e := range it.Chain {
		out = append(out, e.Kind)
	}
	return out
}

type externalRoutingFixture struct {
	Service *Service
	store   *repositorystore.Store
	hub     *fakeHub
}

func newExternalRoutingFixture(t *testing.T) externalRoutingFixture {
	t.Helper()
	s, store := externalSourceHTTPFixture(t)
	h := s.hub.(*fakeHub).withMachine()
	h.inbox = newFakeInbox()
	h.inbox.svc = s
	return externalRoutingFixture{Service: s, store: store, hub: h}
}

func (f externalRoutingFixture) todo(t *testing.T, id, agent string) externalTarget {
	t.Helper()
	if _, err := f.Service.createTaskTodoAs(t.Context(), id, "Work "+id, "A compact scope", "", "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if agent != "" {
		f.hub.mu.Lock()
		f.hub.sessions["server"] = append(f.hub.sessions["server"], proto.Session{SessionID: agent, Status: proto.StatusWorking})
		f.hub.mu.Unlock()
		if err := f.Service.linkTodoAgent(t.Context(), id, "server", agent, agent, "", "claude"); err != nil {
			t.Fatal(err)
		}
	}
	return externalTarget{ID: assistantwire.ExternalTargetID(id), Kind: "todo"}
}

func (f externalRoutingFixture) bind(t *testing.T, ref assistantwire.ExternalRef, target externalTarget, policy assistantwire.ExternalPolicy) {
	t.Helper()
	if _, err := f.store.CreateExternalBinding(t.Context(), assistantwire.ExternalBindingInput{ExternalRef: ref,
		TargetID: target.ID, TargetKind: target.Kind, Policy: policy}); err != nil {
		t.Fatal(err)
	}
}

func (f externalRoutingFixture) policy(t *testing.T, ref assistantwire.ExternalRef, policy assistantwire.ExternalPolicy) {
	t.Helper()
	if err := f.store.PutExternalSourcePolicy(t.Context(), assistantwire.ExternalScopedPolicy{ExternalRef: ref, Policy: policy}); err != nil {
		t.Fatal(err)
	}
}

func (f externalRoutingFixture) collect(t *testing.T, sources ...assistantwire.InboxSource) time.Time {
	t.Helper()
	if err := f.Service.InboxCollected(t.Context(), assistantwire.InboxRound{Sources: sources}); err != nil {
		t.Fatal(err)
	}
	return time.Now()
}

func (f externalRoutingFixture) sweep(t *testing.T, at time.Time) {
	t.Helper()
	if err := f.Service.sweepExternalInbox(t.Context(), at); err != nil {
		t.Fatal(err)
	}
}

func (f externalRoutingFixture) feed(t *testing.T, target externalTarget) []db.FeedRow {
	t.Helper()
	rows, err := f.store.FeedByRef(t.Context(), string(target.ID), []string{feedRouted}, 20)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f externalRoutingFixture) routingTodos(t *testing.T) []db.TodoRow {
	t.Helper()
	rows, err := f.store.ListTodos(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f externalRoutingFixture) sent() []string {
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	var sent []string
	for _, args := range f.hub.agentSent {
		sent = append(sent, args["session_id"].(string))
	}
	return sent
}

func externalRealtime() assistantwire.ExternalPolicy {
	return assistantwire.ExternalPolicy{Mode: new(assistantwire.ExternalForwardMode("realtime")), ActionRole: new(assistantwire.ExternalActionRole("owner"))}
}

func addExternalWatch(t *testing.T, f externalRoutingFixture, id assistantwire.ExternalWatchID, input assistantwire.ExternalWatchInput) assistantwire.ExternalWatch {
	t.Helper()
	got, err := f.store.CreateExternalWatch(t.Context(), id, input, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateExternalWatch(%s): %v", id, err)
	}
	return got
}

func registerWatchSession(f externalRoutingFixture, session string) {
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	if f.hub.known == nil {
		f.hub.known = map[string]bool{}
	}
	f.hub.known[session] = true
	f.hub.sessions["server"] = append(f.hub.sessions["server"], proto.Session{
		SessionID: session,
		Assistant: true,
		Status:    proto.StatusIdle,
	})
}

type fakeTodoRepoStore struct {
	*planMemStore
	repos map[string][]repository.TaskRepository
}

func (f *fakeTodoRepoStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	return repository.TaskSet{SchemaVersion: 1, TodoID: id, Repositories: f.repos[id]}, nil
}

func (f *fakeTodoRepoStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (f *fakeTodoRepoStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (f *fakeTodoRepoStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (f *fakeTodoRepoStore) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	out := map[string][]repository.TaskRepository{}
	for _, id := range ids {
		if rows := f.repos[id]; len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, nil
}

func (f *fakeTodoRepoStore) FeedByRef(_ context.Context, ref string, kinds []string, limit int) ([]db.FeedRow, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	var out []db.FeedRow
	for _, row := range f.feed {
		if row.Ref != ref {
			continue
		}
		if len(kinds) > 0 {
			matched := false
			for _, k := range kinds {
				if row.Kind == k {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, row)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func turnInboxTodoForwardOn(t *testing.T, s *Service) {
	t.Helper()
	on := true
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error {
		v.InboxTodoForward = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// forwardHub is a service whose main chat is conv1, with a ready inbox (visibility vis), the to-do forward switch on,
// a one-millisecond gather window and a to-do repository store the test fills in.
func forwardHub(t *testing.T, vis *assistantwire.InboxVisibilityConfig) (*Service, *fakeHub, *fakeInbox, *fakeTodoRepoStore) {
	t.Helper()
	repoStore := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		repos:        map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, repoStore)
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.Main = "conv1"; return nil }); err != nil {
		t.Fatal(err)
	}
	s.superviseTimes.gather = time.Millisecond
	return s, f, forwardInbox(t, s, f, vis), repoStore
}

func artifactInboxItem(s *Service, id, url string) *record.InboxItem {
	it := &record.InboxItem{ID: id, Source: "github", Kind: KindMention, Title: "Review update", Sender: "maintainer",
		Last: id, Count: 1, Preview: "Please check the reported failure.", UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example/project#7", URL: url}}
	s.inbox.Hold()
	s.inbox.look().Items()[id] = it
	s.inbox.Release()
	return it
}

// forwardInbox attaches a ready fake inbox (visibility vis) to s and turns the to-do forward switch on.
func forwardInbox(t *testing.T, s *Service, f *fakeHub, vis *assistantwire.InboxVisibilityConfig) *fakeInbox {
	t.Helper()
	in := newFakeInbox()
	in.cfg.Visibility = vis
	f.inbox, in.svc = in, s
	if err := s.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	turnInboxTodoForwardOn(t, s)
	return in
}

// prForwardHub is forwardHub with an Agent task (session sec00001 on box) whose PR is example/repo pull 777.
func prForwardHub(t *testing.T, vis *assistantwire.InboxVisibilityConfig) (*Service, *fakeHub, *fakeInbox, Todo) {
	t.Helper()
	s, f, in, _ := forwardHub(t, vis)
	todoPR := agentTask(t, s, f)
	f.setSessions("box",
		proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "PR Agent", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()},
	)
	setTodoPRURL(s, "https://github.com/example/repo/pull/777", todoPR)
	return s, f, in, todoPR
}

func goldenCall(t *testing.T, name string, c capturedCall) {
	t.Helper()
	golden(t, name+".system", c.System)
	golden(t, name+".user", c.User)
}

// goldenInbox is an inbox whose sources describe Telegram's kinds in the extension's own words (kind_descriptions,
// #1704: the hub's template had the same).
func goldenInbox(t *testing.T) *inboxHub {
	t.Helper()
	h := agentHub(t)
	h.Service.inbox.sources.Read(assistantwire.InboxRound{Replay: true, Sources: []assistantwire.InboxSource{{ID: "telegram", Extension: true, Kinds: map[string]string{"dm": "Telegram 里有人私聊用户，还没读", "mention": "Telegram 群里 @ 了用户，或回复了用户的消息"}}}})
	return h
}

func goldenItems(t *testing.T) map[string]*record.InboxItem {
	t.Helper()
	at := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	agent := &record.InboxAgent{State: record.AgentQueued, Task: "查清楚构建为什么挂了，回复对方结论"}
	return map[string]*record.InboxItem{
		"dm": {ID: "lark:f2:1", Kind: KindDM, Title: "张三", Context: "张三：1013 合了吗？", Summary: "张三问 1013 是否合入", UpdatedAt: at,
			Lark: &InboxLark{FeedID: "f2"}, Agent: agent},
		"mention": {ID: "lark:f1:1", Kind: KindMention, Title: "发布群", Context: "张三（@了我）：@我 周五灰度能提前吗", UpdatedAt: at,
			Lark: &InboxLark{FeedID: "f1", IsGroup: true, AtMe: true}, Agent: agent},
		"group": {ID: "lark:f3:1", Kind: KindGroup, Title: "闲聊群", Context: "李四：午饭吃啥", UpdatedAt: at, Lark: &InboxLark{FeedID: "f3"}},
		"bot":   {ID: "lark:f9:1", Kind: KindBot, Title: "告警机器人", Context: "告警：示例服务 5xx 升高", UpdatedAt: at, Lark: &InboxLark{FeedID: "f9"}},
		"doc_rows": {ID: "doc:1", Kind: KindDoc, Title: "排期表", Context: "表格「排期表」第 3 行 @我：状态 进行中", UpdatedAt: at,
			Doc: &InboxDoc{URL: "https://example.feishu.cn/sheets/AbC", Notice: "mention", Rows: []DocRow{{}}}, Agent: agent},
		"doc_plain": {ID: "doc:2", Kind: KindDoc, Title: "设计文档", Context: "评论：这里要改吗", UpdatedAt: at,
			Doc: &InboxDoc{URL: "https://example.feishu.cn/docx/AbC", Notice: "comment"}, Agent: agent},
		"moment": {ID: "moment:1", Kind: KindMoment, Title: "我的帖子", Context: "王五评论：写得好", UpdatedAt: at,
			Moment: &InboxMoment{PostID: "p1", Notice: "comment"}, Agent: agent},
		"mail_direct": {ID: "mail:1", Kind: record.KindMail, Title: "季度汇报", Context: "来信：请周五前提交", UpdatedAt: at,
			Mail: &record.InboxMail{AccountID: "acc1", Mailbox: "INBOX", UIDs: []uint32{7, 9}, Direct: true, From: MailAddress{Email: "Sender@Example.com"}}, Agent: agent},
		"mail_cc": {ID: "mail:2", Kind: record.KindMail, Title: "周报", Context: "抄送：本周进展", UpdatedAt: at,
			Mail: &record.InboxMail{AccountID: "acc1", Mailbox: "INBOX"}},
		"github_review": {ID: "github:1", Source: "github", Kind: "review_requested", Title: "Add the example",
			Context: "GitHub PR example-org/example-repo#12：Add the example\n状态：open · 作者 alice · 等这些人 review：me", UpdatedAt: at,
			Connector: &InboxConnector{Thread: "example-org/example-repo#12", Label: "请你 review", URL: "https://github.com/example-org/example-repo/pull/12",
				ReplyTo: "评论到 example-org/example-repo#12（仓库可见的人都能看到）", CanReply: true, RuleTier: record.TierAction}, Agent: agent},
		"imessage_dm": {ID: "imessage:1", Source: "imessage", Kind: "dm", Title: "张三", UpdatedAt: at,
			Context: "我（10-30 07:58）：在吗\n张三（10-30 07:59）：示例：周五下午三点见，地方你定",
			Connector: &InboxConnector{Thread: "imessage-0123456789ab", OpenURL: "sms:+15550100", ReplyTo: "在「信息」里回复（Persona 不替你发）",
				RuleTier: record.TierAction}, Agent: agent},
		"imessage_group": {ID: "imessage:2", Source: "imessage", Kind: "group", Title: "周末徒步", UpdatedAt: at,
			Context: "李四（10-30 08:01）：示例：明天十点出发", Connector: &InboxConnector{Thread: "imessage-ba9876543210", Label: "群聊", RuleTier: record.TierFYI}},
		"telegram_dm": {ID: "telegram:u1", Source: "telegram", Kind: "dm", Title: "示例用户", UpdatedAt: at,
			Context:   "示例用户（Telegram 私聊）\n2026-10-30 07:58 我：在吗\n2026-10-30 07:59 示例用户：示例：周五下午三点见",
			Connector: &InboxConnector{Thread: "u1", Label: "私聊", OpenURL: "tg://resolve?domain=example", RuleTier: record.TierAction}, Agent: agent},
		"telegram_mention": {ID: "telegram:c2", Source: "telegram", Kind: "mention", Title: "示例群", UpdatedAt: at,
			Context:   "示例群（Telegram 群）\n2026-10-30 08:01 另一个示例用户：@example 示例方案你怎么看？",
			Connector: &InboxConnector{Thread: "c2", Label: "@你", OpenURL: "https://t.me/c/2/12", RuleTier: record.TierAction}},
	}
}

// goldenKB is the knowledge base the golden prompts read (the assistant's own): a Feishu group with its summary and
// one project, a mail correspondent's chat without a summary.
func goldenKB(t *testing.T, e *kb.Engine) {
	t.Helper()
	now := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	for _, p := range []*kb.Project{
		{Slug: "demo-release", Name: "示例发布", Kind: "short", Status: "active", Tagging: kb.Tagging{Importance: "P0", Relevance: 95}, OneLine: "周五灰度", Updated: now},
		{Slug: "demo-infra", Name: "示例基建", Kind: "long", Status: "active", Tagging: kb.Tagging{Importance: "P2", Relevance: 40}, Updated: now},
	} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	_ = e.Store.PutSummary(kb.KindProject, "demo-release", "# 示例发布\n\n## 目标\n周五灰度")
	c := &kb.Chat{ID: kb.ChatID("lark", "f1"), Source: "lark", SourceID: "f1", Kind: "group", Name: "发布群", Created: now,
		LastAt: now, OneLine: "在推示例发布", Tagging: kb.Tagging{Importance: "P1", Relevance: 70}, Projects: []string{"demo-release", "missing"}}
	_ = e.Store.PutChat(c)
	_ = e.Store.PutSummary(kb.KindChat, c.ID, "# 发布群\n\n## 这是什么\n发布协调")
	_ = e.Store.PutChat(&kb.Chat{ID: kb.ChatID("mail", "acc1-sender@example.com"), Source: "mail", SourceID: "acc1-sender@example.com", Kind: "mail",
		Name: "示例来信", Created: now, LastAt: now, Tagging: kb.Tagging{Importance: "P3", Relevance: 10}})
}

// groupLark stands in for a plugin's Feishu connector that relates new messages to events: it hands one batch of a
// chat until every message of it is in an event, writes events the way the plugin does (id from the first message,
// meta = the messages, the Feishu block, its rule tier fyi) and groups by "structure" when asked (fallback).
type groupLark struct {
	mu        sync.Mutex
	batch     *connector.InboxThing // nil once written
	placed    map[string]bool
	appends   []connector.GroupAppend
	tools     []connector.GroupToolCall
	fallbacks []connector.GroupFallback
	fallback  connector.GroupFallbackResult
	failNext  map[string]int // event (or "" for a new one) → appends to fail first
	hold      chan struct{}  // when set, appends wait for it
	count     int            // when set, the count its answers say (the hub does not read it for an event)
	ruleTier  string         // when set, the rule tier its answers carry (else the chat's fyi)
	tier      string         // when set, the tier its answers carry (a rule tier the item takes, as a migrated thing does)
	kind      string         // when set, the conversation kind its append answers carry
	at        time.Time      // when set, the deterministic activity time its append answers carry
}

func (*groupLark) ID() string { return "lark" }

func (*groupLark) Name() string { return "飞书" }

func (*groupLark) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox, connector.CapGroup, connector.CapMeta}, Kinds: []string{KindGroup},
		MetaDescription: "示例 meta 说明：messages 是这件事的消息，旧的在前"}
}

func (g *groupLark) Collect(context.Context) ([]connector.InboxThing, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.batch == nil {
		return nil, nil
	}
	return []connector.InboxThing{*g.batch}, nil
}

func (*groupLark) Reply(context.Context, connector.InboxReply) error { return nil }

func (g *groupLark) GroupTool(_ context.Context, c connector.GroupToolCall) (json.RawMessage, error) {
	g.mu.Lock()
	g.tools = append(g.tools, c)
	g.mu.Unlock()
	return json.RawMessage(`{"messages":[{"id":"m1050","sender":"甲","text":"示例：周四评审 A 方案","avatar":"avatar:1"}]}`), nil
}

func (g *groupLark) GroupAppend(_ context.Context, a connector.GroupAppend) (connector.InboxThing, error) {
	if g.hold != nil {
		<-g.hold
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appends = append(g.appends, a)
	if g.failNext[a.Event] > 0 {
		g.failNext[a.Event]--
		return connector.InboxThing{}, fmt.Errorf("示例：写 %q 失败", a.Event)
	}
	var meta struct {
		Messages  []string `json:"messages"`
		Continues string   `json:"continues,omitempty"`
	}
	_ = json.Unmarshal(a.Meta, &meta)
	meta.Messages = append(meta.Messages, a.Messages...)
	if a.Continues != "" {
		meta.Continues = a.Continues
	}
	raw, _ := json.Marshal(meta)
	first := strings.TrimPrefix(meta.Messages[0], "m")
	last := strings.TrimPrefix(meta.Messages[len(meta.Messages)-1], "m")
	id := a.Event
	if id == "" {
		id = "lark:F1:" + first
	}
	for _, m := range a.Messages {
		g.placed[m] = true
	}
	if g.batch != nil && !slices.ContainsFunc(g.batch.Group.New, func(m string) bool { return !g.placed[m] }) {
		g.batch = nil
	}
	kind := cmp.Or(g.kind, KindGroup)
	at := g.at
	if at.IsZero() {
		at = time.Now().Add(-time.Minute)
	}
	return connector.InboxThing{ID: id, Thread: a.Thread, Kind: kind, Title: "示例兜底标题 " + id, Sender: "丙", Preview: "示例预览",
		Context: "示例群：" + strings.Join(meta.Messages, "、"), At: at, Last: last, Meta: raw, Tier: connector.Tier(g.tier),
		Extra: &connector.ThingExtra{Source: "lark", Account: "feishu", AccountName: "飞书", Count: cmp.Or(g.count, len(meta.Messages)), RuleTier: cmp.Or(g.ruleTier, record.TierFYI),
			Lark: rawJSON(InboxLark{AccountID: 1, FeedID: "F1", IsGroup: kind == KindGroup, StartPosition: first})}}, nil
}

func (g *groupLark) GroupFallback(_ context.Context, f connector.GroupFallback) (connector.GroupFallbackResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fallbacks = append(g.fallbacks, f)
	return g.fallback, nil
}

func (g *groupLark) counts() (appends, tools, fallbacks int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.appends), len(g.tools), len(g.fallbacks)
}

// groupBatch is a batch of chat F1's two new messages.
func groupBatch() *connector.InboxThing {
	return &connector.InboxThing{Thread: "chat:F1", Group: &connector.ThingGroup{Batch: "chat:F1@1061", New: []string{"m1060", "m1061"}},
		Context: "10:05 丙：示例 A 那个周四下午可以 (m1060)\n10:06 丁：示例 B 的接口改了 (m1061)", Rules: "示例来源规则：接口变更都需要我", Last: "1061"}
}

// groupModel is a model that answers the relating prompts with replies in turn (the last one again after that), or
// fails (down); the judge is told nothing is handed over. It keeps the relating requests.
type groupModel struct {
	mu      sync.Mutex
	replies []string
	stops   []string // stop_reason per reply ("" none): "max_tokens" cuts it off, "refusal" is a decline
	hold    bool     // hold the response until the caller gives up, without a fixed sleep
	down    bool
	calls   []capturedCall
	budgets []int
}

func newGroupModel(t *testing.T, replies ...string) (*groupModel, *ai.Client) {
	t.Helper()
	m := &groupModel{replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			System    string `json:"system"`
			MaxTokens int    `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		reply := `{"handle":false,"reason":"示例"}`
		stop := ""
		if strings.Contains(in.System, `"assign"`) && strings.Contains(in.System, "messages_around") {
			m.mu.Lock()
			c := capturedCall{System: in.System}
			if len(in.Messages) > 0 {
				c.User = in.Messages[0].Content
			}
			m.calls = append(m.calls, c)
			m.budgets = append(m.budgets, in.MaxTokens)
			down := m.down
			hold := m.hold
			i := min(len(m.calls), len(m.replies)) - 1
			reply = m.replies[i]
			if i < len(m.stops) {
				stop = m.stops[i]
			}
			m.mu.Unlock()
			if hold {
				<-r.Context().Done()
				return
			}
			if down {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"example failure"}}`))
				return
			}
		}
		body := map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}}
		if stop != "" {
			body["stop_reason"] = stop
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(key, []byte("k"), 0o600)
	return m, ai.New(ai.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "m"})
}

func (m *groupModel) asked() []capturedCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]capturedCall(nil), m.calls...)
}

func (m *groupModel) tokenBudgets() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int(nil), m.budgets...)
}

// groupHub is a hub with the connector and model, an open event of chat F1 (lark:F1:1051) and one done yesterday
// (lark:F1:900).
func groupHub(t *testing.T, g *groupLark, model *ai.Client) (*inboxHub, *inboxMemStore) {
	t.Helper()
	h, st := admitHub(t, model, g)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Rules = "示例全局规则" })
	now := time.Now()
	yesterday := now.Add(-24 * time.Hour)
	for _, it := range []*record.InboxItem{
		{ID: "lark:F1:1051", Source: "lark", Kind: KindGroup, Title: "示例 A 方案评审", Summary: "等你定时间", Tier: record.TierAction, Reason: "示例",
			Last: "1051", TriagedAt: "1051", TriagedBy: "model", Count: 1, UpdatedAt: now.Add(-time.Hour), Context: "示例",
			Meta: json.RawMessage(`{"messages":["m1051"]}`), Group: &InboxGroup{Connector: "lark", Thread: "chat:F1"},
			Lark: &InboxLark{AccountID: 1, FeedID: "F1", IsGroup: true, StartPosition: "1051"}},
		{ID: "lark:F1:900", Source: "lark", Kind: KindGroup, Title: "示例上周的发布", Tier: record.TierFYI, Last: "900", TriagedAt: "900",
			UpdatedAt: yesterday, DoneAt: &yesterday, DoneBy: "user", Meta: json.RawMessage(`{"messages":["m900"]}`),
			Group: &InboxGroup{Connector: "lark", Thread: "chat:F1"}, Lark: &InboxLark{AccountID: 1, FeedID: "F1", IsGroup: true}},
	} {
		h.Service.inbox.look().Items()[it.ID] = it
	}
	return h, st
}

func (h *inboxHub) waitGrouping() { h.Service.inbox.grouping.wg.Wait() }

const groupAnswerOK = `{"assign":[{"message":"m1060","event":"lark:F1:1051"},{"message":"m1061","event":"new:1"}],
	"events":[{"event":"lark:F1:1051","title":"示例 A 方案周四下午评审","summary":"丙说周四下午可以，等你确认","tier":"action","reason":"等你确认"},
	{"event":"new:1","title":"示例 B 接口变更","summary":"丁说 B 的接口改了","tier":"fyi","reason":"同步","continues":"lark:F1:900"}]}`

// handledHub has a Feishu DM (through the plugin that took Feishu over) whose processing conversation s1 runs on the
// assistant's machine.
func handledHub(t *testing.T) (*inboxHub, *extensionLark, *record.InboxItem) {
	t.Helper()
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	lark := &extensionLark{}
	h.addConnector(lark, true)
	now := time.Now()
	it := &record.InboxItem{ID: "lark:f1:100", Source: "lark", Kind: KindDM, Account: "feishu", AccountName: "飞书", Title: "张三", Sender: "张三",
		Last: "100", Count: 1, StartedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), Tier: record.TierAction, TriagedAt: "100",
		Summary: "张三问报价", Reason: "私聊直接提问", Context: "飞书私聊（张三）的新消息：\n[11-05 10:00] 张三：周五前能给报价吗？",
		Lark: &InboxLark{AccountID: 1, FeedID: "f1", StartPosition: "100"}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	h.Service.inbox.escalate(now.Add(-time.Hour), now)
	h.Service.inbox.Hold()
	it.Agent.State, it.Agent.MachineID, it.Agent.SessionID, it.Agent.Pending, it.Agent.Wake = record.AgentRunning, "server", "s1", nil, false
	h.Service.inbox.NoteHandlingLocked(it, "server", "s1")
	it.SetHandling(record.HandlingLooking, "", now)
	h.Service.inbox.Release()
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking})
	return h, lark, it
}

func suggestTool(t *testing.T, h *inboxHub, args string) (string, error) {
	t.Helper()
	turn := inboxTestProcessingTurn(h, "s1")
	if turn != "" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(args), &fields); err != nil {
			t.Fatal(err)
		}
		fields["processing_turn"], _ = json.Marshal(turn)
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		args = string(raw)
	}
	return h.Service.runTool(context.Background(), "server", "s1", "inbox_suggest", json.RawMessage(args))
}

func inboxTestProcessingTurn(h *inboxHub, session string) string {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it := itemOfAgent(h, session); it != nil {
		return it.Agent.ProcessingTurn
	}
	return ""
}

func suggestionCall(t *testing.T, h *inboxHub, id string, body string, role ...string) (int, map[string]any) {
	t.Helper()
	return inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+id+"/suggestion", body, role...)
}

// told waits for the conversation to be told something containing want, and returns everything it was told.
func toldConv(t *testing.T, h *inboxHub, want string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		all := strings.Join(h.f.sentToAgents(), "\n")
		if strings.Contains(all, want) {
			return all
		}
		if time.Now().After(deadline) {
			t.Fatalf("the conversation was not told %q:\n%s", want, all)
		}
		time.Sleep(20 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from inbox_handle_test.go (#22546)
	}
}

func recordedHandoffCounts(h *inboxHub, it *record.InboxItem) (handoffs, chain int) {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	return len(it.Handoffs), len(it.Chain)
}

// recordedSessionActivity is every node call that could deliver text, start a session, or wake one.
func recordedSessionActivity(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		switch c.Method {
		case DeviceSessionSend, DeviceSessionSendOnce, DeviceSessionStart, DeviceAssistantSend, DeviceAssistantWarm:
			out = append(out, c.Method)
		}
	}
	return out
}

const handoffClient = "6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e5f"

// handoffHub has a Feishu DM (through the plugin that took Feishu over) no processing conversation took, and the
// main conversation m1 on the assistant's machine.
func handoffHub(t *testing.T) (*inboxHub, *extensionLark, *record.InboxItem) {
	t.Helper()
	h := agentHub(t)
	lark := &extensionLark{}
	h.addConnector(lark, true)
	now := time.Now()
	it := &record.InboxItem{ID: "lark:f1:100", Source: "lark", Kind: KindDM, Account: "feishu", AccountName: "飞书", Title: "张三", Sender: "张三",
		Last: "100", Count: 1, StartedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), Tier: record.TierAction, TriagedAt: "100",
		Summary: "张三问报价", Context: "飞书私聊（张三）的新消息：\n[11-05 10:00] 张三：周五前能给报价吗？",
		Lark: &InboxLark{AccountID: 1, FeedID: "f1", StartPosition: "100"}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.f.setSessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle})
	return h, lark, it
}

func handoffCall(t *testing.T, h *inboxHub, id, body string) (int, map[string]any) {
	t.Helper()
	return inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+id+"/handoff", body)
}

// handOff hands it to the main conversation, which must answer 200.
func handOff(t *testing.T, h *inboxHub, it *record.InboxItem) {
	t.Helper()
	if code, out := handoffCall(t, h, it.ID, `{"text":"看下这件事","client_id":"`+handoffClient+`"}`); code != 200 {
		t.Fatalf("hand-off: %d %v", code, out)
	}
}

func mainSuggest(h *inboxHub, sid, args string) (string, error) {
	return h.Service.runTool(context.Background(), "server", sid, "inbox_suggest", json.RawMessage(args))
}

// sendOnces are the session.send_once calls the manager made, their params.
func sendOnces(f *fakeHub) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.calls {
		if c.Method != DeviceSessionSendOnce {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		out = append(out, p)
	}
	return out
}

// toMain is every text sent to the main conversation m1 once-only (the user's hand-offs).
func toMain(f *fakeHub) []string {
	var out []string
	for _, p := range sendOnces(f) {
		if p["session_id"] == "m1" {
			text, _ := p["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

// logBuffer keeps what the inbox logged.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// originErrorStore makes the origin book unreadable while every other assistant setting remains available.
type originErrorStore struct{ Store }

func (s originErrorStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == origins.Key {
		return false, fmt.Errorf("origin store unavailable")
	}
	return s.Store.Setting(ctx, key, out)
}

// setHub makes h s's hub; tests swap the hub with it, never with s.hub = h. Background callers (the "Needs you"
// teller, broadcastEvent, publish) read s.hub through currentHub() under s.hubMu, and setHub swaps it under that
// lock. It does not wait for the teller: in a synctest bubble a wait's sleep moves the clock, and the bubble's timers
// would fire while the hub changes.
func setHub(s *Service, h Hub) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	s.hub = h
}

// replyRacingConnector is an inbox connector whose Reply runs a hook first: what collection does while a reply is out.
type replyRacingConnector struct {
	inboxConnector
	during func()
}

func (c *replyRacingConnector) Reply(ctx context.Context, r connector.InboxReply) error {
	if c.during != nil {
		c.during()
		c.during = nil
	}
	return c.inboxConnector.Reply(ctx, r)
}

// openItem is the one open item of h's inbox.
func openItem(t *testing.T, h *inboxHub) *record.InboxItem {
	t.Helper()
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	open := openItems(h)
	if len(open) != 1 {
		t.Fatalf("open items: %d", len(open))
	}
	return open[0]
}

// extensionLarkRacing is extensionLark with a hook run before Reply records.
type extensionLarkRacing struct {
	*extensionLark
	during func()
}

func (c *extensionLarkRacing) Reply(ctx context.Context, r connector.InboxReply) error {
	if c.during != nil {
		c.during()
		c.during = nil
	}
	return c.extensionLark.Reply(ctx, r)
}

func taskNotification(sender string) *InboxConnector {
	return &InboxConnector{Thread: "larkcli:chat:example", Tags: []connector.Tag{{Key: "sender", Value: sender}}}
}

// githubItem is an open item of example/project's number n ("pull" or "issues").
func githubItem(id, kind string, n string) *record.InboxItem {
	return &record.InboxItem{ID: id, Source: "github", Kind: "author", Title: "A comment", Last: "c-" + id, UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example/project#" + n, URL: "https://github.com/example/project/" + kind + "/" + n,
			Tags: []connector.Tag{{Key: "repo", Value: "example/project"}}}}
}

// setTodoPRURL points each of todos at the pull request prURL.
func setTodoPRURL(s *Service, prURL string, todos ...Todo) {
	s.todos.mu.Lock()
	for _, td := range todos {
		if cur := s.todos.todos[td.ID]; cur != nil {
			cur.PRURL = prURL
		}
	}
	s.todos.mu.Unlock()
}

func setNotes(s *Service, id, notes string) {
	s.todos.mu.Lock()
	s.todos.todos[id].Notes = notes
	s.todos.mu.Unlock()
}

func putItems(s *Service, items ...*record.InboxItem) {
	s.inbox.Hold()
	for _, it := range items {
		s.inbox.look().Items()[it.ID] = it
	}
	s.inbox.Release()
}

func linkedTo(s *Service, it *record.InboxItem) string {
	s.inbox.Hold()
	defer s.inbox.Release()
	if it.Agent == nil {
		return ""
	}
	return it.Agent.TodoID
}

func newInbox() *inboxBook {
	s := &Service{logf: func(string, ...any) {}}
	s.inbox.assemble(inboxHost{s})
	return &s.inbox
}

var errMuteStoreDown = &storeDown{}

type storeDown struct{}

func (*storeDown) Error() string { return "the database is down" }

// translateHub is an inbox whose hub wants mail translated into Chinese (a device asked for it), with mail 7 to read
// and a translation model answering what it is given; translated counts the model's calls.
func translateHub(t *testing.T) (h *inboxHub, en, zh *record.InboxItem, translated func() int) {
	t.Helper()
	h = newInboxHub(t)
	h.Service.inboxReady(context.Background())
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Translate = []string{"zh-Hans"} })
	model, calls := captureModel(t, `{"subject":"设计评审能改期吗？","text":"你好，周四我要出差。"}`)
	h.in.mu.Lock()
	h.in.models[models.PurposeTranslate] = model
	h.in.mail = &fakeMail{bodies: map[uint32]assistantwire.InboxMailMessage{7: {Subject: "Can we move the design review?",
		Text: "Hi, I'm travelling on Thursday, so I won't make the review."}}}
	h.in.mu.Unlock()
	en = &record.InboxItem{ID: "mail:a:t:7", Source: "mail", Kind: record.KindMail, Title: "Can we move the design review?",
		Preview: "Hi, I'm travelling on Thursday, so I won't make the review.", Last: "7", BodyOf: "7", UpdatedAt: time.Now(),
		Mail: &record.InboxMail{AccountID: "a", Mailbox: "INBOX", UIDs: []uint32{7}}}
	zh = &record.InboxItem{ID: "mail:a:u:8", Source: "mail", Kind: record.KindMail, Title: "下周的分享能不能提前到周二？",
		Preview: "周四我临时要出差，分享能不能挪到周二下午？", Last: "8", BodyOf: "8", UpdatedAt: time.Now(),
		Mail: &record.InboxMail{AccountID: "a", Mailbox: "INBOX", UIDs: []uint32{8}}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[en.ID], h.Service.inbox.look().Items()[zh.ID] = en, zh
	h.Service.inbox.Release()
	return h, en, zh, func() int { return len(calls()) }
}

// runToolOn is runTool for conversation self on machine: the copies' marks and the mirrors are keyed by both.
func runToolOn(s *Service, machine, self, name string, args any) (string, error) {
	raw, _ := json.Marshal(args)
	r := s.Tool(context.Background(), ToolCall{Name: name, Arguments: raw, MachineID: machine, SessionID: self})
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	if r.IsError {
		return "", errors.New(b.String())
	}
	return b.String(), nil
}

// setQuietForTest makes quietModeOn answer on without the store; nil goes back to reading it.
func (s *Service) setQuietForTest(on *bool) { s.pushQuiet.ForceForTest(on) }

func pushQuietFor(t *testing.T, s *Service, on bool) {
	t.Helper()
	s.setQuietForTest(&on)
	t.Cleanup(func() { s.setQuietForTest(nil) })
}

// cardPushes are the pushes of card id with the level each carried.
func (e *routeEnv) cardPushes(id string) (levels []string) {
	for _, p := range e.f.pushed() {
		if p.Interaction != nil && p.Interaction.ID == id {
			levels = append(levels, p.Level)
		}
	}
	return levels
}

// newQuietService is newTaskService with the main conversation conv1 (idle, on machine server), a short notice
// delay and supervision messages (supervise_digest.go) that come at once and often.
func newQuietService(t testing.TB) (*Service, *fakeHub) {
	t.Helper()
	return newQuietServiceOn(t, nil)
}

// newQuietServiceOn is newQuietService with st as its database (nil: none).
func newQuietServiceOn(t testing.TB, st Store) (*Service, *fakeHub) {
	t.Helper()
	return newQuietServiceTimed(t, st, shortSuperviseTimings)
}

// newQuietServiceTimed is newQuietServiceOn with times as the supervision timings. A database that already holds
// pending signals has the fixture's own steps set the digest timer, so a test that wants other timings on such a
// Service gives them here: written after the fixture returns, they race with that timer's read (#16344).
func newQuietServiceTimed(t testing.TB, st Store, times superviseTimings) (*Service, *fakeHub) {
	t.Helper()
	return newQuietServiceWithOpts(t, st, times, Options{})
}

// newQuietServiceWithOpts is newQuietServiceTimed with caller-supplied Options (such as Hub or Devices) installed
// before New starts any background work.
func newQuietServiceWithOpts(t testing.TB, st Store, times superviseTimings, opts Options) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Zone: timezone.Named("Asia/Shanghai")}
	return newQuietServiceOnHub(t, f, st, times, opts), f
}

// Set the retry bounds on this service before starting any tasks. Other services may still be retrying.
func shortAgentReach(s *Service) {
	s.tasks.reachAttempts, s.tasks.reachBackoff, s.tasks.reachMax = 2, time.Millisecond, 200*time.Millisecond
}

// newQuietServiceOnHub is newQuietServiceWithOpts on a caller-constructed fakeHub f (for tests that wrap f in opts.Hub).
func newQuietServiceOnHub(t testing.TB, f *fakeHub, st Store, times superviseTimings, opts Options) *Service {
	t.Helper()
	if quietNoticeDelay != 30*time.Millisecond {
		old := quietNoticeDelay
		quietNoticeDelay = 30 * time.Millisecond
		t.Cleanup(func() { quietNoticeDelay = old })
	}
	s := newServiceOnOpts(t, f, st, opts)
	shortAgentReach(s)
	// Drain timers, answered card hooks and relays before restoring the notice delay.
	quiesceRelaysBeforeRestore(t, s)
	t.Cleanup(func() { waitAnsweredCardHooks(t, s) })
	t.Cleanup(s.stopQuietTimers)
	superviseTimed(t, s, times)
	f.mu.Lock()
	f.inbox = newFakeInbox() // under the hub's lock: the service's first publish may already be reading its hello
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"] = true
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	return s
}

// waitAnsweredCardHooks waits for the answered cards' hooks still running on s (interactionResolvedSoon). One that
// never ends fails the test by name rather than holding its cleanup until the package's timeout.
func waitAnsweredCardHooks(t testing.TB, s *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.fleet.resolvedRuns.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Errorf("an answered card's hook was still running 10 seconds after the test ended")
	}
}

// sessionsListCalls counts the sessions.list calls one machine got.
func (f *fakeHub) sessionsListCalls(machine string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Device == machine && c.Method == DeviceSessionsList {
			n++
		}
	}
	return n
}

// notices are the texts sent into the main conversation.
func (f *fakeHub) notices() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.sends {
		if a["session_id"] == "conv1" {
			text, _ := a["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

// agentTurn sets the task agent s1 on box and tells the assistant its turn ended (or started).
func agentTurn(s *Service, f *fakeHub, status, text string, pending int) {
	ctx := context.Background()
	st := proto.StateUnread
	if pending > 0 {
		st = proto.StateNeedsYou
	}
	if status == proto.StatusWorking {
		st = proto.StateWorking
	}
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: status, State: st,
		LastText: text, PendingInteractions: pending, UpdatedAt: time.Now()})
	if status == proto.StatusWorking {
		s.taskWorking(ctx, "box", "s1", turns.StartRow{})
	} else {
		s.taskTurnEnded(ctx, "box", "s1")
	}
}

type failingSupervisionStore struct {
	onWrite func()
}

func (f failingSupervisionStore) PutTodoSupervision(context.Context, db.TodoSupervisionRow) error {
	if f.onWrite != nil {
		f.onWrite()
	}
	return errors.New("injected supervision write failure")
}

// keepFor keeps the owner's message id with text for conv1 on "server", as the hub does after a failed send.
func keepFor(t *testing.T, s *Service, id, text string) proto.UndeliveredMessage {
	t.Helper()
	kept, err := s.keptMessages().KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": text, "client_msg_id": id, "session_id": "conv1", "live_snapshot": "not kept"}, Human: true})
	if err != nil {
		t.Fatalf("keep %s: %v", id, err)
	}
	return kept
}

func undeliveredOf(t *testing.T, s *Service, sid string) []keptMessage {
	t.Helper()
	views, ok := s.keptMessages().Views(context.Background())
	if !ok {
		t.Fatal("the kept messages could not be read")
	}
	return views[sid]
}

// The kept messages' test hooks (internal/assistant/undelivered hooks.go) under their names from before the move.
func (s *Service) undeliveredPass(ctx context.Context, now time.Time) {
	s.keptMessages().RunKeptPass(ctx, now)
}
func (s *Service) undeliveredSend(ctx context.Context, id string) string {
	return s.keptMessages().SendKeptOf(ctx, id)
}
func (s *Service) undeliveredCount(id string) int { return s.keptMessages().KeptCountOf(id) }
func (s *Service) updateKeptLocked(sid, mid string, f func(*keptMessage)) error {
	return s.keptMessages().UpdateKeptHeld(sid, mid, f)
}

// ownerSends are the session.send calls that carried an owner's kept message, by client_msg_id.
func ownerSends(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.agentSent {
		if id, _ := a["client_msg_id"].(string); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// tryInDoubt makes one try of kept message id whose send ends without an answer (the link dropped while it went) and
// whose line is not in the conversation when looked for right after: the message is then in doubt.
func tryInDoubt(t *testing.T, s *Service, f *fakeHub, id string) {
	t.Helper()
	failSends(f, rpc.ErrDropped)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failSends(f, nil)
	q := undeliveredOf(t, s, "conv1")
	if len(q) != 1 || q[0].ID != id || q[0].State != proto.UndeliveredWaiting || !q[0].TryInDoubt() || q[0].LookUntil.IsZero() {
		t.Fatalf("after a try in doubt: %+v", q)
	}
}

// keepUnknown keeps the owner's message id as the hub does after its own first try ended with the outcome unknown.
func keepUnknown(t *testing.T, s *Service, id, text string, started time.Time) {
	t.Helper()
	if _, err := s.keptMessages().KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": text, "client_msg_id": id}, Human: true, Code: assistantwire.CodeDeliveryUnknown, TriedAt: started}); err != nil {
		t.Fatal(err)
	}
}

// endLook has the look for kept message id run out: its next look is its last.
func endLook(s *Service, id string) {
	s.keptMessages().ChangeKept("conv1", id, func(m *keptMessage) { m.LookUntil = time.Now().Add(-time.Second) })
}

// failedMaybeIn checks kept message id gave up for the owner to decide, saying it may already have gone in.
func failedMaybeIn(t *testing.T, s *Service, id string) {
	t.Helper()
	q := undeliveredOf(t, s, "conv1")
	if len(q) != 1 || q[0].ID != id || q[0].State != proto.UndeliveredFailed ||
		q[0].Error != i18n.T(i18n.Lang(q[0].Lang), "assistant-undelivered.may_have_gone_in") {
		t.Fatalf("want failed, may have gone in: %+v", q)
	}
}

// ownerRetry is the owner's Retry on kept message id; its status.
func ownerRetry(s *Service, id string) int {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/"+id+"/retry", nil))
	return rec.Code
}

// callStore is the fleet store with urgent calls kept in memory, versioned as db.UpdateUrgentCall does.
type callStore struct {
	*fleetMem
	cmu   sync.Mutex
	calls map[string]db.UrgentCall
}

func (m *callStore) InsertUrgentCall(_ context.Context, c db.UrgentCall) error {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.calls[c.ID] = c
	return nil
}

func (m *callStore) UrgentCall(_ context.Context, id string) (db.UrgentCall, bool, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	c, ok := m.calls[id]
	return c, ok, nil
}

func (m *callStore) UrgentCallsSince(_ context.Context, since time.Time) ([]db.UrgentCall, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	var out []db.UrgentCall
	for _, c := range m.calls {
		if !c.CreatedAt.Before(since) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b db.UrgentCall) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func (m *callStore) UrgentCallsDue(_ context.Context, now time.Time) ([]db.UrgentCall, time.Time, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	var due []db.UrgentCall
	var next time.Time
	for _, c := range m.calls {
		switch {
		case c.NextAt == nil:
		case !c.NextAt.After(now):
			due = append(due, c)
		case next.IsZero() || c.NextAt.Before(next):
			next = *c.NextAt
		}
	}
	return due, next, nil
}

func (m *callStore) UpdateUrgentCall(_ context.Context, c db.UrgentCall) (bool, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	cur, ok := m.calls[c.ID]
	if !ok || cur.Version != c.Version {
		return false, nil
	}
	c.Version++
	m.calls[c.ID] = c
	return true, nil
}

func (m *callStore) only(t *testing.T) db.UrgentCall {
	t.Helper()
	m.cmu.Lock()
	defer m.cmu.Unlock()
	if len(m.calls) != 1 {
		t.Fatalf("%d calls, want 1", len(m.calls))
	}
	for _, c := range m.calls {
		return c
	}
	return db.UrgentCall{}
}

// ringHub is the fake hub with call.ring (phones take each ring) that keeps the live_calls messages it is handed.
type ringHub struct {
	Hub
	rmu    sync.Mutex
	phones int
	rings  []assistantwire.CallRing
	live   []assistantwire.LiveCallsChanged
}

func (h *ringHub) Broadcast(ctx context.Context, b Broadcast) {
	var m assistantwire.LiveCallsChanged
	if json.Unmarshal(b.Message, &m) == nil && m.Type == assistantwire.LiveCallsMessageTypeLiveCalls {
		h.rmu.Lock()
		h.live = append(h.live, m)
		h.rmu.Unlock()
	}
	h.Hub.Broadcast(ctx, b)
}

func (h *ringHub) CallRing(_ context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error) {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	h.rings = append(h.rings, c)
	if h.phones == 0 {
		return assistantwire.CallRingResult{Reason: assistantwire.CallNoPhone}, nil
	}
	return assistantwire.CallRingResult{Devices: h.phones}, nil
}

func (h *ringHub) ringCount() int {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	return len(h.rings)
}

type callTest struct {
	*fleetTest
	st  *callStore
	hub *ringHub
}

// newCallTest is a manager with urgent calls on (when on) and one phone that takes calls.
func newCallTest(t *testing.T, on bool, edit func(*urgentcall.CallSettings)) *callTest {
	t.Helper()
	ft := newFleetTest(t)
	st := &callStore{fleetMem: ft.st, calls: map[string]db.UrgentCall{}}
	ft.s.setStore(func() Store { return st })
	h := &ringHub{Hub: ft.f, phones: 1}
	setHub(ft.s, h)
	set := urgentcall.DefaultCallSettings()
	set.Enabled = on
	if edit != nil {
		edit(&set)
	}
	if err := st.PutSetting(context.Background(), urgentcall.SettingsKey, set); err != nil {
		t.Fatal(err)
	}
	return &callTest{fleetTest: ft, st: st, hub: h}
}

func (ct *callTest) call(args map[string]any) string {
	ct.t.Helper()
	b, _ := json.Marshal(args)
	out, err := ct.s.urgentcall().Tool(context.Background(), "mac", "conv", b)
	if err != nil {
		ct.t.Fatalf("urgent_call: %v", err)
	}
	return out
}

func (ct *callTest) pushTitles() []string {
	ct.f.mu.Lock()
	defer ct.f.mu.Unlock()
	var out []string
	for _, p := range ct.f.pushes {
		out = append(out, p.Title)
	}
	return out
}

var moneyLoss = map[string]any{"title": "云账单扣费失控", "why": "rule", "rule": "money_loss",
	"happening": "GPU 实例近 1 小时扣了 2300 元还在涨", "body": "要不要现在停掉这批实例？"}

func (ct *callTest) report(id, body string) {
	ct.t.Helper()
	if w := serve(ct.s, "POST", "/api/v1/assistant/calls/"+id+"/state", body); w.Code != 200 {
		ct.t.Fatalf("report %s: %d %s", body, w.Code, w.Body)
	}
}

func keptFor(s *Service, to string) []relayMsg {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return slices.Clone(s.relays.st.Later[to])
}

type fakeToneModel struct {
	fn    func(ctx context.Context, req ai.Request) (ai.Reply, error)
	calls atomic.Int32
}

func (f *fakeToneModel) Chat(ctx context.Context, req ai.Request) (ai.Reply, error) {
	f.calls.Add(1)
	return f.fn(ctx, req)
}

func postToneAdapt(t *testing.T, s *Service, body string, headers map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/adapt-tone", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

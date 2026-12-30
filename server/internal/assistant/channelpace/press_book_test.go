package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"

	"github.com/nwverse/persona/sdk/go/wire"
)

// The chat of TestRapidPresses: pressChat's cards and messages, over the channels' real book. The database outlives the
// manager; the manager can stop at any moment, and what it still does then reaches nobody.

func init() {
	botport.Provide("lark", botport.Provider{BotSuccessor: capabilitywire.SuccessorDecl{
		Capability: "example.bot", Point: "channel", ExtensionID: "example", ContributionID: channel.Feishu}})
}

var errOutage = errors.New("synthetic outage")

// The moments of an answer at which something else can happen, once.
const (
	atRead   = "the cards up are read"
	atKept   = "a step is saved"
	atPinned = "a typed answer's receipt is saved"
	atGiven  = "the owner is asked for before the answer goes in"
	atTaken  = "the answer goes in"
)

type bookChat struct {
	*pressChat
	id      string // the channel
	owned   bool   // it can change hands
	owner   int64  // the generation of its owner now
	data    platformtest.ChannelStore
	manager *manager
	at      map[string]func()
	unkept  bool // the next save fails
	typed   int64
}

func (c *bookChat) happen(at string) {
	if f := c.at[at]; f != nil {
		delete(c.at, at)
		f()
	}
}

// kept are the asks as the database has them.
func (c *bookChat) kept() (asks []*channel.Ask) {
	var state struct {
		Asks []*channel.Ask `json:"asks"`
	}
	if raw, ok := c.data.Raw(channels.StateKey); ok {
		if err := json.Unmarshal(raw, &state); err != nil {
			panic(err)
		}
	}
	return state.Asks
}

// manager is one run of the manager over the chat's database.
type manager struct {
	*bookChat
	book  *channels.Book
	run   context.Context
	stop  context.CancelFunc
	dead  bool
	tried int // deliveries that did not end
}

func (c *bookChat) start(ctx context.Context) {
	m := &manager{bookChat: c}
	m.run, m.stop = context.WithCancel(ctx)
	m.book = channels.New(managerHost{m: m}, func() time.Time { return c.now })
	c.manager = m
	c.ended = func(ctx context.Context, ix proto.Interaction, how string) {
		c.manager.book.CardEnded(ctx, c.manager, ix, how, false)
	}
	m.book.Recover(ctx)
}

func (m *manager) die() { m.dead = true; m.stop() }

func (m *manager) TextChannels(ctx context.Context) []channel.View {
	out := m.pressChat.TextChannels(ctx)
	out[0].ID = m.id
	return out
}
func (m *manager) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	m.book.Ask(ctx, m, id, ix)
}
func (m *manager) PendingCards(ctx context.Context) ([]proto.Interaction, error) {
	up, err := m.pressChat.PendingCards(ctx)
	m.happen(atRead)
	return up, err
}
func (m *manager) PendingIDs(ctx context.Context) map[string]time.Time {
	up := m.pressChat.PendingIDs(ctx)
	m.happen(atRead)
	return up
}
func (m *manager) EditCard(id, messageID, text string) {
	if !m.dead {
		m.pressChat.EditCard(id, messageID, text)
	}
}
func (m *manager) SendCard(ctx context.Context, id, ref, text, replyTo string, ask *wire.ChannelAsk) (string, error) {
	if m.dead {
		return "", errOutage
	}
	return m.pressChat.SendCard(ctx, id, ref, text, replyTo, ask)
}
func (m *manager) ResolveAt(ctx context.Context, ch, id string, r proto.Resolution, action string, at *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	m.happen(atTaken)
	if m.dead {
		return assistantwire.InteractionResolveReceipt{}, errOutage
	}
	return m.pressChat.ResolveAt(ctx, ch, id, r, action, at)
}

// managerHost is what the book asks of the assistant.
type managerHost struct {
	channels.Host
	m *manager
}

func (h managerHost) ChannelStore() channels.Store                        { return managerStore{&h.m.data, h.m} }
func (managerHost) BotLang(context.Context) i18n.Lang                     { return i18n.En }
func (h managerHost) RunCtx() context.Context                             { return h.m.run }
func (managerHost) LegacyRuns(context.Context) []*channel.Run             { return nil }
func (managerHost) DefaultTags() channels.Tags                            { return nil }
func (managerHost) SendNotice(_ context.Context, _, _, _, _ string) error { return nil }
func (h managerHost) AdmittedChannel(ctx context.Context, _ string) (channel.View, error) {
	return h.m.TextChannels(ctx)[0], nil
}

// Logf hears of every try of a message that does not end; one that is tried for good ends the test.
func (h managerHost) Logf(format string, args ...any) {
	if h.m.tried++; h.m.tried > 100 {
		panic(fmt.Sprintf(format, args...))
	}
}

// Execute takes a message as the assistant does: one whose answer was on its way when the manager stopped is not given again.
func (h managerHost) Execute(ctx context.Context, r channelpace.Binding, d *channels.Delivery) (*channel.Run, error) {
	if d.SingleUse() {
		return nil, channelpace.Unconfirmed{}
	}
	m, action, err := d.Message()
	if err != nil {
		return nil, err
	}
	_, err = h.m.book.Answer(ctx, h.m, r, d, m, m.Text, action, func(string) {})
	return nil, err
}

// managerStore is the database as one run of the manager has it.
type managerStore struct {
	*platformtest.ChannelStore
	m *manager
}

func (s managerStore) CapabilityTenure(context.Context, string) (capabilitywire.Tenure, error) {
	return capabilitywire.Tenure{Generation: s.m.owner, Owner: capabilitywire.OwnerExtension, Extension: "example"}, nil
}
func (s managerStore) write(hold *capabilitywire.Hold) error {
	if s.m.dead || s.m.unkept {
		s.m.unkept = false
		return errOutage
	}
	if hold != nil && hold.Tenure.Generation != s.m.owner {
		return capabilitywire.ErrNotOwner
	}
	return nil
}
func (s managerStore) PutSetting(ctx context.Context, key string, v any) error {
	s.m.happen(atKept)
	if err := s.write(nil); err != nil {
		return err
	}
	return s.ChannelStore.PutSetting(ctx, key, v)
}
func (s managerStore) PutSettingsAsOwner(ctx context.Context, hold capabilitywire.Hold, values map[string]any) error {
	if len(values) > 0 {
		s.m.happen(atKept)
	} else {
		s.m.happen(atGiven)
	}
	if err := s.write(&hold); err != nil || len(values) == 0 {
		return err
	}
	return s.PutSettings(ctx, values)
}
func (s managerStore) InsertChannelAdmission(ctx context.Context, row db.ChannelAdmission, values map[string]any) (int64, error) {
	if err := s.write(row.Hold); err != nil {
		return 0, err
	}
	row.Hold = nil // the database does not keep it
	return s.ChannelStore.InsertChannelAdmission(ctx, row, values)
}
func (s managerStore) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	if row.State == assistantwire.ChannelAccepted {
		s.m.happen(atPinned)
	}
	if err := s.write(row.Hold); err != nil {
		return false, err
	}
	row.Hold = nil
	return s.ChannelStore.UpdateChannelAdmission(ctx, row, values, expected)
}

// say has text typed under the owner of generation from, and returns how its message ended.
func (c *bookChat) say(ctx context.Context, text, action string, from int64) (func() assistantwire.ChannelAdmissionState, error) {
	c.typed++
	seq := c.typed
	a, err := c.manager.book.Admit(ctx, c.id, channel.Message{ID: channel.AskToken(c.id, text, time.Unix(seq, 0)), Text: text}, action, from)
	if err != nil {
		c.typed--
		return nil, err
	}
	a.Deliver()
	return func() assistantwire.ChannelAdmissionState {
		row, err := c.data.ChannelAdmission(ctx, seq)
		if err != nil {
			panic(err)
		}
		return row.State
	}, nil
}

func sameAsk(a *channel.Ask, ix proto.Interaction) bool {
	return a.ID == ix.ID && a.CreatedAt.Equal(ix.CreatedAt)
}

func hasAsk(asks []*channel.Ask, ix proto.Interaction) bool {
	return slices.ContainsFunc(asks, func(a *channel.Ask) bool { return sameAsk(a, ix) })
}

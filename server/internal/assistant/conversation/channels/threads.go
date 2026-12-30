package channels

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

type topicID = assistantwire.ChannelTopicID

func newTopicID() topicID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return topicID(hex.EncodeToString(b[:]))
}

// A channelpace.Binding carries the route selected at admission and the version used for delivery. The channel
// generation fences unbinds. The topic generation fences resets of that topic and survives a manager restart.

var errTopicsBusy = errors.New("the channel's topic routes are busy")

func (b *Book) topicLocked(r channelpace.Binding) (assistantwire.ChannelTopic, bool) {
	if p := b.prefs[r.Channel()]; p != nil && p.ThreadTopics != nil {
		topic, ok := p.ThreadTopics.Entities[topicID(r.Topic())]
		return topic, ok
	}
	return assistantwire.ChannelTopic{}, false
}

func (b *Book) currentLocked(r channelpace.Binding) bool {
	if b.bindings.Generation(r.Channel()) != r.ChannelGeneration() {
		return false
	}
	if !r.IsThread() {
		return true
	}
	topic, ok := b.topicLocked(r)
	return ok && topic.Generation == r.Generation()
}

// Current reports whether r still names its thread's, or its channel's, present conversation.
func (b *Book) Current(r channelpace.Binding) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.currentLocked(r)
}

func (b *Book) queuedLocked(channel string, topic topicID) bool {
	return b.bindings.Queued(channelpace.NewBindingKey(channel, topic, b.bindings.Generation(channel)))
}

func (b *Book) resolveLocked(ctx context.Context, id string, m channel.Message, v channel.View, save func(string, prefs) error) (channelpace.Binding, error) {
	b.loadPrefsLocked(ctx)
	if !b.loaded {
		return channelpace.Binding{}, channelpace.ErrStateUnread
	}
	p := b.prefsOfLocked(id)
	ref := channelpace.NewBinding(id, "", b.bindings.Generation(id), 0, channelroute.ThreadIdleTTL(p.ThreadIdleHours))
	routing := p.routing(v)
	// A successor's private target is never an implicit group route, even with a saved channel default.
	if botport.ChannelHold(id, 0) != nil && (m.ChatKind == channel.ChatKindGroup || m.ChatKind == channel.ChatKindTopic) {
		if m.ChatID == "" || m.ChatKind == channel.ChatKindTopic && m.TopicID == "" || m.TargetOverride != nil {
			return channelpace.Binding{}, channelpace.ErrAdmissionChanged
		}
		m.Thread = ""
		routing = channelroute.For(v, channel.ThreadModePerGroupAndTopic)
	}
	keys := routing.Keys(m)
	if keys.Primary() == "" {
		return ref, nil
	}
	return b.resolveTopicLocked(ref, p, keys, save)
}

// resolveTopicLocked saves newly observed aliases with admission. Single-key messages
// can then reserve the same queue even while the first delivery is waiting for the node.
func (b *Book) resolveTopicLocked(ref channelpace.Binding, p prefs, keys channelroute.Keys, save func(string, prefs) error) (channelpace.Binding, error) {
	on := func(topic topicID, generation uint64) channelpace.Binding {
		return channelpace.NewBinding(ref.Channel(), string(topic), ref.ChannelGeneration(), generation, ref.IdleTTL())
	}
	keys = channelroute.ResolveRouteKeys(p.ThreadTopics, keys, b.now().UTC(), ref.IdleTTL())
	var primary, alias topicID
	if p.ThreadTopics != nil {
		primary, alias = p.ThreadTopics.Aliases[keys.Primary()], p.ThreadTopics.Aliases[keys.Alias()]
	}
	id := cmp.Or(primary, alias)
	if topic, ok := b.topicLocked(on(id, 0)); ok && primary != "" && (keys.Alias() == "" || alias == primary) &&
		(keys.Topic() == "" || keys.Topic() == topic.StructuredKey) {
		return on(id, topic.Generation), nil
	}
	joining := primary != "" && alias != "" && primary != alias
	if joining && (b.queuedLocked(ref.Channel(), primary) || b.queuedLocked(ref.Channel(), alias)) {
		// Old bindings can already have independent deliveries. Let them settle before folding their identities.
		return channelpace.Binding{}, errTopicsBusy
	}

	now := b.now().UTC()
	if id == "" {
		id = newTopicID()
	}
	p.ThreadTopics = channelroute.BindKeysWithRoot(p.ThreadTopics, keys, id, now, ref.IdleTTL(), b.st.ChannelAnchor, ref.Channel())
	b.pruneLocked(ref.Channel(), id, p, now)
	if len(p.ThreadTopics.Aliases) > channelroute.ThreadsKeep {
		return channelpace.Binding{}, errTopicsBusy
	}
	if err := save(ref.Channel(), p); err != nil {
		return channelpace.Binding{}, err
	}
	return on(id, p.ThreadTopics.Entities[id].Generation), nil
}

// ThreadConversation is the conversation r's thread is bound to while the binding lasts; false for none.
func (b *Book) ThreadConversation(r channelpace.Binding) (machine, session string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.currentLocked(r) {
		return "", "", false
	}
	if topic, ok := b.topicLocked(r); ok && channelroute.BindingActive(topic.Binding, b.now(), r.IdleTTL()) {
		return string(topic.Binding.MachineID), string(topic.Binding.SessionID), true
	}
	return "", "", false
}

// boundLocked records r's conversation only against the generation that sent it.
func (b *Book) boundLocked(r channelpace.Binding, machine, session string) (prefs, bool) {
	topic, ok := b.topicLocked(r)
	if !ok || !b.currentLocked(r) {
		return prefs{}, false
	}
	p := b.prefsOfLocked(r.Channel())
	p.ThreadTopics = channelroute.CloneTopics(p.ThreadTopics)
	now := b.now().UTC()
	topic.Binding = assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), At: now}
	p.ThreadTopics.Entities[topicID(r.Topic())] = topic
	b.pruneLocked(r.Channel(), topicID(r.Topic()), p, now)
	return p, true
}

func (b *Book) pruneLocked(id string, keep topicID, p prefs, now time.Time) {
	keepFor := max(channelroute.ThreadsKeepFor, channelroute.ThreadIdleTTL(p.ThreadIdleHours))
	channelroute.Prune(p.ThreadTopics, now, keepFor, func(topic topicID) bool {
		return topic == keep || b.queuedLocked(id, topic)
	})
}

// movesThread: a route to target is the thread's own, which the channel's target neither sees nor waits for. Back to
// the main chat is the channel's.
func movesThread(r channelpace.Binding, target channel.Target) bool {
	return r.IsThread() && target.Kind != channel.TargetMain
}

// Route has the next messages of r's thread, or of its channel, go to target, and returns r as it is then, so any text
// after /new starts the new generation. A failed write leaves the prior route. With a delivery the route and the
// consumed command are committed together: the same input can resume its trailing text after a crash.
func (b *Book) Route(ctx context.Context, r channelpace.Binding, d *Delivery, target channel.Target) (channelpace.Binding, error) {
	if d != nil && d.checkpoint.RouteChanged {
		return r, nil
	}
	if !movesThread(r, target) {
		b.routing.Lock()
		defer b.routing.Unlock()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(ctx)
	if d != nil && !b.loaded {
		return r, deliveryRetry{channelpace.ErrStateUnread}
	}
	p, generation, ok := b.routedLocked(r, target)
	if !ok {
		return r, channelpace.ErrAdmissionChanged
	}
	if d == nil {
		if err := b.savePrefsLocked(r.Channel(), p); err != nil {
			return r, err
		}
		return r.At(generation), nil
	}
	all := b.prefsWithLocked(r.Channel(), p)
	checkpoint := d.checkpoint
	checkpoint.RouteChanged = true
	if err := d.checkpointAt(ctx, generation, checkpoint, map[string]any{Key: all}, nil); err != nil {
		// A lost COMMIT response can leave the in-memory generation behind.
		b.loaded = false
		return r, err
	}
	b.prefs = all
	return r.At(generation), nil
}

// routedLocked are the channel's settings with target as the route of r, and r's generation then; false once r is no
// longer current. Only /new, which starts a thread over, advances the topic's generation: it also clears its
// conversation.
func (b *Book) routedLocked(r channelpace.Binding, target channel.Target) (p prefs, generation uint64, ok bool) {
	switch {
	case !b.currentLocked(r):
		return p, 0, false
	case !movesThread(r, target):
		p = b.prefsOfLocked(r.Channel())
		p.Target = &target
	case target.Kind == channel.TargetNew:
		topic, _ := b.topicLocked(r)
		p = b.prefsOfLocked(r.Channel())
		p.ThreadTopics = channelroute.ResetBinding(p.ThreadTopics, topicID(r.Topic()), b.now().UTC())
		return p, topic.Generation + 1, true
	default:
		p, _ = b.boundLocked(r, target.MachineID, target.SessionID)
	}
	return p, r.Generation(), true
}

// GuestThread is who holds the private thread of a visitor's message in channel id, as BindGuestThread checks it again.
func (b *Book) GuestThread(id string, v channel.View, m channel.Message) channelroute.GuestThreadSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(context.Background())
	if !b.loaded {
		return channelroute.GuestThreadSnapshot{}
	}
	primary, owners := b.guestOwnersLocked(id, v, m)
	return channelroute.NewGuestThreadSnapshot(true, primary, b.bindings.Generation(id), owners)
}

func (b *Book) guestOwnersLocked(id string, v channel.View, m channel.Message) (primary string, owners []channelroute.GuestOccupant) {
	p := b.prefsOfLocked(id)
	keys := p.routing(v).Keys(m)
	return keys.Primary(), channelroute.GuestOccupants(p.ThreadTopics, keys, b.now().UTC(), channelroute.ThreadIdleTTL(p.ThreadIdleHours))
}

// BindGuestThread binds that thread to the visitor's conversation; false when its owners changed since seen, a message
// waits in it, or it could not be saved.
func (b *Book) BindGuestThread(id string, v channel.View, m channel.Message, seen channelroute.GuestThreadSnapshot, machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(context.Background())
	if !b.loaded || b.bindings.Generation(id) != seen.Generation() {
		return false
	}
	_, owners := b.guestOwnersLocked(id, v, m)
	if channelroute.GuestOwnershipChanged(seen.Owners(), owners) {
		return false
	}
	for _, o := range owners {
		if o.Known() && b.queuedLocked(id, o.TopicID()) {
			return false
		}
	}
	r, err := b.resolveLocked(context.Background(), id, m, v, b.savePrefsLocked)
	if err != nil || !r.IsThread() {
		return false
	}
	p, ok := b.boundLocked(r, machine, session)
	return ok && b.savePrefsLocked(id, p) == nil
}

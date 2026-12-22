package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

// threadBindingRef carries the route selected at admission and the version used for delivery. The channel
// generation fences unbinds. The topic generation fences resets of that topic and survives a manager restart.
type threadBindingRef struct {
	channel           string
	topic             channelTopicID
	channelGeneration uint64
	generation        uint64
	idleTTL           time.Duration
}

var errChannelTopicsBusy = errors.New("the channel's topic routes are busy")

func (r threadBindingRef) isThread() bool { return r.topic != "" }

func (c *channelsBook) threadTopic(r threadBindingRef) (channelTopic, bool) {
	if p := c.prefs[r.channel]; p != nil && p.ThreadTopics != nil {
		topic, ok := p.ThreadTopics.Entities[r.topic]
		return topic, ok
	}
	return channelTopic{}, false
}

func (c *channelsBook) bindingCurrent(r threadBindingRef) bool {
	if c.bindings.Generation(r.channel) != r.channelGeneration {
		return false
	}
	if !r.isThread() {
		return true
	}
	topic, ok := c.threadTopic(r)
	return ok && topic.Generation == r.generation
}

func (s *Service) threadBindingCurrent(r threadBindingRef) bool {
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	return s.chans.bindingCurrent(r)
}

func (s *Service) resolveThreadBindingLocked(ctx context.Context, id string, m channel.Message, v channel.View, save func(string, channelPrefs) error) (threadBindingRef, error) {
	c := &s.chans
	s.loadChannelsLocked(ctx)
	if !c.loaded {
		return threadBindingRef{}, errChannelsUnread
	}
	p := c.prefsForUpdate(id)
	ref := threadBindingRef{channel: id, channelGeneration: c.bindings.Generation(id), idleTTL: channelroute.ThreadIdleTTL(p.ThreadIdleHours)}
	keys := channelroute.For(v, p.ThreadMode).Keys(m)
	if keys.Primary() == "" {
		return ref, nil
	}
	return s.resolveThreadTopicLocked(ref, p, keys, save)
}

// resolveThreadTopicLocked saves newly observed aliases with admission. Single-key messages
// can then reserve the same queue even while the first delivery is waiting for the node.
func (s *Service) resolveThreadTopicLocked(ref threadBindingRef, p channelPrefs, keys channelroute.Keys, save func(string, channelPrefs) error) (threadBindingRef, error) {
	c := &s.chans
	keys = channelroute.MatchingKeys(p.ThreadTopics, keys)
	var primary, alias channelTopicID
	if p.ThreadTopics != nil {
		primary, alias = p.ThreadTopics.Aliases[keys.Primary()], p.ThreadTopics.Aliases[keys.Alias()]
	}
	ref.topic = cmp.Or(primary, alias)
	if topic, ok := c.threadTopic(ref); ok && primary != "" && (keys.Alias() == "" || alias == primary) &&
		(keys.Topic() == "" || keys.Topic() == topic.StructuredKey) {
		ref.generation = topic.Generation
		return ref, nil
	}
	joining := primary != "" && alias != "" && primary != alias
	if joining && (c.topicQueued(ref.channel, primary) || c.topicQueued(ref.channel, alias)) {
		// Old bindings can already have independent deliveries. Let them settle before folding their identities.
		return threadBindingRef{}, errChannelTopicsBusy
	}

	now := c.clock().UTC()
	if !ref.isThread() {
		ref.topic = newChannelTopicID()
	}
	p.ThreadTopics = channelroute.BindKeys(p.ThreadTopics, keys, ref.topic, now, ref.idleTTL)
	c.pruneThreadTopics(ref, p, now)
	if len(p.ThreadTopics.Aliases) > channelroute.ThreadsKeep {
		return threadBindingRef{}, errChannelTopicsBusy
	}
	if err := save(ref.channel, p); err != nil {
		return threadBindingRef{}, err
	}
	ref.generation = p.ThreadTopics.Entities[ref.topic].Generation
	return ref, nil
}

func (s *Service) lookupThreadBinding(r threadBindingRef) *channelThread {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bindingCurrent(r) {
		return nil
	}
	if topic, ok := c.threadTopic(r); ok && channelroute.BindingActive(topic.Binding, c.clock(), r.idleTTL) {
		return &topic.Binding
	}
	return nil
}

// refreshThreadBinding records a completed delivery only against the generation that sent it. A storage failure
// leaves the prior binding available, and the caller still follows the turn that was delivered.
func (s *Service) refreshThreadBinding(r threadBindingRef, machine, session string) bool {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.refreshedThreadPrefs(r, machine, session)
	if ok {
		_ = s.saveChannelsLocked(r.channel, p)
	}
	return ok
}

func (c *channelsBook) refreshedThreadPrefs(r threadBindingRef, machine, session string) (channelPrefs, bool) {
	topic, ok := c.threadTopic(r)
	if !ok || !c.bindingCurrent(r) {
		return channelPrefs{}, false
	}
	p := c.prefsForUpdate(r.channel)
	p.ThreadTopics = channelroute.CloneTopics(p.ThreadTopics)
	now := c.clock().UTC()
	topic.Binding = channelThread{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), At: now}
	p.ThreadTopics.Entities[r.topic] = topic
	c.pruneThreadTopics(r, p, now)
	return p, true
}

// resetThreadBinding advances the topic's generation and clears its conversation in one write. It hands the
// updated reference back to /new so any trailing text starts the new generation.
func (s *Service) resetThreadBinding(r *threadBindingRef) error {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	p, generation, ok := c.resetThreadPrefs(*r)
	if !ok {
		return nil
	}
	if err := s.saveChannelsLocked(r.channel, p); err != nil {
		return err
	}
	r.generation = generation
	return nil
}

func (c *channelsBook) resetThreadPrefs(r threadBindingRef) (channelPrefs, uint64, bool) {
	topic, ok := c.threadTopic(r)
	if !ok || !c.bindingCurrent(r) {
		return channelPrefs{}, 0, false
	}
	p := c.prefsForUpdate(r.channel)
	p.ThreadTopics = channelroute.ResetBinding(p.ThreadTopics, r.topic, c.clock().UTC())
	return p, topic.Generation + 1, true
}

func (c *channelsBook) pruneThreadTopics(r threadBindingRef, p channelPrefs, now time.Time) {
	keepFor := max(channelThreadsKeepFor, channelroute.ThreadIdleTTL(p.ThreadIdleHours))
	channelroute.Prune(p.ThreadTopics, now, keepFor, func(id channelTopicID) bool {
		return id == r.topic || c.topicQueued(r.channel, id)
	})
}

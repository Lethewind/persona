package channels

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

// Settings is a copy of what channel's settings are. The zero Settings is a channel nobody set.
type Settings struct{ p prefs }

// Settings are channel id's settings; read is false while they cannot be read.
func (b *Book) Settings(ctx context.Context, id string) (s Settings, read bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(ctx)
	p := b.prefsOfLocked(id)
	p.Recent, p.GroupOverrides, p.Features = slices.Clone(p.Recent), slices.Clone(p.GroupOverrides), maps.Clone(p.Features)
	if p.Target != nil {
		t := *p.Target
		p.Target = &t
	}
	return Settings{p}, b.loaded
}

// Target is where the channel's messages go, false when nobody set it.
func (s Settings) Target() (channel.Target, bool) {
	if s.p.Target == nil {
		return channel.Target{}, false
	}
	return *s.p.Target, true
}

// Recent are the conversations its messages went to lately, newest first.
func (s Settings) Recent() []channel.Conversation { return s.p.Recent }

// Features are the features switched on or off, the usual ones when nobody did.
func (s Settings) Features() map[string]bool {
	if s.p.Features == nil {
		return channel.DefaultFeatures
	}
	return s.p.Features
}

// Threads is v with how it splits chats into conversations.
func (s Settings) Threads(v channel.View) channel.View {
	v.ThreadMode, v.ThreadIdleHours = s.p.ThreadMode.ForDisplay(v.Capabilities.Threads), s.p.ThreadIdleHours
	v.PrivatePolicy, v.GroupPolicy, v.GroupOverrides = channelroute.DisplayRouting(
		v.ThreadMode, s.p.PrivatePolicy, s.p.GroupPolicy, s.p.GroupOverrides)
	return v
}

// Revision names this state of v's settings: an edit made against another one is refused.
func (s Settings) Revision(v channel.View) string {
	return channelroute.RevisionWithPolicy(v, s.p.RoutingVersion, s.p.Target, s.p.ThreadMode, s.p.ThreadIdleHours, s.p.Features,
		s.p.PrivatePolicy, s.p.GroupPolicy, s.p.GroupOverrides)
}

// TargetOverride says that v's messages do not go to its target, by its routing or by overrides, the transport's hints.
func (s Settings) TargetOverride(v channel.View, overrides map[string]*channel.TargetOverride) *channel.TargetOverride {
	return channelroute.TargetOverrideFor(v, s.p.ThreadMode, s.p.PrivatePolicy, s.p.GroupPolicy, s.p.GroupOverrides, overrides)
}

// MessageTarget is where channel id's next message goes when nobody routed it elsewhere, false when nobody set it. A
// channel used for the first time gets the usual features.
func (b *Book) MessageTarget(ctx context.Context, id string) (channel.Target, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(ctx)
	p := b.prefs[id]
	if p == nil {
		p = &prefs{}
		b.prefs[id] = p
	}
	if p.Features == nil {
		p.Features = maps.Clone(channel.DefaultFeatures)
	}
	if p.Target == nil {
		return channel.Target{}, false
	}
	return *p.Target, true
}

// WhileSettled runs change while no settings snapshot or write but its own can run: what it reads and what it has the
// transport do belong together. It never runs under the state's lock, so the transport's callbacks go on.
func (b *Book) WhileSettled(change func()) {
	b.routing.Lock()
	defer b.routing.Unlock()
	change()
}

// Change is what the app changes of a channel's settings. The zero Change changes nothing but the revision.
type Change struct {
	target         *channel.Target
	threadMode     *channel.ThreadMode
	idleHours      *int
	private        *channel.PrivatePolicy
	group          *channel.GroupPolicy
	groupOverrides *[]channel.GroupOverride
	features       map[string]bool
}

// NewChange changes the target and the switches of features, nil for unchanged.
func NewChange(target *channel.Target, features map[string]bool) Change {
	return Change{target: target, features: features}
}

// Threads is c that also changes how chats are split, nil for unchanged.
func (c Change) Threads(mode *channel.ThreadMode, idleHours *int) Change {
	c.threadMode, c.idleHours = mode, idleHours
	return c
}

// Policies is c that also changes who gets which conversation, nil for unchanged.
func (c Change) Policies(private *channel.PrivatePolicy, group *channel.GroupPolicy, overrides *[]channel.GroupOverride) Change {
	c.private, c.group, c.groupOverrides = private, group, overrides
	return c
}

// Update applies c to channel v and advances its revision; it runs inside WhileSettled. A transport whose settings live
// elsewhere (the Feishu bot) advances the revision alone.
func (b *Book) Update(ctx context.Context, v channel.View, c Change) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(ctx)
	p := b.prefsOfLocked(v.ID)
	if v.Source != channel.SourceBuiltin || v.Kind != channel.KindIM {
		if err := p.apply(v, c); err != nil {
			return err
		}
	}
	p.RoutingVersion++
	if err := b.savePrefsLocked(v.ID, p); err != nil {
		// A connection can drop after COMMIT. The next edit must check the stored version again.
		b.loaded = false
		return err
	}
	return nil
}

func (p *prefs) apply(v channel.View, c Change) error {
	if c.target != nil {
		t := *c.target
		t.Title = ""
		p.Target = &t
	}
	if c.idleHours != nil {
		p.ThreadIdleHours = *c.idleHours
	}
	if c.threadMode != nil || c.private != nil || c.group != nil || c.groupOverrides != nil {
		mode, private, group, overrides, err := channelroute.ApplyRoutingUpdate(v, c.threadMode, c.private, c.group, c.groupOverrides,
			p.ThreadMode, p.PrivatePolicy, p.GroupPolicy, p.GroupOverrides)
		if err != nil {
			return err
		}
		p.ThreadMode, p.PrivatePolicy, p.GroupPolicy, p.GroupOverrides = mode, private, group, overrides
	}
	if len(c.features) > 0 {
		if p.Features == nil {
			p.Features = maps.Clone(channel.DefaultFeatures)
		} else {
			p.Features = maps.Clone(p.Features)
		}
		maps.Copy(p.Features, c.features)
		if c.features[channel.FeatureAllAsks] {
			p.Features[channel.FeatureAsks] = true
		}
	}
	return nil
}

// Readable is nil once the settings can be read, so a change of the transport can be followed by theirs.
func (b *Book) Readable(ctx context.Context) error {
	if _, read := b.Settings(ctx, ""); !read {
		return channelpace.ErrStateUnread
	}
	return nil
}

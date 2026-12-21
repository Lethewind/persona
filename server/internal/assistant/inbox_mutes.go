package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Muting (docs/assistant/inbox.md "Muting", docs/extensions/connectors.md "Structured Inbox attributes"): the user mutes a repository, a chat or a sender from an
// item's menu; the inbox keeps the mute (settings "inbox_mutes", only it reads and writes them) and, the same for every source, files
// the open items it covers as done and the ones that come in later as soon as they do. What an item can be muted by (its `mutes`) is a
// connector's tags (InboxThing.Tags) or, for Feishu and mail, read off the item.

// inboxMutesKey is where the mutes are kept.
const inboxMutesKey = "inbox_mutes"

// MuteOption is one thing an item can be muted by: a tag (connector.TagRepo, TagChat, TagSender) and its value,
// with a name for people.
type MuteOption struct {
	Tag   string `json:"tag"`
	Value string `json:"value"`
	Name  string `json:"name"`
}

// InboxMute is a mute the user set: nothing of Source tagged Tag = Value stays in the inbox.
type InboxMute struct {
	ID                 string    `json:"id"`
	Source             string    `json:"source"`
	SourceName         string    `json:"source_name,omitempty"` // listed only
	Tag                string    `json:"tag"`
	Value              string    `json:"value"`
	Name               string    `json:"name"`
	CreatedByExtension string    `json:"created_by_extension,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
}

var mutableTags = []string{connector.TagRepo, connector.TagChat, connector.TagSender}

// mutesOf is what it can be muted by.
func mutesOf(it *InboxItem) []MuteOption {
	var connTags []connector.Tag
	if it.Connector != nil {
		connTags = it.Connector.Tags
	}
	var feed, senderID string
	var isGroup bool
	hasLark := it.Lark != nil && it.Doc == nil && it.Moment == nil
	if hasLark {
		feed, isGroup, senderID = it.Lark.FeedID, it.Lark.IsGroup, it.Lark.SenderID
	}
	var email, fromName string
	if it.Mail != nil {
		email, fromName = it.Mail.From.Email, it.Mail.From.Name
	}
	return inboxcontext.ExtractMuteOptions(mutableTags,
		it.Connector != nil, connTags,
		hasLark, feed, cmp.Or(it.Where, it.Title), isGroup, senderID, it.Sender,
		it.Mail != nil, email, fromName,
		func(tag, value, name string) MuteOption { return MuteOption{Tag: tag, Value: value, Name: name} },
		func(o MuteOption) string { return o.Tag })
}

// mutedBy is the mute that covers it, nil when none does. Extension-created mutes never cover AI-hidden items. Under b.mu.
func (b *inboxBook) mutedBy(it *InboxItem) *InboxMute {
	skipSender := it.Source == "larkcli" && it.Connector != nil && it.Connector.OwnerAssigned
	return inboxcontext.MatchMute(b.mutes, mutesOf(it), it.Source, skipSender,
		func(o MuteOption) (string, string) { return o.Tag, o.Value },
		func(m *InboxMute) (string, string, string, string) {
			return m.Source, m.Tag, m.Value, m.CreatedByExtension
		},
		func() bool { return inboxExtRuleAllowsLocked(b, it) })
}

// applyMutes files the open items the mutes cover as done (read), saying which mute; under b.mu. The writes are
// settled (inbox_rollback.go): a filing whose row fails reopens the item, and the next round files it again.
func (b *inboxBook) applyMutes(now time.Time, only map[string]bool) []*inboxWrite {
	if len(b.mutes) == 0 {
		return nil
	}
	var changed []*inboxWrite
	for _, it := range b.items {
		if only != nil && !only[it.ID] {
			continue
		}
		if !it.open() {
			continue
		}
		if m := b.mutedBy(it); m != nil {
			w := beginWrite(it)
			b.fileMuted(it, now, m.Name)
			b.settle(w)
			changed = append(changed, w)
		}
	}
	return changed
}

// fileMuted keeps done_by=read for compatibility, but records the mute as the cause. Under b.mu.
func (b *inboxBook) fileMuted(it *InboxItem, at time.Time, name string) {
	it.done(at, "read")
	b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: at.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain.done_muted"), By: DoneByMuted})
	it.Reason = b.mutedReason(name)
}

func itemsOf(ws []*inboxWrite) []*InboxItem {
	out := make([]*InboxItem, len(ws))
	for i, w := range ws {
		out[i] = w.it
	}
	return out
}

// loadInboxMutes reads the mutes kept, joining any added before; false when the database could not be read.
func (s *Service) loadInboxMutes(ctx context.Context) bool {
	st := s.store()
	if st == nil {
		return true
	}
	b := &s.inbox
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	var kept []InboxMute
	if _, err := st.Setting(ctx, inboxMutesKey, &kept); err != nil {
		s.logf("inbox: mutes: %v", err)
		return false
	}
	b.mu.Lock()
	for _, m := range b.mutes {
		if !slices.ContainsFunc(kept, func(k InboxMute) bool { return k.Source == m.Source && k.Tag == m.Tag && k.Value == m.Value }) {
			kept = append(kept, m)
		}
	}
	b.mutes = kept
	b.mu.Unlock()
	return true
}

// putMutes keeps the given mutes snapshot; the caller holds mutesMu. A nil store means mutes are memory-only.
func (s *Service) putMutes(ctx context.Context, mutes []InboxMute) error {
	st := s.store()
	if st == nil {
		return nil
	}
	return st.PutSetting(ctx, inboxMutesKey, mutes)
}

// addMute adds a mute (the same one twice is one) and files what it covers; it returns the mute and how many
// items it filed.
func (s *Service) addMute(ctx context.Context, m InboxMute) (InboxMute, int, error) {
	b := &s.inbox
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next, m, persist := inboxcontext.UpsertMute(b.mutes, m,
		func(a, b InboxMute) bool { return a.Source == b.Source && a.Tag == b.Tag && a.Value == b.Value },
		func(x InboxMute) string { return x.CreatedByExtension },
		func(x *InboxMute) { x.CreatedByExtension = "" },
		func(x *InboxMute) {
			if x.ID == "" {
				x.ID = fmt.Sprintf("m%d", time.Now().UnixNano())
			}
			if x.CreatedAt.IsZero() {
				x.CreatedAt = time.Now().UTC()
			}
		})
	b.mu.Unlock()
	if persist {
		if err := s.putMutes(ctx, next); err != nil {
			return m, 0, err
		}
		b.mu.Lock()
		b.mutes = next
		b.mu.Unlock()
	}
	syncExtRuleVis(ctx, s)
	b.mu.Lock()
	changed := b.applyMutes(time.Now(), inboxVisibleOnlyLocked(b, ctx))
	b.mu.Unlock()
	// The mute stays kept; only the items whose rows failed reopen, so the answer is an error and a retry (the same
	// mute, idempotent) files them again.
	if failed := s.saveWrites(ctx, changed, "its filing by a mute"); len(failed) > 0 {
		return m, 0, errInboxNotPersisted
	}
	return m, len(changed), nil
}

// removeMutes takes the mutes drop says yes to away; what they covered stays done. The mutes stay live until the
// removal is persisted (a failed removal changes nothing); unmuting never reopens what a mute filed anyway.
func (s *Service) removeMutes(ctx context.Context, drop func(InboxMute) bool) error {
	b := &s.inbox
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next := slices.DeleteFunc(slices.Clone(b.mutes), drop)
	removed := len(next) != len(b.mutes)
	b.mu.Unlock()
	// Persist the smaller set first: on failure the mutes in memory stay, so a retry removes them cleanly.
	if !removed {
		return nil
	}
	if err := s.putMutes(ctx, next); err != nil {
		return err
	}
	b.mu.Lock()
	b.mutes = next
	b.mu.Unlock()
	return nil
}

// ---- a source's muted repositories ----
//
// GitHub's settings page (and older apps) keep muted repositories in its options ("muted_repos"). They are the
// mutes of source github, tag repo: the hub lists them in its options from here, sets them through here, and moves
// the ones kept in its options before over once (InboxRepoMutes).

// repoMute is the mute of a source's repository.
func repoMute(source, repo string) InboxMute {
	return InboxMute{Source: source, Tag: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}
}

// InboxRepoMutes is inbox.repo_mutes: the source's muted repositories, after making p.Repos its repository mutes (the
// others unmuted) or adding them (p.Add) when p.Set.
func (s *Service) InboxRepoMutes(ctx context.Context, p assistantwire.InboxRepoMutes) ([]string, error) {
	if err := s.inboxReady(ctx); err != nil { // the mutes kept are not known: neither listed nor set
		return nil, err
	}
	if p.Set {
		keep, err := inboxcontext.ParseRepoMutes(p.Repos)
		if err != nil {
			return nil, err
		}
		if !p.Add {
			if err := s.removeMutes(ctx, func(m InboxMute) bool { return m.Source == p.Source && m.Tag == connector.TagRepo && !keep[m.Value] }); err != nil {
				return nil, err
			}
		}
		for _, r := range p.Repos {
			if _, _, err := s.addMute(ctx, repoMute(p.Source, r)); err != nil {
				return nil, err
			}
		}
	}
	repos := []string{}
	for _, m := range s.listedMutes() {
		if m.Source == p.Source && m.Tag == connector.TagRepo {
			repos = append(repos, m.Name)
		}
	}
	return repos, nil
}

// listedMutes are the mutes with their source's name.
func (s *Service) listedMutes() []InboxMute {
	b := &s.inbox
	b.mu.Lock()
	mutes := slices.Clone(b.mutes)
	b.mu.Unlock()
	for i := range mutes {
		mutes[i].SourceName = b.sourceName(mutes[i].Source)
	}
	return mutes
}

// InboxSourceMutes is inbox.mutes: the mutes as GET /api/v1/inbox/mutes lists them, only source's when it is set.
func (s *Service) InboxSourceMutes(ctx context.Context, source string) ([]assistantwire.InboxMute, error) {
	if err := s.inboxReady(ctx); err != nil { // the mutes kept are not known
		return nil, err
	}
	out := []assistantwire.InboxMute{}
	for _, m := range s.listedMutes() {
		if source == "" || m.Source == source {
			out = append(out, assistantwire.InboxMute{ID: m.ID, Source: m.Source, SourceName: m.SourceName, Tag: m.Tag,
				Value: m.Value, Name: m.Name, CreatedAt: m.CreatedAt})
		}
	}
	return out, nil
}

// InboxUnmute is inbox.unmute: the mute goes, as DELETE /api/v1/inbox/mutes/{id}; what it filed stays done.
func (s *Service) InboxUnmute(ctx context.Context, id string) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	return s.removeMutes(ctx, func(m InboxMute) bool { return m.ID == id })
}

var errNoMuteOption = i18n.ErrEnglish("inbox-errors.cannot_mute")

func inboxItemMuteOpt(b *inboxBook, itemID, tag string) (string, MuteOption, bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[itemID]
	if !ok {
		return "", MuteOption{}, false, false
	}
	opt, has := inboxcontext.FindMuteOption(mutesOf(it), tag, func(o MuteOption) string { return o.Tag })
	return it.Source, opt, true, has
}

func (s *Service) inboxMuteRoutes() {
	s.handle("GET /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(inboxVisGate(s), w, r, "mutes", s.listedMutes, &s.inbox.mu, s.inbox.visibleGroupChatsLocked,
			func(m *InboxMute) (string, string, string) { return m.Source, m.Tag, m.Value },
			func(m *InboxMute) *string { return &m.CreatedByExtension })
	})
	// Mute what an item has under a tag ({"item_id", "tag"}): the value is read off the item.
	s.handle("POST /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		type muteIn struct {
			ItemID string `json:"item_id"`
			Tag    string `json:"tag"`
		}
		inboxcontext.ServeInboxItemRule(inboxVisGate(s), w, r,
			func(in muteIn) string { return in.ItemID }, nil,
			func(in muteIn) (string, MuteOption, bool, bool) { return inboxItemMuteOpt(&s.inbox, in.ItemID, in.Tag) },
			func(opt MuteOption) string { return opt.Tag }, errNoMuteOption,
			func(ctx context.Context, _ muteIn, src string, opt MuteOption) (any, error) {
				m, settled, err := s.addMute(ctx, InboxMute{Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
				if err != nil {
					return nil, err
				}
				m.SourceName, m.CreatedByExtension = s.inbox.sourceName(m.Source), inboxcontext.ShownCreator(ctx, m.CreatedByExtension)
				return map[string]any{"mute": m, "settled": settled}, nil
			})
	})
	s.handle("DELETE /api/v1/inbox/mutes/{id}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleDelete(inboxVisGate(s), w, r,
			func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
				return s.removeMutes(ctx, func(m InboxMute) bool {
					return m.ID == id && (!ext || inboxRuleVisibleLocked(&s.inbox, m.Source, m.Tag, m.Value, visCfg, allowed))
				})
			})
	})
}

package knowledge

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A connector's program writes a feed's public posts into the knowledge base's post archive (moments/ in the data
// dir, the name it had when the hub's own crawler was the only writer) and reads which posts' comments to read again:
// connector.KnowledgeBase, docs/assistant/knowledge.md "Pipeline", External posts. The program calls the hub; the hub checks the connector may
// write now ("Send to knowledge base") and passes the call on with the connector's names (kb.posts_*, kb.archived_chats). The archive
// is the knowledge base's to keep: the index, pruning past the text retention, and finding each project's posts
// (kb.LinkMoments) stay here whoever writes the posts.

var errKBNone = i18n.Err("assistant-kb_posts.none")

// kbPostsEngine is the knowledge base for a connector's write call (the posts archive and the pushed items):
// kb_unavailable while it is not open: the program reads the same again next round.
func (c *Component) kbPostsEngine(ctx context.Context) (*kb.Engine, error) {
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	e, err := c.Get(ctx)
	if errors.Is(err, ErrKBOff) {
		return nil, errKBNone
	}
	return e, kbError(err)
}

func (s *Component) PutPosts(ctx context.Context, p assistantwire.KBPosts) ([]string, error) {
	s.kb.postWrites.Lock()
	defer s.kb.postWrites.Unlock()
	e, err := s.kbPostsEngine(ctx)
	if err != nil {
		return nil, err
	}
	out, err := e.Store.PutMomentBatch(ctx, p)
	if len(out) > 0 {
		s.kb.postsDirty.Store(true)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PutItems stores a connector's pushed document/meeting/event batch through the single kb.Engine.IngestItems core
// the items.list pull uses (docs/assistant/knowledge.md "Pipeline"). The extmgr has already bound
// p.Connector to the calling connector and run the enabled/feed/read-only gates; here the component checks it may
// write and holds itemWrites for the whole ingestion, so it serializes against the pull lane's ingestion phase and
// Forget's item deletion (lock order sourceWrites → postWrites → itemWrites in Forget).
func (s *Component) PutItems(ctx context.Context, p assistantwire.KBItemsPutParams) (assistantwire.KBItemsPutResult, error) {
	if len(p.Items) > connector.ItemsPerPut {
		return assistantwire.KBItemsPutResult{}, errors.New("too many items in one call")
	}
	for _, w := range p.Items {
		if w.BodyState != "" && !kbwire.ValidBodyState(w.BodyState) || w.BodyBytes < 0 || w.BodyState == kbwire.BodyComplete && w.Content == "" {
			return assistantwire.KBItemsPutResult{}, kbInvalidParams(assistantwire.MethodKBItemsPut, "invalid body_state, body_bytes, or missing complete content")
		}
	}
	s.kb.itemWrites.Lock()
	defer s.kb.itemWrites.Unlock()
	e, err := s.kbPostsEngine(ctx)
	if err != nil {
		return assistantwire.KBItemsPutResult{}, err
	}
	res, err := e.IngestItems(ctx, p.Connector, p.Items)
	if err != nil {
		return assistantwire.KBItemsPutResult{}, kbError(err)
	}
	return assistantwire.KBItemsPutResult{Written: res.Written, Updated: res.Updated, Skipped: res.Skipped}, nil
}

func (s *Component) kbPutComments(ctx context.Context, p assistantwire.KBPosts) error {
	s.kb.postWrites.Lock()
	defer s.kb.postWrites.Unlock()
	e, err := s.kbPostsEngine(ctx)
	if err != nil {
		return err
	}
	if err := e.Store.PutMomentComments(p); err != nil {
		return err
	}
	s.kb.postsDirty.Store(true)
	return nil
}

func (c *Component) kbPendingPosts(ctx context.Context, p assistantwire.KBPosts) ([]connector.PendingPost, error) {
	e, err := c.kbPostsEngine(ctx)
	if err != nil {
		return nil, err
	}
	return e.Store.PendingMomentPosts(p.Connector, p.Limit, time.Now().Add(-kbTextRetention(e))), nil

}

func (s *Component) kbArchivedChats(ctx context.Context, p assistantwire.KBPosts) ([]connector.ArchivedChat, error) {
	e, err := s.kbPostsEngine(ctx)
	if err != nil {
		return nil, err
	}
	source := p.Source
	if source == "" {
		source = p.Connector
	}
	if source != p.Connector && !slices.Contains(p.Sources, source) {
		return nil, errors.New("not one of the connector's names: " + source)
	}
	out := []connector.ArchivedChat{}
	for _, c := range e.Store.Chats() {
		if c.Source == source {
			out = append(out, connector.ArchivedChat{ID: c.SourceID, Name: c.Name, Cursor: c.Cursor, LastAt: c.LastAt, Messages: c.Messages})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// PostsUpkeep rewrites the post archive's index after posts came in, and prunes it past the text retention once
// a day (kbLoop; the hub's own crawler did both itself).
func (c *Component) PostsUpkeep(e *kb.Engine, daily bool) {
	c.kb.postWrites.Lock()
	defer c.kb.postWrites.Unlock()
	if daily {
		if n := e.Store.PruneMoments(time.Now().Add(-kbTextRetention(e))); n > 0 {
			c.host.Logf("kb: pruned %d post(s) past the text retention", n)
			c.kb.postsDirty.Store(true)
		}
	}
	if c.kb.postsDirty.Swap(false) {
		if _, err := e.Store.WriteMomentIndex(); err != nil {
			c.kb.postsDirty.Store(true)
			c.host.Logf("kb: posts index: %v", err)
		}
	}
}

func ClipBytes(s string, n int) string { return textfmt.CutBytes(s, n) }

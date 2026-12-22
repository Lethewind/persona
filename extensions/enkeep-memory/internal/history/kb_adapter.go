package history

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
)

// KBSourceAdapter adapts the curator's kbsrc.Source (the extension's six kb.* RPC surface
// over the Hub connection, or the synthetic Fixture in tests/dry runs) to the history
// package's clean KBReader interface. The discovery layer depends only on KBReader, so it
// stays testable with an in-memory fake and never imports the Hub SDK wire types directly.
type KBSourceAdapter struct {
	Src kbsrc.Source
}

// NewKBSourceAdapter wraps a kbsrc.Source.
func NewKBSourceAdapter(src kbsrc.Source) *KBSourceAdapter {
	return &KBSourceAdapter{Src: src}
}

// ListChats performs one logical chats listing. kbsrc.Hub.List pages with limit 200 until
// the cursor is exhausted; the adapter maps the wire entries to history DTOs.
func (a *KBSourceAdapter) ListChats(ctx context.Context) ([]KBChat, error) {
	entries, err := a.Src.List(ctx, "chats")
	if err != nil {
		return nil, err
	}
	out := make([]KBChat, 0, len(entries))
	for _, e := range entries {
		out = append(out, KBChat{ID: e.ID, Source: e.Source, Updated: e.Updated})
	}
	return out, nil
}

// GetChatMeta reads one chat detail and decodes the meta.json fields the lane needs. The
// cumulative message count is not part of kbsrc.Meta, so it is decoded from the raw meta
// JSON alongside the shared DecodeMeta projection (source/last_at).
func (a *KBSourceAdapter) GetChatMeta(ctx context.Context, chatID string) (KBMeta, error) {
	detail, err := a.Src.Get(ctx, "chats", chatID)
	if err != nil {
		if errors.Is(err, kbsrc.ErrNotFound) {
			return KBMeta{}, ErrKBChatNotFound
		}
		return KBMeta{}, err
	}
	meta := kbsrc.DecodeMeta(detail)
	var counts struct {
		Messages int64 `json:"messages"`
	}
	_ = json.Unmarshal(detail.Meta, &counts)
	id := meta.ID
	if id == "" {
		id = detail.ID
	}
	return KBMeta{
		ID:       id,
		Name:     meta.Name,
		Source:   meta.Source,
		Messages: counts.Messages,
		LastAt:   meta.LastAt,
	}, nil
}

// ReadDay reads one day and maps the wire messages/prev chain to history DTOs.
func (a *KBSourceAdapter) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	result, err := a.Src.Day(ctx, chatID, day)
	if err != nil {
		if errors.Is(err, kbsrc.ErrNotFound) {
			return KBDay{}, ErrDayNotFound
		}
		return KBDay{}, err
	}
	messages := make([]KBMessage, 0, len(result.Messages))
	for _, m := range result.Messages {
		messages = append(messages, KBMessage{N: m.N, Text: m.Text})
	}
	return KBDay{Day: result.Day, Prev: result.Prev, Next: result.Next, Messages: messages}, nil
}

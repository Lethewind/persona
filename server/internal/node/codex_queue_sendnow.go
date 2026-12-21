package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

type codexQueueListPage struct {
	Data       []codexqueue.Entry `json:"data"`
	NextCursor string             `json:"nextCursor"`
}

const codexQueueMaxPages = 32

// sendCodexQueuedNow delivers one queued Codex follow-up. The steering,
// paused-start and removal-uncertainty state machine lives in the engine Driver.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	return n.cdxDriver().SendCodexQueuedNow(ctx, id)
}

// codexQueueList pages one queue listing through a live remote. It remains the
// node-side snapshot reader the wire-cache refresh uses.
func codexQueueList(ctx context.Context, c *codexRemote, threadID, cursor string) (codexQueueListPage, error) {
	params := map[string]any{"threadId": threadID}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var page codexQueueListPage
	err := c.wire.call(ctx, "thread/queue/list", params, &page)
	return page, err
}

func codexQueueListAll(ctx context.Context, c *codexRemote, threadID string) ([]codexqueue.Entry, error) {
	var all []codexqueue.Entry
	cursor := ""
	for range codexQueueMaxPages {
		page, err := codexQueueList(ctx, c, threadID, cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return all, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.", nil)
}

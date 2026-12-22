package github

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
	"github.com/nwverse/persona-extensions/extensions/github/internal/kb"
)

// The knowledge base: the PRs and issues the user is involved in (involves:@me — author, assignee, mentioned,
// commented, review requested), never whole repositories. One chat per PR / issue. The checkpoint, whole-thread
// pagination, boundary scan and state rechecks are the connector core in internal/archive; this file adapts its
// batches to the extension's archive protocol.

// archiveCursor is the checkpoint the hub keeps verbatim. Its JSON stays compatible with the market package's
// original {"since":…,"threads":…} cursor; the newer fields are optional.
type archiveCursor = archive.ArchiveCursor

func encode(cur archiveCursor) string {
	b, _ := json.Marshal(cur)
	return string(b)
}

// Changes reads one account. The hub commits next only after ingesting every returned batch. A signed-out connector
// leaves the cursor untouched, so signing back in as another account cannot make the old account's checkpoint skip
// that account's threads.
func (c *Connector) Changes(ctx context.Context, cursor string, limit int) ([]connector.ChatBatch, string, bool, error) {
	st := c.Status(ctx)
	if st.Account == "" || c.archivePaused() {
		return nil, cursor, false, nil
	}
	request := archive.Request(func(ctx context.Context, method, path string, hdr http.Header, out any) (int, http.Header, error) {
		return c.request(ctx, method, path, hdr, nil, out)
	})
	reader := archive.NewArchive(request, c.ratesLow, c.searchQuotaLow, archive.ArchiveListPages, archive.ArchiveForget)
	page, next, more, err := reader.Changes(ctx, cursor, limit, st.Account)
	batches := make([]connector.ChatBatch, 0, len(page))
	for _, b := range page {
		chat := b.Chat
		out := connector.ChatBatch{Chat: kb.SourceChat{
			ID: string(chat.ID), Name: chat.Name, Kind: string(chat.Kind), UpdatedAt: chat.UpdatedAt,
			State: string(chat.State), StateAt: chat.StateAt, SourceURL: chat.SourceURL,
		}}
		for _, m := range b.Messages {
			line := kb.SourceMessage{ID: string(m.ID), SenderID: string(m.SenderID), SenderName: m.SenderName,
				Mine: m.Mine, Type: string(m.Type), Text: m.Text, At: m.At}
			if m.Type == ghwire.ArchiveText {
				line.SenderHandles = []kb.Handle{{Kind: kb.HandleGitHub, Value: line.SenderID}}
			}
			out.Messages = append(out.Messages, line)
		}
		batches = append(batches, out)
	}
	return batches, next, more, err
}

// archivePaused says whether GitHub named a rate-limit pause that should stop archive reads until it lifts.
func (c *Connector) archivePaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.pausedUntil.IsZero() && time.Now().Before(c.pausedUntil)
}

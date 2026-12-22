package db

import (
	"context"
	"time"
)

// ConversationOrigin is who opened an assistant conversation, as the manager notes it when it opens (settings
// assistant.origins, assistant/origins.go): its origin, what it opened from, and the opening extension, if any.
type ConversationOrigin struct {
	MachineID string    `json:"machine_id"`
	Origin    string    `json:"origin"`
	Ref       string    `json:"ref,omitempty"`
	Ext       string    `json:"ext,omitempty"`
	At        time.Time `json:"at"` // when it was noted: its start, or the backfill's
}

// ConversationOrigins are the assistant conversations' origins, by session id; none for a conversation not noted.
func (d *DB) ConversationOrigins(ctx context.Context) (map[string]ConversationOrigin, error) {
	var m map[string]ConversationOrigin
	if _, err := d.Setting(ctx, "assistant.origins", &m); err != nil {
		return nil, err
	}
	return m, nil
}

// ConversationItemBodies returns every indexed body of each item the conversation holds. Keeping all versions makes
// positional-id proof independent of row order: any different historical body leaves the match ambiguous. Empty input
// needs no query.
func (d *DB) ConversationItemBodies(ctx context.Context, machine, session string, items []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(items) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT item_id, body FROM assistant_search_items
		WHERE machine_id = $1 AND session_id = $2 AND item_id = ANY($3)`, machine, session, items)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item, body string
		if err := rows.Scan(&item, &body); err != nil {
			return nil, err
		}
		out[item] = append(out[item], body)
	}
	return out, rows.Err()
}

// GuestConversations are the assistant's guest conversations by session id, each with its kind (settings
// assistant.guests, assistant/guest.go): "" for one opened with guest tools to answer someone else (an extension's auto
// replies, or anyone's start with guest tools), else meeting, bot_handoff or bot_group. A guest other than a meeting's
// room is forgotten 30 days after it started, as the search index's retention forgets its lines.
func (d *DB) GuestConversations(ctx context.Context) (map[string]string, error) {
	var m map[string]struct {
		Kind string `json:"kind"`
	}
	if _, err := d.Setting(ctx, "assistant.guests", &m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for id, g := range m {
		out[id] = g.Kind
	}
	return out, nil
}

// SearchLastActivity is each conversation's latest message the chat search index holds, by session id: when a
// conversation was last active, for one no computer lists any more.
func (d *DB) SearchLastActivity(ctx context.Context) (map[string]time.Time, error) {
	rows, err := d.pool.Query(ctx, `SELECT session_id, max(ts) FROM assistant_search_items WHERE ts IS NOT NULL GROUP BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at.UTC()
	}
	return out, rows.Err()
}

// ConversationTitles are the assistant conversations' titles, by session id (settings assistant.titles,
// assistant/titles.go); none for a conversation without one.
func (d *DB) ConversationTitles(ctx context.Context) (map[string]string, error) {
	var m map[string]struct {
		Title string `json:"title"`
	}
	if _, err := d.Setting(ctx, "assistant.titles", &m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for id, t := range m {
		if t.Title != "" {
			out[id] = t.Title
		}
	}
	return out, nil
}

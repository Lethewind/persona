package feedwindow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// PendingLimit is the number of pending units (each a plan, active task, or standalone card) per page.
const PendingLimit = 100
const tailLimit = 500

// FeedItemOfRow maps a stored feed row explicitly; FeedItem has live-only fields that are not stored as columns.
func FeedItemOfRow(row db.FeedRow) assistantwire.FeedItem {
	return assistantwire.FeedItem{
		ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Ref: row.Ref, Body: row.Body,
	}
}

// FeedRowOfItem is the inverse for a live item that a review persists before broadcasting.
func FeedRowOfItem(item assistantwire.FeedItem) db.FeedRow {
	return db.FeedRow{
		ID: item.ID, Conversation: item.Conversation, At: item.At, Kind: item.Kind, Ref: item.Ref, Body: item.Body,
	}
}

type tailRequest struct {
	now   time.Time
	limit int
	lane  string
	token string
}

func parseTail(query url.Values, now time.Time) (tailRequest, error) {
	if query.Has("since") || query.Has("cursor") || query.Has("paginate") || query.Get("before_clear") == "1" {
		return tailRequest{}, ErrCursor
	}
	var request tailRequest
	for _, key := range []string{"tail", "older_cursor", "pending_cursor"} {
		if values, selected := query[key]; selected {
			if request.lane != "" || len(values) != 1 || values[0] == "" {
				return tailRequest{}, ErrCursor
			}
			request = tailRequest{now: now, lane: key, token: values[0]}
		}
	}
	if request.lane == "tail" {
		n, err := strconv.Atoi(request.token)
		if err != nil || n < 1 || n > tailLimit {
			return tailRequest{}, errors.New("tail must be an integer from 1 to 500")
		}
		request.limit = n
	}
	return request, nil
}

// Tail reports whether the request selected a tail read or one of its continuation lanes.
func (r Read) Tail() bool { return r.tail.lane != "" }

// TailContinuation reports whether the client already received a tail's conversation-wide snapshot.
func (r Read) TailContinuation() bool { return r.Tail() && r.tail.lane != "tail" }

type tailCursor struct {
	Version      int        `json:"version"`
	Lane         string     `json:"lane"`
	Conversation string     `json:"conversation"`
	ClearAt      *time.Time `json:"clear_at,omitempty"`
	Until        time.Time  `json:"until"`
	Limit        int        `json:"limit,omitempty"`
	At           time.Time  `json:"at,omitzero"`
	Kind         int        `json:"kind,omitempty"`
	ID           string     `json:"id"`
	Main         bool       `json:"main,omitempty"`
}

func (r tailRequest) position(conversation string, floor *time.Time, main bool) (tailCursor, error) {
	if r.lane == "tail" {
		if floor != nil && floor.After(r.now) {
			r.now = *floor
		}
		return tailCursor{Version: 2, Conversation: conversation, ClearAt: floor, Until: r.now, Limit: r.limit, Main: main}, nil
	}
	var c tailCursor
	if len(r.token) > 8192 {
		return c, ErrCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(r.token)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Version != 2 || c.Lane != r.lane || c.Conversation != conversation ||
		c.Main != main || !sameTime(c.ClearAt, floor) || c.Until.IsZero() || c.Until.After(r.now) ||
		floor != nil && c.Until.Before(*floor) || c.ID == "" {
		return tailCursor{}, ErrCursor
	}
	switch r.lane {
	case "older_cursor":
		if c.Limit < 1 || c.Limit > tailLimit || c.At.IsZero() || c.At.After(c.Until) || floor != nil && !c.At.After(*floor) {
			return tailCursor{}, ErrCursor
		}
	case "pending_cursor":
		if c.Kind < db.PendingFeedPlan || c.Kind > db.PendingFeedCard {
			return tailCursor{}, ErrCursor
		}
	}
	return c, nil
}

func (c tailCursor) encode(lane string) string {
	c.Lane = lane
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

type tailStore interface {
	FeedTail(context.Context, string, time.Time, time.Time, time.Time, string, int) ([]db.FeedRow, error)
	FeedPending(context.Context, string, time.Time, time.Time, bool, int, string, int) ([]db.PendingFeedUnit, error)
}

// TailPage carries inputs to the regular feed projection and remembers the lane for each item.
type TailPage struct {
	lane                    string
	timeline                map[string]bool
	items                   []assistantwire.FeedItem
	planIDs, openIDs, todos []string
	older, pending          string
	watermark               time.Time
}

// LoadTail reads a bounded timeline range, a page of pending units, or both on the first read.
func LoadTail(ctx context.Context, store any, conversation string, read Read, floor *time.Time, main bool) (TailPage, error) {
	c, err := read.tail.position(conversation, floor, main)
	if err != nil {
		return TailPage{}, err
	}
	st, ok := store.(tailStore)
	if !ok {
		return TailPage{}, errors.New("feed tail requires a compatible store")
	}
	p := TailPage{lane: read.tail.lane, timeline: make(map[string]bool)}
	var after time.Time
	if floor != nil {
		after = *floor
	}
	if p.lane != "pending_cursor" {
		rows, err := st.FeedTail(ctx, conversation, after, c.Until, c.At, c.ID, c.Limit+1)
		if err != nil {
			return TailPage{}, err
		}
		if len(rows) > c.Limit {
			rows = rows[:c.Limit]
			last := rows[len(rows)-1]
			next := c
			next.At, next.ID = last.At, last.ID
			p.older = next.encode("older_cursor")
		}
		slices.Reverse(rows)
		for _, row := range rows {
			p.items = append(p.items, FeedItemOfRow(row))
			p.timeline[row.ID] = true
		}
	}
	if p.IncludesPending() {
		units, err := st.FeedPending(ctx, conversation, after, c.Until, main, c.Kind, c.ID, PendingLimit+1)
		if err != nil {
			return TailPage{}, err
		}
		if len(units) > PendingLimit {
			units = units[:PendingLimit]
			last := units[len(units)-1]
			next := c
			next.Kind, next.ID = last.Kind, last.ID
			p.pending = next.encode("pending_cursor")
		}
		seen := make(map[string]bool)
		for _, unit := range units {
			if unit.Kind == db.PendingFeedPlan {
				p.openIDs = append(p.openIDs, unit.ID)
			}
			if unit.Kind == db.PendingFeedTask {
				p.todos = append(p.todos, unit.ID)
			}
			if unit.Conversation == conversation && unit.PlanID != "" {
				p.planIDs = append(p.planIDs, unit.PlanID)
			}
			for _, row := range unit.Items {
				if !p.timeline[row.ID] && !seen[row.ID] {
					p.items = append(p.items, FeedItemOfRow(row))
					seen[row.ID] = true
				}
			}
		}
		SortItems(p.items)
	}
	if p.lane == "tail" {
		p.watermark = c.Until
	}
	return p, nil
}

// Items supplies both lanes to the ordinary feed projection.
func (p TailPage) Items() []assistantwire.FeedItem { return p.items }

// PlanIDs identifies plans needed by pending items and task slots, including those without a plan feed item.
func (p TailPage) PlanIDs() []string { return p.planIDs }

// OpenPlanIDs identifies the pending plan units for the main conversation's Needs you snapshot.
func (p TailPage) OpenPlanIDs() []string { return p.openIDs }

// TodoIDs identifies the active task slots, including those without a task feed item.
func (p TailPage) TodoIDs() []string { return p.todos }

// IncludesPending reports whether this page carries pending units.
func (p TailPage) IncludesPending() bool { return p.lane == "tail" || p.lane == "pending_cursor" }

// AddFields splits projected items back into their lanes and writes the tail-only response fields.
func (p TailPage) AddFields(out map[string]any, items []assistantwire.FeedItem) {
	if p.lane == "" {
		return
	}
	timeline, pending := []assistantwire.FeedItem{}, []assistantwire.FeedItem{}
	for _, item := range items {
		if p.timeline[item.ID] {
			timeline = append(timeline, item)
		} else if item.Kind != "message" || Unanswered(item.Body) {
			pending = append(pending, item)
		}
	}
	out["items"] = timeline
	if p.lane != "pending_cursor" {
		out["older_cursor"] = p.older
	}
	if p.IncludesPending() {
		out["pending_items"], out["pending_cursor"] = pending, p.pending
	}
	if p.lane == "tail" {
		out["watermark"] = p.watermark
	}
	// Metadata is projected before this split. Keep only rows actually exposed in either lane; an answered message
	// can be omitted from both, and its id must not survive as a locatable entry the response does not contain.
	if raw, ok := out["timeline_entries"]; ok {
		entries, ok := raw.([]timelinewire.TimelineEntryMeta)
		if ok {
			visible := make(map[string]bool, len(timeline)+len(pending))
			for _, item := range timeline {
				visible[item.ID] = true
			}
			for _, item := range pending {
				visible[item.ID] = true
			}
			kept := make([]timelinewire.TimelineEntryMeta, 0, len(entries))
			for _, entry := range entries {
				if visible[string(entry.Anchor.ItemID)] {
					kept = append(kept, entry)
				}
			}
			out["timeline_entries"] = kept
		}
	}
}

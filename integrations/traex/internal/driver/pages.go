package driver

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// readSessionPage resolves a node-facing session id to its canonical rollout
// and slices the page. When un-flushed live items extend past the persisted
// rollout, they are deduplicated by stable identity, rebased sequentially
// above the disk tip, and accompanied by committedToSeq reporting the durable
// frontier so callers can replace the projection cleanly on flush.
func (d *Driver) readSessionPage(sid string, p traexstore.PageParams) (traexstore.Page, string, *int64, error) {
	threadID := d.identity.ResolveThread(sid)
	page, history, err := d.store.ReadPage(threadID, p)
	if err == nil {
		liveLog := d.liveLogSnapshot(sid, threadID, history)
		if len(liveLog) == 0 {
			return page, history, nil, nil
		}
		diskItems, _, partial, tailErr := d.store.Tail(threadID, 0, 1)
		if tailErr != nil && !partial {
			return page, history, nil, nil
		}
		merged, diskTip, appended := mergeDiskAndLive(diskItems, liveLog)
		if !appended {
			return traexstore.PageItems(diskItems, p), history, nil, nil
		}
		var committedToSeq *int64
		if p.BeforeSeq == 0 && p.ThroughSeq == 0 {
			c := diskTip
			committedToSeq = &c
		}
		return traexstore.PageItems(merged, p), history, committedToSeq, nil
	}
	if !errors.Is(err, traexstore.ErrSessionNotFound) {
		return traexstore.Page{}, "", nil, err
	}

	// No rollout backs this id: page the live log only when the driver tracks
	// the session (a fake/test app-server or a not-yet-flushed thread). A
	// completely unknown id stays not-found.
	st := d.resolveState(sid)
	if st == nil {
		st = d.resolveState(threadID)
	}
	if st == nil {
		return traexstore.Page{}, "", nil, traexstore.ErrSessionNotFound
	}
	d.mu.Lock()
	log := make([]runtimesdk.SessionItem, len(st.log))
	copy(log, st.log)
	d.mu.Unlock()
	var committedToSeq *int64
	if len(log) > 0 && p.BeforeSeq == 0 && p.ThroughSeq == 0 {
		zero := int64(0)
		committedToSeq = &zero
	}
	return traexstore.PageItems(log, p), "", committedToSeq, nil
}

func (d *Driver) liveLogSnapshot(sid, threadID, history string) []runtimesdk.SessionItem {
	st := d.resolveState(sid)
	if st == nil {
		st = d.resolveState(threadID)
	}
	if st == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if history != "" {
		if st.logHistory != "" && st.logHistory != history {
			// Source-generation rewrite (truncation, in-place rewrite, or
			// atomic replacement): discard pre-rewrite live items so they
			// cannot resurrect onto the new rollout generation.
			st.log = nil
			st.logHistory = history
			return nil
		}
		if st.logHistory == "" {
			st.logHistory = history
		}
	}
	if len(st.log) == 0 {
		return nil
	}
	log := make([]runtimesdk.SessionItem, len(st.log))
	copy(log, st.log)
	return log
}

func mergeDiskAndLive(disk, live []runtimesdk.SessionItem) ([]runtimesdk.SessionItem, int64, bool) {
	diskTip := int64(0)
	seenIDs := make(map[string]struct{}, len(disk))
	seenFPs := make(map[string]int, len(disk))
	for _, it := range disk {
		if it.Seq > diskTip {
			diskTip = it.Seq
		}
		if it.ID != "" {
			seenIDs[it.ID] = struct{}{}
		} else if key := itemKey(it); key != "" {
			seenFPs[key]++
		}
	}
	var tail []runtimesdk.SessionItem
	nextSeq := diskTip
	for _, it := range live {
		if it.ID != "" {
			if _, ok := seenIDs[it.ID]; ok {
				continue
			}
			seenIDs[it.ID] = struct{}{}
		} else if key := itemKey(it); key != "" {
			if seenFPs[key] > 0 {
				seenFPs[key]--
				continue
			}
		}
		nextSeq++
		it.Seq = nextSeq
		tail = append(tail, it)
	}
	if len(tail) == 0 {
		return disk, diskTip, false
	}
	merged := make([]runtimesdk.SessionItem, 0, len(disk)+len(tail))
	merged = append(merged, disk...)
	merged = append(merged, tail...)
	return merged, diskTip, true
}

// itemsResponse builds the canonical session.items result. The field set follows
// integrations/runtime-sdk/lib/items.js page(): range requests carry "more"
// plus from_seq/to_seq; after_seq catch-up carries from_seq equal to the
// requested cursor and has_more:false; backward windows carry has_more and the
// truthful window to_seq. more_after is emitted whenever newer items exist so
// callers can continue forward, and committed_to_seq reports the persisted
// frontier when a live projection extends past disk.
func itemsResponse(page traexstore.Page, history string, committedToSeq *int64, p itemsParams) map[string]any {
	resp := map[string]any{
		"items":      page.Items,
		"to_seq":     page.ToSeq,
		"has_more":   page.HasMore,
		"more_after": page.MoreAfter,
	}
	if history != "" {
		resp["history"] = history
	}
	if committedToSeq != nil && p.BeforeSeq == 0 && p.ThroughSeq == 0 {
		resp["committed_to_seq"] = *committedToSeq
	}
	switch {
	case p.ThroughSeq > 0:
		resp["more"] = page.More
		resp["from_seq"] = page.FromSeq
	case p.AfterSeq != nil:
		// Echo the requested cursor, including explicit 0, so callers can
		// distinguish the oldest-page request from a backward default.
		resp["from_seq"] = *p.AfterSeq
	}
	return resp
}

// historyCursor is the opaque keyset token for sessions.history pagination. It
// encodes the last emitted row's (updated time, session id); ordering is
// updated_at descending with session_id ascending.
type historyCursor struct {
	T string `json:"t"`
	I string `json:"i"`
}

func encodeHistoryCursor(updated time.Time, id string) string {
	raw, _ := json.Marshal(historyCursor{T: updated.UTC().Format(time.RFC3339Nano), I: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeHistoryCursor(token string) (time.Time, string, bool) {
	if token == "" {
		return time.Time{}, "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		// Some clients may send standard base64 with padding.
		if raw, err = base64.StdEncoding.DecodeString(token); err != nil {
			return time.Time{}, "", false
		}
	}
	var c historyCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.T == "" {
		return time.Time{}, "", false
	}
	t, err := time.Parse(time.RFC3339Nano, c.T)
	if err != nil {
		return time.Time{}, "", false
	}
	return t, c.I, true
}

// rowTime returns the active time used for history ordering/windowing. The row
// carries UpdatedAt; malformed/empty values fall back to StartedAt.
func rowTime(row runtimesdk.SessionRow) time.Time {
	for _, s := range []string{row.UpdatedAt, row.StartedAt} {
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

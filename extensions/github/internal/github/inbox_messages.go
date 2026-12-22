package github

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sort"
	"strings"
	"time"
)

const messageLastPrefix = "gh-message:"

type messageHead struct {
	At  time.Time `json:"at"`
	IDs []string  `json:"ids"`
}

type inboxMessageRecord struct {
	Last string    `json:"last"`
	Seen time.Time `json:"seen"`
}

// Keep the IDs at the newest message time, including deleted ones. IDs belong to their API's namespace;
// neither same-second messages nor deleting the newest message can be represented by a timestamp alone.
func newestMessageLast(messages []move, previous string) (last, newestID string) {
	var head messageHead
	if strings.HasPrefix(previous, messageLastPrefix) {
		_ = json.Unmarshal([]byte(strings.TrimPrefix(previous, messageLastPrefix)), &head)
	}
	known := make(map[string]bool, len(head.IDs))
	for _, id := range head.IDs {
		known[id] = true
	}
	for _, message := range messages {
		if message.at.IsZero() || message.at.Before(head.At) {
			continue
		}
		if message.at.After(head.At) {
			head.At, known = message.at, map[string]bool{}
		}
		if !known[message.id] {
			newestID = message.id
		}
		known[message.id] = true
	}
	if head.At.IsZero() {
		return "", ""
	}
	head.IDs = make([]string, 0, len(known))
	for id := range known {
		head.IDs = append(head.IDs, id)
	}
	sort.Strings(head.IDs)
	raw, _ := json.Marshal(head)
	return messageLastPrefix + string(raw), newestID
}

func messageRecordKey(thread, account string) string {
	return strings.ToLower(account) + "/" + thread
}

func (c *Connector) previousMessageLast(ctx context.Context, thread, account string) string {
	key := messageRecordKey(thread, account)
	if c.dataDir != "" {
		c.saving.Lock()
		defer c.saving.Unlock()
		c.mu.Lock()
		login, id, legacy := c.status.Account, c.accountID, c.dev.InboxMessages
		c.mu.Unlock()
		scope := c.accountScope(login, id)
		if scope == "" || !strings.EqualFold(account, login) {
			return ""
		}
		if records := c.loadDataMessageCursors(scope); records != nil {
			return records[thread].Last
		}
		// A failed migration write leaves the legacy cursors available for the next attempt.
		return legacy[key].Last
	}
	c.inbox.mu.Lock()
	record, ok := c.inbox.messages[key]
	c.inbox.mu.Unlock()
	if ok {
		return record.Last
	}
	return c.deviceState(ctx).InboxMessages[key].Last
}

type messageCursorUpdate struct {
	last       string
	notifiedAt time.Time
}

// Save the round's cursors before publishing their items or consuming their notifications.
func (c *Connector) saveMessageCursors(ctx context.Context, account string, updates map[string]messageCursorUpdate, now time.Time, gen uint64) error {
	if len(updates) == 0 {
		return nil
	}
	c.saving.Lock()
	defer c.saving.Unlock()
	if c.dataDir != "" {
		return c.saveDataMessageCursors(updates, now, gen)
	}
	d := c.loadDevice(ctx)
	c.mu.Lock()
	current, configured, loaded := c.authGen == gen, c.secrets != nil, c.devLoaded
	c.mu.Unlock()
	if !current {
		return nil
	}
	legacyUpdates := make(map[string]messageCursorUpdate, len(updates))
	for thread, update := range updates {
		legacyUpdates[messageRecordKey(thread, account)] = update
	}
	if !configured {
		c.inbox.mu.Lock()
		c.inbox.messages = updateMessageCursors(c.inbox.messages, legacyUpdates, now)
		c.inbox.mu.Unlock()
		return nil
	}
	if !loaded {
		return errors.New("the GitHub message cursor store could not be read")
	}
	d.InboxMessages = updateMessageCursors(maps.Clone(d.InboxMessages), legacyUpdates, now)
	return c.saveDeviceState(ctx, d)
}

func updateMessageCursors(records map[string]inboxMessageRecord, updates map[string]messageCursorUpdate, now time.Time) map[string]inboxMessageRecord {
	if records == nil {
		records = make(map[string]inboxMessageRecord, len(updates))
	}
	for key, update := range updates {
		old := records[key]
		age := now.Sub(old.Seen)
		// Keep Seen on replay. A newer notification can refresh it daily, and a cursor needed by this
		// round must survive the retention pass even if it has been idle for more than eight days.
		if old.Last == update.last && age <= forgetAfter && (age < 24*time.Hour || !update.notifiedAt.After(old.Seen)) {
			continue
		}
		records[key] = inboxMessageRecord{Last: update.last, Seen: now}
	}
	for key, old := range records {
		if now.Sub(old.Seen) > forgetAfter {
			delete(records, key)
		}
	}
	return records
}

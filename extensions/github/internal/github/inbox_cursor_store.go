package github

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const messageCursorFile = "message-cursors.json"
const messageCursorFileVersion = 1

type messageCursorSnapshot struct {
	Version int                           `json:"version"`
	Scope   string                        `json:"scope"`
	Records map[string]inboxMessageRecord `json:"records"` // by thread within the account
}

// Load once per account. A missing, unreadable, or incompatible file starts empty.
// All cursor file operations run under saving.
func (c *Connector) loadDataMessageCursors(scope string) map[string]inboxMessageRecord {
	if c.cursors.Scope != scope {
		c.cursors = messageCursorSnapshot{Scope: scope}
		raw, err := os.ReadFile(filepath.Join(c.dataDir, messageCursorFile))
		if err == nil {
			var saved messageCursorSnapshot
			if json.Unmarshal(raw, &saved) == nil && saved.Version == messageCursorFileVersion && saved.Scope == scope {
				c.cursors = saved
			}
		}
	}
	return c.cursors.Records
}

func (c *Connector) writeDataMessageCursors(scope string, records map[string]inboxMessageRecord) error {
	saved := messageCursorSnapshot{Version: messageCursorFileVersion, Scope: scope, Records: records}
	if err := writeDataJSON(filepath.Join(c.dataDir, messageCursorFile), saved); err != nil {
		return err
	}
	c.cursors = saved
	return nil
}

func legacyMessageCursors(d deviceLogin, login string) map[string]inboxMessageRecord {
	prefix := messageRecordKey("", login)
	records := map[string]inboxMessageRecord{}
	for key, record := range d.InboxMessages {
		if thread, ok := strings.CutPrefix(key, prefix); ok {
			records[thread] = record
		}
	}
	return records
}

// Migrate after verifying the account and before making it available to polling.
// A valid file for the same account is authoritative after an interrupted
// migration. Keep the old secret until the matching cursors have been written.
func (c *Connector) migrateMessageCursors(ctx context.Context, login string, id int64, gen uint64) {
	scope := c.accountScope(login, id)
	if scope == "" || c.authGeneration() != gen {
		return
	}
	d := c.loadDevice(ctx)
	if len(d.InboxMessages) == 0 || c.authGeneration() != gen {
		return
	}
	if c.loadDataMessageCursors(scope) == nil {
		records := legacyMessageCursors(d, login)
		if len(records) != 0 && c.writeDataMessageCursors(scope, records) != nil {
			return
		}
	}
	if c.authGeneration() == gen {
		d.InboxMessages = nil
		_ = c.saveDeviceState(ctx, d)
	}
}

func (c *Connector) saveDataMessageCursors(updates map[string]messageCursorUpdate, now time.Time, gen uint64) error {
	c.mu.Lock()
	login, id, d, current := c.status.Account, c.accountID, c.dev, c.authGen == gen
	c.mu.Unlock()
	if !current {
		return nil
	}
	scope := c.accountScope(login, id)
	if scope == "" {
		return errors.New("the GitHub account for message cursors is unverified")
	}
	saved := c.loadDataMessageCursors(scope)
	next := maps.Clone(saved)
	if saved == nil && len(d.InboxMessages) != 0 {
		// A poll can recover a failed migration write. The next account check
		// can then remove the legacy records without rewriting the file.
		next = legacyMessageCursors(d, login)
	}
	next = updateMessageCursors(next, updates, now)
	if maps.Equal(saved, next) {
		return nil
	}
	return c.writeDataMessageCursors(scope, next)
}

func (c *Connector) removeDataMessageCursors() error {
	if c.dataDir == "" {
		return nil
	}
	c.cursors = messageCursorSnapshot{}
	err := os.Remove(filepath.Join(c.dataDir, messageCursorFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

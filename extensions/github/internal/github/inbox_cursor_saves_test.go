package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Exercise a single cursor through the same batch save as a poll.
func (c *Connector) rememberMessageLast(ctx context.Context, thread, account, last string) error {
	now := time.Now().UTC()
	return c.saveMessageCursors(ctx, account, map[string]messageCursorUpdate{
		thread: {last: last, notifiedAt: now},
	}, now, c.authGeneration())
}

func cursorSaveFixture(t *testing.T) (*fakeNotifications, *Connector) {
	t.Helper()
	f, c := newestMessageFixture(t)
	f.mu.Lock()
	f.prs[api7] = `{"title":"Synthetic issue","state":"open","comments":1}`
	f.comments["/repos/example-org/example-repo/issues/12/comments"] =
		`[{"id":101,"user":{"login":"alex"},"created_at":"` + t1 + `"}]`
	f.comments[api7+"/comments"] = `[{"id":102,"user":{"login":"blair"},"created_at":"` + t1 + `"}]`
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t1) + "," +
		note("2", "author", "Issue", "https://api.github.com"+api7, t1) + "]"
	f.mu.Unlock()
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	return f, c
}

func TestPollBatchesMessageCursorSaves(t *testing.T) {
	_, c := cursorSaveFixture(t)
	store := &memSecrets{beforeSave: func() {
		if got := things(t, c); len(got) != 0 {
			t.Errorf("items visible during cursor save: %+v", got)
		}
	}}
	c.UseSecrets(store)
	if _, moved, err := c.poll(context.Background()); err != nil || !moved || store.saves != 1 {
		t.Fatalf("poll: moved=%t, saves=%d, err=%v, want a change and one save", moved, store.saves, err)
	}
	got := things(t, c)
	var saved deviceLogin
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(saved.InboxMessages) != 2 {
		t.Fatalf("published %d items and saved %d cursors, want two of each", len(got), len(saved.InboxMessages))
	}
	for thread, thing := range got {
		if saved.InboxMessages[messageRecordKey(thread, "me")].Last != thing.Last || thing.Last == "" {
			t.Fatalf("saved cursor does not match the published item for %s", thread)
		}
	}
}

func TestPollUnchangedMessageCursorsSkipSave(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &memSecrets{}
	c.UseSecrets(store)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := c.poll(ctx); err != nil || moved || store.saves != 1 {
		t.Fatalf("unchanged poll: moved=%t, saves=%d, err=%v", moved, store.saves, err)
	}
	// A notification can move without a new message, exercising the save comparison beyond the seen cache.
	replaceNewestMessageData(t, f, c, func() {
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	if got := things(t, c)[newestMessageThread]; !got.At.After(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)) || store.saves != 1 {
		t.Fatalf("updated notification: at=%v, saves=%d, want an updated item with no additional save", got.At, store.saves)
	}
}

func TestPollReplayedMessageCursorsSkipSaveAfterRestart(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &memSecrets{}
	c.UseSecrets(store)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}

	restarted := f.server(t)
	restarted.UseSecrets(store)
	restarted.now = func() time.Time { return c.now().Add(48 * time.Hour) }
	if _, moved, err := restarted.poll(ctx); err != nil || !moved || store.saves != 1 {
		t.Fatalf("first poll after restart: moved=%t, saves=%d, err=%v, want no additional save", moved, store.saves, err)
	}
	if got := things(t, restarted); len(got) != 2 {
		t.Fatalf("restart did not reconstruct both items: %+v", got)
	}
}

func TestPollFailedMessageCursorBatchRetries(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC) }
	store := &memSecrets{data: []byte(`{"token":"synthetic-login"}`)}
	c.UseSecrets(store)
	f.mu.Lock()
	notifications := f.notifications
	f.notifications = "[]"
	f.mu.Unlock()
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	baseline := bytes.Clone(store.data)
	f.mu.Lock()
	f.notifications = notifications
	f.mu.Unlock()
	store.saveErr = errors.New("synthetic cursor batch failure")
	if _, moved, err := c.poll(ctx); err != nil || moved || store.saves != 1 {
		t.Fatalf("failed batch: moved=%t, saves=%d, err=%v, want one failed attempt", moved, store.saves, err)
	}
	if len(things(t, c)) != 0 || !bytes.Equal(store.data, baseline) || !bytes.Equal(c.savedDev, baseline) {
		t.Fatal("failed save published items or advanced saved state")
	}

	// GitHub would answer 304 if the failed round left the conditional request in place.
	f.mu.Lock()
	f.notModified = true
	f.mu.Unlock()
	store.saveErr = nil
	if _, moved, err := c.poll(ctx); err != nil || !moved || store.saves != 2 {
		t.Fatalf("recovered batch: moved=%t, saves=%d, err=%v, want one retry", moved, store.saves, err)
	}
	if len(things(t, c)) != 2 || bytes.Equal(store.data, baseline) || !bytes.Equal(c.savedDev, store.data) {
		t.Fatal("retried batch did not persist and publish both items")
	}
}

func TestPollDiscardsStagedItemsAfterAuthReset(t *testing.T) {
	_, c := cursorSaveFixture(t)
	store := &memSecrets{beforeSave: c.resetAuthState}
	c.UseSecrets(store)
	if _, moved, err := c.poll(context.Background()); err != nil || moved || store.saves != 1 {
		t.Fatalf("auth reset during save: moved=%t, saves=%d, err=%v", moved, store.saves, err)
	}
	if len(things(t, c)) != 0 || len(c.inbox.seen) != 0 || c.inbox.lastModified != "" {
		t.Fatal("a round from the previous auth generation repopulated the inbox")
	}
}

func TestPollSavesMessageCursorPruneOnReplay(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &memSecrets{}
	c.UseSecrets(store)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	var saved deviceLogin
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	stale := messageRecordKey(newestMessageThread, "alex")
	fresh := messageRecordKey(newestMessageThread, "blair")
	record := saved.InboxMessages[messageRecordKey(newestMessageThread, "me")]
	saved.InboxMessages[stale] = inboxMessageRecord{Last: record.Last, Seen: c.now().Add(-forgetAfter - time.Second)}
	saved.InboxMessages[fresh] = inboxMessageRecord{Last: record.Last, Seen: c.now().Add(-forgetAfter)}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}

	restarted := f.server(t)
	restarted.now = c.now
	store = &memSecrets{data: raw}
	restarted.UseSecrets(store)
	if _, _, err := restarted.poll(ctx); err != nil || store.saves != 1 {
		t.Fatalf("pruning poll: saves=%d, err=%v, want one save", store.saves, err)
	}
	var pruned deviceLogin
	if err := json.Unmarshal(store.data, &pruned); err != nil {
		t.Fatal(err)
	}
	delete(saved.InboxMessages, stale)
	want, err := json.Marshal(saved)
	if err != nil || !bytes.Equal(store.data, want) {
		t.Fatalf("prune should remove only the expired cursor: %+v, err=%v", pruned.InboxMessages, err)
	}
}

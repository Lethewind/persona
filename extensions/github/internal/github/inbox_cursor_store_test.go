package github

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testCursorFile = "message-cursors.json"

func readDataCursorRecords(t *testing.T, dir string) map[string]inboxMessageRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, testCursorFile))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Records map[string]inboxMessageRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot.Records
}

func TestPollMessageCursorDataDirBatchesWithoutSavingSecret(t *testing.T) {
	_, c := cursorSaveFixture(t)
	dir := t.TempDir()
	store := &memSecrets{data: []byte(`{"token":"synthetic-login"}`)}
	c.WithDataDir(dir).UseSecrets(store)
	pollInbox(t, c)
	if store.saves != 0 {
		t.Fatalf("cursor advance saved the secret %d times, want zero", store.saves)
	}
	published, saved := things(t, c), readDataCursorRecords(t, dir)
	if len(published) != 2 || len(saved) != 2 {
		t.Fatalf("published %d items and saved %d cursors, want two of each", len(published), len(saved))
	}
	for thread, thing := range published {
		if thing.Last == "" || saved[thread].Last != thing.Last {
			t.Fatalf("saved cursor does not match the published item for %s", thread)
		}
	}
}

func TestPollMessageCursorDataDirSkipsUnchanged(t *testing.T) {
	f, c := cursorSaveFixture(t)
	dir := t.TempDir()
	c.WithDataDir(dir)
	pollInbox(t, c)
	path := filepath.Join(dir, testCursorFile)
	marker := time.Unix(1_000_000, 0)
	if err := os.Chtimes(path, marker, marker); err != nil {
		t.Fatal(err)
	}
	pollInbox(t, c)
	// An updated notification republishes the item without advancing its message cursor.
	replaceNewestMessageData(t, f, c, func() {
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	if got := things(t, c)[newestMessageThread]; got.At.Format(time.RFC3339) != t2 {
		t.Fatalf("updated notification was not processed: %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(marker) {
		t.Fatal("an unchanged cursor was rewritten")
	}
}

func TestPollMessageCursorDataDirPrunesExpiredRecords(t *testing.T) {
	f, c := cursorSaveFixture(t)
	dir := t.TempDir()
	c.WithDataDir(dir)
	pollInbox(t, c)
	before := readDataCursorRecords(t, dir)
	now := c.now().Add(forgetAfter + time.Second)
	c.now = func() time.Time { return now }
	replaceNewestMessageData(t, f, c, func() {
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	after := readDataCursorRecords(t, dir)
	if record := after[newestMessageThread]; len(after) != 1 ||
		record.Last != before[newestMessageThread].Last || !record.Seen.Equal(now) {
		t.Fatalf("poll did not retain the replayed cursor and prune the expired cursor: %+v", after)
	}
}

func TestMessageCursorDataDirRestoresWithoutReplayingDeletedMessage(t *testing.T) {
	ctx := context.Background()
	f, c := newestMessageFixture(t)
	dir := t.TempDir()
	c.WithDataDir(dir)
	earlier := `{"id":101,"user":{"login":"alex"},"created_at":"` + fixtureAt(9*time.Hour) + `"}`
	latest := `{"id":102,"user":{"login":"blair"},"created_at":"` + fixtureAt(9*time.Hour+time.Minute) + `"}`
	comments := "/repos/example-org/example-repo/issues/12/comments"
	replaceNewestMessageData(t, f, c, func() {
		f.comments[comments] = "[" + earlier + "," + latest + "]"
	})
	before := things(t, c)[newestMessageThread]
	if before.Last == "" {
		t.Fatal("first poll did not observe a message cursor")
	}
	// Exercise the cursor restore even when the Inbox snapshot is unavailable.
	if err := os.Remove(filepath.Join(dir, inboxFile)); err != nil {
		t.Fatal(err)
	}
	restarted := f.server(t).WithDataDir(dir)
	if got := restarted.previousMessageLast(ctx, newestMessageThread, "me"); got != before.Last {
		t.Fatalf("restart cursor = %q, want %q", got, before.Last)
	}
	replaceNewestMessageData(t, f, restarted, func() {
		f.comments[comments] = "[" + earlier + "]"
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	if after := things(t, restarted)[newestMessageThread]; after.Last != before.Last || after.At.Equal(before.At) {
		t.Fatalf("refreshed notification replayed an older message: before=%+v, after=%+v", before, after)
	}
}

func TestMessageCursorDataDirMigration(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"clean", "file write fails", "secret rewrite fails"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newestMessageFixture(t)
			dir := t.TempDir()
			path := filepath.Join(dir, testCursorFile)
			last, _ := newestMessageLast([]move{{id: "comment:101", at: time.Now().UTC()}}, "")
			record := inboxMessageRecord{Last: last, Seen: time.Now().UTC()}
			legacy, err := json.Marshal(deviceLogin{Token: "synthetic-login", InboxMessages: map[string]inboxMessageRecord{
				messageRecordKey(newestMessageThread, "me"):    record,
				messageRecordKey(newestMessageThread, "other"): record,
			}})
			if err != nil {
				t.Fatal(err)
			}
			store := &memSecrets{data: legacy}
			store.beforeSave = func() {
				if got := readDataCursorRecords(t, dir)[newestMessageThread]; got != record {
					t.Fatalf("legacy secret was rewritten before the cursor was written: %+v", got)
				}
			}
			if mode == "file write fails" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "secret rewrite fails" {
				store.saveErr = errors.New("synthetic secret save failure")
			}
			start := func() *Connector {
				c := f.server(t).WithDataDir(dir)
				c.UseSecrets(store)
				c.UseDevice()
				c.check(ctx)
				return c
			}
			initial := start()
			wantSaves := 1
			switch mode {
			case "file write fails":
				if store.saves != 0 || string(store.data) != string(legacy) {
					t.Fatal("failed migration write discarded legacy data")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				initial.check(ctx)
			case "secret rewrite fails":
				if store.saves != 1 || string(store.data) != string(legacy) {
					t.Fatal("failed secret rewrite discarded legacy data")
				}
				marker := time.Unix(1_000_000, 0)
				if err := os.Chtimes(path, marker, marker); err != nil {
					t.Fatal(err)
				}
				store.saveErr = nil
				initial = start()
				wantSaves++
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !info.ModTime().Equal(marker) {
					t.Fatal("restart repeated the completed file write")
				}
			}
			if store.saves != wantSaves || string(store.data) != `{"token":"synthetic-login"}` {
				t.Fatalf("migration saved %d times and kept %s", store.saves, store.data)
			}
			if got := readDataCursorRecords(t, dir); len(got) != 1 || got[newestMessageThread] != record {
				t.Fatalf("migration did not scope cursors to the verified account: %+v", got)
			}
			if got := initial.previousMessageLast(ctx, newestMessageThread, "me"); got != last {
				t.Fatalf("migrated cursor = %q, want %q", got, last)
			}
			if got := start().previousMessageLast(ctx, newestMessageThread, "me"); got != last || store.saves != wantSaves {
				t.Fatalf("second start cursor=%q, saves=%d, want the same cursor and no new save", got, store.saves)
			}
		})
	}
}

func TestPollMessageCursorDataDirWriteFailureRetriesBeforePublishing(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC) }
	dir := t.TempDir()
	store := &memSecrets{}
	c.WithDataDir(dir).UseSecrets(store)
	f.mu.Lock()
	notifications := f.notifications
	f.notifications = "[]"
	f.mu.Unlock()
	pollInbox(t, c)
	if c.inbox.lastModified == "" {
		t.Fatal("first poll did not set a validator")
	}
	path := filepath.Join(dir, testCursorFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.notifications = notifications
	f.mu.Unlock()
	if _, moved, err := c.poll(ctx); err != nil || moved {
		t.Fatalf("failed cursor write: moved=%t, err=%v", moved, err)
	}
	if len(things(t, c)) != 0 || len(c.inbox.seen) != 0 || c.inbox.lastModified != "" {
		t.Fatal("failed cursor write published or consumed notifications")
	}
	if got := c.previousMessageLast(ctx, newestMessageThread, "me"); got != "" {
		t.Fatalf("failed write advanced the cursor to %q", got)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.notModified = true
	f.mu.Unlock()
	if _, moved, err := c.poll(ctx); err != nil || !moved {
		t.Fatalf("retry after cursor write failure: moved=%t, err=%v", moved, err)
	}
	if len(things(t, c)) != 2 || len(readDataCursorRecords(t, dir)) != 2 || store.saves != 0 {
		t.Fatal("retry did not persist and publish both items using only the data directory")
	}
}

func TestMessageCursorDataDirInvalidSnapshotStartsEmpty(t *testing.T) {
	for name, raw := range map[string]string{
		"malformed":       `{"version":`,
		"unknown version": `{"version":999,"scope":"github.com/id:1","records":{"example-org/example-repo#12":{"last":"synthetic-cursor"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, c := cursorSaveFixture(t)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, testCursorFile), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			c.WithDataDir(dir)
			if got := c.previousMessageLast(context.Background(), newestMessageThread, "me"); got != "" {
				t.Fatalf("invalid snapshot restored cursor %q", got)
			}
			pollInbox(t, c)
			if got := readDataCursorRecords(t, dir); len(got) != 2 {
				t.Fatalf("poll did not replace the invalid snapshot: %+v", got)
			}
		})
	}
}

func TestMessageCursorDataDirInvalidatesOnAccountSwitchAndLogout(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"switch account with the same login", "logout"} {
		t.Run(action, func(t *testing.T) {
			f, c := cursorSaveFixture(t)
			dir := t.TempDir()
			store := &memSecrets{data: []byte(`{"token":"synthetic-login"}`)}
			c.WithDataDir(dir).UseSecrets(store)
			c.UseDevice()
			c.check(ctx)
			pollInbox(t, c)
			if got := c.previousMessageLast(ctx, newestMessageThread, "me"); got == "" {
				t.Fatal("initial account did not observe a cursor")
			}
			if action == "logout" {
				if err := c.Logout(ctx); err != nil {
					t.Fatal(err)
				}
				if store.saves != 1 || string(store.data) != "{}" {
					t.Fatalf("logout did not forget the token: saves=%d", store.saves)
				}
			} else {
				f.mu.Lock()
				f.accountID = 2
				f.mu.Unlock()
				c.UseMachine(ctx, "example-machine", "Example machine", func(context.Context, string) (string, error) {
					return "synthetic-machine-token", nil
				})
				c.check(ctx)
			}
			if got := c.previousMessageLast(ctx, newestMessageThread, "me"); got != "" {
				t.Fatalf("%s retained the in-memory cursor %q", action, got)
			}
			restarted := f.server(t).WithDataDir(dir)
			restarted.UseSecrets(store)
			if got := restarted.previousMessageLast(ctx, newestMessageThread, "me"); got != "" {
				t.Fatalf("%s restored a persisted cursor %q", action, got)
			}
		})
	}
}

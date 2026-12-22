package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Install this only after the audit insert. The single connection forwards the
// profile COMMIT to PostgreSQL and loses the incoming response at the driver.
type menuCommitStream struct {
	io.ReadWriter
	commit           []byte
	waiting, dropped bool
}

func (s *menuCommitStream) Write(p []byte) (int, error) {
	s.waiting = bytes.Equal(p, s.commit)
	return s.ReadWriter.Write(p)
}

func (s *menuCommitStream) Read(p []byte) (int, error) {
	n, err := s.ReadWriter.Read(p)
	if s.waiting && n > 0 {
		s.dropped = true
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func menuHistory(t *testing.T, database *db.DB, want ...string) []db.InteractionRecord {
	t.Helper()
	rows, err := database.Interactions(t.Context(), "", "", 10)
	if err != nil || len(rows) != len(want) {
		t.Fatalf("expected history %v, got %d rows: %v", want, len(rows), err)
	}
	for i, outcome := range want {
		requireReversibleOutcome(t, rows[i], outcome)
	}
	return rows
}

func TestMenuAuditCommitPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, effective string
		revision                 int64
		waits                    int32
	}{
		{"lost reply", "attempted", "true", 2, 1},
		{"deferred rejection", "not_saved", "false", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			database, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true), db.WithMaxConns(1))
			st := &menuPGStore{Store: repositorystore.New(database)}
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: new(true)})
			seedGuidedOwner(t, st, "conv1")
			s, h := newMenuManager(t, st, false)
			var stream menuCommitStream
			var id string
			st.beforeWrite = func() {
				id = menuHistory(t, database, "attempted")[0].Interaction.ID
				if tc.outcome == "not_saved" {
					_, err := observer.Exec(ctx, `CREATE FUNCTION reject_menu() RETURNS trigger LANGUAGE plpgsql AS $$
						BEGIN RAISE EXCEPTION 'reject menu' USING ERRCODE='23514'; END $$;
						CREATE CONSTRAINT TRIGGER reject_menu AFTER UPDATE ON settings DEFERRABLE INITIALLY DEFERRED
						FOR EACH ROW WHEN (NEW.key = 'assistant') EXECUTE FUNCTION reject_menu()`)
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := database.Transaction(ctx, func(tx pgx.Tx) error {
					c := tx.Conn().PgConn()
					if err := c.SyncConn(ctx); err != nil {
						return err
					}
					stream.ReadWriter = c.Conn()
					*c.Frontend() = *pgproto3.NewFrontend(&stream, &stream)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				stream.commit, _ = (&pgproto3.Query{String: "commit"}).Encode(nil)
			}
			result := callLabSetting(ctx, s, "set", menuKey, "true")
			unknown := strings.Contains(labResultText(result), settings.ErrCommitUnknown.Error())
			if !result.IsError || unknown != (tc.outcome == "attempted") || stream.dropped != unknown {
				t.Fatalf("dropped=%v, result=%s", stream.dropped, labResultText(result))
			}
			if st.waits.Load() != 0 || menuHistory(t, database, tc.outcome)[0].Interaction.ID != id {
				t.Fatal("unexpected inline recovery or replaced audit attempt")
			}
			// Both the initial recovery and a second read must leave history and revision alone.
			for range 2 {
				got := callLabSetting(ctx, s, "get", menuKey, "null")
				if got.IsError || !strings.Contains(labResultText(got), "Current: "+tc.effective) {
					t.Fatalf("read after failure: %s", labResultText(got))
				}
			}
			row := g.ObservedOptionalPair(t, observer)[0]
			var profile assistant.Settings
			if json.Unmarshal([]byte(row.JSON), &profile) != nil || row.Rev != tc.revision ||
				(unknown && profile.MainContextMenu != w.LabOn) || (!unknown && profile.MainContextMenu != w.LabUnset) {
				t.Fatalf("durable profile: %+v", row)
			}
			record := menuHistory(t, database, tc.outcome)[0]
			if id == "" || record.Interaction.ID != id || string(requireReversibleRestore(t, record).Arguments.Value) != "null" {
				t.Fatal("lost the original attempt or restore value")
			}
			if st.writes.Load() != 1 || st.waits.Load() != tc.waits || h.events.Load() != 0 || h.snapshots.Load() != 0 {
				t.Fatalf("writes=%d waits=%d events=%d snapshots=%d", st.writes.Load(), st.waits.Load(), h.events.Load(), h.snapshots.Load())
			}
		})
	}
}

// Let an independent HTTP writer commit after the MCP check, just before
// its conditional write. A lost comparison must also leave the font untouched.
func TestMenuCrossEntryPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, method    string
		automatic, undo bool
	}{
		{"approval", "PUT", false, false},
		{"batch", "PATCH", false, false},
		{"automatic", "PATCH", true, false},
		{"undo", "PUT", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			database, observer, url := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			other, _, _ := pooltest.OpenObserved(t, url)
			st := &menuPGStore{Store: repositorystore.New(database)}
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: &tc.automatic})
			if tc.name == "batch" {
				g.Put(t, st, "web.fonts.sans", json.RawMessage(`{"preset":"default"}`))
			}
			s, h := newMenuManager(t, st, false)
			peer, _ := menuService(repositorystore.New(other))
			var args any = json.RawMessage(menuSet)
			if tc.automatic {
				seedGuidedOwner(t, st, "conv1")
			}
			if tc.undo {
				if got := callSettingsTool(ctx, s, "conv1", args); got.IsError {
					t.Fatal(labResultText(got))
				}
				args = requireReversibleRestore(t, menuHistory(t, database, "saved")[0]).Arguments
			}
			writes, events := st.writes.Load(), h.events.Load()
			st.beforeWrite = func() {
				// Commit on a separate manager while this one still holds its write lock.
				out := g.HTTP(ctx, peer, "full", tc.method, g.Root, `{"main_context_menu":false,"notes":"peer"}`)
				if out.Code != 200 {
					t.Errorf("peer HTTP %d: %s", out.Code, out.Body)
				}
			}
			var result proto.ToolResult
			batch := tc.name == "batch"
			if tc.automatic {
				result = callSettingsTool(ctx, s, "conv1", args)
			} else {
				input := menuSet
				if batch {
					input = menuBatch
				}
				card, done := pendingMenu(t, ctx, s, h, input)
				answerCardExpectEnded(t, ctx, s, card.ID, true)
				result = <-done
			}
			text := labResultText(result)
			switch {
			case batch:
				font := g.ReadRow(t, st, "web.fonts.sans")
				if !strings.Contains(text, "fresh approval") || font.Rev != 1 || !strings.Contains(font.JSON, "default") {
					t.Fatalf("partial result: %s, font=%+v", text, font)
				}
			case tc.automatic:
				if !result.IsError || !strings.Contains(text, "stale") {
					t.Fatalf("automatic result: %s", text)
				}
				if tc.undo {
					menuHistory(t, database, "not_saved", "saved")
				} else {
					menuHistory(t, database, "not_saved")
				}
			default:
				if !strings.Contains(text, "fresh approval") {
					t.Fatalf("stale approval: %s", text)
				}
			}
			winner := g.ObservedOptionalPair(t, observer)[0]
			var saved assistant.Settings
			if json.Unmarshal([]byte(winner.JSON), &saved) != nil || saved.MainContextMenu != w.LabOff || saved.Notes == nil || *saved.Notes != "peer" ||
				winner.Rev != 2+int64(writes) || st.writes.Load() != writes+1 || h.events.Load() != events || h.snapshots.Load() != 0 || st.waits.Load() != 0 {
				t.Fatalf("winner=%+v writes=%d events=%d snapshots=%d waits=%d", winner, st.writes.Load(), h.events.Load(), h.snapshots.Load(), st.waits.Load())
			}
			// A new request must recompute from the winning row, keeping the peer's edit.
			st.beforeWrite = nil
			new(g.Trace).Do(t, s, "PATCH", g.Root, `{"main_context_menu":true,"expected_ui_labs":{"main_context_menu":false}}`, 200)
			next := g.Read[assistant.Settings](t, st, settings.ProfileKey)
			if next.MainContextMenu != w.LabOn || next.Notes == nil || *next.Notes != "peer" || st.writes.Load() != writes+2 || h.events.Load() != events+1 || st.waits.Load() != 0 {
				t.Fatalf("recomputed menu=%v writes=%d events=%d waits=%d", next.MainContextMenu, st.writes.Load(), h.events.Load(), st.waits.Load())
			}
		})
	}
}

// Both approvals have checked the same before-image. Release both writers
// together and let PostgreSQL choose the winner.
func TestMenuCompetingApprovalsPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	database, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := &menuPGStore{Store: repositorystore.New(database)}
	g.Put(t, st, settings.ProfileKey, json.RawMessage(menuProfile))
	g.Put(t, st, "web.fonts.sans", json.RawMessage(`{"preset":"default"}`))
	single, a := newMenuManager(t, st, false)
	batch, b := newMenuManager(t, st, false)
	arrived := make(chan struct{})
	st.beforeWrite = func() {
		select {
		case arrived <- struct{}{}:
		case <-arrived:
		case <-ctx.Done():
			t.Error("both approvals must reach the profile comparison")
		}
	}
	one, first := pendingMenu(t, ctx, single, a, menuSet)
	two, second := pendingMenu(t, ctx, batch, b, menuBatch)
	answered := make(chan error, 1)
	go func() {
		_, err := single.Action(ctx, assistant.Action{Op: "answer", InteractionID: one.ID, Answer: json.RawMessage(`{"allow":true}`)})
		answered <- err
	}()
	batchErr := tryAnswerCard(ctx, batch, two.ID, true)
	singleErr := <-answered
	x, y := labResultText(<-first), labResultText(<-second)
	singleWon := strings.Contains(x, "Saved "+menuKey) && strings.Contains(y, "fresh approval")
	batchWon := strings.Contains(x, "fresh approval") && strings.Contains(y, "Saved "+menuKey)
	if (batchErr == nil) != batchWon || (singleErr == nil) != singleWon {
		t.Fatalf("singleErr=%v batchErr=%v single=%s batch=%s", singleErr, batchErr, x, y)
	}
	if singleWon == batchWon || a.events.Load()+b.events.Load() != 1 || a.snapshots.Load()+b.snapshots.Load() != 0 {
		t.Fatalf("single=%s batch=%s events=%d/%d snapshots=%d/%d", x, y, a.events.Load(), b.events.Load(), a.snapshots.Load(), b.snapshots.Load())
	}
	row := g.ObservedOptionalPair(t, observer)[0]
	font := g.ReadRow(t, st, "web.fonts.sans")
	wantRev, wantFont := int64(1), "default"
	if batchWon {
		wantRev, wantFont = 2, "inter"
	}
	var saved assistant.Settings
	if row.Rev != 2 || json.Unmarshal([]byte(row.JSON), &saved) != nil || saved.MainContextMenu != w.LabOn ||
		st.writes.Load() != 2 || st.waits.Load() != 0 || font.Rev != wantRev || !strings.Contains(font.JSON, wantFont) {
		t.Fatalf("profile=%+v font=%+v writes=%d waits=%d", row, font, st.writes.Load(), st.waits.Load())
	}
}

// The transaction writes "assistant" before "web.fonts.sans" in key order.
// Fail the second write in PostgreSQL and inspect the first from another connection.
func TestMenuBatchRollbackPostgres(t *testing.T) {
	ctx := t.Context()
	database, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := repositorystore.New(database)
	g.Put(t, st, settings.ProfileKey, json.RawMessage(menuProfile))
	if _, err := observer.Exec(ctx, "ALTER TABLE settings ADD CONSTRAINT reject_font CHECK (key <> 'web.fonts.sans')"); err != nil {
		t.Fatal(err)
	}
	s, h := newMenuManager(t, st, false)
	card, done := pendingMenu(t, ctx, s, h, menuBatch)
	answerCard(t, ctx, s, card.ID, true)
	if got := <-done; !got.IsError || !strings.Contains(labResultText(got), "reject_font") {
		t.Fatalf("expected the injected write failure, got %s", labResultText(got))
	}
	row := g.ObservedOptionalPair(t, observer)[0]
	var saved assistant.Settings
	if row.Rev != 1 || json.Unmarshal([]byte(row.JSON), &saved) != nil || saved.MainContextMenu != w.LabUnset || h.events.Load() != 0 {
		t.Fatalf("failed batch: profile=%+v events=%d", row, h.events.Load())
	}
}

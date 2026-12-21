//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func storedArchiveRecord(t *testing.T, s *Service, mid, sid string) agentArchive {
	t.Helper()
	var records map[string]agentArchive
	if _, err := s.archiveStore().Setting(context.Background(), agentArchivesKey, &records); err != nil {
		t.Fatal(err)
	}
	rec, ok := records[runtimeListID(mid, sid)]
	if !ok {
		t.Fatalf("missing archive record for %s/%s", mid, sid)
	}
	return rec
}

func TestAgentArchiveSourceTrackingAcrossPaths(t *testing.T) {
	t.Run("http user archive close unarchive and client headers", func(t *testing.T) {
		ft, row := closeTestService(t, nil)
		// Plain manual archive from iOS app.
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+row.SessionID+"/archive", nil)
		req.SetPathValue("mid", "mac")
		req.SetPathValue("sid", row.SessionID)
		req.Header.Set(RoleHeader, roleFull)
		req.Header.Set(assistantwire.ClientHeader, "ios-app/3.0+400")
		req.Header.Set(assistantwire.DeviceNameHeader, "Phone")
		w := httptest.NewRecorder()
		ft.s.setAgentSessionArchive(w, req, "mac", true)
		if w.Code != http.StatusOK {
			t.Fatalf("archive: %d %s", w.Code, w.Body)
		}
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		want := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceUser,
			Action: proto.ArchiveActionArchive,
			Client: "ios-app",
			Device: "Phone",
		}
		if !rec.Archived || !rec.Source.Equal(want) {
			t.Fatalf("stored source = %+v, want %+v", rec.Source, want)
		}
		// Archived list row exposes archive_source.
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/archived?machine_id=mac", nil)
		listReq.Header.Set(RoleHeader, roleFull)
		listW := httptest.NewRecorder()
		ft.s.listArchivedSessions(listW, listReq)
		if listW.Code != http.StatusOK {
			t.Fatalf("list archived: %d %s", listW.Code, listW.Body)
		}
		var body struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal(listW.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Sessions) != 1 || !body.Sessions[0].ArchiveSource().Equal(want) {
			t.Fatalf("archived list sessions = %+v, want source %+v", body.Sessions, want)
		}
		// agents_list & agent_read include the archive source summary.
		listed := ft.s.describeAgents(context.Background(), "archived", "", "")
		for _, sub := range []string{"· archived", "by=user", "client=ios-app", "device=Phone", "archived_at="} {
			if !strings.Contains(listed, sub) {
				t.Fatalf("agents_list missing %q:\n%s", sub, listed)
			}
		}
		readOut, err := ft.s.toolAgentRead(context.Background(), "mac", row.SessionID, 2, "")
		if err != nil {
			t.Fatalf("agent_read: %v", err)
		}
		for _, sub := range []string{"· archived", "by=user", "client=ios-app", "device=Phone"} {
			if !strings.Contains(readOut, sub) {
				t.Fatalf("agent_read missing %q:\n%s", sub, readOut)
			}
		}

		// Manual unarchive from Web.
		unReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+row.SessionID+"/unarchive", nil)
		unReq.SetPathValue("mid", "mac")
		unReq.SetPathValue("sid", row.SessionID)
		unReq.Header.Set(RoleHeader, roleFull)
		unReq.Header.Set(assistantwire.ClientHeader, "web/1")
		unReq.Header.Set(assistantwire.DeviceNameHeader, "Browser")
		unW := httptest.NewRecorder()
		ft.s.setAgentSessionArchive(unW, unReq, "mac", false)
		if unW.Code != http.StatusOK {
			t.Fatalf("unarchive: %d %s", unW.Code, unW.Body)
		}
		rec = storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantUn := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceUser,
			Action: proto.ArchiveActionUnarchive,
			Client: "web",
			Device: "Browser",
		}
		if rec.Archived || !rec.Source.Equal(wantUn) {
			t.Fatalf("unarchive source = %+v, want %+v", rec.Source, wantUn)
		}

		// Archive and close via HTTP (?close=1).
		clReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+row.SessionID+"/archive?close=1", nil)
		clReq.SetPathValue("mid", "mac")
		clReq.SetPathValue("sid", row.SessionID)
		clReq.Header.Set(RoleHeader, roleFull)
		clReq.Header.Set(assistantwire.ClientHeader, "android/2.1")
		clReq.Header.Set(assistantwire.DeviceNameHeader, "Pixel")
		clW := httptest.NewRecorder()
		ft.s.setAgentSessionArchive(clW, clReq, "mac", true)
		if clW.Code != http.StatusOK {
			t.Fatalf("archive?close=1: %d %s", clW.Code, clW.Body)
		}
		rec = storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantCl := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceUser,
			Action: proto.ArchiveActionArchiveClose,
			Client: "android",
			Device: "Pixel",
		}
		if !rec.Archived || !rec.Source.Equal(wantCl) {
			t.Fatalf("archive?close=1 source = %+v, want %+v", rec.Source, wantCl)
		}
	})

	t.Run("assistant MCP tools record tool and conversation id", func(t *testing.T) {
		ft, row := closeTestService(t, nil)
		if _, err := archiveTool(t, ft, "agent_archive", map[string]any{"machine": "mac", "session_id": row.SessionID}); err != nil {
			t.Fatal(err)
		}
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		want := &proto.ArchiveSource{
			Kind:      proto.ArchiveSourceAssistant,
			Action:    proto.ArchiveActionArchive,
			Tool:      "agent_archive",
			SessionID: "conv1",
		}
		if !rec.Archived || !rec.Source.Equal(want) {
			t.Fatalf("assistant archive source = %+v, want %+v", rec.Source, want)
		}
		if _, err := archiveTool(t, ft, "agent_unarchive", map[string]any{"machine": "mac", "session_id": row.SessionID}); err != nil {
			t.Fatal(err)
		}
		rec = storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantUn := &proto.ArchiveSource{
			Kind:      proto.ArchiveSourceAssistant,
			Action:    proto.ArchiveActionUnarchive,
			Tool:      "agent_unarchive",
			SessionID: "conv1",
		}
		if rec.Archived || !rec.Source.Equal(wantUn) {
			t.Fatalf("assistant unarchive source = %+v, want %+v", rec.Source, wantUn)
		}
	})

	t.Run("space close and undo record space_close source", func(t *testing.T) {
		ft, row := closeTestService(t, nil)
		postSpace := func(body any) *httptest.ResponseRecorder {
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/mac/spaces/close", bytes.NewReader(raw))
			req.SetPathValue("mid", "mac")
			req.Header.Set(RoleHeader, roleFull)
			req.Header.Set(assistantwire.ClientHeader, "web/1")
			req.Header.Set(assistantwire.DeviceNameHeader, "Laptop")
			w := httptest.NewRecorder()
			ft.s.ServeHTTP(w, req)
			return w
		}
		pw := postSpace(map[string]any{"preview": true, "sessions": []string{row.SessionID}})
		if pw.Code != http.StatusOK {
			t.Fatalf("preview: %d %s", pw.Code, pw.Body)
		}
		var prev struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(pw.Body.Bytes(), &prev); err != nil || prev.Token == "" {
			t.Fatalf("preview decode: %v %s", err, pw.Body)
		}
		cw := postSpace(map[string]any{"token": prev.Token})
		if cw.Code != http.StatusOK {
			t.Fatalf("confirm: %d %s", cw.Code, cw.Body)
		}
		var done struct {
			UndoToken string `json:"undo_token"`
		}
		if err := json.Unmarshal(cw.Body.Bytes(), &done); err != nil || done.UndoToken == "" {
			t.Fatalf("confirm decode: %v %s", err, cw.Body)
		}
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		want := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceSpaceClose,
			Action: proto.ArchiveActionSpaceClose,
			Client: "web",
			Device: "Laptop",
		}
		if !rec.Archived || !rec.Source.Equal(want) {
			t.Fatalf("space close source = %+v, want %+v", rec.Source, want)
		}
		uw := postSpace(map[string]any{"undo_token": done.UndoToken})
		if uw.Code != http.StatusOK {
			t.Fatalf("undo: %d %s", uw.Code, uw.Body)
		}
		rec = storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantUndo := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceSpaceClose,
			Action: proto.ArchiveActionSpaceCloseUndo,
			Client: "web",
			Device: "Laptop",
		}
		if rec.Archived || !rec.Source.Equal(wantUndo) {
			t.Fatalf("space undo source = %+v, want %+v", rec.Source, wantUndo)
		}
	})

	t.Run("idle archive API records extension and reason", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) {
			s.PaneID = ""
			s.Status = proto.StatusOffline
			s.State = proto.StateOffline
			s.UpdatedAt = time.Now().Add(-3 * time.Hour).UTC()
		})
		ft.s.todos.mu.Lock()
		ft.s.todos.loaded = true
		ft.s.todos.todos = map[string]*Todo{}
		ft.s.todos.mu.Unlock()
		raw := []byte(`{"idle_minutes":60,"close_terminal":false,"reason":"sweeper cleanup"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+row.SessionID+"/archive-idle", bytes.NewReader(raw))
		req.SetPathValue("mid", "mac")
		req.SetPathValue("sid", row.SessionID)
		req.Header.Set(RoleHeader, roleExtension)
		req.Header.Set(ExtensionHeader, "idle-sweeper")
		w := httptest.NewRecorder()
		ft.s.handleAgentIdleArchive(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("archive-idle: %d %s", w.Code, w.Body)
		}
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		want := &proto.ArchiveSource{
			Kind:      proto.ArchiveSourceIdleAPI,
			Action:    proto.ArchiveActionIdleArchive,
			Extension: "idle-sweeper",
			Reason:    "sweeper cleanup",
		}
		if !rec.Archived || !rec.Source.Equal(want) {
			t.Fatalf("idle archive source = %+v, want %+v", rec.Source, want)
		}
	})

	t.Run("auto closed and auto activity restore record sources", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) {
			s.PaneID = ""
			s.Status = proto.StatusOffline
			s.State = proto.StateOffline
			s.UpdatedAt = time.Now().Add(-10 * 24 * time.Hour).UTC()
		})
		ft.s.todos.mu.Lock()
		ft.s.todos.loaded = true
		ft.s.todos.todos = map[string]*Todo{}
		ft.s.todos.mu.Unlock()
		if n := ft.s.archiveClosedSessions(context.Background(), time.Now()); n != 1 {
			t.Fatalf("archiveClosedSessions = %d, want 1", n)
		}
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantAuto := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceAutoClosed,
			Action: proto.ArchiveActionAutoClosed,
		}
		if !rec.Archived || !rec.Source.Equal(wantAuto) {
			t.Fatalf("auto closed source = %+v, want %+v", rec.Source, wantAuto)
		}

		// New activity automatically restores and records auto_active source.
		row.Status = proto.StatusWorking
		row.State = proto.StateWorking
		row.UpdatedAt = time.Now().UTC()
		ft.d.setSessions("mac", []proto.Session{row})
		list := ft.s.decorated("mac")
		if len(list) != 1 || list[0].Archived {
			t.Fatalf("expected active restored row, got %+v", list)
		}
		rec = storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		wantRestore := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceAutoActive,
			Action: proto.ArchiveActionActivityRestore,
		}
		if rec.Archived || !rec.Source.Equal(wantRestore) {
			t.Fatalf("auto restore source = %+v, want %+v", rec.Source, wantRestore)
		}
	})

	t.Run("retired completed task agent records task_retired and todo_id", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) {
			s.UpdatedAt = time.Now().Add(-30 * time.Minute).UTC()
		})
		doneAt := time.Now().Add(-20 * time.Minute).UTC()
		todo := &Todo{ID: "todo_retire1", Title: "Done task", Origin: "assistant", DoneAt: &doneAt, Agents: []TodoAgent{{MachineID: "mac", SessionID: row.SessionID}}}
		ft.s.todos.mu.Lock()
		ft.s.todos.loaded = true
		ft.s.todos.todos = map[string]*Todo{todo.ID: todo}
		ft.s.todos.mu.Unlock()
		ft.s.archiveRetiredTaskAgent(context.Background(), doneTaskAgent{
			todo:    todo.ID,
			doneAt:  doneAt,
			machine: "mac",
			session: row.SessionID,
		}, row)
		rec := storedArchiveRecord(t, ft.s, "mac", row.SessionID)
		want := &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceTaskRetired,
			Action: proto.ArchiveActionTaskRetired,
			TodoID: proto.ArchiveTodoID(todo.ID),
		}
		if !rec.Archived || !rec.Source.Equal(want) {
			t.Fatalf("task_retired source = %+v, want %+v", rec.Source, want)
		}
		// Released link on the same completed task must abort post-retire archival.
		ft2, row2 := closeTestService(t, func(s *proto.Session) { s.UpdatedAt = time.Now().Add(-30 * time.Minute).UTC() })
		relAt := doneAt.Add(-time.Minute)
		ft2.s.todos.mu.Lock()
		ft2.s.todos.loaded, ft2.s.todos.todos = true, map[string]*Todo{"t_rel": {ID: "t_rel", Origin: "assistant", DoneAt: &doneAt, Agents: []TodoAgent{{MachineID: "mac", SessionID: row2.SessionID, ReleasedAt: &relAt}}}}
		ft2.s.todos.mu.Unlock()
		ft2.s.archiveRetiredTaskAgent(context.Background(), doneTaskAgent{todo: "t_rel", doneAt: doneAt, machine: "mac", session: row2.SessionID}, row2)
		if archivedIDs(t, ft2.s)[row2.SessionID] {
			t.Fatal("released task link was still archived by archiveRetiredTaskAgent")
		}
	})
}

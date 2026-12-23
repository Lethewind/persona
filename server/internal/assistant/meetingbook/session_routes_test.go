package meetingbook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

type sessionAuxTestLocker struct {
	mu        sync.Mutex
	afterLock func()
}

func (l *sessionAuxTestLocker) Lock() {
	l.mu.Lock()
	if l.afterLock != nil {
		l.afterLock()
	}
}
func (l *sessionAuxTestLocker) Unlock() { l.mu.Unlock() }

type sessionAuxTestCore struct {
	dir       string
	id        recordingwire.ID
	files     *sessionAuxTestLocker
	deleted   bool
	writes    int
	notifies  int
	meetingCh int
}

func (c *sessionAuxTestCore) Recording(recordingwire.ID) (*recordingwire.Recording, bool) {
	return &recordingwire.Recording{ID: c.id}, true
}
func (c *sessionAuxTestCore) Tombstoned(recordingwire.ID) bool { return c.deleted }
func (c *sessionAuxTestCore) ReadOnly() bool                   { return false }
func (c *sessionAuxTestCore) Path(id recordingwire.ID, file recordingwire.File) string {
	return filepath.Join(c.dir, string(id), string(file))
}
func (c *sessionAuxTestCore) Locks() recordingwire.Locks {
	return recordingwire.Locks{Files: c.files, FilesRead: c.files}
}
func (c *sessionAuxTestCore) WriteDurable(path string, data []byte) error {
	c.writes++
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
func (c *sessionAuxTestCore) Notify(recordingwire.ID, recordingwire.Change) { c.notifies++ }
func (c *sessionAuxTestCore) MeetingChanged(recordingwire.ID, []recordingwire.MeetingPart) {
	c.meetingCh++
}

func TestRecordingAuxWriteRechecksRetentionAfterFilesLock(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	tests := []struct {
		name       string
		file       recordingwire.File
		deleted    bool
		wantStatus int
	}{
		{name: "trimmed live", file: recordingwire.FileLive, wantStatus: http.StatusConflict},
		{name: "trimmed hub segments", file: recordingwire.FileHubSegments, wantStatus: http.StatusConflict},
		{name: "trimmed speaker turns", file: recordingwire.FileSpeakerTurns, wantStatus: http.StatusConflict},
		{name: "deleted live", file: recordingwire.FileLive, deleted: true, wantStatus: http.StatusGone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			core := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
			core.files.afterLock = func() {
				if tc.deleted {
					core.deleted = true
					return
				}
				meta := core.Path(id, recordingwire.FileMeta)
				if err := os.MkdirAll(filepath.Dir(meta), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(meta, []byte(`{"trimmed_at":"2026-12-22T00:00:00Z"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
			body, err := json.Marshal(recordingAuxWriteRequest{
				DomainID: string(id), File: string(tc.file), Data: []byte(`{"late":true}`), CreateOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/write", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("write status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.deleted {
				var body struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error != "recording_deleted" {
					t.Fatalf("deleted error body = %s (%v), want recording_deleted", rec.Body.String(), err)
				}
			}
			if core.writes != 0 || core.notifies != 0 || core.meetingCh != 0 {
				t.Fatalf("rejected write side effects: writes=%d notifications=%d meeting=%d", core.writes, core.notifies, core.meetingCh)
			}
			if _, err := os.Stat(core.Path(id, tc.file)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("aux file exists after retention rejection: %v", err)
			}
		})
	}
}

func TestRecordingAuxReadRechecksDeletionAfterFilesReadLock(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	core := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
	core.files.afterLock = func() { core.deleted = true }
	handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
	body, err := json.Marshal(recordingAuxReadRequest{DomainID: string(id), File: string(recordingwire.FileLive)})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/read", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("read status = %d, want 410: %s", rec.Code, rec.Body.String())
	}
	var wire struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil || wire.Error != "recording_deleted" {
		t.Fatalf("error body = %s (%v), want recording_deleted", rec.Body.String(), err)
	}
}

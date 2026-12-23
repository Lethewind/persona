//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type c5dStoreResolver struct {
	adapter     recordingwire.KBDocStore
	unavailable atomic.Bool

	commitMu     sync.Mutex
	commitTarget string
	commitDelete func()
}

func (r *c5dStoreResolver) armDeleteOnCommit(id string, delete func()) {
	r.commitMu.Lock()
	r.commitTarget = id
	r.commitDelete = delete
	r.commitMu.Unlock()
}

func (r *c5dStoreResolver) beforeCommit(c kbdoc.Commit) {
	r.commitMu.Lock()
	if r.commitTarget != string(c.DomainID) {
		r.commitMu.Unlock()
		return
	}
	delete := r.commitDelete
	r.commitTarget = ""
	r.commitDelete = nil
	r.commitMu.Unlock()
	if delete != nil {
		delete()
	}
}

func (r *c5dStoreResolver) resolve(context.Context) (recordingwire.KBDocStore, error) {
	if r.unavailable.Load() {
		return nil, &kbdoc.Error{
			Code:    kbdoc.CodeUnavailable,
			Message: "/private/recording/meta.json: permission denied",
		}
	}
	return &c5dCommitHookStore{KBDocStore: r.adapter, beforeCommit: r.beforeCommit}, nil
}

// c5dCommitHookStore fires the test's real delete immediately before the
// delegated KB commit, modeling deletion between the candidate's read and its
// write without replacing the KB implementation.
type c5dCommitHookStore struct {
	recordingwire.KBDocStore
	beforeCommit func(kbdoc.Commit)
}

func (s *c5dCommitHookStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if s.beforeCommit != nil {
		s.beforeCommit(c)
	}
	return s.KBDocStore.Commit(ctx, c)
}

func c5dUpload(revision int64, started time.Time) materialalgo.Upload {
	return materialalgo.Upload{
		Revision:  revision,
		StartedAt: started,
		Device:    "phone",
		Kind:      materialalgo.KindMeeting,
		Title:     "C5d deletion seam",
		Language:  "en-US",
		Segments: []materialalgo.Segment{
			{Start: 0, End: 2, Text: "A recorded line that must not resurrect a tombstone."},
		},
	}
}

func c5dRequireBridgeStatus(t *testing.T, err error, status int, code string) *kbport.Error {
	t.Helper()
	ae := kbport.AsError(err)
	if ae == nil {
		t.Fatalf("error = %v, want *kbport.Error", err)
	}
	if ae.Status() != status || ae.Code() != code {
		t.Fatalf("bridge failure = %d %q, want %d %q (err=%v)", ae.Status(), ae.Code(), status, code, err)
	}
	return ae
}

// TestRecordingC5dDeletedAfterColdRestart drives the real KB tombstone through
// the private session-UDS bridge into a fresh candidate document service. It
// deliberately reads once with a warm service before deletion, then discards
// that service and its client: deletion must come from durable host state, not
// the removed in-process seen map or error-message heuristics.
func TestRecordingC5dDeletedAfterColdRestart(t *testing.T) {
	ctx := context.Background()
	e, _ := hubEngine(t, nil)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, goldenZone)
	const (
		deletedID = "6f1c2a3b-0000-4000-8000-000000005d01"
		expiredID = "6f1c2a3b-0000-4000-8000-000000005d02"
		createID  = "6f1c2a3b-0000-4000-8000-000000005d03"
		commitID  = "6f1c2a3b-0000-4000-8000-000000005d04"
	)
	for _, id := range []string{deletedID, expiredID, commitID} {
		putRecording(t, e, id, meetingUpload(1, now.Add(-time.Hour), "seed line"), now)
	}
	trimmedAt := now.Add(-time.Minute)
	changeRecording(t, e, expiredID, func(r *recordingwire.Recording) { r.TrimmedAt = &trimmedAt })

	resolver := &c5dStoreResolver{adapter: kbdocadapt.New(e.Engine)}
	socket := filepath.Join(t.TempDir(), "kb.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	handler := meetingbook.NewSessionHandler(
		resolver.resolve,
		func(context.Context) (any, error) { return e.Engine.RecordingCore(), nil },
	)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer c5d-grant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

	connect := func() *kbport.Client {
		client, err := kbport.NewClient(socket, "c5d-grant")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		return client
	}

	// Warm read establishes process history before the delete.
	warmClient := connect()
	warm := docwriter.New(warmClient, docwriter.WithClock(func() time.Time { return now }))
	if _, err := warm.ReadRecordingState(ctx, deletedID); err != nil {
		t.Fatalf("warm read before delete: %v", err)
	}
	if ok, err := e.DeleteRecording(deletedID, now); !ok || err != nil {
		t.Fatalf("DeleteRecording = %v, %v", ok, err)
	}
	if err := warmClient.Close(); err != nil {
		t.Fatal(err)
	}

	// Cold candidate: new UDS client and new Service have no seen state.
	coldClient := connect()
	cold := docwriter.New(coldClient, docwriter.WithClock(func() time.Time { return now }))

	_, bridgeErr := coldClient.ReadSnapshot(ctx, kbdoc.DomainID(deletedID), kbdoc.DocMeta, kbdoc.DocMeeting)
	ae := c5dRequireBridgeStatus(t, bridgeErr, http.StatusGone, "recording_deleted")
	if !ae.Deleted() {
		t.Fatalf("bridge error not classified deleted: %v", bridgeErr)
	}
	_, err = cold.ReadRecordingState(ctx, deletedID)
	if !errors.Is(err, docwriter.ErrRecordingDeleted) || !docwriter.IsRecordingDeleted(err) {
		t.Fatalf("cold deleted read = %v, want ErrRecordingDeleted", err)
	}

	// A late upload cannot recreate the tombstone through loadMeta or commit.
	if _, err := cold.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(deletedID), Upload: c5dUpload(2, now),
	}); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("upload after delete = %v, want ErrRecordingDeleted", err)
	}
	if !e.Engine.RecordingCore().Tombstoned(recordingwire.ID(deletedID)) {
		t.Fatal("late upload removed the tombstone")
	}
	if _, ok := e.Store.Recording(deletedID); ok {
		t.Fatal("late upload resurrected the deleted recording")
	}

	// Auxiliary-file reads and writes carry the same classification.
	if _, _, _, err := coldClient.AuxRead(ctx, deletedID, string(recordingwire.FileLive)); err == nil {
		t.Fatal("aux read after delete succeeded")
	} else {
		c5dRequireBridgeStatus(t, err, http.StatusGone, "recording_deleted")
	}
	if _, _, err := coldClient.AuxWrite(ctx, deletedID, string(recordingwire.FileLive),
		[]byte(`{"late":true}`), "", true); err == nil {
		t.Fatal("aux write after delete succeeded")
	} else {
		c5dRequireBridgeStatus(t, err, http.StatusGone, "recording_deleted")
	}

	// Summary reads also propagate the tombstone instead of turning it into
	// exists=false/ErrNotFound and planning a fresh summary write.
	summaries := summarywriter.New(coldClient, nil)
	if err := summaries.ArmMinutes(ctx, deletedID); err == nil {
		t.Fatal("summary arm after delete succeeded")
	} else {
		c5dRequireBridgeStatus(t, err, http.StatusGone, "recording_deleted")
		if errors.Is(err, summarywriter.ErrNotFound) {
			t.Fatalf("summary arm collapsed deletion into ordinary missing: %v", err)
		}
	}

	// A UUID that never existed stays an ordinary 404 and remains creatable.
	_, err = coldClient.ReadSnapshot(ctx, kbdoc.DomainID(createID), kbdoc.DocMeta)
	ae = c5dRequireBridgeStatus(t, err, http.StatusNotFound, string(kbdoc.CodeNotFound))
	if ae.Deleted() || kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("never-existed recording was misclassified: deleted=%v code=%q", ae.Deleted(), kbdoc.ErrorCodeOf(err))
	}
	out, err := cold.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(createID), Upload: c5dUpload(1, now),
	})
	if err != nil || out == nil || !out.Created {
		t.Fatalf("create after ordinary 404 = %+v, %v", out, err)
	}
	if _, ok := e.Store.Recording(createID); !ok {
		t.Fatal("legal create after ordinary 404 did not persist")
	}

	// Expired-but-present keeps its separate retention classification.
	_, err = cold.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(expiredID), Upload: c5dUpload(2, now),
	})
	if !errors.Is(err, docwriter.ErrTranscriptExpired) {
		t.Fatalf("expired upload = %v, want ErrTranscriptExpired", err)
	}
	if docwriter.IsRecordingDeleted(err) {
		t.Fatalf("expired recording classified deleted: %v", err)
	}

	// Delete after the candidate's successful read but before its commit. The
	// commit must return the deletion classification and leave no record.
	resolver.armDeleteOnCommit(commitID, func() { _, _ = e.DeleteRecording(commitID, now) })
	_, err = cold.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(commitID), Upload: c5dUpload(2, now),
	})
	if !docwriter.IsRecordingDeleted(err) {
		t.Fatalf("delete before commit = %v, want deletion classification", err)
	}
	c5dRequireBridgeStatus(t, err, http.StatusGone, "recording_deleted")
	if !e.Engine.RecordingCore().Tombstoned(recordingwire.ID(commitID)) {
		t.Fatal("commit raced delete and removed its tombstone")
	}
	if _, ok := e.Store.Recording(commitID); ok {
		t.Fatal("delete-before-commit was resurrected")
	}

	// A KB outage is 503/unavailable, never missing or deleted, and its internal
	// path/error text is not copied to the extension.
	resolver.unavailable.Store(true)
	defer resolver.unavailable.Store(false)
	_, err = coldClient.ReadSnapshot(ctx, kbdoc.DomainID(createID), kbdoc.DocMeta)
	ae = c5dRequireBridgeStatus(t, err, http.StatusServiceUnavailable, string(kbdoc.CodeUnavailable))
	if ae.Deleted() || kbdoc.ErrorCodeOf(err) != kbdoc.CodeUnavailable {
		t.Fatalf("KB outage misclassified: deleted=%v code=%q", ae.Deleted(), kbdoc.ErrorCodeOf(err))
	}
	if strings.Contains(ae.Message(), "/private/") || strings.Contains(ae.Message(), "permission denied") {
		t.Fatalf("unavailable response leaked host error details: %q", ae.Message())
	}
	if _, err := cold.ReadRecordingState(ctx, createID); errors.Is(err, docwriter.ErrNotFound) ||
		docwriter.IsRecordingDeleted(err) || kbdoc.ErrorCodeOf(err) != kbdoc.CodeUnavailable {
		t.Fatalf("document service collapsed KB outage: %v", err)
	}
}

func c5dSetReadyRoom(t *testing.T, store kbport.Store, id, machine, session string) {
	t.Helper()
	ctx := context.Background()
	did := kbdoc.DomainID(id)
	snap, err := store.ReadSnapshot(ctx, did, kbdoc.DocMeeting)
	if err != nil {
		t.Fatal(err)
	}
	top := map[string]json.RawMessage{}
	var meetingRevision int64
	for _, part := range snap.Parts {
		if part.Kind == kbdoc.DocMeeting {
			meetingRevision = part.Revision
			if len(part.Content) > 0 {
				if err := json.Unmarshal(part.Content, &top); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	room, err := json.Marshal(map[string]any{
		"attendance": "participant", "state": "ready", "started": true,
		"machine_id": machine, "session_id": session,
	})
	if err != nil {
		t.Fatal(err)
	}
	top["room"] = room
	content, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(ctx, kbdoc.Commit{
		DomainID: did, BaseRevision: snap.Revision,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: content, Revision: meetingRevision}},
	}); err != nil {
		t.Fatal(err)
	}
}

func c5dRoomBlock(t *testing.T, store kbport.Store, id string) struct {
	State   string    `json:"state"`
	Problem string    `json:"problem"`
	Machine string    `json:"machine_id"`
	Session string    `json:"session_id"`
	RetryAt time.Time `json:"retry_at"`
} {
	t.Helper()
	part, err := store.ReadPart(context.Background(), kbdoc.DomainID(id), kbdoc.DocMeeting)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(part.Content, &top); err != nil {
		t.Fatal(err)
	}
	var room struct {
		State   string    `json:"state"`
		Problem string    `json:"problem"`
		Machine string    `json:"machine_id"`
		Session string    `json:"session_id"`
		RetryAt time.Time `json:"retry_at"`
	}
	if err := json.Unmarshal(top["room"], &room); err != nil {
		t.Fatal(err)
	}
	return room
}

func TestRecordingC5dRoomStartFailedConditionalCAS(t *testing.T) {
	ctx := context.Background()
	e, _ := hubEngine(t, nil)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, goldenZone)
	base := kbdocadapt.New(e.Engine)
	const (
		basicID  = "6f1c2a3b-0000-4000-8000-000000005d11"
		rebindID = "6f1c2a3b-0000-4000-8000-000000005d12"
		deleteID = "6f1c2a3b-0000-4000-8000-000000005d13"
	)
	for _, id := range []string{basicID, rebindID, deleteID} {
		putRecording(t, e, id, meetingUpload(1, now.Add(-time.Hour), "room CAS"), now)
	}

	t.Run("same ready room only", func(t *testing.T) {
		c5dSetReadyRoom(t, base, basicID, "m1", "s1")
		svc := docwriter.New(base)
		changed, err := svc.MarkRoomStartFailed(ctx, basicID, "m1", "other", now.Add(time.Minute))
		if err != nil || changed {
			t.Fatalf("wrong room mark = %v, %v", changed, err)
		}
		if room := c5dRoomBlock(t, base, basicID); room.State != "ready" || room.Session != "s1" {
			t.Fatalf("wrong room changed state: %+v", room)
		}
		retryAt := now.Add(time.Minute)
		changed, err = svc.MarkRoomStartFailed(ctx, basicID, "m1", "s1", retryAt)
		if err != nil || !changed {
			t.Fatalf("matching room mark = %v, %v", changed, err)
		}
		room := c5dRoomBlock(t, base, basicID)
		if room.State != "unavailable" || room.Problem != "start_failed" || !room.RetryAt.Equal(retryAt) {
			t.Fatalf("marked room = %+v, want unavailable/start_failed at %v", room, retryAt)
		}
		changed, err = svc.MarkRoomStartFailed(ctx, basicID, "m1", "s1", retryAt.Add(time.Minute))
		if err != nil || changed {
			t.Fatalf("second mark = %v, %v; ready condition must be one-shot", changed, err)
		}
	})

	t.Run("concurrent rebind wins over stale mark", func(t *testing.T) {
		c5dSetReadyRoom(t, base, rebindID, "m1", "s1")
		hook := &c5dCommitHookStore{KBDocStore: base}
		var once sync.Once
		hook.beforeCommit = func(c kbdoc.Commit) {
			if string(c.DomainID) != rebindID {
				return
			}
			once.Do(func() { c5dSetReadyRoom(t, base, rebindID, "m1", "s-rebound") })
		}
		svc := docwriter.New(hook)
		changed, err := svc.MarkRoomStartFailed(ctx, rebindID, "m1", "s1", now.Add(time.Minute))
		if err != nil || changed {
			t.Fatalf("stale mark after rebind = %v, %v", changed, err)
		}
		if room := c5dRoomBlock(t, base, rebindID); room.State != "ready" || room.Session != "s-rebound" {
			t.Fatalf("rebound room was overwritten: %+v", room)
		}
	})

	t.Run("delete before commit is not resurrected", func(t *testing.T) {
		c5dSetReadyRoom(t, base, deleteID, "m1", "s1")
		hook := &c5dCommitHookStore{KBDocStore: base}
		var once sync.Once
		hook.beforeCommit = func(c kbdoc.Commit) {
			if string(c.DomainID) != deleteID {
				return
			}
			once.Do(func() { _, _ = e.DeleteRecording(deleteID, now) })
		}
		svc := docwriter.New(hook)
		changed, err := svc.MarkRoomStartFailed(ctx, deleteID, "m1", "s1", now.Add(time.Minute))
		if changed || err == nil {
			t.Fatalf("delete raced room mark: changed=%v err=%v", changed, err)
		}
		if !e.Engine.RecordingCore().Tombstoned(recordingwire.ID(deleteID)) {
			t.Fatal("room CAS removed the tombstone")
		}
		if _, ok := e.Store.Recording(deleteID); ok {
			t.Fatal("room CAS resurrected a deleted recording")
		}
	})
}

func TestRecordingC5dDeletedAfterCandidateProcessRestart(t *testing.T) {
	ctx := context.Background()
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := &kb.Engine{Store: store, Logf: func(string, ...any) {}}
	adapter := kbdocadapt.New(engine)
	dir := t.TempDir()
	kbSocket := filepath.Join(dir, "kb.sock")
	ln, err := net.Listen("unix", kbSocket)
	if err != nil {
		t.Fatal(err)
	}
	handler := meetingbook.NewSessionHandler(
		func(context.Context) (recordingwire.KBDocStore, error) { return adapter, nil },
		func(context.Context) (any, error) { return engine.RecordingCore(), nil },
	)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer kb-grant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

	const id = "6f1c2a3b-0000-4000-8000-000000005d21"
	meta := []byte(`{"id":"` + id + `","name":"Before restart","revision":1,"started_at":"2026-12-23T00:00:00Z","device":"test","kind":"meeting","complete":false}`)
	if _, err := adapter.Commit(ctx, kbdoc.Commit{
		DomainID: kbdoc.DomainID(id), BaseRevision: 0,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: meta}},
	}); err != nil {
		t.Fatal(err)
	}

	stop := func(process *c5dCandidateProcess) {
		t.Helper()
		if err := process.stdin.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-process.exit:
			if err != nil {
				t.Fatalf("candidate exit: %v; stderr=%s", err, process.stderr.String())
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("candidate did not exit; stderr=%s", process.stderr.String())
		}
	}

	firstSocket := filepath.Join(dir, "candidate-1.sock")
	first := startC5dCandidateProcess(t, firstSocket, kbSocket, dir)
	initializeC5dCandidateProcess(t, first)
	if status, body := c5dCandidateHTTP(t, firstSocket, "capture-grant", "full", http.MethodGet,
		"/api/v1/recordings/"+id+"/live", ""); status >= 500 {
		t.Fatalf("warm candidate read = %d %s", status, body)
	}
	stop(first)

	if ok, err := engine.DeleteRecording(id, time.Now().UTC()); !ok || err != nil {
		t.Fatalf("DeleteRecording = %v, %v", ok, err)
	}
	secondSocket := filepath.Join(dir, "candidate-2.sock")
	second := startC5dCandidateProcess(t, secondSocket, kbSocket, dir)
	initializeC5dCandidateProcess(t, second)
	status, body := c5dCandidateHTTP(t, secondSocket, "capture-grant", "full", http.MethodGet,
		"/api/v1/recordings/"+id+"/live", "")
	if status != http.StatusGone || !strings.Contains(string(body), `"recording_deleted"`) {
		t.Fatalf("cold candidate deleted read = %d %s, want 410 recording_deleted", status, body)
	}
	const missing = "6f1c2a3b-0000-4000-8000-000000005d22"
	status, body = c5dCandidateHTTP(t, secondSocket, "capture-grant", "full", http.MethodGet,
		"/api/v1/recordings/"+missing+"/live", "")
	if status != http.StatusNotFound || strings.Contains(string(body), "recording_deleted") {
		t.Fatalf("cold candidate ordinary missing read = %d %s, want 404", status, body)
	}
	stop(second)
}

type c5dCandidateProcess struct {
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *bytes.Buffer
	exit   chan error
}

func startC5dCandidateProcess(t *testing.T, extSocket, kbSocket, dir string) *c5dCandidateProcess {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+12)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "PERSONA_TEST_DATABASE_URL", "PERSONA_EXTENSION_SOCKET",
			"PERSONA_SESSION_BRIDGE_SOCKET", "PERSONA_SESSION_BRIDGE_TOKEN",
			"PERSONA_AUDIO_BRIDGE_SOCKET", "PERSONA_AUDIO_BRIDGE_TOKEN",
			"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET", "PERSONA_TRANSCRIPTION_BRIDGE_TOKEN",
			"PERSONA_RECORDING_CAPTURE_TOKEN":
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"RECORDING_C5C_PROCESS_CHILD=1",
		"PERSONA_EXTENSION_SOCKET="+extSocket,
		"PERSONA_SESSION_BRIDGE_SOCKET="+kbSocket,
		"PERSONA_SESSION_BRIDGE_TOKEN=kb-grant",
		"PERSONA_AUDIO_BRIDGE_SOCKET="+filepath.Join(dir, "audio.sock"),
		"PERSONA_AUDIO_BRIDGE_TOKEN=audio-grant",
		"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET="+filepath.Join(dir, "transcribe.sock"),
		"PERSONA_TRANSCRIPTION_BRIDGE_TOKEN=transcribe-grant",
		"PERSONA_RECORDING_CAPTURE_TOKEN=capture-grant",
	)
	// Reuse the existing linked-extension child entrypoint from the internal test package; only the process handle
	// and wire helpers are duplicated because this external test package cannot refer to that package's types.
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecordingC5cProcessChild$")
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return &c5dCandidateProcess{stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr, exit: exit}
}

func initializeC5dCandidateProcess(t *testing.T, process *c5dCandidateProcess) {
	t.Helper()
	if _, err := io.WriteString(process.stdin, `{"id":"1","method":"initialize","params":{"protocol":1}}`+"\n"); err != nil {
		t.Fatalf("write initialize: %v; stderr=%s", err, process.stderr.String())
	}
	type lineResult struct {
		line []byte
		err  error
	}
	lines := make(chan lineResult, 1)
	go func() {
		line, err := process.stdout.ReadBytes('\n')
		lines <- lineResult{line: line, err: err}
	}()
	select {
	case result := <-lines:
		if result.err != nil {
			t.Fatalf("read initialize: %v; stderr=%s", result.err, process.stderr.String())
		}
		var response struct {
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(result.line, &response); err != nil || len(response.Result) == 0 ||
			(len(response.Error) != 0 && string(response.Error) != "null") {
			t.Fatalf("initialize response = %s, err=%v", result.line, err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("initialize timed out; stderr=%s", process.stderr.String())
	}
}

func c5dCandidateHTTP(t *testing.T, socket, token, role, method, path, body string) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, "http://recording"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if role != "" {
		request.Header.Set("X-Persona-Role", role)
	}
	response, err := (&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, raw
}

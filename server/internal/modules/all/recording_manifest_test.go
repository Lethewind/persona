//go:build !persona_without_recording && !persona_core_only

package all

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type recordingManifestContract struct {
	Permissions struct {
		Hub []string `json:"hub"`
	} `json:"permissions"`
	Contributes struct {
		API []struct {
			ID       string          `json:"id"`
			Prefix   string          `json:"prefix"`
			Routes   []string        `json:"routes"`
			Events   []string        `json:"events"`
			Receipts json.RawMessage `json:"receipts"`
		} `json:"api"`
		Tools    json.RawMessage `json:"tools"`
		MCPTools json.RawMessage `json:"mcp_tools"`
	} `json:"contributes"`
}

func loadRecordingManifestContract(t *testing.T) recordingManifestContract {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate recording manifest test source")
	}
	path := filepath.Join(filepath.Dir(file), "../../../extensions/recording/manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read recording manifest: %v", err)
	}
	var manifest recordingManifestContract
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse recording manifest: %v", err)
	}
	return manifest
}

func TestRecordingManifestExactMigratableRoutes(t *testing.T) {
	manifest := loadRecordingManifestContract(t)
	if got, want := manifest.Permissions.Hub, []string{"kb.read"}; !slices.Equal(got, want) {
		t.Fatalf("hub permissions = %v, want %v", got, want)
	}
	if manifest.Contributes.Tools != nil {
		t.Fatal("recording manifest must not contribute tools during the HTTP cutover")
	}
	if manifest.Contributes.MCPTools != nil {
		t.Fatal("recording manifest must not contribute mcp_tools during the HTTP cutover")
	}
	if len(manifest.Contributes.API) != 1 {
		t.Fatalf("api contributions = %d, want exactly one", len(manifest.Contributes.API))
	}
	api := manifest.Contributes.API[0]
	if api.ID != "recording" || api.Prefix != "recordings" {
		t.Fatalf("api identity = %q/%q, want recording/recordings", api.ID, api.Prefix)
	}
	if !slices.Equal(api.Events, []string{"meeting_live"}) {
		t.Fatalf("api events = %v, want [meeting_live]", api.Events)
	}
	if api.Receipts != nil {
		t.Fatal("recording API receipts must remain host-owned during C5c")
	}

	const prefix = "/api/v1/recordings"
	coreRoutes := make([]string, 0, len(assistantwire.MigratableRecordingRoutes))
	for _, route := range assistantwire.MigratableRecordingRoutes {
		method, path, ok := strings.Cut(route, " ")
		if !ok || (path != prefix && !strings.HasPrefix(path, prefix+"/")) {
			t.Fatalf("core route %q is outside %s", route, prefix)
		}
		suffix := strings.TrimPrefix(path, prefix)
		if suffix == "" {
			suffix = "/"
		}
		coreRoutes = append(coreRoutes, method+" "+suffix)
	}
	manifestRoutes := slices.Clone(api.Routes)
	slices.Sort(coreRoutes)
	slices.Sort(manifestRoutes)
	if len(manifestRoutes) != 25 {
		t.Fatalf("manifest route count = %d, want 25", len(manifestRoutes))
	}
	if !slices.Equal(manifestRoutes, coreRoutes) {
		t.Fatalf("route mismatch\nmanifest: %v\ncore:     %v", manifestRoutes, coreRoutes)
	}
}

const recordingC5cChildEnv = "RECORDING_C5C_PROCESS_CHILD"

// TestRecordingC5cProcessChild is the re-executed extension process. It exits
// directly so testing output cannot corrupt the stdio protocol.
func TestRecordingC5cProcessChild(t *testing.T) {
	if os.Getenv(recordingC5cChildEnv) == "" {
		return
	}
	if err := recordingext.Run(context.Background(), ""); err != nil {
		fmt.Fprintln(os.Stderr, "recording c5c child:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type recordingEmptyListStore struct {
	recordingwire.KBDocStore
	listed chan struct{}
	once   sync.Once
}

func (s *recordingEmptyListStore) List(context.Context, kbdoc.ListQuery) (kbdoc.ListPage, error) {
	s.once.Do(func() { close(s.listed) })
	// Keep the initial recovery scan away from the CAS fixture. All other
	// operations still reach the real adapter and engine.
	return kbdoc.ListPage{}, nil
}

// TestRecordingC5cProcessKBBridge starts the actual linked extension process,
// completes stdio initialization and drives its declared title route through
// a real meetingbook KB-over-UDS handler. It deliberately does not claim extmgr
// grant/revocation coverage: this test owns the Unix listener and bearer token.
func TestRecordingC5cProcessKBBridge(t *testing.T) {
	ctx := context.Background()
	engineStore, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("kb.NewStore: %v", err)
	}
	engine := &kb.Engine{Store: engineStore, Logf: func(string, ...any) {}}
	adapter := kbdocadapt.New(engine)
	store := &recordingEmptyListStore{KBDocStore: adapter, listed: make(chan struct{})}

	dir, err := os.MkdirTemp("", "c5c-it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	kbSocket := filepath.Join(dir, "kb.sock")
	kbListener, err := net.Listen("unix", kbSocket)
	if err != nil {
		t.Fatal(err)
	}
	kbHandler := meetingbook.NewSessionHandler(
		func(context.Context) (recordingwire.KBDocStore, error) { return store, nil },
		func(context.Context) (any, error) { return engine.RecordingCore(), nil },
	)
	kbServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer kb-grant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		kbHandler.ServeHTTP(w, r)
	})}
	go func() { _ = kbServer.Serve(kbListener) }()
	t.Cleanup(func() {
		_ = kbServer.Close()
		_ = kbListener.Close()
	})

	extSocket := filepath.Join(dir, "ext.sock")
	process := startRecordingC5cChild(t, extSocket, kbSocket, dir)
	initializeRecordingC5cChild(t, process)
	select {
	case <-store.listed:
	case <-time.After(20 * time.Second):
		t.Fatalf("extension did not reach KB List over UDS; stderr=%s", process.stderr.String())
	}

	client, err := kbport.NewClient(kbSocket, "kb-grant")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	wrongToken, err := kbport.NewClient(kbSocket, "wrong-grant")
	if err != nil {
		t.Fatal(err)
	}
	defer wrongToken.Close()
	_, err = wrongToken.List(ctx, kbdoc.ListQuery{Limit: 1})
	if bridgeErr := kbport.AsError(err); bridgeErr == nil || bridgeErr.Status() != http.StatusUnauthorized {
		t.Fatalf("wrong KB token error = %v, want bridge 401", err)
	}

	const id = kbdoc.DomainID("11111111-1111-4111-8111-111111111111")
	meta := []byte(`{"id":"11111111-1111-4111-8111-111111111111","name":"Before","revision":1,"started_at":"2026-12-22T00:00:00Z","device":"test","complete":false}`)
	segments := []byte(`[{"start":0,"end":1,"text":"hello"}]`)
	first, err := client.Commit(ctx, kbdoc.Commit{
		DomainID: id, BaseRevision: 0, IdempotencyKey: "c5c-create",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: meta},
			{Kind: kbdoc.DocSegments, Content: segments},
		},
	})
	if err != nil || first.Revision != 1 {
		t.Fatalf("create Commit = %+v, %v", first, err)
	}
	second, err := client.Commit(ctx, kbdoc.Commit{
		DomainID: id, BaseRevision: 1, IdempotencyKey: "c5c-advance",
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: []byte(`[{"start":1,"end":2,"text":"world"}]`)}},
	})
	if err != nil || second.Revision != 2 {
		t.Fatalf("advance Commit = %+v, %v", second, err)
	}
	_, err = client.Commit(ctx, kbdoc.Commit{
		DomainID: id, BaseRevision: 1, IdempotencyKey: "c5c-stale",
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: segments}},
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("stale Commit error = %v, want conflict", err)
	}

	titleBody := `{"title":"Renamed by C5c"}`
	status, _ := recordingC5cHTTP(t, extSocket, "wrong-capture", "", http.MethodPut,
		"/api/v1/recordings/"+string(id)+"/title", titleBody)
	if status != http.StatusUnauthorized {
		t.Fatalf("title with wrong capture token = %d, want 401", status)
	}
	status, _ = recordingC5cHTTP(t, extSocket, "capture-grant", "owner", http.MethodPut,
		"/api/v1/recordings/"+string(id)+"/title", titleBody)
	if status != http.StatusForbidden {
		t.Fatalf("title with forged role = %d, want 403", status)
	}
	status, body := recordingC5cHTTP(t, extSocket, "capture-grant", "full", http.MethodPut,
		"/api/v1/recordings/"+string(id)+"/title", titleBody)
	if status != http.StatusOK {
		t.Fatalf("valid extension title route = %d, body=%s", status, body)
	}
	var renamed struct {
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(body, &renamed); err != nil {
		t.Fatalf("decode title response %q: %v", body, err)
	}
	if renamed.Revision != 3 {
		t.Fatalf("rename revision = %d, want 3; rejected requests must not write", renamed.Revision)
	}
	part, err := client.ReadPart(ctx, id, kbdoc.DocMeta)
	if err != nil {
		t.Fatalf("read renamed meta: %v", err)
	}
	var persisted struct {
		Renamed string `json:"renamed"`
	}
	if err := json.Unmarshal(part.Content, &persisted); err != nil {
		t.Fatalf("decode persisted meta: %v", err)
	}
	if persisted.Renamed != "Renamed by C5c" {
		t.Fatalf("persisted rename = %q", persisted.Renamed)
	}

	if err := process.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-process.exit:
		if err != nil {
			t.Fatalf("extension exit: %v; stderr=%s", err, process.stderr.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("extension did not exit after stdin EOF; stderr=%s", process.stderr.String())
	}
}

type recordingC5cProcess struct {
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *bytes.Buffer
	exit   chan error
}

func startRecordingC5cChild(t *testing.T, extSocket, kbSocket, dir string) *recordingC5cProcess {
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
		recordingC5cChildEnv+"=1",
		"PERSONA_EXTENSION_SOCKET="+extSocket,
		"PERSONA_SESSION_BRIDGE_SOCKET="+kbSocket,
		"PERSONA_SESSION_BRIDGE_TOKEN=kb-grant",
		"PERSONA_AUDIO_BRIDGE_SOCKET="+filepath.Join(dir, "audio.sock"),
		"PERSONA_AUDIO_BRIDGE_TOKEN=audio-grant",
		"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET="+filepath.Join(dir, "transcribe.sock"),
		"PERSONA_TRANSCRIPTION_BRIDGE_TOKEN=transcribe-grant",
		"PERSONA_RECORDING_CAPTURE_TOKEN=capture-grant",
	)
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
	return &recordingC5cProcess{stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr, exit: exit}
}

func initializeRecordingC5cChild(t *testing.T, process *recordingC5cProcess) {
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

func recordingC5cHTTP(t *testing.T, socket, token, role, method, path, body string) (int, []byte) {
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
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, responseBody
}

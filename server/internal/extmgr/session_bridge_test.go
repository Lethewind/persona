package extmgr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

type sessionBridgeHarness struct {
	t      *testing.T
	bridge *sessionBridge
	svc    *meetingsessionapp.Service
	port   *meetingsessionapp.PortAdapter
	path   string
	token  string
}

func newSessionBridgeHarness(t *testing.T) *sessionBridgeHarness {
	t.Helper()
	svc := meetingsessionapp.NewService(nil)
	adapter := meetingsessionapp.NewPortAdapter(svc, nil)
	// A unix socket path holds at most 108 bytes; t.TempDir() adds the full subtest name and the runner's temp
	// number. Keep the harness socket path short.
	dir, err := os.MkdirTemp("", "sbr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	b, err := startSessionBridge(path, adapter, nil, "recording")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	_, token := b.issue("recording")
	return &sessionBridgeHarness{t: t, bridge: b, svc: svc, port: adapter, path: path, token: token}
}

func (h *sessionBridgeHarness) client(t *testing.T, token string) *sessionport.Client {
	t.Helper()
	c, err := sessionport.NewClient(h.path, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestSessionBridgeAllMethodsReachResidentService(t *testing.T) {
	h := newSessionBridgeHarness(t)
	c := h.client(t, h.token)
	ctx := context.Background()
	machine, session, domain := "machine-1", "session-turn", "recording-1"

	sentAt, err := c.SessionTurnSent(ctx, machine, session, domain, false)
	if err != nil || sentAt.IsZero() {
		t.Fatalf("TurnSent = %v, %v", sentAt, err)
	}
	if running, err := c.SessionTurnRunning(ctx, machine, session); err != nil || !running {
		t.Fatalf("TurnRunning = %v, %v", running, err)
	}
	if running, err := c.SessionTurnAgentRunning(ctx, machine); err != nil || !running {
		t.Fatalf("TurnAgentRunning = %v, %v", running, err)
	}
	c.SessionTurnUnsent(machine, session, sentAt)
	if running, err := c.SessionTurnRunning(ctx, machine, session); err != nil || running {
		t.Fatalf("TurnRunning after Unsent = %v, %v", running, err)
	}

	sentAt, err = c.SessionTurnSent(ctx, machine, session, domain, true)
	if err != nil {
		t.Fatal(err)
	}
	if !h.svc.TurnStarted(machine, session, false) {
		t.Fatal("direct TurnStarted did not begin the marked turn")
	}
	stopped := c.SessionTurnStopped(machine, session, sentAt.Add(time.Second), "done", false)
	if !stopped {
		t.Fatal("TurnStopped did not end the open turn")
	}
	if running, err := c.SessionTurnRunning(ctx, machine, session); err != nil || running {
		t.Fatalf("TurnRunning after Stop = %v, %v", running, err)
	}

	rollback := c.SessionJustMeMark(machine, "session-justme")
	if !h.svc.JustMeNow(machine, "session-justme") {
		t.Fatal("JustMeMark did not reach the resident book")
	}
	rollback()
	if h.svc.JustMeNow(machine, "session-justme") {
		t.Fatal("JustMe rollback did not restore the book")
	}
	rollback() // idempotent on the client too
	if got := len(h.bridge.marks); got != 0 {
		t.Fatalf("outstanding marks = %d, want 0", got)
	}

	if err := c.GuestSetRoom(ctx, machine, "room-1", domain, "read", "write"); err != nil {
		t.Fatalf("GuestSetRoom: %v", err)
	}
	if tools, guest, err := c.GuestOf(ctx, machine, "room-1"); err != nil || !guest || len(tools) != 2 {
		t.Fatalf("GuestOf = %v, %v, %v", tools, guest, err)
	}
	if room, found, err := c.RoomOf(ctx, machine, "room-1"); err != nil || !found || room != domain {
		t.Fatalf("RoomOf = %q, %v, %v", room, found, err)
	}
	if !c.IsRoom("room-1") {
		t.Fatal("IsRoom = false after GuestSetRoom")
	}
	if err := c.GuestDrop(ctx, "room-1"); err != nil {
		t.Fatalf("GuestDrop: %v", err)
	}
	if _, guest, err := c.GuestOf(ctx, machine, "room-1"); err != nil || guest {
		t.Fatalf("GuestOf after Drop: guest=%v err=%v", guest, err)
	}
	if c.IsRoom("room-1") {
		t.Fatal("IsRoom stayed true after GuestDrop")
	}
}

func TestSessionBridgeAuthRotationAndRevocation(t *testing.T) {
	h := newSessionBridgeHarness(t)
	ctx := context.Background()

	for _, token := range []string{"", "wrong-token"} {
		status := sessionBridgeRawCall(t, h.path, token, "/session/room/is", []byte(`{"session":"s"}`))
		if status != http.StatusUnauthorized {
			t.Fatalf("raw status with token %q = %d, want 401", token, status)
		}
	}

	oldClient := h.client(t, h.token)
	newPath, newToken := h.bridge.issue("recording")
	if newPath != h.path || newToken == "" || newToken == h.token {
		t.Fatalf("rotation returned path %q token len %d", newPath, len(newToken))
	}
	if _, err := oldClient.SessionTurnRunning(ctx, "m", "s"); err == nil || sessionport.AsError(err) == nil ||
		!sessionport.AsError(err).Unauthorized() {
		t.Fatalf("old token after rotation err = %v, want unauthorized", err)
	}
	newClient := h.client(t, newToken)
	if _, err := newClient.SessionTurnRunning(ctx, "m", "s"); err != nil {
		t.Fatalf("new token: %v", err)
	}

	// A mark made by the old generation is removed when its grant rotates.
	_ = newClient.SessionJustMeMark("m", "mark-session")
	if got := len(h.bridge.marks); got != 1 {
		t.Fatalf("marks before revoke = %d, want 1", got)
	}
	h.bridge.revokeExtension("recording")
	if got := len(h.bridge.marks); got != 0 {
		t.Fatalf("marks after revoke = %d, want 0", got)
	}
	if _, err := newClient.SessionTurnRunning(ctx, "m", "s"); err == nil ||
		!sessionport.AsError(err).Unauthorized() {
		t.Fatalf("revoked token err = %v, want unauthorized", err)
	}
}

func (h *sessionBridgeHarness) marksSnapshot() map[string]sessionMark {
	h.bridge.mu.Lock()
	defer h.bridge.mu.Unlock()
	out := make(map[string]sessionMark, len(h.bridge.marks))
	for id, mark := range h.bridge.marks {
		out[id] = mark
	}
	return out
}

func (h *sessionBridgeHarness) onlyMarkID(t *testing.T) string {
	t.Helper()
	marks := h.marksSnapshot()
	if len(marks) != 1 {
		t.Fatalf("marks = %d, want 1", len(marks))
	}
	for id := range marks {
		return id
	}
	return ""
}

func TestSessionBridgeJustMeReleaseIsGrantScopedAndIdempotent(t *testing.T) {
	h := newSessionBridgeHarness(t)
	c := h.client(t, h.token)
	machine, session := "machine-release", "session-release"
	rollback, release := c.SessionJustMeMarkLease(machine, session)
	if !h.svc.JustMeNow(machine, session) {
		t.Fatal("mark did not reach the resident book")
	}
	markID := h.onlyMarkID(t)

	_, otherToken := h.bridge.issue("other-consumer")
	body := []byte(fmt.Sprintf(`{"mark_id":%q}`, markID))
	if status := sessionBridgeRawCall(t, h.path, otherToken, "/session/justme/release", body); status != http.StatusNotFound {
		t.Fatalf("cross-grant release status = %d, want 404", status)
	}
	if len(h.marksSnapshot()) != 1 || !h.svc.JustMeNow(machine, session) {
		t.Fatal("cross-grant release removed or rolled back the mark")
	}

	if status := sessionBridgeRawCall(t, h.path, h.token, "/session/justme/release", body); status != http.StatusOK {
		t.Fatalf("owner release status = %d, want 200", status)
	}
	if len(h.marksSnapshot()) != 0 {
		t.Fatal("release retained the mark handle")
	}
	if !h.svc.JustMeNow(machine, session) {
		t.Fatal("release invoked the Service rollback")
	}

	// The client's shared once makes the late rollback a no-op, and the server
	// treats retries and unknown ids as successful.
	release()
	rollback()
	if !h.svc.JustMeNow(machine, session) {
		t.Fatal("rollback after release changed the resident book")
	}
	for _, path := range []string{"/session/justme/release", "/session/justme/rollback"} {
		if status := sessionBridgeRawCall(t, h.path, h.token, path, body); status != http.StatusOK {
			t.Fatalf("retry %s status = %d, want 200", path, status)
		}
	}
	missing := []byte(`{"mark_id":"does-not-exist"}`)
	if status := sessionBridgeRawCall(t, h.path, h.token, "/session/justme/release", missing); status != http.StatusOK {
		t.Fatalf("missing mark release status = %d, want 200", status)
	}
	if status := sessionBridgeRawCall(t, h.path, h.token, "/session/justme/release", []byte(`{}`)); status != http.StatusBadRequest {
		t.Fatalf("empty mark id status = %d, want 400", status)
	}
}

func TestSessionBridgeJustMeMarksSameSessionAreIndependent(t *testing.T) {
	h := newSessionBridgeHarness(t)
	c := h.client(t, h.token)
	machine, session := "machine-replace", "session-replace"
	var seqs []uint64
	var rollbacks []func()
	var lastSeq uint64
	for i := 0; i < 3; i++ {
		rollbacks = append(rollbacks, c.SessionJustMeMark(machine, session))
		marks := h.marksSnapshot()
		if len(marks) != i+1 {
			t.Fatalf("mark %d left %d entries, want %d", i+1, len(marks), i+1)
		}
		for _, mark := range marks {
			if mark.machine != machine || mark.session != session {
				t.Fatalf("mark identity = %q/%q", mark.machine, mark.session)
			}
			if mark.seq > lastSeq {
				seqs = append(seqs, mark.seq)
				lastSeq = mark.seq
			}
		}
	}
	if seqs[0] >= seqs[1] || seqs[1] >= seqs[2] {
		t.Fatalf("mark sequences not increasing: %v", seqs)
	}

	before := h.marksSnapshot()
	var secondID string
	for id, mark := range before {
		if mark.seq == seqs[1] {
			secondID = id
		}
	}
	rollbacks[1]()
	after := h.marksSnapshot()
	if len(after) != 2 {
		t.Fatalf("rollback one mark left %d entries, want 2", len(after))
	}
	if _, ok := after[secondID]; ok {
		t.Fatal("rolled-back mark id is still retained")
	}
	for id := range before {
		if id != secondID {
			if _, ok := after[id]; !ok {
				t.Fatalf("rollback removed unrelated mark %q", id)
			}
		}
	}
}

// controlledJustMeBackend holds the first mark after its backend entry until
// the test lets it finish, so the second request installs first.
type controlledJustMeBackend struct {
	sessionBridgeBackend
	firstStarted chan struct{}
	releaseFirst chan struct{}
	releaseOnce  sync.Once
	calls        atomic.Int32

	mu      sync.Mutex
	active  map[int]bool
	settled []int
}

func (b *controlledJustMeBackend) SessionJustMeMark(machine, session string) func() {
	rollback, _ := b.SessionJustMeMarkE(machine, session)
	return rollback
}

func (b *controlledJustMeBackend) SessionJustMeMarkE(_, _ string) (func(), error) {
	n := int(b.calls.Add(1))
	if n == 1 {
		close(b.firstStarted)
		<-b.releaseFirst
	}
	b.mu.Lock()
	if b.active == nil {
		b.active = map[int]bool{}
	}
	b.active[n] = true
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.active, n)
			b.settled = append(b.settled, n)
			b.mu.Unlock()
		})
	}, nil
}

func (b *controlledJustMeBackend) releaseFirstMark() {
	b.releaseOnce.Do(func() { close(b.releaseFirst) })
}

func (b *controlledJustMeBackend) settlement() (active map[int]bool, settled []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	active = make(map[int]bool, len(b.active))
	for id := range b.active {
		active[id] = true
	}
	return active, append([]int(nil), b.settled...)
}

func TestSessionBridgeConcurrentMarksSameSessionKeepBothHandles(t *testing.T) {
	svc := meetingsessionapp.NewService(nil)
	adapter := meetingsessionapp.NewPortAdapter(svc, nil)
	backend := &controlledJustMeBackend{
		sessionBridgeBackend: adapter,
		firstStarted:         make(chan struct{}),
		releaseFirst:         make(chan struct{}),
	}
	path := filepath.Join(t.TempDir(), "session.sock")
	b, err := startSessionBridge(path, backend, nil, "recording")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	_, token := b.issue("recording")
	h := &sessionBridgeHarness{t: t, bridge: b, svc: svc, port: adapter, path: path, token: token}
	t.Cleanup(backend.releaseFirstMark)

	firstClient := h.client(t, token)
	secondClient := h.client(t, token)
	machine, session := "machine-concurrent", "session-concurrent"
	firstRollback := make(chan func(), 1)
	go func() { firstRollback <- firstClient.SessionJustMeMark(machine, session) }()
	<-backend.firstStarted

	// The second mark completes and registers while the first is still held
	// inside the backend.
	rollbackSecond := secondClient.SessionJustMeMark(machine, session)
	secondMarks := h.marksSnapshot()
	if len(secondMarks) != 1 {
		t.Fatalf("second mark left %d entries, want 1", len(secondMarks))
	}
	var secondID string
	for id := range secondMarks {
		secondID = id
	}

	backend.releaseFirstMark()
	rollbackFirst := <-firstRollback
	bothMarks := h.marksSnapshot()
	if len(bothMarks) != 2 {
		t.Fatalf("overlapping marks left %d entries, want 2", len(bothMarks))
	}
	if _, ok := bothMarks[secondID]; !ok {
		t.Fatal("the late first mark deleted the second request's handle")
	}

	rollbackSecond()
	active, settled := backend.settlement()
	if len(settled) != 1 || settled[0] != 2 || len(active) != 1 || !active[1] || active[2] {
		t.Fatalf("after second rollback: active=%v settled=%v", active, settled)
	}

	rollbackFirst()
	active, settled = backend.settlement()
	if len(settled) != 2 || active[1] || active[2] {
		t.Fatalf("after first rollback: active=%v settled=%v", active, settled)
	}
}

func TestSessionBridgeJustMeMarkLimitIsPerGrant(t *testing.T) {
	h := newSessionBridgeHarness(t)
	c := h.client(t, h.token)
	machine := "machine-limit"
	for i := 0; i < sessionBridgeMaxMarksPerGrant; i++ {
		_ = c.SessionJustMeMark(machine, fmt.Sprintf("session-%02d", i))
	}
	if got := len(h.marksSnapshot()); got != sessionBridgeMaxMarksPerGrant {
		t.Fatalf("marks at limit = %d, want %d", got, sessionBridgeMaxMarksPerGrant)
	}

	_ = c.SessionJustMeMark(machine, "overflow")
	marks := h.marksSnapshot()
	if got := len(marks); got != sessionBridgeMaxMarksPerGrant {
		t.Fatalf("marks after overflow = %d, want %d", got, sessionBridgeMaxMarksPerGrant)
	}
	foundOldest, foundOverflow := false, false
	for _, mark := range marks {
		if mark.session == "session-00" {
			foundOldest = true
		}
		if mark.session == "overflow" {
			foundOverflow = true
		}
	}
	if foundOldest || !foundOverflow {
		t.Fatalf("eviction kept oldest=%v and overflow=%v", foundOldest, foundOverflow)
	}

	_, otherToken := h.bridge.issue("other-consumer")
	other := h.client(t, otherToken)
	_ = other.SessionJustMeMark(machine, "other-grant")
	var own, otherGrants int
	for _, mark := range h.marksSnapshot() {
		switch mark.grant.extID {
		case "recording":
			own++
		case "other-consumer":
			otherGrants++
		}
	}
	if own != sessionBridgeMaxMarksPerGrant || otherGrants != 1 {
		t.Fatalf("marks by grant = recording %d, other %d", own, otherGrants)
	}
}

type failingJustMeBackend struct {
	sessionBridgeBackend
	err error
}

func (b failingJustMeBackend) SessionJustMeMarkE(string, string) (func(), error) {
	return nil, b.err
}

func TestSessionBridgeJustMeMarkFailureIsNotAcked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.sock")
	backend := failingJustMeBackend{err: errors.New("settings unavailable")}
	b, err := startSessionBridge(path, backend, nil, "recording")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	_, token := b.issue("recording")
	body := []byte(`{"machine":"m","session":"s"}`)
	if status := sessionBridgeRawCall(t, path, token, "/session/justme/mark", body); status != http.StatusInternalServerError {
		t.Fatalf("mark status = %d, want 500; the extension must refuse the send", status)
	}
	b.mu.Lock()
	marks := len(b.marks)
	b.mu.Unlock()
	if marks != 0 {
		t.Fatal("a failed backend mark installed a bridge rollback handle")
	}
}

func TestSessionBridgeConsumersFailClosed(t *testing.T) {
	svc := meetingsessionapp.NewService(nil)
	adapter := meetingsessionapp.NewPortAdapter(svc, nil)
	path := filepath.Join(t.TempDir(), "session.sock")
	b, err := startSessionBridge(path, adapter, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)

	spec := host.Spec{}
	(&Manager{sessionBridge: b}).bindSessionBridge("recording", &spec)
	if spec.StartEnv != nil || spec.Observe != nil {
		t.Fatal("bridge without allowed consumers granted a token")
	}
}

func TestBridgeConsumers(t *testing.T) {
	consumers := newBridgeConsumers(" recording ", "", "\t", "other")
	if !consumers.allows("recording") || !consumers.allows("other") {
		t.Fatalf("trimmed consumers not allowed: %#v", consumers)
	}
	if consumers.allows("") || consumers.allows(" recording ") {
		t.Fatal("empty or untrimmed id matched")
	}
	if newBridgeConsumers().allows("recording") {
		t.Fatal("empty consumer set failed closed")
	}
}

func TestSessionBridgeAllowlistAndRunObserver(t *testing.T) {
	h := newSessionBridgeHarness(t)
	m := &Manager{sessionBridge: h.bridge}

	other := host.Spec{}
	m.bindSessionBridge("other", &other)
	if other.StartEnv != nil || other.Observe != nil {
		t.Fatal("non-recording extension received a session grant")
	}

	approved := host.Spec{}
	m.bindSessionBridge("recording", &approved)
	if approved.StartEnv == nil || approved.Observe == nil {
		t.Fatal("recording run was not bound")
	}
	env := approved.StartEnv()
	var socket, token string
	for _, entry := range env {
		if len(entry) > len(sessionBridgeSocketEnv)+1 && entry[:len(sessionBridgeSocketEnv)+1] == sessionBridgeSocketEnv+"=" {
			socket = entry[len(sessionBridgeSocketEnv)+1:]
		}
		if len(entry) > len(sessionBridgeTokenEnv)+1 && entry[:len(sessionBridgeTokenEnv)+1] == sessionBridgeTokenEnv+"=" {
			token = entry[len(sessionBridgeTokenEnv)+1:]
		}
	}
	if socket != h.path || token == "" {
		t.Fatalf("injected socket=%q token empty=%v", socket, token == "")
	}
	approved.Observe.Run(host.RunExit, "exit")
	client := h.client(t, token)
	if _, err := client.SessionTurnRunning(context.Background(), "m", "s"); err == nil ||
		!sessionport.AsError(err).Unauthorized() {
		t.Fatalf("token after run exit err = %v, want unauthorized", err)
	}
}

func TestSessionBridgeConcurrentUse(t *testing.T) {
	h := newSessionBridgeHarness(t)
	c := h.client(t, h.token)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			machine := "machine"
			session := "room"
			if err := c.GuestSetRoom(ctx, machine, session, "rec", "read"); err != nil {
				t.Errorf("GuestSetRoom: %v", err)
				return
			}
			if _, _, err := c.GuestOf(ctx, machine, session); err != nil {
				t.Errorf("GuestOf: %v", err)
			}
			_ = c.IsRoom(session)
		}(i)
	}
	wg.Wait()
}

func TestMeetingSessionHotPathStaysInProcessAfterBridgeClose(t *testing.T) {
	h := newSessionBridgeHarness(t)
	h.bridge.Close()

	ctx := context.Background()
	svc := h.svc
	if _, err := svc.TurnSent(ctx, "m", "s", "rec", true); err != nil {
		t.Fatal(err)
	}
	if running, err := svc.TurnRunning(ctx, "m", "s"); err != nil || !running {
		t.Fatalf("direct TurnRunning = %v, %v", running, err)
	}
	rollback := svc.JustMeMark("m", "just")
	if !svc.JustMeNow("m", "just") {
		t.Fatal("direct JustMeNow missed the mark")
	}
	rollback()
	if err := svc.PutGuest(ctx, "room", meetingsessionwire.GuestRecord{
		MachineID: "m", Kind: meetingsessionwire.GuestKindMeeting, DomainID: "rec",
	}); err != nil {
		t.Fatal(err)
	}
	if tools, guest, err := svc.GuestOf(ctx, "m", "room"); err != nil || !guest || tools != nil {
		t.Fatalf("direct GuestOf = %v, %v, %v", tools, guest, err)
	}
	if room, ok, err := svc.RoomOf(ctx, "m", "room"); err != nil || !ok || room != "rec" {
		t.Fatalf("direct RoomOf = %q, %v, %v", room, ok, err)
	}
	if !svc.IsRoom("room") {
		t.Fatal("direct IsRoom = false")
	}
	svc.ProjectCaptureUpsert(meetingsessionwire.CaptureProjection{
		DomainID: "rec", Title: "Meeting", State: meetingsessionwire.CaptureStateActive,
	})
	if active := svc.ActiveCaptures(""); len(active) != 1 || active[0].DomainID != "rec" {
		t.Fatalf("direct ActiveCaptures = %+v", active)
	}
}

func sessionBridgeRawCall(t *testing.T, socketPath, token, path string, body []byte) int {
	t.Helper()
	dial := (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "unix", socketPath)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://persona-session-bridge"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	return res.StatusCode
}

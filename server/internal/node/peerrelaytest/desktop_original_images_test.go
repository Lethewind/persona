//go:build !windows

package peerrelaytest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func writeDesktopSessionIndex(t *testing.T, appDir, localID, sid, cwd string) {
	t.Helper()
	dir := filepath.Join(appDir, "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(
		`{"sessionId":"local_%s","cliSessionId":%q,"isArchived":false,"priorCliSessionIds":[],"title":"desktop","cwd":%q}`,
		localID, sid, cwd,
	)
	if err := os.WriteFile(filepath.Join(dir, "local_"+localID+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeDesktopClaudeSessionFile(home, sid, sock string) error {
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, strconv.Itoa(os.Getpid())+".json")
	rec := map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           sid,
		"cwd":                 home,
		"kind":                "interactive",
		"entrypoint":          "claude-desktop-3p",
		"status":              "idle",
		"startedAt":           time.Now().Add(-time.Minute).UnixMilli(),
		"messagingSocketPath": sock,
		"peerProtocol":        1,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// TestDesktopClaudeSendOutsideAnnotatesValidatedOriginalImagePaths verifies that
// sending images through the Claude Desktop open-and-send path
// (sendThroughDesktopApp) records validated original[<idx>]:<path> metadata
// once inside the single <attached_images> block while dropping invalid or
// out-of-bounds original_path values, and keeps subsequent non-desktop sends clean.
func TestDesktopClaudeSendOutsideAnnotatesValidatedOriginalImagePaths(t *testing.T) {
	if !desktop.OpensOnThisPlatform() {
		t.Skipf("Claude Desktop background open is disabled on %s", runtime.GOOS)
	}

	h := startAttachedNode(t)
	const (
		sid     = "33333333-3333-4333-8333-333333333333"
		localID = "eeeeeeee-0000-4000-8000-000000000041"
	)

	desktopDir := filepath.Join(h.home, "Claude-test")
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string { return []string{desktopDir} }))
	t.Cleanup(desktop.OverrideOpenWaitsForTest(5*time.Second, 500*time.Millisecond))

	inbox := startFakePeerInbox(t, h.home, sid)
	writeDesktopSessionIndex(t, desktopDir, localID, sid, h.home)

	// Valid original inside the node's controlled uploads directory (<nodeDir>/uploads/).
	nodeDir := filepath.Join(h.home, "p")
	uploadsDir := filepath.Join(nodeDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	validOrig := filepath.Join(uploadsDir, "full-res.png")
	if err := os.WriteFile(validOrig, []byte("original-png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Out-of-bounds path outside controlled attachment roots must be dropped.
	outsideOrig := filepath.Join(h.home, "secret-outside.png")
	if err := os.WriteFile(outsideOrig, []byte("outside-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	opened := make(chan string, 2)
	t.Cleanup(desktop.OverrideOpenLinkForTest(func(_ context.Context, link string) error {
		opened <- link
		return writeDesktopClaudeSessionFile(h.home, sid, inbox.sock)
	}))

	pngB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var out map[string]any
	if err := h.manager.Call(ctx, "session.send", map[string]any{
		"session_id":    sid,
		"client_msg_id": "desktop-orig-1",
		"text":          "inspect desktop screenshots",
		"images": []proto.Image{
			{Mime: "image/png", Data: pngB64, OriginalPath: validOrig},
			{Mime: "image/png", Data: pngB64, OriginalPath: outsideOrig},
			{Mime: "image/png", Data: pngB64, OriginalPath: filepath.Join(uploadsDir, "missing.png")},
		},
	}, &out); err != nil {
		t.Fatalf("desktop session.send failed: %v", err)
	}

	select {
	case link := <-opened:
		wantLink := "claude://claude.ai/epitaxy/local_" + localID
		if link != wantLink {
			t.Fatalf("opened link = %q, want %q", link, wantLink)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected sendThroughDesktopApp to open desktop link and send into the opened session")
	}

	inbox.mu.Lock()
	if len(inbox.msgs) != 1 {
		inbox.mu.Unlock()
		t.Fatalf("inbox received %d messages, want 1", len(inbox.msgs))
	}
	firstContent := inbox.msgs[0]
	inbox.mu.Unlock()

	if count := strings.Count(firstContent, "<attached_images>"); count != 1 {
		t.Fatalf("expected exactly one <attached_images> block, got %d:\n%s", count, firstContent)
	}
	wantOrigLine := "original[0]:" + filepath.Clean(validOrig)
	if count := strings.Count(firstContent, wantOrigLine); count != 1 {
		t.Fatalf("expected %q once in desktop payload, got %d:\n%s", wantOrigLine, count, firstContent)
	}
	if strings.Contains(firstContent, outsideOrig) || strings.Contains(firstContent, "original[1]:") {
		t.Fatalf("out-of-bounds original_path must be dropped:\n%s", firstContent)
	}
	if strings.Contains(firstContent, "missing.png") || strings.Contains(firstContent, "original[2]:") {
		t.Fatalf("missing original_path must be dropped:\n%s", firstContent)
	}
	originals := transcript.ParseAttachedImageOriginals(firstContent)
	if len(originals) != 1 || originals[0] != filepath.Clean(validOrig) {
		t.Fatalf("ParseAttachedImageOriginals = %v, want map[0:%s]", originals, filepath.Clean(validOrig))
	}

	// Verify bare saved model image paths appear before original[0]:<path> inside the single block.
	openIdx := strings.Index(firstContent, "<attached_images>\n")
	closeIdx := strings.Index(firstContent, "\n</attached_images>")
	if openIdx < 0 || closeIdx <= openIdx {
		t.Fatalf("malformed <attached_images> block:\n%s", firstContent)
	}
	blockLines := strings.Split(strings.TrimSpace(firstContent[openIdx+len("<attached_images>\n"):closeIdx]), "\n")
	if len(blockLines) != 4 {
		t.Fatalf("expected 3 saved model paths + 1 original metadata line, got %d lines: %v", len(blockLines), blockLines)
	}
	for i := range 3 {
		if !strings.HasPrefix(blockLines[i], "/") || strings.HasPrefix(blockLines[i], "original[") {
			t.Fatalf("line %d should be a bare saved model path, got %q", i, blockLines[i])
		}
	}
	if blockLines[3] != wantOrigLine {
		t.Fatalf("last line = %q, want %q", blockLines[3], wantOrigLine)
	}

	// A follow-up send now hits the live outside path directly (no second desktop open) and must
	// still annotate validated originals once without duplication.
	if err := h.manager.Call(ctx, "session.send", map[string]any{
		"session_id":    sid,
		"client_msg_id": "desktop-orig-2",
		"text":          "follow-up live send",
		"images": []proto.Image{
			{Mime: "image/png", Data: pngB64, OriginalPath: validOrig},
		},
	}, &out); err != nil {
		t.Fatalf("follow-up live session.send failed: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("follow-up send should not reopen desktop link, got %q", <-opened)
	}
	inbox.mu.Lock()
	if len(inbox.msgs) != 2 {
		inbox.mu.Unlock()
		t.Fatalf("inbox received %d messages after follow-up, want 2", len(inbox.msgs))
	}
	secondContent := inbox.msgs[1]
	inbox.mu.Unlock()
	if count := strings.Count(secondContent, wantOrigLine); count != 1 {
		t.Fatalf("expected %q once in follow-up payload, got %d:\n%s", wantOrigLine, count, secondContent)
	}
	if count := strings.Count(secondContent, "<attached_images>"); count != 1 {
		t.Fatalf("expected one <attached_images> block in follow-up payload, got %d:\n%s", count, secondContent)
	}
}

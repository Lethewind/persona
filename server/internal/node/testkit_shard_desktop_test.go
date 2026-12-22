package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal desktop helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func desktopTimes(focused, turnEdge int64) string {
	return fmt.Sprintf(`,"lastFocusedAt":%d,"lastTurnEdgeAt":%d`, focused, turnEdge)
}

// attended has the desktop app in front with someone at it (true) or not, for the test.
func attended(t *testing.T, v *bool) {
	t.Helper()
	old := claudeAppAttended
	claudeAppAttended = func() bool { return *v }
	t.Cleanup(func() { claudeAppAttended = old })
}

// appDoc is a Herdr app layout document: one space for folder with one tab holding t1, plus a key the node does not
// know, which an edit must keep.
func appDoc(folder string) map[string]any {
	return map[string]any{"spaces": []any{map[string]any{"id": "S1", "name": "", "folder": folder, "tabs": []any{
		map[string]any{"id": "T1", "name": "", "root": map[string]any{"id": "T1", "type": "row", "children": []any{
			map[string]any{"id": "P1", "type": "block", "content": map[string]any{"terminal": "t1"}},
		}}},
	}}}, "sidebar": map[string]any{"width": 240}}
}

// useDesktopDirs points the desktop app's data directories at two under a test directory: the first-party app's and
// the third-party build's.
func useDesktopDirs(t *testing.T) (first, third string) {
	t.Helper()
	base := t.TempDir()
	first, third = filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")
	old, oldOpens := claudeDesktopDirs, claudeDesktopOpens
	claudeDesktopDirs = func(string) []string { return []string{first, third} }
	claudeDesktopOpens = true // the Mac's app, on any system the tests run on
	t.Cleanup(func() { claudeDesktopDirs, claudeDesktopOpens = old, oldOpens })
	return first, third
}

// writeDesktopEntry writes one session of the desktop app's index under appDir (extra: more JSON fields, or "").
func writeDesktopEntry(t *testing.T, appDir, name, transcript string, archived bool, prior []string, extra string) string {
	t.Helper()
	dir := filepath.Join(appDir, "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	priorJSON, _ := json.Marshal(prior)
	body := fmt.Sprintf(`{"sessionId":"local_%s","cliSessionId":%q,"isArchived":%v,"priorCliSessionIds":%s,"title":"t","cwd":"/src/app"%s}`,
		name, transcript, archived, priorJSON, extra)
	p := filepath.Join(dir, "local_"+name+".json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func startDesktop(t *testing.T, n *Node, params map[string]any) (proto.Session, error) {
	t.Helper()
	b, _ := json.Marshal(params)
	res, err := n.handle(context.Background(), "session.start", b)
	if err != nil {
		return proto.Session{}, err
	}
	out, _ := json.Marshal(res)
	var r struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return r.Session, nil
}

func (a *fakeDesktopApp) inbox(id string) *fakeInbox {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inboxes[id]
}

func (a *fakeDesktopApp) opened() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.links...)
}

func (a *fakeDesktopApp) seeded() []fakeSeed {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]fakeSeed(nil), a.seeds...)
}

func (a *fakeDesktopApp) importedMode(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.modes[id]
}

func newFakeDesktopApp(t *testing.T, home string) *fakeDesktopApp {
	t.Helper()
	_, third := useDesktopDirs(t)
	if err := os.MkdirAll(filepath.Join(third, "claude-code-sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := &fakeDesktopApp{t: t, home: home, index: third, inboxes: map[string]*fakeInbox{}, modes: map[string]string{}}
	oldSeed, oldOpen := seedDesktopSession, openDesktopLink
	seedDesktopSession = func(_ context.Context, claude, dir, id, title string) error {
		a.mu.Lock()
		a.seeds = append(a.seeds, fakeSeed{claude, dir, id, title})
		a.mu.Unlock()
		writeTranscript(t, home, dir, id, time.Now(),
			fmt.Sprintf(`{"type":"custom-title","customTitle":%q,"sessionId":%q}`, title, id),
			fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":"2026-11-12T09:00:00Z","cwd":%q,"sessionId":%q,"message":{"role":"user","content":"<command-name>/rename</command-name>"}}`, dir, id))
		return nil
	}
	openDesktopLink = func(_ context.Context, link string) error {
		a.mu.Lock()
		a.links = append(a.links, link)
		noImport, spare := a.noImport, a.spareOnImport
		a.mu.Unlock()
		switch {
		case strings.HasPrefix(link, "claude://resume?session="):
			id := strings.TrimPrefix(link, "claude://resume?session=")
			mode, inbox, dir := importedDesktopMode(t, findTranscript(t, home, id)), (*fakeInbox)(nil), ""
			if spare { // spareOnImport: the app starts the session's claude as it imports it, a spare until a turn (#37657)
				inbox = newFakeInbox(t, findTranscript(t, home, id))
				writeOutsideClaude(t, home, id, "claude-desktop-3p", "idle", inbox, map[string]any{"spare": true})
			}
			a.mu.Lock()
			a.modes[id], a.inboxes[id] = mode, cmp.Or(inbox, a.inboxes[id])
			for _, s := range a.seeds {
				if s.id == id {
					dir = s.dir
				}
			}
			a.mu.Unlock()
			if !noImport {
				writeDesktopEntry(t, a.index, id, id, false, nil, fmt.Sprintf(`,"cwd":%q`, dir))
			}
		case strings.HasPrefix(link, "claude://claude.ai/epitaxy/local_") && !spare: // a spare already runs its claude
			id := strings.TrimPrefix(link, "claude://claude.ai/epitaxy/local_")
			inbox := newFakeInbox(t, findTranscript(t, home, id))
			a.mu.Lock()
			a.inboxes[id] = inbox
			a.mu.Unlock()
			go func() {
				time.Sleep(200 * time.Millisecond) // sleep-ok: the app takes a moment to start the session's claude
				writeOutsideClaude(t, home, id, "claude-desktop-3p", "idle", inbox, nil)
			}()
		}
		return nil
	}
	t.Cleanup(func() { seedDesktopSession, openDesktopLink = oldSeed, oldOpen })
	return a
}

// fakeDesktopApp stands in for Claude's desktop app and the CLI that writes a new session: seeds records what the CLI
// was asked to write (and writes it, in home's ~/.claude), imports writes the app's index entry for a session it is
// asked to import, and a session it is asked to open gets a claude with inbox.
type fakeDesktopApp struct {
	t     *testing.T
	home  string
	index string // the app data directory its entries go in

	mu            sync.Mutex
	seeds         []fakeSeed
	links         []string
	modes         map[string]string // the mode each session was imported in, read as the app reads it
	inboxes       map[string]*fakeInbox
	noImport      bool
	spareOnImport bool
}

// footerScreens are the empty-box fixture with its footer showing each permission mode.
func footerScreens(t *testing.T) map[string]string {
	t.Helper()
	base := screenFixture(t, "claude-2.1.312-empty-162.txt")
	const auto = "⏵⏵ auto mode on"
	if !strings.Contains(base, auto) {
		t.Fatal("fixture footer changed")
	}
	return map[string]string{
		"default":     strings.Replace(base, auto, "? for shortcuts", 1),
		"acceptEdits": strings.Replace(base, auto, "⏵⏵ accept edits on", 1),
		"plan":        strings.Replace(base, auto, "⏸ plan mode on", 1),
		"auto":        base,
	}
}

// importedDesktopMode is the mode the app imports the transcript at path in: the permissionMode of its last user line
// that names one ("" for none: the app's settings decide, and it lowers bypassPermissions to acceptEdits).
func importedDesktopMode(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mode := ""
	for _, line := range strings.Split(string(b), "\n") {
		var row struct {
			Type           string `json:"type"`
			PermissionMode string `json:"permissionMode"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Type == "user" && row.PermissionMode != "" {
			mode = row.PermissionMode
		}
	}
	return mode
}

type fakeSeed struct{ claude, dir, id, title string }

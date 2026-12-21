package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeIndexEntryFixture writes one session of the desktop app's index under appDir
// (extra: more JSON fields, or ""). It is the core-package copy of the node
// white-box fixture; the node helper stays for the integration tests.
func writeIndexEntryFixture(t *testing.T, appDir, name, transcript string, archived bool, prior []string, extra string) string {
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

// An entry is read again when its file changes: archiving a session in the app takes it off the list, unarchiving
// brings it back, and a removed entry hides nothing.
func TestClaudeDesktopIndexFollowsChanges(t *testing.T) {
	third := t.TempDir()
	const id = "eeeeeeee-0000-4000-8000-000000000001"
	present := map[string]bool{id: true}
	hidden := func() bool { return ReadIndexDirs([]string{third}).Hidden(id, present) }
	p := writeIndexEntryFixture(t, third, "s", id, false, nil, "")
	if hidden() {
		t.Fatal("an unarchived session is hidden")
	}
	writeIndexEntryFixture(t, third, "s", id, true, nil, "")
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(p, later, later)
	if !hidden() {
		t.Fatal("an archived session is listed")
	}
	os.Remove(p)
	if hidden() {
		t.Fatal("without an entry nothing is hidden")
	}
}

// Use the real Windows directory depth, including Store redirection. Read no app configuration or credentials.
func TestClaudeDesktopWindowsIndexLocations(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, "AppData", "Local", "Packages", "Claude_example", "LocalCache", "Roaming", "Claude")
	local := filepath.Join(home, "AppData", "Local", "Claude-3p")
	roaming := filepath.Join(home, "AppData", "Roaming", "Claude")
	const current = "eeeeeeee-0000-4000-8000-000000000021"
	const prior = "eeeeeeee-0000-4000-8000-000000000022"
	const archived = "eeeeeeee-0000-4000-8000-000000000023"
	const packaged = "eeeeeeee-0000-4000-8000-000000000024"
	cwd := filepath.Join(home, "work", "project")
	extra, _ := json.Marshal(cwd)
	origin, _ := json.Marshal(filepath.Join(home, "work"))
	writeIndexEntryFixture(t, local, current, current, false, []string{prior}, `,"cwd":`+string(extra)+`,"originCwd":`+string(origin))
	writeIndexEntryFixture(t, roaming, archived, archived, true, nil, "")
	writeIndexEntryFixture(t, store, packaged, packaged, false, nil, "")
	x := ReadIndexDirs(ClaudeDataDirs(home, "windows", "", ""))
	if !x.Listed(current) || !x.Listed(packaged) || x.Listed(archived) || !x.Hidden(archived, nil) {
		t.Fatalf("desktop visibility = %v", x.Visible)
	}
	if !x.Hidden(prior, map[string]bool{current: true}) || x.About[current].Cwd != cwd ||
		x.About[current].OriginCwd != filepath.Join(home, "work") || x.About[current].Local != "local_"+current {
		t.Fatalf("desktop entry = %+v, prior = %v", x.About[current], x.Earlier[prior])
	}
}

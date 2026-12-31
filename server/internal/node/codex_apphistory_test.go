//go:build !node_shard || node_codex

package node

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestCodexAppHistoryDistinguishesRecordedAndInheritedQuestionTimes(t *testing.T) {
	n := remoteTestNode(t)
	home, project := n.codexHome(), t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Example chat", time.Now(), 0))
	ask := func(id string) [2]string {
		return [2]string{"agentMessage", fmt.Sprintf(`{"id":%q,"text":"Choose a color","delivery":"async","questions":[{"title":"Choose a color","options":["Blue","Green"]}]}`, id)}
	}
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "example-turn", status: "completed", ordinal: 0,
		items: [][2]string{ask("recorded"), ask("inherited")}}})
	sqliteWrite(t, filepath.Join(home, "thread_history_1.sqlite"), "UPDATE thread_items SET created_at_ms = 0 WHERE rollout_ordinal = 1;")
	id, _ := readChat(t, n, appChat)
	src, _, ok := n.codexAppHistoryChat(id)
	if !ok {
		t.Fatal("missing desktop history source")
	}
	data, err := os.ReadFile(n.codexAppHistoryFile(src))
	if err != nil {
		t.Fatal(err)
	}
	var asks transcript.CodexAsks
	for line := range strings.SplitSeq(string(data), "\n") {
		asks.Feed([]byte(line))
	}
	open := asks.Open()
	if len(open) != 2 || open[0].CallID != "recorded" || !open[0].RecordedAppTime ||
		open[1].CallID != "inherited" || open[1].RecordedAppTime || !open[0].At.Equal(open[1].At) {
		t.Fatalf("same display time lost its per-item provenance: %+v", open)
	}
}

// The transcript of an App chat whose rollout is gone is its history in the App's database, written as a rollout: only
// this chat's finished turns, in order, a failed one with its error, an interrupted one marked, one with no item kept; a
// turn still running is left for later. The list writes nothing. Read again with no change, the file stays as it is; once
// the App finished more turns they are appended, so a reader goes on where it was (#3305).
func TestCodexAppChatHistoryComesFromTheAppsDatabase(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	updated := time.Now().Add(-48 * time.Hour).Truncate(time.Millisecond)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", updated, 0))
	running := historyTurn{thread: appChat, id: "t4", status: "inProgress", ordinal: 4, items: [][2]string{userItem("u4", "and the PDF?")}}
	turns := []historyTurn{
		{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "fix the export"), answerItem("a0", "Fixed.")}},
		{thread: appChat, id: "t1", status: "failed", ordinal: 1, errJSON: `{"message":"Selected model is at capacity.","codexErrorInfo":"serverOverloaded"}`,
			items: [][2]string{userItem("u1", "try again")}},
		{thread: appChat, id: "t2", status: "interrupted", ordinal: 2, items: [][2]string{userItem("u2", "stop")}},
		{thread: appChat, id: "t3", status: "completed", ordinal: 3},
		running,
		{thread: appOld, id: "x0", status: "completed", ordinal: 0, items: [][2]string{userItem("x0", "another chat's words")}},
	}
	writeCodexHistory(t, home, turns)

	var id string
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			id = s.SessionID
		}
	}
	if id == "" {
		t.Fatal("the chat is not listed")
	}
	if entries, _ := os.ReadDir(filepath.Join(n.dir, "codex-app-history")); len(entries) != 0 {
		t.Fatalf("the list wrote %d files", len(entries))
	}
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	s := historyText(got)
	for _, want := range []string{"user:text:fix the export", "assistant:text:Fixed.", "user:text:try again", "user:text:stop"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in %s", want, s)
		}
	}
	if strings.Contains(s, "another chat") || strings.Contains(s, "and the PDF?") {
		t.Fatalf("another chat's or a running turn's words: %s", s)
	}
	if strings.Index(s, "fix the export") > strings.Index(s, "Fixed.") || strings.Index(s, "Fixed.") > strings.Index(s, "try again") {
		t.Fatalf("out of order: %s", s)
	}
	if !strings.Contains(s, transcript.InterruptedNotice) {
		t.Fatalf("the interrupted turn is not marked: %s", s)
	}
	p := n.transcriptPath(id)
	if !strings.HasPrefix(p, n.dir) {
		t.Fatalf("transcript at %q, want under the state directory", p)
	}
	before := statOf(t, p)

	// Nothing changed: read again, the file is as it was, and the database is not even asked (made unreadable here: a
	// query would fail and be remembered).
	db := filepath.Join(home, "thread_history_1.sqlite")
	if err := os.Chmod(db, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(db); err == nil { // root, or a system without these modes: a query would not fail
		f.Close()
		t.Log("the database stays readable here: whether it was asked is not seen")
	}
	if _, err := n.file(id); err != nil {
		t.Fatal(err)
	}
	_, asked := codexhistory.AppHistoryFailures.Get(p)
	if err := os.Chmod(db, 0o600); err != nil {
		t.Fatal(err)
	}
	if asked {
		t.Fatal("the database was asked again without a change")
	}
	if st := statOf(t, p); !os.SameFile(st, before) || !st.ModTime().Equal(before.ModTime()) || st.Size() != before.Size() {
		t.Fatal("written again without a change")
	}

	// The App finished the running turn and another: they are appended to the same file, and the reader gets only them.
	running.status = "completed"
	running.items = append(running.items, answerItem("a4", "PDF too."))
	turns[4] = running
	turns = append(turns, historyTurn{thread: appChat, id: "t5", status: "completed", ordinal: 5, items: [][2]string{userItem("u5", "thanks")}})
	writeCodexHistory(t, home, turns)
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", updated.Add(time.Hour), 0))
	if _, err := n.file(id); err != nil {
		t.Fatal(err)
	}
	more, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	if s := historyText(more); !strings.Contains(s, "user:text:and the PDF?") || !strings.Contains(s, "assistant:text:PDF too.") ||
		!strings.Contains(s, "user:text:thanks") || strings.Contains(s, "fix the export") {
		t.Fatalf("after the App's turns = %s", s)
	}
	if !os.SameFile(statOf(t, p), before) {
		t.Fatal("the file was replaced instead of grown")
	}

	// Archived in the App: no transcript of its history any more.
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", updated.Add(2*time.Hour), 1))
	src, _ := n.codexSource(id)
	if got := n.codexAppHistoryPath(src, nil); got != "" {
		t.Fatalf("archived chat's history at %q", got)
	}
}

// Persona's copy of an App chat's history is written only when its transcript is read: a chat used in the App since
// is listed with the App's time, not the copy's, or it reads quiet here and archives itself while in use (#25286).
func TestCodexAppChatListedWithTheAppsTime(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	old := time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Millisecond)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", old, 0))
	writeCodexHistory(t, home, []historyTurn{
		{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "fix the export")}},
	})
	id, _ := readChat(t, n, appChat) // writes the copy
	if err := os.Chtimes(n.transcriptPath(id), old, old); err != nil {
		t.Fatal(err)
	}
	used := time.Now().Add(-time.Hour).Truncate(time.Millisecond) // a turn in the App since; nobody read it here
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", used, 0))
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			if !s.UpdatedAt.Equal(used.UTC()) {
				t.Fatalf("listed as updated %v, want the App's %v", s.UpdatedAt, used.UTC())
			}
			return
		}
	}
	t.Fatal("the chat is not listed")
}

func TestCodexAppHistoryRebuildsLegacyMarks(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Image chat", time.Now(), 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{
		userItem("u0", "show the frame"),
		{"mcpToolCall", `{"type":"mcpToolCall","id":"m1","server":"persona","tool":"frames","status":"completed","arguments":{},"result":{"content":[{"type":"image","data":"iVBORw0KGgo=","mimeType":"image/png"}],"isError":false}}`},
	}}})
	var id string
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			id = s.SessionID
		}
	}
	if id == "" {
		t.Fatal("the chat is not listed")
	}
	if _, err := n.file(id); err != nil {
		t.Fatal(err)
	}
	p := n.transcriptPath(id)
	const withImage = `{"type":"image","text":"","data":"iVBORw0KGgo=","mimeType":"image/png"}`
	raw, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(raw), withImage) {
		t.Fatalf("the current history did not retain its image: %v", err)
	}
	// A pre-image converter wrote this same row without data/mimeType. Keep every other mark field and the size
	// current so only its missing format version can force the rebuild.
	legacy := strings.Replace(string(raw), withImage, `{"type":"image","text":""}`, 1)
	if err := os.WriteFile(p, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	mark, size := codexhistory.ReadMark(p)
	mark.Version, mark.Size = 0, size
	if err := codexhistory.WriteMark(p, mark); err != nil {
		t.Fatal(err)
	}
	if err := n.refreshCodexAppHistory(id); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(rebuilt), withImage) {
		t.Fatalf("a legacy mark kept the image-less history: %v; %s", err, rebuilt)
	}
	if got, _ := codexhistory.ReadMark(p); got.Version != codexhistory.Version {
		t.Fatalf("the rebuilt history did not advance its mark: %+v", got)
	}
}

func TestCodexAppHistoryPath(t *testing.T) {
	home := t.TempDir()
	src := codexSource{home: home, thread: appChat, path: writeAppRollout(t, home, appChat, t.TempDir(), time.Now())}
	continuation := strings.TrimSuffix(src.path, ".jsonl") + "_" + appOld + ".jsonl"
	for _, tc := range []struct {
		name             string
		paginatedRollout string
		lineage          string
		hasHistory       bool
		wantHistory      bool
	}{
		{name: "ordinary rollout", hasHistory: true},
		{name: "paginated without continuation", paginatedRollout: src.path, hasHistory: true},
		{name: "paginated without continuation or history file", paginatedRollout: src.path},
		{name: "paginated with continuation", paginatedRollout: continuation, hasHistory: true, wantHistory: true},
		{name: "paginated with continuation and missing history file", paginatedRollout: continuation},
		{name: "paginated with continuation in the mark", paginatedRollout: src.path, lineage: continuation, hasHistory: true, wantHistory: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &Node{dir: t.TempDir()}
			pass := newListRound()
			pass.rollouts.paginated[home] = nil
			if tc.paginatedRollout != "" {
				pass.rollouts.paginated[home] = map[string]appdb.Thread{src.thread: {ID: src.thread, RolloutPath: tc.paginatedRollout, Paginated: true}}
			}
			history := n.codexAppHistoryFile(src)
			if tc.hasHistory {
				if err := os.MkdirAll(filepath.Dir(history), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(history, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lineage != "" {
				if err := codexhistory.WriteMark(history, codexhistory.Mark{Lineage: tc.lineage}); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if tc.wantHistory {
				want = history
			}
			if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != want {
				t.Fatalf("App history path = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexAppHistoryPathIneligible(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	continuation := filepath.Join(home, "rollout-"+appChat+"_"+appOld+".jsonl")
	for _, tc := range []struct {
		name   string
		node   *Node
		thread string
	}{
		{name: "scoped node", node: &Node{dir: dir, sessionScope: &nodeSessionScope{}}, thread: appChat},
		{name: "no state directory", node: &Node{}, thread: appChat},
		{name: "invalid thread ID", node: &Node{dir: dir}, thread: "invalid/thread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := codexSource{home: home, thread: tc.thread}
			pass := newListRound()
			pass.rollouts.paginated[home] = map[string]appdb.Thread{src.thread: {ID: src.thread, RolloutPath: continuation, Paginated: true}}
			pass.fs.statPath = func(path string) (os.FileInfo, error) {
				t.Fatalf("ineligible row probed %q", path)
				return nil, os.ErrNotExist
			}
			if got := tc.node.codexAppHistoryFile(src); got != "" {
				t.Fatalf("App history file = %q, want empty", got)
			}
			if got := tc.node.codexAppHistoryPath(src, pass.rolloutFacts()); got != "" {
				t.Fatalf("App history path = %q, want empty", got)
			}
		})
	}
}

func ordinaryCodexAppHistoryRow(t testing.TB) (*Node, codexSource, *listRound) {
	t.Helper()
	home := t.TempDir()
	n := &Node{dir: t.TempDir()}
	src := codexSource{home: home, thread: appChat, path: filepath.Join(home, "rollout-"+appChat+".jsonl")}
	if err := os.WriteFile(src.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pass := n.newPollRound()
	// An earlier lookup in the same list pass already found no paginated threads and confirmed that the rollout exists.
	pass.rollouts.paginated[home] = nil
	if _, err := pass.files().stat(src.path); err != nil {
		t.Fatal(err)
	}
	return n, src, pass
}

func TestCodexAppHistoryPathOrdinaryRowAllocs(t *testing.T) {
	n, src, pass := ordinaryCodexAppHistoryRow(t)
	allocs := testing.AllocsPerRun(100, func() {
		if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != "" {
			t.Fatalf("ordinary row's App history path = %q, want empty", got)
		}
	})
	if allocs != 0 {
		t.Fatalf("ordinary row allocated %g times per call, want zero", allocs)
	}
}

func BenchmarkCodexAppHistoryPathOrdinaryRow(b *testing.B) {
	n, src, pass := ordinaryCodexAppHistoryRow(b)
	b.ReportAllocs()
	for b.Loop() {
		if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != "" {
			b.Fatalf("ordinary row's App history path = %q, want empty", got)
		}
	}
}

// A chat registered with its rollout, which the App then deleted: its history comes from the database (the registry
// keeps the path it knew).
func TestCodexAppChatHistoryAfterItsRolloutWasDeleted(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	rollout := writeAppRollout(t, home, appChat, project, time.Now().Add(-time.Hour))
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, rollout, project, "Alpha chat", time.Now(), 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0,
		items: [][2]string{userItem("u0", "from the database")}}})
	var id string
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			id = s.SessionID
		}
	}
	src, _ := n.codexSource(id)
	if src.path != resolved(t, rollout) { // the node names it resolved (#9138)
		t.Fatalf("registered with %q, want its rollout", src.path)
	}
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	expireRollouts(home, true)
	if got := n.codexAppHistoryPath(src, newListRound().rolloutFacts()); got != "" {
		t.Fatalf("found App history before it was written: %q", got)
	}
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	if s := historyText(got); !strings.Contains(s, "user:text:from the database") {
		t.Fatalf("history = %s", s)
	}
	pass := newListRound()
	if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != f.Where() {
		t.Fatalf("App history path after its rollout was deleted = %q, want %q", got, f.Where())
	}
	pass.rollouts.paginated[src.home] = map[string]appdb.Thread{src.thread: {ID: src.thread, RolloutPath: src.path, Paginated: true}}
	if got := n.codexAppHistoryPath(src, pass.rolloutFacts()); got != f.Where() {
		t.Fatalf("paginated App history path after its rollout was deleted = %q, want %q", got, f.Where())
	}
}

// Without the App's history database, or with one this code cannot read, nothing is written and no temporary file is
// left: the chat has no transcript, as before.
func TestCodexAppChatWithoutReadableHistoryHasNoTranscript(t *testing.T) {
	for name, sql := range map[string]string{
		"no database":  "",
		"other schema": "CREATE TABLE thread_turns (thread_id TEXT, turn_id TEXT);",
	} {
		t.Run(name, func(t *testing.T) {
			n := remoteTestNode(t)
			home := n.codexHome()
			project := t.TempDir()
			writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0))
			if sql != "" {
				sqliteWrite(t, filepath.Join(home, "thread_history_1.sqlite"), sql)
			}
			var id string
			for _, s := range n.codexSessions(map[string]bool{}) {
				if s.SourceThreadID == appChat {
					id = s.SessionID
				}
			}
			if _, err := n.file(id); err == nil {
				t.Fatal("a transcript without a readable history")
			}
			entries, _ := os.ReadDir(filepath.Join(n.dir, "codex-app-history"))
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".jsonl") || strings.HasPrefix(e.Name(), ".write-") {
					t.Fatalf("left %s", e.Name())
				}
			}
			if sql == "" {
				return
			}
			// The failed query is not run again for the same change of the chat; it is for the next one.
			src, _ := n.codexSource(id)
			p := n.codexAppHistoryFile(src)
			failedAt := func() time.Time {
				f, _ := codexhistory.AppHistoryFailures.Get(p)
				return f.At()
			}
			first := failedAt()
			if first.IsZero() {
				t.Fatal("the failure is not remembered")
			}
			n.file(id)
			if !failedAt().Equal(first) {
				t.Fatal("asked again for the same change")
			}
			writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", time.Now().Add(time.Minute), 0))
			n.file(id)
			if failedAt().Equal(first) {
				t.Fatal("not asked again after the chat changed")
			}
		})
	}
}

// A turn that failed keeps the App's error, as a rollout's task_complete does; a chat with only a running turn has no
// transcript yet.
func TestCodexAppChatFailedTurnAndRunningOnly(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0)+
		codexAppRow(appOld, "", project, "Old chat", time.Now(), 0))
	writeCodexHistory(t, home, []historyTurn{
		{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "hello")}},
		{thread: appChat, id: "t1", status: "failed", ordinal: 1, errJSON: `{"message":"Selected model is at capacity.","codexErrorInfo":"serverOverloaded"}`,
			items: [][2]string{userItem("u1", "again")}},
		{thread: appOld, id: "r0", status: "inProgress", ordinal: 0,
			items: [][2]string{userItem("r0", "Please check"), answerItem("a0", "Checking it now")}},
	})
	ids := map[string]string{}
	for _, s := range n.codexSessions(map[string]bool{}) {
		ids[s.SourceThreadID] = s.SessionID
	}
	f, err := n.file(ids[appChat])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if m := f.Meta(); m.TurnError == "" {
		t.Fatalf("the failed turn's error is lost: %+v", m)
	}
	if _, err := n.file(ids[appOld]); err == nil {
		t.Fatal("a transcript for a chat whose only turn still runs")
	}
	n.codices.scan = func() []codexProcess { return []codexProcess{{home: home, desktop: true}} }
	sqliteWrite(t, codexhistory.HistoryDBPath(home, codexNumberedDBGlob), "UPDATE thread_items SET created_at_ms = CAST(strftime('%s','now') AS INTEGER) * 1000;")
	hub := withHub(t, n)
	if err := n.watch(ids[appOld], 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(ids[appOld])
	waitFor(t, "live text before the first transcript exists", func() bool {
		return slices.Contains(hub.liveTextEvents(), "Checking it now")
	})
}

// A turn left "in progress" (the App quit during it) is over once a later turn comes: written as interrupted, it does not
// hold back the turns after it. The last turn finishing in the history database, with updated_at_ms unchanged, is
// written on the next read. A rolled back turn, and a file unlike its mark, are written anew.
func TestCodexAppChatHistoryFollowsTheDatabase(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	updated := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", updated, 0))
	turns := []historyTurn{
		{thread: appChat, id: "t0", status: "inProgress", ordinal: 0, items: [][2]string{userItem("u0", "left running")}},
		{thread: appChat, id: "t1", status: "completed", ordinal: 1, items: [][2]string{userItem("u1", "next one")}},
		{thread: appChat, id: "t2", status: "inProgress", ordinal: 2, items: [][2]string{userItem("u2", "still going")}},
	}
	writeCodexHistory(t, home, turns)
	id, s := readChat(t, n, appChat)
	if !strings.Contains(s, "user:text:left running") || !strings.Contains(s, transcript.InterruptedNotice) || !strings.Contains(s, "user:text:next one") ||
		strings.Contains(s, "still going") {
		t.Fatalf("first read = %s", s)
	}

	// The App finishes the last turn: the history database changes, updated_at_ms does not.
	turns[2].status = "completed"
	turns[2].items = append(turns[2].items, answerItem("a2", "done now"))
	writeCodexHistory(t, home, turns)
	f, _ := n.file(id)
	more, _ := f.Refresh()
	if s := historyText(more); !strings.Contains(s, "assistant:text:done now") || strings.Contains(s, "next one") {
		t.Fatalf("after the turn finished = %s", s)
	}

	// The App rolls the last turn back and runs another in its place: the file is written anew.
	turns[2] = historyTurn{thread: appChat, id: "t2b", status: "completed", ordinal: 2, items: [][2]string{userItem("u2b", "asked differently")}}
	writeCodexHistory(t, home, turns)
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", updated.Add(time.Minute), 0))
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "asked differently") || strings.Contains(s, "done now") {
		t.Fatalf("after a rollback = %s", s)
	}

	// The file was cut short (a write that stopped halfway): unlike its mark, it is written anew.
	p := n.transcriptPath(id)
	if err := os.Truncate(p, 100); err != nil {
		t.Fatal(err)
	}
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "next one") || !strings.Contains(s, "asked differently") {
		t.Fatalf("after a cut file = %s", s)
	}
}

// Another process writing the chat's transcript holds its lock: this one waits, and does not write meanwhile. A chat the
// App no longer lists has its file removed when another of the home's chats is written.
func TestCodexAppChatHistoryLockAndPrune(t *testing.T) {
	defer func(w time.Duration) { codexAppHistoryLockWait = w }(codexAppHistoryLockWait)
	codexAppHistoryLockWait = 300 * time.Millisecond
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0)+
		codexAppRow(appOld, "", project, "Old chat", time.Now(), 0))
	writeCodexHistory(t, home, []historyTurn{
		{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "alpha")}},
		{thread: appOld, id: "o0", status: "completed", ordinal: 0, items: [][2]string{userItem("o0", "old")}},
	})
	src := codexSource{home: canonicalCodexHome(home, n.home), thread: appChat}
	p := n.codexAppHistoryFile(src)
	os.MkdirAll(filepath.Dir(p), 0o700)
	release, err := link.LockFile(p+".lock", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, s := readChat(t, n, appChat); s != "" {
		t.Fatalf("written while another process holds the lock: %s", s)
	}
	release()
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "alpha") {
		t.Fatalf("after the lock = %s", s)
	}
	// Archived in the App: its file goes when the other chat is written.
	writeCodexApp(t, home, project, "UPDATE threads SET archived = 1 WHERE id = '"+appChat+"';")
	if _, s := readChat(t, n, appOld); !strings.Contains(s, "old") {
		t.Fatalf("old chat = %s", s)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the archived chat's file stays: %v", err)
	}
}

func TestWatchedCodexAppHistoryShowsTheLatestActiveReply(t *testing.T) {
	n := remoteTestNode(t)
	home, project := n.codexHome(), t.TempDir()
	base := writeAppRollout(t, home, appChat, project, time.Now().Add(-time.Hour))
	const segmentID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	segment := strings.TrimSuffix(base, ".jsonl") + "_" + segmentID + ".jsonl"
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":1}}}`+"\n", appChat, appChat)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, segment, project, "Desktop conversation", time.Now(), 0)+`ALTER TABLE threads ADD COLUMN history_mode TEXT DEFAULT 'paginated';`)
	first := strings.Repeat("x", 32768) + " Checking the details"
	turns := []historyTurn{
		{thread: appChat, id: "old", status: "completed", ordinal: 0, items: [][2]string{answerItem("old", "Previous reply")}},
		{thread: appChat, id: "abandoned", status: "inProgress", ordinal: 1, items: [][2]string{answerItem("abandoned", "Abandoned reply")}},
		{thread: segmentID, id: "current", status: "inProgress", ordinal: 2, items: [][2]string{userItem("input", "Please check"), answerItem("first", first)}},
	}
	writeCodexHistory(t, home, turns)
	id, hub := n.registerCodex(home, appChat, segment), withHub(t, n)
	if err := n.watch(id, 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id)
	if err := n.refreshCodexAppHistory(id); err == nil || strings.Contains(historyText(hub.got()), "Abandoned reply") {
		t.Fatalf("unverified continuation leaked history: err=%v items=%s", err, historyText(hub.got()))
	}
	writeFile(t, segment, header)
	waitFor(t, "running turn items projected", func() bool {
		g := historyText(hub.got())
		return strings.Contains(g, "user:text:Please check") && strings.Contains(g, "assistant:text:"+first) && !strings.Contains(g, "Abandoned reply")
	})
	src, _, _ := n.codexAppHistoryChat(id)
	projected, beforeAppend := n.codexAppHistoryFile(src), statOf(t, n.codexAppHistoryFile(src))
	turns[2].items = append(turns[2].items, userItem("steer", "Also verify edge cases"), answerItem("step2", "Checked edge cases"))
	writeCodexHistory(t, home, turns)
	waitFor(t, "incremental open-turn append", func() bool {
		g := historyText(hub.got())
		return strings.Contains(g, "user:text:Also verify edge cases") && strings.Contains(g, "assistant:text:Checked edge cases") && os.SameFile(beforeAppend, statOf(t, projected))
	})
	second := first + " The details look right"
	turns[2].items[1] = answerItem("first", second)
	writeCodexHistory(t, home, turns)
	waitFor(t, "in-place edit rebuilds transcript", func() bool { return strings.Contains(historyText(hub.got()), second) })
	beforeClose := statOf(t, projected)
	turns[2].status = "completed"
	writeCodexHistory(t, home, turns)
	waitFor(t, "completion appends task_complete in place", func() bool {
		raw, _ := os.ReadFile(projected)
		return strings.Count(string(raw), `"type":"task_complete"`) == 2 && os.SameFile(beforeClose, statOf(t, projected))
	})
}

func closeLikeTheApp(t *testing.T, db string) {
	t.Helper()
	sqliteWrite(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_checkpoint(TRUNCATE);")
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	if sqlitecli.Target(db) == db {
		t.Fatalf("%s is not left as the App leaves it", db)
	}
}

// Closed WAL databases without a shared-memory file are read as immutable.
func TestCodexAppChatsReadWhileTheAppHasItsDatabasesClosed(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "while closed")}}})
	closeLikeTheApp(t, filepath.Join(home, "state_5.sqlite"))
	closeLikeTheApp(t, filepath.Join(home, "thread_history_1.sqlite"))
	if id, s := readChat(t, n, appChat); id == "" || !strings.Contains(s, "user:text:while closed") {
		t.Fatalf("listed as %q, transcript %s", id, s)
	}
	for _, ext := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(filepath.Join(home, "state_5.sqlite"+ext)); err == nil {
			t.Fatalf("reading made the App's %s", ext)
		}
	}
}

// Several requests opening a chat at once (session.items, session.watch, session.info): each gets its transcript, the
// others waiting for the one writing it.
func TestCodexAppChatOpenedByManyAtOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0))
	var turns []historyTurn
	for i := 0; i < 50; i++ {
		turns = append(turns, historyTurn{thread: appChat, id: fmt.Sprintf("t%d", i), status: "completed", ordinal: i,
			items: [][2]string{userItem(fmt.Sprintf("u%d", i), fmt.Sprintf("question %d", i)), answerItem(fmt.Sprintf("a%d", i), "answer")}})
	}
	writeCodexHistory(t, home, turns)
	var id string
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			id = s.SessionID
		}
	}
	errs := make(chan error, 4)
	for range 4 {
		go func() { _, err := n.file(id); errs <- err }()
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// The App's database as it may be met mid-change: the chat updated before its new turn's rows are written; a turn left
// in progress before the next one was started (written as interrupted), then finished; a turn rolled back with none left
// finished; an item whose JSON has line breaks between its values.
func TestCodexAppChatHistoryMidChange(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	updated := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", updated, 0))
	turns := []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0,
		items: [][2]string{userItem("u0", "first"), {"agentMessage", "{\"type\":\"agentMessage\",\n\"id\":\"a0\",\r\n\"text\":\"over lines\",\"phase\":\"final_answer\"}"}}}}
	writeCodexHistory(t, home, turns)
	id, s := readChat(t, n, appChat)
	if !strings.Contains(s, "assistant:text:over lines") {
		t.Fatalf("first read = %s", s)
	}

	// The chat is updated; its new turn's rows come later, the chat's updated_at_ms unchanged.
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", updated.Add(time.Minute), 0))
	readChat(t, n, appChat)
	turns = append(turns, historyTurn{thread: appChat, id: "t1", status: "completed", ordinal: 1, items: [][2]string{userItem("u1", "rows came late")}})
	writeCodexHistory(t, home, turns)
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "rows came late") {
		t.Fatalf("after the late rows = %s", s)
	}

	// t2 still runs when t3 is started: t2 is written as interrupted; once the App finishes it, it is written as it is.
	turns = append(turns,
		historyTurn{thread: appChat, id: "t2", status: "inProgress", ordinal: 2, items: [][2]string{userItem("u2", "slow one")}},
		historyTurn{thread: appChat, id: "t3", status: "inProgress", ordinal: 3, items: [][2]string{userItem("u3", "next one")}})
	writeCodexHistory(t, home, turns)
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "slow one") || !strings.Contains(s, transcript.InterruptedNotice) || strings.Contains(s, "next one") {
		t.Fatalf("with t2 left running = %s", s)
	}
	turns[2].status = "completed"
	turns[2].items = append(turns[2].items, answerItem("a2", "slow answer"))
	writeCodexHistory(t, home, turns)
	if _, s := readChat(t, n, appChat); !strings.Contains(s, "slow answer") || strings.Contains(s, transcript.InterruptedNotice) {
		t.Fatalf("after t2 finished = %s", s)
	}

	// Rolled back to its first message, asked again and still running: no finished turn, no transcript.
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "t0b", status: "inProgress", ordinal: 0, items: [][2]string{userItem("u0b", "asked again")}}})
	p := n.transcriptPath(id)
	n.file(id)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the rolled back turns' file stays: %v", err)
	}
	if got := n.transcriptPath(id); got != "" {
		t.Fatalf("transcript at %q with no finished turn", got)
	}
}

// A watched chat whose rollout the App deletes, having moved its history into its database: the turns it finishes
// next are pushed from the database.
func TestAWatchedCodexAppChatWhoseRolloutGoes(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	rollout := writeAppRollout(t, home, appChat, project, time.Now().Add(-time.Hour))
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, rollout, project, "Alpha chat", time.Now().Add(-time.Hour), 0))
	turns := []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "first")}}}
	writeCodexHistory(t, home, turns)
	id, _ := readChat(t, n, appChat)
	if src, _ := n.codexSource(id); src.path != resolved(t, rollout) { // the node names it resolved (#9138)
		t.Fatalf("registered with %q, want its rollout", src.path)
	}
	hub := withHub(t, n)
	if err := n.watch(id, 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id)
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	expireRollouts(home, true)
	turns = append(turns, historyTurn{thread: appChat, id: "t1", status: "completed", ordinal: 1,
		items: [][2]string{userItem("u1", "second"), answerItem("a1", "after the rollout went")}})
	writeCodexHistory(t, home, turns)
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0))
	waitFor(t, "the App's new turn", func() bool {
		return slices.ContainsFunc(hub.got(), func(it proto.Item) bool { return it.Text == "after the rollout went" })
	})
}

// History retries back off on database changes. Unrecoverable lock errors return immediately.
func TestCodexAppChatHistoryFailureBackoffAndLockErrors(t *testing.T) {
	defer func(soon, wait time.Duration) { codexAppHistoryRetrySoon, codexAppHistoryLockWait = soon, wait }(codexAppHistoryRetrySoon, codexAppHistoryLockWait)
	n := remoteTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Alpha chat", time.Now(), 0))
	db := filepath.Join(home, "thread_history_1.sqlite")
	sqliteWrite(t, db, "CREATE TABLE thread_turns (thread_id TEXT, turn_id TEXT);")
	if _, s := readChat(t, n, appChat); s != "" {
		t.Fatalf("read with another schema: %s", s)
	}
	// The App writes its rows (the history database changes, the chat does not): tried again once the short wait is over.
	os.Remove(db)
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "t0", status: "completed", ordinal: 0, items: [][2]string{userItem("u0", "rows now")}}})
	if _, s := readChat(t, n, appChat); s != "" {
		t.Fatalf("tried again at once: %s", s)
	}
	codexAppHistoryRetrySoon = 0
	id, s := readChat(t, n, appChat)
	if !strings.Contains(s, "rows now") {
		t.Fatalf("after the short wait = %s", s)
	}

	// The directory cannot take the lock file: given up at once, not after the wait for another writer.
	p := n.transcriptPath(id)
	dir := filepath.Dir(p)
	for _, name := range []string{filepath.Base(p) + ".lock"} {
		os.Remove(filepath.Join(dir, name))
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if f, err := os.Create(filepath.Join(dir, "probe")); err == nil { // root, or a system without these modes
		f.Close()
		t.Skip("the directory stays writable here")
	}
	codexAppHistoryLockWait = 3 * time.Second
	writeCodexApp(t, home, project, "DELETE FROM threads;"+codexAppRow(appChat, "", project, "Alpha chat", time.Now().Add(time.Minute), 0))
	start := time.Now()
	n.file(id)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("waited %v on a lock that cannot be taken", d)
	}
}

func TestCodexAppTerminalPaginatedRunningTurn(t *testing.T) {
	n := remoteTestNode(t)
	home, project := n.codexHome(), t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "Terminal", time.Now(), 0, "codex-tui")+
		"ALTER TABLE threads ADD COLUMN history_mode TEXT; UPDATE threads SET source = 'cli', history_mode = 'paginated';")
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "running", status: "inProgress", ordinal: 0,
		items: [][2]string{userItem("u1", "keep working"), answerItem("a1", "Checking files")}}})
	if row := codexPaginatedThreads(home)[appChat]; !row.IncludeRunning || row.Originator != "codex-tui" {
		t.Fatalf("terminal row = %+v", row)
	}
	id, text := readChat(t, n, appChat)
	if !strings.Contains(text, "keep working") || !strings.Contains(text, "Checking files") {
		t.Fatalf("running transcript = %q", text)
	}
	src, _, _ := n.codexAppHistoryChat(id)
	if data, err := os.ReadFile(n.codexAppHistoryFile(src)); err != nil || strings.Contains(string(data), "task_complete") {
		t.Fatalf("running turn was completed: %s, %v", data, err)
	}
}

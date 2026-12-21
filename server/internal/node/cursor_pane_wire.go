package node

import (
	"bytes"
	"context"

	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) noteCursorLaunch(pane, cwd string, at time.Time) {
	c := &n.cursorPanes
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.launches == nil {
		c.launches = map[string]cursor.ECursorLaunch{}
	}
	c.launches[pane] = cursor.NewLaunch(cwd, at)
	delete(c.reports, pane)
	delete(c.guesses, pane)
	delete(c.procs, pane)
}

func (n *Node) cursorHookKind(req sockRequest) map[string]any {
	var rep struct { // nodeclient.CursorReportJSON
		Event          string `json:"event"`
		Conversation   string `json:"conversation"`
		TranscriptPath string `json:"transcript_path"`
		Command        string `json:"command"`
	}
	if len(req.Input) > cursor.ECursorReportBytes || json.Unmarshal(req.Input, &rep) != nil || req.Pane == "" ||
		!cursor.ECursorUUID.MatchString(rep.Conversation) || !slices.Contains(nodeclient.CursorEvents, rep.Event) {
		return map[string]any{"ok": false}
	}
	if rep.TranscriptPath != "" && (!filepath.IsAbs(rep.TranscriptPath) || !pathUnder(cursor.ECursorRoot(n.home), rep.TranscriptPath) ||
		!strings.HasSuffix(rep.TranscriptPath, rep.Conversation+".jsonl")) {
		rep.TranscriptPath = ""
	}
	pane := n.ownPane(req.Pane)
	now := time.Now()
	conv := strings.ToLower(rep.Conversation)
	c := &n.cursorPanes
	c.mu.Lock()
	if c.reports == nil {
		c.reports = map[string]cursor.ECursorPaneReport{}
	}
	prev, had := c.reports[pane]
	next := prev
	switch rep.Event {
	case "sessionStart":
		next = cursor.NewPaneReport(conv)
	case "beforeSubmitPrompt":
		if conv != prev.Conversation() {
			next = cursor.NewPaneReport(conv)
		}
		next.SetTurnAt(now)
		next.SetCommand("")
	default:
		// A tool event or a stop of another conversation (a subagent's) does not move the pane's link.
		if had && prev.Conversation() != "" && conv != prev.Conversation() {
			c.mu.Unlock()
			return map[string]any{"ok": true}
		}
		next.SetConversation(conv)
		switch rep.Event {
		case "beforeShellExecution", "beforeMCPExecution":
			next.SetCommand(rep.Command)
			next.SetCommandAt(now)
			if next.TurnAt().IsZero() {
				next.SetTurnAt(now)
			}
		case "postToolUse":
			next.SetCommand("")
			if next.TurnAt().IsZero() {
				next.SetTurnAt(now)
			}
		case "stop", "sessionEnd":
			next.SetTurnAt(time.Time{})
			next.SetCommand("")
		}
	}
	if rep.TranscriptPath != "" {
		next.SetPath(rep.TranscriptPath)
	}
	next.SetEvent(rep.Event)
	next.SetAt(now)
	c.reports[pane] = next
	delete(c.guesses, pane)
	delete(c.procs, pane)
	c.mu.Unlock()
	if prev.Conversation() != next.Conversation() || prev.TurnAt().IsZero() != next.TurnAt().IsZero() || prev.Command() != next.Command() {
		if sig, ok := n.watcherSignal(host.ParsePane(pane).Kind); ok {
			sig.Poke(false)
		}
		n.notifySessionsSoon()
	}
	return map[string]any{"ok": true}
}

func (n *Node) cursorTranscriptOf(native string) string {
	c := &n.cursorPanes
	c.mu.Lock()
	if p, ok := c.paths[native]; ok {
		c.mu.Unlock()
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
		c.mu.Lock()
		delete(c.paths, native)
	}
	if at, ok := c.missing[native]; ok && time.Since(at) < cursor.ECursorGuessEvery {
		c.mu.Unlock()
		return ""
	}
	c.mu.Unlock()
	found := ""
	projects := filepath.Join(cursor.ECursorRoot(n.home), "projects")
	for _, project := range cursor.ECursorDirs(projects) {
		folder := filepath.Join(projects, project, "agent-transcripts")
		for _, p := range []string{filepath.Join(folder, native, native+".jsonl"), filepath.Join(folder, native+".jsonl")} {
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() <= cursor.ECursorTranscriptMax {
				found = p
				break
			}
		}
		if found != "" {
			break
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if found == "" {
		if c.missing == nil {
			c.missing = map[string]time.Time{}
		}
		c.missing[native] = time.Now()
		return ""
	}
	if c.paths == nil {
		c.paths = map[string]string{}
	}
	c.paths[native] = found
	delete(c.missing, native)
	return found
}

func (n *Node) cursorProcessConversation(a host.Agent) string {
	if a.ForegroundPID <= 0 || a.PaneID == "" {
		return ""
	}
	c := &n.cursorPanes
	c.mu.Lock()
	p, ok := c.procs[a.PaneID]
	c.mu.Unlock()
	if ok && p.PID() == a.ForegroundPID && time.Since(p.Checked()) < cursor.ECursorGuessEvery {
		return p.Native()
	}
	ctx, cancel := context.WithTimeout(context.Background(), cursor.ECursorOpenFilesTimeout)
	files, readable := cursor.ECursorOpenFiles(ctx, a.ForegroundPID)
	cancel()
	native := ""
	if readable {
		native = cursor.ECursorOpenConversation(cursor.ECursorRoot(n.home), files)
	}
	c.mu.Lock()
	if c.procs == nil {
		c.procs = map[string]cursor.ECursorProcProbe{}
	}
	c.procs[a.PaneID] = cursor.NewProcProbe(a.ForegroundPID, native, time.Now())
	c.mu.Unlock()
	return native
}

func (n *Node) cursorPaneSessionID(a host.Agent, bound string) string {
	if r, ok := n.cursorPanes.report(a.PaneID); ok {
		return cursor.ECursorIDPrefix + r.Conversation()
	}
	taken := n.cursorClaimedElsewhere(a.PaneID)
	if native := n.cursorProcessConversation(a); native != "" && !taken[native] {
		return cursor.ECursorIDPrefix + native
	}
	if native, ok := cursor.ECursorNativeID(bound); ok && !n.cursorPanes.hasLaunch(a.PaneID) && !taken[native] {
		return cursor.ECursorIDPrefix + native
	}
	if native := n.cursorGuess(otherSession(a), a); native != "" {
		return cursor.ECursorIDPrefix + native
	}
	return ""
}

func (n *Node) cursorPaneLink(id string, a host.Agent) (native, path string, ok bool) {
	if r, ok := n.cursorPanes.report(a.PaneID); ok {
		path := r.Path()
		if path == "" {
			path = n.cursorTranscriptOf(r.Conversation())
		}
		return r.Conversation(), path, true
	}
	if native, ok := cursor.ECursorNativeID(id); ok {
		return native, n.cursorTranscriptOf(native), true
	}
	if native := n.cursorProcessConversation(a); native != "" && !n.cursorClaimedElsewhere(a.PaneID)[native] {
		return native, n.cursorTranscriptOf(native), true
	}
	native = n.cursorGuess(id, a)
	if native == "" {
		return "", "", false
	}
	return native, n.cursorTranscriptOf(native), true
}

func (n *Node) cursorStartOf(id string, a host.Agent) (cursor.ECursorLaunch, bool) {
	c := &n.cursorPanes
	c.mu.Lock()
	l, ok := c.launches[a.PaneID]
	c.mu.Unlock()
	if ok {
		return l, true
	}
	if n.state == nil {
		return cursor.ECursorLaunch{}, false
	}
	for _, key := range []string{id, otherSession(a)} {
		if key == "" {
			continue
		}
		st, ok := n.state.get(key)
		if ok && !st.StartedAt.IsZero() && (st.Pane == "" || st.Pane == a.PaneID) {
			return cursor.NewLaunch(st.Cwd, st.StartedAt.Add(-cursor.ECursorLaunchSlack)), true
		}
	}
	return cursor.ECursorLaunch{}, false
}

func (n *Node) cursorGuess(id string, a host.Agent) string {
	c := &n.cursorPanes
	c.mu.Lock()
	g, tried := c.guesses[a.PaneID]
	c.mu.Unlock()
	if tried && time.Since(g.Checked()) < cursor.ECursorGuessEvery {
		return g.Native()
	}
	launch, ok := n.cursorStartOf(id, a)
	title := strings.TrimSpace(a.Title)
	guess := ""
	if ok && title != "" {
		var cwds []string
		addCwd := func(d string) {
			if d == "" {
				return
			}
			for _, cand := range []string{d, filepath.Clean(d)} {
				if cand != "" && !slices.Contains(cwds, cand) {
					cwds = append(cwds, cand)
				}
			}
			if real, err := filepath.EvalSymlinks(d); err == nil {
				if clean := filepath.Clean(real); clean != "" && !slices.Contains(cwds, clean) {
					cwds = append(cwds, clean)
				}
			}
		}
		addCwd(launch.Cwd())
		addCwd(a.Cwd)
		taken := n.cursorClaimedElsewhere(a.PaneID)
		var hits []string
		for _, cwd := range cwds {
			dir := cursor.ECursorWorkspaceDir(cursor.ECursorRoot(n.home), cwd)
			for _, native := range cursor.ECursorDirs(dir) {
				lower := strings.ToLower(native)
				if !cursor.ECursorUUID.MatchString(native) || slices.Contains(hits, lower) {
					continue
				}
				m, ok := cursor.EReadCursorChatMeta(filepath.Join(dir, native, "meta.json"))
				if !ok || m.CreatedAtMs < launch.At().UnixMilli() {
					continue
				}
				chatTitle := strings.TrimSpace(m.Title)
				if chatTitle == "" {
					if tp := n.cursorTranscriptOf(lower); tp != "" {
						chatTitle = strings.TrimSpace(cursor.ECursorTranscriptTitle(tp))
					}
				}
				if chatTitle != title {
					continue
				}
				hits = append(hits, lower)
			}
		}
		if len(hits) == 1 && !taken[hits[0]] {
			guess = hits[0]
		}
	}
	c.mu.Lock()
	if c.guesses == nil {
		c.guesses = map[string]cursor.ECursorGuess{}
	}
	c.guesses[a.PaneID] = cursor.NewGuess(guess, time.Now())
	c.mu.Unlock()
	return guess
}

func (n *Node) cursorClaimedElsewhere(pane string) map[string]bool {
	c := &n.cursorPanes
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]bool{}
	for p, r := range c.reports {
		if p != pane && r.Conversation() != "" {
			out[r.Conversation()] = true
		}
	}
	for p, pr := range c.procs {
		if p != pane && pr.Native() != "" {
			out[pr.Native()] = true
		}
	}
	for p, g := range c.guesses {
		if p != pane && g.Native() != "" {
			out[g.Native()] = true
		}
	}
	return out
}

func (n *Node) cursorPaneSnapshot(id string, a host.Agent) (*cursor.ECursorSnapshot, error) {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok || path == "" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI conversation not linked yet"}
	}
	return n.cursorSnapshotAt(id, cursor.ECursorIDPrefix+native, path)
}

func (n *Node) cursorPaneCall(ctx context.Context, method, id string, a host.Agent, params json.RawMessage) (any, error, bool) {
	snap := func() (*cursor.ECursorSnapshot, error) {
		cur, ok := n.agent(id)
		if !ok {
			cur = a
		}
		return n.cursorPaneSnapshot(id, cur)
	}
	info := func() map[string]any {
		native, path, _ := n.cursorPaneLink(id, a)
		cwd := a.Cwd
		res := map[string]any{"session_id": id, "agent": cursorAgent, "cwd": cwd, "transcript_path": path,
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
		if native != "" {
			res["native_session_id"] = native
		}
		return res
	}
	if _, err := snap(); err != nil && method == "session.items" {
		var p cursor.ECursorItemsParams
		_ = json.Unmarshal(params, &p)
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unlinked")
		items := []proto.Item{{ID: cursorAgent + "#0", Seq: 1, Role: "system", Kind: "notice", Text: notice, TS: time.Now().UTC()}}
		if p.UserInputs {
			items = []proto.Item{}
		}
		return map[string]any{"items": items, "has_more": false, "history": cursorAgent + "-pane:" + id, "to_seq": 1}, nil, true
	}
	return n.cursorReadCalls(ctx, method, id, params, snap, info, false)
}

func (n *Node) decorateCursorPane(s *proto.Session, id string, a host.Agent, seen map[string]bool, linked map[string]string) {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok {
		return
	}
	seen[cursor.ECursorIDPrefix+native] = true
	linked[cursor.ECursorIDPrefix+native] = id
	if path == "" {
		return
	}
	snap, err := n.cursorSnapshotAt(id, cursor.ECursorIDPrefix+native, path)
	if err != nil {
		return
	}
	if rev := snap.Size(); rev > s.Rev {
		s.Rev = rev
	}
	if s.UpdatedAt.IsZero() || snap.Mtime().After(s.UpdatedAt) {
		s.UpdatedAt = snap.Mtime().UTC()
	}
	if s.LastText == "" {
		for i := len(snap.Items()) - 1; i >= 0; i-- {
			if it := snap.Items()[i]; it.Role == "assistant" && it.Kind == "text" {
				s.LastText = snippet(it.Text)
				break
			}
		}
	}
}

func (n *Node) cursorTranscriptEnded(path string) (ended bool, mtime time.Time, ok bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false, time.Time{}, false
	}
	c := &n.cursorPanes
	c.mu.Lock()
	t, had := c.tails[path]
	c.mu.Unlock()
	if had && t.Size() == st.Size() && t.Mtime().Equal(st.ModTime()) {
		return t.Ended(), t.Mtime(), true
	}
	f, err := os.Open(path)
	if err != nil {
		return false, time.Time{}, false
	}
	defer f.Close()
	const tail = 8 << 10
	off := max(st.Size()-tail, 0)
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return false, time.Time{}, false
	}
	buf = bytes.TrimRight(buf, "\n")
	if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
		buf = buf[i+1:]
	}
	var rec struct {
		Type string `json:"type"`
	}
	ended = json.Unmarshal(buf, &rec) == nil && rec.Type == "turn_ended"
	c.mu.Lock()
	if c.tails == nil {
		c.tails = map[string]cursor.ECursorTail{}
	}
	if len(c.tails) > 64 {
		clear(c.tails)
	}
	c.tails[path] = cursor.NewTail(st.Size(), st.ModTime(), ended)
	c.mu.Unlock()
	return ended, st.ModTime(), true
}

func (n *Node) cursorStatus(id string, a host.Agent, now time.Time) string {
	st := n.workAgentStatus(a, now)
	r, hooked := n.cursorPanes.report(a.PaneID)
	switch st {
	case proto.StatusWorking:
		return st
	case proto.StatusBlocked:
		if hooked && r.TurnAt().IsZero() && (r.Event() == "stop" || r.Event() == "sessionEnd" || r.Event() == "sessionStart") {
			return proto.StatusIdle
		}
		return st
	}
	if hooked {
		if r.TurnAt().IsZero() || now.Sub(r.At()) > cursor.ECursorTurnStale {
			return st
		}
		path := r.Path()
		if path == "" {
			path = n.cursorTranscriptOf(r.Conversation())
		}
		if path != "" {
			if ended, mtime, ok := n.cursorTranscriptEnded(path); ok && ended && mtime.After(r.TurnAt()) {
				return st
			}
		}
		return proto.StatusWorking
	}
	if _, path, ok := n.cursorPaneLink(id, a); ok && path != "" {
		if ended, mtime, ok := n.cursorTranscriptEnded(path); ok && !ended && now.Sub(mtime) < cursor.ECursorWriteFresh {
			return proto.StatusWorking
		}
	}
	return st
}

func (n *Node) cursorPaneCommand(pane string, now time.Time) string {
	r, ok := n.cursorPanes.report(pane)
	if !ok || r.Command() == "" || now.Sub(r.CommandAt()) > cursor.ECursorCommandFresh {
		return ""
	}
	return r.Command()
}

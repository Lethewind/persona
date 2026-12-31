// Package botmuxhost implements the Feishu BotMux terminal host behind the node's engineport.Botmux seam.
//
// BotMux is the Feishu topic ↔ AI CLI bridge (docs/integrations/engines.md "botmux"): each topic is a session of a
// coding CLI that botmux runs (in tmux) and answers in Feishu. It is not an engine to choose: a node on a machine with
// botmux registers it next to the engine's hosts. A pane is a botmux session, its id the botmux session id: for
// Claude Code also the Claude session id botmux starts claude with; for Codex and compatible variants the thread is
// found in their rollouts by the node bridge; for Cursor botmux names the conversation itself. Listing and state (one
// `botmux observe` for every daemon's sessions) and replies, which go to botmux's own delivery (POST /api/trigger on its
// dashboard: queued while a turn runs, a parked session resumed by botmux) — never typed into the pane, never a
// `claude --resume` of Persona's. No screens, keys, closing or renaming: those stay in Feishu and on the computer.
//
// The package imports only the shared host/proto/transcript/lazyre libraries and the standard library; the node root
// adapts it through engineport so the optional engines-extra module never imports internal/node.
//
//persona:layer application
package botmuxhost

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the BotMux terminal host.
type Host struct {
	// run runs the botmux CLI (tests: a fake).
	run func(ctx context.Context, args ...string) ([]byte, error)
	// client posts to the dashboard.
	client *http.Client

	mu     sync.Mutex
	at     time.Time // when rows were observed
	rows   []row
	err    error
	base   string // the dashboard on loopback, "" until asked
	token  string // its token: an admin credential, kept in memory only and never logged
	logged bool   // a failed observe was logged since the last good one
	// byApp are the sessions each daemon (by its larkAppId) listed when its probe was last ok, and down why each daemon
	// whose probe failed in the last observe did not answer ("unreachable: timeout"): a partial observe lists the
	// others and keeps those sessions (#8949). downLogged is the failed daemons last logged, "" for none.
	byApp      map[string][]row
	down       map[string]string
	downLogged string
	logf       func(format string, args ...any)
	dryRun     bool // botmux renders the turn and dispatches nothing (the live test)
	// dataDir is botmux's data directory (dataDir), "" for none (tests without one).
	dataDir string
	// bin is the botmux CLI run ("" in tests on a fake), and tooOld its botmuxStamp when it last printed its usage
	// instead of observing ("" otherwise): until bin changes, that answer holds for tooOldReuse.
	bin    string
	tooOld string
	// caps caches the read-only GET /api/sessions/:id/turns probe for the current BotMux instance, and turnsCache
	// keeps incrementally fetched structured turns per session (turns.go).
	caps           caps
	capsProbing    bool
	capsProbeAfter map[string]time.Time
	ownerUnechoed  ownerUnechoed
	// owner is the BotMux Owner Union ID the hub handed (node.configure botmux_owner_union_id): sends go as actor
	// "owner" only with one (Prompt); "" sends the plain external-event trigger.
	owner             proto.BotmuxOwnerUnionID
	turnsCache        map[string]*sessionTurnsCache
	turnsBackoffUntil time.Time
	unknownBackoff    map[string]time.Time
	turnsRefreshing   map[string]bool
}

var (
	_ host.Host        = (*Host)(nil)
	_ host.PlainScreen = (*Host)(nil)
	_ host.TextTyper   = (*Host)(nil)
)

// PaneEnv is the variable botmux sets in the processes of a session: its id.
const PaneEnv = "BOTMUX_SESSION_ID"

// paneEnv is the same value for the node bridge's environment matching; kept as the unexported name used across the
// cluster.
const paneEnv = PaneEnv

// reuse: an observe answers every refresh for this long. botmux pushes nothing, so the node polls every second;
// one observe (all daemons at once, a Node.js CLI) took 0.3–0.9 s with ~500 sessions. A delivered message looks again
// at once.
const reuse = 5 * time.Second

// tooOldReuse: a botmux without `observe` prints its usage until it is upgraded, so that answer is reused while the
// CLI file is unchanged (stamp, a stat per refresh) and for at most this long: one run cost 0.6 s of CPU every 5 s
// for nothing (#5337). The upper bound covers an upgrade behind a launcher script that stays as it was.
const tooOldReuse = 10 * time.Minute

// findBinVar is the botmux CLI lookup ("" when not installed). Tests swap it.
var findBinVar = findBotmux

// FindBin reports the installed botmux CLI, "" when absent.
func FindBin() string { return findBinVar() }

// findBotmux: botmux on PATH, else the launcher botmux's installer writes, ~/.botmux/bin/botmux — the resident node
// (launchd) has only the system's PATH.
func findBotmux() string {
	if p, err := exec.LookPath("botmux"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".botmux", "bin", "botmux")
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// Open makes the botmux host for a resolved CLI binary (tests: one on a fake CLI).
func Open(bin string, logf func(format string, args ...any)) *Host {
	return newHost(bin, logf)
}

func newHost(bin string, logf func(format string, args ...any)) *Host {
	return &Host{
		run: func(ctx context.Context, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, bin, args...)
			configureCommandCancel(cmd)
			return cmd.Output()
		},
		// A redirect is the dashboard's login page: the token is stale (Prompt asks for the current one).
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		logf:    logf,
		dataDir: dataDir(),
		bin:     bin,
	}
}

// stamp names the botmux CLI file's version: its path, size and mtime ("" when it cannot be read). An upgrade replaces
// the file or points the link elsewhere; Stat follows a symlink to the current target, so a retarget shows up in the
// target's size/mtime. The stamp is only an in-process cache key (capability probes and the too-old reuse), so the
// configured spelling is a stable identity and needs no per-call EvalSymlinks: that walk issues a userland Lstat per
// path component and was the largest recurring metadata cost when the stamp was recomputed on every turn/probe (#27051).
func stamp(bin string) string {
	if bin == "" {
		return ""
	}
	st, err := os.Stat(bin)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s\x00%d\x00%d", filepath.Clean(bin), st.Size(), st.ModTime().UnixNano())
}

func (h *Host) Kind() string    { return host.Botmux }
func (h *Host) PaneEnv() string { return paneEnv }
func (h *Host) PlainScreen() bool {
	return true
}
func (h *Host) CanTypeText() bool { return false }

// CanDriveScreen: botmux owns its sessions' terminals (errScreen).
func (h *Host) CanDriveScreen() bool { return false }

func (h *Host) Version(context.Context) string { return "" }

// row is one session of `botmux observe --include-raw` (schema 1): the canonical fields, and from the raw row the title
// and the attention botmux raised (`botmux send --attention`).
type row struct {
	Identity struct {
		SessionID string `json:"sessionId"`
		LarkAppID string `json:"larkAppId"`
	} `json:"identity"`
	CLI struct {
		ID string `json:"id"`
	} `json:"cli"`
	Backend struct {
		Type string `json:"type"`
	} `json:"backend"`
	Liveness         string `json:"liveness"`
	Turn             string `json:"turn"`
	Closed           any    `json:"closed"` // true, false or "unknown"
	TUIPromptActive  bool   `json:"tuiPromptActive"`
	LastActivityAt   int64  `json:"lastActivityAt"` // epoch ms
	WorkingDirectory string `json:"workingDirectory"`
	Raw              struct {
		Title string `json:"title"`
		// CLISessionID is the CLI's own session id as botmux recorded it (a raw field: used only for Cursor, whose
		// conversation nothing else names).
		CLISessionID   string `json:"cliSessionId"`
		AgentAttention *struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
			At     int64  `json:"at"` // epoch ms
		} `json:"agentAttention"`
		// FeishuThreadLink opens the session's topic in Feishu (a raw field: shown when present).
		FeishuThreadLink string `json:"feishuThreadLink"`
		// The last reply botmux posted in the topic (the full text and its first words) and whether it answers the
		// latest message ("replied") or that one still waits ("waiting").
		PreviewBotFullText string `json:"previewBotFullText"`
		PreviewBotText     string `json:"previewBotText"`
		PreviewBotState    string `json:"previewBotState"`
		PreviewBotAt       int64  `json:"previewBotAt"` // epoch ms
		// The Feishu chat and the topic's root message the session answers in (a dispatched topic's root is the key
		// of its dispatch, dispatched).
		ChatID        string `json:"chatId"`
		RootMessageID string `json:"rootMessageId"`
	} `json:"raw"`
}

// observe is every daemon's sessions, reused for reuse. botmux not installed or no daemon running is
// host.ErrNotRunning: no sessions. Any other failure (a timeout, a CLI error) is not: the node keeps the sessions it
// listed last, so a reply in the gap does not take them for not running (and resume one outside botmux). botmux exits 1
// when a daemon's probe failed (unauthorized, unreachable, daemon_offline) and still prints every daemon's answer: that
// is a partial answer (daemons), a failure only when no daemon answered.
func (h *Host) observe(parent context.Context) ([]row, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.at.IsZero() && time.Since(h.at) < reuse {
		return h.rows, h.err
	}
	st := stamp(h.bin)
	if !h.at.IsZero() && h.tooOld != "" && h.tooOld == st && time.Since(h.at) < tooOldReuse {
		return h.rows, h.err
	}
	h.tooOld = ""
	ctx, cancel := context.WithTimeout(parent, 10*time.Second) // 0.3 s as a rule; seconds on a machine under load
	defer cancel()
	h.rows, h.err, h.down = nil, nil, nil
	out, err := h.run(ctx, "observe", "--include-raw")
	var doc snapshot
	parsed := json.Unmarshal(out, &doc) == nil && doc.SchemaVersion == 1
	switch {
	case errors.Is(err, exec.ErrNotFound):
		h.err = host.Mark(fmt.Errorf("botmux observe: %w", err), host.ErrNotRunning)
	case err != nil && (!parsed || len(doc.Daemons) == 0):
		h.err = fmt.Errorf("botmux observe: %w%s", err, stderr(err))
	case parsed:
		h.daemons(doc.Daemons, err)
	case !json.Valid(out): // after parsed: a good answer is not scanned again
		// A botmux from before `observe` prints its usage instead (and exits 0): it cannot list sessions here, which is
		// botmux not running for the node, with what to do about it.
		h.err = host.Mark(errors.New("botmux is too old to list its sessions (no `botmux observe`): run `botmux upgrade`"),
			host.ErrNotRunning)
		h.tooOld = st
	default:
		h.err = fmt.Errorf("botmux observe: unexpected output (schema %d)", doc.SchemaVersion)
	}
	h.at = time.Now()
	if parent.Err() != nil {
		h.at = time.Time{} // the caller gave up: says nothing of botmux
	}
	if h.err != nil && !h.logged && h.logf != nil {
		h.logf("botmux: %v", h.err)
	}
	h.logged = h.err != nil
	return h.rows, h.err
}

// snapshot is `botmux observe` (schema 1): each daemon's probe and, when it answered, its sessions.
type snapshot struct {
	SchemaVersion int      `json:"schemaVersion"`
	Daemons       []daemon `json:"daemons"`
}

type daemon struct {
	LarkAppID string `json:"larkAppId"`
	Probe     struct {
		Status    string `json:"status"` // ok, unauthorized, unreachable, not_found, daemon_offline
		LarkAppID string `json:"larkAppId"`
		Error     string `json:"error"`
	} `json:"probe"`
	Sessions []row `json:"sessions"`
}

// daemons lists an observe's daemons (h.mu held). exit: botmux exited non-zero, as it does when a probe failed. The
// sessions of each daemon that answered are listed; one that did not keeps the sessions it last listed, and a message
// to them is refused with why (down, Prompt). When no daemon answered, or one that did not cannot be named, the observe
// failed as a whole (the node keeps its list); a clean exit with none answering is botmux not running, as before.
func (h *Host) daemons(daemons []daemon, exit error) {
	var rows []row
	down := map[string]string{}
	var whys []string
	online, unnamed := false, false
	for _, d := range daemons {
		app := cmp.Or(d.LarkAppID, d.Probe.LarkAppID)
		if d.Probe.Status == "ok" {
			online = true
			rows = append(rows, d.Sessions...)
			if app != "" {
				if h.byApp == nil {
					h.byApp = map[string][]row{}
				}
				h.byApp[app] = d.Sessions
			}
			continue
		}
		why := d.Probe.Status
		if e := line(d.Probe.Error); e != "" {
			why += ": " + e
		}
		whys = append(whys, cmp.Or(app, "a daemon")+" "+why)
		if app == "" {
			unnamed = true
			continue
		}
		down[app] = why
		rows = append(rows, h.byApp[app]...)
	}
	slices.Sort(whys)
	switch {
	case !online && exit == nil:
		h.err = host.Mark(errors.New("botmux: no daemon is running"), host.ErrNotRunning)
		return
	case !online || unnamed && exit != nil:
		h.err = fmt.Errorf("botmux observe: %w: %s", exit, strings.Join(whys, "; "))
		return
	}
	h.rows, h.down = rows, down
	if logged := strings.Join(whys, "; "); logged != h.downLogged {
		if h.logf != nil {
			if logged == "" {
				h.logf("botmux: every daemon answers again")
			} else {
				h.logf("botmux: listing the daemons that answered; not answering: %s", logged)
			}
		}
		h.downLogged = logged
	}
}

// DownError: a message to a session whose bot's daemon did not answer the last observe was not posted
// (deliveryRefusal says why to the user). Its fields stay unexported: DaemonDown is the only classification the
// node core needs.
type DownError struct{ app, why string }

func (e *DownError) Error() string {
	return fmt.Sprintf("botmux: the daemon of bot %s did not answer (%s): nothing sent", e.app, e.why)
}

// DaemonDown classifies a DownError for the node's delivery refusal, ok false for any other error.
func DaemonDown(err error) (app, why string, ok bool) {
	var down *DownError
	if errors.As(err, &down) {
		return down.app, down.why, true
	}
	return "", "", false
}

// daemonDown is why the daemon of bot app did not answer the last observe, "" when it did.
func (h *Host) daemonDown(app string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.down[app]
}

// stderr is what the botmux CLI wrote to stderr before it failed, as ": <text>" on one line ("" for none).
func stderr(err error) string {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return ""
	}
	if s := line(string(ee.Stderr)); s != "" {
		return ": " + s
	}
	return ""
}

// line is text on one line, at most 300 characters.
func line(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return string(r)
}

// turns are botmux's turn states as the node's; the others (limited, stalled, interrupted: the turn ended without an
// answer) count as done, for the user to look at.
var turns = map[string]string{
	"working": proto.StatusWorking, "starting": proto.StatusWorking, "analyzing": proto.StatusWorking,
	"idle": proto.StatusDone, "unknown": proto.StatusUnknown,
}

// clis are the CLIs whose botmux sessions are listed, as the node's agent kinds. Others (codex-app, which botmux drives
// through app-server and whose prompts carry no session id, pi, opencode…) are not.
var clis = map[string]string{"claude-code": "claude", "codex": "codex", "traex": traexAgent, "cursor": cursorAgent}

// cursorAgent is the Cursor agent kind (the same value the node's cursorAgent has); kept local as traexAgent is.
const cursorAgent = "cursor"

// traexAgent is the TRAE agent kind (the same value agentexec/codex/traex.Agent uses); kept local so the package needs
// no node-side import.
const traexAgent = "traex"

// workspacePrefix is the host.Agent.WorkspaceID prefix for a working directory, matching the node root's dirSpace.
const workspacePrefix = "dir:"

// offlineWindow is how long a parked (not_running) session stays listed offline, matching the node root's window.
const offlineWindow = 7 * 24 * time.Hour

// validSessionID mirrors nodeclient.ValidSessionID: a hex/dash id of 8..64 chars.
func validSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch c := id[i]; {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F', c == '-':
		default:
			return false
		}
	}
	return true
}

// agent is a session as an agent pane, false for the ones botmux does not drive here: closed ones, ones of a CLI not in
// clis, ones botmux runs in herdr (herdr's own panes already). A parked one is offline, so that a reply to it goes to
// botmux, which resumes it; Agents lists it only while its transcript is listed offline. A Claude Code session names
// its session (the botmux id), a Cursor one the conversation botmux says it runs (none before its first turn); a Codex or
// a compatible CLI one is left for the node to find (botmuxThreads).
func (r row) agent() (host.Agent, bool) {
	kind := clis[r.CLI.ID]
	if kind == "" || r.Backend.Type == "herdr" || r.Closed != false || !validSessionID(r.Identity.SessionID) {
		return host.Agent{}, false
	}
	a := host.Agent{
		Agent: kind, Name: title(r.Raw.Title), Cwd: dir(r.WorkingDirectory), WorkspaceID: workspacePrefix + dir(r.WorkingDirectory),
		PaneID: host.PaneRef{Kind: host.Botmux, ID: r.Identity.SessionID}.String(),
	}
	switch {
	case kind == "claude":
		a.AgentSession = &host.AgentSession{Kind: "id", Value: r.Identity.SessionID}
	case kind == cursorAgent && r.Raw.CLISessionID != "":
		a.AgentSession = &host.AgentSession{Kind: "id", Value: r.Raw.CLISessionID}
	}
	switch {
	case r.Liveness == "not_running":
		a.AgentStatus = proto.StatusOffline
	case r.Liveness != "alive":
		return host.Agent{}, false
	default:
		a.TurnStatus = cmp.Or(turns[r.Turn], proto.StatusDone)
		a.AgentStatus = a.TurnStatus
		at := r.Raw.AgentAttention
		switch {
		case r.TUIPromptActive:
			a.AgentStatus = proto.StatusBlocked
			if at != nil {
				a.Attention = title(at.Reason)
			}
		case at == nil || at.Kind == "":
		case failure(at.Reason):
			// botmux's own notice that the turn failed and it stopped: nothing to answer, the turn is over.
			a.Failure = title(at.Reason)
			a.FailureAt = timeOf(at.At)
		default:
			a.AgentStatus = proto.StatusBlocked
			a.Attention, a.AttentionAt = title(at.Reason), timeOf(at.At)
		}
	}
	a.Title = a.Name
	// The answer is what botmux posted in the topic: the transcript's last words are often only botmux's sentinel. A
	// turn under way, or a message not answered yet, reads from the transcript (what it does now); so does a session
	// waiting for the user, whose reply in the topic is often the attention reason itself.
	if a.AgentStatus != proto.StatusWorking && a.AgentStatus != proto.StatusBlocked && r.Raw.PreviewBotState == "replied" {
		a.LastText = reply(cmp.Or(r.Raw.PreviewBotFullText, r.Raw.PreviewBotText))
		a.LastTextAt = timeOf(r.Raw.PreviewBotAt)
	}
	if strings.HasPrefix(r.Raw.FeishuThreadLink, "https://") {
		a.ExternalURL = r.Raw.FeishuThreadLink
	}
	a.Chat, a.Topic = r.Raw.ChatID, r.Raw.RootMessageID
	return a, true
}

// card is how botmux records a card it posted: "[card: <title>]" (the Chinese word for card) on the first line, then the card's text.
// Gated: a reply without the label is given back uncopied (Agents runs every second or so).
var card = lazyre.NewGated(`^\[卡片: ([^\]\n]*)\]`)

// reply is a reply as botmux recorded it, a card's title without botmux's label (the first words are the summary).
func reply(s string) string { return card.ReplaceAllString(s, "$1") }

// failure: an attention botmux raised itself on a turn it stopped (a failure it did not continue, a crash loop it no
// longer restarts), not one an agent raised with `botmux send --attention`. botmux's notices start with a warning sign
// and say what it stopped doing on its own; an agent's reason may start with the sign too, so both count.
func failure(reason string) bool {
	r := strings.TrimSpace(reason)
	if !strings.HasPrefix(r, "⚠") {
		return false
	}
	l := strings.ToLower(r)
	return slices.ContainsFunc(stopWords, func(w string) bool { return strings.Contains(l, w) })
}

// stopWords are in every notice botmux raises on a turn it stopped (its worker.*recovery*, crash and continuation
// texts, Chinese and English).
var stopWords = []string{"自动续跑", "自动恢复", "自动重启", "自动处理", "automatic", "auto-restart"}

// timeOf is an epoch-ms time, zero when botmux gave none.
func timeOf(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// title is a session's title on one line (botmux keeps the first words of the topic until it is renamed).
func title(s string) string { return strings.Join(strings.Fields(s), " ") }

func (h *Host) Agents(ctx context.Context) ([]host.Agent, error) {
	rows, err := h.observe(ctx)
	if err != nil {
		return nil, err
	}
	dispatched := dispatched(h.dataDir)
	var out []host.Agent
	for _, r := range rows {
		a, ok := r.agent()
		if ok && (a.AgentStatus != proto.StatusOffline || time.Since(time.UnixMilli(r.LastActivityAt)) <= offlineWindow) {
			a.Dispatched = dispatched[r.Identity.SessionID]
			out = append(out, a)
		}
	}
	return out, nil
}

// dataDir is where botmux keeps its state, as botmux resolves it: SESSION_DATA_DIR, else the directory
// ~/.botmux/.data-dir names, else ~/.botmux/data.
func dataDir() string {
	if d := os.Getenv("SESSION_DATA_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if b, err := os.ReadFile(filepath.Join(home, ".botmux", ".data-dir")); err == nil {
		if d := strings.TrimSpace(string(b)); filepath.IsAbs(d) {
			return d
		}
	}
	return filepath.Join(home, ".botmux", "data")
}

// dispatched is the topics each session opened with `botmux dispatch`, by session: orchestrate-dispatch.json, keyed by
// the dispatched topic's root message, names the session that dispatched it (orchSessionId, the --session-id). Nil
// when there is none or it cannot be read: nothing follows then.
func dispatched(dataDir string) map[string][]string {
	if dataDir == "" {
		return nil
	}
	path := filepath.Join(dataDir, "orchestrate-dispatch.json")
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	registry.Lock()
	defer registry.Unlock()
	if c := registry.c; c.path == path && c.size == st.Size() && c.mtime.Equal(st.ModTime()) {
		return c.by
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var reg map[string]struct {
		OrchSessionID string `json:"orchSessionId"`
	}
	if json.Unmarshal(b, &reg) != nil {
		return nil
	}
	out := map[string][]string{}
	for root, d := range reg {
		if d.OrchSessionID != "" && root != "" {
			out[d.OrchSessionID] = append(out[d.OrchSessionID], root)
		}
	}
	for _, roots := range out {
		slices.Sort(roots) // the same list each time (listKey)
	}
	registry.c = registryRead{path: path, size: st.Size(), mtime: st.ModTime(), by: out}
	return out
}

// registry is the dispatch registry last read: read again when botmux wrote it (Agents runs every second or so).
var registry = struct {
	sync.Mutex
	c registryRead
}{}

type registryRead struct {
	path  string
	size  int64
	mtime time.Time
	by    map[string][]string
}

// Snapshot: a space per working directory (as herdr-core's terminals the Herdr app did not place), no slots.
func (h *Host) Snapshot(ctx context.Context) (*host.Layout, error) {
	agents, err := h.Agents(ctx)
	if err != nil {
		return nil, err
	}
	l := &host.Layout{Agents: agents, Panes: agents}
	seen := map[string]bool{}
	for _, a := range agents {
		if !seen[a.WorkspaceID] {
			seen[a.WorkspaceID] = true
			l.Spaces = append(l.Spaces, host.Space{ID: a.WorkspaceID, Label: filepath.Base(a.Cwd), Number: len(l.Spaces) + 1, Cwd: a.Cwd})
		}
	}
	spaceLabels(l.Spaces)
	return l, nil
}

// dir is a working directory as one space: botmux keeps it as typed, with or without the trailing slash (#1836).
func dir(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}

// spaceLabels names a space whose directory reads like its parent's, ignoring case ("Botmux/botmux"), by both: next to
// the parent's own space the two looked like one listed twice (#1836). The label hangs on the space's own path only, never
// on which other spaces are listed now, so pins, mutes and todos keyed by it stay put.
func spaceLabels(spaces []host.Space) {
	for i, sp := range spaces {
		if parent := filepath.Base(filepath.Dir(sp.Cwd)); strings.EqualFold(parent, sp.Label) {
			spaces[i].Label = parent + "/" + sp.Label
		}
	}
}

// rowByID is a session's row by id, listed or parked for longer (paneFor finds it to reply to).
func (h *Host) rowByID(ctx context.Context, id string) (row, host.Agent, error) {
	rows, err := h.observe(ctx)
	if err != nil {
		return row{}, host.Agent{}, err
	}
	for _, r := range rows {
		if r.Identity.SessionID == id {
			if a, ok := r.agent(); ok {
				return r, a, nil
			}
		}
	}
	return row{}, host.Agent{}, fmt.Errorf("botmux: no session %s", id)
}

func (h *Host) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	_, a, err := h.rowByID(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// errScreen: botmux sessions are read through their transcripts; their terminals stay botmux's.
var errScreen = fmt.Errorf("%w: botmux 会话的终端不能从手机读或按键，只能发消息", host.ErrUnsupported)

func (h *Host) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", errScreen
}
func (h *Host) SendText(context.Context, host.PaneRef, string) error    { return errScreen }
func (h *Host) SendKeys(context.Context, host.PaneRef, ...string) error { return errScreen }

// PaneProcesses: none needed, the session id is botmux's (Agent.AgentSession).
func (h *Host) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return nil, nil }

// Prompt hands text to botmux as a turn of the session (POST /api/trigger, target kind turn with the session id, fire
// and forget): botmux queues it behind a running turn, resumes a parked session, and answers in the Feishu topic as for
// a message there. A refusal (4xx, or 503: the bot's daemon is not up) or a dashboard that cannot be reached delivered
// nothing; anything else may have.
//
// It goes as the bot's owner (`actor: "owner"`) only when a BotMux Owner Union ID is set and the probed instance
// advertises ownerActor, with that id as `actorUnionId` when it also advertises ownerUnionId (an instance without it
// would refuse the unknown field). Otherwise it is the plain external-event trigger. botmux's 403 owner_unresolved /
// owner_mismatch refuses the owner and is not a stale token: it is never retried (OwnerRefusedError).
func (h *Host) Prompt(ctx context.Context, pane host.PaneRef, text string) error {
	r, _, err := h.rowByID(ctx, pane.ID)
	if err != nil {
		return host.Mark(err, host.ErrNotDelivered)
	}
	if why := h.daemonDown(r.Identity.LarkAppID); why != "" { // its bot's daemon did not answer the last observe (#8949)
		return host.Mark(&DownError{app: r.Identity.LarkAppID, why: why}, host.ErrNotDelivered)
	}
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if _, _, err := h.dashboard(ctx, true); err != nil {
				return host.Mark(err, host.ErrNotDelivered)
			}
		}
		// Read-only capability check (cached per BotMux instance; invalidated on restart/upgrade).
		// Never probe with a real message and never retry a delivered turn.
		caps := h.probeCaps(ctx, r.Identity.SessionID)
		req := map[string]any{
			"source":      map[string]any{"type": "webhook", "connectorId": "persona"},
			"target":      map[string]any{"kind": "turn", "botId": r.Identity.LarkAppID, "sessionId": r.Identity.SessionID},
			"instruction": text,
			"envelope":    map[string]any{"format": "text", "sourceName": "Persona", "trusted": false},
		}
		owner := h.ownerUnionID()
		asOwner := owner != "" && caps.ownerActor
		if asOwner {
			req["actor"] = "owner"
			if caps.ownerUnionID {
				req["actorUnionId"] = string(owner)
			}
		}
		if h.dryRun {
			req["options"] = map[string]any{"dryRun": true}
		}
		body, _ := json.Marshal(req)
		// Post to the dashboard the probe answered for: a concurrent refresh may have moved h.base/h.token since, and
		// actor=owner must only reach the instance that advertised ownerActor.
		base, token := caps.base, caps.token
		if !caps.known {
			if base, token, err = h.dashboard(ctx, false); err != nil {
				return host.Mark(err, host.ErrNotDelivered)
			}
		}
		status, res, err := h.trigger(ctx, base, token, body)
		msg := res.message()
		refusedOwner := err == nil && status == http.StatusForbidden && ownerRefusal(res.code())
		stale := !refusedOwner && (err != nil || status == http.StatusUnauthorized || status == http.StatusForbidden ||
			(status >= 300 && status < 400))
		switch {
		case refusedOwner:
			return host.Mark(&OwnerRefusedError{code: res.code(), message: strings.TrimSpace(res.Error + " " + res.Message)},
				host.ErrNotDelivered)
		case stale && attempt == 0:
			continue // the dashboard moved or its token was rotated: refresh and re-probe before retrying
		case err != nil:
			return host.Mark(err, host.ErrNotDelivered)
		case status >= 200 && status < 300:
			if asOwner && res.Actor != "owner" {
				// Older BotMux ignored actor and still ran the turn: never resend, just mark ownerActor unavailable.
				h.noteOwnerActorUnechoed(caps.base, caps.token, caps.stamp)
				if h.logf != nil {
					h.logf("botmux: /api/trigger did not echo actor=owner; falling back to external-event mode")
				}
			}
			h.mu.Lock()
			h.at = time.Time{} // its state changes now: look again at the next refresh
			h.mu.Unlock()
			return nil
		case status < 500 || status == http.StatusServiceUnavailable:
			return host.Mark(fmt.Errorf("botmux refused the message (%d): %s", status, msg), host.ErrNotDelivered)
		}
		return fmt.Errorf("botmux: delivering the message failed (%d): %s", status, msg)
	}
}

// triggerAnswer is /api/trigger's answer: Actor is the echoed `actor` ("owner" when ownerActor took effect), ErrorCode
// botmux's code (owner_unresolved, …) and Error / Message its words.
type triggerAnswer struct {
	OK        bool   `json:"ok"`
	Actor     string `json:"actor"`
	ErrorCode string `json:"errorCode"`
	Error     string `json:"error"`
	Message   string `json:"message"`
}

func (a triggerAnswer) message() string {
	return strings.TrimSpace(strings.TrimSpace(a.ErrorCode+" "+a.Error) + " " + a.Message)
}

// code is botmux's error code: errorCode, else an error that is a bare code (an answer without errorCode).
func (a triggerAnswer) code() string {
	if a.ErrorCode != "" {
		return a.ErrorCode
	}
	if a.Error != "" && !strings.ContainsAny(a.Error, " \t\n") {
		return a.Error
	}
	return ""
}

// Codes of botmux's 403 for actor "owner" (deepcoldy/botmux, actorUnionId): no owner could be resolved for the bot
// (several allowedUsers and no ownerUnionId), or the union_id sent is not its owner.
const (
	ownerUnresolved = "owner_unresolved"
	ownerMismatch   = "owner_mismatch"
)

// ownerRefusal: botmux refused the owner, not the dashboard token (any owner_… code of a 403).
func ownerRefusal(code string) bool { return strings.HasPrefix(code, "owner_") }

// OwnerRefusalKind classifies an OwnerRefusedError into its botmux code; ok is false for any other error.
func OwnerRefusalKind(err error) (kind string, ok bool) {
	var e *OwnerRefusedError
	if errors.As(err, &e) {
		return e.code, true
	}
	return "", false
}

// OwnerRefusedError is botmux's 403 refusal of the owner a send spoke for: nothing ran (deliveryRefusal words it by
// code; message, botmux's own words, is kept for the log). Fields stay unexported: OwnerRefusalKind is the only
// classification the node core needs.
type OwnerRefusedError struct {
	code    string
	message string
}

func (e *OwnerRefusedError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("botmux refused the owner (403 %s): %s", e.code, e.message))
}

// trigger posts body to /api/trigger of the dashboard at base with token. err: nothing was delivered (no connection).
func (h *Host) trigger(ctx context.Context, base, token string, body []byte) (int, triggerAnswer, error) {
	var res triggerAnswer
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/trigger", bytes.NewReader(body))
	if err != nil {
		return 0, res, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "botmux_dashboard_token", Value: token})
	resp, err := h.client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return 0, res, fmt.Errorf("botmux: the dashboard does not answer: %w", err)
		}
		return http.StatusBadGateway, triggerAnswer{Message: err.Error()}, nil // it may have arrived
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(b, &res)
	if resp.StatusCode < 300 && !res.OK {
		return http.StatusBadGateway, res, nil // accepted, then failed: it may have run
	}
	return resp.StatusCode, res, nil
}

// showLink makes `botmux dashboard current` print the dashboard's loopback link: botmux 3.58 and later hide it (it
// carries the token) unless asked; older botmux print it anyway.
const showLink = "--i-am-the-owner-show-token-link"

// dashboard is botmux's dashboard on loopback and its token, from `botmux dashboard current` (which makes the first
// token when there is none), kept until fresh. It asks with showLink first, and without it when that fails or prints no
// link (a botmux that does not know the flag). Errors never carry the token.
func (h *Host) dashboard(ctx context.Context, fresh bool) (string, string, error) {
	h.mu.Lock()
	base, token := h.base, h.token
	h.mu.Unlock()
	if base != "" && !fresh {
		return base, token, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	base, token = "", "" // fresh: ask again
	out, err := h.run(ctx, "dashboard", "current", showLink)
	if err == nil {
		base, token = dashboardLink(out)
	}
	if base == "" {
		if err := ctx.Err(); err != nil {
			return "", "", fmt.Errorf("botmux dashboard current: %w", err)
		}
		if out, err = h.run(ctx, "dashboard", "current"); err != nil {
			return "", "", fmt.Errorf("botmux dashboard current: %w", err)
		}
		base, token = dashboardLink(out)
	}
	if base == "" {
		if bytes.Contains(out, []byte(showLink)) {
			return "", "", errors.New("botmux dashboard current: botmux hides the dashboard's loopback link and did not show it with " +
				showLink)
		}
		return "", "", errors.New("botmux dashboard current: no dashboard URL in its output")
	}
	h.mu.Lock()
	h.base, h.token = base, token
	h.mu.Unlock()
	return base, token, nil
}

// dashboardLink finds the dashboard's direct link in the output of `botmux dashboard current`: an http URL with a port
// and the token in t (the https workbench links go through a proxy, without a port). It returns the dashboard on
// loopback and the token, or "" when there is no such link.
func dashboardLink(out []byte) (base, token string) {
	for _, f := range strings.Fields(string(out)) {
		u, err := url.Parse(f)
		if err != nil || u.Scheme != "http" || u.Query().Get("t") == "" || u.Port() == "" {
			continue
		}
		return "http://" + net.JoinHostPort("127.0.0.1", u.Port()), u.Query().Get("t")
	}
	return "", ""
}

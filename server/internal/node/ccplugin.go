package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Persona's Claude Code plugin (integrations/claude-code-plugin; docs/integrations/claude-integration.md "Owner input
// through the Persona plugin"). A claude outside Persona's terminals — Claude's desktop app, a terminal no engine runs,
// a background session — has no pane to type into, and its peer inbox tells the model that what comes through it is
// another session's, never the person's approval. The plugin, loaded in such a claude, asks this node for messages,
// owner turn interrupts and session-scoped model / effort overrides over the node socket while the session lives:
// messages go in with $.prompt.submit({asUser: true}), interrupts abort the active main-loop turn, and model / effort
// overrides rewrite main-loop turn.step calls without touching global settings files.
//
// Only the owner's own messages go that way (session.send's owner_input, which the devices manager sets for a message
// typed in the owner's app, devices.go ownerInputParams). With the plugin's busy_input capability they go at rest and
// while a turn runs; an older plugin gets them only at rest. One waiting on a dialog gets the message through the inbox
// as before (it queues there, or answers its question), and so does everyone else's message. Owner-attested interrupts
// use the plugin's interrupt capability, with the inbox as fallback. When the plugin does not take a message in time or
// says it did not submit it, it goes through the inbox too, and session.send says which way it went (delivered_as,
// relay_reason).
//
// The wire is HTTP/1.1 on the node socket (serveCCPluginHTTP), since a plugin's only local transport is $.http.fetch over
// a Unix socket: POST /claude-plugin/v1/poll and /ack, JSON both ways (the plugin's README.md). The node answers only
// the claude process that has the session open: the socket's other end, as the system names it (ccPluginPeerPID), must
// be the pid of that session's sessions/<pid>.json. No other process of the user, and no other session, can take a
// session's messages; and nothing that comes in on the socket ever becomes a message, which only session.send makes.

// ccPluginProtocol is the plugin protocol this node speaks (claude-plugin.status).
const ccPluginProtocol = 1

// ccPluginPrefix leads the plugin's endpoints.
const ccPluginPrefix = "/claude-plugin/v1/"

const (
	// ccPluginPollMost bounds how long a poll is held: under the 30 s after which Claude Code's fetch gives up.
	ccPluginPollMost = 25 * time.Second
	// ccPluginOtherRetry is how long a claude whose session the node does not deliver to this way (one in an engine's
	// pane, the assistant's own, an SDK's) waits before it asks again.
	ccPluginOtherRetry = 5 * time.Minute
	// ccPluginStrangerRetry is how long a caller the node does not take for the session it names waits: a claude that
	// has not written its sessions/<pid>.json yet asks again soon.
	ccPluginStrangerRetry = 15 * time.Second
	// ccPluginBodyMost bounds a request's body, and ccPluginRequestMost the whole request with its headers.
	ccPluginBodyMost    = 64 << 10
	ccPluginRequestMost = 256 << 10
	// ccPluginStale is how long after its last poll a plugin still counts: an idle one polls again at once, a busy
	// session's plugin keeps polling too (the node, not the plugin, tells whether the session rests).
	ccPluginStale = 90 * time.Second
	// ccPluginQueuedTTL bounds how long pre-queued session settings wait for a newly opened desktop session to poll.
	ccPluginQueuedTTL = 2 * time.Minute
)

var (
	// ccPluginPickupWait is how long a message waits for the session's plugin to take it: an idle plugin's next poll
	// comes within moments of the last one ending.
	ccPluginPickupWait = 3 * time.Second
	// ccPluginRejoinWindow and ccPluginRejoinWait: for this long after the node started, a session whose claude can
	// have the plugin (it is installed in that claude's config directory) but has not polled this node yet gets up to
	// ccPluginRejoinWait for its first poll. A node that just restarted (an update, a deploy) knows no plugin until
	// each polls again, which a plugin's backoff after the node went away puts a few seconds off; a message sent then
	// went through the inbox (no_plugin), where a busy session can drop it without a trace.
	ccPluginRejoinWindow = 3 * time.Minute
	ccPluginRejoinWait   = 10 * time.Second
	// ccPluginSubmitWait is the deadline the plugin gets: it submits nothing later than this after it was handed over.
	ccPluginSubmitWait = 5 * time.Second
	// ccPluginConfirmWait is how long the node looks for the prompt in the transcript, past ccPluginSubmitWait: only a
	// message the plugin can no longer submit goes through the inbox instead.
	ccPluginConfirmWait = 10 * time.Second

	// ccPluginCompactionTTL is the defensive end for a compaction report whose matching end never arrived.
	ccPluginCompactionTTL = 15 * time.Minute
	// ccPluginCompactionEveryS is how often a running compaction's live line is refreshed. Clients drop an
	// ordinary live line after 15 seconds.
	ccPluginCompactionEveryS = 3
)

// What session.send says about how a message for the owner went in (delivered_as), and why it went through the inbox
// (relay_reason). Only messages that carried owner_input to a claude outside Persona's terminals have them.
const (
	deliveredUserInput = "user_input" // the plugin submitted it as the person's words
	deliveredRelayed   = "relayed"    // through the session's peer inbox, as another session's message

	relayNoPlugin = "no_plugin" // no plugin polls from this session's claude
	relayBusy     = "busy"      // the session is in a state the plugin does not deliver in (its status file says neither)
	// relayOutdated: the session works or waits on a dialog, and the plugin it loaded is one from before busy_input
	// (0.1.0): it would hold its poll until the turn ends. Claude Code keeps the plugin a session loaded until that
	// session starts again (an update says "Restart to apply changes", and a desktop session cannot run
	// /reload-plugins), so the app says what to do on the computer.
	relayOutdated    = "plugin_outdated"
	relayUnavailable = "plugin_unavailable" // the plugin did not take it in time
	relayRefused     = "plugin_refused"     // the plugin took it and did not submit it
	relayUnconfirmed = "plugin_unconfirmed" // taken, and nothing showed it went in before its deadline
)

// ccPluginServes: the node hands the owner's messages to outside claudes and manual claudes without Persona hooks
// (a variable so the live test can serve the stream-json claude it starts, which an SDK's entrypoint names).
var ccPluginServes = func(n *Node, c claudeProc) bool {
	if c.Spare || c.ParkedJobID != "" || !validID(c.SessionID) ||
		(c.Kind != "" && c.Kind != "interactive" && c.Kind != "bg") {
		return false
	}
	if n.outsideSource(c) != "" {
		return true
	}
	return !n.hasPersonaHooks(c) && !n.isAssistantSession(c.SessionID)
}

// ccPluginInput: session id, open in claude pid, has the plugin (its session row's capabilities.plugin_input).
func (n *Node) ccPluginInput(id string, pid int) bool {
	return n.ccPlugins.session(id, pid) != nil
}

// ccPluginSettingsCapable: session id, open in claude pid, has a polling plugin that supports session-scoped
// model / effort switching.
func (n *Node) ccPluginSettingsCapable(id string, pid int) bool {
	return n.ccPlugins.settingsCapable(id, pid)
}

// ccPluginPermissionsCapable: session id, open in claude pid, has a polling plugin authorized for permission bridging.
func (n *Node) ccPluginPermissionsCapable(id string, pid int) bool {
	return n.ccPlugins.permissionsCapable(id, pid)
}

// ccPluginClassicPassedOver: session id's plugin saw Claude Code pass classic hooks over it.
func (n *Node) ccPluginClassicPassedOver(id string, pid int) bool {
	return n.ccPlugins.classicPassedOver(id, pid)
}

// queueCCPluginSettings queues session-scoped model / effort overrides for session id (e.g. a newly seeded or resting
// desktop session whose claude process has not polled yet).
func (n *Node) queueCCPluginSettings(id, model, effort string) {
	n.ccPlugins.queueSettings(id, model, effort)
}

// ccPluginSetSettings sends a session-scoped model / effort switch to a live outside Claude session via Persona's
// plugin, or queues it for a resting Claude Desktop session that will open in the app on next send.
func (n *Node) ccPluginSetSettings(ctx context.Context, id, model, effort string) (handled bool, err error) {
	if c, ok := n.outsideClaude(id); ok && outsidePane(c) == "" {
		if !n.ccPlugins.settingsCapable(id, c.pid) {
			return false, nil
		}
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		upd := ccPluginSettings{
			ID:     strings.ReplaceAll(newUUID(), "-", ""),
			Model:  model,
			Effort: effort,
		}
		acks := n.ccPlugins.expect(id, upd.ID)
		defer n.ccPlugins.settle(id, upd.ID)
		if !n.ccPlugins.handOver(ctx, id, c.pid, ccPluginDelivery{Messages: []ccPluginMessage{}, Settings: &upd}, ccPluginPickupWait) {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			// Poll is momentarily reconnecting: queue it for the next poll rather than dropping the user's pick.
			n.ccPlugins.queueSettings(id, model, effort)
			return true, nil
		}
		timer := time.NewTimer(ccPluginSubmitWait)
		defer timer.Stop()
		select {
		case a := <-acks:
			if !a.Submitted {
				return true, fmt.Errorf("claude plugin rejected settings (%s)", a.Reason)
			}
			return true, nil
		case <-timer.C:
			return true, nil
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	if claudeDesktopOpens && readClaudeDesktopIndex(n.home).About[id].Local != "" && n.desktopPluginReady() {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		n.ccPlugins.queueSettings(id, model, effort)
		return true, nil
	}
	return false, nil
}

// desktopPluginReady reports whether Persona's current Claude plugin is installed so a resting Claude Desktop session
// will receive queued settings once opened.
func (n *Node) desktopPluginReady() bool {
	st := n.claudePluginStatus()
	return st != nil && st.Version != "" && st.Version == st.Bundled
}

// ccPluginInstalledFor: Persona's plugin is installed and on in Claude Code config directory dir, so a claude started
// there since has it loaded (a variable: tests stand in for the installer's status).
var ccPluginInstalledFor = func(n *Node, dir string) bool {
	st := n.claudePluginStatus()
	if st == nil {
		return false
	}
	for _, d := range st.ConfigDirs {
		if (d.State == proto.ClaudePluginInstalled || d.State == proto.ClaudePluginOutdated) && sameDir(d.Path, dir) {
			return true
		}
	}
	return false
}

// ccPluginRejoined: no plugin of session id's claude c has polled this node yet, the node started a moment ago, and c
// can have one (ccPluginRejoinWindow); true once its first poll came within ccPluginRejoinWait.
func (n *Node) ccPluginRejoined(ctx context.Context, c claudeProc, id string) bool {
	if time.Since(n.bootAt) > ccPluginRejoinWindow || c.dir == "" || !ccPluginInstalledFor(n, filepath.Dir(c.dir)) {
		return false
	}
	deadline := time.Now().Add(ccPluginRejoinWait)
	for n.ccPlugins.session(id, c.pid) == nil {
		if time.Now().After(deadline) {
			log.Printf("send %s: claude %d can have Persona's plugin and none polled within %s of this node starting", id, c.pid, ccPluginRejoinWait)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

// withOwnerRoute adds how the owner's message went (delivered_as, relay_reason) to a send's coded error, as a send that
// went says them in its answer: a message the inbox read and the session did not take still says why it went through
// the inbox (an outdated plugin, none), so the app can say what would have delivered it. Other errors are as they are.
func withOwnerRoute(err error, owner *ownerDelivery) error {
	var re *rpc.Error
	if owner == nil || owner.as == "" || !errors.As(err, &re) || re.Code == "" {
		return err
	}
	data := map[string]any{}
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	data["delivered_as"] = owner.as
	if owner.reason != "" {
		data["relay_reason"] = owner.reason
	}
	b, merr := json.Marshal(data)
	if merr != nil {
		return err
	}
	out := *re
	out.Data = b
	return &out
}

// ccPluginStatusNow is claude-plugin.status's answer.
func (n *Node) ccPluginStatusNow() map[string]any {
	live := map[string]int{}
	for _, c := range n.liveClaudes() {
		live[c.SessionID] = c.pid
	}
	return map[string]any{"protocol": ccPluginProtocol, "sessions": n.ccPlugins.status(live)}
}

// isHTTPRequestLine delegates the HTTP-first-line predicate to peer.
func isHTTPRequestLine(line []byte) bool { return peer.IsHTTPRequestLine(line) }

// serveCCPluginHTTP answers one HTTP request on the node socket: the plugin's. first is the request's start, already
// read; rest the connection's reader after it.
func (n *Node) serveCCPluginHTTP(ctx context.Context, c net.Conn, first []byte, rest *bufio.Reader) {
	// Interactive requests may carry large plans, tool inputs, or elicitation schemas.
	bodyLimit, reqLimit := int64(ccPluginBodyMost), int64(ccPluginRequestMost)
	if bytes.HasPrefix(first, []byte("POST "+ccPluginPrefix+"permission ")) ||
		bytes.HasPrefix(first, []byte("POST "+ccPluginPrefix+"elicitation ")) {
		bodyLimit, reqLimit = ccPluginPermBodyMost, ccPluginPermRequestMost
	}
	br := bufio.NewReader(io.LimitReader(io.MultiReader(bytes.NewReader(first), rest), reqLimit))
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, bodyLimit+1))
	if err != nil || int64(len(body)) > bodyLimit {
		writeCCPluginHTTP(c, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large"})
		return
	}
	// The plugin going away (its session ended, a reload) ends a poll it left waiting.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = br.ReadByte()
		cancel()
	}()
	status, out := n.ccPluginRequest(ctx, c, req.Method, req.URL.Path, body)
	writeCCPluginHTTP(c, status, out)
}

// ccPluginRequest is one of the plugin's requests, answered with a status and a JSON body.
func (n *Node) ccPluginRequest(ctx context.Context, c net.Conn, method, path string, body []byte) (int, any) {
	what, ok := strings.CutPrefix(path, ccPluginPrefix)
	if !ok || method != http.MethodPost || (what != "poll" && what != "ack" && what != "compact" && what != "permission" && what != "elicitation" && what != "permission-done") {
		return http.StatusNotFound, map[string]any{"error": "unknown"}
	}
	var in struct {
		SessionID         string         `json:"session_id"`
		PluginVersion     string         `json:"plugin_version"`
		EngineVersion     string         `json:"engine_version"`
		Capabilities      []string       `json:"capabilities"`
		ClassicPassedOver bool           `json:"classic_passed_over"`
		ObservedEffort    ccPluginEffort `json:"observed_effort"`
		WaitMS            int64          `json:"wait_ms"`
		ID                string         `json:"id"`
		Submitted         bool           `json:"submitted"`
		Reason            string         `json:"reason"`
		Phase             string         `json:"phase"`
		Trigger           string         `json:"trigger"`
	}
	if json.Unmarshal(body, &in) != nil || !validID(in.SessionID) {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	pid, err := ccPluginPeerPID(c)
	if err != nil || pid <= 0 {
		// A system that does not say who is at the other end: nothing is handed to anyone.
		return http.StatusForbidden, map[string]any{"error": "peer_unknown", "retry_ms": ccPluginOtherRetry.Milliseconds()}
	}
	claude, ok := n.liveClaudeOf(pid)
	if !ok || claude.SessionID != in.SessionID {
		now, last := time.Now().UnixNano(), n.ccPlugins.Refreshed.Load()
		if now-last >= int64(2*time.Second) && n.ccPlugins.Refreshed.CompareAndSwap(last, now) {
			// Bypass the ordinary 30-second discovery cache and shared process snapshot.
			n.refreshClaudeDirsOnce(true, nil)
			claude, ok = n.liveClaudeOf(pid)
		}
	}
	if !ok || claude.SessionID != in.SessionID {
		return http.StatusForbidden, map[string]any{"error": "not_this_session", "retry_ms": ccPluginStrangerRetry.Milliseconds()}
	}
	switch what {
	case "ack":
		n.ccPlugins.acked(in.SessionID, pid, in.ID, ccPluginAck{Submitted: in.Submitted, Reason: clipReason(in.Reason)})
		return http.StatusOK, map[string]any{"ok": true}
	case "compact":
		return n.ccPluginReportCompaction(pid, claude, in.Phase, in.Trigger)
	case "permission":
		return n.ccPluginPermission(ctx, pid, claude, body, "PermissionRequest")
	case "elicitation":
		return n.ccPluginPermission(ctx, pid, claude, body, "Elicitation")
	case "permission-done":
		return n.ccPluginPermissionDone(pid, claude, body)
	}
	if !ccPluginServes(n, claude) {
		// A pane's claude takes typing, and the assistant's or an SDK's is driven by its own host: none of them gets
		// messages this way.
		return http.StatusOK, map[string]any{"messages": []ccPluginMessage{}, "retry_ms": ccPluginOtherRetry.Milliseconds()}
	}
	wait := time.Duration(in.WaitMS) * time.Millisecond
	if wait <= 0 || wait > ccPluginPollMost {
		wait = ccPluginPollMost
	}
	caps := ccPluginCaps{
		BusyInput:   slices.Contains(in.Capabilities, "busy_input"),
		Interrupt:   slices.Contains(in.Capabilities, "interrupt"),
		Settings:    slices.Contains(in.Capabilities, "settings"),
		Permissions: slices.Contains(in.Capabilities, "permissions"),
	}
	allowPerms := caps.Permissions && n.ccPluginServesPermissions(claude) && !in.ClassicPassedOver
	effort := in.ObservedEffort
	if !desktopEntrypoint(claude.Entrypoint) {
		effort = ccPluginEffort{}
	} else if effort.Level != effortAuto && !slices.Contains(proto.EffortLevels, effort.Level) {
		effort.Level = ""
	}
	poll, done, immediate, permAuthChanged, changed := n.ccPlugins.polled(in.SessionID, pid, clipReason(in.PluginVersion), clipReason(in.EngineVersion), caps, allowPerms, in.ClassicPassedOver, effort)
	if permAuthChanged && in.ClassicPassedOver {
		n.ccPlugins.cancelPermissions(in.SessionID, pid)
	}
	if changed {
		n.notifySessionsSoon()
	}
	if immediate != nil {
		return http.StatusOK, ccPluginDelivery{Messages: []ccPluginMessage{}, Settings: immediate, Permissions: allowPerms, Elicitation: allowPerms}
	}
	if permAuthChanged {
		return http.StatusOK, ccPluginDelivery{Messages: []ccPluginMessage{}, Permissions: allowPerms, Elicitation: allowPerms}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case d := <-poll:
		d.Permissions = n.ccPlugins.permissionsAuthorized(in.SessionID, pid)
		d.Elicitation = d.Permissions
		return http.StatusOK, d
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	if !n.ccPlugins.pollEnded(in.SessionID, poll) {
		select {
		case d := <-poll: // handed over as the poll ended
			d.Permissions = n.ccPlugins.permissionsAuthorized(in.SessionID, pid)
			d.Elicitation = d.Permissions
			return http.StatusOK, d
		default:
		}
	}
	authorized := n.ccPlugins.permissionsAuthorized(in.SessionID, pid)
	return http.StatusOK, ccPluginDelivery{Messages: []ccPluginMessage{}, Permissions: authorized, Elicitation: authorized}
}

// ccPluginReportCompaction records a main-loop compaction for a pane-less claude outside Persona's terminals. The
// plugin's report only drives the live line when the session is watched: it changes nothing in the session or transcript.
func (n *Node) ccPluginReportCompaction(pid int, c claudeProc, phase, trigger string) (int, any) {
	if phase != "start" && phase != "end" {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	if trigger != "manual" && trigger != "auto" && trigger != "plugin" && trigger != "precompute" {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	if !ccPluginServes(n, c) || outsidePane(c) != "" || n.livePane(c.SessionID) != "" {
		return http.StatusOK, map[string]any{"ok": false}
	}
	switch phase {
	case "start":
		now := time.Now()
		n.ccPlugins.beginCompaction(c.SessionID, ccPluginCompaction{
			Pid: pid, ProcStart: claudeFileStart(c.ProcStart), Trigger: trigger, Started: now,
		}, now)
	case "end":
		n.ccPlugins.endCompaction(c.SessionID, pid)
	}
	n.wakeCompactionLive(c.SessionID)
	return http.StatusOK, map[string]any{"ok": true}
}

// writeCCPluginHTTP marshals and writes one plugin HTTP response.
func writeCCPluginHTTP(c net.Conn, status int, body any) {
	b, _ := json.Marshal(body)
	peer.WriteHTTP(c, status, b)
}

// liveClaudeOf is the running claude whose process is pid.
func (n *Node) liveClaudeOf(pid int) (claudeProc, bool) {
	for _, c := range n.liveClaudes() {
		if c.pid == pid {
			return c, true
		}
	}
	return claudeProc{}, false
}

// ownerInputExact delegates the strict owner-mark predicate to peer.
func ownerInputExact(params json.RawMessage) bool { return peer.OwnerInputExact(params) }

// ownerDelivery is where the send says how the owner's message went in (a tmux pane, the plugin or the inbox), for
// session.send's answer.
type ownerDelivery struct{ as, reason string }

type ownerDeliveryKey struct{}

// withOwnerDelivery marks a send as the owner's own message (owner_input): an outside Claude's tmux pane takes it as
// terminal input; without a pane, sendOutside may hand it to the plugin.
func withOwnerDelivery(ctx context.Context) (context.Context, *ownerDelivery) {
	d := new(ownerDelivery)
	return context.WithValue(ctx, ownerDeliveryKey{}, d), d
}

// ownerDeliveryOf is the send's ownerDelivery, nil for a message that is not the owner's own.
func ownerDeliveryOf(ctx context.Context) *ownerDelivery {
	d, _ := ctx.Value(ownerDeliveryKey{}).(*ownerDelivery)
	return d
}

// ccPluginSend hands text, the owner's own message, to the plugin in claude c, which has session id open. true when the
// session took it as the person's input: the transcript shows the prompt (or its queue entry), or the plugin said it
// submitted it. false with why it did not, nothing submitted (the caller sends it through the inbox).
//
// At rest the prompt starts a turn. While a turn runs, and while the session waits on a dialog (a permission prompt, a
// plan to approve: sendOutside sends the answer to a question at priority now, never here), Claude Code writes the
// prompt's queue entry at once and runs it as the person's words when the turn ends; a session in bypassPermissions
// mode does not hold it, as it can hold an inbox message (measured with Claude Code 2.1.329, 2026-11-22: docs/
// integrations/claude-integration.md "Owner input through the Persona plugin"). Only a plugin that says busy_input
// gets it then: an older one waits on its submit until that turn, polling nothing meanwhile.
func (n *Node) ccPluginSend(ctx context.Context, c claudeProc, id, text string) (bool, string) {
	if n.ccPlugins.session(id, c.pid) == nil && !n.ccPluginRejoined(ctx, c, id) {
		return false, relayNoPlugin
	}
	idle := claudeBgStatus[c.Status] == proto.StatusIdle
	working := c.Status == "busy" || c.Status == "waiting"
	switch {
	case idle:
	case working && n.ccPlugins.busyInputCapable(id, c.pid):
	case working:
		return false, relayOutdated
	default:
		return false, relayBusy
	}
	path := n.transcriptPath(id)
	var offset int64
	if st, err := os.Stat(path); err == nil {
		offset = st.Size()
	}
	m := ccPluginMessage{ID: strings.ReplaceAll(newUUID(), "-", ""), Text: text, DeadlineMS: time.Now().Add(ccPluginSubmitWait).UnixMilli()}
	acks := n.ccPlugins.expect(id, m.ID)
	defer n.ccPlugins.settle(id, m.ID)
	if !n.ccPlugins.handOver(ctx, id, c.pid, ccPluginDelivery{Messages: []ccPluginMessage{m}}, ccPluginPickupWait) {
		return false, relayUnavailable
	}
	needle := ccPluginNeedle(text)
	deadline := time.Now().Add(ccPluginConfirmWait)
	submitted := false
	for {
		if path == "" {
			path = n.transcriptPath(id)
		}
		if path != "" && ccPluginSeen(path, offset, needle) {
			return true, ""
		}
		if submitted && !idle {
			return true, "" // queued via $.prompt.submit behind the running turn or dialog; the ack confirmed it
		}
		if time.Now().After(deadline) {
			if submitted {
				return true, "" // its turn started with it (the plugin's submit resolves then); the line is late
			}
			log.Printf("send %s: the plugin took it and nothing showed it went in within %s", id, ccPluginConfirmWait)
			return false, relayUnconfirmed
		}
		select {
		case a := <-acks:
			if !a.Submitted {
				log.Printf("send %s: the plugin did not submit it (%s)", id, a.Reason)
				return false, relayRefused
			}
			submitted = true
		case <-ctx.Done():
			return false, relayUnconfirmed
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// ccPluginInterrupt asks Persona's plugin in claude c to abort the running main-loop turn via $.turn.abort.
// Returns true when the plugin confirmed the abort (or the turn settled while the abort was in flight); false when no
// interrupt-capable plugin answered or it declined, leaving interruptOutside to fall back to the peer inbox.
func (n *Node) ccPluginInterrupt(ctx context.Context, c claudeProc, id string) bool {
	if c.Status != "busy" || !n.ccPlugins.interruptCapable(id, c.pid) {
		return false
	}
	req := ccPluginInterrupt{
		ID:         strings.ReplaceAll(newUUID(), "-", ""),
		DeadlineMS: time.Now().Add(ccPluginSubmitWait).UnixMilli(),
	}
	acks := n.ccPlugins.expect(id, req.ID)
	defer n.ccPlugins.settle(id, req.ID)
	if !n.ccPlugins.handOver(ctx, id, c.pid, ccPluginDelivery{Messages: []ccPluginMessage{}, Interrupt: &req}, ccPluginPickupWait) {
		return false
	}
	deadline := time.Now().Add(ccPluginSubmitWait)
	for {
		if now, ok := n.outsideClaude(id); !ok || now.Status != "busy" {
			log.Printf("interrupt %s: claude %d settled after Persona's plugin took the stop", id, c.pid)
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case a := <-acks:
			if a.Submitted {
				log.Printf("interrupt %s: claude %d aborted its turn through Persona's plugin", id, c.pid)
				return true
			}
			log.Printf("interrupt %s: the plugin did not abort (%s); falling back to inbox", id, a.Reason)
			return false
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ccPluginPermRequest is the /permission request body: the hook input plus the
// plugin's request id and wait bound.
type ccPluginPermRequest struct {
	hookInput
	ReqID  string `json:"req_id"`
	WaitMS int64  `json:"wait_ms"`
}

// ccPluginPermDoneRequest is the /permission-done request body.
type ccPluginPermDoneRequest struct {
	SessionID string          `json:"session_id"`
	ReqID     string          `json:"req_id"`
	ReqIDs    []string        `json:"req_ids"`
	ToolUseID string          `json:"tool_use_id"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	TurnID    string          `json:"turn_id"`
	AgentID   string          `json:"agent_id"`
	Reason    string          `json:"reason"`
}

// The Claude Code plugin session/delivery state machine lives in
// agentexec/claude/peer (plugin_registry.go). This node-side wrapper adds the
// process-long permission ledger (resident.PermLedger) and keeps the historical
// lowercase names so the Node orchestration and its white-box tests read
// unchanged. The map/HTTP/ask orchestration stays in ccplugin.go.

type (
	ccPluginMessage     = peer.PluginMessage
	ccPluginInterrupt   = peer.PluginInterrupt
	ccPluginSettings    = peer.PluginSettings
	ccPluginDelivery    = peer.PluginDelivery
	ccPluginAck         = peer.PluginAck
	ccPluginCaps        = peer.PluginCaps
	ccPluginEffort      = peer.PluginEffort
	ccPluginSession     = peer.PluginSession
	ccPluginCompaction  = peer.PluginCompaction
	ccPluginPersonaHook = peer.PluginPersonaHook
	ccPluginStatus      = peer.PluginStatus
	ccPluginPermID      = resident.PermID
	ccPluginPerm        = resident.Perm
)

// ccPluginRegistry wraps the peer state machine with the Node-generation-shared
// permission ledger. The embedded core owns every session/poll/queue/compaction
// map; ledger is the only node-specific state.
type ccPluginRegistry struct {
	peer.PluginRegistry
	// ledger is the permission authority. nil until bound to the shared Resident
	// ledger or lazily created as this registry's private ledger.
	ledger *resident.PermLedger
}

// permLedger returns the permission ledger, creating a private one for a
// zero-value/standalone registry. Lock order: registry lock -> ledger lock.
func (r *ccPluginRegistry) permLedger() *resident.PermLedger {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.ledger == nil {
		r.ledger = resident.NewPermLedger()
	}
	return r.ledger
}

// bindPermLedger shares the process-long Resident ledger with every Node
// generation assembled in AttachWithTransport.
func (r *ccPluginRegistry) bindPermLedger(l *resident.PermLedger) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.ledger = l
}

func (r *ccPluginRegistry) beginCompaction(id string, c ccPluginCompaction, now time.Time) {
	r.BeginCompaction(id, c, now)
}

func (r *ccPluginRegistry) endCompaction(id string, pid int) { r.EndCompaction(id, pid) }

func (r *ccPluginRegistry) compaction(id string) (ccPluginCompaction, bool) {
	return r.Compaction(id)
}

func (r *ccPluginRegistry) notePersonaHook(sessionID string, pid int) {
	r.NotePersonaHook(sessionID, pid, time.Now())
	for _, p := range r.permLedger().CancelSession(sessionID, pid) {
		p.CancelAsPassthrough()
	}
}

func (r *ccPluginRegistry) hasPersonaHook(sessionID string, pid int) bool {
	return r.HasPersonaHook(sessionID, pid, time.Now())
}

func (r *ccPluginRegistry) hasActivePermission(sessionID string) bool {
	return r.permLedger().HasActive(sessionID)
}

func (r *ccPluginRegistry) coversAsk(sessionID, toolUseID string) bool {
	return r.permLedger().CoversAsk(sessionID, toolUseID)
}

func (r *ccPluginRegistry) polled(id string, pid int, version, engine string, caps ccPluginCaps, allowPerms, classicPassedOver bool, effort ccPluginEffort) (poll chan ccPluginDelivery, done chan struct{}, immediate *ccPluginSettings, permAuthChanged, metadataChanged bool) {
	return r.Polled(id, pid, version, engine, caps, allowPerms, classicPassedOver, effort, time.Now())
}

func (r *ccPluginRegistry) pollEnded(id string, poll chan ccPluginDelivery) bool {
	return r.PollEnded(id, poll, time.Now())
}

func (r *ccPluginRegistry) session(id string, pid int) *ccPluginSession {
	return r.Session(id, pid, time.Now())
}

func (r *ccPluginRegistry) observedEffort(id string) (ccPluginEffort, int) {
	return r.ObservedEffort(id, time.Now())
}

func (r *ccPluginRegistry) busyInputCapable(id string, pid int) bool {
	return r.BusyInputCapable(id, pid, time.Now())
}

func (r *ccPluginRegistry) interruptCapable(id string, pid int) bool {
	return r.InterruptCapable(id, pid, time.Now())
}

func (r *ccPluginRegistry) settingsCapable(id string, pid int) bool {
	return r.SettingsCapable(id, pid, time.Now())
}

func (r *ccPluginRegistry) permissionsCapable(id string, pid int) bool {
	return r.PermissionsCapable(id, pid, time.Now())
}

func (r *ccPluginRegistry) permissionsAuthorized(id string, pid int) bool {
	return r.PermissionsAuthorized(id, pid)
}

func (r *ccPluginRegistry) classicPassedOver(id string, pid int) bool {
	return r.ClassicPassedOver(id, pid, time.Now())
}

func (r *ccPluginRegistry) cancelPermissions(sessionID string, pid int) {
	for _, p := range r.permLedger().CancelSession(sessionID, pid) {
		p.CancelAsPassthrough()
	}
}

func (r *ccPluginRegistry) queueSettings(id, model, effort string) {
	r.QueueSettings(id, model, effort)
}

func (r *ccPluginRegistry) moveQueuedSettings(oldID, newID string) {
	r.MoveQueuedSettings(oldID, newID)
}

func (r *ccPluginRegistry) expect(id, mid string) chan ccPluginAck { return r.Expect(id, mid) }
func (r *ccPluginRegistry) settle(id, mid string)                  { r.Settle(id, mid) }

func (r *ccPluginRegistry) acked(id string, pid int, mid string, a ccPluginAck) bool {
	return r.Acked(id, pid, mid, a)
}

func (r *ccPluginRegistry) handOver(ctx context.Context, id string, pid int, d ccPluginDelivery, wait time.Duration) bool {
	return r.HandOver(ctx, id, pid, d, wait)
}

func (r *ccPluginRegistry) status(live map[string]int) []ccPluginStatus {
	return r.Status(live)
}

func (r *ccPluginRegistry) completePerm(req ccPluginPermDoneRequest, pid int) []*ccPluginPerm {
	key := ""
	if req.ToolName != "" && req.ReqID == "" && len(req.ReqIDs) == 0 {
		key = hooks.PermissionKey(hookInput{
			SessionID: wireids.SessionID(req.SessionID),
			AgentID:   hookwire.AgentID(req.AgentID),
			ToolName:  req.ToolName,
			ToolInput: hookwire.Payload(req.ToolInput),
		})
	}
	proj := resident.NewPermCompleteRequest(req.SessionID, pid, req.ReqID, req.ReqIDs,
		string(req.ToolUseID), req.AgentID, req.ToolName, key, req.Reason == "turn_complete")
	return r.permLedger().Complete(proj, time.Now())
}

// acquirePerm joins the process-long permission ledger.
func (r *ccPluginRegistry) acquirePerm(req ccPluginPermRequest, pid int, permKey string) (entry *ccPluginPerm, startAsk, alreadyDone bool) {
	proj := resident.NewPermRequest(string(req.SessionID), pid, req.ReqID, string(req.ToolUseID),
		req.ToolName, string(req.AgentID), permKey)
	return r.permLedger().Acquire(proj, time.Now())
}

// permEntryForTest is the white-box lookup the node-root permission tests use.
func (r *ccPluginRegistry) permEntryForTest(sessionID string, pid int, reqID string) *ccPluginPerm {
	return r.permLedger().Lookup(resident.NewPermID(sessionID, pid, reqID))
}

// seedActivePermForTest installs one open permission entry.
func (r *ccPluginRegistry) seedActivePermForTest(sessionID string) {
	ledger := r.permLedger()
	entry := resident.NewPermForTest(resident.NewPermRequest(sessionID, 0, "seed", "", "Bash", "", ""), time.Now())
	ledger.SeedForTest(entry)
}

// ccPluginPermAttempt keeps the historical helper name for the permission tests.
func ccPluginPermAttempt(pid int, reqID string) string { return peer.PermAttempt(pid, reqID) }

// validCCPluginReqID keeps the historical helper name.
func validCCPluginReqID(id string) bool { return peer.ValidReqID(id) }

// clipReason keeps the historical helper name.
func clipReason(s string) string { return peer.ClipReason(s) }

// ccPluginNeedle/ccPluginSeen keep the historical names for root call sites.
func ccPluginNeedle(text string) string { return peer.PluginNeedle(text) }
func ccPluginSeen(path string, offset int64, needle string) bool {
	return peer.PluginSeen(path, offset, needle)
}

// ccPluginName stays available to root call sites/tests.
const ccPluginName = peer.PluginName

// setPermIdleTTLForTest shortens the ledger idle window for a test.
func setPermIdleTTLForTest(d time.Duration) func() {
	old := resident.PermIdleTTL
	resident.PermIdleTTL = d
	return func() { resident.PermIdleTTL = old }
}

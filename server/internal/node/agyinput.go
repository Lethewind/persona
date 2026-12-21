package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Commands waiting for input in Antigravity (agy) panes (#14527, docs/integrations/engines.md "Commands waiting for
// input"). agy runs a long command as a background task of its conversation. When that command stops at a prompt (a
// password, a pasted token, a sign-in code), nothing in the pane can answer it: what is typed there goes to agy's own
// input box, and agy holds every message while a non-daemon background task runs, so a message that carries the answer
// does not even start a turn until the task ends. The node reads the pane's conversation instead: a task whose output
// stops at a prompt is a command-input card in the node's card list (codexask.go), and the owner's line goes straight
// into the task through agy's language server, as agy's own manage_task send_input does, never through the model.
//
// What agy keeps of a conversation, under <agy data>/brain/<conversation>/.system_generated/:
//
//	tasks/task-N.log     the task's output as its pseudo-terminal wrote it, a prompt last and no newline after it
//	messages/<id>.json   messages to the conversation: "Task id \"<conversation>/task-N\" finished with result: ..." or
//	                     "... was canceled with result: ..." from <conversation>/task-N when a task ends, a notice from
//	                     "system" when a restart stopped them
//	logs/transcript.jsonl the step that started a task ("... background task with task id: <conversation>/task-N",
//	                     then "Task Description: <command>")

const (
	// agyInputQuiet: a prompt is asked once it has been the output's last line this long.
	agyInputQuiet = agyinput.Quiet
	// agyInputMaxAge: task logs not written for longer are not looked at.
	agyInputMaxAge = agyinput.MaxAge
	// agyInputStartKeep: how long a pane's agy start time is kept before it is read again.
	agyInputStartKeep = agyinput.StartKeep
	// agyInputSendWait bounds finding agy's language server and its answer to the line.
	agyInputSendWait = agyinput.SendWait
	// agyInputScanKeep: how long the card list takes one reading of a pane's processes.
	agyInputScanKeep = agyinput.ScanKeep
)

// Codes of a refusal to type an answer; the manager says each in the answering app's language (fleet_ix_command.go).
const (
	codeCommandInputLine        = agyinput.CodeLine
	codeCommandInputUnreachable = agyinput.CodeUnreachable
	codeCommandInputRefused     = agyinput.CodeRefused
	codeCommandInputUnconfirmed = agyinput.CodeUnconfirmed
	codeCommandInputGone        = agyinput.CodeGone
)

// agyInputEnv names the variables agy puts in the environment of every command it runs.
const (
	agyLSAddressEnv = agyinput.LSAddressEnv
	agyLSTokenEnv   = agyinput.LSTokenEnv
)

// agyInputs is what the node remembers between two readings of the agy panes' tasks.
type agyInputs struct {
	mu     sync.Mutex
	logs   map[string]agyLogSeen     // task log path → how it looked
	convs  map[string]*agyConvSeen   // conversation → the messages read so far
	starts map[string]agyPaneStarted // pane → when its agy started
	cards  map[string]agyInputCardAt // card id → the card as first made (CreatedAt and the title stay)
	scans  map[string]agyPaneScan    // pane → the last reading of its processes (the language server left out)
}

// agyLogSeen is a task log as the last reading saw it.
type agyLogSeen struct {
	size        int64
	mod         time.Time
	since, seen time.Time // since: when it first looked like this; seen: the last reading that looked
	// over: the task waits for nothing as long as its log looks like this (it ended, agy answered its prompt, or no
	// command of agy's ran when it was last written): a dead task never writes again, so its card never comes back.
	over bool
}

// agyConvSeen is what a conversation's messages say of its tasks.
type agyConvSeen struct {
	read    map[string]bool // message files read (they do not change once written)
	ended   map[string]bool // tasks with an end message
	restart time.Time       // the newest restart notice: no task started before it runs
	seen    time.Time
}

// agyPaneStarted is when a pane's agy started (zero when the system does not tell), and when that was read.
type agyPaneStarted struct {
	start, at time.Time
}

// agyInputCardAt is a card as first made, and the last reading that listed it.
type agyInputCardAt struct {
	ix   proto.Interaction
	seen time.Time
}

// agyInputPane is an agy pane whose conversation is known.
type agyInputPane struct {
	id, pane, cwd, conversation string
}

// agyWaitingTask is a task stopped at a prompt. The root shape keeps the
// white-box tests on the lowercase fields; the card-id rule itself lives in
// agentexec/agy/agyinput (CommandID).
type agyWaitingTask struct {
	conversation, task string
	path               string // the task's log
	size               int64  // the log's size at the prompt: a later prompt in the same task is another card
	prompt, output     string
	secret             bool
}

// commandInputID is a waiting task's card id: its conversation, its task and where in its output the prompt is.
func commandInputID(w agyWaitingTask) string {
	return agyinput.CommandID(w.conversation, w.task, w.size)
}

// commandInputCards are the cards of the commands waiting for input in agy panes, for the node's card list
// (syncCodexCards): one per task stopped at a prompt for agyInputQuiet. Cheap when nothing waits: a directory listing
// and a stat per recent task log.
func (n *Node) commandInputCards(ctx context.Context) []proto.Interaction {
	if runtime.GOOS == "windows" { // agy's environment cannot be read there, so no answer could reach a task
		return nil
	}
	now := time.Now()
	var cards []proto.Interaction
	for _, p := range n.agyInputPanes() {
		for _, w := range n.agyWaiting(ctx, p, now, true) {
			cards = append(cards, n.agyInputCard(p, w, now))
		}
	}
	n.cx.input.prune(now)
	return cards
}

// agyInputPanes are the live agy panes whose conversation the node knows, in id order.
func (n *Node) agyInputPanes() []agyInputPane {
	var rows []agyInputPane
	n.mu.Lock()
	for id, a := range n.agents {
		if a.Agent == agyAgent && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && a.AgentStatus != proto.StatusInterrupted {
			rows = append(rows, agyInputPane{id: id, pane: a.PaneID, cwd: a.Cwd})
		}
	}
	n.mu.Unlock()
	out := rows[:0]
	for _, r := range rows {
		if r.conversation = n.agyConversation(r.id, r.pane); r.conversation != "" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b agyInputPane) int { return strings.Compare(a.id, b.id) })
	return out
}

// agyWaiting are the tasks of p's conversation stopped at a prompt: a log written in the last day, by the agy that
// runs the pane now, whose output ends in a prompt (quiet: one that has not changed for agyInputQuiet) and that is not
// over (agyTaskWords.over). The card list (quiet) also reads the pane's processes: with no command of agy's running there,
// a task whose log was last written before that reading is over. Without quiet (an answer checking its card), the
// prompt only has to be there, and the answer reads the processes itself.
func (n *Node) agyWaiting(ctx context.Context, p agyInputPane, now time.Time, quiet bool) []agyWaitingTask {
	logs := n.agyTaskLogs(p, now)
	if len(logs) == 0 {
		return nil
	}
	word := n.agyTaskWordsOf(p.conversation, now)
	var out []agyWaitingTask
	for _, c := range logs {
		if quiet && !n.cx.input.quietFor(c.path, c.info, now) {
			continue
		}
		prompt, output, secret, ok := agyLogPrompt(c.path, c.info.Size())
		if !ok {
			continue
		}
		if word.over(ctx, p, c.task, c.info) {
			n.cx.input.markOver(c.path, c.info, now)
			continue
		}
		if quiet {
			// A prompt nobody can answer any more: the command that printed it no longer runs.
			if scan := n.agyPaneScanKept(ctx, p.pane, now); scan.None() && c.info.ModTime().Before(scan.At()) {
				n.cx.input.markOver(c.path, c.info, now)
				continue
			}
		}
		out = append(out, agyWaitingTask{conversation: p.conversation, task: c.task, path: c.path, size: c.info.Size(),
			prompt: prompt, output: output, secret: secret})
	}
	return out
}

// agyTaskFile is a task log of a conversation: the task's name, the log's path and how it looks.
type agyTaskFile struct {
	task, path string
	info       os.FileInfo
}

// agyTaskLogs are the task logs of p's conversation written in the last day, but those known to be over as they look.
func (n *Node) agyTaskLogs(p agyInputPane, now time.Time) []agyTaskFile {
	dir := filepath.Join(n.agyRootFor(p.conversation), "brain", p.conversation, ".system_generated", "tasks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []agyTaskFile
	for _, e := range entries {
		task, ok := strings.CutSuffix(e.Name(), ".log")
		if !ok || !agyTaskRe.MatchString(task) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 || now.Sub(info.ModTime()) > agyInputMaxAge {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if n.cx.input.isOver(path, info, now) {
			continue
		}
		found = append(found, agyTaskFile{task, path, info})
	}
	return found
}

// agyTaskWords is what a conversation says of its tasks, for one reading: its messages (read at once: only the files
// not read yet are opened) and its transcript (read when a task first needs it: parsed once per change, agyusage.go).
type agyTaskWords struct {
	n                  *Node
	conversation, root string
	now                time.Time
	conv               agyConvSeen
	tasks              *agyBackgroundTasks
	started            *time.Time
}

func (n *Node) agyTaskWordsOf(conversation string, now time.Time) *agyTaskWords {
	root := n.agyRootFor(conversation)
	dir := filepath.Join(root, "brain", conversation, ".system_generated", "messages")
	return &agyTaskWords{n: n, conversation: conversation, root: root, now: now, conv: n.cx.input.messages(conversation, dir, now)}
}

// over says whether task, its log looking as info, waits for nothing any more:
//   - its end message (finished, failed, canceled, killed, stopped) or a restart notice after its last output, in the
//     conversation's messages;
//   - its end in the transcript (agyBackground: the end the model was told of, a kill, a status or a full task list
//     without it), or agy typing into it itself (manage_task send_input) after its last output;
//   - its log older than the pane's agy: an earlier agy left it at its prompt, and it died with that agy.
func (w *agyTaskWords) over(ctx context.Context, p agyInputPane, task string, info os.FileInfo) bool {
	if w.conv.ended[task] || !w.conv.restart.IsZero() && !info.ModTime().After(w.conv.restart) {
		return true
	}
	if w.tasks == nil {
		w.tasks = &agyBackgroundTasks{}
		if meta, ok := w.n.agyTranscriptMetaIn(w.root, w.conversation, w.now.UTC(), agyTranscriptPath); ok {
			w.tasks = &meta.background
		}
	}
	if w.tasks.TaskOver(w.conversation+"/"+task, info.ModTime()) {
		return true
	}
	if w.started == nil {
		started := w.n.agyPaneStart(ctx, p.pane, w.now)
		w.started = &started
	}
	return !w.started.IsZero() && info.ModTime().Before(*w.started)
}

// agyTaskRe is a background task's name as agy gives it.
var agyTaskRe = agyinput.TaskRe

// agyLogPrompt reads the end of a task log of size bytes.
func agyLogPrompt(path string, size int64) (prompt, output string, secret, ok bool) {
	return agyinput.LogPrompt(path, size)
}

// agyPaneStart is when the agy running pane started, zero when that cannot be told (kept agyInputStartKeep).
func (n *Node) agyPaneStart(ctx context.Context, pane string, now time.Time) time.Time {
	if s, ok := n.cx.input.started(pane, now); ok {
		return s
	}
	var start time.Time
	if pids, err := n.paneProcesses(ctx, pane); err == nil {
		for _, pid := range pids {
			if t, ok := procinfo.StartTime(pid); ok && (start.IsZero() || t.Before(start)) {
				start = t
			}
		}
	}
	n.cx.input.setStarted(pane, start, now)
	return start
}

// agyInputCard is w's card, made once per id: the same CreatedAt and title on every list.
func (n *Node) agyInputCard(p agyInputPane, w agyWaitingTask, now time.Time) proto.Interaction {
	id := commandInputID(w)
	if ix, ok := n.cx.input.card(id, now); ok {
		return ix
	}
	title := proto.Session{Cwd: p.cwd}
	n.agyPaneTitle(&title, w.conversation)
	if title.Title == "" && p.cwd != "" {
		title.Title = filepath.Base(p.cwd)
	}
	ix := newCommandInputCard(id, p.id, title.Title, p.cwd, agyAgent, agyLabel, now, proto.CommandInput{
		Command: n.agyTaskCommand(w.conversation, w.task), Task: w.task, Prompt: w.prompt, Output: w.output, Masked: w.secret,
	})
	n.cx.input.keepCard(id, ix, now)
	return ix
}

func newCommandInputCard(id, session, title, cwd, agent, label string, now time.Time, in proto.CommandInput) proto.Interaction {
	input, _ := json.Marshal(in)
	return proto.Interaction{
		ID: id, SessionID: session, SessionTitle: title, Cwd: cwd, Kind: proto.IxPermission,
		CreatedAt: now.UTC(), ExpiresAt: now.Add(agyInputMaxAge).UTC(), ToolName: proto.CommandInputTool, ToolInput: input,
		Summary: i18n.T(i18n.Default, "command-input.summary", i18n.Args{"prompt": in.Prompt}),
		Fields: []proto.Field{{Key: proto.CommandInputField, Label: in.Prompt, Secret: true,
			Placeholder: i18n.T(i18n.Default, "command-input.placeholder")}},
		Agent: agent, AgentLabel: label,
	}
}

// agyLabel is what the apps call agy on a card that is not Claude Code's.
const agyLabel = "Antigravity"

// agyTaskCommand is the command a task runs, as its start step describes it ("Task Description: …"), "" when the end
// of the transcript does not say.
func (n *Node) agyTaskCommand(conversation, task string) string {
	path := filepath.Join(n.agyRootFor(conversation), "brain", conversation, agyTranscriptPath)
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	return agyTaskCommandAt(f, info.Size(), conversation, task)
}

func agyTaskCommandAt(r io.ReaderAt, size int64, conversation, task string) string {
	return agyinput.TaskCommandAt(r, size, conversation, task)
}

// commandInputAnswer types the owner's answer to a command-input card into its task (codexAnswer hands it over).
// Not now and a hand-back type nothing, and the same prompt is not asked again; a line goes only into the prompt the
// card was made from, or nothing is typed (prompt_changed). A task that waits for nothing any more (it ended, agy
// answered the prompt itself, or no command of agy's runs under the pane) types nothing either, and its card ends
// (command_input_gone). After the line went in, the same prompt is not asked again either: a command that echoes
// nothing still has it last until it prints more.
func (n *Node) commandInputAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	switch {
	case r.Cancel:
		return fmt.Errorf("a command's prompt cannot be closed without an answer")
	case r.Dismiss || r.Allow == nil || !*r.Allow:
		n.cx.dismiss(session, id)
		return nil
	}
	line := r.Values[proto.CommandInputField]
	if problem := proto.CommandInputLineProblem(line); problem != "" {
		return refusal(codeCommandInputLine, i18n.T(i18n.Default, "command-input.line_"+problem), map[string]any{"problem": problem})
	}
	now := time.Now()
	p, w, err := n.agyCardFor(ctx, session, id, now)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
	defer cancel()
	scan, err := n.agyScanPane(ctx, p.pane, now)
	if err == nil && scan.None() {
		n.logf("command input %s: no command of agy's runs under the pane any more", id)
		if info, err := os.Stat(w.path); err == nil && info.Size() == w.size {
			n.cx.input.markOver(w.path, info, now)
		}
		return n.commandInputGone(session, id)
	}
	var ls agyLS
	if err == nil {
		ls, err = scan.LanguageServer()
	}
	if err != nil {
		n.logf("command input %s: %v", id, err)
		return refusal(codeCommandInputUnreachable, i18n.T(i18n.Default, "command-input.unreachable"), nil)
	}
	if err := ls.SendTaskInput(ctx, w.conversation, w.task, line); err != nil {
		n.logf("command input %s: %v", id, err) // the error never holds the line or the token
		if errors.Is(err, errAgyUnconfirmed) {
			// The request went out: agy may have typed the line. Not "nothing typed", so sending it again is the
			// owner's call after a look at the command (the card stays, saying so).
			data, _ := json.Marshal(map[string]any{"delivered": "unknown"})
			return &rpc.Error{Code: codeCommandInputUnconfirmed, Message: i18n.T(i18n.Default, "command-input.unconfirmed"), Data: data}
		}
		return refusal(codeCommandInputRefused, i18n.T(i18n.Default, "command-input.refused", i18n.Args{"reason": err.Error()}), nil)
	}
	n.logf("command input %s: typed a line into %s", id, w.task)
	n.cx.dismiss(session, id)
	return nil
}

// commandInputGone ends card id of session: nothing was typed, and the card is not listed again.
func (n *Node) commandInputGone(session, id string) error {
	n.cx.dismiss(session, id)
	return refusal(codeCommandInputGone, i18n.T(i18n.Default, "command-input.gone"), nil)
}

// agyCardFor is the pane and the task of card id of session while the task still waits on the prompt the card was made
// from. Otherwise it is the refusal to answer: prompt_changed when the output went on past the prompt (or the card is
// not known here), command_input_gone, the card ended, when the task waits for nothing any more (agyTaskWords.over).
func (n *Node) agyCardFor(ctx context.Context, session, id string, now time.Time) (agyInputPane, agyWaitingTask, error) {
	moved := refusal(screen.PromptChanged, i18n.T(i18n.Default, "command-input.prompt_changed"), nil)
	for _, p := range n.agyInputPanes() {
		if p.id != session {
			continue
		}
		for _, w := range n.agyWaiting(ctx, p, now, false) {
			if commandInputID(w) == id {
				return p, w, nil
			}
		}
		// Not waiting on that prompt: over, when the card's task is (its log as it looks now), else moved on.
		task := n.cx.input.cardTask(id)
		if task == "" {
			return p, agyWaitingTask{}, moved
		}
		path := filepath.Join(n.agyRootFor(p.conversation), "brain", p.conversation, ".system_generated", "tasks", task+".log")
		info, err := os.Stat(path)
		if err != nil || n.cx.input.isOver(path, info, now) || n.agyTaskWordsOf(p.conversation, now).over(ctx, p, task, info) {
			n.logf("command input %s: the task waits for nothing any more", id)
			return p, agyWaitingTask{}, n.commandInputGone(session, id)
		}
		return p, agyWaitingTask{}, moved
	}
	return agyInputPane{}, agyWaitingTask{}, moved
}

// agyLS is an agy language server: where it listens, and the CSRF token it asks for.
type agyLS = agyinput.LS

// agyProcEnv reads the language server's two variables from a process's environment: nil when the environment cannot
// be read, empty when it names neither. Tests stand in for it.
var agyProcEnv = readAgyProcEnv

// agyPaneScan is a reading of the processes under a pane's agy.
type agyPaneScan = agyinput.PaneScan

// agyLanguageServer is the language server of the agy running pane.
func (n *Node) agyLanguageServer(ctx context.Context, pane string) (agyLS, error) {
	scan, err := n.agyScanPane(ctx, pane, time.Now())
	if err != nil {
		return agyLS{}, err
	}
	return scan.LanguageServer()
}

// agyScanPane reads the processes under pane, breadth first from what the pane runs, up to the first of agy's commands.
// The traversal and language-server rule live in agentexec/agy/agyinput; the node supplies process discovery.
func (n *Node) agyScanPane(ctx context.Context, pane string, now time.Time) (agyPaneScan, error) {
	roots, err := n.paneProcesses(ctx, pane)
	if err != nil {
		return agyPaneScan{}, fmt.Errorf("the pane's processes: %w", err)
	}
	if len(roots) == 0 {
		return agyPaneScan{}, errors.New("the pane runs no process the engine names")
	}
	procs, err := listProcs(ctx)
	if err != nil {
		return agyPaneScan{}, fmt.Errorf("the process table: %w", err)
	}
	children := procChildren(procs)
	return agyinput.ScanProcessTreeAt(ctx, roots, children, agyProcEnv, now)
}

// agyPaneScanKept is a reading of pane's processes for the card list, at most agyInputScanKeep old. A reading that
// failed counts as one that could not tell. The language server is not kept.
func (n *Node) agyPaneScanKept(ctx context.Context, pane string, now time.Time) agyPaneScan {
	if s, ok := n.cx.input.scan(pane, now); ok {
		return s
	}
	s, err := n.agyScanPane(ctx, pane, now)
	if err != nil {
		s = agyinput.NewPaneScan(now)
		s.SetUnread(true)
	}
	s.ClearLS()
	n.cx.input.setScan(pane, s)
	return s
}

// readAgyProcEnv reads the two variables from pid's environment as it was started.
func readAgyProcEnv(pid int) map[string]string {
	env, err := readProcEnviron(pid)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return map[string]string{}
	case err != nil || env == "":
		return nil
	}
	return agyinput.ReadProcEnvBlob(env)
}

// loopbackAddress: addr is host:port with a loopback host.
func loopbackAddress(addr string) bool { return agyinput.LoopbackAddress(addr) }

const agyLSService = agyinput.LSService
const agyLSMethod = agyinput.LSMethod

func (n *Node) agyTerminalDirectSend(ctx context.Context, id, text string) error {
	return n.agyTerminalDirect(ctx, id, func(ls agyLS, ctx context.Context, conversation string) error {
		return ls.SendCascadeMessage(ctx, conversation, text)
	})
}

func (n *Node) agyTerminalDirectCancel(ctx context.Context, id string) error {
	return n.agyTerminalDirect(ctx, id, agyLS.CancelCascadeInvocation)
}

func (n *Node) agyTerminalDirectInteraction(ctx context.Context, id string, interaction json.RawMessage) error {
	return n.agyTerminalDirect(ctx, id, func(ls agyLS, ctx context.Context, conversation string) error {
		return ls.HandleCascadeInteraction(ctx, conversation, interaction)
	})
}

func (n *Node) agyTerminalDirect(ctx context.Context, id string, call func(agyLS, context.Context, string) error) error {
	a, ok := n.agent(id)
	if !ok || a.Agent != agyAgent || a.PaneID == "" || a.AgentStatus == proto.StatusOffline || a.AgentStatus == proto.StatusInterrupted {
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), nil)
	}
	conversation := n.agyConversation(id, a.PaneID)
	if !uuidRe.MatchString(conversation) {
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), nil)
	}
	ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
	defer cancel()
	ls, err := n.agyLanguageServer(ctx, a.PaneID)
	if err != nil {
		return err
	}
	if n.agyCompanionDriving(conversation) {
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": "agy_acp_active"})
	}
	return call(ls, ctx, conversation)
}

// agyCompanionDriving: the Antigravity companion runs its own turn on conversation, or is within that turn's settle
// window: nothing from a terminal's language server may go into it then (agy_acp_active).
func (n *Node) agyCompanionDriving(conversation string) bool {
	runtimeID := agyAgent + "-" + conversation
	row, owner, listed := n.runtimes.rowOf(runtimeID)
	now := agyPresenceNow()
	return n.runtimes.agyCompanionOwnsWrite(conversation, now, now) ||
		(listed && n.isBuiltinAgyRuntime(owner) && agyRuntimeRowActive(row) && !n.runtimes.agyNativeRows()[runtimeID])
}

// errAgyUnconfirmed mirrors the leaf sentinel for root callers.
var errAgyUnconfirmed = agyinput.ErrUnconfirmed

// messages is what conversation's messages directory says of its tasks now: the files not read yet are read once.
func (s *agyInputs) messages(conversation, dir string, now time.Time) agyConvSeen {
	entries, _ := os.ReadDir(dir)
	s.mu.Lock()
	if s.convs == nil {
		s.convs = map[string]*agyConvSeen{}
	}
	c := s.convs[conversation]
	if c == nil {
		c = &agyConvSeen{read: map[string]bool{}, ended: map[string]bool{}}
		s.convs[conversation] = c
	}
	c.seen = now
	var unread []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && e.Type().IsRegular() && !c.read[e.Name()] {
			unread = append(unread, e.Name())
		}
	}
	s.mu.Unlock()
	notes := map[string]agyMessageNote{}
	for _, name := range unread {
		if task, restart, ok := agy.ReadTaskMessage(filepath.Join(dir, name), conversation); ok {
			notes[name] = agyMessageNote{task: task, restart: restart}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, m := range notes {
		c.read[name] = true
		if m.task != "" {
			c.ended[m.task] = true
		}
		if m.restart.After(c.restart) {
			c.restart = m.restart
		}
	}
	return agyConvSeen{ended: maps.Clone(c.ended), restart: c.restart}
}

// agyMessageNote is what one message file says of the conversation's tasks.
type agyMessageNote struct {
	task    string
	restart time.Time
}

// quietFor says whether the log at path has looked as it does (size, modification time) for agyInputQuiet.
func (s *agyInputs) quietFor(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]agyLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = agyLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.seen = now
	s.logs[path] = l
	return now.Sub(l.since) >= agyInputQuiet
}

// isOver says whether the log at path, looking as info, is of a task known to wait for nothing (markOver).
func (s *agyInputs) isOver(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.logs[path]
	if !ok || !l.over || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		return false
	}
	l.seen = now
	s.logs[path] = l
	return true
}

// markOver remembers that the task whose log is at path waits for nothing while its log looks as info.
func (s *agyInputs) markOver(path string, info os.FileInfo, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]agyLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = agyLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.over, l.seen = true, now
	s.logs[path] = l
}

func (s *agyInputs) scan(pane string, now time.Time) (agyPaneScan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.scans[pane]
	return sc, ok && now.Sub(sc.At()) < agyInputScanKeep
}

func (s *agyInputs) setScan(pane string, sc agyPaneScan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scans == nil {
		s.scans = map[string]agyPaneScan{}
	}
	s.scans[pane] = sc
}

// cardTask is the task card id was made for, "" when the card is not known (any more).
func (s *agyInputs) cardTask(id string) string {
	s.mu.Lock()
	c, ok := s.cards[id]
	s.mu.Unlock()
	if !ok {
		return ""
	}
	var in proto.CommandInput
	if json.Unmarshal(c.ix.ToolInput, &in) != nil || !agyTaskRe.MatchString(in.Task) {
		return ""
	}
	return in.Task
}

func (s *agyInputs) started(pane string, now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.starts[pane]
	return st.start, ok && now.Sub(st.at) < agyInputStartKeep
}

func (s *agyInputs) setStarted(pane string, start, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts == nil {
		s.starts = map[string]agyPaneStarted{}
	}
	s.starts[pane] = agyPaneStarted{start: start, at: now}
}

func (s *agyInputs) card(id string, now time.Time) (proto.Interaction, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cards[id]
	if ok {
		c.seen = now
		s.cards[id] = c
	}
	return c.ix, ok
}

func (s *agyInputs) keepCard(id string, ix proto.Interaction, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cards == nil {
		s.cards = map[string]agyInputCardAt{}
	}
	s.cards[id] = agyInputCardAt{ix: ix, seen: now}
}

// prune forgets what no reading looked at for a minute: logs, conversations, panes and cards that went away.
func (s *agyInputs) prune(now time.Time) {
	const keep = time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, l := range s.logs {
		if now.Sub(l.seen) > keep {
			delete(s.logs, k)
		}
	}
	for k, c := range s.convs {
		if now.Sub(c.seen) > keep {
			delete(s.convs, k)
		}
	}
	for k, st := range s.starts {
		if now.Sub(st.at) > keep {
			delete(s.starts, k)
		}
	}
	for k, sc := range s.scans {
		if now.Sub(sc.At()) > keep {
			delete(s.scans, k)
		}
	}
	for k, c := range s.cards {
		if now.Sub(c.seen) > keep {
			delete(s.cards, k)
		}
	}
}

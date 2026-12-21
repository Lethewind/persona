package t3code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (b *t3codeBridge) request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "runtime.check_idle" {
		return map[string]bool{"idle": b.checkIdle(ctx) && ctx.Err() == nil}, nil
	}
	var p struct {
		SessionID string        `json:"session_id"`
		Limit     int           `json:"limit"`
		BeforeSeq *int          `json:"before_seq"`
		AfterSeq  *int          `json:"after_seq"`
		Text      string        `json:"text"`
		Images    []proto.Image `json:"images"`
		Steer     bool          `json:"steer"`
		Cwd       string        `json:"cwd"`
		Prompt    string        `json:"prompt"`
		Resume    string        `json:"resume"`
		Launcher  string        `json:"launcher"`
		AgentType string        `json:"agent_type"`
		Model     string        `json:"model"`
		Effort    string        `json:"effort"`
		Mode      string        `json:"permission_mode"`
		Title     string        `json:"title"`
	}
	_ = json.Unmarshal(params, &p)
	var pics []t3codePicture // checked before anything is sent: a picture T3 Code would not take refuses the message
	if (method == "session.send" || method == "session.start") && len(p.Images) > 0 {
		var err error
		if pics, err = t3codePicturesOf(p.Images); err != nil {
			return nil, err
		}
	}
	ok := agentjson.Object{"ok": true}

	switch method {
	case "session.watch", "session.unwatch":
		return ok, nil // the session list's rev says when to read again
	case "session.start":
		if p.Resume != "" {
			if sid, threadID := b.known(p.Resume); threadID != "" {
				return b.resumed(ctx, sid, threadID, p.Prompt, pics)
			}
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: 只能接着 T3 Code 里还在的线程"}
		}
		asked := t3codeAsked{launcher: strings.TrimSpace(p.Launcher), kind: strings.TrimSpace(p.AgentType),
			model: strings.TrimSpace(p.Model), effort: strings.TrimSpace(p.Effort), mode: strings.TrimSpace(p.Mode)}
		if strings.TrimSpace(p.Prompt) == "" && len(pics) == 0 {
			return b.openWaiting(ctx, p.Cwd, asked) // T3 Code starts a thread only with its first message: it waits for one
		}
		return b.startThread(ctx, p.Cwd, p.Prompt, pics, asked)
	}

	b.mu.Lock()
	threadID := b.threadOf[p.SessionID]
	_, waits := b.waiting[p.SessionID]
	b.mu.Unlock()
	if threadID == "" && waits {
		return b.waitingRequest(ctx, method, p.SessionID, p.Text, pics, p.Steer)
	}
	if threadID == "" {
		return nil, &rpc.Error{Code: "session_gone", Message: "这个会话已经不在 T3 Code 里了"}
	}

	switch method {
	case "session.items":
		return b.sessionItems(ctx, threadID, p.Limit, p.BeforeSeq, p.AfterSeq)
	case "session.send":
		if strings.TrimSpace(p.Text) == "" && len(pics) == 0 {
			return ok, nil
		}
		lock := b.lockThread(threadID)
		lock.Lock()
		queued, err := b.send(ctx, threadID, p.Text, pics, p.Steer)
		lock.Unlock()
		if err != nil {
			return nil, err
		}
		if queued { // it waits behind the running turn, or the question that turn waits on (docs/integrations/runtimes.md)
			return agentjson.Object{"ok": true, "queued": true}, nil
		}
		return ok, nil
	case "session.queue.send_now":
		return b.sendNow(ctx, threadID)
	case "session.seen": // seen in Persona: T3 Code's own read mark follows, so the thread is not Done there either
		return ok, b.seen.Visit(ctx, threadID)
	case "session.interrupt":
		// Stop keeps T3 Code's meaning: thread.stop ends the turn, stops the thread's delegated tasks and holds its
		// queue, which stays listed on the row and goes with Send now (t3codebridge_queue.go).
		lock := b.lockThread(threadID)
		lock.Lock()
		var res struct {
			Status string `json:"status"`
		}
		// Above the bridge's ceiling, with a full-access session signed in for this stop (actOnThread).
		err := b.actOnThread(ctx, threadID, "stop", "t3_thread_interrupt", agentjson.Object{"threadId": threadID, "stop": true}, &res)
		lock.Unlock()
		var signIn *t3codeSignInError
		if errors.As(err, &signIn) || t3codeEscalationDenied(err) {
			b.logf("t3code bridge: stopping thread %s: %v", threadID, err)
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: 这个线程的权限比 Persona 拿到的高，请在 T3 Code 里停下它"}
		}
		if err != nil {
			return nil, err
		}
		b.wakeSoon()
		return ok, nil
	case "session.rename":
		title := strings.Join(strings.Fields(p.Title), " ")
		if title == "" {
			return ok, nil // a tab's name: a T3 Code thread has no tab
		}
		if err := b.rename(ctx, threadID, title); err != nil {
			return nil, err
		}
		return ok, nil
	case "session.close":
		// Closing archives the thread: above the bridge's ceiling, with a full-access session signed in for this close
		// (actOnThread), as a stop is. T3 Code refuses the bridge's own session there (runtime_mode_escalation_denied).
		err := b.actOnThread(ctx, threadID, "close", "t3_thread_organize", agentjson.Object{"threadId": threadID, "action": "archive"}, nil)
		var signIn *t3codeSignInError
		if errors.As(err, &signIn) || t3codeEscalationDenied(err) {
			b.logf("t3code bridge: closing thread %s: %v", threadID, err)
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: 这个线程的权限比 Persona 拿到的高，请在 T3 Code 里归档它"}
		}
		if err != nil {
			return nil, err
		}
		b.wakeSoon()
		return ok, nil
	default:
		return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: " + method}
	}
}

// t3codeSendResult is what `t3 thread send --json`, `t3_thread_send` and `t3_thread_send_attachments` answer.
type t3codeSendResult struct {
	Status   string `json:"status"`
	Delivery string `json:"delivery"`
}

func (r t3codeSendResult) queued() bool {
	if r.Delivery != "" {
		return r.Delivery == "queued"
	}
	return r.Status == "queued"
}

// send sends a message to the thread threadID:
//   - with pictures, through T3 Code's MCP attachment tools (t3codebridge_pictures.go; T3 Code's
//     t3_thread_send_attachments accepts no mode argument and hardcodes mode "auto" server-side);
//   - with steer true on a busy thread (text only), through MCP t3_thread_send with mode "steer" (sendSteer),
//     falling back to `t3 thread send` only on explicit pre-dispatch refusals so a message is never delivered twice;
//   - otherwise through `t3 thread send` (mode "queue" on busy threads, starting a turn on idle threads).
//
// queued is T3 Code saying the message only waits behind the thread's running turn (a busy thread gets it as its next
// turn), a turn that may be waiting on a question.
func (b *t3codeBridge) send(ctx context.Context, threadID, text string, pics []t3codePicture, steer bool) (queued bool, err error) {
	if len(pics) > 0 {
		var said t3codeSendResult
		if err := b.sendPictures(ctx, threadID, text, pics, &said); err != nil {
			return false, err
		}
		b.wakeSoon()
		return said.queued(), nil
	}
	if steer && b.isThreadBusy(threadID) {
		queued, fallback, err := b.sendSteer(ctx, threadID, text)
		if !fallback {
			return queued, err
		}
	}
	var said t3codeSendResult
	out, err := Run(ctx, text, "thread", "send", "--json", threadID, "-")
	if err != nil {
		return false, err
	}
	_ = json.Unmarshal(out, &said)
	b.wakeSoon()
	return said.queued(), nil
}

// isThreadBusy reports whether threadID's last listed status is an active run.
func (b *t3codeBridge) isThreadBusy(threadID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return t3codeLive(b.threads[threadID].Status)
}

// sendSteer attempts to steer a busy thread mid-turn via MCP t3_thread_send with mode "steer" (using actOnThread so
// threads above approval-required sign in a temporary full-access session and revoke it right after).
//
// Duplicate-delivery safety (like codex_remote.go): fallback is true ONLY when T3 Code explicitly refused the call
// before dispatching the message (older server rejecting mode, no steerable running turn, mode/access refusal, or a
// failed full-access sign-in). Any uncertain failure (transport/timeout/HTTP 5xx/orchestration_error/missing receipt)
// returns delivered: "unknown" (uncertain) instead of falling back to `t3 thread send`, which could deliver twice.
func (b *t3codeBridge) sendSteer(ctx context.Context, threadID, text string) (queued bool, fallback bool, err error) {
	var said t3codeSendResult
	args := agentjson.Object{"threadId": threadID, "message": text, "mode": "steer"}
	err = b.actOnThread(ctx, threadID, "steer", "t3_thread_send", args, &said)
	if err == nil {
		if said.Delivery == "" && said.Status == "" {
			return false, false, uncertain(errors.New("t3_thread_send returned no delivery receipt"))
		}
		b.wakeSoon()
		return said.queued(), false, nil
	}
	if t3codeSteerFallsBackToQueue(err) {
		if b.logf != nil {
			b.logf("t3code bridge: steering thread %s fell back to queue: %v", threadID, err)
		}
		return false, true, nil
	}
	if t3codeSteerDefiniteRefusal(err) {
		return false, false, t3codeSteerNotDelivered(err)
	}
	return false, false, uncertain(err)
}

// t3codeSteerNotDelivered states delivered: "none" on a missing or archived thread's refusal: T3 Code refused it before
// dispatching anything, and since #35029 a send error without that mark counts as maybe delivered (#35240). The other
// definite refusals stay as they are.
func t3codeSteerNotDelivered(err error) error {
	var te *t3codeToolError
	if errors.As(err, &te) && (te.Code == "thread_not_found" || te.Code == "thread_not_sendable") {
		return refusal(te.Code, err.Error(), nil)
	}
	return err
}

// t3codeSteerFallsBackToQueue reports whether err proves T3 Code refused t3_thread_send(mode: "steer") before
// dispatching the message, so falling back to `t3 thread send` cannot deliver a duplicate.
func t3codeSteerFallsBackToQueue(err error) bool {
	var signIn *t3codeSignInError
	if errors.As(err, &signIn) || errors.Is(err, errT3CodeSignedOut) {
		return true
	}
	var rpcErr *t3codeRPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == -32602 || rpcErr.Code == -32601 // Invalid params (e.g. unknown mode) / Method not found
	}
	var te *t3codeToolError
	if !errors.As(err, &te) {
		return false
	}
	if t3codeEscalationDenied(err) || te.Code == "capability_denied" || te.Code == "invalid_request" {
		return true
	}
	if te.Code == "thread_not_sendable" {
		return !strings.Contains(strings.ToLower(te.Message), "archived")
	}
	return te.Code == "" && t3codeIsParamRefusal(te.Message)
}

// t3codeIsParamRefusal reports whether a plain-text MCP tool error (no structured code) is a schema or parameter
// rejection before the tool handler ran (e.g. T3 Code's advertisedArgumentsOnly "Unknown argument \"mode\".").
func t3codeIsParamRefusal(msg string) bool {
	s := strings.ToLower(msg)
	for _, needle := range []string{
		"unknown argument",
		"unrecognized",
		"invalid param",
		"invalid argument",
		"unexpected property",
		"additional propert",
		"unknown tool",
		"not supported",
		"unsupported",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// t3codeSteerDefiniteRefusal reports a pre-dispatch refusal where falling back to `t3 thread send` would not help
// (such as a deleted, archived, or disabled thread) while nothing was delivered.
func t3codeSteerDefiniteRefusal(err error) bool {
	var te *t3codeToolError
	if !errors.As(err, &te) {
		return false
	}
	switch te.Code {
	case "thread_not_found", "parent_not_active", "provider_unavailable", "model_unavailable":
		return true
	case "thread_not_sendable":
		return strings.Contains(strings.ToLower(te.Message), "archived")
	}
	return false
}

// known is the Persona session id and T3 thread id of id, a Persona session id or a T3 thread id.
func (b *t3codeBridge) known(id string) (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t := b.threadOf[id]; t != "" {
		return id, t
	}
	if _, ok := b.threads[id]; ok {
		return t3codeSessionID(id), id
	}
	return "", ""
}

// resumed answers a start that resumes a thread T3 Code still has: its prompt and pictures, if any, are sent to it.
func (b *t3codeBridge) resumed(ctx context.Context, sid, threadID, prompt string, pics []t3codePicture) (any, error) {
	if strings.TrimSpace(prompt) != "" || len(pics) > 0 {
		if _, err := b.send(ctx, threadID, prompt, pics, false); err != nil {
			return nil, err
		}
	}
	b.mu.Lock()
	th := b.threads[threadID]
	pr := b.projects[th.ProjectID]
	b.mu.Unlock()
	row, _ := mapT3CodeThread(th, pr)
	if row == nil {
		row = agentjson.Object{"session_id": sid, "status": proto.StatusIdle, "agent": "codex"}
	}
	b.wakeSoon()
	return agentjson.Object{"session": row}, nil
}

// projectFor is the T3 project a new thread in cwd belongs to: the one whose workspace root is the deepest that holds
// cwd. T3 Code starts a thread only in one of its projects.
func (b *t3codeBridge) projectFor(cwd string) (t3codeProject, bool) {
	if cwd == "" {
		return t3codeProject{}, false
	}
	cwd = filepath.Clean(cwd)
	b.mu.Lock()
	defer b.mu.Unlock()
	var best t3codeProject
	for _, p := range b.projects {
		root := strings.TrimSpace(p.WorkspaceRoot)
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		if cwd != root && !strings.HasPrefix(cwd, root+string(filepath.Separator)) {
			continue
		}
		if len(root) > len(filepath.Clean(best.WorkspaceRoot)) || best.ID == "" {
			best = p
		}
	}
	return best, best.ID != ""
}

// startThread starts a thread in the T3 project that holds cwd, with its first message (launch).
func (b *t3codeBridge) startThread(ctx context.Context, cwd, prompt string, pics []t3codePicture, asked t3codeAsked) (any, error) {
	p, found := b.projectFor(cwd)
	if !found {
		return nil, errT3CodeOutsideProjects()
	}
	th, err := b.launch(ctx, p, prompt, pics, asked)
	if err != nil {
		return nil, err
	}
	row, sid := mapT3CodeThread(th, p)
	row["started_by_persona"] = true
	b.mu.Lock()
	b.threadOf[sid] = th.ThreadID
	b.threads[th.ThreadID] = th
	b.rememberEffortLocked(th)
	b.mu.Unlock()
	b.wakeSoon()
	return agentjson.Object{"session": row}, nil
}

// errT3CodeOutsideProjects refuses a start in a folder no T3 project holds: T3 Code starts a thread only in one of its
// projects.
func errT3CodeOutsideProjects() error {
	return &rpc.Error{Code: "unsupported", Message: "unsupported: 这个文件夹不在 T3 Code 的项目里，先在 T3 Code 里把它加成项目"}
}

// launch starts a thread in project p with its first message, with the provider, model, thinking effort and mode
// picked for what its start asked (startFor) and the project's root as its workspace, and answers the thread as the
// bridge knows it until T3 Code lists it. A start with no mode picked goes through `t3 thread start` (with its pictures,
// T3 Code's MCP tools) and gets T3 Code's default mode for that project; one with a mode is launched in that mode
// (launchInMode). Each way it is launched under t3codeLaunchTitle and T3 Code is asked to name it
// (t3codebridge_titles.go).
func (b *t3codeBridge) launch(ctx context.Context, p t3codeProject, prompt string, pics []t3codePicture, asked t3codeAsked) (t3codeThreadListed, error) {
	st, err := b.startFor(ctx, p, asked)
	if err != nil {
		return t3codeThreadListed{}, err
	}
	st.generateTitle = b.namesAtLaunch
	var launched t3codeLaunched
	switch {
	case len(pics) > 0:
		if launched, err = b.launchPictures(ctx, p, prompt, pics, st); err != nil {
			return t3codeThreadListed{}, err
		}
	case st.runtimeMode != "":
		if launched, err = b.launchInMode(ctx, p, prompt, st); err != nil {
			return t3codeThreadListed{}, err
		}
	default:
		// One argument: a title that starts with "-" (a message opening with a list) would read as a flag on its own.
		args := []string{"thread", "start", "--json", "--title=" + t3codeLaunchTitle(prompt)}
		if st.generateTitle {
			args = append(args, "--generate-title")
		}
		if sel := st.sel; sel != nil {
			args = append(args, "--provider", sel.InstanceID, "--model", sel.Model)
			for _, o := range sel.Options {
				args = append(args, "--option", fmt.Sprintf("%s=%v", o.ID, o.Value))
			}
		}
		out, err := Run(ctx, prompt, append(args, p.ID, "-")...)
		if err != nil {
			return t3codeThreadListed{}, err
		}
		_ = json.Unmarshal(out, &launched)
	}
	if launched.ThreadID == "" {
		return t3codeThreadListed{}, errors.New("t3 thread start 没有给出线程")
	}
	if t3codeSessionID(launched.ThreadID) == "" {
		return t3codeThreadListed{}, errors.New("T3 Code 给出的线程 id 用不了")
	}
	th := st.thread(launched, p, prompt)
	if !st.generateTitle {
		b.nameLater(ctx, th)
	}
	return th, nil
}

// thread is a thread just launched with st, as the bridge knows it until T3 Code lists it.
func (st t3codeStart) thread(launched t3codeLaunched, p t3codeProject, prompt string) t3codeThreadListed {
	status := "idle"
	if launched.RunID != nil {
		status = "starting"
	}
	th := t3codeThreadListed{ThreadID: launched.ThreadID, ProjectID: p.ID, Title: t3codeLaunchTitle(prompt), Status: status,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), RuntimeMode: st.runtimeMode, InteractionMode: st.interactionMode,
		effort: st.effort}
	if st.sel != nil {
		th.ProviderInstanceID, th.Model = st.sel.InstanceID, st.sel.Model
	}
	return th
}

// launchInMode launches a thread in project p whose first message is prompt, in st's mode, through t3_thread_launch:
// with the bridge's own session when that mode is within its ceiling (approval-required), else with a full-access
// session signed in for this start and revoked after.
func (b *t3codeBridge) launchInMode(ctx context.Context, p t3codeProject, prompt string, st t3codeStart) (t3codeLaunched, error) {
	var launched t3codeLaunched
	args := st.launchArgs(p, prompt)
	if st.runtimeMode == "approval-required" {
		err := b.mcp.call(ctx, "t3_thread_launch", args, &launched)
		return launched, err
	}
	err := b.withFullAccess(ctx, "start", func(m *t3codeMCP) error {
		return m.call(ctx, "t3_thread_launch", args, &launched)
	})
	return launched, err
}

// launchArgs are t3_thread_launch's arguments for a thread in project p whose first message is text (may be empty): its
// launch title, T3 Code asked to name it when st says so, st's provider, model and options, and st's modes when it has
// them.
func (st t3codeStart) launchArgs(p t3codeProject, text string) agentjson.Object {
	args := agentjson.Object{"projectId": p.ID, "title": t3codeLaunchTitle(text)}
	if st.generateTitle {
		args["generateTitle"] = true
	}
	if strings.TrimSpace(text) != "" {
		args["message"] = text
	}
	if sel := st.sel; sel != nil {
		ms := agentjson.Object{"instanceId": sel.InstanceID, "model": sel.Model}
		if len(sel.Options) > 0 {
			ms["options"] = sel.Options
		}
		args["modelSelection"] = ms
	}
	if st.runtimeMode != "" {
		args["runtimeMode"], args["interactionMode"] = st.runtimeMode, st.interactionMode
	}
	return args
}

// t3codeTitleOf is the title T3 Code gives a thread started without one: its message's first line.
func t3codeTitleOf(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	return strings.TrimSpace(line)
}

// t3codeTimelineItem is an item of a thread's timeline as t3_thread_read answers it (OrchestratorMcpThreadTimelineItem).
type t3codeTimelineItem struct {
	Position       int     `json:"position"`
	Visibility     string  `json:"visibility"`
	ItemID         string  `json:"itemId"`
	Type           string  `json:"type"`
	Status         string  `json:"status"`
	Title          *string `json:"title"`
	Text           *string `json:"text"`
	TextTruncated  bool    `json:"textTruncated"`
	NextTextOffset int     `json:"nextTextOffset"`
	UpdatedAt      string  `json:"updatedAt"`
}

type t3codeReadResult struct {
	Thread struct {
		ItemCount int `json:"itemCount"`
	} `json:"thread"`
	Items []t3codeTimelineItem `json:"items"`
}

// t3codeToolTypes are the timeline items that show as a tool's call.
var t3codeToolTypes = map[string]string{
	"command_execution": "Bash",
	"file_change":       "Edit",
	"file_search":       "Grep",
	"web_search":        "WebSearch",
	"dynamic_tool":      "Tool",
	"tool_call":         "Tool",
	"subagent":          "Task",
}

// t3codeItem is the Persona item of a timeline item; ok false for an item the chat does not show.
func t3codeItem(it t3codeTimelineItem) (proto.Item, bool) {
	ts, err := time.Parse(time.RFC3339Nano, it.UpdatedAt)
	if err != nil {
		ts = time.Time{}
	}
	text := ""
	if it.Text != nil {
		text = *it.Text
	}
	title := ""
	if it.Title != nil {
		title = strings.TrimSpace(*it.Title)
	}
	out := proto.Item{ID: it.ItemID, Seq: it.Position + 1, TS: ts.UTC()}
	switch it.Type {
	case "user_message":
		out.Role, out.Kind, out.Text = "user", proto.KindText, text
	case "assistant_message", "proposed_plan":
		out.Role, out.Kind, out.Text = "assistant", proto.KindText, text
	case "reasoning":
		out.Role, out.Kind, out.Text = "assistant", proto.KindThinking, text
	case "approval_request":
		out.Role, out.Kind, out.Text = "assistant", proto.KindNotice, agentutil.FirstNonEmpty(text, title)
	case "user_input_request":
		out.Role, out.Kind, out.Text = "assistant", proto.KindNotice, agentutil.FirstNonEmpty(t3codeQuestionsText(text), text, title)
	case "error":
		out.Role, out.Kind, out.Text, out.IsError = "assistant", proto.KindText, agentutil.FirstNonEmpty(text, title), true
	default:
		name, isTool := t3codeToolTypes[it.Type]
		if !isTool {
			return proto.Item{}, false
		}
		out.Role, out.Kind, out.ToolName, out.ToolUseID = "assistant", proto.KindToolUse, agentutil.FirstNonEmpty(title, name), it.ItemID
		out.Text = text
		out.IsError = it.Status == "failed"
		if it.Type == "dynamic_tool" {
			if call, ok := t3codeDynamicTool(text); ok {
				out.ToolName, out.ToolInput, out.Text = agentutil.FirstNonEmpty(call.name, out.ToolName), call.input, call.output
			}
		}
	}
	if strings.TrimSpace(out.Text) == "" && out.Kind != proto.KindToolUse {
		return proto.Item{}, false
	}
	return out, true
}

// t3codeDynamicCall is a dynamic_tool item's call: T3 Code reads it out as JSON of its tool's name, input and output.
type t3codeDynamicCall struct {
	name   string
	input  json.RawMessage
	output string
}

// t3codeDynamicTool reads a dynamic_tool item's text, so the call shows under its own tool's name with its input (an
// AskUserQuestion as the questions it asked) rather than as raw JSON under "Tool". ok is false for text that is not
// that JSON, a page cut short by maxCharsPerItem among it.
func t3codeDynamicTool(text string) (t3codeDynamicCall, bool) {
	var raw struct {
		ToolName string          `json:"toolName"`
		Input    json.RawMessage `json:"input"`
		Output   json.RawMessage `json:"output"`
	}
	if json.Unmarshal([]byte(text), &raw) != nil || strings.TrimSpace(raw.ToolName) == "" {
		return t3codeDynamicCall{}, false
	}
	call := t3codeDynamicCall{name: strings.TrimSpace(raw.ToolName)}
	if in := bytes.TrimSpace(raw.Input); len(in) > 0 && in[0] == '{' {
		call.input = json.RawMessage(in)
	}
	if out := bytes.TrimSpace(raw.Output); len(out) > 0 && string(out) != "null" {
		var s string
		if json.Unmarshal(out, &s) == nil {
			call.output = s
		} else {
			var pretty bytes.Buffer
			if json.Indent(&pretty, out, "", "  ") == nil {
				call.output = pretty.String()
			} else {
				call.output = string(out)
			}
		}
	}
	return call, true
}

// t3codeQuestion is a question of a user-input request as T3 Code gives it (in a timeline item's text and from
// t3_pending_request).
type t3codeQuestion struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
		Value       string `json:"value"`
		Preview     string `json:"preview"` // what the option would look like (Claude Code's AskUserQuestion preview)
	} `json:"options"`
	MultiSelect       bool  `json:"multiSelect"`
	AllowCustomAnswer *bool `json:"allowCustomAnswer"`
}

// t3codeQuestionsText is a user_input_request item's text made readable: each question, its options and, once it is
// answered, its answer, instead of the JSON T3 Code reads out (the questions; or the answers and the questions). ""
// for text that is neither, a page cut short by maxCharsPerItem among it.
func t3codeQuestionsText(text string) string {
	var questions []t3codeQuestion
	var answers map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &questions) != nil {
		var answered struct {
			Answers   map[string]json.RawMessage `json:"answers"`
			Questions []t3codeQuestion           `json:"questions"`
		}
		if json.Unmarshal([]byte(text), &answered) != nil {
			return ""
		}
		questions, answers = answered.Questions, answered.Answers
	}
	var blocks []string
	for _, q := range questions {
		var lines []string
		if h := strings.TrimSpace(q.Header); h != "" && h != strings.TrimSpace(q.Question) {
			lines = append(lines, h)
		}
		if s := strings.TrimSpace(q.Question); s != "" {
			lines = append(lines, s)
		}
		if raw, ok := answers[q.ID]; ok {
			lines = append(lines, "→ "+t3codeAnswerText(raw))
		} else {
			for _, o := range q.Options {
				line := "· " + strings.TrimSpace(o.Label)
				if d := strings.TrimSpace(o.Description); d != "" {
					line += " — " + d
				}
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			blocks = append(blocks, strings.Join(lines, "\n"))
		}
	}
	return strings.Join(blocks, "\n\n")
}

// t3codeAnswerText is an answer as T3 Code keeps it (text, or the options a multi-select chose) as one line.
func t3codeAnswerText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return strings.Join(many, ", ")
	}
	return string(raw)
}

// A single message can span several reads. T3 supplies the offset into the original text.
func (b *t3codeBridge) messageText(ctx context.Context, threadID string, it t3codeTimelineItem) (string, error) {
	var text strings.Builder
	offset := 0
	for page := 0; ; page++ {
		if it.Text != nil {
			text.WriteString(*it.Text)
		}
		if !it.TextTruncated {
			return text.String(), nil
		}
		if it.NextTextOffset <= offset || page+1 >= ReadPages {
			break
		}
		offset = it.NextTextOffset
		args := agentjson.Object{
			"threadId": threadID, "itemId": it.ItemID, "textOffset": offset,
			"view": "activity", "maxCharsPerItem": 20000, "runLimit": 1, "limit": 1,
		}
		var res t3codeReadResult
		if err := b.mcp.call(ctx, "t3_thread_read", args, &res); err != nil {
			return "", err
		}
		if len(res.Items) != 1 || res.Items[0].ItemID != it.ItemID {
			break
		}
		it = res.Items[0]
	}
	return text.String() + "…", nil
}

// sessionItems reads a page of a thread's timeline. Seq is a timeline position plus one, so to_seq is the thread's item
// count for history and the last position read plus one for an incremental update.
func (b *t3codeBridge) sessionItems(ctx context.Context, threadID string, limit int, beforeSeq, afterSeq *int) (any, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var head t3codeReadResult
	if err := b.mcp.call(ctx, "t3_thread_read", agentjson.Object{"threadId": threadID, "limit": 1, "runLimit": 1}, &head); err != nil {
		return nil, err
	}
	total := head.Thread.ItemCount
	start, end := max(0, total-limit), total // positions [start, end)
	switch {
	case afterSeq != nil:
		start = min(max(0, *afterSeq), total)
	case beforeSeq != nil:
		end = min(max(0, *beforeSeq-1), total)
		start = max(0, end-limit)
	}
	// T3 may cut a page short to fit a large item. Read history from the newest end and
	// updates from the oldest, so reaching the page budget always leaves a resumable range.
	forward := afterSeq != nil
	items := []proto.Item{}
	for page := 0; page < ReadPages && start < end; page++ {
		args := agentjson.Object{
			"threadId": threadID, "view": "activity", "limit": min(100, end-start),
			"maxCharsPerItem": 20000, "runLimit": 1,
		}
		if forward {
			args["afterPosition"] = start - 1
		} else {
			args["beforePosition"] = end
		}
		var res t3codeReadResult
		if err := b.mcp.call(ctx, "t3_thread_read", args, &res); err != nil {
			return nil, err
		}
		if forward {
			end = max(end, res.Thread.ItemCount)
		} else {
			slices.Reverse(res.Items)
		}
		advanced := false
		for _, it := range res.Items {
			if it.Position < start || it.Position >= end {
				continue
			}
			// Even a hidden checkpoint advances the cursor.
			if forward {
				start = it.Position + 1
			} else {
				end = it.Position
			}
			advanced = true
			if pi, ok := t3codeItem(it); ok {
				if pi.Kind == proto.KindText && it.TextTruncated {
					full, err := b.messageText(ctx, threadID, it)
					if err != nil {
						return nil, err
					}
					pi.Text = full
				}
				items = append(items, pi)
			}
		}
		if !advanced {
			break
		}
	}
	if forward {
		total = start
	} else {
		slices.Reverse(items)
	}
	return agentjson.Object{
		"items":    items,
		"to_seq":   total,
		"has_more": !forward && end > 0,
		"history":  "t3code:" + threadID,
	}, nil
}

// wakeSoon has the next refresh come now, so a change shows without waiting for the poll.
func (b *t3codeBridge) wakeSoon() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

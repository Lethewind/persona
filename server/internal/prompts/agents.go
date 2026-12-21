package prompts

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type AgentNote struct {
	Path  string
	Title string
	Text  string
}

type AgentNotesDispatch struct {
	Lang    string
	Full    []AgentNote
	Index   []AgentNote
	Omitted int
}

func RenderAgentNotesDispatch(in AgentNotesDispatch) string {
	return render("agents/notes_dispatch", in)
}

func RenderAgentBackgroundNotice(lang string) string {
	return render("agents/background_notice", struct{ Lang string }{lang})
}

func RenderAgentSessionName() string { return render("agents/session_name", nil) }

// AgentSessionNameInput contains only bounded dialogue, never machine paths or credentials. Language is a trusted
// language name derived from the first user message (e.g. "Chinese"); empty lets the prompt match the request itself.
type AgentSessionNameInput struct {
	First    string
	Recent   string
	Language string
}

func RenderAgentSessionNameInput(v AgentSessionNameInput) string {
	return render("agents/session_name_input", v)
}

// RenderReadonlyTaskPlanExit keeps a read-only task from requesting writable implementation approval.
func RenderReadonlyTaskPlanExit() string { return render("agents/readonly_plan_exit", nil) }

// RenderReadonlyTaskConstraint carries a read-only task's limit in its first prompt.
func RenderReadonlyTaskConstraint(language string) string {
	return render("agents/readonly_task", struct{ Language string }{language})
}

// RenderIrreversibleTaskConstraint tells the Agent when the plan's approval needs to be renewed.
func RenderIrreversibleTaskConstraint(language string) string {
	return render("agents/irreversible_task", struct{ Language string }{language})
}

type TaskContinuation struct {
	TodoID   string
	Readonly bool
}

func RenderTaskContinuation(t TaskContinuation) string { return render("agents/task_continuation", t) }

// SentinelRecovery is the deterministic hub instruction sent to a supervised agent after its turn ended on the
// runtime "No response requested." sentinel (#18675), telling it to inspect partial state and resume.
type SentinelRecovery struct {
	Marker  string
	Attempt int
	Cap     int
}

func RenderSentinelRecovery(r SentinelRecovery) string { return render("agents/sentinel_recovery", r) }

// RenderPlanFirstTaskConstraint carries a task's self-planning requirement in its first prompt, for launches whose
// thinking-effort setting the underlying model does not act on: the prompt is the only lever there.
func RenderPlanFirstTaskConstraint() string { return render("agents/plan_first_task", nil) }

// AgentTriage is the system prompt that reads a stopped agent's last reply and says where its work stands
// (agents/triage, docs/assistant/agent-work.md).
type AgentTriage struct {
	Owner    string // "" is the user
	Language string // Owner language for instructions and generated line; empty preserves Chinese.
}

func RenderAgentTriage(t AgentTriage) string { return render("agents/triage", t) }

func RenderAgentToolLoop() string { return render("agents/tool_loop", nil) }

// AgentReportLine is the system prompt that paraphrases a supervised task's agent's report in one line for the
// Progress row (agents/report_line, #3181, docs/assistant/unified-entry.md "Progress tray").
type AgentReportLine struct {
	Language string // Owner language for instructions and generated line; empty preserves Chinese.
	Max      int    // at most this many characters
}

func RenderAgentReportLine(r AgentReportLine) string { return render("agents/report_line", r) }

// AgentReportLineInput is the report to paraphrase (agents/report_line_input).
type AgentReportLineInput struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	Task     string // the task's title
	Kind     string // progress, question, blocked or done
	Text     string // the report as the agent wrote it, clipped
}

func RenderAgentReportLineInput(in AgentReportLineInput) string {
	return render("agents/report_line_input", in)
}

// AgentTriageInput is the turn to triage (agents/triage_input).
type AgentTriageInput struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	Now      string // the user's local time, "2006-01-02 15:04 Mon"
	Agent    string // its tab / title
	Machine  string
	Cwd      string
	Project  string // the knowledge base's project for its directory, "" when none
	Ask      string // what the user asked in this turn, "" when it is not known
	Reply    string // its last reply, clipped
	Others   []AgentTriageOther
	Answered []AgentAnswerItem // durable question/answer pairs, newest first; not authorization for automatic actions
	// The risky step the user already said yes to, once what it waits for is over ("" when none): a turn still
	// waiting for it is no question for the user.
	ApprovedWait, ApprovedThen string
	ApprovedByTask             bool // the agent's task authorized it, not the user on a card (#3246)
}

// AgentTriageOther is another agent working on the same machine: what this one may be waiting for.
type AgentTriageOther struct {
	ID, Label, Line string
}

func RenderAgentTriageInput(in AgentTriageInput) string { return render("agents/triage_input", in) }

// AgentWake is what the hub sends an agent whose wait should be over (agents/wake).
type AgentWake struct {
	Language  string // Native language name; empty preserves the legacy Chinese text.
	Attempt   int
	Wait      string
	Then      string
	Agent     string // the agent it waited for, when it is that one stopping that wakes it
	AgentLine string // what that agent said last
	Approved  string // the risky step the user already said yes to, once the wait is over ("" when none)
	// ApprovedByTask: the agent's task asked for that step, not the user on a card (#3246).
	ApprovedByTask bool
}

func RenderAgentWake(w AgentWake) string {
	// JSON escapes tags and newlines in the wait, keeping the marker on one line.
	marker, err := json.Marshal(wakeMetadata{Title: w.Wait})
	if err != nil {
		panic(err)
	}
	return render("agents/wake", struct {
		AgentWake
		Marker string
	}{w, string(marker)})
}

// RenderAgentLimitContinue is what the manager sends an agent a subscription's usage limit stopped, once the limit has
// reset and its CLI did not say it goes on by itself (agents/limit_continue, docs/assistant/agent-work.md "Usage limits").
func RenderAgentLimitContinue(language string) string {
	return render("agents/limit_continue", struct{ Language string }{language})
}

// RenderRuntimeStepDesyncContinue is what the manager sends a conversation whose runtime cancelled the turn's own queued
// tool steps (proto.TurnErrorRuntimeStepDesync, docs/assistant/agent-work.md "Runtime step desync"), once per input:
// tools are the names of the steps that did not run, never their arguments. collision is a desync where a step may
// have run twice or out of order (two runtime processes on one conversation): no tools are named, and the model checks
// what already happened before repeating anything.
func RenderRuntimeStepDesyncContinue(language string, tools []string, collision bool) string {
	return render("agents/runtime_step_desync_continue", struct {
		Language, Tools string
		Collision       bool
	}{language, strings.Join(tools, ", "), collision})
}

// RenderUpstreamInvalidArgumentContinue is what the manager sends a conversation the model service refused with its
// bare generic HTTP 400 (proto.TurnErrorUpstreamInvalidArgument, docs/assistant/agent-work.md "Upstream invalid
// argument"), under the autonomous tier only: tools are the names of the calls the runtime cancelled after the refusal,
// never their arguments; model, when given, is the other healthy model this one continue runs on. The prompt is
// English single-source; language is accepted for caller compatibility and does not change the instruction text.
func RenderUpstreamInvalidArgumentContinue(language string, tools []string, model string) string {
	return render("agents/upstream_invalid_argument_continue", struct {
		Language, Tools, Model string
	}{language, strings.Join(tools, ", "), model})
}

// LimitFallbackMarker starts agents/limit_fallback_continue in every language: ParseInjected knows it by this line.
const LimitFallbackMarker = "<persona-limit-fallback />"

// RenderLimitFallbackContinue is what the manager sends a conversation a usage limit stopped, once it moved the
// conversation to a backup launcher (agents/limit_fallback_continue, docs/assistant/agent-work.md "Usage limits: a
// backup launcher"). It goes in as the backup's first turn, after the switch's summary of what went before.
func RenderLimitFallbackContinue(language string) string {
	return render("agents/limit_fallback_continue", struct{ Language string }{language})
}

// AgentAnswer is the user's answers to the hub's decision card, sent on to the agent (agents/answer).
type AgentAnswer struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	Items    []AgentAnswerItem
	// ByAssistant: the assistant answered for the user (docs/assistant/assistant.md "Assistant answers questions first"), Reason says why.
	ByAssistant bool
	Reason      string
}

type AgentAnswerItem struct {
	Question, Answer string
}

func RenderAgentAnswer(a AgentAnswer) string { return render("agents/answer", a) }

// AgentAuthRelayed tells an agent an extension authorized the link it stopped at with the user's account
// (agents/auth_relayed, docs/operations/auth-relay.md).
type AgentAuthRelayed struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	App      string // the app, as the authorization page names it; "" when it was not read
}

func RenderAgentAuthRelayed(a AgentAuthRelayed) string { return render("agents/auth_relayed", a) }

// LauncherRepair is the first message of the agent that repairs a machine's launchers (agents/launcher_repair,
// docs/server/launcher-health.md).
type LauncherRepair struct {
	Skill     string // the skill that sets up and repairs the agent CLIs
	Machine   string // the broken machine's id
	Name      string // its name, "" when the same as the id
	SSHHost   string // the hub machine's ssh alias for it, "" when none
	Launchers []LauncherRepairItem
}

// LauncherRepairItem is one launcher that failed its check there.
type LauncherRepairItem struct {
	Name  string
	Agent string // claude, codex…
	Kind  string // the hub's class of the error (model_route, auth, cli_outdated, timeout, other)
	Error string
}

func RenderLauncherRepair(r LauncherRepair) string { return render("agents/launcher_repair", r) }

// AgentReanswer is the user's answers to questions the assistant answered for them, sent on to the agent, which went
// on with the assistant's (agents/reanswer, docs/assistant/assistant.md "Assistant answers questions first").
type AgentReanswer struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	Items    []AgentReanswerItem
}

type AgentReanswerItem struct {
	Question, Before, Answer string
}

func RenderAgentReanswer(a AgentReanswer) string { return render("agents/reanswer", a) }

// AgentDelegate is the system prompt that decides whether the assistant answers an agent's question for the user
// (agents/delegate, docs/assistant/assistant.md "Assistant answers questions first").
type AgentDelegate struct {
	Language string // Owner language; empty preserves legacy Chinese bytes.
	Owner    string // "" is the user
	Rules    string // the user's own rules, trimmed: manager.json agents.delegate.rules
}

func RenderAgentDelegate(d AgentDelegate) string {
	if d.Language == "zh-Hans" || d.Language == "简体中文" {
		d.Language = ""
	}
	return render("agents/delegate", d)
}

// AgentDelegateInput is the question to decide on and what is known around it (agents/delegate_input).
type AgentDelegateInput struct {
	Language  string // Owner language; empty preserves legacy Chinese bytes.
	Now       string // the user's local time, "2006-01-02 15:04 Mon"
	Agent     string
	Machine   string
	Cwd       string
	Project   string   // the knowledge base's projects for its directory, "" when none
	Task      string   // the task (todo) it works for: its title and notes, "" when none
	Decisions string   // the calls the user made on that task (todo decisions), "" when none
	Asks      []string // the user's recent messages to the agent, clipped, oldest first
	Reply     string   // what the agent said last, clipped
	Questions []DelegateQuestion
}

// DelegateQuestion is one question of the card, as asked.
type DelegateQuestion struct {
	Question    string
	MultiSelect bool
	Options     []DelegateOption
}

type DelegateOption struct {
	Label, Description string
}

func RenderAgentDelegateInput(in AgentDelegateInput) string {
	return render("agents/delegate_input", in)
}

// Prompt bounds for deterministic diff-health precheck labels rendered into agents/review.
const (
	AgentReviewDiffHealthMaxDirs      = 8
	AgentReviewDiffHealthMaxHits      = 5
	AgentReviewDiffHealthMaxPathRunes = 120
)

// AgentReviewDiffHealthHit records one file matched by a deterministic diff-health precheck sniffer.
type AgentReviewDiffHealthHit struct {
	Path  string
	Count int
}

// AgentReviewDiffHealth carries deterministic diff scale and anti-bloat precheck signals for agents/review.
// Callers leave AgentReview.DiffHealth nil on small clean diffs so the base review prompt renders unchanged.
type AgentReviewDiffHealth struct {
	FilesChanged        int
	FilesAdded          int
	TotalAdded          int
	TotalDeleted        int
	CodeAdded           int
	TestAdded           int
	TopLevelDirs        []string // sorted, deduplicated top-level directories (or "." for root files), capped at 8
	TopLevelDirsTotal   int      // total distinct top-level directories before capping
	Omitted             int
	Truncated           bool
	LargeDiff           bool
	SourceRegexTestHits []AgentReviewDiffHealthHit // capped at Top 5 (count desc, path asc)
	EmptyCatchHits      []AgentReviewDiffHealthHit // capped at Top 5 (count desc, path asc)
}

// HasSignals reports whether the diff triggered large-diff walkthrough guidance or any precheck sniffer.
func (h AgentReviewDiffHealth) HasSignals() bool {
	return h.LargeDiff || h.HasSnifferHits()
}

// HasSnifferHits reports whether any deterministic anti-bloat sniffer matched added lines.
func (h AgentReviewDiffHealth) HasSnifferHits() bool {
	return len(h.SourceRegexTestHits) > 0 || len(h.EmptyCatchHits) > 0
}

// TopLevelDirsOmitted reports how many distinct top-level directories were left off after capping TopLevelDirs.
func (h AgentReviewDiffHealth) TopLevelDirsOmitted() int {
	if h.TopLevelDirsTotal <= len(h.TopLevelDirs) {
		return 0
	}
	return h.TopLevelDirsTotal - len(h.TopLevelDirs)
}

// SanitizeDiffHealthLabel neutralizes untrusted repository paths and directory names before placing them in the
// trusted agents/review preamble: collapses newlines and whitespace to one line, strips ASCII control and Unicode
// format/BiDi override characters, escapes '<' and '>' so filenames cannot spell completion markers or tags, and
// clips the result to AgentReviewDiffHealthMaxPathRunes runes.
func SanitizeDiffHealthLabel(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t', '\v', '\f', '\u0085', '\u2028', '\u2029':
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	one := textfmt.OneLine(cleaned)
	if one == "" {
		return ""
	}
	escaped := strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(one)
	return textfmt.Clip(escaped, AgentReviewDiffHealthMaxPathRunes)
}

func sanitizeAgentReviewDiffHealth(h *AgentReviewDiffHealth) *AgentReviewDiffHealth {
	if h == nil {
		return nil
	}
	cp := *h
	if len(h.TopLevelDirs) > 0 {
		valid := make([]string, 0, len(h.TopLevelDirs))
		for _, d := range h.TopLevelDirs {
			if safe := SanitizeDiffHealthLabel(d); safe != "" {
				valid = append(valid, safe)
			}
		}
		if cp.TopLevelDirsTotal < len(valid) {
			cp.TopLevelDirsTotal = len(valid)
		}
		if len(valid) > AgentReviewDiffHealthMaxDirs {
			valid = valid[:AgentReviewDiffHealthMaxDirs]
		}
		cp.TopLevelDirs = valid
	}
	cp.SourceRegexTestHits = sanitizeDiffHealthHits(h.SourceRegexTestHits)
	cp.EmptyCatchHits = sanitizeDiffHealthHits(h.EmptyCatchHits)
	return &cp
}

func sanitizeDiffHealthHits(hits []AgentReviewDiffHealthHit) []AgentReviewDiffHealthHit {
	if len(hits) == 0 {
		return nil
	}
	limit := min(len(hits), AgentReviewDiffHealthMaxHits)
	out := make([]AgentReviewDiffHealthHit, 0, limit)
	for _, hit := range hits {
		if len(out) >= AgentReviewDiffHealthMaxHits {
			break
		}
		if safe := SanitizeDiffHealthLabel(hit.Path); safe != "" && hit.Count > 0 {
			out = append(out, AgentReviewDiffHealthHit{Path: safe, Count: hit.Count})
		}
	}
	return out
}

// AgentReview is the first message of the independent reviewer of a supervised task's finished change (agents/review,
// #2173, docs/assistant/unified-entry.md "Independent review"): it sees the task's ask, its criteria and the change,
// never the agent that did the work, and ends with a machine-readable count line.
type AgentReview struct {
	Language   string                 // the language to answer in by its own name ("" is Chinese)
	Title      string                 // the task's title
	Ask        string                 // what the task asked for (the todo's notes), clipped
	DoneWhen   []string               // what done means
	Scope      string                 // what the diff is compared with, one line
	Diff       string                 // the capped diff text
	Omitted    int                    // files left out of the diff once the budget ran out
	Focus      string                 // owner-approved focus for automatic review
	DiffHealth *AgentReviewDiffHealth // optional deterministic precheck signals and large-diff walkthrough guidance
}

func RenderAgentReview(r AgentReview) string {
	if r.DiffHealth != nil {
		r.DiffHealth = sanitizeAgentReviewDiffHealth(r.DiffHealth)
	}
	return render("agents/review", r)
}

// DispatchTask is the first message of an agent another agent started on this computer (agents/dispatch_task,
// assistant/dispatch.go): who handed it the task, and that its last reply is what goes back.
type DispatchTask struct {
	From        string // the calling agent's tab / title, "" when it is not known
	FromMachine string // the calling agent's computer, by name
	Prompt      string
	// Autonomous: the owner chose the autonomous orchestration tier, so the agent finishes the task instead of
	// stopping to ask before pushes, releases and messages; false keeps the original text.
	Autonomous bool
}

func RenderDispatchTask(t DispatchTask) string { return render("agents/dispatch_task", t) }

type A2AMessage struct {
	ID, Sender, State, Text string
	Language                string
	Executable              string // a verified node executable, encoded as a JSON string, never shell code
	Request                 bool
	Urgent                  bool // opt-in urgent priority banner; false keeps legacy bytes identical
}

func RenderA2AMessage(t A2AMessage) string { return render("agents/a2a_message", t) }

// TaskSuccessor is the first message of an agent Persona starts for a task whose agents have all stopped (#4754): who
// worked on it before and its last reply, then the user's message on the task (agents/task_successor).
type TaskSuccessor struct {
	Previous   string // the stopped agent's tab / title
	PreviousID string // its session id
	LastReply  string // its last reply, clipped; "" when there is none
	Files      string // the hand-over rule (agents/task_files), before the user's text
	Text       string
}

func RenderTaskSuccessor(t TaskSuccessor) string { return render("agents/task_successor", t) }

// TaskLeader is what the task leader's note knows of how its Agent reaches its tools.
type TaskLeader struct {
	// Terminal: the assignment's verified entry is the terminal one (TaskHandoff.Terminal), named in the handoff note
	// before this one; the note then says how task_plan and task_review run through it (#12136). False keeps the text
	// an Agent with the Persona MCP gets.
	Terminal bool
}

// RenderTaskLeader is what follows the prompt of a task whose agent is a task leader (agents/task_leader, #3656): that it
// can hand direct workers to task_plan and how their reports reach it.
func RenderTaskLeader(l TaskLeader) string { return render("agents/task_leader", l) }

// RenderTaskWorker is what follows the prompt of a worker a task leader handed out (agents/task_worker). autonomous:
// the owner chose the autonomous orchestration tier, so the worker reports blockers to its leader instead of stopping
// to ask the user before pushes, releases and messages; false keeps the original text.
func RenderTaskWorker(autonomous bool) string {
	return render("agents/task_worker", struct{ Autonomous bool }{autonomous})
}

// RenderTaskFiles is the hand-over rule every task's prompt carries (agents/task_files, #10511): a file the user
// should get is named by its absolute path, never pasted as text. It is always asked for, unlike the closeout form,
// which depends on a switch. language is the user's language by its own name; empty keeps the original Chinese.
func RenderTaskFiles(language string) string {
	return renderTaskFiles(language, false)
}

func RenderSlimTaskFiles(language string) string {
	return renderTaskFiles(language, true)
}

func renderTaskFiles(language string, slim bool) string {
	return render("agents/task_files", struct {
		Language string
		Slim     bool
	}{language, slim})
}

func RenderWorkspaceRepositories(rows, language string) string {
	return render("agents/workspace_repositories", struct{ Rows, Language string }{rows, language})
}

// TaskHandoff describes the scoped entries the assignment's actual launcher can use.
type TaskHandoff struct {
	Language   string // the caller's reply language; empty keeps the existing default
	MCP        bool   // the selected launcher has the existing scoped Persona MCP tools
	Executable string // a verified node executable, encoded as a JSON string, never shell code
	Readonly   bool   // omit PR delivery guidance for read-only work
}

// Terminal: the entry rendered is the terminal one (`personad tool` through the verified Executable), not the MCP
// tools, which win when both are known (agents/task_handoff).
func (h TaskHandoff) Terminal() bool { return !h.MCP && h.Executable != "" }

func RenderTaskHandoff(h TaskHandoff) string { return render("agents/task_handoff", h) }

type SlimTaskHandoff struct {
	TaskHandoff
	HasTodo       bool
	UnderLeader   bool
	Continues     string
	Investigation bool
	PlanFirst     bool
	// DeliveryPRHint enables the delivery_pr sentence for implementation work. It is false for
	// read-only, research/coordinate and acceptance/review assignments, which must not name a PR
	// under test or reference as their delivery. The sentence itself limits the URL to this task's
	// own delivery PR.
	DeliveryPRHint bool
}

func RenderSlimTaskHandoff(h SlimTaskHandoff) string { return render("agents/task_handoff_slim", h) }

// DeliveryPRHintAllowed reports whether a work mode is implementation work that may produce this
// task's own delivery PR. An empty mode is a legacy brief that defaulted to execute; research and
// coordinate (acceptance/investigation-shaped) and unknown modes do not get the delivery_pr hint.
func DeliveryPRHintAllowed(workMode string) bool {
	return workMode == "" || workMode == "execute"
}

// RenderWorkerSupervise is the supervision message a task leader's agent gets about its workers (agents/worker_supervise,
// assistant/task_leader.go): what each task of its own needs, from the same entries a conversation's message lists.
// The head counts worker tasks by to-do ID, not entries: one task can bring several updates to a message, such as
// its worker's done report and the hub's review request, and those are listed next to each other (#34933).
func RenderWorkerSupervise(entries []SuperviseEntry) string {
	entries = groupByTask(entries)
	return render("agents/worker_supervise", struct {
		Entries []SuperviseEntry
		Tasks   int // distinct worker tasks among Entries; an entry without an ID is a task of its own
	}{entries, workerTasks(entries)})
}

// groupByTask moves every later entry for a to-do ID up behind its first one, keeping the order otherwise. Entries
// without an ID stay where they are.
func groupByTask(entries []SuperviseEntry) []SuperviseEntry {
	seen := map[string]int{}
	repeated := false
	for _, e := range entries {
		if e.ID == "" {
			continue
		}
		seen[e.ID]++
		repeated = repeated || seen[e.ID] > 1
	}
	if !repeated {
		return entries
	}
	out := make([]SuperviseEntry, 0, len(entries))
	placed := map[string]bool{}
	for _, e := range entries {
		if e.ID == "" {
			out = append(out, e)
			continue
		}
		if placed[e.ID] {
			continue
		}
		placed[e.ID] = true
		for _, same := range entries {
			if same.ID == e.ID {
				out = append(out, same)
			}
		}
	}
	return out
}

// workerTasks counts the distinct worker tasks among entries; agent_send replies are not worker tasks.
func workerTasks(entries []SuperviseEntry) int {
	ids := map[string]bool{}
	n := 0
	for _, e := range entries {
		switch {
		case e.Kind == "agent_send_replies":
		case e.ID == "":
			n++
		case !ids[e.ID]:
			ids[e.ID] = true
			n++
		}
	}
	return n
}

// workerSuperviseHeadRe is the first line of agents/worker_supervise, exactly as it renders, before and after #34933.
var workerSuperviseHeadRe = lazyre.New(`^Persona · supervision: [0-9]+ (?:of the worker tasks you handed out with task_plan need you(?:, with [0-9]+ updates)?|updates need your attention)\. This message is not from the user\.$`)

// IsWorkerSupervise says whether text is a supervision message a task leader's agent got (RenderWorkerSupervise),
// read by its first line: the manager types it into the leader's terminal with nothing else that marks it (#24235).
func IsWorkerSupervise(text string) bool {
	head, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return workerSuperviseHeadRe.MatchString(head)
}

// AgentCloseoutRequired is what an agent is told when its stop is held for a missing closeout (#3612) or when
// produced/updated files carry pending-approval markers not declared in the closeout (#32651).
type AgentCloseoutRequired struct {
	Form                 string   // the closeout's form (closeout.Example)
	Language             string   // the user's language, for the sentences inside it
	PendingApprovalFiles []string // files with pending-approval markers missing from the closeout (#32651)
}

func RenderAgentCloseoutRequired(c AgentCloseoutRequired) string {
	return render("agents/closeout_required", c)
}

// AgentCloseoutAsk is the status question to an agent nobody supervises whose turn did work and ended without a
// closeout (#3616): the same form and rules (agents/closeout_rules), about work already done.
type AgentCloseoutAsk struct {
	Form     string // the closeout's form (closeout.Example)
	Language string // the user's language, for the sentences inside it
}

func RenderAgentCloseoutAsk(c AgentCloseoutAsk) string {
	return render("agents/closeout_ask", c)
}

// AgentCloseoutBrief tells an agent the closeout's form before it works, so its turn does not cost a held stop
// (agents/closeout_brief): after a task's prompt, or as a session's starting context.
type AgentCloseoutBrief struct {
	Form     string // the closeout's form (closeout.Example)
	Language string // the user's language, for the sentences inside it
	// AfterDelivery: the same block carries the task delivery disposition and responsible party.
	AfterDelivery bool
	// Session: it is a session's starting context, not part of a task's prompt: it says whose words these are.
	Session bool
}

func RenderAgentCloseoutBrief(c AgentCloseoutBrief) string {
	return render("agents/closeout_brief", c)
}

// AgentWaitUnscheduled retains the Agent's report and asks its supervisor to own an unbound wait.
type AgentWaitUnscheduled struct {
	Lang string
	Text string
}

func RenderAgentWaitUnscheduled(w AgentWaitUnscheduled) string {
	return render("agents/wait_unscheduled", w)
}

// RenderPlaceholderReplyResume is what the manager sends a supervised task's agent whose turn ended with only a
// runtime's whole-reply placeholder ("No response requested.") while its task is still open
// (agents/placeholder_reply_resume, #18675): attempt of most bounded resumes before its supervisor is told.
func RenderPlaceholderReplyResume(language string, attempt, most int) string {
	return render("agents/placeholder_reply_resume", struct {
		Language      string
		Attempt, Most int
	}{language, attempt, most})
}

// RenderResourceLaneNotice tells one Agent about its lease without assigning it a task.
func RenderResourceLaneNotice(kind, lane, id, reason, until string) string {
	return render("agents/resource_lane", struct{ Kind, Lane, ID, Reason, Until string }{kind, lane, id, reason, until})
}

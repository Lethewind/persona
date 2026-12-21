package agentnaming

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/titleguard"
	"github.com/nwverse/persona/server/internal/assistant/titlelang"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sync/singleflight"
)

// LedgerKey is the setting the naming ledger is kept under. FirstRunes and RecentRunes are how much of a session's
// first user message and of its recent dialogue the model is given; FailureLimit is how many failed calls end a
// session's background naming.
const LedgerKey = "agent.naming.v1"
const FirstRunes = 2000
const RecentRunes = 4000
const agentNamingTitleRunes = 40
const FailureLimit = 3

var agentNamingTimeout = 45 * time.Second

// A distinct manager-owned ledger preserves counters and manual intent across restarts.
// Keys encode both opaque identifiers, rather than joining them with a delimiter.
type Record struct {
	Machine         string    `json:"machine"`
	Session         string    `json:"session"`
	Title           string    `json:"title,omitempty"`
	RawTitle        string    `json:"raw_title,omitempty"`
	Manual          bool      `json:"manual,omitempty"`
	InitialTitle    string    `json:"initial_title,omitempty"`
	TabName         string    `json:"tab_name,omitempty"`
	PreviousTabName string    `json:"previous_tab_name,omitempty"`
	ManualTab       bool      `json:"manual_tab,omitempty"`
	Changes         int       `json:"changes,omitempty"`
	NamedAt         time.Time `json:"named_at,omitempty"`
	NamedOutput     int       `json:"named_output,omitempty"`
	Failures        int       `json:"failures,omitempty"`
	LastFailure     string    `json:"last_failure,omitempty"`
	NextAttempt     time.Time `json:"next_attempt,omitempty"`
	// ReplacesManualTitle says RawTitle was a manual title when the rename in the app succeeded.
	ReplacesManualTitle bool `json:"replaces_manual_title,omitempty"`
	// NoDialogue* record the session activity observed when naming found no dialogue yet, so background naming
	// waits for new transcript activity instead of burning permanent Failures or repeating logs (#22224).
	NoDialogueRev       int64     `json:"no_dialogue_rev,omitempty"`
	NoDialogueUpdatedAt time.Time `json:"no_dialogue_updated_at,omitempty"`
	NoDialogueOutput    int       `json:"no_dialogue_output,omitempty"`
	// Requested: the user asked for this automatic name (agent_naming_request.go). It also covers a custom title
	// and a title of unknown provenance, until the native title changes or the user names the session by hand.
	Requested bool `json:"requested,omitempty"`
}

type agentNamingBook struct {
	mu        sync.Mutex
	loaded    bool
	records   map[string]Record
	display   map[[2]string]Record
	pending   map[string][]proto.Session
	running   bool
	scanAfter time.Time
	interval  time.Duration // zero is the production pass interval; tests use a shorter queue delay
	timer     *time.Timer
	timerSeq  uint64
	runs      sync.WaitGroup     // active naming passes; database-backed test fixtures wait before closing their store
	requests  singleflight.Group // one model call per session for requested names (agent_naming_request.go)
	// requestJoined observes admission to the shared model call in the concurrency test.
	requestJoined func()
	// unconfigured: the background naming found no model set up and the log has said so; not said again (for each
	// session it tries) until a model answers (agentNamingSay).
	unconfigured bool
}

// Key is machine's session's key in the ledger.
func Key(machine, session string) string {
	b, _ := json.Marshal([2]string{machine, session})
	return string(b)
}

// Terminal animation is not a native rename. Share this presentation-only
// normalization with candidate recognition and both native-title rechecks.
func agentTitleText(title string) string {
	return strings.TrimLeftFunc(strings.TrimSpace(title), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏", r)
	})
}

func sameAgentRawTitle(a, b string) bool {
	return a == b || agentTitleText(a) == agentTitleText(b)
}

// Claude's prompt provenance proves that the title is its first-message fallback,
// even when that message does not start with a known instruction template.
// Spinner/tool and prompt presentations are not native renames.
func sameAgentNamingTitle(before string, current proto.Session) bool {
	if sameAgentRawTitle(before, current.Title) {
		return true
	}
	if current.Agent != "claude" || current.TitleSource != proto.TitleSourcePrompt {
		return false
	}
	return claudePromptFallback(before) && claudePromptFallback(current.Title)
}

func claudePromptFallback(title string) bool {
	switch strings.ToLower(agentTitleText(title)) {
	case "codex", "opencode", "pi", "persona":
		return false // a different runtime/tool is not Claude's prompt fallback
	}
	return true
}

// Prompt provenance identifies copied or truncated first user messages without
// reading every transcript on the list path. Auto/runtime titles need text evidence.
func badAgentSessionName(c proto.Session) bool {
	return BadName(c.Title, c.Cwd) || c.TitleSource == proto.TitleSourcePrompt && claudePromptFallback(c.Title)
}

// Bad names are recognizable placeholders or instruction scaffolding, not arbitrary
// short names. Meaningful-but-stale names require opting into periodic refresh.
func BadName(title, cwd string) bool {
	title = strings.TrimSpace(title)
	plain := agentTitleText(title)
	if utf8.RuneCountInString(plain) > agentNamingTitleRunes {
		return true
	}
	low := strings.ToLower(plain)
	// i18n-ignore: Observed native placeholder labels, matched as data rather than UI copy.
	for _, name := range []string{"", "agy", "antigravity", "antigravity desktop", "claude", "claude code", "codex", "opencode", "pi", "persona", "guest", "new chat", "untitled", "new session", "新对话", "新会话", "無題"} {
		if low == name {
			return true
		}
	}
	if cwd != "" && plain == path.Base(strings.TrimRight(cwd, "/")) {
		return true
	}
	// i18n-ignore: Instruction-template openings must match the original text.
	for _, prefix := range []string{
		"用中文工作", "用中文汇报", "请全程", "请用", "请检查", "请帮", "请在", "请给", "请把", "请将", "请对", "请按", "请修", "请提供", "请执行", "请完成", "请实现", "请查", "你是", "你需要", "帮我", "帮忙", "参考已有", "这个如果", "执行一次", "读 ", "任务：", "任务:", "## 需求", "## 任务", "这是一次只读", "这是一次技术验收", // i18n-ignore: match instruction-template data
		"/loop", "/goal", "<system-reminder", "<persona-context", "ultrathink", "ultracode",
		"work in chinese", "please ", "you are ", "you need to ", "could you ", "can you ", "task:", "## task", "this is a read-only", "日本語で作業", "中国語で作業", // i18n-ignore: match instruction-template data
	} {
		if strings.HasPrefix(low, strings.ToLower(prefix)) {
			return true
		}
	}
	return strings.ContainsAny(title, "\r\n") || strings.HasPrefix(title, "## ")
}

func ValidAgentName(title string) bool {
	if title == "" || utf8.RuneCountInString(title) > agentNamingTitleRunes || BadName(title, "") || titlelang.IsSlugTitle(title) {
		return false
	}
	if tag, rest := titleguard.StripLeadingTag(title); tag != "" && (rest == "" || BadName(rest, "") || titlelang.IsSlugTitle(rest)) {
		return false
	}
	if strings.ContainsAny(title, "\r\n<>`") || strings.HasPrefix(title, "#") {
		return false
	}
	hasWords := false
	for _, r := range title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasWords = true
		}
		if unicode.IsControl(r) || strings.ContainsRune("◐◑◒◓⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏", r) {
			return false
		}
	}
	return hasWords
}

func knownAgentTitle(c proto.Session) bool {
	return c.TitleSource.String() == "auto" || c.TitleSource.String() == "prompt" || c.TitleSource.String() == "runtime"
}

func agentNamingHasActivitySinceNoDialogue(r Record, c proto.Session) bool {
	if c.Rev != r.NoDialogueRev {
		return true
	}
	if !c.UpdatedAt.Equal(r.NoDialogueUpdatedAt) {
		return true
	}
	return int(c.OutputTokensValue()) > r.NoDialogueOutput
}

// defaultTabName: a name nobody chose — the old fixed "persona", herdr's numbers, the agent-<n> fallback.
var defaultTabName = lazyre.New(`^(persona(-\d+)?|\d+|agent-\d+)?$`)

// DefaultTabName says nobody chose the tab name name (defaultTabName). A start's own tab naming asks it too
// (agents_start.go).
func DefaultTabName(name string) bool { return defaultTabName.MatchString(name) }

// Due says whether the background pass names session c now, from its ledger record r under the settings v; tab is
// the herdr tab name to name instead of the title, when the user names Agents by their tabs.
func Due(v Prefs, r Record, c proto.Session, now time.Time, tab ...string) bool {
	if !v.on || c.Assistant || c.Archived || c.IsAgentIntroduced() || c.SessionID == "" ||
		r.Changes >= v.limit || r.Failures >= FailureLimit || now.Before(r.NextAttempt) {
		return false
	}
	if r.LastFailure == "no_dialogue" && !agentNamingHasActivitySinceNoDialogue(r, c) {
		return false
	}
	if len(tab) > 0 && tab[0] != "" {
		if r.ManualTab || r.TabName != "" && r.TabName != tab[0] || r.TabName == "" && !defaultTabName.MatchString(tab[0]) {
			return false
		}
		if r.TabName == "" {
			return true
		}
	} else if c.TitleManual || c.TitleSource == proto.TitleSourceManual || r.Manual || !knownAgentTitle(c) {
		return false
	} else if (r.InitialTitle == "" || titlelang.IsSlugTitle(r.InitialTitle)) && r.Changes == 0 && badAgentSessionName(c) && (r.Title == "" || !sameAgentNamingTitle(r.RawTitle, c)) {
		return true
	}
	hours := v.interval
	return hours > 0 && !r.NamedAt.IsZero() && now.Sub(r.NamedAt) >= time.Duration(hours)*time.Hour && int(c.OutputTokensValue()) > r.NamedOutput &&
		c.Status == proto.StatusWorking && !c.UpdatedAt.IsZero() && now.Sub(c.UpdatedAt) < 5*time.Minute
}

func (c *Component) agentNamesLocked(ctx context.Context) bool {
	b := &c.agentNames
	if b.loaded {
		return true
	}
	m := map[string]Record{}
	if st := c.host.Store(); st != nil {
		if _, err := st.Setting(ctx, LedgerKey, &m); err != nil {
			c.host.Logf("agent naming: read ledger: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]Record{}
	}
	b.records, b.loaded = m, true
	b.display = make(map[[2]string]Record, len(m))
	for _, rec := range m {
		b.display[[2]string{rec.Machine, rec.Session}] = rec
	}
	return true
}

// Publish memory only after durable storage accepts the new ledger.
func (c *Component) putAgentNameLocked(ctx context.Context, key string, rec Record) error {
	b := &c.agentNames
	next := make(map[string]Record, len(b.records)+1)
	for k, v := range b.records {
		next[k] = v
	}
	next[key] = rec
	if st := c.host.Store(); st != nil {
		if err := st.PutSetting(ctx, LedgerKey, next); err != nil {
			return err
		}
	}
	b.records = next
	b.display[[2]string{rec.Machine, rec.Session}] = rec
	return nil
}

// List delivery only wakes one coalescing worker; it never waits for disk or a model.
// Queue-local one-shot timers drain existing bad names even without another node event.
// They stop once no candidate is due; periodic refresh still requires new node output.
func (s *Component) SessionsChanged(d assistantwire.DeviceSessions) {
	b := &s.agentNames
	b.mu.Lock()
	if s.host.RunCtx().Err() != nil {
		b.mu.Unlock()
		return
	}
	if b.pending == nil {
		b.pending = map[string][]proto.Session{}
	}
	if d.MachineID != "" {
		b.pending[d.MachineID] = d.Sessions
	}
	if b.running {
		b.mu.Unlock()
		return
	}
	if time.Now().Before(b.scanAfter) {
		s.armAgentNamesLocked()
		b.mu.Unlock()
		return
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
		b.timerSeq++
	}
	b.running = true
	pending := b.pending
	b.pending = map[string][]proto.Session{}
	interval := b.interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	b.scanAfter = time.Now().Add(interval)
	b.runs.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.runs.Done()
		attempted := false
		defer func() {
			b.mu.Lock()
			if attempted {
				for mid, list := range pending {
					if _, newer := b.pending[mid]; !newer {
						b.pending[mid] = list
					}
				}
			}
			b.running = false
			s.armAgentNamesLocked()
			b.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(s.host.RunCtx(), 2*time.Minute)
		defer cancel()
		prefs, ok := s.host.NamingPrefs(ctx)
		if !ok || !prefs.on || s.SwitchedOff(ctx) {
			return
		}
		preferTab := s.host.UseHerdrTabName(ctx)
		machines := make([]string, 0, len(pending))
		for mid := range pending {
			machines = append(machines, mid)
		}
		sort.Strings(machines)
		for _, mid := range machines {
			for _, c := range pending[mid] {
				tab := ""
				if preferTab {
					tab = c.HerdrTabName()
				}
				if c.Assistant || c.Archived || c.IsAgentIntroduced() || !knownAgentTitle(c) && tab == "" {
					continue
				}
				if s.TryName(ctx, mid, c, time.Now(), tab) {
					attempted = true
					return
				}
			}
		}
	}()
}

// b.mu is held. A generation retires an already-firing timer when a newer list starts the pass.
func (c *Component) armAgentNamesLocked() {
	b := &c.agentNames
	if b.timer != nil || len(b.pending) == 0 || c.host.RunCtx().Err() != nil {
		return
	}
	b.timerSeq++
	generation := b.timerSeq
	b.timer = time.AfterFunc(max(time.Until(b.scanAfter), 0), func() {
		b.mu.Lock()
		if generation != b.timerSeq {
			b.mu.Unlock()
			return
		}
		b.timer = nil
		b.mu.Unlock()
		c.SessionsChanged(assistantwire.DeviceSessions{})
	})
}

func (s *Component) TryName(ctx context.Context, machine string, c proto.Session, now time.Time, scannedTab ...string) bool {
	if s.SwitchedOff(ctx) {
		return false // no lease, no read of the dialogue and no failure counted: switched back on, it names as before
	}
	if _, isAssistant, found := s.host.FleetMachine(machine); found {
		c.Assistant = isAssistant(c)
	}
	if s.host.IsMain(ctx, c.SessionID) {
		return false
	}
	prefs, ok := s.host.NamingPrefs(ctx)
	if !ok {
		return false
	}
	var tab string
	if len(scannedTab) > 0 {
		tab = scannedTab[0]
	} else {
		tab = s.namingTab(ctx, c)
	}
	key := Key(machine, c.SessionID)
	b := &s.agentNames
	b.mu.Lock()
	if !s.agentNamesLocked(ctx) {
		b.mu.Unlock()
		return false
	}
	r := b.records[key]
	// Inventory may still show the previous label until the node's next push.
	if tab != "" && r.PreviousTabName != "" && tab == r.TabName {
		r.PreviousTabName = ""
		_ = s.putAgentNameLocked(ctx, key, r)
	}
	if tab != "" && !r.ManualTab && r.TabName != "" && tab != r.TabName && tab != r.PreviousTabName {
		r.ManualTab = true
		_ = s.putAgentNameLocked(ctx, key, r)
	}
	if tab == "" && (c.TitleManual || c.TitleSource == proto.TitleSourceManual) {
		// A name the user asked for over this custom title stays until the title changes again.
		if !r.Manual && r.Title != "" && !(r.Requested && sameAgentRawTitle(r.RawTitle, c.Title)) {
			r.Manual = true
			r.Requested = false
			r.Title = ""
			_ = s.putAgentNameLocked(ctx, key, r)
		}
		b.mu.Unlock()
		return false
	}
	if tab == "" && prefs.on && !c.Assistant && !c.Archived && !c.IsAgentIntroduced() && knownAgentTitle(c) && !r.Manual && r.NamedAt.IsZero() && prefs.interval > 0 && !badAgentSessionName(c) {
		r.Machine, r.Session = machine, c.SessionID
		r.NamedAt = now
		r.NamedOutput = int(c.OutputTokensValue())
		_ = s.putAgentNameLocked(ctx, key, r)
		b.mu.Unlock()
		return false
	}
	if !Due(prefs, r, c, now, tab) {
		b.mu.Unlock()
		return false
	}
	prevLastFailure := r.LastFailure
	r.Machine, r.Session = machine, c.SessionID
	// Lease before dispatch: a redeploy during the request cannot trigger a call storm.
	r.NextAttempt = now.Add(10 * time.Minute)
	if err := s.putAgentNameLocked(ctx, key, r); err != nil {
		b.mu.Unlock()
		s.host.Logf("agent naming: session=%q/%q reason=lease_write_failed", machine, c.SessionID)
		return false
	}
	b.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, agentNamingTimeout)
	defer cancel()
	title, failureReason := s.agentNameFromModel(callCtx, machine, c.SessionID)
	if (failureReason != "no_dialogue" || prevLastFailure != "no_dialogue") && s.agentNamingSay(failureReason) {
		s.host.Logf("agent naming: session=%q/%q reason=%s", machine, c.SessionID, failureReason)
	}
	// Observe the raw node row, not our decorated title; a native /rename wins immediately.
	current, found := s.RawSession(ctx, machine, c.SessionID)
	prefs, settingsOK := s.host.NamingPrefs(ctx)
	currentTab := s.namingTab(ctx, current)
	b.mu.Lock()
	defer b.mu.Unlock()
	r = b.records[key]
	if !settingsOK || !found || tab != currentTab || tab != "" && cmp.Or(c.SlotID, c.TabID) != cmp.Or(current.SlotID, current.TabID) || tab == "" && !sameAgentNamingTitle(c.Title, current) {
		return true
	}
	check := r
	check.NextAttempt = time.Time{}
	if !Due(prefs, check, current, time.Now(), tab) {
		return true
	}
	if failureReason == "" && tab != "" && title != tab {
		// Not under the lock: the reply comes through the node's reader loop, which names the rows it is sent under
		// this lock (agentDisplay) and would wait for it until the call timed out (#11752). One naming pass runs at a
		// time (b.running), so no other attempt names this session meanwhile; the record is read again for what a
		// rename or a requested name changed during the call.
		b.mu.Unlock()
		err := s.host.Call(callCtx, machine, assistantwire.DeviceSessionRenameTabIfCurrent, map[string]any{
			"session_id": current.SessionID, "tab_name": title, "expected_tab_name": tab, "tab_id": cmp.Or(current.SlotID, current.TabID),
		}, nil)
		b.mu.Lock()
		r = b.records[key]
		if err != nil {
			failureReason = "tab_rename_failed"
			s.host.Logf("agent naming: session=%q/%q reason=%s: %v", machine, c.SessionID, failureReason, err)
		}
	}
	if failureReason == reasonSwitchedOff {
		return true // switched off during the call: not a failure (the lease only puts the next try off)
	}
	if failureReason == "no_dialogue" {
		// No dialogue yet is not a permanent naming failure: record observed activity so we wait for new
		// transcript activity instead of burning Failures or spamming logs (#22224).
		r.LastFailure = failureReason
		r.NoDialogueRev = current.Rev
		r.NoDialogueUpdatedAt = current.UpdatedAt
		r.NoDialogueOutput = int(current.OutputTokensValue())
		r.NextAttempt = time.Time{}
		if saveErr := s.putAgentNameLocked(ctx, key, r); saveErr != nil {
			s.host.Logf("agent naming: session=%q/%q reason=failure_record_write_failed", machine, c.SessionID)
		}
		return true
	}
	if failureReason != "" {
		r.Failures++
		r.LastFailure = failureReason
		r.NextAttempt = now.Add(time.Duration(10*(1<<min(r.Failures-1, 5))) * time.Minute)
		if saveErr := s.putAgentNameLocked(ctx, key, r); saveErr != nil {
			s.host.Logf("agent naming: session=%q/%q reason=failure_record_write_failed", machine, c.SessionID)
		}
		return true
	}
	changed := false
	if tab != "" {
		r.TabName = title
		if title != tab {
			r.PreviousTabName = tab
			r.Changes++
			changed = true
		}
	} else if title == r.Title || r.Title == "" && title == current.Title {
		// A successful check that keeps the same name still advances the periodic
		// baseline. Otherwise a daily setting would call again every hour.
		// Keep proof that this prompt fallback was checked, without counting a
		// title change. Otherwise an already concise first message retries forever.
		r.Title, r.RawTitle, r.Requested = title, current.Title, false
	} else {
		r.Title, r.RawTitle, r.Requested = title, current.Title, false
		r.Changes++
		changed = true
	}
	r.Failures = 0
	r.LastFailure = ""
	r.NoDialogueRev = 0
	r.NoDialogueUpdatedAt = time.Time{}
	r.NoDialogueOutput = 0
	r.NamedAt = now
	r.NamedOutput = int(c.OutputTokensValue())
	r.NextAttempt = time.Time{}
	if err := s.putAgentNameLocked(ctx, key, r); err != nil {
		s.host.Logf("agent naming: session=%q/%q reason=result_write_failed", machine, c.SessionID)
		return true
	}
	// Publishing takes the ledger lock to decorate, so release it before the asynchronous publication.
	if changed && tab == "" {
		go s.host.PublishSessions(machine)
	}
	return true
}

// reasonSwitchedOff is the failure reason of a call the owner switched off (Settings › Models, agent.naming).
const reasonSwitchedOff = "model_switched_off"

// SwitchedOff says whether the owner switched Agent session naming off in Settings › Models (agent.naming, one of
// Sorting's operations: models/triage_operations.go). Then nothing is named: the background pass, a desktop start and
// a requested name stop before they read a dialogue, and the ledger is left as it is.
func (s *Component) SwitchedOff(ctx context.Context) bool {
	m := s.host.Models()
	return m != nil && m.PurposeDisabled(ctx, assistantwire.PurposeAgentNaming)
}

func (s *Component) namingTab(ctx context.Context, c proto.Session) string {
	if name := c.HerdrTabName(); name != "" && s.host.UseHerdrTabName(ctx) {
		return name
	}
	return ""
}

// agentNamingSay says whether the background naming logs a call's failure reason: model_not_configured once, until a
// model answers (the log had a line for every session it tried), every other failure each time.
func (c *Component) agentNamingSay(reason string) bool {
	b := &c.agentNames
	b.mu.Lock()
	defer b.mu.Unlock()
	switch reason {
	case "model_not_configured":
		said := b.unconfigured
		b.unconfigured = true
		return !said
	case "", "model_call_failed", "invalid_name", "model_output_truncated": // a model was there to call
		b.unconfigured = false
	}
	return reason != ""
}

// agentNameFromModel asks the naming model for session id's name: the dialogue, the prompt and the validity check
// the background pass and a requested name share. reason is "" with a usable title, else a static code. Provider
// errors may contain credentials or echoed private text, so only the code leaves here, for the log, the ledger and
// the app; the caller logs it, even if a later native-title recheck discards the result.
func (c *Component) agentNameFromModel(ctx context.Context, machine, id string) (title, reason string) {
	first, recent, err := c.Dialogue(ctx, machine, id)
	if err != nil {
		return "", agentNamingCtxReason(ctx, "dialogue_unavailable")
	}
	return c.NameFromDialogue(ctx, first, recent)
}

func FinalizeTitle(raw, first, lang string, firstLine bool) string {
	return titleguard.FinalizeAgentTitle(raw, first, agentNamingTitleRunes, firstLine, func(cand string) bool {
		return ValidAgentName(cand) && !titlelang.IsSlugForLanguage(cand, lang)
	})
}

// NameFromDialogue asks the naming model for a session's name from its first user message and recent dialogue:
// agentNameFromModel's call and check once the dialogue is read, and a desktop start's from what the start asked
// (desktop_start_naming.go). reason is as agentNameFromModel's.
func (c *Component) NameFromDialogue(ctx context.Context, first, recent string) (title, reason string) {
	if first == "" && recent == "" {
		return "", agentNamingCtxReason(ctx, "no_dialogue")
	}
	lang := titlelang.Hint(titlelang.Source(first, recent))
	reason = "model_call_failed"
	reply, err := c.host.Models().PurposeModel(assistantwire.PurposeAgentNaming).Chat(ctx, ai.Request{System: prompts.RenderAgentSessionName(), Messages: []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderAgentSessionNameInput(prompts.AgentSessionNameInput{First: first, Recent: recent, Language: lang})}}, MaxTokens: 256, BoundOutput: true})
	switch {
	case models.IsPurposeDisabled(err):
		reason = reasonSwitchedOff
	case ai.IsNotConfigured(err):
		reason = "model_not_configured"
	}
	title = FinalizeTitle(reply.Text, first, lang, false)
	if err == nil && (reply.Truncated || title == "") {
		err = errors.New("invalid name")
		reason = "invalid_name"
		if reply.Truncated {
			reason = "model_output_truncated"
		}
	}
	if err == nil {
		return title, ""
	}
	return "", agentNamingCtxReason(ctx, reason)
}

// agentNamingCtxReason is a naming call's failure reason: a timeout or cancellation of ctx over the reason it failed with.
func agentNamingCtxReason(ctx context.Context, reason string) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "naming_timeout"
	} else if errors.Is(ctx.Err(), context.Canceled) {
		return "naming_canceled"
	}
	return reason
}

func (s *Component) RawSession(ctx context.Context, machine, id string) (proto.Session, bool) {
	if s.host.FleetOn() {
		c, ok := s.host.NodeSession(machine, id)
		if _, isAssistant, found := s.host.FleetMachine(machine); found {
			c.Assistant = isAssistant(c)
		}
		return c, ok
	}
	return s.host.Session(ctx, machine, id)
}

func (c *Component) Dialogue(ctx context.Context, machine, id string) (string, string, error) {
	var head, tail struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": id, "after_seq": 0, "limit": 80, "lazy_images": true, "fold_work": true}, &head); err != nil {
		return "", "", err
	}
	first := ""
	for _, it := range head.Items {
		if it.Role == "user" && it.Kind == proto.KindText && !it.Queued && strings.TrimSpace(it.Text) != "" {
			first = cutRunes(it.Text, FirstRunes)
			break
		}
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": id, "turns": 2, "lazy_images": true, "fold_work": true}, &tail); err != nil {
		return "", "", err
	}
	lines := []string{}
	budget := RecentRunes
	for i := len(tail.Items) - 1; i >= 0 && budget > 0; i-- {
		it := tail.Items[i]
		if it.Kind != proto.KindText || it.Queued || (it.Role != "user" && it.Role != "assistant") || strings.TrimSpace(it.Text) == "" {
			continue
		}
		prefix := it.Role + ": "
		room := budget - utf8.RuneCountInString(prefix) - 1 // include the joining newline
		if room <= 0 {
			break
		}
		text := cutRunes(it.Text, min(room, 1500))
		lines = append(lines, prefix+text)
		budget -= utf8.RuneCountInString(prefix) + utf8.RuneCountInString(text) + 1
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return first, strings.Join(lines, "\n"), nil
}

func (s *Component) DisplayName(machine string, c proto.Session) string {
	title, _ := s.agentDisplay(machine, c)
	return title
}

// agentDisplay is the manager's name for the row and its provenance when it comes from an explicit user action.
func (s *Component) agentDisplay(machine string, c proto.Session) (string, proto.TitleSource) {
	if c.Assistant {
		return "", proto.TitleSourceUnknown
	}
	b := &s.agentNames
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.agentNamesLocked(context.Background()) {
		return "", proto.TitleSourceUnknown
	}
	r := b.display[[2]string{machine, c.SessionID}]
	if r.Requested && !r.Manual {
		if !sameAgentNamingTitle(r.RawTitle, c) {
			return "", proto.TitleSourceUnknown // the native title changed since: it wins
		}
		return r.Title, proto.TitleSourceAuto
	}
	// Use the successful app rename while the node still reports the manual title it replaced.
	if (c.TitleManual || c.TitleSource == proto.TitleSourceManual) &&
		(!r.Manual || !r.ReplacesManualTitle || r.RawTitle != c.Title) {
		return "", proto.TitleSourceUnknown
	}
	if r.Title == "" && r.InitialTitle != "" {
		return r.InitialTitle, proto.TitleSourceUnknown
	}
	if !r.Manual && (!knownAgentTitle(c) || !sameAgentNamingTitle(r.RawTitle, c)) {
		return "", proto.TitleSourceUnknown
	}
	if r.Manual {
		return r.Title, proto.TitleSourceManual
	}
	return r.Title, proto.TitleSourceUnknown
}

func (c *Component) PutInitialTitle(ctx context.Context, machine, id, title string) error {
	b := &c.agentNames
	b.mu.Lock()
	defer b.mu.Unlock()
	if !c.agentNamesLocked(ctx) {
		return errAgentNameLedger
	}
	key := Key(machine, id)
	r := b.records[key]
	r.Machine, r.Session = machine, id
	r.InitialTitle = title
	return c.putAgentNameLocked(ctx, key, r)
}

// NameRow puts the manager's name on a row the apps get. A name the user asked for is an automatic one whatever
// the native title's provenance was.
func (s *Component) NameRow(machine string, c *proto.Session) {
	title, source := s.agentDisplay(machine, *c)
	if title == "" {
		return
	}
	c.Title = title
	if source != proto.TitleSourceUnknown {
		c.TitleSource, c.TitleManual = source, source == proto.TitleSourceManual
	}
}

// ManualTitle reads the user-set name from the same projection the apps see.
func (c *Component) ManualTitle(ctx context.Context, p assistantwire.SessionRef) string {
	row, ok := c.RawSession(ctx, p.MachineID, p.SessionID)
	if !ok || row.Assistant {
		return ""
	}
	c.NameRow(p.MachineID, &row)
	if row.TitleManual || row.TitleSource == proto.TitleSourceManual {
		return row.Title
	}
	return ""
}

// Manual intent is recorded before contacting the node. A refused/uncertain rename
// still stops background renaming; the prior displayed name is preserved on failure.
func (s *Component) Rename(ctx context.Context, p assistantwire.RenameParams, c proto.Session) (json.RawMessage, error) {
	title, _ := p.Params["title"].(string)
	tab, _ := p.Params["tab_name"].(string)
	manualTitle := strings.TrimSpace(title) != ""
	manualTab := strings.TrimSpace(tab) != "" && c.HerdrTabName() != ""
	raw := c
	if manualTitle && s.host.FleetOn() {
		// The app's row can already show an earlier ledger rename while the node still reports the old title.
		if row, ok := s.RawSession(ctx, p.MachineID, p.SessionID); ok {
			raw = row
		}
	}
	key := Key(p.MachineID, p.SessionID)
	b := &s.agentNames
	if manualTitle || manualTab {
		b.mu.Lock()
		if !s.agentNamesLocked(ctx) {
			b.mu.Unlock()
			return nil, i18n.Err("assistant-profile.agent_names_unavailable")
		}
		r := b.records[key]
		r.Machine, r.Session = p.MachineID, p.SessionID
		if manualTitle {
			r.Manual, r.Requested = true, false
		}
		r.ManualTab = r.ManualTab || manualTab
		if err := s.putAgentNameLocked(ctx, key, r); err != nil {
			b.mu.Unlock()
			return nil, err
		}
		b.mu.Unlock()
	}
	params := p.Params
	params["session_id"] = p.SessionID
	out := json.RawMessage(`{"ok":true}`)
	if params["title"] != nil || params["tab_name"] != nil {
		if err := s.host.Call(ctx, p.MachineID, assistantwire.DeviceSessionRename, params, &out); err != nil {
			return nil, err
		}
	}
	if manualTitle {
		b.mu.Lock()
		r := b.records[key]
		r.Title = title
		r.RawTitle = raw.Title
		r.ReplacesManualTitle = raw.TitleManual || raw.TitleSource == proto.TitleSourceManual
		r.Manual, r.Requested = true, false // also when a requested name landed while the node was renaming
		err := s.putAgentNameLocked(ctx, key, r)
		b.mu.Unlock()
		if err != nil {
			return nil, err
		}
		s.host.PublishSessions(p.MachineID)
	}
	return out, nil
}

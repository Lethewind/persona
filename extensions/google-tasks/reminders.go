package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	defaultProactiveReminders  = true
	defaultPollIntervalMinutes = 15
	minPollIntervalMinutes     = 5
	maxPollIntervalMinutes     = 120
	defaultQuietHours          = "22:00-08:30"

	reminderStateFileName     = "reminder-state.json"
	reminderStateVersion      = 1
	maxReminderEntries        = 2000
	imminentWindowDays        = 2
	overdueDownshiftDays      = 7
	consecutiveDownshiftCount = 2
	downshiftIntervalDays     = 3
	noMainConversationBackoff = 6 * time.Hour
	permissionDeniedBackoff   = 6 * time.Hour
	defaultRateLimitBackoff   = 10 * time.Minute
	minRateLimitBackoff       = 30 * time.Second
	maxRateLimitBackoff       = 2 * time.Hour
)

type assistantEventSender interface {
	AssistantEvent(context.Context, wire.AssistantEventParams) (wire.AssistantEventResult, error)
}

type quietWindow struct {
	enabled  bool
	startMin int
	endMin   int
}

// parseQuietHours parses a 24-hour HH:MM-HH:MM range (supporting cross-midnight such as 22:00-08:30).
// Empty string disables quiet hours cleanly.
func parseQuietHours(raw string) (quietWindow, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return quietWindow{}, nil
	}
	if len(s) != 11 || s[2] != ':' || s[5] != '-' || s[8] != ':' {
		return quietWindow{}, errors.New("quiet_hours must use 24-hour HH:MM-HH:MM format")
	}
	startMin, err := parseHHMM(s[0:5])
	if err != nil {
		return quietWindow{}, err
	}
	endMin, err := parseHHMM(s[6:11])
	if err != nil {
		return quietWindow{}, err
	}
	if startMin == endMin {
		return quietWindow{}, nil
	}
	return quietWindow{
		enabled:  true,
		startMin: startMin,
		endMin:   endMin,
	}, nil
}

func parseHHMM(s string) (int, error) {
	if len(s) != 5 || s[2] != ':' {
		return 0, errors.New("invalid HH:MM time")
	}
	h, err1 := strconv.Atoi(s[0:2])
	m, err2 := strconv.Atoi(s[3:5])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, errors.New("invalid HH:MM hour or minute")
	}
	return h*60 + m, nil
}

func (q quietWindow) contains(t time.Time) bool {
	if !q.enabled {
		return false
	}
	m := t.Hour()*60 + t.Minute()
	if q.startMin < q.endMin {
		return m >= q.startMin && m < q.endMin
	}
	// Cross-midnight interval (e.g. 22:00-08:30).
	return m >= q.startMin || m < q.endMin
}

type reminderConfig struct {
	Enabled  bool
	Interval time.Duration
	QuietRaw string
	Quiet    quietWindow
}

func defaultReminderConfig() reminderConfig {
	q, _ := parseQuietHours(defaultQuietHours)
	return reminderConfig{
		Enabled:  defaultProactiveReminders,
		Interval: defaultPollIntervalMinutes * time.Minute,
		QuietRaw: defaultQuietHours,
		Quiet:    q,
	}
}

func parseReminderConfig(enabledPtr *bool, intervalPtr *int, quietPtr *string) reminderConfig {
	cfg := defaultReminderConfig()
	if enabledPtr != nil {
		cfg.Enabled = *enabledPtr
	}
	if intervalPtr != nil && *intervalPtr > 0 {
		mins := *intervalPtr
		if mins < minPollIntervalMinutes {
			mins = minPollIntervalMinutes
		}
		if mins > maxPollIntervalMinutes {
			mins = maxPollIntervalMinutes
		}
		cfg.Interval = time.Duration(mins) * time.Minute
	}
	if quietPtr != nil {
		raw := strings.TrimSpace(*quietPtr)
		if q, err := parseQuietHours(raw); err == nil {
			cfg.QuietRaw = raw
			cfg.Quiet = q
		}
	}
	return cfg
}

type knownTaskSnapshot struct {
	Due    string    `json:"due,omitempty"`
	SeenAt time.Time `json:"seen_at"`
}

type taskReminderRec struct {
	LastRemindedDate string    `json:"last_reminded_date,omitempty"`
	LastRemindedAt   time.Time `json:"last_reminded_at,omitzero"`
	ConsecutiveCount int       `json:"consecutive_count,omitempty"`
	LastDue          string    `json:"last_due,omitempty"`
}

type reminderState struct {
	Version           int                          `json:"version"`
	Initialized       bool                         `json:"initialized"`
	KnownTasks        map[string]knownTaskSnapshot `json:"known_tasks,omitempty"`
	Tasks             map[string]taskReminderRec   `json:"tasks,omitempty"`
	BackoffUntil      time.Time                    `json:"backoff_until,omitzero"`
	NoMainConvBackoff time.Time                    `json:"no_main_conv_backoff,omitzero"`
	LastPollAt        time.Time                    `json:"last_poll_at,omitzero"`
}

// reminderStore persists dedup, cooldown, and backoff state in an independent reminder-state.json
// inside DataDir. It NEVER reads, writes, or touches .oauth-client.key, oauth-client.enc, or oauth-token.enc.
type reminderStore struct {
	mu    sync.Mutex
	path  string
	state reminderState
}

func newReminderStore(path string) *reminderStore {
	return &reminderStore{
		path: path,
		state: reminderState{
			Version:    reminderStateVersion,
			KnownTasks: map[string]knownTaskSnapshot{},
			Tasks:      map[string]taskReminderRec{},
		},
	}
}

func openReminderStore(dataDir string) (*reminderStore, error) {
	if strings.TrimSpace(dataDir) == "" {
		return newReminderStore(""), nil
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	s := newReminderStore(filepath.Join(dataDir, reminderStateFileName))
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, nil
	}
	if len(data) > 2<<20 {
		return s, nil
	}
	var loaded reminderState
	if err := json.Unmarshal(data, &loaded); err != nil || loaded.Version != reminderStateVersion {
		return s, nil
	}
	if loaded.KnownTasks == nil {
		loaded.KnownTasks = map[string]knownTaskSnapshot{}
	}
	if loaded.Tasks == nil {
		loaded.Tasks = map[string]taskReminderRec{}
	}
	s.state = loaded
	return s, nil
}

func (s *reminderStore) saveLocked() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.state.Version = reminderStateVersion
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	return atomicWriteFile0600(s.path, ".reminder-state-*", data)
}

func reminderTaskKey(listID, taskID string) string {
	if listID == "" {
		listID = "@default"
	}
	return listID + "/" + taskID
}

// noteKnownTask records a task created locally via Persona so the background poller does not
// falsely report it as an externally added task on the next cycle.
func (s *reminderStore) noteKnownTask(listID, taskID, due string, now time.Time) {
	if s == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.KnownTasks == nil {
		s.state.KnownTasks = map[string]knownTaskSnapshot{}
	}
	if len(s.state.KnownTasks) >= maxReminderEntries {
		return
	}
	k := reminderTaskKey(listID, taskID)
	s.state.KnownTasks[k] = knownTaskSnapshot{
		Due:    dueDate(due),
		SeenAt: now.UTC(),
	}
	if s.state.Initialized {
		_ = s.saveLocked()
	}
}

func shouldRemindTask(rec taskReminderRec, today, due string, overdueDays int) bool {
	if rec.LastDue != "" && rec.LastDue != due {
		return true
	}
	if rec.LastRemindedDate == "" {
		return true
	}
	if rec.LastRemindedDate == today {
		return false
	}
	daysSince, ok := calendarDaysBetween(rec.LastRemindedDate, today)
	if !ok {
		return true
	}
	if daysSince <= 0 {
		return false
	}
	if overdueDays > overdueDownshiftDays || rec.ConsecutiveCount >= consecutiveDownshiftCount {
		return daysSince >= downshiftIntervalDays
	}
	return true
}

func timeInZoneAt(tz string, now time.Time) time.Time {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return now.UTC()
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return now.UTC()
	}
	return now.In(loc)
}

type reminderCandidate struct {
	key         string
	task        task
	listName    string
	due         string
	daysUntil   int
	overdueDays int
	newExternal bool
}

type pollOutcome string

const (
	pollDisabled      pollOutcome = "disabled"
	pollNotSignedIn   pollOutcome = "not_signed_in"
	pollNoHub         pollOutcome = "no_hub"
	pollQuietHours    pollOutcome = "quiet_hours"
	pollBackedOff     pollOutcome = "backed_off"
	pollFetchError    pollOutcome = "fetch_error"
	pollNoop          pollOutcome = "noop"
	pollEmitted       pollOutcome = "emitted"
	pollEmitBackedOff pollOutcome = "emit_backed_off"
	pollSaveError     pollOutcome = "save_error"
)

func (a *app) nowTime() time.Time {
	a.mu.RLock()
	fn := a.now
	a.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// pollRemindersOnce runs one lightweight read-only check of open Google Tasks and emits
// native hub.AssistantEvent notifications only when external newly added imminent tasks or
// due/overdue tasks enter their reminder window.
func (a *app) pollRemindersOnce(ctx context.Context) pollOutcome {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()

	a.mu.RLock()
	cfg := a.reminderCfg
	cli := a.client
	eventHub := a.eventHub
	tz := a.timezone
	store := a.reminders
	a.mu.RUnlock()

	if !cfg.Enabled {
		return pollDisabled
	}
	if cli == nil || !cli.configured() {
		return pollNotSignedIn
	}
	if eventHub == nil {
		return pollNoHub
	}
	if store == nil {
		store = newReminderStore("")
	}

	nowUTC := a.nowTime().UTC()
	nowLocal := timeInZoneAt(tz, nowUTC)
	if cfg.Quiet.contains(nowLocal) {
		return pollQuietHours
	}

	store.mu.Lock()
	if !store.state.BackoffUntil.IsZero() && nowUTC.Before(store.state.BackoffUntil) {
		store.mu.Unlock()
		return pollBackedOff
	}
	if !store.state.NoMainConvBackoff.IsZero() && nowUTC.Before(store.state.NoMainConvBackoff) {
		store.mu.Unlock()
		return pollBackedOff
	}
	store.mu.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	lists, items, truncated, err := a.fetchOpenTasksAcrossLists(fetchCtx, false)
	if err != nil {
		backoff := cfg.Interval
		switch {
		case errors.Is(err, errRateLimited):
			backoff = max(cfg.Interval*2, 30*time.Minute)
		case errors.Is(err, errAuth), errors.Is(err, errServiceDisabled), errors.Is(err, errInsufficientScope):
			backoff = max(cfg.Interval, 30*time.Minute)
		}
		store.mu.Lock()
		store.state.BackoffUntil = nowUTC.Add(backoff)
		store.state.LastPollAt = nowUTC
		_ = store.saveLocked()
		store.mu.Unlock()
		return pollFetchError
	}

	listNames := make(map[string]string, len(lists))
	for _, l := range lists {
		listNames[l.ID] = sanitizeSingleLine(l.Title)
	}
	multiList := len(lists) > 1
	today := nowLocal.Format(time.DateOnly)

	store.mu.Lock()
	wasInitialized := store.state.Initialized
	knownSnapshot := make(map[string]knownTaskSnapshot, len(store.state.KnownTasks))
	for k, v := range store.state.KnownTasks {
		knownSnapshot[k] = v
	}
	taskRecs := make(map[string]taskReminderRec, len(store.state.Tasks))
	for k, v := range store.state.Tasks {
		taskRecs[k] = v
	}
	store.mu.Unlock()

	currentKeys := make(map[string]knownTaskSnapshot, len(items))
	var newImminent []reminderCandidate
	var dueOrOverdue []reminderCandidate

	for _, item := range items {
		if item.Status == "completed" || strings.TrimSpace(item.ID) == "" {
			continue
		}
		k := reminderTaskKey(item.TaskListID, item.ID)
		d := dueDate(item.Due)
		prevKnown, wasKnown := knownSnapshot[k]
		if !wasKnown && len(lists) > 0 && item.TaskListID == lists[0].ID {
			prevKnown, wasKnown = knownSnapshot[reminderTaskKey("@default", item.ID)]
		}
		seenAt := nowUTC
		if wasKnown && !prevKnown.SeenAt.IsZero() {
			seenAt = prevKnown.SeenAt
		}
		if len(currentKeys) < maxReminderEntries {
			currentKeys[k] = knownTaskSnapshot{Due: d, SeenAt: seenAt}
		} else {
			truncated = true
		}
		if d == "" {
			continue
		}
		daysUntil, ok := calendarDaysBetween(today, d)
		if !ok {
			continue
		}
		overdueDays := 0
		if daysUntil < 0 {
			overdueDays = -daysUntil
		}
		isNewExternal := wasInitialized && !wasKnown && daysUntil >= 0 && daysUntil <= imminentWindowDays
		isDueWindow := daysUntil <= 0
		if !isNewExternal && !isDueWindow {
			continue
		}
		if !shouldRemindTask(taskRecs[k], today, d, overdueDays) {
			continue
		}
		cand := reminderCandidate{
			key:         k,
			task:        item,
			listName:    listNames[item.TaskListID],
			due:         d,
			daysUntil:   daysUntil,
			overdueDays: overdueDays,
			newExternal: isNewExternal,
		}
		if isNewExternal {
			newImminent = append(newImminent, cand)
		} else {
			dueOrOverdue = append(dueOrOverdue, cand)
		}
	}

	sortReminderCandidates(newImminent)
	sortReminderCandidates(dueOrOverdue)

	allowPrune := !truncated

	if len(newImminent) == 0 && len(dueOrOverdue) == 0 {
		store.mu.Lock()
		changed := syncKnownAndPruneLocked(&store.state, currentKeys, nil, allowPrune) || !store.state.Initialized
		store.state.Initialized = true
		store.state.LastPollAt = nowUTC
		if changed {
			if serr := store.saveLocked(); serr != nil {
				log.Printf("google-tasks: failed to save reminder state: %v", serr)
			}
		}
		store.mu.Unlock()
		return pollNoop
	}

	// Persist-before-emit: durably record claimed reminder dates BEFORE calling AssistantEvent
	// so a save failure or mid-flight crash cannot create a duplicate reminder window.
	allCandidates := make([]reminderCandidate, 0, len(newImminent)+len(dueOrOverdue))
	allCandidates = append(allCandidates, newImminent...)
	allCandidates = append(allCandidates, dueOrOverdue...)

	type prevRecState struct {
		existed bool
		rec     taskReminderRec
	}
	prevRecs := make(map[string]prevRecState, len(allCandidates))

	store.mu.Lock()
	if store.state.Tasks == nil {
		store.state.Tasks = map[string]taskReminderRec{}
	}
	prevInitialized := store.state.Initialized
	prevLastPollAt := store.state.LastPollAt
	for _, c := range allCandidates {
		rec, ok := store.state.Tasks[c.key]
		prevRecs[c.key] = prevRecState{existed: ok, rec: rec}
		if rec.LastDue != "" && rec.LastDue != c.due {
			rec.ConsecutiveCount = 0
		}
		rec.LastRemindedDate = today
		rec.LastRemindedAt = nowUTC
		rec.ConsecutiveCount++
		rec.LastDue = c.due
		store.state.Tasks[c.key] = rec
	}
	store.state.Initialized = true
	store.state.LastPollAt = nowUTC
	if serr := store.saveLocked(); serr != nil {
		for k, prev := range prevRecs {
			if prev.existed {
				store.state.Tasks[k] = prev.rec
			} else {
				delete(store.state.Tasks, k)
			}
		}
		store.state.Initialized = prevInitialized
		store.state.LastPollAt = prevLastPollAt
		store.mu.Unlock()
		log.Printf("google-tasks: aborting reminder emit because state save failed: %v", serr)
		return pollSaveError
	}
	store.mu.Unlock()

	failedKeys := make(map[string]bool)
	deferredNew := make(map[string]bool)
	var emitErr error

	if len(newImminent) > 0 {
		ev := buildReminderEvent(today, newImminent, true, multiList)
		evCtx, evCancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := eventHub.AssistantEvent(evCtx, ev)
		evCancel()
		if err != nil {
			emitErr = err
			for _, c := range newImminent {
				failedKeys[c.key] = true
				deferredNew[c.key] = true
			}
			for _, c := range dueOrOverdue {
				failedKeys[c.key] = true
			}
		}
	}

	if emitErr == nil && len(dueOrOverdue) > 0 {
		ev := buildReminderEvent(today, dueOrOverdue, false, multiList)
		evCtx, evCancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := eventHub.AssistantEvent(evCtx, ev)
		evCancel()
		if err != nil {
			emitErr = err
			for _, c := range dueOrOverdue {
				failedKeys[c.key] = true
			}
		}
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	for k := range failedKeys {
		prev := prevRecs[k]
		if prev.existed {
			store.state.Tasks[k] = prev.rec
		} else {
			delete(store.state.Tasks, k)
		}
	}

	syncKnownAndPruneLocked(&store.state, currentKeys, deferredNew, allowPrune)
	store.state.Initialized = true
	store.state.LastPollAt = nowUTC

	if emitErr != nil {
		backoffUntil, noMainUntil := computeEventBackoff(emitErr, nowUTC, cfg.Interval)
		if !backoffUntil.IsZero() {
			store.state.BackoffUntil = backoffUntil
		}
		if !noMainUntil.IsZero() {
			store.state.NoMainConvBackoff = noMainUntil
		}
		if serr := store.saveLocked(); serr != nil {
			log.Printf("google-tasks: failed to save reminder backoff state: %v", serr)
		}
		return pollEmitBackedOff
	}

	store.state.BackoffUntil = time.Time{}
	store.state.NoMainConvBackoff = time.Time{}
	if serr := store.saveLocked(); serr != nil {
		log.Printf("google-tasks: failed to save post-emit reminder state: %v", serr)
	}
	return pollEmitted
}

func syncKnownAndPruneLocked(st *reminderState, currentKeys map[string]knownTaskSnapshot, deferKeys map[string]bool, allowPrune bool) bool {
	if st.KnownTasks == nil {
		st.KnownTasks = map[string]knownTaskSnapshot{}
	}
	if st.Tasks == nil {
		st.Tasks = map[string]taskReminderRec{}
	}
	changed := false
	if allowPrune {
		for k := range st.KnownTasks {
			if _, ok := currentKeys[k]; !ok {
				delete(st.KnownTasks, k)
				changed = true
			}
		}
		for k := range st.Tasks {
			if _, ok := currentKeys[k]; !ok {
				delete(st.Tasks, k)
				changed = true
			}
		}
	}
	for k, snap := range currentKeys {
		if deferKeys[k] {
			continue
		}
		if prev, ok := st.KnownTasks[k]; !ok || prev.Due != snap.Due {
			st.KnownTasks[k] = snap
			changed = true
		}
	}
	return changed
}

func sortReminderCandidates(items []reminderCandidate) {
	slices.SortFunc(items, func(x, y reminderCandidate) int {
		if c := cmp.Compare(x.due, y.due); c != 0 {
			return c
		}
		if c := cmp.Compare(strings.ToLower(x.task.Title), strings.ToLower(y.task.Title)); c != 0 {
			return c
		}
		return cmp.Compare(x.key, y.key)
	})
}

func stableEventKey(prefix, raw string) string {
	var b strings.Builder
	b.WriteString(prefix)
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == ':' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) <= 128 {
		return out
	}
	sum := sha256.Sum256([]byte(raw))
	h := hex.EncodeToString(sum[:12])
	maxPrefix := min(len(out), 128-len(h)-1)
	return out[:maxPrefix] + "-" + h
}

func buildReminderEvent(today string, items []reminderCandidate, isNewExternal, multiList bool) wire.AssistantEventParams {
	hasOverdue := false
	for _, it := range items {
		if it.overdueDays > 0 {
			hasOverdue = true
			break
		}
	}

	severity := wire.AssistantEventSeverityInfo
	if hasOverdue {
		severity = wire.AssistantEventSeverityWarning
	}

	var key string
	var title string
	if len(items) == 1 {
		it := items[0]
		tTitle := safeTaskTitle(it.task.Title, "zh-Hans")
		if isNewExternal {
			key = stableEventKey("gtasks:new:", it.key)
			title = fmt.Sprintf("Google Tasks 新增临期任务：%s（到期 %s）", tTitle, it.due)
		} else if it.overdueDays > 0 {
			key = stableEventKey("gtasks:due:", it.key)
			title = fmt.Sprintf("Google Tasks 逾期任务：%s（已逾期 %d 天）", tTitle, it.overdueDays)
		} else {
			key = stableEventKey("gtasks:due:", it.key)
			title = fmt.Sprintf("Google Tasks 今日到期：%s", tTitle)
		}
	} else {
		if isNewExternal {
			key = stableEventKey("gtasks:new:", today)
			title = fmt.Sprintf("Google Tasks 外部新增 %d 项临期任务", len(items))
		} else if hasOverdue {
			key = stableEventKey("gtasks:due:", today)
			overdueCount := 0
			for _, it := range items {
				if it.overdueDays > 0 {
					overdueCount++
				}
			}
			dueTodayCount := len(items) - overdueCount
			if dueTodayCount > 0 {
				title = fmt.Sprintf("Google Tasks 提醒：%d 项逾期、%d 项今日到期", overdueCount, dueTodayCount)
			} else {
				title = fmt.Sprintf("Google Tasks 提醒：%d 项任务已逾期", overdueCount)
			}
		} else {
			key = stableEventKey("gtasks:due:", today)
			title = fmt.Sprintf("Google Tasks 提醒：%d 项任务今日到期", len(items))
		}
	}

	var body strings.Builder
	fmt.Fprintf(&body, "本地日期：%s\n", today)
	shown := min(len(items), 12)
	for i := 0; i < shown; i++ {
		it := items[i]
		tTitle := safeTaskTitle(it.task.Title, "zh-Hans")
		var statusTag string
		switch {
		case it.newExternal && it.daysUntil == 0:
			statusTag = fmt.Sprintf("外部新增·今日到期 %s", it.due)
		case it.newExternal:
			statusTag = fmt.Sprintf("外部新增·%d 天内到期 %s", it.daysUntil, it.due)
		case it.overdueDays > 0:
			statusTag = fmt.Sprintf("已逾期 %d 天（原定 %s）", it.overdueDays, it.due)
		default:
			statusTag = fmt.Sprintf("今日到期 %s", it.due)
		}
		if multiList && it.listName != "" {
			fmt.Fprintf(&body, "- %s [%s]（%s，id: %s）\n", tTitle, clipText(it.listName, 32), statusTag, it.task.ID)
		} else {
			fmt.Fprintf(&body, "- %s（%s，id: %s）\n", tTitle, statusTag, it.task.ID)
		}
		if notes := sanitizeSingleLine(it.task.Notes); notes != "" {
			fmt.Fprintf(&body, "  备注：%s\n", clipText(notes, 120))
		}
	}
	if rem := len(items) - shown; rem > 0 {
		fmt.Fprintf(&body, "- 另有 %d 项待办任务未展开\n", rem)
	}

	actionHint := "请温和提醒用户关注上述 Google Tasks 任务，并询问是否需要标记完成或调整截止日期（任何修改仅在用户确认后通过 gtasks_complete / gtasks_update 执行，切勿自动修改任务）。"

	return wire.AssistantEventParams{
		Key:        clipText(key, 128),
		Severity:   severity,
		Title:      clipText(sanitizeSingleLine(title), 200),
		Body:       clipText(sanitizeMultiline(body.String()), 4000),
		ActionHint: clipText(sanitizeSingleLine(actionHint), 500),
		State:      wire.AssistantEventState("firing"),
	}
}

func computeEventBackoff(err error, now time.Time, pollInterval time.Duration) (backoffUntil, noMainUntil time.Time) {
	var extErr *ext.Error
	if errors.As(err, &extErr) {
		switch extErr.Code {
		case wire.AssistantErrorCodeRateLimited:
			wait := defaultRateLimitBackoff
			if len(extErr.Data) > 0 {
				var d struct {
					RetryAfter int `json:"retry_after"`
				}
				if json.Unmarshal(extErr.Data, &d) == nil && d.RetryAfter > 0 {
					wait = time.Duration(d.RetryAfter) * time.Second
					if wait < minRateLimitBackoff {
						wait = minRateLimitBackoff
					}
					if wait > maxRateLimitBackoff {
						wait = maxRateLimitBackoff
					}
				}
			}
			return now.Add(wait), time.Time{}
		case wire.AssistantErrorCodeNoMainConversation:
			return time.Time{}, now.Add(noMainConversationBackoff)
		case wire.AssistantErrorCodeAssistantOffline, wire.AssistantErrorCodeMachineOffline:
			return now.Add(max(pollInterval, 15*time.Minute)), time.Time{}
		case wire.AssistantErrorCodeQueueFull:
			return now.Add(max(pollInterval, 10*time.Minute)), time.Time{}
		case wire.ErrorCodePermissionDenied:
			return now.Add(permissionDeniedBackoff), time.Time{}
		}
	}
	return now.Add(max(pollInterval, 5*time.Minute)), time.Time{}
}

func (a *app) startReminderLoop(parentCtx context.Context) {
	a.stopReminderLoop()

	a.mu.RLock()
	cfg := a.reminderCfg
	a.mu.RUnlock()
	if !cfg.Enabled || cfg.Interval <= 0 {
		return
	}

	loopCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	ticker := time.NewTicker(cfg.Interval)

	a.mu.Lock()
	a.pollCancel = cancel
	a.pollDone = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				a.pollRemindersOnce(loopCtx)
			}
		}
	}()
}

// startReminderLoopWithChannel allows deterministic tests to drive the background goroutine
// without any time.Sleep.
func (a *app) startReminderLoopWithChannel(parentCtx context.Context, ticks <-chan time.Time, afterTick func(pollOutcome)) {
	a.stopReminderLoop()

	loopCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})

	a.mu.Lock()
	a.pollCancel = cancel
	a.pollDone = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		for {
			select {
			case <-loopCtx.Done():
				return
			case _, ok := <-ticks:
				if !ok {
					return
				}
				out := a.pollRemindersOnce(loopCtx)
				if afterTick != nil {
					afterTick(out)
				}
			}
		}
	}()
}

func (a *app) stopReminderLoop() {
	a.mu.Lock()
	cancel := a.pollCancel
	done := a.pollDone
	a.pollCancel = nil
	a.pollDone = nil
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

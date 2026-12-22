package kbhistory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
)

// The assistant's tools for the history import (docs/assistant/knowledge.md "History import"): list a source's plan
// by what the selection reads of each chat and change the selection's per-item settings, see how far it got, stop it,
// approve and resume it. Listing a plan never starts anything: only kb_history_resume does, when the owner says to
// start.

// historyListed is how many chats each group of a listed plan shows (the rest are counted).
const (
	historyListedWhole    = 30
	historyListedPersonal = 30
	historyListedNone     = 20
	historyCloseNames     = 8 // names offered for one that matches no chat
)

// historySetArg is one change kb_history_plan makes to the selection's per-item settings.
type historySetArg struct {
	Chat  string `json:"chat"` // an id, or a chat's exact name
	Read  *bool  `json:"read"`
	Store bool   `json:"store"`
	Days  *int   `json:"days"`
	Reset bool   `json:"reset"` // remove the per-item setting: the rules decide again
}

func (s *Driver) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	l := s.host.Language(ctx)
	e, err := s.host.Assets(ctx)
	if err != nil {
		return "", err
	}
	cfg := s.host.HistorySettings(ctx)
	switch name {
	case "kb_history_status":
		var a struct {
			Source string `json:"source"`
			Chats  bool   `json:"chats"`
		}
		_ = json.Unmarshal(args, &a)
		return s.historyStatusText(ctx, l, e, cfg, a.Source, a.Chats), nil
	case "kb_history_stop":
		var a struct{ Reason string }
		_ = json.Unmarshal(args, &a)
		if e.ReadOnly() {
			return "", history.ErrReadOnly
		}
		return s.historyStop(ctx, l, e, a.Reason)
	}
	if e.ReadOnly() {
		return "", history.ErrReadOnly
	}
	if !cfg.On() {
		return l.T("assistant-kb_history.off"), nil
	}
	switch name {
	case "kb_history_plan":
		var a struct {
			Source   string          `json:"source"`
			Set      []historySetArg `json:"set"`
			BackDays json.RawMessage `json:"back_days"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		sources, msg := historySources(l, cfg, a.Source)
		if msg != "" {
			return msg, nil
		}
		if len(a.Set) > 0 || len(a.BackDays) > 0 {
			if len(sources) != 1 {
				return l.T("assistant-kb_history.set_needs_source"), nil
			}
			return s.historySetItems(ctx, l, e, sources[0], a.Set, a.BackDays)
		}
		var b strings.Builder
		for i, src := range sources {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(s.historyPlanText(ctx, l, e, src))
		}
		return b.String(), nil
	case "kb_history_resume":
		var a struct {
			Source          string `json:"source"`
			Slow            bool   `json:"slow"`
			RequeueDeferred bool   `json:"requeue_deferred"`
		}
		_ = json.Unmarshal(args, &a)
		if a.Source == "" {
			return l.T("assistant-kb_history.resume_needs_source"), nil
		}
		sources, msg := historySources(l, cfg, a.Source)
		if msg != "" {
			return msg, nil
		}
		return s.historyResume(ctx, l, e, sources[0], a.Slow, a.RequeueDeferred)
	}
	return "", fmt.Errorf("no tool %q", name)
}

// historySources are the configured sources a call names (all of them for ""), or a message saying why none.
func historySources(l Language, cfg *history.KBHistory, source string) ([]history.KBHistorySource, string) {
	if len(cfg.Sources) == 0 {
		return nil, l.T("assistant-kb_history.no_sources")
	}
	if source == "" {
		return cfg.Sources, ""
	}
	if src, ok := cfg.Source(source); ok {
		return []history.KBHistorySource{src}, ""
	}
	var names []string
	for _, s := range cfg.Sources {
		names = append(names, s.Name)
	}
	return nil, l.T("assistant-kb_history.not_listed", Args{"source": source, "sources": strings.Join(names, ", ")})
}

// BusyElsewhere: the import runs now, in this process or another (a fresh lease): the list is not refreshed
// then, so a tool's call never comes between the import's paced ones.
func (s *Driver) BusyElsewhere(data string) bool {
	if s.running.Load() != nil {
		return true
	}
	lease, ok := readLease(data)
	return ok && time.Since(lease.Heartbeat) < LeaseStale
}

func (s *Driver) reviewPlan(ctx context.Context, e Assets, p Plan, refreshed bool) (int, error) {
	n, err := p.Review(refreshed)
	if err == nil && n > 0 {
		d := s.newRun(e.DataDir())
		d.zone = e.Zone()
		d.blocked(ctx, p.Source(), NewReason("plan_changed", "count", strconv.Itoa(n)))
	}
	return n, err
}

// historyPlanText refreshes the source's plan from its list (unless the import runs or is stopped) and lists it by
// what the selection reads of each chat. An approval the selection now reads more than is taken back.
func (s *Driver) historyPlanText(ctx context.Context, l Language, e Assets, src history.KBHistorySource) string {
	data := e.DataDir()
	if sel := e.Selection(); sel.Stopgap() { // what it reads is not known now: nothing is listed or taken back
		return l.T("assistant-kb_history.selection_unavailable")
	}
	var notes []string
	p, _, err := e.LoadPlan(src.Name)
	if err != nil {
		return l.T("assistant-kb_history.plan_unreadable", Args{"source": src.Name})
	}
	_, stopped := readStop(e)
	status := readStatus(data)[src.Name]
	before := p.ChatCount()
	refreshed := false
	switch {
	case stopped:
		notes = append(notes, l.T("assistant-kb_history.refresh_stopped"))
	case s.BusyElsewhere(data):
		notes = append(notes, l.T("assistant-kb_history.refresh_running"))
	case status.Pace != nil && status.Pace.NotBefore.After(time.Now()): // a rest or a pause the source asked for
		notes = append(notes, l.T("assistant-kb_history.refresh_waiting", Args{"at": status.Pace.NotBefore.In(s.host.Location(ctx)).Format("2006-01-02 15:04")}))
	default:
		err := s.historyRefresh(ctx, data, src.Name, p)
		var stop *Halt
		switch {
		case errors.Is(err, ErrUnavailable):
			return l.T("assistant-kb_history.unavailable", Args{"source": src.Name})
		case errors.As(err, &stop):
			notes = append(notes, l.T("assistant-kb_history.refresh_stopped_now", Args{"reason": historyReasonText(l, stop.why)}))
		case err != nil:
			notes = append(notes, l.T("assistant-kb_history.refresh_failed", Args{"code": ErrCode(err)}))
		default:
			refreshed = true
		}
	}
	n, err := s.reviewPlan(ctx, e, p, refreshed)
	if errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return l.T("assistant-kb_history.selection_unavailable")
	}
	if err != nil {
		return l.T("assistant-kb_history.plan_unreadable", Args{"source": src.Name})
	}
	sel := e.Selection()
	if sel.Stopgap() {
		return l.T("assistant-kb_history.selection_unavailable")
	}
	if n > 0 {
		notes = append(notes, l.T("assistant-kb_history.plan_changed", Args{"count": n}))
	}
	if p.ChatCount() == 0 && p.GeneratedAt().IsZero() {
		return strings.Join(append(notes, l.T("assistant-kb_history.no_plan", Args{"source": src.Name})), "\n")
	}
	loc := s.host.Location(ctx)
	var b strings.Builder
	b.WriteString(l.T("assistant-kb_history.plan_header", Args{"source": src.Name, "chats": p.ChatCount(),
		"generated": p.GeneratedAt().In(loc).Format("2006-01-02 15:04")}))
	b.WriteString("\n")
	if approved := p.ApprovedAt(); approved != nil {
		if added := p.ChatCount() - before; added > 0 {
			_ = appendLog(data, e.Zone(), logLine{At: time.Now(), Source: src.Name, Event: "plan_expanded", New: added})
		}
		b.WriteString(l.T("assistant-kb_history.plan_approved", Args{"at": approved.In(loc).Format("2006-01-02 15:04")}))
	} else {
		b.WriteString(l.T("assistant-kb_history.plan_not_approved"))
	}
	b.WriteString("\n")
	if back := sel.BackDays(src.Name); back > 0 {
		b.WriteString(l.T("assistant-kb_history.plan_back_days", Args{"days": back}) + "\n")
	} else {
		b.WriteString(l.T("assistant-kb_history.plan_back_rules") + "\n")
	}
	for _, n := range notes {
		b.WriteString(n + "\n")
	}
	g := groupPlan(p, sel)
	for _, group := range []struct {
		list []planChat
		key  string
		most int
	}{{g.whole, "group_whole", historyListedWhole}, {g.personal, "group_personal", historyListedPersonal}, {g.none, "group_none", historyListedNone}} {
		total := 0
		for _, c := range group.list {
			total += c.Estimate
		}
		b.WriteString("\n" + l.T("assistant-kb_history."+group.key, Args{"count": len(group.list), "messages": total}) + "\n")
		for i, c := range group.list {
			if i == group.most {
				b.WriteString(l.T("assistant-kb_history.more", Args{"count": len(group.list) - group.most}) + "\n")
				break
			}
			b.WriteString(historyChatLine(l, c, sel.Item(c.FiledAs, c.ID)) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// historyChatLine is one chat of a listed plan, with its per-item setting when it has one.
func historyChatLine(l Language, c planChat, it *history.KBHistoryItem) string {
	kind := l.T("assistant-kb_history.kind_other")
	switch c.Kind {
	case "dm", "group", "bot", "official", "system", Unlisted:
		kind = l.T("assistant-kb_history.kind_" + c.Kind)
	}
	for _, f := range []struct {
		on  bool
		key string
	}{{c.Bot && c.Kind != "bot", "flag_bot"}, {c.Muted, "muted"}, {c.Collapsed, "flag_collapsed"}, {c.Done, "flag_done"}} {
		if f.on {
			kind += l.T("assistant-kb_history." + f.key)
		}
	}
	name := c.Name
	if name == "" {
		name = "?"
	}
	if it == nil {
		return l.T("assistant-kb_history.chat_line", Args{"name": name, "kind": kind, "estimate": c.Estimate, "id": c.ID})
	}
	return l.T("assistant-kb_history.chat_line_set", Args{"name": name, "kind": kind, "estimate": c.Estimate, "id": c.ID,
		"setting": historyItemText(l, *it)})
}

// historyItemText says what a per-item setting does.
func historyItemText(l Language, it history.KBHistoryItem) string {
	switch {
	case !it.Read:
		return l.T("assistant-kb_history.item_none")
	case !it.Store:
		return l.T("assistant-kb_history.item_personal")
	case it.Days != nil:
		return l.T("assistant-kb_history.item_whole_days", Args{"days": *it.Days})
	}
	return l.T("assistant-kb_history.item_whole")
}

var ErrUnavailable = errors.New("the connector does not offer its history now")

// ListChats asks the source for its chats (connectors.history_chats): one call, logged, never while another is
// in flight, and treated as the driver treats its own: the chat turn or request ending does not cancel it (only its
// own timeout does), and a timeout, a closed connection or a code it does not know stops the whole import (STOP, a
// push; the error is a *Halt) so that nothing, not even the next kb_history_plan, asks again until a person
// looked.
func (s *Driver) ListChats(ctx context.Context, data, source string) ([]history.HistoryChat, error) {
	d := s.newRun(data)
	d.source = source
	list, err := d.src.Archives(ctx)
	if err != nil {
		return nil, err
	}
	available := false
	for _, a := range list {
		available = available || a.ID == source && a.History
	}
	if !available {
		return nil, ErrUnavailable
	}
	key, err := logKey(data)
	if err != nil {
		return nil, err
	}
	d.key, d.zone = key, s.host.Location(ctx)
	d.calls.Lock()
	if err := ctx.Err(); err != nil {
		d.calls.Unlock()
		return nil, err
	}
	// Listing does not require an approved plan, but STOP may have arrived
	// during discovery or while another call held the lock.
	a, err := d.assets(ctx)
	if err != nil {
		d.calls.Unlock()
		return nil, err
	}
	if stop, stopped := readStop(a); stopped {
		d.calls.Unlock()
		return nil, HaltWhy(false, stop.historyReason)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.timeout)
	start := d.now()
	chats, err := d.src.Chats(cctx, source)
	took := d.now().Sub(start)
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	cancel()
	d.calls.Unlock()
	line := logLine{Method: "history_chats", MS: took.Milliseconds(), Result: ErrCode(err), N: len(chats)}
	d.log(line)
	line.At, line.Source = d.now().UTC(), source
	d.setStatus(source, func(st *sourceStatus) { st.LastCall = &line; st.Calls++ })
	limit := VerySlow
	if d.cfg != nil {
		if src, ok := d.cfg(ctx).Source(source); ok {
			limit = historyThreshold(src.VerySlowMS, limit)
		}
	}
	if took > limit {
		why := NewReason("very_slow", "method", "history_chats", "ms", strconv.FormatInt(took.Milliseconds(), 10), "limit",
			strconv.FormatInt(limit.Milliseconds(), 10), "minutes", "0")
		why.Code = "very_slow_list"
		d.log(logLine{Event: "slow", historyReason: why})
		d.setStatus(source, func(st *sourceStatus) {
			st.LastSlow = &statusEvent{At: d.now().UTC(), historyReason: why}
			st.RemoteLastSlow = st.LastSlow
		})
	}
	if err != nil {
		if o, code := Classify(err); o == historyStopIt {
			why := Call{method: "history_chats"}.stopWhy(code)
			d.stopAll(context.WithoutCancel(ctx), why)
			return nil, HaltWhy(true, why)
		}
		return nil, err
	}
	return chats, nil
}

// historyRefresh lays the source's list over p (ListChats), and takes the names it lists into the selection's
// per-item settings.
func (s *Driver) historyRefresh(ctx context.Context, data, source string, p Plan) error {
	chats, err := s.ListChats(ctx, data, source)
	if err != nil {
		return err
	}
	if err := p.Regenerate(chats, time.Now()); err != nil {
		return err
	}
	s.host.RefreshNames(ctx, source, chats)
	return nil
}

// historyResolve finds the plan's chat a kb_history_plan change names: by id, else by its exact name. A name two chats
// have, or one no chat has, is a message instead (with the ids to choose from, or names close to it).
func historyResolve(l Language, p Plan, name string) (*planChat, string) {
	if c := chatOf(p, name); c != nil {
		return c, ""
	}
	var same []planChat
	for _, c := range chatViews(p) {
		if c.Name == name {
			same = append(same, c)
		}
	}
	switch len(same) {
	case 1:
		return &same[0], ""
	case 0:
		var close []string
		low := strings.ToLower(strings.TrimSpace(name))
		for _, c := range chatViews(p) {
			if low != "" && c.Name != "" && strings.Contains(strings.ToLower(c.Name), low) && len(close) < historyCloseNames {
				close = append(close, c.Name+" ("+c.ID+")")
			}
		}
		if len(close) == 0 {
			return nil, l.T("assistant-kb_history.set_unknown", Args{"chat": name})
		}
		return nil, l.T("assistant-kb_history.set_unknown_close", Args{"chat": name, "candidates": strings.Join(close, ", ")})
	}
	ids := make([]string, len(same))
	for i, c := range same {
		ids[i] = c.ID
	}
	return nil, l.T("assistant-kb_history.set_ambiguous", Args{"chat": name, "count": len(same), "ids": strings.Join(ids, ", ")})
}

// historySetItems changes the selection's per-item settings of the plan's chats, and the source's back_days: all of
// them or, when one names no chat (or two) or is not valid, none. A change that reads more than the owner approved
// takes the approval back.
func (s *Driver) historySetItems(ctx context.Context, l Language, e Assets, src history.KBHistorySource, set []historySetArg,
	backRaw json.RawMessage) (string, error) {
	p, ok, err := e.LoadPlan(src.Name)
	if err != nil {
		return "", err
	}
	if !ok {
		return l.T("assistant-kb_history.no_plan", Args{"source": src.Name}), nil
	}
	var changes []history.KBHistoryItem
	for _, a := range set {
		c, msg := historyResolve(l, p, a.Chat)
		if msg != "" {
			return msg, nil
		}
		if !a.Reset && (a.Read == nil || !*a.Read && a.Store) {
			return l.T("assistant-kb_history.set_invalid", Args{"chat": a.Chat}), nil
		}
		changes = append(changes, history.KBHistoryItem{ID: history.KBSourceChatID(c.ID), Reset: a.Reset, Read: a.Read != nil && *a.Read, Store: a.Store, Days: a.Days})
	}
	backSet, back := false, (*int)(nil)
	if len(backRaw) > 0 {
		if err := json.Unmarshal(backRaw, &back); err != nil {
			return l.T("assistant-kb_history.back_days_invalid"), nil
		}
		backSet = true
	}
	err = s.host.EditHistory(ctx, src.Name, history.KBHistoryEdit{Items: changes, SetBackDays: backSet, BackDays: back})
	if errors.Is(err, history.ErrSelection) {
		return l.T("assistant-kb_history.set_refused", Args{"detail": err.Error()}), nil
	}
	if err != nil { // the stored document does not read (or write) now: nothing changed
		s.host.Logf("kb history: the selection was not changed: %v", err)
		return l.T("assistant-kb_history.selection_unavailable"), nil
	}
	out := []string{}
	if len(changes) > 0 {
		out = append(out, l.T("assistant-kb_history.set_done", Args{"count": len(changes)}))
	}
	if backSet {
		if back != nil {
			out = append(out, l.T("assistant-kb_history.plan_back_days", Args{"days": *back}))
		} else {
			out = append(out, l.T("assistant-kb_history.plan_back_rules"))
		}
	}
	// The engine reads the stored document: what it reads now decides whether the approval still holds.
	if n, err := s.reviewPlan(ctx, e, p, false); errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return l.T("assistant-kb_history.selection_unavailable"), nil
	} else if err != nil {
		return "", err
	} else if n > 0 {
		out = append(out, l.T("assistant-kb_history.set_revoked"))
	}
	return strings.Join(out, "\n"), nil
}

// Stop writes STOP: the import stops before its next call (the one in flight finishes).
func (s *Driver) historyStop(ctx context.Context, l Language, e Assets, words string) (string, error) {
	if st, stopped := readStop(e); stopped {
		return l.T("assistant-kb_history.stop_already", Args{"reason": historyReasonText(l, st.historyReason)}), nil
	}
	// The owner's words stay in STOP and the status, where the owner reads them; the log gets only that it was asked
	// (they may name a chat or a person).
	why := NewReason("asked")
	if text := textfmt.Clip(strings.TrimSpace(words), 200); text != "" {
		why.Text = text
	}
	now := time.Now().UTC()
	data := e.DataDir()
	if err := writeStop(e, stopRecord{At: now, historyReason: why, By: "tool"}); err != nil {
		return "", err
	}
	_ = appendLog(data, s.host.Location(ctx), logLine{At: now, Event: "stop", historyReason: why})
	if running := s.running.Load(); running != nil {
		changeStatus(data, *running, func(st *sourceStatus) { st.LastStop = &statusEvent{At: now, historyReason: why} })
	}
	return l.T("assistant-kb_history.stop_done"), nil
}

// historyResume approves the source's plan as the selection reads it now, removes STOP and, with slow, keeps the
// slowest pace for two hours. requeue (optional, for older callers) also puts every deferred conversation back into
// the active queue at its preserved cursor.
func (s *Driver) historyResume(ctx context.Context, l Language, e Assets, src history.KBHistorySource, slow bool, requeue ...bool) (string, error) {
	data := e.DataDir()
	p, ok, err := e.LoadPlan(src.Name)
	if err != nil {
		return "", err
	}
	if !ok || p.ChatCount() == 0 {
		return l.T("assistant-kb_history.resume_no_plan", Args{"source": src.Name}), nil
	}
	now := time.Now().UTC()
	sel, err := p.Approve(now)
	if errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return l.T("assistant-kb_history.selection_unavailable"), nil
	}
	if err != nil {
		return "", err
	}
	requeued := 0
	requeueRequested := len(requeue) > 0 && requeue[0]
	requeuePending := false
	if requeueRequested {
		// Never write chat state files while the driver holds its single-writer lock. A busy import consumes the
		// marker at its next safe requeue point; only a free lock lets this call requeue directly.
		lock, _, lerr := lockHistory(data, s.instance, now)
		switch {
		case errors.Is(lerr, errHistoryLocked), errors.Is(lerr, errHistoryLeased):
			requeuePending = true
			if err := updateStatus(data, src.Name, (*sourceStatus).requestRequeue); err != nil {
				return "", err
			}
		case lerr != nil:
			return "", lerr
		default:
			observed := readStatus(data)[src.Name]
			_ = lock.beat(now, src.Name)
			func() {
				defer lock.release()
				requeued, err = requeueDeferredChats(e, src.Name, p, sel, now, src.DeferChats...)
				if err == nil && observed.RequeueDeferred {
					err = updateStatus(data, src.Name, func(st *sourceStatus) { st.acknowledgeRequeue(observed) })
				}
			}()
			if err != nil {
				return "", err
			}
		}
	}
	if err := e.RemoveStop(); err != nil {
		return "", err
	}
	s.alerts.clear(data, src.Name)
	changeStatus(data, src.Name, func(st *sourceStatus) {
		// slow: the slowest pace for two hours from the first call (it may come later: a quiet period, a rest).
		st.SlowUntil, st.SlowPending = time.Time{}, slow
		if st.Pace != nil { // a person looked: the two hours of pausing count from now; rests asked for still hold
			st.Pace.PausedSince = time.Time{}
		}
		if st.LocalPace != nil {
			st.LocalPace.PausedSince = time.Time{}
		}
		if st.State == "stopped" || st.State == "not_approved" || st.State == "no_plan" || st.State == "plan_unreadable" || (requeued > 0 && st.State == "deferred") {
			st.State = "idle"
		}
	})
	_ = appendLog(data, s.host.Location(ctx), logLine{At: now, Source: src.Name, Event: "resume",
		historyReason: NewReason("resume", "pace", map[bool]string{true: "slow", false: "normal"}[slow],
			"requeued", strconv.Itoa(requeued))})
	s.host.Wake()
	key := "assistant-kb_history.resume_done"
	if slow {
		key = "assistant-kb_history.resume_done_slow"
	}
	out := l.T(key, Args{"source": src.Name})
	if requeued > 0 {
		out += "\n" + l.T("assistant-kb_history.resume_requeued", Args{"count": requeued})
	}
	if requeuePending {
		out += "\n" + l.T("assistant-kb_history.resume_requeue_pending")
	}
	if src.SearchIndexNeeded() && !e.Indexed() {
		out += "\n" + l.T("assistant-kb_history.needs_index")
	}
	return out, nil
}

// requeueDeferredChats returns deferred conversations of the approved plan to running with the read/write counters intact. Only a deferred state whose saved plan still covers what the
// selection reads now (and is not currently listed in defer_chats) is requeued; a widened selection already starts over on its own.
func requeueDeferredChats(e Assets, source string, p Plan, sel Rules, now time.Time, deferChats ...string) (int, error) {
	released, err := releaseDeferredChats(context.Background(), e, source, p, sel, now, normalizeChatList(deferChats))
	return len(released), err
}

func releaseDeferredChats(ctx context.Context, e Assets, source string, p Plan, sel Rules, now time.Time, deferChats []string) ([]historyWork, error) {
	var released []historyWork
	key, err := logKey(e.DataDir())
	if err != nil {
		return nil, err
	}
	d := &historyDriver{data: e.DataDir(), source: source, key: key}
	for _, r := range planReading(p, sel) {
		if err := ctx.Err(); err != nil {
			return released, err
		}
		if matchesChatList(deferChats, r.chat.ID) {
			continue
		}
		id := archiveID(r.chat.FiledAs, r.chat.ID)
		st, ok, err := e.HistoryState(id)
		if err != nil {
			return released, err
		}
		if !ok || st.State != history.HistoryDeferred || !Covers(st.Plan, r.need) {
			continue
		}
		if !d.matchesCheckpoint(st, r.chat) {
			return released, errCheckpointOwner
		}
		releaseDeferred(&st)
		st.Connector, st.SourceID = source, history.HistoryChatID(r.chat.ID)
		st.UpdatedAt = now
		if err := e.PutHistoryState(id, st); err != nil {
			return released, err
		}
		d.recordChatProgress(r.chat.FiledAs, r.chat.ID, st)
		released = append(released, queued(historyWork{chat: r.chat, id: id, need: r.need}, st, false))
	}
	return released, nil
}

func writeHistoryPace(b *strings.Builder, l Language, at func(time.Time) string, label string, pace *historyPaceState, slow *statusEvent) {
	if pace == nil && slow == nil {
		return
	}
	interval := l.T("assistant-kb_history.status_interval_unknown")
	if pace != nil && pace.Mult > 0 {
		interval = l.T("assistant-kb_history.status_interval", Args{"mult": strconv.FormatFloat(pace.Mult, 'g', 5, 64)})
	}
	last := l.T("assistant-kb_history.status_no_slow")
	if slow != nil {
		// A slow reason can include the multiplier at the time. Only show the current one.
		last = l.T("assistant-kb_history.status_slow_request", Args{
			"method": slow.Args["method"], "ms": slow.Args["ms"], "at": at(slow.At)})
	}
	b.WriteString(label + " " + interval + " " + last + "\n")
}

// historyStatusText is each configured source's state, progress, pace and last events.
func (s *Driver) historyStatusText(ctx context.Context, l Language, e Assets, cfg *history.KBHistory, only string, chats ...bool) string {
	data := e.DataDir()
	sel := e.Selection()
	switch {
	case cfg == nil:
		return l.T("assistant-kb_history.off")
	case len(cfg.Sources) == 0 && !cfg.On():
		return l.T("assistant-kb_history.off") + "\n" + l.T("assistant-kb_history.no_sources")
	case len(cfg.Sources) == 0:
		return l.T("assistant-kb_history.no_sources")
	}
	loc := s.host.Location(ctx)
	at := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04") }
	var b strings.Builder
	if !cfg.On() {
		b.WriteString(l.T("assistant-kb_history.off") + "\n")
	}
	if st, stopped := readStop(e); stopped {
		b.WriteString(l.T("assistant-kb_history.status_stop_file", Args{"reason": historyReasonText(l, st.historyReason), "at": at(st.At)}) + "\n")
	}
	if lease, ok := readLease(data); ok && lease.Instance != s.instance && time.Since(lease.Heartbeat) < LeaseStale {
		b.WriteString(l.T("assistant-kb_history.status_other_process", Args{"at": at(lease.Heartbeat)}) + "\n")
	}
	statuses := readStatus(data)
	speed := historySpeed(data, loc, time.Now())
	for _, src := range cfg.Sources {
		if only != "" && src.Name != only {
			continue
		}
		st := statuses[src.Name]
		d := &historyDriver{data: data}
		why, p := d.historyBlock(src, nil, e, sel)
		state := st.State
		switch why {
		case "needs_search_index", "no_plan", "not_approved", "plan_unreadable", "selection_unavailable":
			state = why
		case "widened": // reads more than approved: it waits for the owner (the next round takes the approval back)
			state = "not_approved"
		case "done", "error":
			state = why
		case "deferred":
			state = "deferred"
		}
		if state == "" {
			state = "idle"
		}
		b.WriteString("\n" + l.T("assistant-kb_history.status_header", Args{"source": src.Name,
			"state": l.T("assistant-kb_history.state_" + historyStateKey(state))}) + "\n")
		if why == "needs_search_index" {
			b.WriteString(l.T("assistant-kb_history.needs_index") + "\n")
		}
		if p != nil {
			if approved := p.ApprovedAt(); approved != nil && why != "widened" {
				b.WriteString(l.T("assistant-kb_history.plan_approved", Args{"at": at(*approved)}) + "\n")
			} else {
				b.WriteString(l.T("assistant-kb_history.plan_not_approved") + "\n")
			}
			b.WriteString(historyProgress(l, e, src.Name, p, sel) + "\n")
			for _, line := range historyChatStatusLines(l, e, p, sel, len(chats) > 0 && chats[0]) {
				b.WriteString(line + "\n")
			}
		}
		if sp := speed[src.Name]; sp.calls > 0 {
			b.WriteString(l.T("assistant-kb_history.status_speed", Args{"calls": sp.calls, "messages": sp.messages}) + "\n")
		}
		if !st.Until.IsZero() && (state == "resting" || state == "quiet" || state == "paused" || state == "retry_wait") {
			b.WriteString(l.T("assistant-kb_history.status_until", Args{"at": at(st.Until)}) + "\n")
		}
		switch {
		case st.SlowPending:
			b.WriteString(l.T("assistant-kb_history.status_slow_pending") + "\n")
		case st.SlowUntil.After(time.Now()):
			b.WriteString(l.T("assistant-kb_history.status_slow_until", Args{"at": at(st.SlowUntil)}) + "\n")
		}
		writeHistoryPace(&b, l, at, l.T("assistant-kb_history.status_remote"), st.Pace, st.RemoteLastSlow)
		writeHistoryPace(&b, l, at, l.T("assistant-kb_history.status_local"), st.LocalPace, st.LocalLastSlow)
		// Older snapshots have no track attribution. Never infer it from the current fill mode.
		var legacySlow *statusEvent
		if st.RemoteLastSlow == nil && st.LocalLastSlow == nil {
			legacySlow = st.LastSlow
		}
		for _, ev := range []struct {
			key string
			e   *statusEvent
		}{{"status_last_slow", legacySlow}, {"status_last_pause", st.LastPause}, {"status_last_stop", st.LastStop}} {
			if ev.e != nil {
				b.WriteString(l.T("assistant-kb_history."+ev.key, Args{"reason": historyReasonText(l, ev.e.historyReason), "at": at(ev.e.At)}) + "\n")
			}
		}
		if c := st.LastCall; c != nil {
			key := "assistant-kb_history.status_last_call"
			if c.Chat != "" {
				key = "assistant-kb_history.status_last_call_chat"
			}
			b.WriteString(l.T(key, Args{"method": c.Method, "result": c.Result, "ms": c.MS, "at": at(c.At), "chat": c.Chat}) + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func historyStateKey(state string) string {
	switch state {
	case "running", "retry_wait", "resting", "quiet", "paused", "stopped", "done", "idle", "unavailable", "needs_search_index", "no_plan",
		"not_approved", "plan_unreadable", "selection_unavailable", "deferred", "error", "unreadable", "pending":
		return state
	}
	return "idle"
}

// historyProgress counts the chats the selection reads by state, with what was read and written, and names a few in
// error.
func historyProgress(l Language, e Assets, source string, p Plan, sel Rules) string {
	var done, todo, paused, deferred, retrying, failed, unreadable, read, written, deferredPages int
	var errs []string
	for _, r := range planReading(p, sel) {
		c := r.chat
		hs, ok, _ := e.HistoryState(archiveID(c.FiledAs, c.ID))
		if ok {
			read += hs.Read
			written += hs.Written
			deferredPages += hs.Deferred
		}
		switch {
		case !ok || hs.Finished() && !Covers(hs.Plan, r.need):
			todo++
		case hs.State == history.HistoryDone:
			done++
		case hs.State == history.HistoryError:
			failed++
			if len(errs) < 5 {
				errs = append(errs, orText(c.Name, c.ID)+" ("+hs.LastError+")")
			}
		case hs.State == history.HistoryUnreadable:
			unreadable++
		case hs.State == history.HistoryDeferred && Covers(hs.Plan, r.need):
			deferred++
		case hs.State == history.HistoryRunning && hs.Retries > 0 && Covers(hs.Plan, r.need):
			retrying++
		case hs.State == history.HistoryPaused:
			paused++
		default:
			todo++
		}
	}
	out := l.T("assistant-kb_history.status_progress", Args{"done": done, "todo": todo, "paused": paused, "deferred": deferred,
		"retrying": retrying, "errors": failed, "unreadable": unreadable, "read": read, "written": written, "deferred_pages": deferredPages})
	if len(errs) > 0 {
		out += "\n" + l.T("assistant-kb_history.status_errors", Args{"chats": strings.Join(errs, ", ")})
	}
	return out
}

// historyStatusChatsMost is how many deferred conversations the status answer names unless chats:true asks for
// every conversation. The counts of all of them are always in status.json and in the summary.
const historyStatusChatsMost = 20

// historyChatStatusLines is the per-conversation reconciliation view. By default it names the deferred chats; all
// true lists every chat of the plan with its read, written and deferred counts.
func historyChatStatusLines(l Language, e Assets, p Plan, sel Rules, all bool) []string {
	var lines []string
	deferredTotal, listed := 0, 0
	for _, r := range planReading(p, sel) {
		c := r.chat
		hs, ok, _ := e.HistoryState(archiveID(c.FiledAs, c.ID))
		if !ok {
			hs.State = "pending"
		}
		isDeferred := hs.State == history.HistoryDeferred && Covers(hs.Plan, r.need)
		if !all && !isDeferred {
			continue
		}
		if !all {
			deferredTotal++
			if listed >= historyStatusChatsMost {
				continue
			}
		}
		state := hs.State
		if state == "" {
			state = "pending"
		}
		reason := hs.DeferredReason
		if reason == "" && hs.State == history.HistoryError {
			reason = hs.LastError
		}
		args := Args{"name": orText(c.Name, c.ID), "id": c.ID, "state": l.T("assistant-kb_history.state_" + historyStateKey(state)),
			"read": hs.Read, "written": hs.Written, "deferred": hs.Deferred, "reason": reason}
		key := "assistant-kb_history.status_chat_counts"
		if reason != "" {
			key = "assistant-kb_history.status_chat_counts_reason"
		}
		lines = append(lines, l.T(key, args))
		listed++
	}
	if !all && deferredTotal > listed {
		lines = append(lines, l.T("assistant-kb_history.status_chats_more",
			Args{"count": deferredTotal - listed}))
	}
	return lines
}

type historyRate struct{ calls, messages int }

// historySpeed is each source's calls and messages read over the last hour, from the logs.
func historySpeed(data string, loc *time.Location, now time.Time) map[string]historyRate {
	out := map[string]historyRate{}
	since := now.Add(-time.Hour)
	for _, day := range []time.Time{since, now} {
		f, err := os.Open(filepath.Join(Dir(data), "log-"+day.UTC().In(loc).Format("2006-01-02")+".jsonl"))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var line logLine
			if json.Unmarshal(sc.Bytes(), &line) != nil || line.Method == "" || line.At.Before(since) {
				continue
			}
			r := out[line.Source]
			r.calls++
			if line.Method == "history" {
				r.messages += line.N
			}
			out[line.Source] = r
		}
		f.Close()
		if since.In(loc).Format("2006-01-02") == now.In(loc).Format("2006-01-02") {
			break
		}
	}
	return out
}

// Chats are the source's chats for the selection page. The import's calls are paced: the list is not asked for
// between them, nor while it is stopped; then they are the chats its plan listed.
func (t *Driver) Chats(ctx context.Context, data, source string) ([]history.HistoryChat, time.Time, bool, error) {
	var chats []history.HistoryChat
	var listedAt time.Time
	cached := false
	a, err := t.host.Assets(ctx)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if _, stopped := a.ReadStop(); stopped || t.BusyElsewhere(data) {
		if p, ok, err := a.LoadPlan(source); err == nil && ok {
			for c := range p.Chats() {
				chats = append(chats, c)
			}
			listedAt = p.GeneratedAt()
		}
		cached = true
	} else {
		list, err := t.ListChats(ctx, data, source)
		if err != nil {
			return nil, time.Time{}, false, err
		}
		t.host.RefreshNames(ctx, source, list)
		chats = ListedChats(list)
		listedAt = time.Now()
	}
	return chats, listedAt, cached, nil
}

// Tools are the assistant's existing owner-facing commands.
func Tools() []string {
	return []string{"kb_history_plan", "kb_history_status", "kb_history_stop", "kb_history_resume"}
}

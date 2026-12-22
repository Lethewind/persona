package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	pageStep      = 50
	maxShown      = 250
	maxPages      = 6
	maxViewItems  = 280 // below wire.ItemsMost with room for headers and buttons
	maxTextItems  = 40
	convMessages  = 12
	convItemsMost = 120
	cardRecent    = 3
	runProbe      = 5 // latest runs read for the list: the newest ACTIVE agents only, never one per agent
)

// probeBudget bounds the parallel run reads of the list and the card.
var probeBudget = 4 * time.Second

// nowFunc is the clock the list groups by; tests replace it.
var nowFunc = time.Now

type pageState struct {
	Mode string `json:"m,omitempty"`
	ID   string `json:"i,omitempty"`
	Show int    `json:"n,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || (st.ID != "" && validID(st.ID) != nil) || st.Show < 0 || st.Show > maxShown || (st.Mode != "" && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" && st.ID == "" {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	switch r.Contribution {
	case "", pageUI:
	case cardUI:
		return a.card(ctx, r), nil
	default:
		return nil, ext.NoContribution(r.Contribution)
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	switch r.Action {
	case "refresh":
	case "more":
		st.Show = min(maxShown, max(st.Show, pageStep)+pageStep)
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.ID = "detail", r.Values["id"]
	case "back":
		st.Mode, st.ID = "", ""
	case "stop", "delete":
		if st.Mode != "detail" {
			return nil, errors.New("open an agent first")
		}
		raw, _ := json.Marshal(idArgs{ID: st.ID})
		if _, err := a.doAction(ctx, "ui-"+r.Action+":"+randomID(), "cursorcloud_"+r.Action, raw); err != nil {
			return nil, a.scrub(err)
		}
		if r.Action == "delete" {
			st.Mode, st.ID = "", ""
			v, err := a.page(ctx, r, st)
			return &wire.ActionResult{View: v, Toast: t.deleted}, err
		}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v, Toast: t.stopped}, err
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func notice(title, text string) *wire.View {
	return &wire.View{Title: title, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: clipText(text, wire.StringMost)}}}}}
}

// setupView is what the page and the card show before a key is saved: what to do, in steps, and where. The card keeps
// to the short version with the two links.
func setupView(t *texts, card bool) *wire.View {
	links := []wire.Component{
		{Type: wire.ComponentLink, Key: "dashboard", Title: t.openDashboard, URL: dashboardURL},
		{Type: wire.ComponentLink, Key: "docs", Title: t.openDocs, URL: docsURL},
	}
	head := wire.Component{Type: wire.ComponentEmpty, Key: "setup", Title: t.setupTitle, Detail: t.missingKey, Icon: "settings"}
	if card {
		return &wire.View{Title: t.title, Sections: []wire.Section{{Key: "setup", Items: append([]wire.Component{head}, links...)}}}
	}
	head.Detail = t.setupDetail
	steps := make([]wire.Component, 0, len(t.setupStep))
	for i, step := range t.setupStep {
		steps = append(steps, wire.Component{Type: wire.ComponentText, Key: fmt.Sprintf("step-%d", i+1), Text: step})
	}
	return &wire.View{Title: t.title, Sections: []wire.Section{
		{Key: "setup", Items: []wire.Component{head}},
		{Key: "steps", Title: t.setupSteps, Items: steps},
		{Key: "links", Items: links},
	}}
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _ := a.api()
	if c.err != nil {
		return notice(t.title, c.redact(c.err.Error())), nil
	}
	if c.key == "" {
		return setupView(t, false), nil
	}
	if st.Mode == "detail" {
		return a.detail(ctx, r, st)
	}
	if st.Show == 0 {
		st.Show = pageStep
	}
	agents, more, err := a.recent(ctx, c, st.Show)
	if err != nil {
		return nil, a.scrub(err)
	}
	return listView(t, st, agents, a.probeRuns(ctx, c, agents, runProbe), more, nowFunc()), nil
}

// recent reads up to n agents, newest first, following nextCursor; more reports whether Cursor has further pages.
func (a *app) recent(ctx context.Context, c *client, n int) ([]agent, bool, error) {
	var out []agent
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < maxPages && len(out) < n; page++ {
		res, err := c.list(ctx, min(100, n-len(out)), cursor, "")
		a.record(err)
		if err != nil {
			return nil, false, err
		}
		for _, ag := range res.Items {
			if ag.ID == "" || seen[ag.ID] || len(out) == n {
				continue
			}
			seen[ag.ID] = true
			out = append(out, ag)
		}
		next := res.NextCursor
		if next == "" || next == cursor || validCursor(next) != nil || len(res.Items) == 0 {
			return out, false, nil
		}
		cursor = next
	}
	return out, true, nil
}

// probeRuns reads the latest run of at most n of the newest ACTIVE agents, in parallel and within probeBudget, so a
// list of up to 250 agents costs at most n extra requests rather than one per agent. Failures only leave a row without
// its run status.
func (a *app) probeRuns(ctx context.Context, c *client, agents []agent, n int) map[string]run {
	type job struct{ id, runID string }
	var jobs []job
	for _, ag := range agents {
		if len(jobs) == n {
			break
		}
		if ag.Status == "ACTIVE" && validID(ag.ID) == nil && ag.LatestRunID != "" && validRunID(ag.LatestRunID) == nil {
			jobs = append(jobs, job{ag.ID, ag.LatestRunID})
		}
	}
	out := map[string]run{}
	if len(jobs) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.run(ctx, j.id, j.runID)
			if err != nil || r.Status == "" {
				return
			}
			mu.Lock()
			out[j.id] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func statusTone(group string) string {
	switch group {
	case "running":
		return wire.ToneCaution
	case "finished":
		return wire.TonePositive
	case "attention":
		return wire.ToneDanger
	}
	return wire.ToneNeutral
}

func agentName(t *texts, ag agent) string {
	if name := clipText(oneLine(ag.Name), 200); name != "" {
		return name
	}
	if ag.ID != "" {
		return clipText(ag.ID, 200)
	}
	return t.unnamed
}

// repoLabel shortens https://github.com/owner/repo to owner/repo.
func repoLabel(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		if p := strings.Trim(u.Path, "/"); p != "" {
			return strings.TrimSuffix(p, ".git")
		}
	}
	return raw
}

func parseTime(s string) time.Time {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return at
}

// shortTime renders an RFC 3339 time as 2006-01-02 15:04 UTC, or the raw (clipped) text when it does not parse.
func shortTime(s string) string {
	if at := parseTime(s); !at.IsZero() {
		return at.UTC().Format("2006-01-02 15:04") + " UTC"
	}
	return clipText(oneLine(s), 40)
}

func runBadge(status string) *wire.Badge {
	text := clipText(oneLine(status), 40)
	if text == "" {
		text = "UNKNOWN"
	}
	return &wire.Badge{Text: text, Tone: statusTone(runStatusGroup(status))}
}

// agentRow shows the latest run's status when it was probed, else the agent's lifecycle status.
func agentRow(t *texts, ag agent, r *run) wire.Component {
	var parts []string
	for _, repo := range ag.Repos[:min(len(ag.Repos), 1)] {
		parts = append(parts, repoLabel(repo.URL))
	}
	if ag.Env.Type != "" && ag.Env.Type != "cloud" {
		parts = append(parts, ag.Env.Type)
	}
	if ag.UpdatedAt != "" {
		parts = append(parts, t.updated+" "+shortTime(ag.UpdatedAt))
	}
	badge := &wire.Badge{Text: clipText(oneLine(ag.Status), 40), Tone: wire.ToneNeutral}
	if badge.Text == "" {
		badge.Text = "UNKNOWN"
	}
	if r != nil {
		badge = runBadge(r.Status)
	}
	return wire.Component{Type: wire.ComponentRow, Key: boundedKey("agent-", ag.ID), Title: agentName(t, ag),
		Subtitle: clipText(oneLine(strings.Join(parts, " · ")), 500),
		Badge:    badge,
		Action:   &wire.Action{ID: "detail", Values: map[string]string{"id": ag.ID}}}
}

// listView groups agents by lifecycle (ACTIVE / ARCHIVED) and, for active ones, by whether they changed in the last
// 24 hours; within a group Cursor's newest-first order is kept.
func listView(t *texts, st pageState, agents []agent, runs map[string]run, more bool, now time.Time) *wire.View {
	groups := map[string][]wire.Component{}
	for _, ag := range agents {
		if validID(ag.ID) != nil {
			continue
		}
		var r *run
		if v, ok := runs[ag.ID]; ok {
			r = &v
		}
		g := "other"
		switch ag.Status {
		case "ACTIVE":
			g = "earlier"
			if at := parseTime(ag.UpdatedAt); !at.IsZero() && now.Sub(at) < 24*time.Hour {
				g = "recent"
			}
		case "ARCHIVED":
			g = "archived"
		}
		groups[g] = append(groups[g], agentRow(t, ag, r))
	}
	v := &wire.View{Title: t.title, State: ext.EncodeState(st)}
	v.Sections = append(v.Sections, wire.Section{Key: "actions", Items: []wire.Component{{Type: wire.ComponentButton, Title: t.refresh, Action: &wire.Action{ID: "refresh"}}}})
	for _, g := range []struct{ key, title string }{{"recent", t.activeRecent}, {"earlier", t.activeEarlier}, {"archived", t.archived}, {"other", t.other}} {
		if rows := groups[g.key]; len(rows) > 0 {
			v.Sections = append(v.Sections, wire.Section{Key: g.key, Title: fmt.Sprintf("%s (%d)", g.title, len(rows)), Items: rows})
		}
	}
	if len(v.Sections) == 1 {
		v.Sections[0].Items = append(v.Sections[0].Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noAgents})
	}
	if more && st.Show < maxShown {
		last := &v.Sections[len(v.Sections)-1]
		last.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	return v
}

// detailData is what the detail view shows: the agent, its latest run and a bounded read of that run's stream.
type detailData struct {
	agent     agent
	run       *run
	runErr    error
	stream    *streamRead
	streamErr error
}

func (a *app) detail(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _ := a.api()
	ag, err := c.agent(ctx, st.ID)
	a.record(err)
	if err != nil {
		return nil, a.scrub(err)
	}
	d := detailData{agent: ag}
	if ag.LatestRunID != "" && validRunID(ag.LatestRunID) == nil {
		rn, err := c.run(ctx, st.ID, ag.LatestRunID)
		if err != nil {
			d.runErr = err
		} else {
			d.run = &rn
		}
		s, err := c.streamRun(ctx, st.ID, ag.LatestRunID, pageStream)
		if err != nil {
			d.streamErr = err
		} else {
			d.stream = &s
		}
	}
	return detailView(t, st, d), nil
}

func textItem(text string) wire.Component {
	return wire.Component{Type: wire.ComponentText, Text: clipText(oneLine(text), wire.StringMost)}
}

func yesNoText(t *texts, v *bool) string {
	switch {
	case v == nil:
		return t.notSet
	case *v:
		return t.yes
	}
	return t.no
}

func detailView(t *texts, st pageState, d detailData) *wire.View {
	ag := d.agent
	items := []wire.Component{textItem(t.status + ": " + ag.Status)}
	if ag.Env.Type != "" {
		env := ag.Env.Type
		if ag.Env.Name != "" {
			env += " (" + ag.Env.Name + ")"
		}
		items = append(items, textItem(t.env+": "+env))
	}
	for i, repo := range ag.Repos {
		if i == 5 {
			break
		}
		line := t.repository + ": " + repo.URL
		if repo.StartingRef != "" {
			line += " @ " + repo.StartingRef
		}
		items = append(items, textItem(line))
		if link := safeLink(repo.PRURL); link != "" {
			items = append(items, wire.Component{Type: wire.ComponentLink, Key: fmt.Sprintf("source-pr-%d", i), Title: t.sourcePR, URL: link})
		}
	}
	if ag.WorkOnCurrentBranch != nil || ag.AutoCreatePR != nil {
		items = append(items, textItem(t.workOnCurrent+": "+yesNoText(t, ag.WorkOnCurrentBranch)+" · "+t.autoPR+": "+yesNoText(t, ag.AutoCreatePR)))
	}
	if ag.CreatedAt != "" {
		c := textItem(t.created + ": " + shortTime(ag.CreatedAt))
		c.Style = wire.TextStyleSecondary
		items = append(items, c)
	}
	if link := safeLink(ag.URL); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Key: "cursor", Title: t.openCursor, URL: link})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.refresh, Action: &wire.Action{ID: "refresh"}})
	if d.run != nil && runActive(d.run.Status) {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.stop, Action: &wire.Action{ID: "stop", Confirm: t.stopConfirm}})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.delete, Action: &wire.Action{ID: "delete", Confirm: t.deleteConfirm}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: agentName(t, ag), State: ext.EncodeState(st), Sections: []wire.Section{{Key: "agent", Items: items}}}
	used := len(items)

	runItems := []wire.Component{}
	switch {
	case ag.LatestRunID == "":
		runItems = append(runItems, wire.Component{Type: wire.ComponentEmpty, Title: t.noRun})
	case d.run == nil:
		runItems = append(runItems, wire.Component{Type: wire.ComponentText, Text: t.runError, Style: wire.TextStyleSecondary})
	default:
		rn := d.run
		title := clipText(oneLine(rn.ID), 200)
		if title == "" {
			title = clipText(oneLine(ag.LatestRunID), 200)
		}
		runItems = append(runItems, wire.Component{Type: wire.ComponentRow, Key: "run", Title: title,
			Subtitle: clipText(oneLine(t.started+" "+shortTime(rn.CreatedAt)), 500),
			Badge:    runBadge(rn.Status)})
		if rn.DurationMs != nil {
			runItems = append(runItems, textItem(t.duration+": "+(time.Duration(*rn.DurationMs)*time.Millisecond).Round(time.Second).String()))
		}
		if rn.Git != nil {
			for i, br := range rn.Git.Branches {
				if i == 5 {
					break
				}
				line := t.branch + ": " + br.RepoURL
				if br.Branch != "" {
					line += " @ " + br.Branch
				}
				runItems = append(runItems, textItem(line))
				if link := safeLink(br.PRURL); link != "" {
					runItems = append(runItems, wire.Component{Type: wire.ComponentLink, Key: fmt.Sprintf("pr-%d", i), Title: t.openPR, URL: link})
				}
			}
		}
	}
	used += len(runItems)
	v.Sections = append(v.Sections, wire.Section{Key: "run", Title: t.latestRun, Items: runItems})

	result := ""
	if d.run != nil {
		result = d.run.Result
	}
	if result == "" && d.stream != nil {
		result = d.stream.Result
	}
	if strings.TrimSpace(result) != "" {
		s := capComponents(textComponents(result), maxTextItems)
		used += len(s)
		v.Sections = append(v.Sections, wire.Section{Key: "result", Title: t.result, Items: s})
	}

	if ag.LatestRunID == "" {
		return v
	}
	conv := wire.Section{Key: "conversation", Title: t.conversation}
	limit := min(convItemsMost, maxViewItems-used-1)
	switch {
	case d.streamErr != nil:
		conv.Items = []wire.Component{{Type: wire.ComponentText, Text: t.conversationError, Style: wire.TextStyleSecondary}}
	case d.stream == nil || len(d.stream.Messages) == 0:
		conv.Items = []wire.Component{{Type: wire.ComponentEmpty, Title: t.noMessage}}
	default:
		msgs := d.stream.Messages
		for _, m := range msgs[max(0, len(msgs)-convMessages):] {
			switch m.Kind {
			case "tool", "error":
				conv.Items = append(conv.Items, wire.Component{Type: wire.ComponentText, Text: clipText("· "+m.Text, wire.StringMost), Style: wire.TextStyleSecondary})
			default:
				conv.Items = append(conv.Items, wire.Component{Type: wire.ComponentText, Text: t.agent, Style: wire.TextStyleSecondary})
				conv.Items = append(conv.Items, capComponents(textComponents(clipText(m.Text, 6000)), 12)...)
			}
		}
		if len(conv.Items) > limit {
			conv.Items = conv.Items[len(conv.Items)-limit:]
		}
	}
	if d.stream != nil && !d.stream.Done && limit > 0 {
		note := t.streamPartial
		if runActive(d.stream.Status) || (d.run != nil && runActive(d.run.Status)) {
			note = t.streamLive
		}
		conv.Items = append(conv.Items, wire.Component{Type: wire.ComponentText, Text: note, Style: wire.TextStyleSecondary})
	}
	if len(conv.Items) > 0 && limit > 0 {
		v.Sections = append(v.Sections, conv)
	}
	return v
}

// card is the Overview card: lifecycle counts over the latest 100 agents and the newest few, the active ones with
// their latest run status (at most cardRecent extra requests).
func (a *app) card(ctx context.Context, r *ext.UIRequest) *wire.View {
	t := textsFor(r.Locale)
	c, _ := a.api()
	if c.err != nil {
		return notice(t.title, c.redact(c.err.Error()))
	}
	if c.key == "" {
		return setupView(t, true)
	}
	res, err := c.list(ctx, 100, "", "")
	a.record(err)
	if err != nil {
		return notice(t.title, clipText(c.redact(err.Error()), 500))
	}
	shown := res.Items[:min(len(res.Items), cardRecent)]
	runs := a.probeRuns(ctx, c, shown, cardRecent)
	counts := map[string]int{}
	for _, ag := range res.Items {
		counts[ag.Status]++
	}
	running := 0
	for _, rn := range runs {
		if runActive(rn.Status) {
			running++
		}
	}
	stats := []wire.Stat{
		{Label: t.activeStat, Value: fmt.Sprint(counts["ACTIVE"]), Tone: wire.TonePositive},
		{Label: t.runningStat, Value: fmt.Sprint(running), Tone: wire.ToneCaution},
		{Label: t.archivedStat, Value: fmt.Sprint(counts["ARCHIVED"]), Tone: wire.ToneNeutral},
	}
	if counts["ACTIVE"] == 0 {
		stats[0].Tone = wire.ToneNeutral
	}
	if running == 0 {
		stats[1].Tone = wire.ToneNeutral
	}
	items := []wire.Component{{Type: wire.ComponentStatGrid, Stats: stats}}
	if len(res.Items) == 0 {
		items = append(items, wire.Component{Type: wire.ComponentEmpty, Title: t.noAgents})
	}
	for _, ag := range shown {
		var rp *run
		if v, ok := runs[ag.ID]; ok {
			rp = &v
		}
		row := agentRow(t, ag, rp)
		row.Action = nil
		if link := safeLink(ag.URL); link != "" {
			row.Action = &wire.Action{ID: "open", Open: link}
		}
		items = append(items, row)
	}
	return &wire.View{Title: t.title, Sections: []wire.Section{{Title: fmt.Sprintf(t.latest, len(res.Items)), Items: items}}}
}

func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1900) + " […]"
	return items
}

// textComponents splits text into text components of at most wire.StringMost characters, skipping blank lines.
func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(strings.TrimRight(line, "\r"))
		if strings.TrimSpace(string(r)) == "" {
			continue
		}
		for len(r) > 0 {
			n := min(len(r), wire.StringMost)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
	}
	return out
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:16])
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

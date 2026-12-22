package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const maxPageTasks = 100

type pageState struct {
	View       string     `json:"v,omitempty"`
	ListID     string     `json:"l,omitempty"`
	Query      string     `json:"q,omitempty"`
	TaskID     string     `json:"t,omitempty"`
	Mode       string     `json:"m,omitempty"`
	ActionSeed string     `json:"s,omitempty"`
	Draft      createArgs `json:"d,omitempty"`
}

func (a *app) state(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || len([]rune(st.Query)) > 200 || len(st.TaskID) > 128 || len(st.ListID) > 128 || len(st.ActionSeed) > 128 {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := a.state(r)
	if err != nil {
		st = pageState{}
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	switch r.Action {
	case "refresh":
		a.mu.Lock()
		a.lists, a.listsAt = nil, time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		st.Mode = "list"
	case "oauth-setup-personal":
		st.Mode = "setup-personal"
	case "oauth-reauth":
		if _, err := a.client.auth.startOAuth(); err != nil {
			return nil, err
		}
		st.Mode = "reauth"
		a.notifyAuthAndPage()
	case "oauth-save-json":
		creds, err := parseGoogleClientJSON(r.Values["client_json"])
		if err != nil {
			return nil, err
		}
		if err := a.client.auth.savePersonalClientJSON(creds); err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.lists, a.listsAt = nil, time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		if !a.client.configured() {
			if _, err := a.client.auth.startOAuth(); err != nil {
				return nil, err
			}
		}
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{View: "all"})
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: t.personalSavedToast, View: v}, nil
	case "oauth-start":
		if _, err := a.client.auth.startOAuth(); err != nil {
			return nil, err
		}
		if a.client.configured() {
			st.Mode = "reauth"
		} else {
			st.Mode = ""
		}
		a.notifyAuthAndPage()
	case "oauth-finish":
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := a.client.auth.exchangeCode(ctx, r.Values["callback_input"]); err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.lists, a.listsAt = nil, time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		probeErr := a.client.probeTasksAPI(ctx)
		a.record(probeErr)
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{View: "all"})
		if err != nil {
			return nil, err
		}
		toast := t.connectedToast
		if errors.Is(probeErr, errServiceDisabled) {
			toast = t.connectedNeedEnableToast
		}
		return &wire.ActionResult{Toast: toast, View: v}, nil
	case "oauth-disconnect":
		if err := a.client.auth.disconnect(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.lists, a.listsAt = nil, time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{})
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: t.disconnectedToast, View: v}, nil
	case "view":
		st.View, st.Mode, st.TaskID = r.Values["view"], "list", ""
	case "select-list":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.ListID, st.View, st.Mode = r.Values["id"], "lists", "list"
	case "search":
		if len([]rune(r.Values["q"])) > 200 {
			return nil, errors.New("search query is too long")
		}
		st.View, st.Query, st.Mode = "search", r.Values["q"], "list"
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		if r.Values["list_id"] != "" {
			if err := validID(r.Values["list_id"]); err != nil {
				return nil, err
			}
			st.ListID = r.Values["list_id"]
		}
		st.TaskID, st.Mode, st.ActionSeed = r.Values["id"], "detail", randomID()
	case "back":
		st.Mode, st.TaskID = "list", ""
	case "create":
		st.Mode, st.ActionSeed = "create", randomID()
	case "submit-create":
		draft := createArgs{
			Title:      r.Values["title"],
			Notes:      r.Values["notes"],
			Due:        r.Values["due"],
			TaskListID: r.Values["tasklist_id"],
		}
		if _, _, err := draft.validate(a.defaultListID()); err != nil {
			return nil, err
		}
		st.Draft, st.Mode = draft, "review"
		if st.ActionSeed == "" {
			st.ActionSeed = randomID()
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit")
		}
	case "confirm-create":
		if st.ActionSeed == "" {
			return nil, errors.New("the create form expired; reopen it")
		}
		raw, _ := json.Marshal(st.Draft)
		res, err := a.doAction(ctx, "ui-create:"+st.ActionSeed, "gtasks_create", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: res["text"].(string), Pop: true}, nil
	case "complete", "reopen":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if st.ActionSeed == "" {
			return nil, errors.New("the task view expired; reopen it")
		}
		done := r.Action == "complete"
		raw, _ := json.Marshal(completeArgs{TaskID: st.TaskID, TaskListID: st.ListID, Completed: &done})
		res, err := a.doAction(ctx, "ui-"+r.Action+":"+st.ActionSeed, "gtasks_complete", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: res["text"].(string), Pop: true}, nil
	case "ask-delete":
		st.Mode = "confirm-delete"
	case "confirm-delete":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if st.ActionSeed == "" {
			return nil, errors.New("the task view expired; reopen it")
		}
		raw, _ := json.Marshal(deleteArgs{TaskID: st.TaskID, TaskListID: st.ListID})
		res, err := a.doAction(ctx, "ui-delete:"+st.ActionSeed, "gtasks_delete", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: res["text"].(string), Pop: true}, nil
	default:
		return nil, errors.New("unknown action")
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func (a *app) credModeBadgeText(t uiTexts) string {
	if a.client.auth.credentialMode() == credModePersonalJSON {
		return t.credModePersonal
	}
	return ""
}

func (a *app) personalSetupView(t uiTexts, st pageState, canGoBack bool) *wire.View {
	sections := []wire.Section{
		{
			Title: t.personalSetupTitle,
			Items: []wire.Component{
				{Type: wire.ComponentText, Text: t.personalSetupDesc},
				{Type: wire.ComponentLink, Title: t.personalStep1Link, URL: googlePersonalSetupURL},
				{Type: wire.ComponentText, Text: t.personalStep1Desc},
			},
		},
		{
			Items: []wire.Component{
				{Type: wire.ComponentField, Kind: "secret", Name: "client_json", Label: t.personalStep2Label, Placeholder: t.personalStep2Ph},
				{Type: wire.ComponentButton, Title: t.personalSaveBtn, Action: &wire.Action{ID: "oauth-save-json", Submit: true}},
			},
		},
	}
	if canGoBack {
		sections = append(sections, wire.Section{
			Items: []wire.Component{
				{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
			},
		})
	}
	sections = append(sections, wire.Section{
		Items: []wire.Component{{Type: wire.ComponentText, Text: t.dueDateOnlyNote}},
	})
	return &wire.View{Title: t.title, State: ext.EncodeState(st), Sections: sections}
}

func (a *app) oauthConnectView(t uiTexts, st pageState, canGoBack bool) *wire.View {
	authURL := a.client.auth.pendingAuthURL()
	headerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.connectDesc},
		{Type: wire.ComponentText, Text: t.enableAPIStepDesc},
		{Type: wire.ComponentLink, Title: t.enableTasksAPILink, URL: a.client.auth.tasksEnableURL(nil)},
		{Type: wire.ComponentRow, Title: "Redirect URI", Subtitle: a.client.auth.redirectURI()},
	}
	if badge := a.credModeBadgeText(t); badge != "" {
		headerItems = append(headerItems, wire.Component{Type: wire.ComponentRow, Title: t.credModeLabel, Subtitle: badge})
	}
	sections := []wire.Section{
		{
			Title: t.connectTitle,
			Items: headerItems,
		},
	}
	if authURL == "" {
		items := []wire.Component{
			{Type: wire.ComponentButton, Title: t.genAuthLink, Action: &wire.Action{ID: "oauth-start"}},
			{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		}
		if canGoBack {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		sections = append(sections, wire.Section{Items: items})
	} else {
		items := []wire.Component{
			{Type: wire.ComponentLink, Title: t.openAuthLink, URL: authURL},
			{Type: wire.ComponentText, Text: t.connectSteps},
			{Type: wire.ComponentField, Kind: "text", Name: "callback_input", Label: t.callbackLabel, Placeholder: t.callbackPlaceholder},
			{Type: wire.ComponentButton, Title: t.finishConnect, Action: &wire.Action{ID: "oauth-finish", Submit: true}},
			{Type: wire.ComponentButton, Title: t.regenAuthLink, Action: &wire.Action{ID: "oauth-start"}},
			{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		}
		if canGoBack {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		sections = append(sections, wire.Section{Items: items})
	}
	sections = append(sections, wire.Section{
		Items: []wire.Component{{Type: wire.ComponentText, Text: t.dueDateOnlyNote}},
	})
	return &wire.View{Title: t.title, State: ext.EncodeState(st), Sections: sections}
}

func (a *app) errorDiagnosticView(t uiTexts, st pageState, err error) *wire.View {
	title := t.errTitleUpstream
	advice := t.errAdviceUpstream
	enableURL := ""

	retryTitle := t.retryRefreshBtn
	switch {
	case errors.Is(err, errServiceDisabled):
		title = t.errTitleServiceDisabled
		advice = t.errAdviceServiceDisabled
		enableURL = a.client.auth.tasksEnableURL(err)
		retryTitle = t.enabledRetryBtn
	case errors.Is(err, errInsufficientScope):
		title = t.errTitleInsufficientScope
		advice = t.errAdviceInsufficientScope
	case errors.Is(err, errAuth):
		title = t.errTitleAuthExpired
		advice = t.errAdviceAuthExpired
	}

	diagItems := []wire.Component{
		{Type: wire.ComponentText, Text: advice},
		{Type: wire.ComponentRow, Title: t.errDetailLabel, Subtitle: clipText(err.Error(), 300)},
	}
	if enableURL != "" {
		diagItems = append(diagItems, wire.Component{
			Type:  wire.ComponentLink,
			Title: t.enableTasksAPILink,
			URL:   enableURL,
		})
	}

	actionItems := []wire.Component{
		{Type: wire.ComponentButton, Title: retryTitle, Action: &wire.Action{ID: "refresh"}},
		{Type: wire.ComponentButton, Title: t.reauthBtn, Action: &wire.Action{ID: "oauth-reauth"}},
		{Type: wire.ComponentButton, Title: t.replacePersonalBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		{Type: wire.ComponentButton, Title: t.disconnectOnlyBtn, Action: &wire.Action{ID: "oauth-disconnect", Confirm: t.disconnectConfirm}},
	}

	footerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
	}
	if badge := a.credModeBadgeText(t); badge != "" {
		footerItems = append(footerItems, wire.Component{
			Type:     wire.ComponentRow,
			Title:    t.credModeLabel,
			Subtitle: badge,
		})
	}

	return &wire.View{
		Title: t.title,
		State: ext.EncodeState(st),
		Sections: []wire.Section{
			{Title: title, Items: diagItems},
			{Items: actionItems},
			{Items: footerItems},
		},
	}
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	if st.Mode == "setup-personal" {
		return a.personalSetupView(t, st, a.client.auth.hasClientCredentials()), nil
	}
	if !a.client.auth.hasClientCredentials() {
		return a.personalSetupView(t, st, false), nil
	}
	if !a.client.configured() {
		return a.oauthConnectView(t, st, false), nil
	}
	if st.Mode == "reauth" {
		return a.oauthConnectView(t, st, true), nil
	}

	lists, err := a.cachedLists(ctx)
	if err != nil {
		return a.errorDiagnosticView(t, st, err), nil
	}
	listNames := map[string]string{}
	for _, l := range lists {
		listNames[l.ID] = l.Title
	}
	if st.ListID == "" {
		if len(lists) > 0 {
			st.ListID = lists[0].ID
		} else {
			st.ListID = a.defaultListID()
		}
	}

	switch st.Mode {
	case "create":
		return a.createView(t, st, lists), nil
	case "review":
		return a.reviewCreateView(t, st, listNames), nil
	case "detail", "confirm-delete":
		item, err := a.client.getTask(ctx, st.ListID, st.TaskID)
		a.record(err)
		if err != nil {
			return a.errorDiagnosticView(t, st, err), nil
		}
		return a.detailView(t, st, item, listNames), nil
	}

	switch st.View {
	case "all", "lists", "today", "overdue", "upcoming", "search":
	default:
		st.View = "all"
	}

	now, err := timeInZone(r.TZ)
	if err != nil {
		now = time.Now().UTC()
	}

	var allItems []task
	for _, l := range lists {
		part, err := a.client.listTasks(ctx, l.ID, false, 2)
		a.record(err)
		if err != nil {
			return a.errorDiagnosticView(t, st, err), nil
		}
		allItems = append(allItems, part...)
	}

	allCount := len(filterTasks(allItems, "all", "open", "", now))
	todayCount := len(filterTasks(allItems, "today", "open", "", now))
	overdueCount := len(filterTasks(allItems, "overdue", "open", "", now))
	upcomingCount := len(filterTasks(allItems, "upcoming", "open", "", now))

	items := allItems
	if st.View == "lists" {
		items = nil
		for _, item := range allItems {
			if item.TaskListID == st.ListID {
				items = append(items, item)
			}
		}
	}

	filterView := st.View
	if filterView == "lists" || filterView == "search" {
		filterView = "all"
	}
	query := ""
	if st.View == "search" {
		query = st.Query
	}
	filtered := filterTasks(items, filterView, "open", query, now)
	if len(filtered) > maxPageTasks {
		filtered = filtered[:maxPageTasks]
	}

	navLabel := func(label string, count int, active bool) string {
		s := label
		if count >= 0 {
			s = fmt.Sprintf("%s (%d)", label, count)
		}
		if active {
			s = "● " + s
		}
		return s
	}

	navItems := []wire.Component{
		{Type: wire.ComponentButton, Title: navLabel(t.all, allCount, st.View == "all"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "all"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.today, todayCount, st.View == "today"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "today"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.overdue, overdueCount, st.View == "overdue"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "overdue"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.upcoming, upcomingCount, st.View == "upcoming"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "upcoming"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.lists, -1, st.View == "lists"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "lists"}}},
		{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create"}},
	}

	sections := []wire.Section{
		{Items: navItems},
		{Items: []wire.Component{
			{Type: wire.ComponentField, Kind: "text", Name: "q", Label: t.search, Value: st.Query},
			{Type: wire.ComponentButton, Title: t.search, Action: &wire.Action{ID: "search", Submit: true}},
		}},
	}

	if st.View == "lists" && len(lists) > 0 {
		var listBtns []wire.Component
		for _, l := range lists {
			title := l.Title
			if l.ID == st.ListID {
				title = "● " + title
			}
			listBtns = append(listBtns, wire.Component{
				Type:   wire.ComponentButton,
				Title:  title,
				Action: &wire.Action{ID: "select-list", Values: map[string]string{"id": l.ID}},
			})
		}
		sections = append(sections, wire.Section{Title: t.lists, Items: listBtns})
	}

	var taskItems []wire.Component
	for _, item := range filtered {
		subParts := []string{}
		if name, ok := listNames[item.TaskListID]; ok && name != "" {
			subParts = append(subParts, name)
		}
		if d := dueDate(item.Due); d != "" {
			subParts = append(subParts, d)
		}
		taskItems = append(taskItems, wire.Component{
			Type:     wire.ComponentRow,
			Title:    clipText(item.Title, 160),
			Subtitle: strings.Join(subParts, " · "),
			Action: &wire.Action{
				ID:     "detail",
				Values: map[string]string{"id": item.ID, "list_id": item.TaskListID},
			},
		})
	}
	if len(taskItems) == 0 {
		taskItems = append(taskItems, wire.Component{Type: wire.ComponentEmpty, Title: t.emptyList})
	}
	sections = append(sections, wire.Section{Items: taskItems})

	footerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
	}
	if badge := a.credModeBadgeText(t); badge != "" {
		footerItems = append(footerItems, wire.Component{
			Type:     wire.ComponentRow,
			Title:    t.credModeLabel,
			Subtitle: badge,
		})
	}
	footerItems = append(footerItems,
		wire.Component{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		wire.Component{Type: wire.ComponentButton, Title: t.disconnectBtn, Action: &wire.Action{ID: "oauth-disconnect", Confirm: t.disconnectConfirm}},
	)
	sections = append(sections, wire.Section{Items: footerItems})

	return &wire.View{
		Title:    t.title,
		State:    ext.EncodeState(st),
		Sections: sections,
	}, nil
}

func (a *app) createView(t uiTexts, st pageState, lists []taskList) *wire.View {
	var choices []wire.Choice
	for _, l := range lists {
		choices = append(choices, wire.Choice{Value: l.ID, Title: l.Title})
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.taskTitle},
		{Type: wire.ComponentField, Kind: "text", Name: "notes", Label: t.notes},
		{Type: wire.ComponentField, Kind: "text", Name: "due", Label: t.due, Placeholder: "YYYY-MM-DD"},
	}
	if len(choices) > 0 {
		defVal := st.ListID
		if defVal == "" {
			defVal = choices[0].Value
		}
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "tasklist_id", Label: t.tasklist, Value: defVal, Choices: choices})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
		wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "submit-create", Submit: true}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	return &wire.View{Title: t.create, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) reviewCreateView(t uiTexts, st pageState, listNames map[string]string) *wire.View {
	listLabel := st.Draft.TaskListID
	if name, ok := listNames[listLabel]; ok && name != "" {
		listLabel = name
	}
	items := []wire.Component{
		{Type: wire.ComponentRow, Title: t.taskTitle, Subtitle: st.Draft.Title},
		{Type: wire.ComponentRow, Title: t.tasklist, Subtitle: listLabel},
	}
	if st.Draft.Due != "" {
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: t.due, Subtitle: st.Draft.Due})
	}
	if st.Draft.Notes != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(st.Draft.Notes, 1000)})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create"}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
	)
	return &wire.View{Title: t.review, State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) detailView(t uiTexts, st pageState, item task, listNames map[string]string) *wire.View {
	statusText := t.statusOpen
	if item.Status == "completed" {
		statusText = t.statusDone
	}
	listLabel := item.TaskListID
	if name, ok := listNames[item.TaskListID]; ok && name != "" {
		listLabel = name
	}
	items := []wire.Component{
		{Type: wire.ComponentRow, Title: item.Title, Subtitle: statusText + " · " + listLabel},
	}
	if d := dueDate(item.Due); d != "" {
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: t.due, Subtitle: d})
	}
	if strings.TrimSpace(item.Notes) != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(item.Notes, 2000)})
	}
	if item.Status == "completed" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.reopen, Action: &wire.Action{ID: "reopen"}})
	} else {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete"}})
	}
	if st.Mode == "confirm-delete" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirmDelete, Action: &wire.Action{ID: "confirm-delete"}})
	} else {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.del, Action: &wire.Action{ID: "ask-delete"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: clipText(item.Title, 40), State: ext.EncodeState(st), Sections: []wire.Section{{Items: items}}}
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

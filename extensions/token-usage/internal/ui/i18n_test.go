package ui

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func renderLocale(t *testing.T, a *App, locale, state string) *wire.View {
	t.Helper()
	v, err := a.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, State: state}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("view rejected for locale %q: %v", locale, err)
	}
	return v
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestEnglishLocaleOverviewDetailBudgetsAndCard(t *testing.T) {
	a := newApp(t, true)

	// Overview tab in English
	v := renderLocale(t, a, "en-US", "")
	if v.Title != "Token Usage" {
		t.Fatalf("overview title = %q, want %q", v.Title, "Token Usage")
	}
	if v.Tabs == nil || len(v.Tabs.Items) != 3 ||
		v.Tabs.Items[0].Title != "Overview" ||
		v.Tabs.Items[1].Title != "Details" ||
		v.Tabs.Items[2].Title != "Budgets" {
		t.Fatalf("unexpected English tabs: %+v", v.Tabs)
	}
	text := flatten(v)
	for _, want := range []string{"Today", "7 Days", "30 Days", "vs prior", "Daily", "By Model", "By Computer", "By Launcher", "Direct terminal", "Gateway Account Quotas"} {
		if !strings.Contains(text, want) {
			t.Errorf("English overview missing %q in:\n%s", want, text)
		}
	}

	// Overview tab in zh-Hans remains unchanged
	vZh := renderLocale(t, a, "zh-Hans", "")
	if vZh.Title != "Token 用量" || vZh.Tabs.Items[0].Title != "总览" || vZh.Tabs.Items[1].Title != "明细" || vZh.Tabs.Items[2].Title != "预算" {
		t.Fatalf("zh-Hans overview changed: title=%q tabs=%+v", vZh.Title, vZh.Tabs)
	}

	// Detail tab + CSV in English (no Han characters)
	vDetail := renderLocale(t, a, "en", `{"tab":"detail","csv":true}`)
	detailText := flatten(vDetail)
	for _, want := range []string{"Computer", "Model", "Launcher", "Apply filters", "CSV Text", "Date,Computer,Model,Launcher", "Hide CSV text"} {
		if !strings.Contains(detailText, want) {
			t.Errorf("English detail missing %q in:\n%s", want, detailText)
		}
	}
	if containsHan(detailText) {
		t.Errorf("English detail still contains Chinese characters:\n%s", detailText)
	}
	// Verify dropdown "All ..." choice titles and table column titles explicitly.
	var choiceTitles, colTitles []string
	for _, sec := range vDetail.Sections {
		for _, item := range sec.Items {
			for _, ch := range item.Choices {
				choiceTitles = append(choiceTitles, ch.Title)
			}
			for _, col := range item.Columns {
				colTitles = append(colTitles, col.Title)
			}
		}
	}
	joinedChoices := strings.Join(choiceTitles, "|")
	for _, want := range []string{"All computers", "All models", "All launchers"} {
		if !strings.Contains(joinedChoices, want) {
			t.Errorf("English detail choices missing %q in %q", want, joinedChoices)
		}
	}
	joinedCols := strings.Join(colTitles, "|")
	for _, want := range []string{"Date", "Total", "Input", "Output", "Cache Read", "Requests"} {
		if !strings.Contains(joinedCols, want) {
			t.Errorf("English detail columns missing %q in %q", want, joinedCols)
		}
	}

	// Budgets tab + actions in English (no Han characters)
	vBudget := renderLocale(t, a, "en", `{"tab":"budget"}`)
	budgetText := flatten(vBudget)
	for _, want := range []string{"Current Budgets", "Add or Update", "Daily · All models", "Delete All models", "Scope", "Limit (tokens)", "Save budget"} {
		if !strings.Contains(budgetText, want) {
			t.Errorf("English budget tab missing %q in:\n%s", want, budgetText)
		}
	}
	if containsHan(budgetText) {
		t.Errorf("English budget tab still contains Chinese characters:\n%s", budgetText)
	}

	// Budget set/delete toast and error in English
	res, err := a.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", Action: "budget-set", Values: map[string]string{"limit": "not-a-number"},
	}})
	if err != nil || res.Toast != "Limit must be a whole number" {
		t.Fatalf("English invalid limit toast = %q, err = %v", res.Toast, err)
	}
	res, err = a.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", Action: "budget-set", Values: map[string]string{"span": budget.Daily, "limit": "-5"},
	}})
	if err != nil || res.Toast != "Budget limit must be greater than 0" {
		t.Fatalf("English negative limit toast = %q, err = %v", res.Toast, err)
	}
	res, err = a.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", Action: "budget-set", Values: map[string]string{"span": budget.Weekly, "limit": "9000"},
	}})
	if err != nil || res.Toast != "Budget saved" {
		t.Fatalf("English save toast = %q, err = %v", res.Toast, err)
	}

	// Overview card in English & zh-Hans
	cardEn, err := a.Card(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(cardEn); err != nil {
		t.Fatalf("English card rejected: %v", err)
	}
	cardEnText := flatten(cardEn)
	if cardEn.Title != "Token Usage · Overview" || !strings.Contains(cardEnText, "Today") || !strings.Contains(cardEnText, "7-day avg") || !strings.Contains(cardEnText, "Top: ") {
		t.Fatalf("unexpected English card: title=%q text=%s", cardEn.Title, cardEnText)
	}
	if containsHan(cardEnText) {
		t.Errorf("English card contains Chinese characters:\n%s", cardEnText)
	}

	cardZh, err := a.Card(&ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	if cardZh.Title != "Token 用量 · 概况" || !strings.Contains(flatten(cardZh), "7 日均") {
		t.Fatalf("zh-Hans card changed: title=%q text=%s", cardZh.Title, flatten(cardZh))
	}
}

func TestEnglishLocalePullNoticeAndEmptyStates(t *testing.T) {
	// Unusable hub client -> English no-access pull notice with no Han characters
	a := New(store.Open(""), budget.Open(""), hub.New("", "", nil), fixedNow, func() *time.Location { return loc })
	v := renderLocale(t, a, "en", "")
	text := flatten(v)
	if !strings.Contains(text, "Unable to read usage right now") || !strings.Contains(text, "permission to read usage") {
		t.Fatalf("English pull notice missing expected text:\n%s", text)
	}
	if containsHan(text) {
		t.Errorf("English pull notice contains Chinese characters:\n%s", text)
	}
}

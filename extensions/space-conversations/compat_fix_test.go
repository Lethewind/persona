package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func overrideBudgets(t *testing.T, md, launchers, allMD, conv, sib, bg time.Duration) {
	t.Helper()
	prevMD, prevL, prevAll, prevConv, prevSib, prevBG := spaceMDWait, launchersWait, allSpaceMDBudget, conversationsWait, siblingWait, bgWarmWait
	spaceMDWait = md
	launchersWait = launchers
	allSpaceMDBudget = allMD
	conversationsWait = conv
	siblingWait = sib
	bgWarmWait = bg
	t.Cleanup(func() {
		spaceMDWait = prevMD
		launchersWait = prevL
		allSpaceMDBudget = prevAll
		conversationsWait = prevConv
		siblingWait = prevSib
		bgWarmWait = prevBG
	})
}

func TestSlowLaunchersAndSpaceMDDegradeWithoutBlockingAndWarmCache(t *testing.T) {
	overrideBudgets(t, 60*time.Millisecond, 60*time.Millisecond, 120*time.Millisecond, time.Second, 200*time.Millisecond, 2*time.Second)

	release := make(chan struct{})
	var (
		launcherHits atomic.Int32
		mdHits       atomic.Int32
		mdWarmed     = make(chan struct{}, 1)
		lWarmed      = make(chan struct{}, 1)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
		case "/api/v1/assistant/tracks/reading/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id":    "computer-example",
				"total":         1,
				"conversations": []map[string]any{chat("s-1", "书单", testNow)},
			})
		case "/api/v1/assistant/tracks/launchers":
			launcherHits.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "claude", Model: "claude-sonnet-4-6"},
				Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude Code"}},
			})
			select {
			case lWarmed <- struct{}{}:
			default:
			}
		case "/api/v1/assistant/tracks/reading/space-md":
			mdHits.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "# 阅读\n慢节点上的长期读书笔记。\n", Digest: "d-1"})
			select {
			case mdWarmed <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(release)
		}
	}
	t.Cleanup(releaseOnce)

	a := &App{client: NewClient(srv.URL, "test-token")}
	start := time.Now()
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "reading", UIVersion: 6}})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("render failed on slow launchers/space-md: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("degraded view invalid: %v", err)
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("render blocked for %v; expected fast degradation near 60ms", elapsed)
	}
	// Conversations must still render cleanly while launchers & SPACE.md degrade gracefully.
	if len(v.Sections) != 3 || len(v.Sections[1].Items) != 1 || v.Sections[1].Items[0].Title != "书单" {
		t.Fatalf("conversations missing on degraded render: %#v", v.Sections)
	}
	if !strings.Contains(v.Sections[2].Items[0].Subtitle, "SPACE.md 读取较慢") {
		t.Fatalf("expected timeout notice in SPACE.md row, got %q", v.Sections[2].Items[0].Subtitle)
	}

	// Unblock slow backend so background warm finishes and populates cache.
	releaseOnce()
	select {
	case <-lWarmed:
	case <-time.After(time.Second):
		t.Fatal("launchers background warm did not complete")
	}
	select {
	case <-mdWarmed:
	case <-time.After(time.Second):
		t.Fatal("space-md background warm did not complete")
	}

	// Wait briefly for cache stores to commit (deterministic poll, bounded).
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		v2, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "reading", UIVersion: 6}})
		if err != nil {
			t.Fatalf("warm render failed: %v", err)
		}
		if len(v2.Sections[0].Items) == 5 && v2.Sections[2].Items[0].Subtitle == "慢节点上的长期读书笔记。" {
			if launcherHits.Load() != 1 || mdHits.Load() != 1 {
				t.Fatalf("expected cache reuse without re-querying backend: launcherHits=%d mdHits=%d", launcherHits.Load(), mdHits.Load())
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background warm did not become visible in subsequent renders")
}

func TestAllOverviewBoundsSlowSpaceMDAcrossTwentySpaces(t *testing.T) {
	overrideBudgets(t, 80*time.Millisecond, 80*time.Millisecond, 120*time.Millisecond, time.Second, 200*time.Millisecond, 500*time.Millisecond)

	release := make(chan struct{})
	tracks := spacesNamed(20)
	for _, tr := range tracks {
		tr["description"] = "空间简介回退"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": tracks})
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{chat("s1", "对话", testNow)}})
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "late"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	a := &App{client: NewClient(srv.URL, "test-token")}
	start := time.Now()
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "all", UIVersion: 6}})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("all overview render failed: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("overview view invalid: %v", err)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("all overview with 20 slow SPACE.md calls took %v; expected bounded budget", elapsed)
	}
	if v.Sections[0].Items[0].Subtitle != "空间简介回退" {
		t.Fatalf("expected description fallback when SPACE.md times out, got %q", v.Sections[0].Items[0].Subtitle)
	}
}

func TestFilterModeSkipsSiblingConversationFetchesOnSpaceSwitch(t *testing.T) {
	var convCalls []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": spacesNamed(8)}) // >6 spaces => filter mode (no badges)
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			mu.Lock()
			convCalls = append(convCalls, r.URL.Path)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "笔记"})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "space-3", UIVersion: 6}})
	if err != nil {
		t.Fatalf("render space-3: %v", err)
	}
	if v.Filter == nil || v.Tabs != nil {
		t.Fatalf("expected filter switcher for 8 spaces, got tabs=%v filter=%v", v.Tabs, v.Filter)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(convCalls) != 1 || convCalls[0] != "/api/v1/assistant/tracks/space-3/conversations" {
		t.Fatalf("filter mode should only fetch selected space conversations, got %v", convCalls)
	}
}

func TestSaveUpdatesSpaceMDCacheImmediately(t *testing.T) {
	mdContent := "旧说明"
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
		case "/api/v1/assistant/tracks/reading/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/reading/space-md":
			mu.Lock()
			defer mu.Unlock()
			if r.Method == http.MethodPut {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				mdContent = body["content"]
				w.WriteHeader(http.StatusOK)
				return
			}
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: mdContent, Digest: "d1"})
		case "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	v1 := render(t, a, "space", "reading")
	if v1.Sections[2].Items[0].Subtitle != "旧说明" {
		t.Fatalf("initial subtitle = %q, want 旧说明", v1.Sections[2].Items[0].Subtitle)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "edit", State: "reading", Action: "save",
		Values: map[string]string{"slug": "reading", "content": "新说明", "digest": "d1"},
	}}); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	v2 := render(t, a, "space", "reading")
	if v2.Sections[2].Items[0].Subtitle != "新说明" {
		t.Fatalf("after save subtitle = %q, want 新说明", v2.Sections[2].Items[0].Subtitle)
	}
}

func TestStartExplicitlyNamesSpaceAndPreventsCrossSpaceDrift(t *testing.T) {
	archived := spaceTrack("old-space", "旧空间")
	archived["archived"] = true
	builtin := spaceTrack("health", "健康")
	builtin["builtin"] = true

	var startCalls []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
				spaceTrack("reading", "读书笔记"),
				spaceTrack("travel", "旅行计划"),
				archived,
				builtin,
			}})
		case strings.HasSuffix(r.URL.Path, "/conversations") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "正文"})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		case r.URL.Path == "/api/v1/assistant/conversations" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startCalls = append(startCalls, fmt.Sprint(body["space"]))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "s-new", "machine_id": "m1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. UI v4+ button and section title explicitly show the current space name and bind slug in Values.
	v4, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "reading", UIVersion: 6}})
	if err != nil {
		t.Fatalf("render v4: %v", err)
	}
	if v4.Sections[0].Title != "在「读书笔记」新对话" {
		t.Fatalf("section title = %q, want 在「读书笔记」新对话", v4.Sections[0].Title)
	}
	if !strings.Contains(v4.Sections[0].Items[0].Placeholder, "读书笔记") {
		t.Fatalf("prompt placeholder = %q, want space name", v4.Sections[0].Items[0].Placeholder)
	}
	btn4 := v4.Sections[0].Items[len(v4.Sections[0].Items)-1]
	if btn4.Title != "在「读书笔记」开始新对话" || btn4.Action.ID != "start" || btn4.Action.Values["slug"] != "reading" {
		t.Fatalf("v4 start button = %#v", btn4)
	}

	// 2. Pre-UI-4 button encodes slug in action ID (start:<slug>) so clients that drop action.values stay bound.
	v2, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "travel", UIVersion: 2}})
	if err != nil {
		t.Fatalf("render v2: %v", err)
	}
	checkVersioned(t, v2, 2)
	var btn2 wire.Component
	for _, s := range v2.Sections {
		if strings.Contains(s.Title, "旅行计划") {
			btn2 = s.Items[len(s.Items)-1]
		}
	}
	if btn2.Title != "在「旅行计划」开始新对话" || btn2.Action == nil || btn2.Action.ID != "start:travel" {
		t.Fatalf("v2 start button = %#v", btn2)
	}

	// 3. Cross-space drift (button slug != page state) must be refused without starting a conversation.
	driftRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "home",
		State:        "travel",
		Action:       "start",
		Values:       map[string]string{"slug": "reading", "prompt": "不要发错空间"},
	}})
	if err != nil || driftRes == nil || !strings.Contains(driftRes.Toast, "空间状态已变化") {
		t.Fatalf("drift start = %#v, %v; want refusal toast", driftRes, err)
	}

	// 4. Pre-UI-4 start:<slug> with mismatched state must also be refused.
	driftV2, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "home",
		State:        "travel",
		Action:       "start:reading",
		Values:       map[string]string{"prompt": "不要发错空间"},
	}})
	if err != nil || driftV2 == nil || !strings.Contains(driftV2.Toast, "空间状态已变化") {
		t.Fatalf("v2 drift start = %#v, %v; want refusal toast", driftV2, err)
	}

	// 5. Archived, missing, and builtin non-space targets must be refused without calling Hub Start.
	for _, bad := range []struct {
		slug, want string
	}{
		{"old-space", "已归档"},
		{"gone-space", "不存在"},
		{"health", "不存在"},
	} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "home",
			State:        bad.slug,
			Action:       "start",
			Values:       map[string]string{"slug": bad.slug, "prompt": "测试"},
		}})
		if err != nil || res == nil || !strings.Contains(res.Toast, bad.want) {
			t.Fatalf("start(%q) = %#v, %v; want toast containing %q", bad.slug, res, err, bad.want)
		}
	}

	mu.Lock()
	if len(startCalls) != 0 {
		t.Fatalf("refused starts must never call Hub Start, got %v", startCalls)
	}
	mu.Unlock()

	// 6. Valid pre-UI-4 start:<slug> succeeds and targets the explicit space.
	okV2, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "home",
		State:        "travel",
		Action:       "start:travel",
		Values:       map[string]string{"prompt": "整理机票"},
	}})
	if err != nil || okV2 == nil || okV2.View == nil || okV2.Toast != "已在「旅行计划」开始对话" {
		t.Fatalf("v2 valid start = %#v, %v", okV2, err)
	}
	mu.Lock()
	if len(startCalls) != 1 || startCalls[0] != "travel" {
		t.Fatalf("startCalls = %v, want [travel]", startCalls)
	}
	mu.Unlock()
}

func TestChatActionValidatesLinkParts(t *testing.T) {
	a := (&fakeHub{tracks: []map[string]any{spaceTrack("reading", "阅读")}}).start(t)
	for _, tc := range []struct {
		name   string
		values map[string]string
		state  string
		wantOK bool
	}{
		{"valid", map[string]string{"mid": "m1", "slug": "reading", "sid": "s1"}, "reading", true},
		{"missing mid", map[string]string{"slug": "reading", "sid": "s1"}, "reading", false},
		{"missing sid", map[string]string{"mid": "m1", "slug": "reading"}, "reading", false},
		{"missing slug", map[string]string{"mid": "m1", "sid": "s1"}, "all", false},
		{"health refused", map[string]string{"mid": "m1", "slug": "health", "sid": "s1"}, "health", false},
		{"slash in sid refused", map[string]string{"mid": "m1", "slug": "reading", "sid": "s1/bad"}, "reading", false},
		{"space in slug refused", map[string]string{"mid": "m1", "slug": "read ing", "sid": "s1"}, "read ing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Action: "chat", State: tc.state, Values: tc.values,
			}})
			if err != nil || res == nil {
				t.Fatalf("chat(%s) = %#v, %v", tc.name, res, err)
			}
			if tc.wantOK && res.OpenURL != "persona://tracks/m1/reading/s1" {
				t.Fatalf("OpenURL = %q, want persona://tracks/m1/reading/s1", res.OpenURL)
			}
			if !tc.wantOK && (res.OpenURL != "" || res.Toast == "") {
				t.Fatalf("invalid chat(%s) should return notice without OpenURL, got %#v", tc.name, res)
			}
		})
	}
}

func TestConcurrentRendersAndActionsRaceFree(t *testing.T) {
	overrideBudgets(t, 100*time.Millisecond, 100*time.Millisecond, 150*time.Millisecond, time.Second, 200*time.Millisecond, time.Second)

	a := (&fakeHub{
		tracks: spacesNamed(4),
		chats: map[string][]map[string]any{
			"space-0": {chat("s0", "零", testNow)},
			"space-1": {chat("s1", "一", testNow)},
		},
		md: map[string]string{
			"space-0": "# 空间 0\n内容 0",
			"space-1": "# 空间 1\n内容 1",
		},
		launchers: &TrackLaunchers{
			Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
		},
	}).start(t)

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slug := fmt.Sprintf("space-%d", i%4)
			if i%3 == 0 {
				if _, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: slug, UIVersion: 6}}); err != nil {
					errs <- err
				}
				return
			}
			if i%3 == 1 {
				if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "home", State: "all", Action: "pick", Values: map[string]string{"space": slug}, UIVersion: 6,
				}}); err != nil {
					errs <- err
				}
				return
			}
			if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "home", State: slug, Action: "start", Values: map[string]string{"slug": slug, "prompt": "并发消息"}, UIVersion: 6,
			}}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent op failed: %v", err)
	}
}

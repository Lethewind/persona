package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func actionResult(t *testing.T, h *exttest.Host, nav wire.UIParams, view wire.View, actionID string, values map[string]string) wire.ActionResult {
	t.Helper()
	var res wire.ActionResult
	nav.Action, nav.State, nav.Values = actionID, view.State, values
	if err := h.Call("ui.action", nav, &res); err != nil {
		t.Fatalf("ui.action(%s): %v", actionID, err)
	}
	return res
}

func TestFormatBytesAndCacheUsageRatio(t *testing.T) {
	byteCases := []struct {
		in   int64
		want string
	}{
		{-10, "0 B"},
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1 KiB"},
		{12595, "12.3 KiB"},
		{48 << 10, "48 KiB"},
		{1048552, "1 MiB"},
		{13002342, "12.4 MiB"},
		{32 << 20, "32 MiB"},
		{256 << 20, "256 MiB"},
		{1 << 30, "1 GiB"},
		{2048 << 20, "2 GiB"},
	}
	for _, tc := range byteCases {
		if got := formatBytes(tc.in); got != tc.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}

	ratioCases := []struct {
		used, limit int64
		wantPct     string
		wantMin     float64
		wantMax     float64
	}{
		{0, 256 << 20, "0%", 0, 0},
		{4 << 10, 256 << 20, "<1%", 0, 0.01},
		{13002342, 256 << 20, "5%", 0.04, 0.06},
		{256 << 20, 256 << 20, "100%", 1, 1},
		{300 << 20, 256 << 20, "117%", 1, 1},
	}
	for _, tc := range ratioCases {
		ratio, pct := cacheUsageRatio(tc.used, tc.limit)
		if pct != tc.wantPct || ratio < tc.wantMin || ratio > tc.wantMax {
			t.Errorf("cacheUsageRatio(%d, %d) = (%v, %q), want ratio in [%v,%v] and pct %q",
				tc.used, tc.limit, ratio, pct, tc.wantMin, tc.wantMax, tc.wantPct)
		}
	}
}

func TestStorageViewBilingualBreakdownAndClearFlow(t *testing.T) {
	cases := []struct {
		locale          string
		title           string
		totalLabel      string
		essentialLabel  string
		cacheUsedLabel  string
		cacheLimitLabel string
		clearLabel      string
		adjustLabel     string
		backLabel       string
		clearedNotice   string
		essentialTitles []string
		cacheTitles     []string
		entrySuffix     string
		fileSuffix      string
	}{
		{
			locale:          "en-US",
			title:           "Storage & cache",
			totalLabel:      "Total local data",
			essentialLabel:  "Essential data",
			cacheUsedLabel:  "Cache used",
			cacheLimitLabel: "Cache limit",
			clearLabel:      "Clear cache",
			adjustLabel:     "Adjust cache limit",
			backLabel:       "Back",
			clearedNotice:   "Rebuildable cache cleared. Essential data was kept.",
			essentialTitles: []string{
				"Game statuses, ratings & notes",
				"Wishlist price targets",
				"Inbox alert state",
				"Price & playtime history",
				"Saved game topics",
				"Game collections", "Player preferences", "Living guides & Wiki", "Collaboration references",
			},
			cacheTitles: []string{
				"Covers & avatars",
				"Official cover path index",
				"Account, library & recent games",
				"Wishlist & prices",
				"Achievements & official updates",
				"Public Store browse & search",
				"Friends Radar",
			},
			entrySuffix: "1 entry",
			fileSuffix:  "1 file",
		},
		{
			locale:          "zh-Hans-CN",
			title:           "存储与缓存",
			totalLabel:      "总本地占用",
			essentialLabel:  "必要数据",
			cacheUsedLabel:  "缓存已用",
			cacheLimitLabel: "缓存上限",
			clearLabel:      "清理缓存",
			adjustLabel:     "调整缓存上限",
			backLabel:       "返回",
			clearedNotice:   "已清理可重建缓存，必要数据已完整保留。",
			essentialTitles: []string{
				"游戏状态、评分与备注",
				"愿望单目标价",
				"收件箱提醒状态",
				"价格与游玩历史",
				"游戏专题",
				"游戏清单", "玩家偏好", "活攻略与 Wiki", "协作引用",
			},
			cacheTitles: []string{
				"封面与头像图片",
				"官方封面路径索引",
				"账号、游戏库与最近游玩",
				"愿望单与价格快照",
				"成就与官方更新",
				"公开商店浏览与搜索",
				"好友开黑雷达",
			},
			entrySuffix: "1 条",
			fileSuffix:  "1 个文件",
		},
	}

	for _, tc := range cases {
		t.Run(tc.locale, func(t *testing.T) {
			f := newFakeSteam(t, 10*time.Second)
			dir := t.TempDir()
			now, _ := syntheticClock()
			a := &app{}
			cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US","cache_max_mb":256}`, fixtureID)
			h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

			// Populate essential data files.
			for _, err := range []error{
				a.backlog.Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying, Rating: 5, Note: "Keep forever"}),
				a.stores.targets.Set(fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 999, UpdatedAt: now()}),
				a.stores.cursors.MarkSent(fixtureID, wishlistPriceKind, "ev-1", EventCursor{Window: "w-1", SentAt: now()}),
				a.stores.prices.Observe(fixtureID, "US", now(), map[uint32]PriceQuote{
					firstApp: {Currency: "USD", Final: 1499, DiscountPercent: 25},
				}),
				func() error {
					name := "Fixture Quest"
					_, err := a.stores.topics.Upsert(GameTopicUpdate{AppID: firstApp, GameName: &name}, now())
					return err
				}(),
			} {
				if err != nil {
					t.Fatal(err)
				}
			}

			owner, target := collectionRef(t, fixtureID, "keep")
			store := newCollectionStore(dir)
			createCollection(t, store, target)
			createGuideFixture(t, NewGuideStore(dir), owner)
			_, _, err := store.applyGlobal(owner, target, workspace.Edit[collection.RuleChange]{RequestID: "like", Operation: collection.RuleChange{Rule: collection.Like, Tag: "RPG"}}, collectionOwner)
			requireStoreOK(t, err)
			intent, err := a.refs.issue(target, "summary", now())
			requireStoreOK(t, err)
			_, err = workspaceRPC(t, a, "actions.describe", wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, RequestID: "pending", BaseRevision: 1, ApprovalSummary: "Add a game",
				Operations: []wire.WorkspaceChange{{Op: "add_entry", EntryID: "game_42", Text: "Local co-op"}}})
			requireStoreOK(t, err)

			epoch := a.cache.disk.Generation()
			a.cache.disk.Write("profile.json", epoch, bytes.Repeat([]byte("a"), 2048))
			a.cache.disk.Write("wishlist.json", epoch, bytes.Repeat([]byte("w"), 3072))
			a.cache.disk.Write(cache.KeyedName("news", "k1"), epoch, bytes.Repeat([]byte("n"), 1536))
			a.cache.disk.Write(cache.KeyedName("store_highlights", "US/english"), epoch, bytes.Repeat([]byte("s"), 4096))
			a.cache.disk.Write(imageCacheDir+"/cover1", epoch, bytes.Repeat([]byte("i"), 8192))
			a.cache.disk.Write(artworkFile, epoch, []byte(`[{"app_id":100}]`))

			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			library := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
			if hasActionButton(overview, storageAction) || !hasActionButton(library, storageAction) {
				t.Fatalf("expected %s only in Library management", storageAction)
			}

			essentialBefore := map[string][]byte{}
			for _, name := range []string{"backlog.json", "wishlist-targets.json", "events.json", "prices.json", topicSnapshotName + ".json", "collections.json", "preferences.json", "guides-v2.json", "workspace-refs.json", "workspace-proposals.json"} {
				raw, err := os.ReadFile(filepath.Join(dir, storeDirectory, name))
				if err != nil {
					t.Fatalf("read essential file %s: %v", name, err)
				}
				essentialBefore[name] = raw
			}

			// Snapshot request counts before opening Storage & cache (must be 100% local).
			playerHits := f.hit(playerPath)
			ownedHits := f.hit(ownedPath)
			wishHits := f.hit(wishlistPath)

			storageView := act(t, h, nav, library, storageAction, nil)
			checkPublicStoreView(t, storageView)
			assertNoFields(t, storageView)
			assertNoPlayIconInView(t, "storage-view-"+tc.locale, &storageView)

			if f.hit(playerPath) != playerHits || f.hit(ownedPath) != ownedHits || f.hit(wishlistPath) != wishHits {
				t.Fatal("opening Storage & cache triggered unexpected Steam network requests")
			}

			if storageView.Title != tc.title {
				t.Fatalf("storage view title = %q, want %q", storageView.Title, tc.title)
			}
			if len(storageView.Sections) != 3 {
				t.Fatalf("storage view sections = %d, want 3 (summary + essential + cache)", len(storageView.Sections))
			}

			stats := a.storageBreakdown()
			wantTotal := formatBytes(stats.TotalBytes)
			wantEssential := formatBytes(stats.EssentialBytes)
			wantCache := formatBytes(stats.CacheBytes)
			wantLimit := formatBytes(stats.CacheLimitBytes)
			if wantLimit != "256 MiB" {
				t.Fatalf("cache limit formatted = %q, want 256 MiB", wantLimit)
			}

			// Verify summary metrics & action buttons.
			if storageView.Sections[0].Items[0].Title != tc.title {
				t.Fatalf("header title = %q, want %q", storageView.Sections[0].Items[0].Title, tc.title)
			}
			rawBefore, _ := json.Marshal(storageView)
			contains(t, string(rawBefore),
				tc.totalLabel, tc.essentialLabel, tc.cacheUsedLabel, tc.cacheLimitLabel,
				tc.clearLabel, tc.adjustLabel, tc.backLabel,
				wantTotal, wantEssential, wantCache, wantLimit,
			)
			if !hasActionButton(storageView, clearCacheAction) || !hasActionButton(storageView, openSettingsAction) || !hasActionButton(storageView, "back") {
				t.Fatal("storage view missing Clear cache, Adjust cache limit, or Back button")
			}

			essItems := storageView.Sections[1].Items
			if len(essItems) != len(tc.essentialTitles) {
				t.Fatalf("essential section rows = %d, want %d", len(essItems), len(tc.essentialTitles))
			}
			for i, wantTitle := range tc.essentialTitles {
				if essItems[i].Title != wantTitle {
					t.Errorf("essential[%d].Title = %q, want %q", i, essItems[i].Title, wantTitle)
				}
				if essItems[i].Value == "0 B" {
					t.Errorf("essential[%d] (%s) unexpectedly reported 0 B", i, wantTitle)
				}
			}
			contains(t, essItems[0].Value, tc.entrySuffix)
			contains(t, essItems[1].Value, tc.entrySuffix)

			// Verify deterministic Rebuildable Cache rows (all 7 groups).
			cacheItems := storageView.Sections[2].Items
			if len(cacheItems) != 7 {
				t.Fatalf("cache section rows = %d, want 7", len(cacheItems))
			}
			for i, wantTitle := range tc.cacheTitles {
				if cacheItems[i].Title != wantTitle {
					t.Errorf("cache[%d].Title = %q, want %q", i, cacheItems[i].Title, wantTitle)
				}
			}
			// Artwork index uses entry count; friends_radar is empty ("0 B"); images uses file count.
			contains(t, cacheItems[0].Value, tc.fileSuffix)
			contains(t, cacheItems[1].Value, tc.entrySuffix)
			if cacheItems[6].Value != "0 B" {
				t.Errorf("empty friends_radar row value = %q, want 0 B", cacheItems[6].Value)
			}

			// Adjust cache limit opens native Steam extension settings URL.
			settingsRes := actionResult(t, h, nav, storageView, openSettingsAction, nil)
			if settingsRes.OpenURL != steamSettingsURL {
				t.Fatalf("openSettingsAction OpenURL = %q, want %q", settingsRes.OpenURL, steamSettingsURL)
			}

			// Clear cache zeroes only rebuildable cache, stays on storage view, shows confirmation feedback, and preserves essential data.
			clearRes := actionResult(t, h, nav, storageView, clearCacheAction, nil)
			if clearRes.Toast != tc.clearedNotice {
				t.Fatalf("clear cache toast = %q, want %q", clearRes.Toast, tc.clearedNotice)
			}
			if clearRes.View == nil {
				t.Fatal("clear cache returned nil view")
			}
			clearedView := *clearRes.View
			checkPublicStoreView(t, clearedView)
			assertNoPlayIconInView(t, "storage-cleared-"+tc.locale, &clearedView)
			if clearedView.Title != tc.title {
				t.Fatalf("after clear, view title = %q, want %q (stay on storage view)", clearedView.Title, tc.title)
			}
			if clearedView.Sections[0].Footer != tc.clearedNotice {
				t.Fatalf("after clear, summary footer = %q, want %q", clearedView.Sections[0].Footer, tc.clearedNotice)
			}

			afterStats := a.storageBreakdown()
			if afterStats.CacheBytes != 0 {
				t.Fatalf("CacheBytes after clear = %d, want 0", afterStats.CacheBytes)
			}
			if afterStats.EssentialBytes != stats.EssentialBytes {
				t.Fatalf("EssentialBytes changed after clear: got %d, want %d", afterStats.EssentialBytes, stats.EssentialBytes)
			}
			for i, row := range clearedView.Sections[2].Items {
				if row.Value != "0 B" {
					t.Errorf("cache row[%d] (%s) after clear = %q, want 0 B", i, row.Title, row.Value)
				}
			}
			rawAfter, _ := json.Marshal(clearedView)
			contains(t, string(rawAfter), "0 B / 256 MiB (0%)", wantEssential, tc.clearedNotice)

			// Verify essential files on disk are byte-for-byte untouched.
			for name, wantRaw := range essentialBefore {
				gotRaw, err := os.ReadFile(filepath.Join(dir, storeDirectory, name))
				if err != nil || !bytes.Equal(gotRaw, wantRaw) {
					t.Fatalf("essential file %s changed after clearCache: err=%v", name, err)
				}
			}

			// Back returns to Library management.
			backView := act(t, h, nav, clearedView, "back", nil)
			checkPublicStoreView(t, backView)
			if backView.Title != "Steam" || !hasActionButton(backView, storageAction) {
				t.Fatalf("back from storage did not return to Library: title=%q", backView.Title)
			}
		})
	}
}

func TestStorageViewEntriesOnPublicAndUnconfiguredViews(t *testing.T) {
	t.Run("public no-key mode", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		a := &app{}
		h := startPublicSteamHost(t, f, a, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
		if err := a.stores.targets.Set(fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 500, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}

		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
		pubHome := viewAnswer(t, h, nav)
		library := act(t, h, nav, pubHome, tabAction, map[string]string{tabField: tabLibrary})
		if hasActionButton(pubHome, storageAction) || !hasActionButton(library, storageAction) {
			t.Fatal("expected public storage only in Library management")
		}

		storageView := act(t, h, nav, library, storageAction, nil)
		checkPublicStoreView(t, storageView)
		assertNoPlayIconInView(t, "public-storage", &storageView)
		if storageView.Title != "Storage & cache" {
			t.Fatalf("storage view title = %q, want Storage & cache", storageView.Title)
		}

		beforeEssential := a.storageBreakdown().EssentialBytes
		clearRes := actionResult(t, h, nav, storageView, clearCacheAction, nil)
		if clearRes.View == nil || a.storageBreakdown().CacheBytes != 0 || a.storageBreakdown().EssentialBytes != beforeEssential {
			t.Fatalf("public mode clear-cache failed to preserve essential data or clear cache: %+v", a.storageBreakdown())
		}

		returned := act(t, h, nav, *clearRes.View, "back", nil)
		checkPublicStoreView(t, returned)
		if returned.Tabs == nil || returned.Tabs.Value != tabLibrary || !hasActionButton(returned, storageAction) {
			t.Fatalf("back from public storage did not return to Library: sections=%d tabs=%+v", len(returned.Sections), returned.Tabs)
		}
	})

	t.Run("unconfigured public Store mode", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		a := &app{}
		h := startPublicSteamHost(t, f, a, dir, `{}`)
		if err := a.stores.targets.Set(publicTargetScope, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 499, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}

		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans-CN"}
		storeHome := viewAnswer(t, h, nav)
		library := act(t, h, nav, storeHome, tabAction, map[string]string{tabField: tabLibrary})
		if hasActionButton(storeHome, storageAction) || !hasActionButton(library, storageAction) {
			t.Fatal("expected unconfigured storage only in Library management")
		}
		if a.storageBreakdown().Cache[publicCacheGroup].Bytes <= 0 {
			t.Fatal("expected public Store highlights cache to be populated")
		}

		featuredHits := f.hit(featuredCategoriesPath)
		storageView := act(t, h, nav, library, storageAction, nil)
		checkPublicStoreView(t, storageView)
		assertNoPlayIconInView(t, "unconfigured-storage", &storageView)
		if f.hit(featuredCategoriesPath) != featuredHits {
			t.Fatal("opening storage view from public Store mode triggered network fetch")
		}
		if storageView.Title != "存储与缓存" {
			t.Fatalf("storage view title = %q, want 存储与缓存", storageView.Title)
		}

		beforeEssential := a.storageBreakdown().EssentialBytes
		clearRes := actionResult(t, h, nav, storageView, clearCacheAction, nil)
		if clearRes.View == nil || a.storageBreakdown().CacheBytes != 0 || a.storageBreakdown().EssentialBytes != beforeEssential {
			t.Fatalf("unconfigured mode clear-cache failed: %+v", a.storageBreakdown())
		}

		returned := act(t, h, nav, *clearRes.View, "back", nil)
		checkPublicStoreView(t, returned)
		if returned.Tabs == nil || returned.Tabs.Value != tabLibrary || !hasActionButton(returned, storageAction) {
			t.Fatalf("back from unconfigured storage did not return to Library: sections=%d", len(returned.Sections))
		}
	})
}

func TestStorageViewStateValidation(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startTestHost(t, f, fixtureID, "", t.TempDir())
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}

	// Invalid combined state (storage + news) must fail.
	var view wire.View
	badState := ext.EncodeState(pageState{Storage: true, News: true})
	err := h.Call("ui.render", wire.UIParams{
		Contribution: extensionID,
		Size:         wire.SizeFull,
		Placement:    wire.PlacementNavPage,
		UIVersion:    12,
		Locale:       "en-US",
		State:        badState,
	}, &view)
	if err == nil {
		t.Fatal("expected invalid state error for storage+news combination")
	}

	// Calling clear-cache outside the storage view must be rejected.
	overview := viewAnswer(t, h, nav)
	var res wire.ActionResult
	badAction := nav
	badAction.Action = clearCacheAction
	badAction.State = overview.State
	err = h.Call("ui.action", badAction, &res)
	if err == nil {
		t.Fatal("expected clear-cache action outside storage view to fail")
	}
}

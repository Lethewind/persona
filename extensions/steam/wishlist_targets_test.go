package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWishlistTargetStoreCRUDIsolationPersistenceAndLimits(t *testing.T) {
	dir := t.TempDir()
	store := NewWishlistTargetStore(dir)
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// Missing entry returns ok=false without creating files on disk.
	if _, ok, err := store.Get(fixtureID, firstApp); err != nil || ok {
		t.Fatalf("empty store Get returned ok=%t err=%v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, storeDirectory)); !os.IsNotExist(err) {
		t.Fatalf("read-only Get created store directory: %v", err)
	}

	// Set and read back across two isolated accounts.
	t1 := WishlistTarget{AppID: firstApp, Currency: "CNY", MaxUnits: 9900, UpdatedAt: at}
	t2 := WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 1999, UpdatedAt: at.Add(time.Minute)}
	requireStoreOK(t, store.Set(fixtureID, t1))
	requireStoreOK(t, store.Set(fixtureID2, t2))

	got1, ok, err := store.Get(fixtureID, firstApp)
	if err != nil || !ok || got1 != t1 {
		t.Fatalf("account 1 Get = %+v, ok=%t, err=%v; want %+v", got1, ok, err, t1)
	}
	got2, ok, err := store.Get(fixtureID2, firstApp)
	if err != nil || !ok || got2 != t2 {
		t.Fatalf("account 2 Get = %+v, ok=%t, err=%v; want %+v", got2, ok, err, t2)
	}

	// Persistence across store reopen.
	reopened := NewWishlistTargetStore(dir)
	list1, err := reopened.List(fixtureID)
	if err != nil || len(list1) != 1 || list1[firstApp] != t1 {
		t.Fatalf("reopened List(account 1) = %+v, err=%v", list1, err)
	}

	// Update existing entry in place.
	updated := WishlistTarget{AppID: firstApp, Currency: "CNY", MaxUnits: 4950, UpdatedAt: at.Add(2 * time.Minute)}
	requireStoreOK(t, reopened.Set(fixtureID, updated))
	got1, ok, err = reopened.Get(fixtureID, firstApp)
	if err != nil || !ok || got1 != updated {
		t.Fatalf("updated Get = %+v, ok=%t, err=%v", got1, ok, err)
	}

	// Delete removes only the target entry for that account.
	requireStoreOK(t, reopened.Delete(fixtureID, firstApp))
	if _, ok, err := reopened.Get(fixtureID, firstApp); err != nil || ok {
		t.Fatalf("deleted target still exists: ok=%t err=%v", ok, err)
	}
	if _, ok, err := reopened.Get(fixtureID2, firstApp); err != nil || !ok {
		t.Fatalf("deleting account 1 affected account 2: ok=%t err=%v", ok, err)
	}

	// ClearAccount clears only that account.
	requireStoreOK(t, reopened.Set(fixtureID, t1))
	requireStoreOK(t, reopened.Set(fixtureID, WishlistTarget{AppID: secondApp, Currency: "CNY", MaxUnits: 5000, UpdatedAt: at}))
	requireStoreOK(t, reopened.ClearAccount(fixtureID))
	list1, err = reopened.List(fixtureID)
	if err != nil || len(list1) != 0 {
		t.Fatalf("ClearAccount left entries: %+v, err=%v", list1, err)
	}
	list2, err := reopened.List(fixtureID2)
	if err != nil || len(list2) != 1 {
		t.Fatalf("ClearAccount affected account 2: %+v, err=%v", list2, err)
	}

	// Validation rejections.
	for _, bad := range []struct {
		id     string
		target WishlistTarget
	}{
		{"not-a-steamid", t1},
		{fixtureID, WishlistTarget{AppID: 0, Currency: "USD", MaxUnits: 100, UpdatedAt: at}},
		{fixtureID, WishlistTarget{AppID: firstApp, Currency: "usd", MaxUnits: 100, UpdatedAt: at}},
		{fixtureID, WishlistTarget{AppID: firstApp, Currency: "US", MaxUnits: 100, UpdatedAt: at}},
		{fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 0, UpdatedAt: at}},
		{fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 100}},
	} {
		if err := reopened.Set(bad.id, bad.target); err == nil {
			t.Errorf("Set accepted invalid target (%q, %+v)", bad.id, bad.target)
		}
	}

	// Per-account limit enforcement (200 entries) while still allowing updates to existing entries.
	limitStore := NewWishlistTargetStore("")
	for i := range maxWishlistTargetsPerAccount {
		requireStoreOK(t, limitStore.Set(fixtureID, WishlistTarget{
			AppID: uint32(1000 + i), Currency: "USD", MaxUnits: 999, UpdatedAt: at,
		}))
	}
	if err := limitStore.Set(fixtureID, WishlistTarget{
		AppID: uint32(1000 + maxWishlistTargetsPerAccount), Currency: "USD", MaxUnits: 999, UpdatedAt: at,
	}); err == nil {
		t.Fatal("Set exceeded per-account target limit")
	}
	// Updating an existing entry at the cap still succeeds.
	requireStoreOK(t, limitStore.Set(fixtureID, WishlistTarget{
		AppID: 1000, Currency: "USD", MaxUnits: 599, UpdatedAt: at.Add(time.Minute),
	}))
	// Another account still has its own budget.
	requireStoreOK(t, limitStore.Set(fixtureID2, WishlistTarget{
		AppID: 1000, Currency: "CNY", MaxUnits: 5900, UpdatedAt: at,
	}))

	// Corrupt file rejection.
	badDir := t.TempDir()
	badStore := NewWishlistTargetStore(badDir)
	badPath := filepath.Join(badDir, storeDirectory, "wishlist-targets.json")
	requireStoreOK(t, os.MkdirAll(filepath.Dir(badPath), 0o700))
	requireStoreOK(t, os.WriteFile(badPath, []byte(`{"version":99,"entries":{}}`), 0o600))
	if _, _, err := badStore.Get(fixtureID, firstApp); err == nil {
		t.Fatal("corrupt snapshot version was accepted")
	}
	requireStoreOK(t, os.WriteFile(badPath, []byte(`not-json`), 0o600))
	if _, err := badStore.List(fixtureID); err == nil {
		t.Fatal("corrupt JSON snapshot was accepted")
	}
}

func TestParsePriceUnitsAndFormatting(t *testing.T) {
	valid := []struct {
		input string
		want  uint32
	}{
		{"99", 9900},
		{"19.99", 1999},
		{"19.9", 1990},
		{"0.5", 50},
		{"0.01", 1},
		{" 49.50 ", 4950},
		{"0010.05", 1005},
		{"42949672.95", math.MaxUint32},
	}
	for _, tc := range valid {
		got, ok := market.ParseUnits(tc.input)
		if !ok || got != tc.want {
			t.Errorf("market.ParseUnits(%q) = (%d, %t), want (%d, true)", tc.input, got, ok, tc.want)
		}
	}

	invalid := []string{
		"", "   ", "0", "0.0", "0.00", "-1", "-0.01", "+9.99",
		".99", "19.", "19.999", "1.2.3", "abc", "$9.99", "1,999",
		"1e2", "42949672.96", "999999999999",
	}
	for _, input := range invalid {
		if got, ok := market.ParseUnits(input); ok {
			t.Errorf("market.ParseUnits(%q) unexpectedly accepted -> %d", input, got)
		}
	}

	if got := formatPriceInput(9900); got != "99.00" {
		t.Errorf("formatPriceInput(9900) = %q, want 99.00", got)
	}
	if got := formatPriceInput(1999); got != "19.99" {
		t.Errorf("formatPriceInput(1999) = %q, want 19.99", got)
	}
	for _, tc := range []struct {
		currency string
		units    uint32
		want     string
	}{
		{"CNY", 9900, "¥99.00"},
		{"USD", 999, "$9.99"},
		{"EUR", 1499, "€14.99"},
		{"GBP", 399, "£3.99"},
		{"HKD", 12800, "HK$128.00"},
		{"TWD", 39900, "NT$399.00"},
		{"JPY", 198000, "JPY 1980.00"},
	} {
		if got := formatCurrencyAmount(tc.currency, tc.units); got != tc.want {
			t.Errorf("formatCurrencyAmount(%q, %d) = %q, want %q", tc.currency, tc.units, got, tc.want)
		}
	}
}

func TestWishlistSentinelAndDealsPreferLocalTargetsWithLegacyFallback(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now := fixtureObservationAt
	dir := t.TempDir()

	// Legacy config sets firstApp <= 500 USD and secondApp <= 600 USD.
	// Local WishlistTargetStore overrides firstApp to <= 200 USD (not met at 400)
	// and adds thirdApp <= 750 USD (met at 700).
	legacyCfg := config{
		TokenConfig:           TokenConfig{InboxEventsEnabled: true},
		WishlistEventTriggers: []string{},
		WishlistTargetPrices:  appIDText(firstApp) + ":USD:500," + appIDText(secondApp) + ":USD:600",
	}
	a := newInboxTestApp(f, dir, func() time.Time { return now }, legacyCfg)
	requireStoreOK(t, a.stores.targets.Set(fixtureID, WishlistTarget{
		AppID: firstApp, Currency: "USD", MaxUnits: 200, UpdatedAt: now,
	}))
	requireStoreOK(t, a.stores.targets.Set(fixtureID, WishlistTarget{
		AppID: thirdApp, Currency: "USD", MaxUnits: 750, UpdatedAt: now,
	}))

	seedInboxWishlist(t, f,
		inboxFixtureGame{firstApp, 400, 0, ""},  // legacy would trigger (<=500), local overrides (<=200 -> NOT met)
		inboxFixtureGame{secondApp, 550, 0, ""}, // legacy fallback triggers (<=600)
		inboxFixtureGame{thirdApp, 700, 0, ""},  // local target triggers (<=750)
	)

	got, changed := scanTestInbox(t, a, &english)
	if !changed || len(got) != 2 {
		t.Fatalf("expected 2 target alerts (legacy fallback + local override), got %+v", got)
	}
	urls := make(map[string]bool, len(got))
	for _, thing := range got {
		urls[thing.URL] = true
		contains(t, thing.Preview, "Target price reached")
	}
	if urls[storeLink(firstApp)] || !urls[storeLink(secondApp)] || !urls[storeLink(thirdApp)] {
		t.Fatalf("unexpected alert URLs: %+v", urls)
	}

	// Verify steam_wishlist_deals AI tool obeys the same precedence.
	h := startInboxTestHost(t, f, &app{}, func() time.Time { return now }, dir, "en",
		fmt.Sprintf(`"inbox_events_enabled":false,"wishlist_target_prices":%q`, legacyCfg.WishlistTargetPrices))
	raw := toolAnswer(t, h, wishlistDealsName, `{}`)
	contains(t, raw, storeLink(secondApp), storeLink(thirdApp), `"target_price_met":true`)
	if strings.Contains(raw, storeLink(firstApp)) {
		t.Fatalf("local override did not supersede legacy config in steam_wishlist_deals: %s", raw)
	}
}

func TestWishlistRecordedLowBadgesFollowObservations(t *testing.T) {
	now := fixtureObservationAt
	store := NewPriceHistoryStore("")
	for _, step := range []struct {
		final uint32
		want  string
	}{
		{900, ""}, {700, "New recorded low"}, {700, "Tied recorded low"},
		{800, ""}, {700, "Tied recorded low"}, {500, "New recorded low"},
	} {
		now = now.Add(time.Hour)
		requireStoreOK(t, store.Observe(fixtureID, "US", now, map[uint32]PriceQuote{firstApp: {Currency: "USD", Final: step.final}}))
		histories, err := store.Histories(fixtureID, "US", firstApp)
		requireStoreOK(t, err)
		item := wishItem{AppID: firstApp, Price: &storePrice{Currency: "USD", Final: step.final}}
		signals := wishlistItemSignals(item, nil, histories, now.Add(time.Minute))
		row := wishlistRowWithSignals(&english, item, WishlistTarget{}, false, signals)
		if step.want == "" && row.Badge != nil || step.want != "" && (row.Badge == nil || row.Badge.Text != step.want) {
			t.Errorf("quote %d at %v: got badge %+v, want %q", step.final, now, row.Badge, step.want)
		}
	}
}

func TestTargetCurrencyChangeRequiresFreshAmount(t *testing.T) {
	for _, action := range []string{"wish-game-", "store-game-"} {
		t.Run(action, func(t *testing.T) {
			server := newFakeSteam(t, time.Second)
			server.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"%d":{"success":true,"data":{"steam_appid":%d,"name":"Adventure","price_overview":{"currency":%q,"final":399}}}}`, firstApp, firstApp, storeCurrency(r.URL.Query().Get("cc")))
			})
			dir := t.TempDir()
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
			open := func(host *exttest.Host) wire.View {
				return act(t, host, nav, viewAnswer(t, host, nav), action+appIDText(firstApp), nil)
			}
			us := startTestHost(t, server, fixtureID, "US", dir)
			old := act(t, us, nav, open(us), wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "8"})
			gb := startTestHost(t, server, fixtureID, "GB", dir)
			current := open(gb)
			raw, err := json.Marshal(current)
			requireStoreOK(t, err)
			contains(t, string(raw), "$8.00", "USD", "GBP", "Reconfirm")
			assertHidden(t, string(raw), `"value":"8.00"`, english.wishTarget.metBannerTitle)
			stale := nav
			stale.Action, stale.State, stale.Values = wishlistTargetSaveAction, old.State, map[string]string{wishlistTargetPriceField: "8"}
			var actionErr *ext.Error
			if err := gb.Call("ui.action", stale, nil); !errors.As(err, &actionErr) || actionErr.Code != "invalid" {
				t.Fatalf("accepted a stale USD form in GBP: %v", err)
			}
			store := NewWishlistTargetStore(dir)
			if target, ok, err := store.Get(fixtureID, firstApp); err != nil || !ok || target.Currency != "USD" || target.MaxUnits != 800 {
				t.Fatalf("old target changed without confirmation: %+v, %v", target, err)
			}
			saved := act(t, gb, nav, current, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "4"})
			assertNoFields(t, saved)
			raw, err = json.Marshal(saved)
			requireStoreOK(t, err)
			contains(t, string(raw), english.wishTarget.metBannerTitle, "£4.00", "Paused")
			editing := act(t, gb, nav, saved, wishlistTargetEditToggleAction, nil)
			editRaw, err := json.Marshal(editing)
			requireStoreOK(t, err)
			contains(t, string(editRaw), `"value":"4.00"`)
			if target, ok, err := store.Get(fixtureID, firstApp); err != nil || !ok || target.Currency != "GBP" || target.MaxUnits != 400 {
				t.Fatalf("new target not confirmed: %+v, %v", target, err)
			}
		})
	}
}

func TestWishlistDetailViewAndTargetPriceActions(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now := fixtureObservationAt

	// Seed an observed local low for firstApp in CNY and an upcoming unpriced game (thirdApp).
	requireStoreOK(t, NewPriceHistoryStore(dir).Observe(fixtureID, "CN", now.Add(-48*time.Hour), map[uint32]PriceQuote{
		firstApp: {Currency: "CNY", Final: 7900, DiscountPercent: 50},
	}))
	seedInboxWishlist(t, f,
		inboxFixtureGame{firstApp, 9900, 40, `{"name":"Wishlist Alpha","best_purchase_option":{"original_price_in_cents":"16500","formatted_final_price":"¥ 99.00"}}`},
		inboxFixtureGame{secondApp, 6800, 0, `{"name":"Wishlist Beta","best_purchase_option":{"formatted_final_price":"¥ 68.00"}}`},
		inboxFixtureGame{thirdApp, -1, 0, `{"name":"Wishlist Upcoming","release":{"is_coming_soon":true}}`},
	)

	h := startTestHost(t, f, fixtureID, "CN", dir)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}

	overview := viewAnswer(t, h, nav)
	wishTab := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabWishlist})
	wishRows := componentRows(wishTab.Sections[len(wishTab.Sections)-1])
	if len(wishRows) != 3 || wishRows[0].Action == nil || wishRows[0].Action.ID != "wish-game-"+appIDText(firstApp) {
		t.Fatalf("wishlist rows should be clickable with wish-game-<appid>, got %+v", wishRows)
	}

	// Open wishlist game detail page for firstApp (target form collapsed by default).
	detail := act(t, h, nav, wishTab, wishRows[0].Action.ID, nil)
	assertNoFields(t, detail)
	raw, err := json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw),
		"Wishlist Alpha", "¥ 99.00", "原价 ¥165.00 · 优惠 40%",
		"¥79.00", "CN · CNY", storeLink(firstApp), communityLink(firstApp),
		wishlistTargetEditToggleAction,
	)
	assertHidden(t, string(raw), wishlistTargetClearAction)

	// Expand target editor form.
	editing := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
	editRaw, err := json.Marshal(editing)
	requireStoreOK(t, err)
	contains(t, string(editRaw),
		"目标提醒价格（CNY）", `"kind":"number"`, `"name":"target_price"`,
		`"id":"wishlist-target-save","submit":true`,
	)
	assertHidden(t, string(editRaw), wishlistTargetClearAction)

	// Invalid price inputs are rejected with a friendly error.
	for _, bad := range []string{"", "0", "-5", "19.999", "abc", "99999999999"} {
		badReq := nav
		badReq.Action, badReq.State, badReq.Values = wishlistTargetSaveAction, editing.State, map[string]string{wishlistTargetPriceField: bad}
		var e *ext.Error
		if err := h.Call("ui.action", badReq, nil); !errors.As(err, &e) || e.Code != "invalid" {
			t.Errorf("invalid target_price %q was accepted: %v", bad, err)
		}
	}

	// Save a target price that is NOT yet met (¥80.00 < ¥99.00) -> collapses back cleanly.
	saveReq := nav
	saveReq.Action, saveReq.State, saveReq.Values = wishlistTargetSaveAction, editing.State, map[string]string{wishlistTargetPriceField: "80"}
	var saveRes wire.ActionResult
	requireStoreOK(t, h.Call("ui.action", saveReq, &saveRes))
	requireStoreOK(t, wire.CheckView(saveRes.View))
	contains(t, saveRes.Toast, "¥80.00")
	detail = *saveRes.View
	assertNoFields(t, detail)
	raw, _ = json.Marshal(detail)
	contains(t, string(raw), "¥80.00")
	editing = act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
	editRaw, _ = json.Marshal(editing)
	contains(t, string(editRaw), `"value":"80.00"`, `"id":"wishlist-target-clear"`)

	// Verify back to wishlist tab shows target hint without losing discount badge and retains wide thumbnail.
	wishTab = popTo(t, h, nav, detail, wishTab)
	row0 := componentRows(wishTab.Sections[len(wishTab.Sections)-1])[0]
	if row0.Badge == nil || row0.Badge.Text != "-40%" || !strings.Contains(row0.Subtitle, "目标价 ≤ ¥80.00") ||
		row0.Thumbnail == nil || row0.Thumbnail.Ref != appCapsuleRef(firstApp) || row0.Thumbnail.Aspect != wire.ThumbnailAspectWide || row0.Icon != "" {
		t.Fatalf("unmet target row should keep -40%% badge, wide thumbnail, and target subtitle: %+v", row0)
	}

	// Save a target price that IS met (¥100.50 >= ¥99.00).
	detail = act(t, h, nav, wishTab, row0.Action.ID, nil)
	detail = act(t, h, nav, detail, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "100.5"})
	assertNoFields(t, detail)
	raw, _ = json.Marshal(detail)
	contains(t, string(raw), "已达到目标价", "已达目标价", "¥100.50")
	editingMet := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
	editMetRaw, _ := json.Marshal(editingMet)
	contains(t, string(editMetRaw), `"value":"100.50"`)

	wishTab = popTo(t, h, nav, detail, wishTab)
	row0 = componentRows(wishTab.Sections[len(wishTab.Sections)-1])[0]
	if row0.Badge == nil || row0.Badge.Text != "已达目标价" || row0.Badge.Tone != wire.TonePositive ||
		!strings.Contains(row0.Subtitle, "优惠 40%") || !strings.Contains(row0.Subtitle, "目标价 ≤ ¥100.50") ||
		row0.Thumbnail == nil || row0.Thumbnail.Ref != appCapsuleRef(firstApp) || row0.Icon != "" {
		t.Fatalf("met target row should highlight positive badge, keep wide thumbnail, and retain discount + target info: %+v", row0)
	}

	// Account-change protection rejects stale state from another SteamID.
	other := startTestHost(t, f, fixtureID2, "CN", dir)
	staleReq := nav
	staleReq.Action, staleReq.State = wishlistTargetClearAction, detail.State
	var e *ext.Error
	if err := other.Call("ui.action", staleReq, nil); !errors.As(err, &e) || e.Code != "invalid" {
		t.Fatalf("target clear from another SteamID was accepted: %v", err)
	}

	// Clear target price on firstApp.
	clearReq := nav
	clearReq.Action, clearReq.State = wishlistTargetClearAction, detail.State
	var clearRes wire.ActionResult
	requireStoreOK(t, h.Call("ui.action", clearReq, &clearRes))
	requireStoreOK(t, wire.CheckView(clearRes.View))
	contains(t, clearRes.Toast, "已清除")
	raw, _ = json.Marshal(clearRes.View)
	assertHidden(t, string(raw), wishlistTargetClearAction, "已达到目标价")
	if _, ok, err := NewWishlistTargetStore(dir).Get(fixtureID, firstApp); err != nil || ok {
		t.Fatalf("target still persisted after clear: ok=%t err=%v", ok, err)
	}

	// Upcoming unpriced game allows presetting a target price using the region's currency (CN -> CNY).
	upcomingDetail := act(t, h, nav, overview, "wish-game-"+appIDText(thirdApp), nil)
	assertNoFields(t, upcomingDetail)
	raw, _ = json.Marshal(upcomingDetail)
	contains(t, string(raw), "Wishlist Upcoming", "即将推出", "暂无历史记录", "CN · CNY")
	upcomingEditing := act(t, h, nav, upcomingDetail, wishlistTargetEditToggleAction, nil)
	raw, _ = json.Marshal(upcomingEditing)
	contains(t, string(raw), "目标提醒价格（CNY）")
	upcomingDetail = act(t, h, nav, upcomingEditing, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "128.00"})
	got, ok, err := NewWishlistTargetStore(dir).Get(fixtureID, thirdApp)
	if err != nil || !ok || got.Currency != "CNY" || got.MaxUnits != 12800 {
		t.Fatalf("upcoming target was not saved with regional currency: %+v, ok=%t, err=%v", got, ok, err)
	}
	gb := startTestHost(t, f, fixtureID, "GB", dir)
	unpriced := act(t, gb, nav, viewAnswer(t, gb, nav), "wish-game-"+appIDText(thirdApp), nil)
	raw, _ = json.Marshal(unpriced)
	contains(t, string(raw), "CNY", "需重新确认")
	assertHidden(t, string(raw), `"value":"128.00"`)
	unpricedEdit := act(t, gb, nav, unpriced, wishlistTargetEditToggleAction, nil)
	raw, _ = json.Marshal(unpricedEdit)
	contains(t, string(raw), "目标提醒价格（GBP）", "CNY", "需重新确认")
	assertHidden(t, string(raw), `"value":"128.00"`)
}

func TestWishlistDetailAutoRegionAndArtworkFusion(t *testing.T) {
	if got := wishlistTargetCurrency(nil, ""); got != "USD" {
		t.Fatalf("wishlistTargetCurrency empty country fallback = %q, want USD", got)
	}

	dir := t.TempDir()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	// Seed JP price history so auto-resolved region reads observed local low under JP.
	requireStoreOK(t, NewPriceHistoryStore(dir).Observe(fixtureID, "JP", at, map[uint32]PriceQuote{
		firstApp: {Currency: "JPY", Final: 120000, DiscountPercent: 50},
	}))

	f := newFakeSteam(t, 2*time.Second)
	f.reply(playerPath, http.StatusOK, fmt.Sprintf(
		`{"response":{"players":[{"steamid":%q,"personaname":"Auto Region Pilot","personastate":1,"communityvisibilitystate":3,"loccountrycode":"JP"}]}}`,
		fixtureID,
	))
	const hashedHeader = "abc123def456/header.jpg"
	const hashedCapsule = "abc123def456/capsule_231x87.jpg"
	seedInboxWishlist(t, f,
		inboxFixtureGame{firstApp, 198000, 20, fmt.Sprintf(
			`{"name":"Tokyo Drift","best_purchase_option":{"original_price_in_cents":"247500","formatted_final_price":"¥ 1,980"},"assets":{"asset_url_format":"steam/apps/%d/${FILENAME}","header":%q,"small_capsule":%q}}`,
			firstApp, hashedHeader, hashedCapsule,
		)},
		inboxFixtureGame{secondApp, -1, 0, `{"name":"Upcoming JP Title","release":{"is_coming_soon":true}}`},
	)

	headerBytes := syntheticJPEG(t, 46, 22, color.RGBA{R: 30, G: 110, B: 190, A: 255})
	capsuleBytes := syntheticPNG(t, 23, 9, color.RGBA{R: 80, G: 170, B: 110, A: 255})
	cdn := newFakeCDN(t, 2*time.Second, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "capsule") {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(capsuleBytes)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(headerBytes)
	})
	apiTransport := f.http.Transport
	combined := &http.Client{
		Timeout: 2 * time.Second,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == assetCDNHost || req.URL.Host == avatarCDNHost {
				return cdn.client.Transport.RoundTrip(req)
			}
			return apiTransport.RoundTrip(req)
		}),
	}

	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	// Leave country_code empty to activate Slice 2 automatic Store region resolution.
	h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, combined, time.Now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q,"wishlist_target_prices":"%d:JPY:150000,%d:USD:999"}`, fixtureID, firstApp, firstApp))
		p.Secrets = map[string]string{keyName: f.key}
		p.Hub.Locale = "zh-Hans"
	})

	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}
	overview := viewAnswer(t, h, nav)
	requireStoreOK(t, wire.CheckView(&overview))

	// Wishlist row in auto-region mode should pick the JP/JPY legacy target and carry wide thumbnail + click action.
	wishTab := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabWishlist})
	wishRows := componentRows(wishTab.Sections[len(wishTab.Sections)-1])
	if len(wishRows) != 2 || wishRows[0].Thumbnail == nil || !strings.HasPrefix(wishRows[0].Thumbnail.Ref, appCapsuleRef(firstApp)+":") ||
		wishRows[0].Thumbnail.Aspect != wire.ThumbnailAspectWide || wishRows[0].Action == nil || wishRows[0].Action.ID != "wish-game-"+appIDText(firstApp) {
		t.Fatalf("wishlist row missing Slice 3 thumbnail or Slice 4 action: %+v", wishRows)
	}
	contains(t, wishRows[0].Subtitle, "JPY 1500.00")

	// Open wishlist detail for priced game in auto-resolved JP region (split layout with compact side cover).
	detail := act(t, h, nav, wishTab, wishRows[0].Action.ID, nil)
	requireStoreOK(t, wire.CheckView(&detail))
	wishSide := findSectionByKey(detail, "wish-side-info")
	if detail.Layout != wire.LayoutSplit || len(detail.Sections) < 4 ||
		detail.Sections[0].Items[0].Type != wire.ComponentHeader ||
		wishSide == nil || wishSide.Pane != wire.PaneSide || len(wishSide.Items) == 0 ||
		wishSide.Items[0].Type != wire.ComponentImage ||
		wishSide.Items[0].Src == nil || !strings.HasPrefix(wishSide.Items[0].Src.Ref, appHeaderRef(firstApp)+":") {
		t.Fatalf("wishlist detail did not place compact cover in split side pane: layout=%q side=%+v", detail.Layout, wishSide)
	}
	wishHeroRef := wishSide.Items[0].Src.Ref
	raw, err := json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw), "JP · JPY", "JPY 1200.00", "JPY 1500.00")
	assertHidden(t, string(raw), " · USD")
	editJP := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
	editJPRaw, _ := json.Marshal(editJP)
	contains(t, string(editJPRaw), "目标提醒价格（JPY）", `"value":"1500.00"`)

	// Verify ui.image serves the wishlist hero image using the recorded hashed StoreBrowse artwork path.
	var img wire.UIImage
	requireStoreOK(t, h.Call("ui.image", wire.UIImageParams{Contribution: extensionID, Ref: wishHeroRef, Width: 460}, &img))
	if _, err := wire.CheckImage(&img); err != nil {
		t.Fatalf("wishlist detail hero image failed wire.CheckImage: %v", err)
	}
	if hits := cdn.hit(assetCDNHost, fmt.Sprintf("/store_item_assets/steam/apps/%d/%s", firstApp, hashedHeader)); hits != 1 {
		t.Fatalf("wishlist detail did not record StoreBrowse hashed artwork path (hits=%d)", hits)
	}

	// Open upcoming unpriced wishlist item under auto-resolved JP region and save a target price in JPY.
	upcoming := act(t, h, nav, overview, "wish-game-"+appIDText(secondApp), nil)
	requireStoreOK(t, wire.CheckView(&upcoming))
	upcomingEdit := act(t, h, nav, upcoming, wishlistTargetEditToggleAction, nil)
	raw, _ = json.Marshal(upcomingEdit)
	contains(t, string(raw), "JP · JPY", "目标提醒价格（JPY）")
	assertHidden(t, string(raw), " · USD")
	upcoming = act(t, h, nav, upcomingEdit, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "3500"})
	requireStoreOK(t, wire.CheckView(&upcoming))
	saved, ok, err := NewWishlistTargetStore(dir).Get(fixtureID, secondApp)
	if err != nil || !ok || saved.Currency != "JPY" || saved.MaxUnits != 350000 {
		t.Fatalf("auto-region upcoming target saved as %+v (ok=%t err=%v), want JPY 350000", saved, ok, err)
	}

	// Verify owned game detail simultaneously retains split side cover and expandable in-page note/tag editing.
	ownedDetail := act(t, h, nav, overview, "library-game-"+appIDText(firstApp), nil)
	requireStoreOK(t, wire.CheckView(&ownedDetail))
	ownedSide := findSectionByKey(ownedDetail, "game-side-info")
	if ownedDetail.Layout != wire.LayoutSplit || ownedSide == nil || len(ownedSide.Items) == 0 ||
		ownedSide.Items[0].Type != wire.ComponentImage ||
		ownedSide.Items[0].Src == nil || ownedSide.Items[0].Src.Ref != wishHeroRef {
		t.Fatalf("owned game detail missing split side cover: %+v", ownedSide)
	}
	assertNoFields(t, ownedDetail)
	ownedEditing := act(t, h, nav, ownedDetail, backlogEditToggleAction, nil)
	ownedRaw, _ := json.Marshal(ownedEditing)
	contains(t, string(ownedRaw), `"name":"backlog_note"`, `"kind":"multiline"`, `"name":"backlog_tags"`, communityLink(firstApp))
}

func TestWishlistDetailPriceHistoryChartAndFallbackBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// Seed 2 prior daily observations for firstApp in CNY so with today's fetch there are 3 snapshots:
	// Day -10: ¥165.00 (0%), Day -5: ¥79.00 (-52%, local low), Today: ¥99.00 (-40%).
	// secondApp has no prior snapshots -> only 1 snapshot after today's fetch (graceful fallback).
	// thirdApp is upcoming / unpriced -> 0 snapshots (graceful fallback).
	prices := NewPriceHistoryStore(dir)
	requireStoreOK(t, prices.Observe(fixtureID, "CN", now.AddDate(0, 0, -10), map[uint32]PriceQuote{
		firstApp: {Currency: "CNY", Final: 16500, DiscountPercent: 0},
	}))
	requireStoreOK(t, prices.Observe(fixtureID, "CN", now.AddDate(0, 0, -5), map[uint32]PriceQuote{
		firstApp: {Currency: "CNY", Final: 7900, DiscountPercent: 52},
	}))

	seedInboxWishlist(t, f,
		inboxFixtureGame{firstApp, 9900, 40, `{"name":"History Alpha","best_purchase_option":{"original_price_in_cents":"16500","formatted_final_price":"¥ 99.00"}}`},
		inboxFixtureGame{secondApp, 6800, 0, `{"name":"Single Snapshot Beta","best_purchase_option":{"formatted_final_price":"¥ 68.00"}}`},
		inboxFixtureGame{thirdApp, -1, 0, `{"name":"Unpriced Gamma","release":{"is_coming_soon":true}}`},
	)

	// Save a local target price for firstApp (¥80.00 -> ¥19.00 gap below current ¥99.00).
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: firstApp, Currency: "CNY", MaxUnits: 8000, UpdatedAt: now,
	}))

	h := startInboxTestHost(t, f, &app{}, func() time.Time { return now }, dir, "en", `"country_code":"CN"`)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// 1. Game with >= 2 price snapshots + same-currency target -> ComponentChart with 2 series + 4-stat breakdown.
			detail := act(t, h, nav, overview, "wish-game-"+appIDText(firstApp), nil)
			requireStoreOK(t, wire.CheckView(&detail))
			raw, err := json.Marshal(detail)
			requireStoreOK(t, err)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("wishlist detail with chart failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "wish-detail-chart-"+tc.locale, &detail)

			if len(detail.Sections) != 4 {
				t.Fatalf("expected 4 sections (overview, history, target, side-info), got %d", len(detail.Sections))
			}
			histSec := detail.Sections[1]
			if histSec.Title != tc.txt.wishHistory.sectionTitle || len(histSec.Items) != 2 {
				t.Fatalf("unexpected history section: %+v", histSec)
			}
			chart := histSec.Items[0]
			if chart.Type != wire.ComponentChart || chart.Kind != wire.ChartKindLine || chart.Unit != "CNY" {
				t.Fatalf("expected line ComponentChart in CNY, got %+v", chart)
			}
			if len(chart.Series) != 2 {
				t.Fatalf("expected 2 chart series (observed + target), got %d: %+v", len(chart.Series), chart.Series)
			}
			obsSeries, targetSeries := chart.Series[0], chart.Series[1]
			if obsSeries.Name != tc.txt.wishHistory.observedSeries || targetSeries.Name != tc.txt.wishHistory.targetSeries {
				t.Fatalf("unexpected series names: %q, %q", obsSeries.Name, targetSeries.Name)
			}
			if len(obsSeries.Points) != 3 || len(targetSeries.Points) != 3 {
				t.Fatalf("expected 3 chart points per series, got %d and %d", len(obsSeries.Points), len(targetSeries.Points))
			}
			wantDates := []string{"2026-11-23", "2026-11-28", "2026-12-03"}
			wantVals := []float64{165.0, 79.0, 99.0}
			wantDisplays := []string{"¥165.00", "¥79.00", "¥99.00"}
			for i := range wantDates {
				pt := obsSeries.Points[i]
				if pt.Label != wantDates[i] || pt.Value != wantVals[i] || pt.Display != wantDisplays[i] {
					t.Errorf("observed point[%d] = %+v, want label=%s val=%.2f display=%s", i, pt, wantDates[i], wantVals[i], wantDisplays[i])
				}
				tpt := targetSeries.Points[i]
				if tpt.Label != wantDates[i] || tpt.Value != 80.0 || tpt.Display != "¥80.00" {
					t.Errorf("target point[%d] = %+v, want label=%s val=80.00 display=¥80.00", i, tpt, wantDates[i])
				}
			}
			if targetSeries.Tone != wire.ToneCaution {
				t.Errorf("unmet target series tone = %q, want %q", targetSeries.Tone, wire.ToneCaution)
			}

			// Breakdown StatGrid: Current Price, Local Low, Target Price (with ¥19.00 gap), Observation Count (3).
			breakdown := histSec.Items[1]
			if breakdown.Type != wire.ComponentStatGrid || len(breakdown.Stats) != 4 {
				t.Fatalf("expected 4-stat breakdown below chart, got %+v", breakdown)
			}
			if breakdown.Stats[1].Value != "¥79.00" || !strings.Contains(breakdown.Stats[1].Detail, "2026-11-28") {
				t.Errorf("local low stat missing value/date: %+v", breakdown.Stats[1])
			}
			contains(t, breakdown.Stats[1].Detail, fmt.Sprintf(tc.txt.wishHistory.lowDetail, "2026-11-28", 3))
			contains(t, histSec.Footer, tc.txt.wishHistory.scope)
			if breakdown.Stats[2].Value != "¥80.00" || !strings.Contains(breakdown.Stats[2].Detail, "¥19.00") {
				t.Errorf("target stat missing gap detail: %+v", breakdown.Stats[2])
			}
			if breakdown.Stats[3].Value != "3" || !strings.Contains(breakdown.Stats[3].Detail, "2026-11-23") {
				t.Errorf("observation count stat unexpected: %+v", breakdown.Stats[3])
			}

			// 2. Game with only 1 snapshot (secondApp) -> graceful empty hint, no ComponentChart, breakdown count = 1.
			single := act(t, h, nav, overview, "wish-game-"+appIDText(secondApp), nil)
			requireStoreOK(t, wire.CheckView(&single))
			singleRaw, _ := json.Marshal(single)
			if err := exttest.CheckView(singleRaw, false); err != nil {
				t.Fatalf("1-snapshot wishlist detail failed exttest.CheckView: %v", err)
			}
			singleHist := single.Sections[1]
			if singleHist.Items[0].Type != wire.ComponentEmpty || singleHist.Items[0].Title != tc.txt.wishHistory.collectingTitle {
				t.Fatalf("1-snapshot detail should show collecting empty hint, got %+v", singleHist.Items[0])
			}
			if singleHist.Items[1].Stats[3].Value != "1" || !strings.Contains(singleHist.Items[1].Stats[3].Detail, "2026-12-03") {
				t.Errorf("1-snapshot breakdown count unexpected: %+v", singleHist.Items[1].Stats[3])
			}

			// 3. Unpriced upcoming game with 0 snapshots (thirdApp) -> graceful empty hint, breakdown count = 0.
			zero := act(t, h, nav, overview, "wish-game-"+appIDText(thirdApp), nil)
			requireStoreOK(t, wire.CheckView(&zero))
			zeroRaw, _ := json.Marshal(zero)
			if err := exttest.CheckView(zeroRaw, false); err != nil {
				t.Fatalf("0-snapshot wishlist detail failed exttest.CheckView: %v", err)
			}
			zeroHist := zero.Sections[1]
			if zeroHist.Items[0].Type != wire.ComponentEmpty || zeroHist.Items[1].Stats[3].Value != "0" || zeroHist.Items[1].Stats[3].Detail != tc.txt.wishHistory.obsNone {
				t.Fatalf("0-snapshot history section unexpected: %+v", zeroHist)
			}
		})
	}

	// Update target to ¥105.00 (met!) -> target series tone switches to positive and breakdown shows below-target delta;
	// Clear target -> chart drops down to 1 series (Observed price only) cleanly.
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	detail := act(t, h, nav, viewAnswer(t, h, nav), "wish-game-"+appIDText(firstApp), nil)
	metDetail := act(t, h, nav, detail, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "105"})
	requireStoreOK(t, wire.CheckView(&metDetail))
	metChart := metDetail.Sections[1].Items[0]
	if len(metChart.Series) != 2 || metChart.Series[1].Tone != wire.TonePositive {
		t.Fatalf("met target chart series should use positive tone, got %+v", metChart.Series)
	}
	if stat := metDetail.Sections[1].Items[1].Stats[2]; stat.Tone != wire.TonePositive || !strings.Contains(stat.Detail, "¥6.00") {
		t.Fatalf("met target breakdown stat should show ¥6.00 below target: %+v", stat)
	}
	clearedDetail := act(t, h, nav, metDetail, wishlistTargetClearAction, nil)
	requireStoreOK(t, wire.CheckView(&clearedDetail))
	clearedChart := clearedDetail.Sections[1].Items[0]
	if clearedChart.Type != wire.ComponentChart || len(clearedChart.Series) != 1 || clearedChart.Series[0].Name != english.wishHistory.observedSeries {
		t.Fatalf("clearing target should leave single observed-price series: %+v", clearedChart)
	}
	if stat := clearedDetail.Sections[1].Items[1].Stats[2]; stat.Value != english.wishHistory.notSet {
		t.Fatalf("cleared target breakdown stat should say Not set: %+v", stat)
	}
}

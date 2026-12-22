package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSalePlanPrefersTargetsAndHonestPrices(t *testing.T) {
	now := time.Now().UTC()
	priced := func(id, units uint32, discount int) wishItem {
		return wishItem{AppID: id, PriceChecked: true, Price: &storePrice{Final: units, Currency: "USD", DiscountPercent: discount}}
	}
	foreign := priced(7, 100, 90)
	foreign.Price.Currency = "EUR"
	wishes := &wishList{Items: []wishItem{priced(1, 900, 95), priced(2, 200, 50), priced(3, 200, 50), priced(4, 200, 50), {AppID: 5, IsFree: true}, {AppID: 6}, foreign, priced(8, 0, 100)}, Store: map[uint32]storeBrowseItem{3: {BestPurchase: &storePurchaseOption{Original: "400"}}}}
	watches := &wishList{Items: []wishItem{priced(2, 200, 50), priced(9, 500, 0)}}
	targets := map[uint32]WishlistTarget{9: {AppID: 9, MaxUnits: 500, Currency: "USD"}, 1: {AppID: 1, MaxUnits: 999, Currency: "EUR"}}
	histories := map[uint32]PriceHistory{}
	for _, id := range []uint32{3, 4} {
		history := PriceHistory{}
		history.Observe(PriceSample{At: now.Add(-time.Hour), PriceQuote: PriceQuote{Currency: "USD", Final: 200}})
		history.Observe(PriceSample{At: now, PriceQuote: PriceQuote{Currency: "USD", Final: 200}})
		if id == 3 {
			history.ObservedLowestFinal = 300
		}
		histories[id] = history
	}
	for _, budget := range []uint32{1, 900, 2000, 4000} {
		plan := planSale(budget, "USD", targets, histories, now, reading[wishList]{Data: wishes}, reading[wishList]{Data: watches})
		var ids []uint32
		for _, pick := range plan.Picks {
			ids = append(ids, pick.Item.AppID)
		}
		want := map[uint32][]uint32{1: nil, 900: {9, 3, 4}, 2000: {9, 1, 3, 4, 2}, 4000: {9, 1, 3, 4, 2}}[budget]
		if !slices.Equal(ids, want) || plan.Total > budget || plan.Free != 2 || plan.Missing != 1 || plan.Foreign != 1 {
			t.Fatalf("budget %d: %+v", budget, plan)
		}
		if budget == 900 && (plan.Total != 900 || plan.Saved != 200 || plan.UnknownSavings != 1) {
			t.Fatalf("savings: %+v", plan)
		}
	}
	if plan := planSale(1000, "USD", targets, nil, now, reading[wishList]{Data: watches, Stale: true}); len(plan.Picks) != 0 || plan.Missing != 2 {
		t.Fatal("reused stale quotes")
	}
}

func TestSaleBudgetDSL(t *testing.T) {
	server := newFakeSteam(t, time.Second)
	steam := &app{}
	host := startPublicSteamHost(t, server, steam, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
	for _, version := range []int{12, 14, 15} {
		nav := dslNav(version, "en")
		list := detailActionView(t, steam, nav, viewAnswer(t, host, nav), openWishlistAction, nil)
		if !viewHasAction(&list, saleToggleAction) || findComponentByKey(list, "sale-amount") != nil {
			t.Fatal("planner not collapsed")
		}
		form := detailActionView(t, steam, nav, list, saleToggleAction, nil)
		calls := server.dataHit(storeBrowsePath)
		plan := detailActionView(t, steam, nav, form, salePlanAction, map[string]string{saleBudgetField: "5.00"})
		for _, view := range []wire.View{list, form, plan} {
			requireStoreOK(t, checkDSLVersion(view, version))
		}
		data, _ := json.Marshal(plan)
		contains(t, string(data), "USD", "$3.99", "$1.01", "-40%", "1 unpriced")
		if findComponentByKey(plan, "sale-pick-"+appIDText(firstApp)) == nil || server.dataHit(storeBrowsePath) != calls {
			t.Fatal("planner did not use loaded quotes")
		}
	}
}

func TestSaleBudgetFullListsAndRegionChange(t *testing.T) {
	now := time.Now().UTC()
	var games []wishItem
	for id := uint32(1); id <= maxWishlistItems+maxWishlistTargetsPerAccount; id++ {
		games = append(games, wishItem{AppID: id, Name: fmt.Sprintf("Game %d", id), PriceChecked: true, Price: &storePrice{Currency: "USD", Final: 100, DiscountPercent: 50}})
	}
	wishes := reading[wishList]{Data: &wishList{Items: games[:maxWishlistItems], Total: maxWishlistItems}}
	watches := reading[wishList]{Data: &wishList{Items: games[maxWishlistItems:], Total: maxWishlistTargetsPerAccount}}
	state := pageState{Tab: tabWishlist, SaleOpen: true, SaleBudget: uint32(len(games) * 100), SaleCurrency: "USD"}
	radar, _ := wishlistDealRadarSection(&english, wishes, nil, nil, now)
	official, _ := wishlistTabListSection(&english, wishes, &state, nil, nil, now)
	local := watchSection(&english, watches, &state, nil, nil, true, now)
	plan := saleBudgetSection(&english, &state, "USD", nil, nil, now, wishes, watches)
	view := wire.View{Title: "Steam", Sections: []wire.Section{*radar, plan, local, official}}
	for _, version := range []int{12, 14, 15} {
		requireStoreOK(t, checkDSLVersion(view, version))
	}
	if !viewHasAction(&view, "sale-next") || !viewHasAction(&view, "watch-next") || findComponentByKey(view, "sale-pick-13") != nil {
		t.Fatal("full lists were not paged")
	}
	state.SalePage = (len(games) - 1) / pageSize
	last := saleBudgetSection(&english, &state, "USD", nil, nil, now, wishes, watches)
	if findComponentByKey(wire.View{Sections: []wire.Section{last}}, fmt.Sprintf("sale-pick-%d", len(games))) == nil {
		t.Fatal("last watch missing from plan")
	}
	reset := saleBudgetSection(&english, &state, "CNY", nil, nil, now, wishes, watches)
	if state.SaleBudget != 0 || state.SalePage != 0 || reset.Footer != english.sale.changed {
		t.Fatal("region change silently reused the old budget")
	}
}

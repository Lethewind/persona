package market

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestExactPricesAndTargetCurrency(t *testing.T) {
	if units, ok := ParseUnits(" 42949672.95 "); !ok || units != math.MaxUint32 {
		t.Fatalf("maximum price: %d, %t", units, ok)
	}
	for _, raw := range []string{"42949672.96", "0.00", "-1", "1.001", "1e3"} {
		if _, ok := ParseUnits(raw); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	if DiscountPercent(math.MaxUint32, 1) != 100 || DiscountPercent(3, 1) != 67 || DiscountPercent(9, 10) != 0 {
		t.Fatal("incorrect discount rounding")
	}
	target := WishlistTarget{AppID: 7, Currency: "USD", UpdatedAt: time.Unix(100, 0)}
	if target.Validate() == nil {
		t.Fatal("accepted an empty target without a watch")
	}
	target.Watched = true
	if target.Validate() != nil || target.MetBy(&Price{Currency: "USD"}) {
		t.Fatal("a watch without a threshold must not trigger a target alert")
	}
	target.MaxUnits = 500
	if !target.MetBy(&Price{Currency: "USD", Final: 500}) || target.MetBy(&Price{Currency: "EUR", Final: 400}) {
		t.Fatal("incorrect target threshold or currency")
	}
	target.Currency = "usd"
	if target.Validate() == nil {
		t.Fatal("accepted lowercase currency")
	}
}

func TestObservedLowsAndCurrencyReset(t *testing.T) {
	var history PriceHistory
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	observe := func(day int, currency string, final uint32) Low {
		at := start.AddDate(0, 0, day)
		history.Observe(PriceSample{PriceQuote: PriceQuote{Currency: currency, Final: final}, At: at})
		return history.LatestLow(&Price{Currency: currency, Final: final}, at)
	}
	if observe(0, "USD", 500) != NoLow || observe(1, "USD", 400) != NewLow || observe(2, "USD", 400) != TiedLow {
		t.Fatalf("initial observation, price drop or tie misclassified: %+v", history)
	}
	if history.CompareLow(&Price{Currency: "USD", DiscountPercent: 100}, history.Latest.At) != NoLow || history.CompareLow(&Price{Currency: "USD", Final: 100}, start) != NoLow {
		t.Fatal("giveaways and future observations cannot establish a comparable low")
	}
	if observe(3, "EUR", 300) != NoLow || len(history.Samples) != 1 || history.ObservedLowestFinal != 300 {
		t.Fatalf("new currency did not reset the series: %+v", history)
	}
	observe(2, "USD", 200)
	if history.Latest.Currency != "EUR" || history.ObservedLowestFinal != 300 {
		t.Fatal("late quote replaced the new currency")
	}
}

func TestSalePlanStableOrderAndExclusions(t *testing.T) {
	priced := func(id, final uint32, discount int) SaleItem {
		return SaleItem{Item: WishItem{AppID: id, PriceChecked: true, Price: &Price{Currency: "USD", Final: final, DiscountPercent: discount}}}
	}
	foreign, stale := priced(5, 1, 90), priced(6, 2, 90)
	foreign.Item.Price.Currency, stale.Stale = "EUR", true
	offers := []SaleItem{priced(1, 500, 95), priced(2, 100, 50), priced(3, 100, 50), priced(4, 300, 0), foreign, stale, priced(7, 0, 100), priced(6, 2, 90)}
	offers[1].Original = "200"
	targets := map[uint32]WishlistTarget{4: {Currency: "USD", MaxUnits: 300}}
	plan := PlanSale(500, "USD", targets, nil, time.Unix(100, 0), offers)
	var ids []uint32
	for _, pick := range plan.Picks {
		ids = append(ids, pick.Item.AppID)
	}
	if !slices.Equal(ids, []uint32{4, 2, 3}) || plan.Total != 500 || plan.Saved != 100 || plan.UnknownSavings != 1 || plan.Free != 1 || plan.Missing != 1 || plan.Foreign != 1 {
		t.Fatalf("order: %v, plan: %+v", ids, plan)
	}
}

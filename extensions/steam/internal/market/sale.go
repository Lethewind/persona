package market

import (
	"cmp"
	"slices"
	"time"
)

type SaleItem struct {
	Item     WishItem
	Stale    bool
	Original string
}

type Pick struct {
	Item   WishItem
	Met    bool
	Low    Low
	Saving uint32
}

type Plan struct {
	Picks                                  []Pick
	Total                                  uint32
	Saved                                  uint64
	Free, Missing, Foreign, UnknownSavings int
}

func PlanSale(budget uint32, currency string, targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time, offers []SaleItem) Plan {
	var plan Plan
	var candidates []Pick
	seen := make(map[uint32]bool)
	for _, offer := range offers {
		item := offer.Item
		if seen[item.AppID] {
			continue
		}
		seen[item.AppID] = true
		price := item.Price
		switch {
		case offer.Stale:
			plan.Missing++
		case item.IsFree || price != nil && price.Final == 0:
			plan.Free++
		case !item.PriceChecked || price == nil || !ValidCurrency(price.Currency):
			plan.Missing++
		case price.Currency != currency:
			plan.Foreign++
		default:
			pick := Pick{Item: item, Met: targets[item.AppID].MetBy(price), Low: histories[item.AppID].LatestLow(price, now)}
			if original, ok := OriginalUnits(offer.Original, price.Final); ok {
				pick.Saving = original - price.Final
			}
			candidates = append(candidates, pick)
		}
	}
	slices.SortStableFunc(candidates, func(left, right Pick) int {
		if left.Met != right.Met {
			if left.Met {
				return -1
			}
			return 1
		}
		if order := cmp.Compare(right.Item.Price.DiscountPercent, left.Item.Price.DiscountPercent); order != 0 {
			return order
		}
		rank := [...]int{NoLow: 0, TiedLow: 1, NewLow: 2}
		return cmp.Compare(rank[right.Low], rank[left.Low])
	})
	for _, pick := range candidates {
		if pick.Item.Price.Final > budget-plan.Total {
			continue
		}
		plan.Total += pick.Item.Price.Final
		plan.Saved += uint64(pick.Saving)
		if pick.Saving == 0 && pick.Item.Price.DiscountPercent > 0 {
			plan.UnknownSavings++
		}
		plan.Picks = append(plan.Picks, pick)
	}
	return plan
}

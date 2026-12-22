package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/series"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	wishlistPollInterval = 6 * time.Hour
	wishlistDeliveryTTL  = 24 * time.Hour
	roundupMinDeals      = 3
	roundupTopDeals      = 5
	defaultDiscount      = 50
	maxTargetRules       = 20
	maxTargetText        = 640

	wishlistPriceKind    = "wishlist_price"
	wishlistGiveawayKind = "wishlist_giveaway"
	wishlistReleaseKind  = "wishlist_release"
	wishlistDemoKind     = "wishlist_demo"
	wishlistRoundupKind  = "wishlist_sale_roundup"
	wishlistDealsName    = "steam_wishlist_deals"
)

var wishlistDealsTool = wire.ConnectorTool{
	Name:        wishlistDealsName,
	Description: "Read current Steam wishlist discounts, target prices met, local price lows and limited-time giveaways in the selected Store region.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":50,"default":20}}}`),
}

func (s storeBrowseItem) releaseState(at time.Time) (state string, date uint32) {
	comingSoon := s.ComingSoon
	if r := s.Release; r != nil {
		if r.IsPreload || r.Limited || r.ComingSoon != nil && *r.ComingSoon {
			return "upcoming", 0
		}
		if comingSoon == nil {
			comingSoon = r.ComingSoon
		}
		date = r.SteamDate
	}
	if comingSoon != nil && *comingSoon || date != 0 && int64(date) > at.Unix() {
		return "upcoming", 0
	}
	if date != 0 || comingSoon != nil {
		return "released", date
	}
	return "", 0
}

func (s storeBrowseItem) demoIDs() []uint32 {
	ids := slices.Concat(s.Related.DemoIDs, s.Related.StandaloneIDs)
	for _, demos := range [][]storeDemo{s.Related.Demos, s.Related.Standalone} {
		for _, demo := range demos {
			ids = append(ids, demo.AppID)
		}
	}
	ids = slices.DeleteFunc(ids, func(id uint32) bool { return id == 0 || id == s.AppID })
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (s storeBrowseItem) promotion(p *storePrice, at time.Time) (giveaway bool, end uint32) {
	option := s.BestPurchase
	now := at.Unix()
	freeToKeep := option != nil && option.IsFreeToKeep
	if freeToKeep && (option.FreeToKeepEnd == 0 || int64(option.FreeToKeepEnd) > now) {
		return true, option.FreeToKeepEnd
	}
	if p == nil || p.DiscountPercent == 0 {
		return false, 0
	}
	weekend := s.FreeWeekend
	if p.DiscountPercent == 100 && p.Final == 0 && !s.IsFree && !freeToKeep &&
		(weekend == nil || int64(weekend.Start) > now || weekend.End != 0 && int64(weekend.End) <= now) {
		giveaway = true
	}
	if option != nil {
		for _, discount := range option.Discounts {
			if int64(discount.End) > now && (end == 0 || discount.End < end) {
				end = discount.End
			}
		}
	}
	return giveaway, end
}

type wishlistTargetKey struct {
	AppID    uint32
	Currency string
}

func (c config) wishlistTargets() map[wishlistTargetKey]uint32 {
	if len(c.WishlistTargetPrices) > maxTargetText {
		return nil
	}
	rules := strings.SplitN(c.WishlistTargetPrices, ",", maxTargetRules+1)
	if len(rules) > maxTargetRules {
		return nil
	}
	targets := make(map[wishlistTargetKey]uint32)
	for _, rule := range rules {
		parts := strings.Split(strings.TrimSpace(rule), ":")
		if len(parts) != 3 || len(parts[1]) != 3 || strings.Trim(parts[1], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			continue
		}
		id, idErr := strconv.ParseUint(parts[0], 10, 32)
		amount, priceErr := strconv.ParseUint(parts[2], 10, 32)
		if idErr == nil && id != 0 && priceErr == nil {
			targets[wishlistTargetKey{uint32(id), parts[1]}] = uint32(amount)
		}
	}
	return targets
}

func (c config) wishlistTrigger(trigger string) bool {
	return c.WishlistEventTriggers == nil || slices.Contains(c.WishlistEventTriggers, trigger)
}

type wishlistItemState struct {
	Seen        time.Time `json:"seen"`
	PriceAt     time.Time `json:"price_at,omitzero"`
	SaleStarted time.Time `json:"sale_started,omitzero"`
	SaleEnd     uint32    `json:"sale_end,omitempty"`
	Giveaway    bool      `json:"giveaway,omitempty"`
	Release     string    `json:"release,omitempty"`
}

type wishlistWatchState struct {
	Namespace string                       `json:"namespace"`
	Items     map[uint32]wishlistItemState `json:"items"`
	Roundup   time.Time                    `json:"roundup,omitzero"`
}

func (s *wishlistItemState) observeSale(at time.Time, selling, checked bool, end uint32) {
	if selling {
		if s.SaleStarted.IsZero() || end != 0 && s.SaleEnd != 0 && int64(s.SaleEnd) <= at.Unix() {
			s.SaleStarted, s.SaleEnd = at, 0
		}
		if end != 0 {
			s.SaleEnd = end
		}
	} else if checked {
		s.SaleStarted, s.SaleEnd = time.Time{}, 0
	}
}

type wishlistDeal struct {
	wishItem
	Giveaway bool   `json:"giveaway,omitempty"`
	NewLow   bool   `json:"observed_new_low,omitempty"`
	TiedLow  bool   `json:"observed_tied_low,omitempty"`
	Target   bool   `json:"target_price_met,omitempty"`
	URL      string `json:"url,omitempty"`
}

func (d wishlistDeal) paidDiscount() bool {
	return !d.Giveaway && d.Price != nil && d.Price.Final > 0 && d.Price.DiscountPercent > 0 && d.Price.DiscountPercent < 100
}

func (deal *wishlistDeal) evaluateLow(history PriceHistory, after, at time.Time) {
	low := history.CompareLow(deal.Price, at)
	unseenDrop := !after.IsZero() && history.ObservedLowestImproved && history.ObservedLowestAt.After(after)
	if low == market.TiedLow && unseenDrop && history.Latest.Final == deal.Price.Final {
		low = market.NewLow
	}
	deal.NewLow, deal.TiedLow = low == market.NewLow, low == market.TiedLow
}

func compareWishlistDeals(a, b wishlistDeal) int {
	if a.Giveaway != b.Giveaway {
		if a.Giveaway {
			return -1
		}
		return 1
	}
	if a.NewLow != b.NewLow {
		if a.NewLow {
			return -1
		}
		return 1
	}
	if byDiscount := cmp.Compare(b.discount(), a.discount()); byDiscount != 0 {
		return byDiscount
	}
	return cmp.Compare(a.AppID, b.AppID)
}

func (d wishlistDeal) discount() int {
	if d.Price == nil {
		return 0
	}
	return d.Price.DiscountPercent
}

type wishlistCandidate struct {
	kind, key, version string
	ends               uint32
	thing              wire.ConnectorInboxThing
}

type wishlistDelivery struct {
	Thing wire.ConnectorInboxThing `json:"thing"`
	Until time.Time                `json:"until"`
}

type wishlistInbox struct {
	scope      string
	deliveries []wishlistDelivery
}

func (t *text) wishlistNotice(kind, key, version string, ends uint32, item wishItem, preview string) wishlistCandidate {
	label := t.inboxPrice
	switch kind {
	case wishlistGiveawayKind:
		label = t.inboxGiveaway
	case wishlistReleaseKind:
		label = t.inboxRelease
	case wishlistDemoKind:
		label = t.inboxDemo
	}
	name := item.Name
	if name == "" {
		name = fmt.Sprintf(t.game, item.AppID)
	}
	return wishlistCandidate{kind: kind, key: key, version: version, ends: ends, thing: wire.ConnectorInboxThing{
		Kind: kind, Label: label, Title: name + " · " + label, Sender: "Steam", Preview: preview, URL: storeLink(item.AppID),
		Tier: wire.ConnectorTierAction, Extra: &wire.ConnectorThingExtra{RuleTier: wire.ConnectorTierAction},
	}}
}

func (t *text) wishlistPrice(deal wishlistDeal) string {
	p := deal.Price
	price := p.FinalFormatted
	if price == "" {
		price = fmt.Sprintf(t.inboxUnits, p.Final, p.Currency)
	}
	if p.DiscountPercent > 0 {
		price += " · " + fmt.Sprintf(t.discount, p.DiscountPercent)
	}
	return price
}

func (t *text) wishlistRoundup(country string, started time.Time, total int, deals []wishlistDeal) wishlistCandidate {
	top := deals[:min(len(deals), roundupTopDeals)]
	preview := fmt.Sprintf(t.inboxTop, total, country, len(top))
	rows := make([]string, 0, len(top))
	for i, deal := range top {
		name := deal.Name
		if name == "" {
			name = fmt.Sprintf(t.game, deal.AppID)
		}
		price := t.wishlistPrice(deal)
		if deal.NewLow {
			price += " · " + t.inboxNewLow
		} else if deal.TiedLow {
			price += " · " + t.wishRadar.tiedLowBadge
		}
		rows = append(rows, fmt.Sprintf("%d. %s · %s · %s", i+1, name, price, storeLink(deal.AppID)))
	}
	return wishlistCandidate{kind: wishlistRoundupKind, key: "deals", version: started.Format(time.RFC3339Nano), thing: wire.ConnectorInboxThing{
		Kind: wishlistRoundupKind, Label: t.inboxRoundup, Title: t.inboxRoundup, Sender: "Steam",
		Preview: preview, Context: strings.Join(rows, "\n"), URL: storeBase + "/specials/",
		Tier: wire.ConnectorTierAction, Extra: &wire.ConnectorThingExtra{RuleTier: wire.ConnectorTierAction},
	}}
}

func (state *wishlistWatchState) candidates(cfg config, country string, t *text, at, previous time.Time, list *wishList, complete bool, history map[uint32]PriceHistory, targets map[wishlistTargetKey]uint32) []wishlistCandidate {
	threshold := enabledLimit(true, cfg.WishlistDiscountThreshold, defaultDiscount, 100)
	if targets == nil {
		targets = cfg.wishlistTargets()
	}
	var targetAlerts, giveaways, releasesAndDemos, priceAlerts, saleAlerts []wishlistCandidate
	var roundupDeals []wishlistDeal
	var saleCount, uncertainSales int
	var ongoingSale bool
	for _, item := range list.Items {
		id := appIDText(item.AppID)
		meta := list.Store[item.AppID]
		old := state.Items[item.AppID]
		giveaway, ends := meta.promotion(item.Price, at)
		deal := wishlistDeal{wishItem: item, Giveaway: giveaway}
		if p := item.Price; p != nil {
			if cfg.wishlistTrigger("local_low") {
				deal.evaluateLow(history[item.AppID], old.PriceAt, at)
			}
			target, ok := targets[wishlistTargetKey{item.AppID, p.Currency}]
			deal.Target = ok && p.Final <= target
			old.PriceAt = at
		}
		sale := deal.paidDiscount()
		checked := item.Price != nil && item.Price.DiscountPercent == 0
		old.observeSale(at, sale || giveaway, checked, ends)
		if giveaway || sale || checked {
			old.Giveaway = giveaway
		}
		old.Seen = at
		window := old.SaleStarted.Format(time.RFC3339Nano)
		if sale {
			saleCount++
			if !deal.Target {
				roundupDeals = append(roundupDeals, deal)
			}
			ongoingSale = ongoingSale || !old.SaleStarted.After(previous)
		} else if item.Price == nil && !old.Giveaway && !old.SaleStarted.IsZero() && (old.SaleEnd == 0 || int64(old.SaleEnd) > at.Unix()) {
			uncertainSales++
		}
		if giveaway && cfg.wishlistTrigger("giveaway") {
			giveaways = append(giveaways, t.wishlistNotice(wishlistGiveawayKind, id, window, ends, item, t.inboxGiveawayHint))
		}
		if release, date := meta.releaseState(at); release != "" {
			if cfg.wishlistTrigger("release") && old.Release == "upcoming" && release == "released" {
				version := strconv.FormatUint(uint64(date), 10)
				releasesAndDemos = append(releasesAndDemos, t.wishlistNotice(wishlistReleaseKind, id, version, 0, item, t.inboxReleaseHint))
			}
			old.Release = release
		}
		if cfg.wishlistTrigger("demo") {
			for _, demo := range meta.demoIDs() {
				releasesAndDemos = append(releasesAndDemos, t.wishlistNotice(wishlistDemoKind, id, appIDText(demo), 0, item, t.inboxDemoHint))
			}
		}
		state.Items[item.AppID] = old

		p := deal.Price
		if p == nil || giveaway || p.DiscountPercent == 100 {
			continue
		}
		var reasons []string
		if sale && cfg.wishlistTrigger("discount") && p.DiscountPercent >= threshold {
			reasons = append(reasons, fmt.Sprintf(t.inboxThreshold, threshold))
		}
		if deal.Target {
			reasons = append(reasons, t.inboxTarget)
		}
		if deal.NewLow {
			reasons = append(reasons, t.inboxNewLow)
		} else if deal.TiedLow && len(reasons) > 0 {
			reasons = append(reasons, t.wishRadar.tiedLowBadge)
		}
		if len(reasons) != 0 {
			key := fmt.Sprintf("%s/%s/%d", id, p.Currency, p.Final)
			candidate := t.wishlistNotice(wishlistPriceKind, key, window, ends, item, t.wishlistPrice(deal)+" · "+strings.Join(reasons, " · "))
			if deal.Target {
				targetAlerts = append(targetAlerts, candidate)
			} else if sale {
				saleAlerts = append(saleAlerts, candidate)
			} else {
				priceAlerts = append(priceAlerts, candidate)
			}
		}
	}
	trimOldest(state.Items, maxPriceHistories, func(item wishlistItemState) time.Time { return item.Seen })

	if cfg.AllowsSaleRoundup() && saleCount >= roundupMinDeals && len(roundupDeals) > 0 {
		if state.Roundup.IsZero() || !ongoingSale {
			state.Roundup = at
		}
		slices.SortFunc(roundupDeals, compareWishlistDeals)
		giveaways = append(giveaways, t.wishlistRoundup(country, state.Roundup, saleCount, roundupDeals))
		saleAlerts = nil
	}
	if complete && saleCount+uncertainSales < roundupMinDeals {
		state.Roundup = time.Time{}
	}
	return slices.Concat(targetAlerts, giveaways, releasesAndDemos, saleAlerts, priceAlerts)
}

func (s *EventCursorStore) observeWishlist(id, country string, cfg config, t *text, at time.Time, list *wishList, complete bool, histories map[uint32]PriceHistory, targets map[wishlistTargetKey]uint32) (out []wishlistDelivery, created int, err error) {
	limit := cfg.InboxEventLimit()
	if limit == 0 {
		return nil, 0, nil
	}
	scope, err := priceScope(id, country)
	if err != nil {
		return nil, 0, err
	}
	at = at.UTC()
	if !series.ValidTime(at) {
		return nil, 0, fmt.Errorf("invalid Steam wishlist observation time")
	}
	// Reserve the daily budget and save the observation and replayable rows in the same transaction.
	err = s.file.Update(func(entries map[string]eventCursorRecord) (bool, error) {
		saved := entries[scope]
		if at.Before(saved.SeenAt) {
			out = wishlistDeliveries(entries, id, country, at)
			return false, nil
		}
		var state wishlistWatchState
		if saved.Wishlist != nil && saved.Wishlist.Namespace != "" && saved.Wishlist.Items != nil {
			state = *saved.Wishlist
			state.Items = maps.Clone(state.Items)
		} else {
			state = wishlistWatchState{Namespace: rand.Text(), Items: make(map[uint32]wishlistItemState)}
		}
		candidates := state.candidates(cfg, country, t, at, saved.SeenAt, list, complete, histories, targets)
		keys := make([]string, len(candidates))
		for i, event := range candidates {
			key, err := eventCursorKey(id, event.kind, country+"/"+event.key, event.version)
			if err != nil {
				return false, err
			}
			keys[i] = key
		}
		pruneEventCursors(entries, at)
		day := series.UTCDay(at)
		accountPrefix := id + "\x00"
		remaining, today := limit, 0
		for key, entry := range entries {
			if !entry.SentAt.Before(day) {
				today++
				if strings.HasPrefix(key, accountPrefix) {
					remaining--
				}
			}
		}
		remaining = min(remaining, maxEventCursors-1-today)
		for i, event := range candidates {
			key := keys[i]
			if existing, ok := entries[key]; ok {
				existing.SeenAt = at
				entries[key] = existing
				continue
			}
			if remaining <= 0 {
				continue
			}
			delivery := event.delivery(state.Namespace, key[len(accountPrefix):], at)
			entries[key] = eventCursorRecord{SentAt: at, Delivery: &delivery}
			remaining--
			created++
		}
		// Reserve today's cursors and the current observation within the store's size bound.
		delete(entries, scope)
		trimOldest(entries, maxEventCursors-1, func(r eventCursorRecord) time.Time {
			if !r.SentAt.Before(day) {
				return r.SentAt.Add(eventCursorTTL)
			}
			return r.lastSeen()
		})
		entries[scope] = eventCursorRecord{SeenAt: at, Wishlist: &state}
		out = wishlistDeliveries(entries, id, country, at)
		return true, nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out, created, nil
}

func wishlistDeliveries(entries map[string]eventCursorRecord, id, country string, at time.Time) []wishlistDelivery {
	var out []wishlistDelivery
	for key, entry := range entries {
		if entry.Delivery == nil || !at.Before(entry.Delivery.Until) || !strings.HasPrefix(key, id+"\x00") {
			continue
		}
		parts := strings.SplitN(key, "\x00", 4)
		if len(parts) == 4 && strings.HasPrefix(parts[2], country+"/") {
			out = append(out, *entry.Delivery)
		}
	}
	slices.SortFunc(out, func(a, b wishlistDelivery) int {
		if order := b.Thing.At.Compare(a.Thing.At); order != 0 {
			return order
		}
		return strings.Compare(a.Thing.Thread, b.Thing.Thread)
	})
	return out
}

func (event wishlistCandidate) delivery(namespace, key string, at time.Time) wishlistDelivery {
	thing := event.thing
	hash := sha256.Sum256([]byte(namespace + "\x00" + key))
	thing.Thread = fmt.Sprintf("wishlist:%x", hash[:16])
	thing.At, thing.Last = at, at.Format(time.RFC3339Nano)
	until := at.Add(wishlistDeliveryTTL)
	if event.ends != 0 {
		if ends := time.Unix(int64(event.ends), 0).UTC(); ends.Before(until) {
			until = ends
		}
	}
	return wishlistDelivery{Thing: thing, Until: until}
}

func (d *steamData) startWishlistInbox(hub *ext.Hub, t *text) {
	if !d.config.AllowsInboxEvents() || d.setup != "" {
		return
	}
	d.cache.work.jobs().Start(func(ctx context.Context) {
		ticker := time.NewTicker(wishlistPollInterval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			d.scanWishlistInbox(ctx, t, func() { _ = hub.ConnectorChanged(extensionID, wire.ConnectorScopeInbox) })
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (d *steamData) readWishlistSignals(ctx context.Context, t *text, includeWatches bool) (id, country string, list *wishList, issue problem) {
	p := d.account(ctx, profileTTL, true)
	id, issue = d.wishlistID(p)
	country = d.storeCountry(ctx, id)
	if p.Stale {
		return id, country, nil, p.Issue
	}
	if issue != "" {
		return id, country, nil, issue
	}
	list, issue = d.client.wishlist(ctx, id, country, t.storeLanguage)
	if includeWatches {
		watches := d.localWatches(ctx, id, country, t.storeLanguage, p, reading[wishList]{Data: list, Issue: issue}, true)
		if watches.Data != nil && !watches.Stale {
			if list == nil {
				list = &wishList{Store: make(map[uint32]storeBrowseItem)}
			}
			list.Items = append(list.Items, watches.Data.Items...)
			list.Total += watches.Data.Total
			list.Checked += watches.Data.Checked
			maps.Copy(list.Store, watches.Data.Store)
		}
		issue = cmp.Or(issue, watches.Issue)
	}
	if list != nil {
		for i := range list.Items {
			item := &list.Items[i]
			item.Name = redactCredentials(item.Name, id)
			if item.Price != nil {
				item.Price.FinalFormatted = redactCredentials(item.Price.FinalFormatted, id)
			}
		}
	}
	return id, country, list, issue
}

func (d *steamData) scanWishlistInbox(ctx context.Context, t *text, notify func()) {
	if !d.config.AllowsInboxEvents() || d.setup != "" || ctx.Err() != nil {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, readBudget)
	id, country, list, issue := d.readWishlistSignals(readCtx, t, true)
	cancel()
	if ctx.Err() != nil {
		return
	}
	scope := id + "/" + country
	if list == nil {
		previous := d.inbox.Load()
		if !issue.temporary() || id != "" && previous != nil && previous.scope != scope {
			d.inbox.Store(nil)
		}
		return
	}
	at := d.wishes.Now().UTC()
	quotes := wishlistQuotes(list)
	history, _ := d.stores.prices.Histories(id, country, slices.Collect(maps.Keys(quotes))...)
	targets := d.resolvedWishlistTargets(id)
	deliveries, created, err := d.stores.cursors.observeWishlist(id, country, d.config, t, at, list, issue == "" && list.Total == len(list.Items), history, targets)
	if err != nil {
		d.inbox.Store(nil)
		return
	}
	_ = d.stores.prices.Observe(id, country, at, quotes)
	d.inbox.Store(&wishlistInbox{scope: scope, deliveries: deliveries})
	if created != 0 && ctx.Err() == nil {
		notify()
	}
}

func (a *app) collectWishlistInbox() wire.ConnectorCollectResult {
	d := a.steamData
	if !d.config.AllowsInboxEvents() {
		return wire.ConnectorCollectResult{}
	}
	var out wire.ConnectorCollectResult
	if inbox := d.inbox.Load(); inbox != nil {
		at := d.wishes.Now()
		for _, event := range inbox.deliveries {
			if at.Before(event.Until) && (d.config.AllowsSaleRoundup() || event.Thing.Kind != wishlistRoundupKind) {
				thing := event.Thing
				thing.Rules = a.triageRules
				out.Things = append(out.Things, thing)
			}
		}
	}
	return out
}

func (a *app) wishlistDeals(ctx context.Context, raw json.RawMessage) (map[string]any, error) {
	args := struct {
		Limit int `json:"limit"`
	}{Limit: defaultToolLimit}
	if !decodeArgs(raw, &args) || args.Limit < 1 || args.Limit > maxToolLimit {
		return nil, invalid("Use a limit from 1 to 50.")
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	d := a.steamData
	t := textFor(a.locale)
	id, country, list, issue := d.readWishlistSignals(ctx, t, false)
	out := map[string]any{"available": false, "country_code": country}
	describeReading(out, "wishlist", reading[wishList]{Issue: issue}, t)
	if list == nil {
		return out, nil
	}
	at := d.wishes.Now().UTC()
	quotes := wishlistQuotes(list)
	histories, _ := d.stores.prices.Histories(id, country, slices.Collect(maps.Keys(quotes))...)
	targets := d.resolvedWishlistTargets(id)
	deals := make([]wishlistDeal, 0)
	for _, item := range list.Items {
		giveaway, _ := list.Store[item.AppID].promotion(item.Price, at)
		deal := wishlistDeal{wishItem: item, Giveaway: giveaway, URL: storeLink(item.AppID)}
		if p := item.Price; p != nil && p.DiscountPercent < 100 {
			deal.evaluateLow(histories[item.AppID], time.Time{}, at)
			target, ok := targets[wishlistTargetKey{item.AppID, p.Currency}]
			deal.Target = ok && p.Final <= target
		}
		if deal.Giveaway || deal.NewLow || deal.Target || deal.paidDiscount() {
			deals = append(deals, deal)
		}
	}
	if ctx.Err() == nil {
		_ = d.stores.prices.Observe(id, country, at, quotes)
	}
	slices.SortFunc(deals, compareWishlistDeals)
	out["available"], out["wishlist_count"], out["prices_checked"] = true, list.Total, list.Checked
	out["matched_count"], out["truncated"] = len(deals), list.Total > len(list.Items) || len(deals) > args.Limit
	out["deals"] = deals[:min(len(deals), args.Limit)]
	return out, nil
}

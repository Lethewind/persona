package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	watchAddAction    = "price-watch-add"
	watchSaveAction   = "price-watch-save"
	watchRemoveAction = "price-watch-remove"
	watchEditPrefix   = "watch-edit-"
	watchRemovePrefix = "watch-remove-"
)

func (d *steamData) setPriceWatch(scope string, appID uint32, currency string, enabled bool) error {
	return d.stores.targets.edit(scope, appID, func(current WishlistTarget) (*WishlistTarget, error) {
		if current.MaxUnits == 0 {
			if !enabled {
				return nil, nil
			}
			current.Currency = currency
		}
		current.Watched, current.UpdatedAt = enabled, d.wishlistNow()
		return &current, nil
	})
}

func watchIDs(targets map[uint32]WishlistTarget) []uint32 {
	var ids []uint32
	for id, target := range targets {
		if target.Watched {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func activeWatchIDs(targets map[uint32]WishlistTarget, wishes *wishList, wishesFresh bool, library *gameList, libraryFresh bool, onConfirmed func(uint32)) []uint32 {
	ids := watchIDs(targets)
	if len(ids) == 0 {
		return nil
	}
	duplicates := make(map[uint32]bool)
	if wishes != nil {
		for _, item := range wishes.Items {
			duplicates[item.AppID] = wishesFresh
		}
	}
	if library != nil && libraryFresh {
		for _, game := range library.Games {
			duplicates[game.AppID] = true
		}
	}
	return slices.DeleteFunc(ids, func(id uint32) bool {
		confirmed, duplicate := duplicates[id]
		if confirmed && onConfirmed != nil {
			onConfirmed(id)
		}
		return duplicate
	})
}

func watchCacheKey(scope, country, language string, ids []uint32) string {
	return cache.KeyedName("watch", fmt.Sprintf("%s/%s/%s/%v", scope, country, language, ids))
}

func (d *steamData) localWatches(ctx context.Context, scope, country, language string, profile reading[player], wishes reading[wishList], refresh bool) reading[wishList] {
	targets, err := d.stores.targets.List(scope)
	if err != nil {
		return reading[wishList]{Issue: problemWishlistTargetStore}
	}
	if len(watchIDs(targets)) == 0 {
		return reading[wishList]{}
	}
	var library reading[gameList]
	if d.hasKey() && profile.Data != nil {
		readCtx, cancel := context.WithTimeout(ctx, detailSupplementBudget)
		library = d.ownedGames(readCtx, profile, refresh)
		cancel()
	}
	ids := activeWatchIDs(targets, wishes.Data, !wishes.Stale, library.Data, !library.Stale, func(id uint32) {
		_ = d.setPriceWatch(scope, id, "", false)
	})
	if len(ids) == 0 {
		return reading[wishList]{}
	}
	key := watchCacheKey(scope, country, language, ids)
	refresh = refresh && d.storeBrowse.Peek(key, retryDelay) == nil
	read := d.storeBrowse.Read(ctx, key, wishlistTTL, refresh, func(ctx context.Context) (*map[uint32]storeBrowseItem, problem) {
		items, issue := d.client.browseStore(ctx, ids, country, language, storeDataRequest{BestPurchase: true, Release: true, Assets: true})
		return &items, issue
	})
	return d.watchQuotes(ids, country, read)
}

func (d *steamData) watchQuotes(ids []uint32, country string, read reading[map[uint32]storeBrowseItem]) reading[wishList] {
	list := &wishList{Total: len(ids)}
	for _, id := range ids {
		list.Items = append(list.Items, wishItem{AppID: id})
	}
	if read.Data != nil {
		read.Issue = d.client.fillWishlist(list, *read.Data, country, read.Issue)
	}
	return reading[wishList]{Data: list, Issue: read.Issue, Stale: read.Stale, At: read.At}
}

func watchSection(t *text, watches reading[wishList], st *pageState, targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, alerts bool, now time.Time) wire.Section {
	section := wire.Section{Key: "price-watch", Title: t.wishTarget.watchList, Icon: wire.NavIconBell, Footer: t.message(watches.Issue, watches.Stale)}
	if !alerts {
		section.Footer = joinText(section.Footer, t.wishTarget.watchOff)
	}
	start, end := window(len(watches.Data.Items), &st.WatchPage)
	for _, item := range watches.Data.Items[start:end] {
		id := appIDText(item.AppID)
		target, hasTarget := targets[item.AppID]
		row := wishlistRowWithSignals(t, item, target, hasTarget, wishlistItemSignals(item, watches.Data.Store, histories, now))
		row.Key = "watch-" + id
		row.Action = &wire.Action{ID: openStorePagePrefix + id}
		row.Actions = []wire.RowAction{
			{Title: t.wishTarget.editBtn, Icon: wire.NavIconMoney, Action: wire.Action{ID: watchEditPrefix + id}},
			{Title: t.wishTarget.watchRemove, Icon: wire.NavIconBell, Action: wire.Action{ID: watchRemovePrefix + id}},
		}
		section.Items = append(section.Items, row)
	}
	addPager(t, &section, "watch", start, end, len(watches.Data.Items))
	return section
}

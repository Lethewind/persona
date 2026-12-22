package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
)

const (
	maxWishlistTargetsPerAccount = 200
	maxWishlistTargetsTotal      = 2_000
	publicTargetScope            = "public"

	problemWishlistTargetStore problem = "wishlist_target_store_unavailable"
)

// WishlistTargetStore persists per-account wishlist target prices atomically under steam-store-v1.
type WishlistTargetStore struct {
	file *local.File[WishlistTarget]
}

func NewWishlistTargetStore(dataDir string) *WishlistTargetStore {
	return &WishlistTargetStore{file: local.New[WishlistTarget](dataDir, "wishlist-targets")}
}

func validTargetScope(scope string) bool {
	return validSteamID(scope) || scope == publicTargetScope
}

func wishlistTargetStoreKey(steamID string, appID uint32) (string, error) {
	if !validTargetScope(steamID) || appID == 0 {
		return "", errors.New("wishlist target requires a SteamID64 or public scope and AppID")
	}
	return steamID + "/" + appIDText(appID), nil
}

func (s *WishlistTargetStore) Get(steamID string, appID uint32) (WishlistTarget, bool, error) {
	key, err := wishlistTargetStoreKey(steamID, appID)
	if err != nil {
		return WishlistTarget{}, false, err
	}
	var target WishlistTarget
	var exists bool
	err = s.file.View(func(entries map[string]WishlistTarget) {
		target, exists = entries[key]
	})
	if err != nil || !exists {
		return WishlistTarget{}, false, err
	}
	if target.AppID == 0 {
		target.AppID = appID
	}
	if err := target.Validate(); err != nil {
		return WishlistTarget{}, false, err
	}
	return target, true, nil
}

func (s *WishlistTargetStore) List(steamID string) (map[uint32]WishlistTarget, error) {
	if !validTargetScope(steamID) {
		return nil, errors.New("wishlist targets require a SteamID64 or public scope")
	}
	prefix := steamID + "/"
	out := make(map[uint32]WishlistTarget)
	var invalidErr error
	err := s.file.View(func(entries map[string]WishlistTarget) {
		for key, target := range entries {
			idText, ok := strings.CutPrefix(key, prefix)
			if !ok {
				continue
			}
			appID, parseErr := strconv.ParseUint(idText, 10, 32)
			if parseErr != nil || appID == 0 {
				continue
			}
			if target.AppID == 0 {
				target.AppID = uint32(appID)
			}
			if target.Validate() != nil || target.AppID != uint32(appID) {
				invalidErr = errors.New("invalid Steam wishlist target record")
				return
			}
			out[uint32(appID)] = target
		}
	})
	if err != nil {
		return nil, err
	}
	if invalidErr != nil {
		return nil, invalidErr
	}
	return out, nil
}

func (s *WishlistTargetStore) Set(steamID string, target WishlistTarget) error {
	target.UpdatedAt = target.UpdatedAt.UTC()
	if err := target.Validate(); err != nil {
		return err
	}
	return s.edit(steamID, target.AppID, func(WishlistTarget) (*WishlistTarget, error) {
		next := target
		return &next, nil
	})
}

func (s *WishlistTargetStore) Delete(steamID string, appID uint32) error {
	return s.edit(steamID, appID, func(WishlistTarget) (*WishlistTarget, error) {
		return nil, nil
	})
}

func (s *WishlistTargetStore) ClearAccount(steamID string) error {
	if !validTargetScope(steamID) {
		return errors.New("wishlist targets require a SteamID64 or public scope")
	}
	prefix := steamID + "/"
	return s.file.Update(func(entries map[string]WishlistTarget) (bool, error) {
		changed := false
		for key := range entries {
			if strings.HasPrefix(key, prefix) {
				delete(entries, key)
				changed = true
			}
		}
		return changed, nil
	})
}

func (s *WishlistTargetStore) edit(steamID string, appID uint32, change func(WishlistTarget) (*WishlistTarget, error)) error {
	key, err := wishlistTargetStoreKey(steamID, appID)
	if err != nil {
		return err
	}
	prefix := steamID + "/"
	return s.file.Update(func(entries map[string]WishlistTarget) (bool, error) {
		current, exists := entries[key]
		next, err := change(current)
		if err != nil {
			return false, err
		}
		if next == nil {
			delete(entries, key)
			return exists, nil
		}
		target := *next
		target.AppID = appID
		target.UpdatedAt = target.UpdatedAt.UTC()
		if err := target.Validate(); err != nil {
			return false, err
		}
		if !exists {
			if len(entries) >= maxWishlistTargetsTotal {
				return false, errors.New("Steam wishlist target store is full")
			}
			accountCount := 0
			for existingKey := range entries {
				if strings.HasPrefix(existingKey, prefix) {
					accountCount++
				}
			}
			if accountCount >= maxWishlistTargetsPerAccount {
				return false, fmt.Errorf("Steam wishlist target limit of %d per account reached", maxWishlistTargetsPerAccount)
			}
		}
		entries[key] = target
		return true, nil
	})
}

func formatPriceInput(units uint32) string {
	return fmt.Sprintf("%d.%02d", units/100, units%100)
}

func formatCurrencyAmount(currency string, units uint32) string {
	return formatCurrencyUnits64(currency, uint64(units))
}

func wishlistTargetCurrency(price *storePrice, country string) string {
	if price != nil && market.ValidCurrency(price.Currency) {
		return price.Currency
	}
	return storeCurrency(country)
}

// resolvedWishlistTargets combines per-account local targets with any legacy
// wishlist_target_prices config rules. Local targets take precedence per AppID.
func (d *steamData) resolvedWishlistTargets(steamID string) map[wishlistTargetKey]uint32 {
	merged := make(map[wishlistTargetKey]uint32)
	for key, amount := range d.config.wishlistTargets() {
		merged[key] = amount
	}
	if d.stores.targets == nil || !validSteamID(steamID) {
		return merged
	}
	local, err := d.stores.targets.List(steamID)
	if err != nil {
		return merged
	}
	for appID, target := range local {
		if target.MaxUnits == 0 {
			continue
		}
		for key := range merged {
			if key.AppID == appID {
				delete(merged, key)
			}
		}
		merged[wishlistTargetKey{AppID: appID, Currency: target.Currency}] = target.MaxUnits
	}
	return merged
}

func (d *steamData) legacyWishlistTarget(appID uint32, preferredCurrency string) (WishlistTarget, bool) {
	legacy := d.config.wishlistTargets()
	if len(legacy) == 0 {
		return WishlistTarget{}, false
	}
	if preferredCurrency != "" {
		if amount, ok := legacy[wishlistTargetKey{AppID: appID, Currency: preferredCurrency}]; ok && amount > 0 {
			return WishlistTarget{AppID: appID, Currency: preferredCurrency, MaxUnits: amount}, true
		}
	}
	var currencies []string
	for key, amount := range legacy {
		if key.AppID == appID && amount > 0 {
			currencies = append(currencies, key.Currency)
		}
	}
	if len(currencies) == 0 {
		return WishlistTarget{}, false
	}
	slices.SortFunc(currencies, cmp.Compare[string])
	currency := currencies[0]
	return WishlistTarget{AppID: appID, Currency: currency, MaxUnits: legacy[wishlistTargetKey{AppID: appID, Currency: currency}]}, true
}

func (d *steamData) effectiveWishlistTarget(steamID, country string, item *wishItem) (target WishlistTarget, ok, isLocal bool, err error) {
	if item == nil || item.AppID == 0 {
		return WishlistTarget{}, false, false, nil
	}
	if d.stores.targets != nil && validSteamID(steamID) {
		local, found, getErr := d.stores.targets.Get(steamID, item.AppID)
		if getErr != nil {
			return WishlistTarget{}, false, false, getErr
		}
		if found && local.MaxUnits > 0 {
			return local, true, true, nil
		}
	}
	preferred := wishlistTargetCurrency(item.Price, country)
	if legacy, found := d.legacyWishlistTarget(item.AppID, preferred); found {
		return legacy, true, false, nil
	}
	return WishlistTarget{}, false, false, nil
}

func (d *steamData) effectiveWishlistTargetsForView(steamID, country string, items []wishItem) (map[uint32]WishlistTarget, problem) {
	out := make(map[uint32]WishlistTarget)
	var local map[uint32]WishlistTarget
	if d.stores.targets != nil && validTargetScope(steamID) {
		var err error
		local, err = d.stores.targets.List(steamID)
		if err != nil {
			return nil, problemWishlistTargetStore
		}
	}
	for i := range items {
		item := &items[i]
		if target := local[item.AppID]; target.MaxUnits > 0 {
			out[item.AppID] = target
			continue
		}
		preferred := wishlistTargetCurrency(item.Price, country)
		if legacy, ok := d.legacyWishlistTarget(item.AppID, preferred); ok {
			out[item.AppID] = legacy
		}
	}
	return out, ""
}

func (d *steamData) saveWishlistTarget(ctx context.Context, steamID string, target WishlistTarget) problem {
	store := d.stores.targets
	if store == nil {
		return problemWishlistTargetStore
	}
	var issue problem
	err := store.edit(steamID, target.AppID, func(current WishlistTarget) (*WishlistTarget, error) {
		if err := ctx.Err(); err != nil {
			issue = sanitizeError(err)
			return nil, err
		}
		next := target
		next.Watched = current.Watched || target.Watched
		return &next, nil
	})
	if issue != "" {
		return issue
	}
	if err != nil {
		return problemWishlistTargetStore
	}
	return ""
}

func (d *steamData) clearWishlistTarget(ctx context.Context, steamID string, appID uint32) problem {
	store := d.stores.targets
	if store == nil {
		return problemWishlistTargetStore
	}
	var issue problem
	err := store.edit(steamID, appID, func(current WishlistTarget) (*WishlistTarget, error) {
		if err := ctx.Err(); err != nil {
			issue = sanitizeError(err)
			return nil, err
		}
		if current.Watched {
			current.MaxUnits, current.UpdatedAt = 0, d.wishlistNow()
			return &current, nil
		}
		return nil, nil
	})
	if issue != "" {
		return issue
	}
	if err != nil {
		return problemWishlistTargetStore
	}
	return ""
}

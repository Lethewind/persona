package main

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
)

type GameSummary struct {
	AppID        uint32
	Name         string
	Owned        *bool
	InWishlist   *bool
	Playtime     *game
	Achievements *achievementProgress
	Topic        *GameTopicSummary
}

func (list *gameList) playtimeFor(appID uint32) *game {
	if list == nil {
		return nil
	}
	for _, item := range list.Games {
		if item.AppID == appID {
			return new(item)
		}
	}
	return nil
}

func summarizeGame(appID uint32, name string, library *gameList, wishes *wishList, progress *achievementProgress, topic *GameTopic) GameSummary {
	summary := GameSummary{AppID: appID, Name: name, Playtime: library.playtimeFor(appID)}
	if summary.Playtime != nil {
		summary.Name = cmp.Or(summary.Name, summary.Playtime.Name)
		summary.Owned = new(true)
	} else if library != nil && !library.Truncated {
		summary.Owned = new(false)
	}
	if wishes != nil {
		index := slices.IndexFunc(wishes.Items, func(item wishItem) bool { return item.AppID == appID })
		if index >= 0 {
			summary.Name = cmp.Or(summary.Name, wishes.Items[index].Name)
			summary.InWishlist = new(true)
		} else if len(wishes.Items) == wishes.Total {
			summary.InWishlist = new(false)
		}
	}
	if progress != nil && progress.AppID == appID {
		summary.Achievements = progress
		summary.Name = cmp.Or(summary.Name, progress.Game)
	}
	if topic != nil && topic.AppID == appID {
		summary.Topic = new(topic.summary())
		summary.Name = cmp.Or(summary.Name, topic.GameName)
	}
	return summary
}

type OfferEvaluation struct {
	Price            *storePrice
	Currency         string
	Target           *WishlistTarget
	TargetMet        bool
	CurrencyMismatch bool
	Monitored        bool
	RecordedLow      *PriceSample
	NewLow, TiedLow  bool
	SampleCount      int
	SampleStart      time.Time
	SampleEnd        time.Time
}

func (summary GameSummary) evaluateOffer(price *storePrice, target *WishlistTarget, history PriceHistory, asOf time.Time, country string, inboxEnabled bool) OfferEvaluation {
	offer := OfferEvaluation{Price: price, Currency: wishlistTargetCurrency(price, country)}
	if target != nil && target.MaxUnits > 0 && target.AppID == summary.AppID {
		offer.Target = target
		offer.TargetMet = target.MetBy(price)
		offer.CurrencyMismatch = offer.Currency != target.Currency
		offer.Monitored = !offer.CurrencyMismatch && inboxEnabled && (target.Watched || summary.InWishlist != nil && *summary.InWishlist)
	}
	if history.ObservedLowestAt.IsZero() || offer.Currency != history.Latest.Currency {
		return offer
	}
	offer.RecordedLow = &PriceSample{
		PriceQuote: PriceQuote{Currency: history.Latest.Currency, Final: history.ObservedLowestFinal, DiscountPercent: history.ObservedLowestDiscount},
		At:         history.ObservedLowestAt,
	}
	if samples := history.Samples; len(samples) > 0 {
		offer.SampleCount = len(samples)
		offer.SampleStart = samples[0].At
		offer.SampleEnd = samples[len(samples)-1].At
	}
	low := history.LatestLow(price, asOf)
	offer.NewLow, offer.TiedLow = low == market.NewLow, low == market.TiedLow
	return offer
}

type TopicCapability struct {
	Saved      bool
	Guide      AIAvailability
	CanBuild   bool
	CanRefresh bool
}

func (summary GameSummary) topicCapability(guide AIAvailability) TopicCapability {
	saved := summary.Topic != nil
	return TopicCapability{Saved: saved, Guide: guide, CanBuild: !saved && guide == aiCollaborative, CanRefresh: saved && guide == aiCollaborative}
}

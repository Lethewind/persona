package main

import (
	"testing"
	"time"
)

func TestGameSummaryMembershipAndProgress(t *testing.T) {
	library := &gameList{Truncated: true, Games: []game{{AppID: 10, Name: "Owned", PlaytimeForever: 42, Playtime2Weeks: 5, RtimeLastPlayed: 120}}}
	wishes := &wishList{Total: 2, Items: []wishItem{{AppID: 20, Name: "Wished"}}}
	progress := &achievementProgress{AppID: 10, Unlocked: 2, Total: 8}
	topic := &GameTopic{AppID: 10, GameName: "Saved name", Sections: []TopicSection{{Title: "Start"}}, Drills: []TopicDrill{{}}}
	owned := summarizeGame(10, "", library, wishes, progress, topic)
	if owned.Name != "Owned" || owned.Owned == nil || !*owned.Owned || owned.InWishlist != nil ||
		owned.Playtime == nil || *owned.Playtime != library.Games[0] || owned.Achievements == nil || *owned.Achievements != *progress ||
		owned.Topic == nil || owned.Topic.Sections != 1 || owned.Topic.Drills != 1 {
		t.Fatalf("incomplete owned game: %+v", owned)
	}
	wished := summarizeGame(20, "", library, wishes, progress, topic)
	if wished.Name != "Wished" || wished.InWishlist == nil || !*wished.InWishlist || wished.Owned != nil ||
		wished.Playtime != nil || wished.Achievements != nil || wished.Topic != nil {
		t.Fatalf("partial library or unrelated game leaked into wishlist: %+v", wished)
	}
	missing := summarizeGame(30, "Store", &gameList{}, &wishList{}, nil, nil)
	if missing.Owned == nil || *missing.Owned || missing.InWishlist == nil || *missing.InWishlist {
		t.Fatalf("complete empty lists should establish negative membership: %+v", missing)
	}
	unknown := summarizeGame(10, "Store", nil, nil, nil, topic)
	if unknown.AppID != 10 || unknown.Name != "Store" || unknown.Owned != nil || unknown.InWishlist != nil {
		t.Fatalf("unknown membership or store identity lost: %+v", unknown)
	}
}

func TestTopicCapabilitySeparatesSavedContentFromAI(t *testing.T) {
	game := GameSummary{AppID: 10}
	if capability := game.topicCapability(aiCollaborative); capability.Saved || !capability.CanBuild || capability.CanRefresh {
		t.Fatalf("unbuilt topic: %+v", capability)
	}
	game.Topic = &GameTopicSummary{AppID: 10}
	if capability := game.topicCapability(aiCollaborative); !capability.Saved || capability.CanBuild || !capability.CanRefresh {
		t.Fatalf("saved topic: %+v", capability)
	}
	for _, guide := range []AIAvailability{aiSkillOff, aiUnknown, aiLocalReady, aiHostRestricted, aiOffline, aiUnsupported} {
		if capability := game.topicCapability(guide); !capability.Saved || capability.CanBuild || capability.CanRefresh || capability.Guide != guide {
			t.Fatalf("reading a saved topic must not require AI: %+v", capability)
		}
	}
}

func TestOfferEvaluationTargetScope(t *testing.T) {
	target := &WishlistTarget{AppID: 10, Currency: "USD", MaxUnits: 500}
	price := &storePrice{Currency: "USD", Final: 500}
	for _, tc := range []struct {
		name                     string
		wished                   *bool
		inbox                    bool
		quote                    *storePrice
		met, monitored, mismatch bool
	}{
		{"at target", new(true), true, price, true, true, false},
		{"above target", new(true), true, &storePrice{Currency: "USD", Final: 501}, false, true, false},
		{"inbox off", new(true), false, price, true, false, false},
		{"store only", new(false), true, price, true, false, false},
		{"unknown wishlist", nil, true, price, true, false, false},
		{"no quote yet", new(true), true, nil, false, true, false},
		{"region changed", new(true), true, &storePrice{Currency: "EUR", Final: 100}, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game := GameSummary{AppID: 10, InWishlist: tc.wished}
			offer := game.evaluateOffer(tc.quote, target, PriceHistory{}, time.Time{}, "US", tc.inbox)
			if offer.Price != tc.quote || offer.Target != target || offer.TargetMet != tc.met || offer.Monitored != tc.monitored || offer.CurrencyMismatch != tc.mismatch {
				t.Fatalf("unexpected target decision: %+v", offer)
			}
		})
	}
	game := GameSummary{AppID: 10, InWishlist: new(true)}
	uncoded := game.evaluateOffer(&storePrice{Final: 100}, target, PriceHistory{}, time.Time{}, "US", true)
	if uncoded.Currency != "USD" || uncoded.CurrencyMismatch || !uncoded.Monitored || uncoded.TargetMet {
		t.Fatalf("regional fallback must not turn a quote without currency into a target hit: %+v", uncoded)
	}
	if moved := game.evaluateOffer(nil, target, PriceHistory{}, time.Time{}, "CN", true); !moved.CurrencyMismatch || moved.Monitored || moved.TargetMet {
		t.Fatalf("unpriced target must still be checked against the current region: %+v", moved)
	}
	game.InWishlist = new(false)
	target.Watched = true
	if watched := game.evaluateOffer(price, target, PriceHistory{}, time.Time{}, "US", true); !watched.Monitored || !watched.TargetMet {
		t.Fatalf("local watch did not activate the target: %+v", watched)
	}
	if moved := game.evaluateOffer(&storePrice{Currency: "CNY", Final: 100}, target, PriceHistory{}, time.Time{}, "CN", true); !moved.CurrencyMismatch || moved.Monitored || moved.TargetMet {
		t.Fatalf("local watch must reconfirm a changed currency: %+v", moved)
	}
}

func TestOfferEvaluationObservedLows(t *testing.T) {
	game := GameSummary{AppID: 10}
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var history PriceHistory
	observe := func(at time.Time, final uint32) OfferEvaluation {
		history.Observe(PriceSample{At: at, PriceQuote: PriceQuote{Currency: "USD", Final: final}})
		return game.evaluateOffer(&storePrice{Currency: "USD", Final: final}, nil, history, at, "US", true)
	}
	if initial := observe(first, 800); initial.RecordedLow == nil || initial.NewLow || initial.TiedLow || initial.Monitored {
		t.Fatalf("first observation isn't a price drop: %+v", initial)
	}
	drop := first.Add(time.Hour)
	fresh := game.evaluateOffer(&storePrice{Currency: "USD", Final: 500}, nil, history, drop, "US", false)
	if !fresh.NewLow || fresh.TiedLow || fresh.RecordedLow == nil || fresh.RecordedLow.Final != 800 {
		t.Fatalf("a fresh drop must compare against the previous record: %+v", fresh)
	}
	if lower := observe(drop, 500); !lower.NewLow || lower.TiedLow || lower.SampleCount != 1 {
		t.Fatalf("same-day improvement: %+v", lower)
	}
	next := first.Add(24 * time.Hour)
	if reread := game.evaluateOffer(&storePrice{Currency: "USD", Final: 500}, nil, history, next, "US", false); !reread.NewLow || reread.TiedLow {
		t.Fatalf("reading the same observation must not turn a drop into a tie: %+v", reread)
	}
	tie := observe(next, 500)
	if tie.NewLow || !tie.TiedLow || tie.RecordedLow == nil || tie.RecordedLow.Final != 500 || !tie.RecordedLow.At.Equal(drop) ||
		tie.SampleCount != 2 || !tie.SampleStart.Equal(drop) || !tie.SampleEnd.Equal(next) {
		t.Fatalf("repeat quote or observation window: %+v", tie)
	}
	if gift := game.evaluateOffer(&storePrice{Currency: "USD", DiscountPercent: 100}, nil, history, next, "US", false); gift.NewLow || gift.TiedLow {
		t.Fatalf("giveaway classified as a paid low: %+v", gift)
	}
	if stale := game.evaluateOffer(&storePrice{Currency: "USD", Final: 400}, nil, history, first, "US", false); stale.NewLow || stale.TiedLow {
		t.Fatalf("stale quote marked as current: %+v", stale)
	}
	if other := game.evaluateOffer(&storePrice{Currency: "EUR", Final: 400}, nil, history, next, "DE", false); other.RecordedLow != nil || other.NewLow || other.TiedLow || other.SampleCount != 0 {
		t.Fatalf("cross-currency comparison: %+v", other)
	}
}

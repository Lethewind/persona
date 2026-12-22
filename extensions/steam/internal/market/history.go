package market

import (
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/series"
)

const MaxPriceSamples = 32

// PriceQuote uses the Store's minor currency units and discount percentage.
type PriceQuote struct {
	Currency        string `json:"currency"`
	Final           uint32 `json:"final"`
	DiscountPercent int    `json:"discount_percent"`
}

type PriceSample struct {
	PriceQuote
	At time.Time `json:"at"`
}

// PriceHistory keeps the latest sample per observed UTC day and the first occurrence of the local low.
// A newer quote in a different currency starts a new series for the same account, country and app.
type PriceHistory struct {
	Samples                []PriceSample `json:"samples"`
	Latest                 PriceSample   `json:"latest"`
	ObservedLowestFinal    uint32        `json:"observed_lowest_final"`
	ObservedLowestDiscount int           `json:"observed_lowest_discount"`
	ObservedLowestAt       time.Time     `json:"observed_lowest_at"`
	ObservedLowestImproved bool          `json:"observed_lowest_improved,omitempty"`
}

type Low int

const (
	NoLow Low = iota
	NewLow
	TiedLow
)

func (h PriceHistory) CompareLow(price *Price, at time.Time) Low {
	if price == nil || price.DiscountPercent == 100 || price.Currency != h.Latest.Currency || h.ObservedLowestAt.IsZero() || h.Latest.At.After(at) {
		return NoLow
	}
	switch {
	case price.Final < h.ObservedLowestFinal:
		return NewLow
	case price.Final == h.ObservedLowestFinal:
		return TiedLow
	default:
		return NoLow
	}
}

func (h PriceHistory) LatestLow(price *Price, at time.Time) Low {
	low := h.CompareLow(price, at)
	if low == TiedLow && h.Latest.At.Equal(h.ObservedLowestAt) {
		if h.ObservedLowestImproved {
			return NewLow
		}
		return NoLow
	}
	return low
}

func (h *PriceHistory) Observe(sample PriceSample) bool {
	if h.Latest.Currency != sample.Currency {
		if sample.At.Before(h.Latest.At) {
			return false
		}
		*h = PriceHistory{}
	}
	var changed bool
	h.Samples, changed = series.PutDaily(h.Samples, sample, func(s PriceSample) time.Time { return s.At })
	if len(h.Samples) > MaxPriceSamples {
		h.Samples = slices.Delete(h.Samples, 0, len(h.Samples)-MaxPriceSamples)
	}
	if !sample.At.Before(h.Latest.At) && sample != h.Latest {
		h.Latest = sample
		changed = true
	}
	if h.ObservedLowestAt.IsZero() || sample.Final < h.ObservedLowestFinal ||
		sample.Final == h.ObservedLowestFinal && sample.At.Before(h.ObservedLowestAt) {
		h.ObservedLowestImproved = !h.ObservedLowestAt.IsZero() && sample.Final < h.ObservedLowestFinal && !sample.At.Before(h.Latest.At)
		h.ObservedLowestFinal = sample.Final
		h.ObservedLowestDiscount = sample.DiscountPercent
		h.ObservedLowestAt = sample.At
		changed = true
	}
	return changed
}

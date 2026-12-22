package market

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/series"
)

type Price struct {
	Currency        string `json:"currency"`
	Final           uint32 `json:"final"`
	FinalFormatted  string `json:"final_formatted,omitempty"`
	DiscountPercent int    `json:"discount_percent"`
}

type WishItem struct {
	AppID        uint32 `json:"appid"`
	Priority     uint32 `json:"priority"`
	Name         string `json:"name,omitempty"`
	IsFree       bool   `json:"is_free,omitempty"`
	PriceChecked bool   `json:"price_checked"`
	Price        *Price `json:"price,omitempty"`
}

// WishlistTarget stores an optional watch and/or a threshold in Steam minor currency units.
type WishlistTarget struct {
	AppID     uint32    `json:"appid"`
	Watched   bool      `json:"watched,omitempty"`
	Currency  string    `json:"currency"`
	MaxUnits  uint32    `json:"max_units"`
	UpdatedAt time.Time `json:"updated_at"`
}

func ValidCurrency(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := range 3 {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}

func (target WishlistTarget) Validate() error {
	if target.AppID == 0 {
		return errors.New("wishlist target requires a positive AppID")
	}
	if !ValidCurrency(target.Currency) {
		return errors.New("wishlist target requires a three-letter uppercase currency code")
	}
	if target.MaxUnits == 0 && !target.Watched {
		return errors.New("wishlist target price must be positive")
	}
	if !series.ValidTime(target.UpdatedAt) {
		return errors.New("wishlist target requires an updated timestamp")
	}
	return nil
}

func (target WishlistTarget) MetBy(price *Price) bool {
	return target.MaxUnits > 0 && price != nil && price.Currency == target.Currency && price.Final <= target.MaxUnits
}

// ParseUnits parses a positive decimal amount with up to two fractional
// digits into Steam's hundredths currency units using exact integer arithmetic.
func ParseUnits(input string) (uint32, bool) {
	s := strings.TrimSpace(input)
	if s == "" {
		return 0, false
	}
	wholePart, fracPart, hasDot := strings.Cut(s, ".")
	if wholePart == "" || (hasDot && (fracPart == "" || len(fracPart) > 2)) {
		return 0, false
	}
	if strings.ContainsRune(fracPart, '.') {
		return 0, false
	}
	for i := range len(wholePart) {
		if wholePart[i] < '0' || wholePart[i] > '9' {
			return 0, false
		}
	}
	for i := range len(fracPart) {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return 0, false
		}
	}
	whole, err := strconv.ParseUint(wholePart, 10, 64)
	if err != nil || whole > math.MaxUint32/100 {
		return 0, false
	}
	var frac uint64
	switch len(fracPart) {
	case 1:
		frac = uint64(fracPart[0]-'0') * 10
	case 2:
		frac = uint64(fracPart[0]-'0')*10 + uint64(fracPart[1]-'0')
	}
	total := whole*100 + frac
	if total == 0 || total > math.MaxUint32 {
		return 0, false
	}
	return uint32(total), true
}

func OriginalUnits(raw string, final uint32) (uint32, bool) {
	if raw == "" || raw == "-1" {
		return 0, false
	}
	orig, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || uint32(orig) <= final {
		return 0, false
	}
	return uint32(orig), true
}

func ClampDiscount(pct int) int {
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func DiscountPercent(original, final uint32) int {
	if original == 0 || final >= original {
		return 0
	}
	diff := uint64(original - final)
	pct := int((diff*100 + uint64(original)/2) / uint64(original))
	return ClampDiscount(pct)
}

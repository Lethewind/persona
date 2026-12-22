package series

import (
	"slices"
	"time"
)

func ValidTime(at time.Time) bool {
	return !at.IsZero() && at.Year() >= 1 && at.Year() <= 9999
}

func UTCDay(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }

// PutDaily maintains chronological order and keeps the latest observation on each UTC day.
func PutDaily[T comparable](entries []T, entry T, at func(T) time.Time) ([]T, bool) {
	when := at(entry)
	i, exists := slices.BinarySearchFunc(entries, UTCDay(when), func(existing T, day time.Time) int {
		return UTCDay(at(existing)).Compare(day)
	})
	if !exists {
		return slices.Insert(entries, i, entry), true
	}
	if when.Before(at(entries[i])) || entries[i] == entry {
		return entries, false
	}
	entries[i] = entry
	return entries, true
}

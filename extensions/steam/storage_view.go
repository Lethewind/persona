package main

import (
	"fmt"
	"math"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	storageAction    = "storage"
	clearCacheAction = "clear-cache"
)

type storageRowSpec struct {
	key         string
	icon        string
	preferItems bool
}

var essentialRowOrder = []storageRowSpec{
	{key: "backlog", icon: wire.NavIconTag, preferItems: true},
	{key: "wishlist_targets", icon: wire.NavIconBell, preferItems: true},
	{key: "inbox", icon: wire.NavIconMail, preferItems: true},
	{key: "history", icon: wire.NavIconClock, preferItems: true},
	{key: "topics", icon: wire.NavIconDoc, preferItems: true},
	{key: "collections", icon: wire.NavIconList, preferItems: true},
	{key: "preferences", icon: wire.NavIconPerson, preferItems: true},
	{key: "guides", icon: wire.NavIconDoc, preferItems: true},
	{key: "workspace", icon: wire.NavIconLink, preferItems: false},
}

var cacheRowOrder = []storageRowSpec{
	{key: imageCacheDir, icon: wire.NavIconFile, preferItems: false},
	{key: artworkCacheGroup, icon: wire.NavIconLink, preferItems: true},
	{key: accountCacheGroup, icon: wire.NavIconList, preferItems: false},
	{key: wishlistCacheGroup, icon: wire.NavIconStar, preferItems: false},
	{key: gameCacheGroup, icon: wire.NavIconDoc, preferItems: false},
	{key: publicCacheGroup, icon: wire.NavIconSearch, preferItems: false},
	{key: friendsCacheGroup, icon: wire.NavIconPerson, preferItems: false},
}

func (a *app) storagePage(t *text, st pageState, notice string) *wire.View {
	s := t.storage
	stats := a.storageBreakdown()
	ratio, pctText := cacheUsageRatio(stats.CacheBytes, stats.CacheLimitBytes)
	cacheTone := wire.ToneNeutral
	if ratio >= 0.9 {
		cacheTone = wire.ToneCaution
	}
	limitFormatted := formatBytes(stats.CacheLimitBytes)
	cacheFormatted := formatBytes(stats.CacheBytes)

	summaryItems := []wire.Component{
		{
			Type:     wire.ComponentHeader,
			Key:      "storage-header",
			Title:    s.title,
			Subtitle: s.subtitle,
		},
		{
			Type: wire.ComponentStatGrid,
			Key:  "storage-summary-stats",
			Stats: []wire.Stat{
				{
					Label: s.totalLocal,
					Value: formatBytes(stats.TotalBytes),
				},
				{
					Label:  s.essentialData,
					Value:  formatBytes(stats.EssentialBytes),
					Detail: s.protectedDetail,
					Tone:   wire.TonePositive,
				},
				{
					Label:  s.cacheUsed,
					Value:  cacheFormatted,
					Detail: fmt.Sprintf(s.ofLimitFmt, limitFormatted, pctText),
					Tone:   cacheTone,
				},
			},
		},
		{
			Type:  wire.ComponentProgress,
			Key:   "storage-cache-usage",
			Style: wire.ProgressStyleBar,
			Label: s.cacheUsageLabel,
			Value: fmt.Sprintf("%s / %s (%s)", cacheFormatted, limitFormatted, pctText),
			Ratio: &ratio,
			Tone:  cacheTone,
		},
		{
			Type:  wire.ComponentButton,
			Key:   "storage-clear-cache",
			Title: s.clearCache,
			Role:  wire.ButtonRoleDestructive,
			Action: &wire.Action{
				ID:      clearCacheAction,
				Confirm: s.confirmClear,
			},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "storage-adjust-limit",
			Title:  s.adjustLimit,
			Action: &wire.Action{ID: openSettingsAction},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "storage-back",
			Title:  t.back,
			Action: &wire.Action{ID: "back"},
		},
	}

	summary := wire.Section{
		Key:    "storage-summary",
		Title:  s.title,
		Icon:   wire.NavIconSettings,
		Span:   wire.SectionSpanFull,
		Link:   &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
		Footer: notice,
		Items:  summaryItems,
	}

	essentialItems := make([]wire.Component, 0, len(essentialRowOrder))
	for _, spec := range essentialRowOrder {
		meta := s.essentialGroups[spec.key]
		part := stats.Essential[spec.key]
		essentialItems = append(essentialItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "storage-essential-" + spec.key,
			Title:     meta.title,
			Subtitle:  meta.subtitle,
			Value:     formatStoragePart(&s, part, spec.preferItems),
			Icon:      spec.icon,
			IconColor: "green",
		})
	}
	essentialSection := wire.Section{
		Key:       "storage-essential",
		Title:     s.essentialSection,
		Icon:      wire.NavIconShield,
		IconColor: "green",
		Footer:    s.essentialFooter,
		Items:     essentialItems,
	}

	cacheItems := make([]wire.Component, 0, len(cacheRowOrder))
	for _, spec := range cacheRowOrder {
		meta := s.cacheGroups[spec.key]
		part := stats.Cache[spec.key]
		cacheItems = append(cacheItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "storage-cache-" + spec.key,
			Title:     meta.title,
			Subtitle:  meta.subtitle,
			Value:     formatStoragePart(&s, part, spec.preferItems),
			Icon:      spec.icon,
			IconColor: "blue",
		})
	}
	cacheSection := wire.Section{
		Key:       "storage-cache",
		Title:     s.cacheSection,
		Icon:      wire.NavIconFolder,
		IconColor: "blue",
		Footer:    s.cacheFooter,
		Items:     cacheItems,
	}

	return &wire.View{
		Title:    s.title,
		Layout:   wire.LayoutColumns,
		State:    ext.EncodeState(st),
		Sections: []wire.Section{summary, essentialSection, cacheSection},
	}
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	const (
		kib = int64(1 << 10)
		mib = int64(1 << 20)
		gib = int64(1 << 30)
	)
	if n < kib {
		return fmt.Sprintf("%d B", n)
	}
	units := []struct {
		size   int64
		suffix string
	}{
		{kib, "KiB"},
		{mib, "MiB"},
		{gib, "GiB"},
	}
	for i, u := range units {
		if i < len(units)-1 && n >= units[i+1].size {
			continue
		}
		tenths := int64(math.Round(float64(n) * 10 / float64(u.size)))
		if tenths >= 10240 && i < len(units)-1 {
			continue
		}
		whole, frac := tenths/10, tenths%10
		if frac == 0 {
			return fmt.Sprintf("%d %s", whole, u.suffix)
		}
		return fmt.Sprintf("%d.%d %s", whole, frac, u.suffix)
	}
	return fmt.Sprintf("%d B", n)
}

func cacheUsageRatio(used, limit int64) (float64, string) {
	if used <= 0 || limit <= 0 {
		return 0, "0%"
	}
	raw := float64(used) / float64(limit)
	pct := int(math.Round(raw * 100))
	ratio := min(max(raw, 0.0), 1.0)
	if pct == 0 {
		return ratio, "<1%"
	}
	return ratio, fmt.Sprintf("%d%%", pct)
}

func formatStoragePart(s *storageText, part storagePart, preferItems bool) string {
	if part.Bytes <= 0 && part.Files <= 0 && part.Items <= 0 {
		return "0 B"
	}
	size := formatBytes(part.Bytes)
	if preferItems {
		if part.Items > 0 {
			return size + " · " + s.entryCount(part.Items)
		}
		if part.Files > 0 {
			return size + " · " + s.fileCount(part.Files)
		}
		return size
	}
	if part.Files > 0 {
		return size + " · " + s.fileCount(part.Files)
	}
	if part.Items > 0 {
		return size + " · " + s.entryCount(part.Items)
	}
	return size
}

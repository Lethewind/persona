package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The extension's one piece of declarative UI: amap-card (overview_card), this month's AMap usage and the key's
// state, drawn from memory with no request to AMap. The phone apps show it above the list in Settings › Extensions,
// the web on Overview. It opens nothing: the standalone 高德地图 page it used to open was removed in 0.5.0 (#1518);
// searching, routes and maps are the assistant tools' (their map cards appear in chat).

// renderCard renders the compact overview card (amap-card) from memory without spending quota.
func (a *app) renderCard(_ context.Context, _ *ext.UIRequest) (*wire.View, error) {
	cl := a.currentClient()
	if cl.key == "" {
		return &wire.View{
			Title: "高德地图",
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:     wire.ComponentEmpty,
					Icon:     "location",
					Title:    "还没配置高德 Key",
					Subtitle: "在 设置 › 扩展 › 高德地图 填入「Web服务」Key",
				}},
			}},
		}, nil
	}
	keyErr, _, u := cl.state()
	if keyErr != nil {
		return &wire.View{
			Title: "高德地图",
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:     wire.ComponentRow,
					Icon:     "warning",
					Title:    "高德 Key 异常",
					Subtitle: clip(keyWords[keyErr.code], 200),
					Badge:    &wire.Badge{Text: "需处理", Tone: wire.ToneDanger},
				}},
			}},
		}, nil
	}
	stats := usageStats(u)
	items := []wire.Component{{Type: wire.ComponentStatGrid, Stats: stats}}
	if pause := pausedSummary(u); pause != "" {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     "clock",
			Title:    "部分服务额度暂停",
			Subtitle: pause,
			Badge:    &wire.Badge{Text: "限流中", Tone: wire.ToneCaution},
		})
	}
	return &wire.View{
		Title:    "高德地图",
		Sections: []wire.Section{{Title: "本月用量", Items: items}},
	}, nil
}

func usageStats(u usage) []wire.Stat {
	stats := make([]wire.Stat, 0, len(groups))
	for _, g := range groups {
		s := wire.Stat{
			Label: g.label(),
			Value: fmt.Sprintf("%d 次", u.Counts[g]),
			Tone:  wire.TonePositive,
		}
		if until, paused := u.Blocked[g]; paused {
			s.Detail = until.In(beijing).Format("01-02 15:04") + " 恢复"
			s.Tone = wire.ToneCaution
		}
		stats = append(stats, s)
	}
	return stats
}

func pausedSummary(u usage) string {
	var paused []group
	for g := range u.Blocked {
		paused = append(paused, g)
	}
	if len(paused) == 0 {
		return ""
	}
	sort.Slice(paused, func(i, j int) bool { return paused[i] < paused[j] })
	parts := make([]string, len(paused))
	for i, g := range paused {
		parts[i] = fmt.Sprintf("%s（%s 恢复）", g.label(), u.Blocked[g].In(beijing).Format("01-02 15:04"))
	}
	return strings.Join(parts, "；")
}

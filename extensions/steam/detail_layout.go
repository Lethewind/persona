package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// Keep multi-tab v15 views comfortably below wire.ItemsMost (300) before
	// emitting all tabs in a single client-side view.
	v15LocalMultiTabItemBudget = 240
)

// uiReqMeta carries lightweight request capabilities needed by detail builders
// (platform, negotiated UI DSL version, and slot size) without leaking the full
// request or mutating shared app state.
type uiReqMeta struct {
	UIVersion int
	Platform  string
	Size      string
}

type uiReqMetaKey struct{}

func withUIReqMeta(ctx context.Context, r *ext.UIRequest) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, uiReqMetaKey{}, uiReqMeta{
		UIVersion: r.UIVersion,
		Platform:  r.Platform,
		Size:      r.Size,
	})
}

func uiReqMetaFrom(ctx context.Context) uiReqMeta {
	if ctx == nil {
		return uiReqMeta{}
	}
	meta, _ := ctx.Value(uiReqMetaKey{}).(uiReqMeta)
	return meta
}

func (m uiReqMeta) isWeb() bool {
	return strings.EqualFold(m.Platform, wire.PlatformWeb)
}

func (m uiReqMeta) isMobileNative() bool {
	return strings.EqualFold(m.Platform, wire.PlatformIos) || strings.EqualFold(m.Platform, wire.PlatformAndroid)
}

func (m uiReqMeta) supportsLocalVisible() bool {
	return m.UIVersion >= 15
}

func (m uiReqMeta) prefersSplit() bool {
	if m.Size == wire.SizeCompact {
		return false
	}
	return !m.isMobileNative()
}

// gameDetailIdentity describes the primary header of a Steam game detail or
// topic workspace. Core identity and primary tasks live in the main pane so
// narrow viewports and native clients remain immediately actionable.
type gameDetailIdentity struct {
	AppID        uint32
	Title        string
	Subtitle     string
	Badges       []wire.Badge
	Facts        []wire.Fact
	BackTitle    string
	BackAction   string
	SectionKey   string
	SectionTitle string
	SectionIcon  string
	Footer       string
	HeaderKey    string
	ExtraItems   []wire.Component
}

// gameDetailSideSpec describes the auxiliary side pane on desktop split views
// (compact cover artwork, concise status/metadata rows, and secondary jumps).
// On mobile-native stacks, the cover image is omitted to avoid giant hero banners
// and only the concise metadata/links are appended below primary content.
type gameDetailSideSpec struct {
	Key           string
	Title         string
	Icon          string
	AppID         uint32
	CoverKey      string
	CoverAlt      string
	Facts         []wire.Component
	Links         []wire.Component
	ExtraSections []wire.Section
}

// gameCoverComponent builds a Steam 460×215 header cover intended for the
// desktop split side pane (240–300px wide, rendering naturally at ~110–130px
// tall using its exact 460:215 ratio with zero cropping or upscaling blur).
func gameCoverComponent(key string, appID uint32, alt string) wire.Component {
	return wire.Component{
		Type:   wire.ComponentImage,
		Key:    key,
		Src:    &wire.ImageSource{Ref: appHeaderRef(appID), Width: 460, Height: 215},
		Alt:    truncateRunes(alt, 200),
		Aspect: wire.ImageAspectAuto,
		Fit:    wire.ImageFitFit,
		NoZoom: true,
	}
}

func gameDetailHeaderSection(id gameDetailIdentity) wire.Section {
	backAction := id.BackAction
	if backAction == "" {
		backAction = "back"
	}
	header := wire.Component{
		Type:     wire.ComponentHeader,
		Key:      id.HeaderKey,
		Title:    truncateRunes(id.Title, 120),
		Subtitle: truncateRunes(id.Subtitle, 240),
		Badges:   id.Badges,
		Facts:    id.Facts,
	}
	items := make([]wire.Component, 0, 1+len(id.ExtraItems))
	items = append(items, header)
	items = append(items, id.ExtraItems...)

	sec := wire.Section{
		Key:    id.SectionKey,
		Title:  id.SectionTitle,
		Icon:   id.SectionIcon,
		Footer: id.Footer,
		Items:  items,
	}
	if id.BackTitle != "" {
		sec.Link = &wire.SectionLink{
			Title:  id.BackTitle,
			Action: wire.Action{ID: backAction},
		}
	}
	return sec
}

func gameDetailSideSections(side gameDetailSideSpec, includeCover, asSidePane bool) []wire.Section {
	items := make([]wire.Component, 0, 1+len(side.Facts)+len(side.Links))
	if includeCover && side.AppID != 0 {
		coverKey := side.CoverKey
		if coverKey == "" {
			coverKey = "game-cover-" + appIDText(side.AppID)
		}
		items = append(items, gameCoverComponent(coverKey, side.AppID, side.CoverAlt))
	}
	items = append(items, side.Facts...)
	items = append(items, side.Links...)

	var out []wire.Section
	if len(items) > 0 {
		icon := side.Icon
		if icon == "" {
			icon = wire.NavIconInfo
		}
		sec := wire.Section{
			Key:   side.Key,
			Title: side.Title,
			Icon:  icon,
			Items: items,
		}
		if asSidePane {
			sec.Pane = wire.PaneSide
		}
		out = append(out, sec)
	}
	for _, extra := range side.ExtraSections {
		if asSidePane {
			extra.Pane = wire.PaneSide
		} else {
			extra.Pane = ""
		}
		out = append(out, extra)
	}
	return out
}

// buildGameDetailView assembles a reusable Steam detail/topic view:
//   - Desktop/Web uses layout="split" with the main header first (preventing
//     duplicate outer page headings) and the compact cover + auxiliary metadata
//     in pane="side".
//   - Mobile native (iOS/Android) and compact slots use a clean single-column
//     stack without a giant top cover image, keeping primary content first and
//     auxiliary metadata/links below.
func buildGameDetailView(
	t *text,
	meta uiReqMeta,
	id gameDetailIdentity,
	mainSections []wire.Section,
	side gameDetailSideSpec,
	state string,
	model *wire.DataModel,
) *wire.View {
	useSplit := meta.prefersSplit()
	headerSec := gameDetailHeaderSection(id)
	sideSecs := gameDetailSideSections(side, useSplit, useSplit)
	if !meta.supportsLocalVisible() {
		model = nil
	}
	if len(sideSecs) > 0 {
		sideSecs[0].Link = detailRefreshLink(t, model)
	}

	sections := make([]wire.Section, 0, 1+len(mainSections)+len(sideSecs))
	sections = append(sections, headerSec)
	sections = append(sections, mainSections...)
	sections = append(sections, sideSecs...)

	view := &wire.View{
		Title:    truncateRunes(id.Title, 120),
		State:    state,
		Sections: sections,
		Model:    model,
	}
	if useSplit && len(sideSecs) > 0 {
		view.Layout = wire.LayoutSplit
	}
	return view
}

func detailRefreshLink(t *text, model *wire.DataModel) *wire.SectionLink {
	return &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh", ValueBindings: detailTabBindings(model)}}
}

func detailTabBindings(model *wire.DataModel) wire.ExprBindings {
	if model != nil {
		for _, key := range []string{storeTabModelKey, topicViewModelKey, coopModeModelKey, guideTabModelKey} {
			if _, ok := model.AdditionalProperties[key]; ok {
				binding, _ := json.Marshal(map[string][]string{"$expr": {wire.ExprOpGet, key}})
				return wire.ExprBindings{key: binding}
			}
		}
	}
	return nil
}

// detailMetaRow creates a concise read-only key/value metadata row for side
// panes and secondary details sections.
func detailMetaRow(key, title, value, icon string) wire.Component {
	return wire.Component{
		Type:  wire.ComponentRow,
		Key:   key,
		Title: title,
		Value: value,
		Icon:  icon,
	}
}

// detailActionRow creates a compact navigable action row for detail workspaces.
func detailActionRow(key, title, subtitle, icon, iconColor, actionID string) wire.Component {
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       key,
		Title:     title,
		Subtitle:  subtitle,
		Icon:      icon,
		IconColor: iconColor,
		Action:    &wire.Action{ID: actionID},
	}
}

// gaugeTile builds a UI v9 ring gauge tile (mutually exclusive with image and spark).
func gaugeTile(key, title, subtitle, value, unit, color string, ratio float64) wire.Tile {
	clamped := min(max(ratio, 0), 1)
	return wire.Tile{
		Key:      key,
		Title:    truncateRunes(title, 40),
		Subtitle: truncateRunes(subtitle, 80),
		Value:    truncateRunes(value, 40),
		Color:    color,
		Gauge: &wire.Gauge{
			Ratio: &clamped,
			Unit:  unit,
			Color: color,
		},
	}
}

// stringDataModel builds a bounded UI v14 DataModel from string key-value pairs.
func stringDataModel(entries map[string]string) *wire.DataModel {
	if len(entries) == 0 {
		return nil
	}
	props := make(wire.ExtraJSON, len(entries))
	for k, v := range entries {
		raw, err := json.Marshal(v)
		if err != nil {
			continue
		}
		props[k] = raw
	}
	return &wire.DataModel{AdditionalProperties: props}
}

// modelEqExpr builds a UI v15 BindableBoolean expression:
// {"$expr":["eq",{"$expr":["get",key]},val]}
func modelEqExpr(key, val string) *wire.BindableBoolean {
	raw, _ := json.Marshal(map[string]any{
		"$expr": []any{
			wire.ExprOpEq,
			map[string]any{"$expr": []any{wire.ExprOpGet, key}},
			val,
		},
	})
	expr := wire.BindableBoolean(raw)
	return &expr
}

// modelAndEqExpr builds a UI v15 BindableBoolean conjunction of key==val pairs:
// {"$expr":["and",{"$expr":["eq",{"$expr":["get",k1]},v1]},{"$expr":["eq",{"$expr":["get",k2]},v2]},...]}
func modelAndEqExpr(kv ...string) *wire.BindableBoolean {
	if len(kv) < 2 || len(kv)%2 != 0 {
		return nil
	}
	if len(kv) == 2 {
		return modelEqExpr(kv[0], kv[1])
	}
	args := make([]any, 0, 1+len(kv)/2)
	args = append(args, wire.ExprOpAnd)
	for i := 0; i < len(kv); i += 2 {
		args = append(args, map[string]any{
			"$expr": []any{
				wire.ExprOpEq,
				map[string]any{"$expr": []any{wire.ExprOpGet, kv[i]}},
				kv[i+1],
			},
		})
	}
	raw, _ := json.Marshal(map[string]any{"$expr": args})
	expr := wire.BindableBoolean(raw)
	return &expr
}

// modelInExpr builds a UI v15 BindableBoolean disjunction:
// {"$expr":["or",{"$expr":["eq",{"$expr":["get",key]},v1]},...]}
func modelInExpr(key string, vals ...string) *wire.BindableBoolean {
	if len(vals) == 0 {
		return nil
	}
	if len(vals) == 1 {
		return modelEqExpr(key, vals[0])
	}
	args := make([]any, 0, 1+len(vals))
	args = append(args, wire.ExprOpOr)
	for _, val := range vals {
		args = append(args, map[string]any{
			"$expr": []any{
				wire.ExprOpEq,
				map[string]any{"$expr": []any{wire.ExprOpGet, key}},
				val,
			},
		})
	}
	raw, _ := json.Marshal(map[string]any{"$expr": args})
	expr := wire.BindableBoolean(raw)
	return &expr
}

// priceHistorySpark builds a compact UI v6 Sparkline from local same-currency
// price samples when at least two observations exist.
func priceHistorySpark(hist PriceHistory, currency string) *wire.Spark {
	samples := matchingPriceSamples(hist, true, currency)
	if len(samples) < 2 {
		return nil
	}
	const maxSparkPoints = 20
	if len(samples) > maxSparkPoints {
		samples = samples[len(samples)-maxSparkPoints:]
	}
	values := make([]float64, 0, len(samples))
	minVal := samples[0].Final
	for _, s := range samples {
		if s.Final < minVal {
			minVal = s.Final
		}
		values = append(values, float64(s.Final)/100.0)
	}
	tone := wire.ToneNeutral
	last := samples[len(samples)-1].Final
	if last < samples[0].Final || last <= minVal {
		tone = wire.TonePositive
	}
	return &wire.Spark{
		Values: values,
		Tone:   tone,
	}
}

func pillOption(label, value string) wire.ControlBarOption {
	raw, _ := json.Marshal(value)
	return wire.ControlBarOption{
		Label: truncateRunes(label, 40),
		Value: wire.ControlBarValue(raw),
	}
}

func pillsControlBar(key, bind, label string, options []wire.ControlBarOption) wire.Component {
	return wire.Component{
		Type:    wire.ComponentControlBar,
		Key:     key,
		Kind:    wire.ControlBarKindPills,
		Bind:    bind,
		Label:   truncateRunes(label, 80),
		Options: options,
	}
}

func withSectionVisible(sections []wire.Section, visible *wire.BindableBoolean) []wire.Section {
	if visible == nil || len(sections) == 0 {
		return sections
	}
	out := make([]wire.Section, len(sections))
	copy(out, sections)
	for i := range out {
		out[i].Visible = visible
	}
	return out
}

func countWireSectionItems(sections []wire.Section) int {
	total := 0
	for _, s := range sections {
		for _, e := range s.Items {
			total += max(1, len(e.Tiles)+len(e.Nodes)+len(e.Pins)+len(e.Markers))
		}
	}
	return total
}

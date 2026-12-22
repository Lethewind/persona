package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	collectionsAction              = "open-collections"
	collectionPrefsAction          = "open-collection-prefs"
	collectionPrefsFromDetail      = "col-prefs-detail"
	collectionCreateOpenAction     = "col-create-open"
	collectionCreateSubmitAction   = "col-create-submit"
	collectionBackToListAction     = "col-back-list"
	collectionBackToDetailAction   = "col-back-detail"
	collectionToggleArchivedAction = "col-toggle-archived"
	collectionStateFilterAction    = "col-state-filter"
	collectionArchiveCurrentAction = "col-archive-current"
	collectionUnarchiveCurrent     = "col-unarchive-current"
	collectionAddOpenAction        = "col-add-open"
	collectionAddSubmitAction      = "col-add-submit"
	collectionTeamOpenAction       = "col-team-open"
	collectionTeamSaveAction       = "col-team-save"
	collectionBudgetAction         = "col-sale-budget"
	collectionItemNoteSaveAction   = "col-item-note-save"
	collectionItemLockToggleAction = "col-item-lock-toggle"
	collectionRejectSubmitAction   = "col-reject-submit"
	collectionGlobalRuleAddAction  = "col-global-rule-add"
	collectionSceneRuleAddAction   = "col-scene-rule-add"

	collectionCreatePresetPrefix     = "col-preset-"
	collectionCreatePeerTogglePrefix = "col-peer-"
	collectionOpenPrefix             = "col-open-"
	collectionOpenPrefsPrefix        = "col-open-prefs-"
	collectionArchivePrefix          = "col-archive-"
	collectionUnarchivePrefix        = "col-unarchive-"
	collectionMoveShortlistPrefix    = "col-shortlist-"
	collectionMovePlayedPrefix       = "col-played-"
	collectionMoveCandidatePrefix    = "col-candidate-"
	collectionRejectOpenPrefix       = "col-reject-open-"
	collectionRejectQuickPrefix      = "col-reject-quick-"
	collectionRestorePrefix          = "col-restore-"
	collectionItemOpenPrefix         = "col-item-"
	collectionAddQuickPrefix         = "col-add-quick-"
	collectionWatchAddPrefix         = "col-watch-add-"
	collectionWatchRemovePrefix      = "col-watch-rm-"
	collectionWatchTargetPrefix      = "col-watch-tgt-"
	collectionGlobalTogglePrefix     = "col-gtoggle-"
	collectionGlobalRemovePrefix     = "col-grm-"
	collectionSceneTogglePrefix      = "col-stoggle-"
	collectionSceneRemovePrefix      = "col-srm-"

	colViewList   = ""
	colViewCreate = "create"
	colViewDetail = "detail"
	colViewPrefs  = "prefs"
	colViewAdd    = "add"
	colViewItem   = "item"
	colViewReject = "reject"
	colViewTeam   = "team"

	colStateAll         = "all"
	colStateCandidate   = string(collection.Candidate)
	colStateShortlisted = string(collection.Shortlisted)
	colStatePlayed      = string(collection.Played)
	colStateRejected    = string(collection.Rejected)
	colStateModelKey    = "col_state"

	colFieldName      = "col_name"
	colFieldScenario  = "col_scenario"
	colFieldPlayers   = "col_players"
	colFieldLikes     = "col_likes"
	colFieldAvoid     = "col_avoid"
	colFieldAppID     = "col_appid"
	colFieldReason    = "col_reason"
	colFieldNote      = "col_note"
	colFieldRuleKind  = "col_rule_kind"
	colFieldRuleTag   = "col_rule_tag"
	colFieldSceneKind = "col_scene_kind"
	colFieldSceneTag  = "col_scene_tag"
)

var collectionUserAuthority = collection.Authority{User: true, Confirmed: true}

func validCollectionView(v string) bool {
	switch v {
	case colViewList, colViewCreate, colViewDetail, colViewPrefs, colViewAdd, colViewItem, colViewReject, colViewTeam:
		return true
	default:
		return false
	}
}

func validCollectionStateFilter(v string) bool {
	switch v {
	case "", colStateAll, colStateCandidate, colStateShortlisted, colStatePlayed, colStateRejected:
		return true
	default:
		return false
	}
}

func validCollectionScenario(sc collection.Scenario) bool {
	switch sc {
	case collection.Coop, collection.Solo, collection.Deck, collection.Sale, collection.Backlog, collection.Custom:
		return true
	default:
		return false
	}
}

func (a *app) collectionStore() *collectionStore {
	a.initWorkspace()
	return a.collections
}

func newWorkspaceID(prefix string, now time.Time) workspace.ObjectID {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return workspace.ObjectID(fmt.Sprintf("%s_%d_%s", prefix, now.UnixMilli(), hex.EncodeToString(buf[:])))
}

func newCollectionReqID(now time.Time) string {
	return string(newWorkspaceID("req", now))
}

func collectionProfileTarget(caller workspace.Scope) (workspace.ObjectRef, error) {
	return workspace.NewObjectRef(caller, "collection", "profile")
}

// collectionScopeLocal resolves the caller's collection scope from local config
// and cached vanity lookups without triggering any network requests.
func (d *steamData) collectionScopeLocal() (workspace.Scope, string, bool) {
	if d == nil {
		return workspace.Scope{}, "", false
	}
	if d.setup == problemSetup && d.config.SteamID == "" {
		return workspace.PublicScope(), publicTargetScope, true
	}
	if d.setup != "" {
		return workspace.Scope{}, "", false
	}
	id := d.config.SteamID
	if d.config.steamIDIsVanity {
		if d.vanity == nil {
			return workspace.Scope{}, "", false
		}
		cached := d.vanity.Peek(id, vanityTTL)
		if cached == nil {
			return workspace.Scope{}, "", false
		}
		id = *cached
	}
	scope, err := workspace.AccountScope(id)
	if err != nil {
		return workspace.Scope{}, "", false
	}
	return scope, id, true
}

func (a *app) loadCollections(caller workspace.Scope) (active, archived []collection.Collection, err error) {
	store := a.collectionStore()
	headers, err := store.list(caller, listArgs{Limit: new(maxToolLimit)})
	if err != nil {
		return nil, nil, err
	}
	for _, h := range headers {
		ref, refErr := workspace.NewObjectRef(caller, "collection", h.ID)
		if refErr != nil {
			continue
		}
		col, readErr := store.read(caller, ref)
		if readErr != nil {
			continue
		}
		if col.Archived {
			archived = append(archived, col)
		} else {
			active = append(active, col)
		}
	}
	sortCollections := func(list []collection.Collection) {
		slices.SortFunc(list, func(l, r collection.Collection) int {
			if byTime := r.UpdatedAt.Compare(l.UpdatedAt); byTime != 0 {
				return byTime
			}
			return cmp.Compare(l.ID, r.ID)
		})
	}
	sortCollections(active)
	sortCollections(archived)
	return active, archived, nil
}

type collectionStateCounts struct {
	Candidate   int
	Shortlisted int
	Played      int
	Rejected    int
	Total       int
}

func countCollectionStates(items []collection.CandidateItem) collectionStateCounts {
	var c collectionStateCounts
	for _, item := range items {
		c.Total++
		switch item.State {
		case collection.Shortlisted:
			c.Shortlisted++
		case collection.Played:
			c.Played++
		case collection.Rejected:
			c.Rejected++
		default:
			c.Candidate++
		}
	}
	return c
}

func scenarioVisual(sc collection.Scenario) (icon, color string) {
	switch sc {
	case collection.Coop:
		return wire.NavIconPerson, wire.ColorBlue
	case collection.Solo:
		return wire.NavIconSofa, wire.ColorGreen
	case collection.Deck:
		return wire.NavIconCar, wire.ColorTeal
	case collection.Sale:
		return wire.NavIconTag, wire.ColorPurple
	case collection.Backlog:
		return wire.NavIconClock, wire.ColorAmber
	default:
		return wire.NavIconFolder, wire.ColorIndigo
	}
}

func (a *app) findActiveCollectionByScenario(d *steamData, scenario collection.Scenario) (*collection.Collection, int) {
	scope, _, ok := d.collectionScopeLocal()
	if !ok {
		return nil, 0
	}
	active, _, err := a.loadCollections(scope)
	if err != nil || len(active) == 0 {
		return nil, 0
	}
	for i := range active {
		if active[i].Scenario == scenario {
			match := active[i]
			return &match, len(active)
		}
	}
	return nil, len(active)
}

func (a *app) wishlistSaleCollectionButton(d *steamData, t *text) wire.Component {
	ct := collectionTextFor(t)
	if col, _ := a.findActiveCollectionByScenario(d, collection.Sale); col != nil {
		title := truncateRunes(col.Name, 40)
		if col.Budget.Units > 0 && market.ValidCurrency(col.Budget.Currency) {
			title = joinWithDot(title, formatCurrencyAmount(col.Budget.Currency, col.Budget.Units))
		}
		return wire.Component{
			Type:   wire.ComponentButton,
			Key:    "wishlist-sale-collection-entry",
			Title:  title,
			Action: &wire.Action{ID: collectionOpenPrefix + string(col.ID)},
		}
	}
	return wire.Component{
		Type:   wire.ComponentButton,
		Key:    "wishlist-sale-collection-entry",
		Title:  ct.wishlistSaleRowTitle,
		Action: &wire.Action{ID: collectionCreatePresetPrefix + "sale"},
	}
}

func (a *app) wishlistSaleCollectionRow(d *steamData, t *text) wire.Component {
	ct := collectionTextFor(t)
	if col, _ := a.findActiveCollectionByScenario(d, collection.Sale); col != nil {
		counts := countCollectionStates(col.Items)
		sub := fmt.Sprintf(ct.wishlistSaleNoBudgetFmt, counts.Shortlisted, counts.Candidate)
		if col.Budget.Units > 0 && market.ValidCurrency(col.Budget.Currency) {
			sub = fmt.Sprintf(ct.wishlistSaleActiveFmt, formatCurrencyAmount(col.Budget.Currency, col.Budget.Units), counts.Shortlisted, counts.Candidate)
		}
		return wire.Component{
			Type:      wire.ComponentRow,
			Key:       "wishlist-sale-collection-entry",
			Title:     truncateRunes(col.Name, 80),
			Subtitle:  truncateRunes(sub, 160),
			Icon:      wire.NavIconTag,
			IconColor: wire.ColorPurple,
			Badge:     &wire.Badge{Text: ct.wishlistSaleBadge, Color: wire.ColorPurple},
			Action:    &wire.Action{ID: collectionOpenPrefix + string(col.ID)},
		}
	}
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       "wishlist-sale-collection-entry",
		Title:     ct.wishlistSaleRowTitle,
		Subtitle:  ct.wishlistSaleCreateSub,
		Icon:      wire.NavIconTag,
		IconColor: wire.ColorPurple,
		Badge:     &wire.Badge{Text: ct.wishlistSaleStartBadge, Color: wire.ColorPurple},
		Action:    &wire.Action{ID: collectionCreatePresetPrefix + "sale"},
	}
}

func (a *app) backlogCollectionRow(d *steamData, t *text, key string) wire.Component {
	ct := collectionTextFor(t)
	if col, _ := a.findActiveCollectionByScenario(d, collection.Backlog); col != nil {
		counts := countCollectionStates(col.Items)
		return wire.Component{
			Type:      wire.ComponentRow,
			Key:       key,
			Title:     truncateRunes(col.Name, 80),
			Subtitle:  fmt.Sprintf(ct.backlogEntryActiveFmt, counts.Shortlisted, counts.Candidate, counts.Played),
			Icon:      wire.NavIconClock,
			IconColor: wire.ColorAmber,
			Badge:     &wire.Badge{Text: ct.backlogEntryBadge, Color: wire.ColorAmber},
			Action:    &wire.Action{ID: collectionOpenPrefix + string(col.ID)},
		}
	}
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       key,
		Title:     ct.backlogEntryTitle,
		Subtitle:  ct.backlogEntryCreateSub,
		Icon:      wire.NavIconClock,
		IconColor: wire.ColorAmber,
		Badge:     &wire.Badge{Text: ct.wishlistSaleStartBadge, Color: wire.ColorAmber},
		Action:    &wire.Action{ID: collectionCreatePresetPrefix + "backlog"},
	}
}

func (a *app) workspaceCollectionEntryRow(d *steamData, t *text, key, fallbackSub string) wire.Component {
	ct := collectionTextFor(t)
	var active []collection.Collection
	if scope, _, ok := d.collectionScopeLocal(); ok {
		active, _, _ = a.loadCollections(scope)
	}
	sub := fallbackSub
	var badge *wire.Badge
	if len(active) > 0 {
		totalShortlisted := 0
		for _, col := range active {
			totalShortlisted += countCollectionStates(col.Items).Shortlisted
		}
		sub = fmt.Sprintf(ct.libraryActiveFmt, len(active), totalShortlisted)
		badge = &wire.Badge{Text: fmt.Sprintf(ct.activeCountFmt, len(active)), Color: wire.ColorIndigo}
	}
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       key,
		Title:     ct.myCollections,
		Subtitle:  sub,
		Icon:      wire.NavIconFolder,
		IconColor: wire.ColorIndigo,
		Badge:     badge,
		Action:    &wire.Action{ID: collectionsAction},
	}
}

func (a *app) workspaceGuideEntryRow(d *steamData, t *text, key, fallbackSub string) wire.Component {
	gt := guideTextFor(t)
	count := a.countLocalGuides(d)
	var badge *wire.Badge
	if count > 0 {
		badge = &wire.Badge{Text: fmt.Sprintf(gt.activeGuidesFmt, count), Color: wire.ColorBlue}
	}
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       key,
		Title:     gt.entryButton,
		Subtitle:  fallbackSub,
		Icon:      wire.NavIconDoc,
		IconColor: wire.ColorBlue,
		Badge:     badge,
		Action:    &wire.Action{ID: guideHubAction},
	}
}

func (a *app) libraryCollectionsItems(d *steamData, t *text) []wire.Component {
	ct := collectionTextFor(t)
	var active []collection.Collection
	var globalPrefs collection.GlobalPreferences
	if scope, _, ok := d.collectionScopeLocal(); ok {
		active, _, _ = a.loadCollections(scope)
		if profRef, err := collectionProfileTarget(scope); err == nil {
			globalPrefs, _, _ = a.collectionStore().preferences(scope, profRef)
		}
	}

	totalShortlisted := 0
	for _, col := range active {
		totalShortlisted += countCollectionStates(col.Items).Shortlisted
	}

	colSub := ct.libraryEmptySub
	var colBadge *wire.Badge
	if len(active) > 0 {
		colSub = fmt.Sprintf(ct.libraryActiveFmt, len(active), totalShortlisted)
		colBadge = &wire.Badge{Text: fmt.Sprintf(ct.activeCountFmt, len(active)), Color: wire.ColorIndigo}
	} else {
		colBadge = &wire.Badge{Text: ct.newCollectionBtn, Color: wire.ColorBlue}
	}

	prefSub := ct.libraryPrefsSub
	var prefBadge *wire.Badge
	if len(globalPrefs.HardExcludes) > 0 {
		prefBadge = &wire.Badge{Text: fmt.Sprintf(ct.libraryHardExclFmt, len(globalPrefs.HardExcludes)), Color: wire.ColorAmber}
		prefSub = joinWithDot(ct.formatTags(globalPrefs.HardExcludes, 3), ct.prefsHardGuardBadge)
	}

	return []wire.Component{
		{
			Type:      wire.ComponentRow,
			Key:       "library-entry-collections",
			Title:     ct.myCollections,
			Subtitle:  colSub,
			Icon:      wire.NavIconFolder,
			IconColor: wire.ColorIndigo,
			Badge:     colBadge,
			Action:    &wire.Action{ID: collectionsAction},
		},
		{
			Type:      wire.ComponentRow,
			Key:       "library-entry-preferences",
			Title:     ct.prefProfile,
			Subtitle:  prefSub,
			Icon:      wire.NavIconShield,
			IconColor: wire.ColorAmber,
			Badge:     prefBadge,
			Action:    &wire.Action{ID: collectionPrefsAction},
		},
	}
}

func (a *app) collectionsPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	switch st.CollectionView {
	case colViewCreate:
		return a.collectionCreatePage(ctx, d, t, st, refresh)
	case colViewPrefs:
		return a.collectionPreferencesPage(ctx, d, t, st, refresh)
	case colViewDetail, colViewAdd, colViewItem, colViewReject, colViewTeam:
		if st.CollectionID != "" {
			return a.collectionDetailRouter(ctx, d, t, st, refresh)
		}
	}
	return a.collectionsListPage(ctx, d, t, st, refresh)
}

func (a *app) collectionsListPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewList
	st.CollectionID = ""
	st.CollectionItemAppID = 0
	st.CollectionPeers = nil

	caller, _, err := d.collectionCaller(ctx, refresh)
	if err != nil {
		return &wire.View{
			Title: ct.listTitle,
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Key:   "collections-unavailable",
				Title: ct.listTitle,
				Icon:  wire.NavIconFolder,
				Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
				Items: []wire.Component{emptyWithIcon(ct.toastUnavailable, wire.NavIconWarning)},
			}},
		}
	}

	active, archived, loadErr := a.loadCollections(caller)
	var globalPrefs collection.GlobalPreferences
	if profRef, refErr := collectionProfileTarget(caller); refErr == nil {
		globalPrefs, _, _ = a.collectionStore().preferences(caller, profRef)
	}

	totalShortlisted := 0
	for _, col := range active {
		totalShortlisted += countCollectionStates(col.Items).Shortlisted
	}

	scopeBadge := wire.Badge{Text: ct.scopeAccountBadge, Color: wire.ColorBlue}
	if caller == workspace.PublicScope() {
		scopeBadge = wire.Badge{Text: ct.scopePublicBadge, Color: wire.ColorGray}
	}
	badges := []wire.Badge{scopeBadge}
	if len(active) > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf(ct.activeCountFmt, len(active)), Color: wire.ColorIndigo})
	}

	headerFacts := []wire.Fact{
		{Icon: wire.NavIconFolder, Label: ct.factActiveLists, Value: strconv.Itoa(len(active))},
		{Icon: wire.NavIconStar, Label: ct.factShortlisted, Value: strconv.Itoa(totalShortlisted)},
		{Icon: wire.NavIconShield, Label: ct.factHardExcludes, Value: strconv.Itoa(len(globalPrefs.HardExcludes))},
	}

	headerItems := []wire.Component{
		{
			Type:     wire.ComponentHeader,
			Key:      "collections-header-card",
			Title:    ct.listTitle,
			Subtitle: ct.listSubtitle,
			Badges:   badges,
			Facts:    headerFacts,
		},
		{
			Type:   wire.ComponentButton,
			Key:    "collections-new-btn",
			Title:  ct.newCollectionBtn,
			Action: &wire.Action{ID: collectionCreateOpenAction},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "collections-prefs-btn",
			Title:  ct.prefProfile,
			Action: &wire.Action{ID: collectionPrefsAction},
		},
	}

	headerSec := wire.Section{
		Key:   "collections-header",
		Span:  wire.SectionSpanFull,
		Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
		Items: headerItems,
	}
	if loadErr != nil {
		headerSec.Footer = ct.toastUnavailable
	}

	sections := []wire.Section{headerSec}

	presetTiles := make([]wire.Tile, 0, len(ct.presets))
	for _, preset := range ct.presets {
		presetTiles = append(presetTiles, wire.Tile{
			Key:      "preset-tile-" + preset.ID,
			Title:    truncateRunes(preset.Title, 40),
			Subtitle: truncateRunes(preset.Subtitle, 80),
			Icon:     preset.Icon,
			Color:    preset.Color,
			Badge:    &wire.Badge{Text: preset.Badge, Color: preset.Color},
			Action:   &wire.Action{ID: collectionCreatePresetPrefix + preset.ID},
		})
	}

	if len(active) == 0 {
		sections = append(sections,
			wire.Section{
				Key:  "collections-empty",
				Span: wire.SectionSpanFull,
				Items: []wire.Component{{
					Type:      wire.ComponentEmpty,
					Key:       "collections-empty-state",
					Title:     ct.emptyTitle,
					Detail:    ct.emptyDetail,
					Icon:      wire.NavIconFolder,
					IconColor: wire.ColorIndigo,
				}},
			},
			wire.Section{
				Key:       "collections-presets",
				Title:     ct.presetsSectionTitle,
				Icon:      wire.NavIconPlus,
				IconColor: wire.ColorBlue,
				Span:      wire.SectionSpanFull,
				Items: []wire.Component{{
					Type:       wire.ComponentGrid,
					Key:        "collections-presets-grid",
					MaxColumns: 3,
					Tiles:      presetTiles,
				}},
			},
		)
	} else {
		activeItems := make([]wire.Component, 0, len(active))
		for _, col := range active {
			activeItems = append(activeItems, collectionSummaryRow(ct, col, false))
		}
		sections = append(sections,
			wire.Section{
				Key:       "collections-active",
				Title:     ct.activeSectionTitle,
				Icon:      wire.NavIconFolder,
				IconColor: wire.ColorIndigo,
				Span:      wire.SectionSpanFull,
				Columns:   2,
				Link:      &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
				Items:     activeItems,
			},
			wire.Section{
				Key:       "collections-quick-presets",
				Title:     ct.quickPresetsTitle,
				Icon:      wire.NavIconPlus,
				IconColor: wire.ColorBlue,
				Span:      wire.SectionSpanFull,
				Items: []wire.Component{{
					Type:       wire.ComponentGrid,
					Key:        "collections-quick-presets-grid",
					MaxColumns: 3,
					Tiles:      presetTiles,
				}},
			},
		)
	}

	if len(archived) > 0 {
		archItems := make([]wire.Component, 0, len(archived)+1)
		if !st.CollectionShowArchived {
			archItems = append(archItems, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "collections-show-archived",
				Title:  fmt.Sprintf(ct.showArchivedFmt, len(archived)),
				Action: &wire.Action{ID: collectionToggleArchivedAction},
			})
		} else {
			archItems = append(archItems, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "collections-hide-archived",
				Title:  ct.hideArchivedBtn,
				Action: &wire.Action{ID: collectionToggleArchivedAction},
			})
			for _, col := range archived {
				archItems = append(archItems, collectionSummaryRow(ct, col, true))
			}
		}
		sections = append(sections, wire.Section{
			Key:     "collections-archived",
			Title:   ct.archivedSectionTitle,
			Icon:    wire.NavIconClock,
			Span:    wire.SectionSpanFull,
			Columns: 2,
			Items:   archItems,
		})
	}

	return &wire.View{
		Title:    ct.listTitle,
		Layout:   wire.LayoutColumns,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func collectionSummaryRow(ct collectionText, col collection.Collection, archived bool) wire.Component {
	counts := countCollectionStates(col.Items)
	icon, color := scenarioVisual(col.Scenario)
	id := string(col.ID)

	var subParts []string
	if col.Scenario == collection.Coop || col.Players > 1 {
		if len(col.Members) > 0 {
			subParts = append(subParts, fmt.Sprintf(ct.playersWithPeersFmt, col.Players, len(col.Members)))
		} else {
			subParts = append(subParts, fmt.Sprintf(ct.playersCountFmt, col.Players))
		}
	} else {
		subParts = append(subParts, ct.soloLabel)
	}
	subParts = append(subParts, fmt.Sprintf(ct.countsFullFmt, counts.Candidate, counts.Shortlisted, counts.Played, counts.Rejected))
	if tags := ct.formatTags(col.Preferences.Likes, 2); tags != "" {
		subParts = append(subParts, tags)
	}
	if !col.UpdatedAt.IsZero() {
		subParts = append(subParts, fmt.Sprintf(ct.updatedOnFmt, col.UpdatedAt.UTC().Format(time.DateOnly)))
	}

	badge := &wire.Badge{Text: ct.scenarioLabel(col.Scenario), Color: color}
	if archived {
		badge = &wire.Badge{Text: ct.archivedBadge, Tone: wire.ToneCaution}
	}

	row := wire.Component{
		Type:      wire.ComponentRow,
		Key:       "collection-card-" + id,
		Title:     truncateRunes(col.Name, 100),
		Subtitle:  truncateRunes(joinWithDot(subParts...), 240),
		Value:     fmt.Sprintf(ct.countsCompactFmt, counts.Shortlisted, counts.Candidate),
		Icon:      icon,
		IconColor: color,
		Badge:     badge,
		Action:    &wire.Action{ID: collectionOpenPrefix + id},
	}
	if archived {
		row.Actions = []wire.RowAction{{
			Title:  ct.unarchiveBtn,
			Icon:   wire.NavIconRefresh,
			Action: wire.Action{ID: collectionUnarchivePrefix + id},
		}}
	} else {
		row.Actions = []wire.RowAction{
			{
				Title:  ct.editRulesAction,
				Icon:   wire.NavIconSettings,
				Action: wire.Action{ID: collectionOpenPrefsPrefix + id},
			},
			{
				Title: ct.archiveBtn,
				Icon:  wire.NavIconFolder,
				Action: wire.Action{
					ID:      collectionArchivePrefix + id,
					Confirm: ct.archiveConfirm,
				},
			},
		}
	}
	return row
}

func presetByID(ct collectionText, id string) (collectionPresetSpec, bool) {
	for _, p := range ct.presets {
		if p.ID == id {
			return p, true
		}
	}
	return collectionPresetSpec{}, false
}

func (a *app) collectionCreatePage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewCreate

	preset, hasPreset := presetByID(ct, st.CollectionScenario)
	if !hasPreset {
		preset = ct.presets[len(ct.presets)-1]
	}
	defaultScenario := preset.Scenario
	if !validCollectionScenario(defaultScenario) {
		defaultScenario = collection.Custom
	}
	defaultPlayers := max(1, preset.Players)
	if len(st.CollectionPeers) > 0 && defaultPlayers <= len(st.CollectionPeers) {
		defaultPlayers = min(5, len(st.CollectionPeers)+1)
	}

	var globalPrefs collection.GlobalPreferences
	if caller, _, err := d.collectionCaller(ctx, false); err == nil {
		if profRef, refErr := collectionProfileTarget(caller); refErr == nil {
			globalPrefs, _, _ = a.collectionStore().preferences(caller, profRef)
		}
	}

	headerTitle := ct.createTitle
	if hasPreset && preset.ID != "custom" {
		headerTitle = ct.createTitle + " · " + preset.Title
	}
	inheritText := ct.createNoInherited
	if len(globalPrefs.HardExcludes) > 0 {
		inheritText = fmt.Sprintf(ct.createInheritedFmt, ct.formatTags(globalPrefs.HardExcludes, 5))
	}

	formItems := []wire.Component{
		{
			Type:     wire.ComponentHeader,
			Key:      "col-create-header",
			Title:    truncateRunes(headerTitle, 120),
			Subtitle: ct.createSubtitle,
			Badges:   []wire.Badge{{Text: preset.Badge, Color: preset.Color}},
		},
		{
			Type:        wire.ComponentField,
			Key:         "col-create-name",
			Kind:        wire.FieldKindText,
			Label:       ct.createNameLabel,
			Name:        colFieldName,
			Value:       preset.DefaultName,
			Placeholder: ct.createNamePlaceholder,
		},
		{
			Type:  wire.ComponentField,
			Key:   "col-create-scenario",
			Kind:  wire.FieldKindChoice,
			Label: ct.createScenarioLabel,
			Name:  colFieldScenario,
			Value: string(defaultScenario),
			Choices: []wire.Choice{
				{Value: string(collection.Coop), Title: ct.scenarioLabel(collection.Coop)},
				{Value: string(collection.Solo), Title: ct.scenarioLabel(collection.Solo)},
				{Value: string(collection.Deck), Title: ct.scenarioLabel(collection.Deck)},
				{Value: string(collection.Sale), Title: ct.scenarioLabel(collection.Sale)},
				{Value: string(collection.Backlog), Title: ct.scenarioLabel(collection.Backlog)},
				{Value: string(collection.Custom), Title: ct.scenarioLabel(collection.Custom)},
			},
		},
		{
			Type:  wire.ComponentField,
			Key:   "col-create-players",
			Kind:  wire.FieldKindChoice,
			Label: ct.createPlayersLabel,
			Name:  colFieldPlayers,
			Value: strconv.Itoa(defaultPlayers),
			Choices: []wire.Choice{
				{Value: "1", Title: "1"},
				{Value: "2", Title: "2"},
				{Value: "3", Title: "3"},
				{Value: "4", Title: "4"},
				{Value: "5", Title: "5"},
			},
		},
		{
			Type:        wire.ComponentField,
			Key:         "col-create-likes",
			Kind:        wire.FieldKindText,
			Label:       ct.createLikesLabel,
			Name:        colFieldLikes,
			Value:       preset.DefaultLikes,
			Placeholder: ct.createLikesHint,
		},
		{
			Type:        wire.ComponentField,
			Key:         "col-create-avoid",
			Kind:        wire.FieldKindText,
			Label:       ct.createAvoidLabel,
			Name:        colFieldAvoid,
			Value:       preset.DefaultAvoid,
			Placeholder: ct.createAvoidHint,
		},
		{
			Type:  wire.ComponentText,
			Key:   "col-create-inherit",
			Text:  inheritText,
			Style: "secondary",
		},
		{
			Type:   wire.ComponentButton,
			Key:    "col-create-submit-btn",
			Title:  ct.createSubmitBtn,
			Action: &wire.Action{ID: collectionCreateSubmitAction, Submit: true},
		},
	}

	sections := []wire.Section{{
		Key:   "col-create-form",
		Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToListAction}},
		Items: formItems,
	}}

	if defaultScenario == collection.Coop && d.config.FriendsRadarEnabled && d.hasKey() {
		activity := d.readFriendActivity(ctx, true, refresh)
		if len(activity.players) > 0 {
			friendItems := []wire.Component{{
				Type:  wire.ComponentText,
				Key:   "col-create-friends-hint",
				Text:  ct.createFriendsHint,
				Style: "secondary",
			}}
			limit := min(len(activity.players), 8)
			for _, friend := range activity.players[:limit] {
				name := cmp.Or(friend.Name, t.unknownFriend)
				chosen := slices.Contains(st.CollectionPeers, friend.SteamID)
				row := wire.Component{
					Type:     wire.ComponentRow,
					Key:      "col-create-peer-" + friend.SteamID,
					Title:    name,
					Subtitle: t.states[friend.State],
					Avatar:   playerAvatar(&friend, name),
				}
				if chosen || len(st.CollectionPeers) < collection.MaxMembers {
					row.Action = &wire.Action{ID: collectionCreatePeerTogglePrefix + friend.SteamID}
				}
				if chosen {
					row.Badge = &wire.Badge{Text: t.coopUI.selected, Tone: wire.TonePositive}
				}
				friendItems = append(friendItems, row)
			}
			title := ct.createFriendsTitle
			if len(st.CollectionPeers) > 0 {
				title = joinWithDot(title, fmt.Sprintf(ct.createFriendsCountFmt, len(st.CollectionPeers)))
			}
			sections = append(sections, wire.Section{
				Key:       "col-create-friends",
				Title:     title,
				Icon:      wire.NavIconPerson,
				IconColor: wire.ColorBlue,
				Items:     friendItems,
			})
		}
	}

	return &wire.View{
		Title:    ct.createTitle,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func parseCommaTags(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == '、' || r == ';' || r == '；' || r == '\n'
	})
	var out []string
	for _, p := range parts {
		tag := strings.ToLower(strings.TrimSpace(p))
		if tag == "" || utf8.RuneCountInString(tag) > 48 || slices.Contains(out, tag) {
			continue
		}
		out = append(out, tag)
	}
	return out
}

func collectionStateValueBindings(model *wire.DataModel) wire.ExprBindings {
	if model == nil {
		return nil
	}
	if _, ok := model.AdditionalProperties[colStateModelKey]; !ok {
		return nil
	}
	binding, _ := json.Marshal(map[string][]string{"$expr": {wire.ExprOpGet, colStateModelKey}})
	return wire.ExprBindings{colStateModelKey: binding}
}

func (a *app) handleCollectionAction(ctx context.Context, r *ext.UIRequest, t *text, st *pageState) (*wire.ActionResult, bool, error) {
	ct := collectionTextFor(t)
	action := r.Action

	switch action {
	case collectionBudgetAction:
		units, ok := market.ParseUnits(r.Values[saleBudgetField])
		if !ok || !st.Collections || st.CollectionView != colViewDetail || st.CollectionID == "" {
			return nil, true, invalid(t.sale.invalid)
		}
		budget := collection.Budget{Currency: st.SaleCurrency, Units: units}
		return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{Kind: collection.SetBudget, Budget: budget}}, "")
	case collectionDiscussAction:
		if !st.Collections || st.CollectionID == "" || st.CollectionView != colViewDetail && st.CollectionView != colViewItem {
			return nil, true, invalid(t.invalidAction)
		}
		_, _, target, list, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, false)
		if err != nil || list.Archived {
			return nil, true, invalid(t.invalidAction)
		}
		focus := workspace.ObjectID("summary")
		if st.CollectionView == colViewItem {
			if _, ok := list.Item(st.CollectionItemAppID); !ok {
				return nil, true, invalid(t.invalidAction)
			}
			focus = workspace.ObjectID("game_" + appIDText(st.CollectionItemAppID))
		}
		return a.openWorkspace(r, target, focus)
	case collectionsAction:
		return pushPage(pageState{Collections: true, CollectionView: colViewList}), true, nil
	case collectionPrefsAction:
		return pushPage(pageState{Collections: true, CollectionView: colViewPrefs}), true, nil
	case collectionPrefsFromDetail:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionView = colViewPrefs
		st.CollectionItemAppID = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionCreateOpenAction:
		st.Collections = true
		st.CollectionView = colViewCreate
		st.CollectionScenario = "custom"
		st.CollectionPeers = nil
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionBackToListAction:
		st.Collections = true
		st.CollectionView = colViewList
		st.CollectionID = ""
		st.CollectionScenario = ""
		st.CollectionItemAppID = 0
		st.CollectionPeers = nil
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionBackToDetailAction:
		if !st.Collections || st.CollectionID == "" {
			st.Collections = true
			st.CollectionView = colViewList
		} else {
			st.CollectionView = colViewDetail
			st.CollectionItemAppID = 0
			st.CollectionPeers = nil
		}
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionToggleArchivedAction:
		if !st.Collections {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionShowArchived = !st.CollectionShowArchived
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionCreateSubmitAction:
		if !st.Collections || st.CollectionView != colViewCreate {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionCreateSubmit(ctx, r, t, ct, st)
	case collectionStateFilterAction:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		val := r.Values[colStateModelKey]
		if !validCollectionStateFilter(val) {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionState = val
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionArchiveCurrentAction, collectionUnarchiveCurrent:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionArchive(ctx, t, ct, st, st.CollectionID, action == collectionArchiveCurrentAction)
	case collectionAddOpenAction:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionView = colViewAdd
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionAddSubmitAction:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionAddSubmit(ctx, r, t, ct, st)
	case collectionTeamOpenAction:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		caller, _, err := a.steamData.collectionCaller(ctx, false)
		if err == nil {
			if ref, refErr := workspace.NewObjectRef(caller, "collection", workspace.ObjectID(st.CollectionID)); refErr == nil {
				if col, readErr := a.collectionStore().read(caller, ref); readErr == nil {
					st.CollectionPeers = slices.Clone(col.Members)
				}
			}
		}
		st.CollectionView = colViewTeam
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	case collectionTeamSaveAction:
		if !st.Collections || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionTeamSave(ctx, r, t, ct, st)
	case collectionItemNoteSaveAction:
		if !st.Collections || st.CollectionID == "" || st.CollectionItemAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionNoteSave(ctx, r, t, ct, st)
	case collectionItemLockToggleAction:
		if !st.Collections || st.CollectionID == "" || st.CollectionItemAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionLockToggle(ctx, t, ct, st)
	case collectionRejectSubmitAction:
		if !st.Collections || st.CollectionID == "" || st.CollectionItemAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		reason := strings.TrimSpace(r.Values[colFieldReason])
		if reason == "" {
			return nil, true, invalid(ct.rejectRequired)
		}
		return a.handleCollectionReject(ctx, t, ct, st, st.CollectionItemAppID, reason)
	case collectionGlobalRuleAddAction:
		if !st.Collections || st.CollectionView != colViewPrefs {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleGlobalRuleForm(ctx, r, t, ct, st)
	case collectionSceneRuleAddAction:
		if !st.Collections || st.CollectionView != colViewPrefs || st.CollectionID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleSceneRuleForm(ctx, r, t, ct, st)
	}

	if presetID, ok := strings.CutPrefix(action, collectionCreatePresetPrefix); ok {
		if _, exists := presetByID(ct, presetID); !exists {
			return nil, true, invalid(t.invalidAction)
		}
		if !st.Collections {
			return pushPage(pageState{Collections: true, CollectionView: colViewCreate, CollectionScenario: presetID}), true, nil
		}
		st.CollectionView = colViewCreate
		st.CollectionScenario = presetID
		st.CollectionPeers = nil
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if peerID, ok := strings.CutPrefix(action, collectionCreatePeerTogglePrefix); ok {
		if !st.Collections || (st.CollectionView != colViewCreate && st.CollectionView != colViewTeam) || !validSteamID(peerID) {
			return nil, true, invalid(t.invalidAction)
		}
		if idx := slices.Index(st.CollectionPeers, peerID); idx >= 0 {
			st.CollectionPeers = slices.Delete(st.CollectionPeers, idx, idx+1)
		} else if len(st.CollectionPeers) < collection.MaxMembers {
			st.CollectionPeers = append(st.CollectionPeers, peerID)
		}
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if colID, ok := strings.CutPrefix(action, collectionOpenPrefsPrefix); ok {
		if !workspace.ObjectID(colID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		st.Collections = true
		st.CollectionView = colViewPrefs
		st.CollectionID = colID
		st.CollectionItemAppID = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if colID, ok := strings.CutPrefix(action, collectionOpenPrefix); ok {
		if !workspace.ObjectID(colID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		if !st.Collections {
			return pushPage(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: colID, CollectionState: colStateAll}), true, nil
		}
		st.CollectionView = colViewDetail
		st.CollectionID = colID
		st.CollectionState = colStateAll
		st.CollectionItemAppID = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if colID, ok := strings.CutPrefix(action, collectionArchivePrefix); ok {
		if !st.Collections || !workspace.ObjectID(colID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionArchive(ctx, t, ct, st, colID, true)
	}
	if colID, ok := strings.CutPrefix(action, collectionUnarchivePrefix); ok {
		if !st.Collections || !workspace.ObjectID(colID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionArchive(ctx, t, ct, st, colID, false)
	}

	return a.handleCollectionDetailAndPrefsPrefixAction(ctx, r, t, ct, st)
}

func (a *app) handleCollectionCreateSubmit(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	name := strings.TrimSpace(r.Values[colFieldName])
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return nil, true, invalid(ct.createNameRequired)
	}
	sc := collection.Scenario(strings.TrimSpace(r.Values[colFieldScenario]))
	if !validCollectionScenario(sc) {
		sc = collection.Custom
	}
	players, err := strconv.Atoi(strings.TrimSpace(r.Values[colFieldPlayers]))
	if err != nil || players < 1 || players > 16 {
		players = 1
	}
	var members []string
	if sc == collection.Coop && len(st.CollectionPeers) > 0 {
		if len(st.CollectionPeers) >= players {
			return nil, true, invalid(ct.createTeamTooBig)
		}
		members = slices.Clone(st.CollectionPeers)
	}

	caller, _, err := a.steamData.collectionCaller(ctx, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	now := a.clock().UTC()
	colID := newWorkspaceID("col", now)
	target, err := workspace.NewObjectRef(caller, "collection", colID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: ct.toastUnavailable}
	}

	ops := []collection.Operation{{
		Kind:     collection.Create,
		Name:     name,
		Scenario: sc,
		Players:  players,
		Members:  members,
	}}
	for _, tag := range parseCommaTags(r.Values[colFieldLikes]) {
		if len(ops) >= collection.MaxOperations {
			break
		}
		ops = append(ops, collection.Operation{
			Kind:   collection.UpdatePreferences,
			Change: collection.RuleChange{Rule: collection.Like, Tag: tag},
		})
	}
	for _, tag := range parseCommaTags(r.Values[colFieldAvoid]) {
		if len(ops) >= collection.MaxOperations {
			break
		}
		ops = append(ops, collection.Operation{
			Kind:   collection.UpdatePreferences,
			Change: collection.RuleChange{Rule: collection.Avoid, Tag: tag},
		})
	}

	edit := workspace.Edit[[]collection.Operation]{
		ExpectedRevision: 0,
		RequestID:        newCollectionReqID(now),
		Operation:        ops,
	}
	if _, _, err := a.collectionStore().apply(caller, target, edit, collectionUserAuthority); err != nil {
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}

	st.CollectionView = colViewDetail
	st.CollectionID = string(colID)
	st.CollectionState = colStateAll
	st.CollectionScenario = ""
	st.CollectionPeers = nil
	return &wire.ActionResult{
		View:  a.page(ctx, t, *st, false),
		Toast: ct.createdToast,
	}, true, nil
}

func (a *app) handleCollectionArchive(ctx context.Context, t *text, ct collectionText, st *pageState, colID string, archive bool) (*wire.ActionResult, bool, error) {
	caller, _, err := a.steamData.collectionCaller(ctx, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	target, err := workspace.NewObjectRef(caller, "collection", workspace.ObjectID(colID))
	if err != nil {
		return nil, true, invalid(t.invalidAction)
	}
	current, err := a.collectionStore().read(caller, target)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	kind := collection.Archive
	toast := ct.toastArchived
	if !archive {
		kind = collection.Unarchive
		toast = ct.toastUnarchived
	}
	edit := workspace.Edit[[]collection.Operation]{
		ExpectedRevision: current.Revision,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation:        []collection.Operation{{Kind: kind}},
	}
	if _, _, err := a.collectionStore().apply(caller, target, edit, collectionUserAuthority); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return &wire.ActionResult{
		View:  a.page(ctx, t, *st, false),
		Toast: toast,
	}, true, nil
}

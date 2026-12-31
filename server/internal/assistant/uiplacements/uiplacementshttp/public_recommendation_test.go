package uiplacementshttp

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func placementsOn(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, host string) []string {
	var entries []string
	for _, bucket := range buckets {
		if bucket.Scope == scope && bucket.RegionID == region {
			for _, entry := range bucket.Entries {
				if entry.Binding != nil && slices.Contains(entry.Binding.Hosts, host) {
					entries = append(entries, entry.ID.String()+"="+string(entry.Visibility))
				}
			}
		}
	}
	return entries
}

func TestPublicRecommendationInitializesWebCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil)
	state := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)
	// Where Web's own defaults (#44011) differ from what the shared buckets carry.
	onWeb := map[assistantwire.UIPlacementRegionID]string{
		"core/conversation.task-tray": `
			core/conversation.task-tray-bar=pinned core/conversation.task-tray-needs=pinned core/conversation.task-tray-running=pinned
			core/conversation.task-tray-verify=pinned core/conversation.task-tray-parked=hidden core/conversation.task-tray-review=pinned
			core/conversation.task-tray-finished=hidden core/conversation.task-tray-wrapup=hidden core/conversation.task-tray-summary=hidden
			core/conversation.decision-reply-images=hidden`,
		"core/message.footer": `
			core/message.copy=pinned core/message.fork=pinned core/message.quote=pinned core/message.translate=pinned core/message.turn-usage=pinned
			core/message.edit=pinned core/message.scroll-to-top=pinned
			core/message.star=more core/message.pin=more core/message.forward=more core/message.share-image=more core/message.use-as-context=more
			core/message.save-as-prompt=more core/message.select-text=more
			core/message.rewind-conversation=more core/message.rewind-code=more core/message.rewind-fork=hidden
			core/message.delete=more core/message.add-to-outline=hidden core/message.react=hidden`,
		"core/message.selection-toolbar": `
			core/message.selection-copy=pinned core/message.selection-share=pinned core/message.selection-translate=pinned
			core/message.selection-ask-on-side=pinned core/message.selection-add-image=hidden`,
		"core/composer.status-bar": `
			core/composer.status-source=hidden core/composer.status-workspace=pinned core/composer.status-quota=hidden`,
		"core/navigation.sidebar-header": `
			core/navigation.search-chats=pinned core/navigation.open-split=pinned core/navigation.theme=more core/navigation.fullscreen=hidden`,
		"core/navigation.sidebar-conversations": `
			core/navigation.conversation-display=pinned core/navigation.conversation-create=pinned
			core/navigation.conversation-status-counts=hidden core/navigation.conversation-hover-card=pinned
			core/navigation.conversation-view-all=pinned
			core/navigation.conversation-pinned-section=pinned core/navigation.conversation-tag-groups=pinned
			core/navigation.conversation-waiting-section=pinned core/navigation.conversation-recent-section=pinned
			core/navigation.conversation-direction-todos=pinned core/navigation.conversation-direction-details=pinned
			core/navigation.conversation-row-todo-tag=pinned core/navigation.conversation-row-machine=hidden
			core/navigation.conversation-row-origin=hidden core/navigation.conversation-row-timestamp=pinned
			core/navigation.conversation-row-secondary-hints=pinned
			core/navigation.conversation-row-direction-badge=hidden
			core/navigation.conversation-create-direction=hidden
			core/navigation.conversation-direction-todo-tree=hidden`,
		"core/navigation.sidebar-hover-card": `
			core/navigation.hover-preview=pinned core/navigation.hover-chips=pinned core/navigation.hover-activity=hidden
			core/navigation.hover-machine=pinned core/navigation.hover-workspace=pinned core/navigation.hover-branch=pinned
			core/navigation.hover-source=pinned core/navigation.hover-todo=pinned`,
		"core/navigation.sidebar-agents": `
			core/navigation.sidebar-agents-section=pinned core/navigation.sidebar-agents-counts=pinned
			core/navigation.sidebar-agents-pinned-chip=hidden core/navigation.sidebar-agents-display=pinned
			core/navigation.sidebar-agents-add=pinned core/navigation.sidebar-history=hidden core/navigation.sidebar-terminal=pinned
			core/navigation.sidebar-agents-archives=hidden core/navigation.sidebar-agents-mark-all-seen=hidden
			core/navigation.sidebar-agents-snoozed=hidden core/navigation.sidebar-agents-hidden=hidden`,
		"core/navigation.sidebar-conversation-menu": `
			core/navigation.conversation-mark-read=more core/navigation.conversation-rename=more core/navigation.conversation-group=more
			core/navigation.conversation-move-direction=more core/navigation.conversation-compact=more core/navigation.conversation-clear=more
			core/navigation.conversation-new-main=more core/navigation.conversation-copy-id=more core/navigation.conversation-archive=more
			core/navigation.conversation-delete=more`,
	}
	for _, tc := range []struct {
		region assistantwire.UIPlacementRegionID
		want   string
	}{
		{ConversationHeader, `
			core/conversation.tasks=pinned core/conversation.locate-in-sidebar=pinned core/conversation.session-overview=pinned
			core/conversation.files=pinned core/conversation.new-chat=pinned core/conversation.share=more core/conversation.find=more
			core/conversation.knowledge=more core/conversation.ask-on-side=more core/conversation.rename=more
			core/conversation.auto-rename=hidden core/conversation.export=more core/conversation.archive=more core/conversation.terminal=more
			core/conversation.compact=more core/conversation.new-segment=more core/conversation.clear=more core/conversation.new-main=more core/conversation.pin=more core/conversation.group=hidden
			core/conversation.mute=more core/conversation.git=more core/conversation.review-changes=more
			core/conversation.copy-session-id=more core/conversation.delete=more
			core/conversation.move-direction=more core/conversation.background-activity=more core/conversation.direction-handoff=hidden core/conversation.rewind-list=hidden
			core/conversation.extension-panels=hidden core/conversation.bot-chats=hidden`},
		{"core/conversation.rewind", "core/conversation.rewind-turn=hidden"},
		{"core/conversation.compact-window", "core/conversation.compact-window-override=hidden core/conversation.compact-window-apply-global=hidden"},
		{"core/conversation.chrome", `
			core/conversation.nav-rail=pinned core/conversation.relation-bar=pinned core/conversation.topics-bar=pinned
			core/conversation.pinned-anchor-bar=pinned core/conversation.goal-bar=pinned
			core/conversation.running-status-bar=pinned core/conversation.queue-strip=pinned
			core/conversation.question-outline=hidden`},
		{"core/conversation.task-tray", `
			core/conversation.task-tray-bar=pinned core/conversation.task-tray-needs=pinned core/conversation.task-tray-running=pinned
			core/conversation.task-tray-verify=pinned core/conversation.task-tray-parked=pinned core/conversation.task-tray-review=pinned
			core/conversation.task-tray-finished=pinned core/conversation.task-tray-wrapup=pinned core/conversation.task-tray-summary=pinned
			core/conversation.decision-reply-images=hidden`},
		{"core/message.footer", `
			core/message.copy=pinned core/message.fork=pinned core/message.quote=pinned core/message.translate=pinned core/message.turn-usage=pinned
			core/message.pin=more core/message.forward=more core/message.share-image=more core/message.star=more core/message.save-as-prompt=more
			core/message.edit=pinned core/message.select-text=more core/message.scroll-to-top=pinned core/message.use-as-context=more
			core/message.rewind-conversation=more core/message.rewind-code=more core/message.rewind-fork=hidden core/message.add-to-outline=hidden core/message.react=hidden
			core/message.delete=more`},
		{"core/message.more", `
			core/message.read-side-threads=hidden core/message.send-to-parent=hidden core/message.promote-side-question=hidden
			core/message.publish-review=hidden core/message.pick-for-forward=hidden`},
		{"core/message.process-blocks", `
			core/message.background-activity=hidden core/message.turn-memory=hidden core/message.thinking-block=pinned core/message.work-steps=pinned core/message.answer-body=pinned
			core/message.turn-sources=pinned core/message.turn-changes=pinned`},
		{"core/message.selection-toolbar", `
			core/message.selection-copy=pinned core/message.selection-share=pinned core/message.selection-translate=pinned
			core/message.selection-ask-on-side=pinned core/message.selection-add-image=pinned`},
		{"core/composer.actions", `
			core/composer.open-attachments=pinned core/composer.model=pinned module/voice/dictation=pinned core/composer.context-meter=pinned
			core/composer.attach-local=more core/composer.attach-plan=more core/composer.reference-file=more
			core/composer.reference-session=more core/composer.reference-skill=more core/composer.permission-mode=pinned core/composer.follow-up-mode=hidden`},
		{"core/composer.draft-tools", "core/composer.draft-preview=hidden"},
		{"core/composer.status-bar", `
			core/composer.status-source=pinned core/composer.status-workspace=pinned core/composer.status-quota=pinned`},
		{"core/navigation.sidebar-header", `
			core/navigation.search-chats=pinned core/navigation.open-split=pinned core/navigation.theme=pinned core/navigation.fullscreen=hidden`},
		{"core/navigation.sidebar-conversations", `
			core/navigation.conversation-display=pinned core/navigation.conversation-create=pinned
			core/navigation.conversation-status-counts=pinned core/navigation.conversation-hover-card=pinned
			core/navigation.conversation-view-all=pinned
			core/navigation.conversation-pinned-section=pinned core/navigation.conversation-tag-groups=pinned
			core/navigation.conversation-waiting-section=pinned core/navigation.conversation-recent-section=pinned
			core/navigation.conversation-direction-todos=pinned core/navigation.conversation-direction-details=pinned
			core/navigation.conversation-row-todo-tag=pinned core/navigation.conversation-row-machine=hidden
			core/navigation.conversation-row-origin=pinned core/navigation.conversation-row-timestamp=pinned
			core/navigation.conversation-row-secondary-hints=pinned
			core/navigation.conversation-row-direction-badge=hidden
			core/navigation.conversation-create-direction=hidden
			core/navigation.conversation-direction-todo-tree=hidden`},
		{"core/navigation.sidebar-hover-card", `
			core/navigation.hover-preview=pinned core/navigation.hover-chips=pinned core/navigation.hover-activity=pinned
			core/navigation.hover-machine=pinned core/navigation.hover-workspace=pinned core/navigation.hover-branch=pinned
			core/navigation.hover-source=pinned core/navigation.hover-todo=pinned`},
		{"core/navigation.sidebar-agents", `
			core/navigation.sidebar-agents-section=pinned core/navigation.sidebar-agents-counts=pinned
			core/navigation.sidebar-agents-pinned-chip=pinned core/navigation.sidebar-agents-display=pinned
			core/navigation.sidebar-agents-add=pinned core/navigation.sidebar-history=pinned core/navigation.sidebar-terminal=pinned
			core/navigation.sidebar-agents-archives=hidden core/navigation.sidebar-agents-mark-all-seen=hidden
			core/navigation.sidebar-agents-snoozed=hidden core/navigation.sidebar-agents-hidden=hidden`},
		{"core/navigation.sidebar-footer", "core/navigation.sidebar-spaces=pinned core/navigation.sidebar-usage=pinned"},
		{"core/navigation.sidebar-conversation-menu", `
			core/navigation.conversation-group=more core/navigation.conversation-mark-read=more core/navigation.conversation-compact=more
			core/navigation.conversation-clear=more core/navigation.conversation-new-main=more core/navigation.conversation-move-direction=more
			core/navigation.conversation-rename=more core/navigation.conversation-archive=more core/navigation.conversation-copy-id=more
			core/navigation.conversation-delete=more`},
		{"core/navigation.mobile-tab-bar", "core/navigation.phone-messages=hidden core/navigation.phone-external-chats=pinned"},
		{"core/usage.popover", `
			core/usage.refresh=pinned core/usage.view-toggle=pinned core/usage.scale-toggle=pinned
			core/usage.pinned-bar=pinned core/usage.reset-timeline=pinned core/usage.unconnected=pinned`},
	} {
		t.Run(tc.region.String(), func(t *testing.T) {
			want := strings.Fields(tc.want)
			if got := placementsOn(state.Effective, "regular", tc.region, "web"); !slices.Equal(got, want) {
				t.Fatalf("regular Web placements = %v, want %v", got, want)
			}
			if tc.region == ConversationHeader {
				for i, entry := range want {
					switch entry {
					case "core/conversation.tasks=pinned", "core/conversation.locate-in-sidebar=pinned",
						"core/conversation.session-overview=pinned", "core/conversation.files=pinned", "core/conversation.new-chat=pinned":
						want[i] = strings.TrimSuffix(entry, "=pinned") + "=more"
					}
				}
			}
			if got := placementsOn(state.Effective, "compact", tc.region, "web"); !slices.Equal(got, want) {
				t.Fatalf("compact Web placements = %v, want %v", got, want)
			}
			if own, ok := onWeb[tc.region]; ok {
				want = strings.Fields(own)
				if got := placementsOn(state.Effective, "web:regular", tc.region, "web"); !slices.Equal(got, want) {
					t.Fatalf("web:regular placements = %v, want %v", got, want)
				}
			}
			if got := placementsOn(state.Effective, "web:compact", tc.region, "web"); !slices.Equal(got, want) {
				t.Fatalf("web:compact placements = %v, want %v", got, want)
			}
		})
	}

	webRegions := []assistantwire.UIPlacementRegionID{
		"core/navigation.sidebar-conversations", "core/navigation.sidebar-hover-card",
		"core/navigation.sidebar-agents", "core/navigation.sidebar-footer", "core/message.more",
		"core/conversation.header-actions",
		"core/conversation.header-overflow",
		"core/composer.attachments-menu", "core/composer.trailing-actions", "core/composer.draft-tools",
		"core/composer.status-bar", "core/conversation.chrome", "core/conversation.task-tray", "core/usage.popover",
	}
	webItems := []assistantwire.UIPlacementID{
		"core/conversation.move-direction", "core/conversation.background-activity", "core/conversation.direction-handoff", "core/conversation.rewind-list", "core/conversation.extension-panels", "core/composer.permission-mode", "core/composer.follow-up-mode",
		"core/message.turn-sources",
	}
	for _, bucket := range state.Recommendation.Baseline {
		if bucket.Scope != "global" {
			continue
		}
		for _, entry := range bucket.Entries {
			if !slices.Contains(webRegions, bucket.RegionID) && !slices.Contains(webItems, entry.ID) {
				continue
			}
			want := []string{"web"}
			// Entries whose Android pre-adoption binding was added (#45619): the catalog keeps their released
			// visibility hidden with an android pre_adoption mount, while the binding hosts grow to include android.
			androidExpanded := map[assistantwire.UIPlacementID][]string{
				"core/navigation.conversation-row-direction-badge": {"web", "android", "harmony", "ios", "macos"},
				"core/conversation.attach-live":                    {"web", "android"},
				"core/conversation.side-sessions":                  {"web", "android"},
				"core/conversation.resume-terminal":                {"web", "android"},
				"core/conversation.take-over":                      {"web", "android"},
				"core/conversation.continue-takeover":              {"web", "android"},
				"core/conversation.review-session":                 {"web", "android", "harmony"},
				"core/conversation.review-session-with":            {"web", "android", "harmony"},
				"core/conversation.todo-detail":                    {"web", "android"},
				"core/conversation.background-activity":            {"web", "android", "harmony"},
				"core/conversation.peers":                          {"android"},
				"core/conversation.fork-session":                   {"android"},
				"core/conversation.botmux-display-mode":            {"ios"},
				"core/navigation.sidebar-new-space":                {"ios"},
				"core/composer.permission-mode":                    {"web", "android"},
				"core/navigation.search-chats":                     {"web", "android"},
				"core/navigation.main-edit-tags":                   {"android"},
			}
			if hosts, ok := androidExpanded[entry.ID]; ok {
				want = hosts
			}
			if entry.Binding == nil || !slices.Equal(entry.Binding.Hosts, want) {
				t.Errorf("%s binding = %+v, want hosts %v", entry.ID, entry.Binding, want)
			}
		}
	}
	row, _ := store.Raw(settingKey(state.Layout.Owner))
	t.Logf("initialized public layout is %d bytes", len(row))
}

func TestPublicHeaderOverflowKeepsAcceptedVisibilityUntilAdoption(t *testing.T) {
	const (
		hub                                      = "example-hub"
		scope     assistantwire.UIPlacementScope = "web:regular"
		direction assistantwire.UIPlacementID    = "core/conversation.move-direction"
		activity  assistantwire.UIPlacementID    = "core/conversation.background-activity"
	)
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: hub, ManagerID: "carrier"}
	layout := assistantwire.UIPlacementLayout{Owner: owner, Revision: "accepted-before-overflow-defaults", Baseline: []assistantwire.UIPlacementBucket{{
		Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement(direction, "pinned", "web"),
			hostedPlacement(activity, "pinned", "web"),
		},
	}}}
	store := &platformtest.MemStore{}
	key, original := settingKey(owner), encode(t, layout)
	store.SetRaw(key, original)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
	get := func() assistantwire.UIPlacementState {
		t.Helper()
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, hub, "full", nil), http.StatusOK)
	}
	pinned := []string{direction.String() + "=pinned", activity.String() + "=pinned"}
	before := get()
	if raw, _ := store.Raw(key); !bytes.Equal(raw, original) {
		t.Fatal("the overflow recommendation rewrote the accepted layout")
	}
	if got := placementsOn(before.Effective, "regular", ConversationHeader, "web"); !slices.Equal(got, pinned) {
		t.Fatalf("before adoption = %v, want %v", got, pinned)
	}
	patch := assistantwire.UIPlacementPatch{Owner: owner, Revision: before.Layout.Revision, Operations: []assistantwire.UIPlacementOp{{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: assistantwire.UIPlacementTarget{Scope: scope, RegionID: ConversationHeader, ID: direction}, Leaf: assistantwire.UIPlacementLeafVisibility},
			{Target: assistantwire.UIPlacementTarget{Scope: scope, RegionID: ConversationHeader, ID: activity}, Leaf: assistantwire.UIPlacementLeafVisibility},
		},
	}}}
	response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, hub, "full", encode(t, patch)), http.StatusOK)
	after := get()
	more := []string{direction.String() + "=more", activity.String() + "=more"}
	if got := placementsOn(after.Effective, scope, ConversationHeader, "web"); !slices.Equal(got, more) {
		t.Errorf("%s after adoption = %v, want %v", scope, got, more)
	}
	if got := placementsOn(after.Effective, "web:compact", ConversationHeader, "web"); !slices.Equal(got, pinned) {
		t.Errorf("web:compact after adoption = %v, want %v", got, pinned)
	}
}

func TestPublicRecommendationPreservesNativeHeaderDefaults(t *testing.T) {
	rec := publicRecommendation()
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", rec.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		want  string
	}{
		{"android:compact", `
			core/conversation.session-overview=more core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more
			core/conversation.find=more core/conversation.knowledge=more core/conversation.rename=more
			core/conversation.topics=pinned core/conversation.terminal=more
			core/conversation.git=hidden core/conversation.background-activity=hidden
			core/conversation.bot-chats=hidden core/conversation.context-details=hidden`},
		{"android:regular", `
			core/conversation.session-overview=more core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more
			core/conversation.find=more core/conversation.knowledge=more core/conversation.rename=more
			core/conversation.topics=pinned core/conversation.terminal=more
			core/conversation.git=hidden core/conversation.background-activity=hidden
			core/conversation.bot-chats=hidden core/conversation.context-details=hidden`},
		{"harmony:compact", `
			core/conversation.files=more core/conversation.new-chat=pinned core/conversation.share=more core/conversation.ask-on-side=more
			core/conversation.export=more core/conversation.topics=more core/conversation.terminal=more
			core/conversation.pin=hidden core/conversation.delete=hidden core/conversation.background-activity=hidden
			core/conversation.developer-share=hidden`},
		{"harmony:regular", `
			core/conversation.new-chat=pinned core/conversation.share=more core/conversation.ask-on-side=more
			core/conversation.export=more core/conversation.topics=more
			core/conversation.pin=hidden core/conversation.delete=hidden core/conversation.background-activity=hidden
			core/conversation.developer-share=hidden`},
		{"ios:compact", `
			core/conversation.session-overview=pinned core/conversation.files=more core/conversation.new-chat=pinned
			core/conversation.share=more core/conversation.find=hidden core/conversation.knowledge=more
			core/conversation.rename=more core/conversation.terminal=more
			core/conversation.context-details=hidden core/conversation.run-history=hidden`},
		{"ios:regular", `
			core/conversation.session-overview=pinned core/conversation.files=more core/conversation.share=more
			core/conversation.find=hidden core/conversation.knowledge=more core/conversation.rename=more
			core/conversation.terminal=more core/conversation.context-details=hidden`},
		{"macos:regular", "core/conversation.terminal=pinned"},
	} {
		t.Run(string(tc.scope), func(t *testing.T) {
			view, err := uiplacementsadapt.Project(row, rec, tc.scope)
			if err != nil {
				t.Fatal(err)
			}
			host, _, _ := strings.Cut(string(tc.scope), ":")
			if got, want := placementsOn(view, tc.scope, ConversationHeader, host), strings.Fields(tc.want); !slices.Equal(got, want) {
				t.Fatalf("native header placements = %v, want %v", got, want)
			}
		})
	}
}

func TestPublicRecommendationPreservesNativeFooterComposerAndTabDefaults(t *testing.T) {
	rec := publicRecommendation()
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", rec.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	const composer = `core/composer.open-attachments=pinned core/composer.model=pinned module/voice/dictation=pinned
		core/composer.expand=pinned core/composer.attach-local=more core/composer.reference-file=more core/composer.reference-session=more`
	const androidComposer = composer + `
		core/composer.permission-mode=hidden module/voice/call=hidden`
	const androidMenu = `core/navigation.main-edit-tags=hidden`
	for _, tc := range []struct {
		host     string
		scopes   []assistantwire.UIPlacementScope
		footer   string
		composer string
		menu     string
	}{
		{"android", []assistantwire.UIPlacementScope{"android:compact", "android:regular"}, `
			core/message.copy=pinned core/message.fork=pinned core/message.quote=pinned core/message.translate=hidden core/message.turn-usage=pinned
			core/message.forward=more core/message.share-image=more core/message.star=more core/message.edit=pinned
			core/message.select-text=more core/message.use-as-context=more core/message.rewind-conversation=more
			core/message.rewind-code=more core/message.react=hidden core/message.delete=more
			core/message.select-messages=hidden core/message.export-image=hidden`, androidComposer, androidMenu},
		{"harmony", []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"}, `
			core/message.copy=more core/message.fork=more core/message.quote=more core/message.translate=pinned core/message.turn-usage=pinned
			core/message.forward=more core/message.star=more core/message.edit=more core/message.select-text=more core/message.use-as-context=more
			core/message.rewind-conversation=more core/message.rewind-code=more core/message.react=hidden
            core/message.ask-on-side=hidden core/message.send-to-main=hidden`, composer + `
            core/composer.reference-knowledge=hidden core/composer.reference-todo=hidden core/composer.reference-inbox=hidden
            core/composer.ask-on-side=hidden core/composer.mention=hidden core/composer.pin-conversation-model=hidden`, ``},
		{"ios", []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"}, `
			core/message.copy=more core/message.fork=more core/message.quote=more core/message.translate=pinned core/message.turn-usage=pinned
			core/message.forward=more core/message.share-image=more core/message.star=more core/message.edit=more core/message.select-text=more
			core/message.rewind-conversation=more core/message.rewind-code=more core/message.react=hidden core/message.delete=more
			core/message.select-messages=hidden`, composer + `
			core/composer.reference-knowledge=hidden core/composer.reference-todo=hidden core/composer.reference-inbox=hidden
			core/composer.camera=hidden core/composer.scan-document=hidden module/glasses/photo=hidden
			core/composer.extension-prompts=hidden module/voice/call=hidden core/composer.pin-conversation-model=hidden`, `
				core/navigation.conversation-mark-read=hidden core/navigation.conversation-compact=hidden
				core/navigation.conversation-clear=hidden core/navigation.conversation-new-main=hidden
				core/navigation.conversation-rename=hidden core/navigation.conversation-archive=hidden
				core/navigation.conversation-delete=hidden`},
		{"macos", []assistantwire.UIPlacementScope{"macos:regular"}, "", "", ""},
	} {
		for _, scope := range tc.scopes {
			t.Run(string(scope), func(t *testing.T) {
				view, err := uiplacementsadapt.Project(row, rec, scope)
				if err != nil {
					t.Fatal(err)
				}
				wantTabs := ""
				if scope == "ios:compact" {
					wantTabs = "core/navigation.phone-messages=hidden"
				}
				for _, region := range []struct {
					id   assistantwire.UIPlacementRegionID
					want string
				}{
					{"core/message.footer", tc.footer},
					{"core/composer.actions", tc.composer},
					{"core/navigation.mobile-tab-bar", wantTabs},
					{"core/navigation.sidebar-conversation-menu", tc.menu},
				} {
					if got, want := placementsOn(view, scope, region.id, tc.host), strings.Fields(region.want); !slices.Equal(got, want) {
						t.Errorf("%s placements = %v, want %v", region.id, got, want)
					}
				}
			})
		}
	}
}

func TestPublicRecommendationKeepsAcceptedLayoutUntilAdoption(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
	const hub = "example-hub"
	const footer assistantwire.UIPlacementRegionID = "core/message.footer"
	const preview assistantwire.UIPlacementRegionID = "core/files.preview-toolbar"
	const inbox assistantwire.UIPlacementRegionID = "core/inbox.list-toolbar"
	const overview assistantwire.UIPlacementRegionID = "core/overview.header"
	const scope assistantwire.UIPlacementScope = "web:regular"
	// Freeze previously accepted entries across the catalog expansions.
	legacy := assistantwire.UIPlacementLayout{
		Owner:    assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: hub, ManagerID: "carrier"},
		Revision: "accepted-before-upgrade",
		Baseline: []assistantwire.UIPlacementBucket{
			{Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{
				{ID: ConversationTasks, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}, Visibility: "pinned"},
				{ID: conversationTopics, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"harmony"}}, Visibility: "more"},
				{ID: conversationFind, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"android"}}, Visibility: "more"},
				{ID: conversationTerminal, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios", "macos"}}, Visibility: "more"},
			}},
			{Scope: "global", RegionID: footer, Entries: []assistantwire.UIPlacementEntry{
				{ID: messageCopy, Visibility: "pinned", Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}},
			}},
			{Scope: "global", RegionID: preview, Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/files.edit", "pinned", "web"),
			}},
			{Scope: "global", RegionID: inbox, Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/inbox.search", "pinned", "web"),
			}},
			{Scope: "compact", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: "more"}}},
			{Scope: "macos:regular", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: conversationTerminal, Visibility: "pinned"}}},
		},
		Overrides: []assistantwire.UIPlacementBucket{
			{Scope: scope, RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: "hidden"}}},
			{Scope: scope, RegionID: preview, Entries: []assistantwire.UIPlacementEntry{{ID: "core/files.edit", Visibility: "hidden"}}},
		},
	}
	key := settingKey(legacy.Owner)
	original := encode(t, legacy)
	store.SetRaw(key, original)
	get := func() assistantwire.UIPlacementState {
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, hub, "full", nil), http.StatusOK)
	}
	before := get()
	if current, _ := store.Raw(key); !bytes.Equal(current, original) || before.Layout.Revision != legacy.Revision {
		t.Fatal("the new recommendation rewrote the accepted public layout")
	}
	oldRecommendation := recommendation(legacy.Baseline)
	if before.Recommendation.Digest == oldRecommendation.Digest {
		t.Fatal("the recommendation digest did not change")
	}
	if got := get().Recommendation.Digest; got != before.Recommendation.Digest {
		t.Fatalf("recommendation digest changed between reads: %s, then %s", before.Recommendation.Digest, got)
	}
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		host  string
	}{
		{"web:compact", "web"}, {scope, "web"}, {"android:compact", "android"}, {"android:regular", "android"},
		{"harmony:compact", "harmony"}, {"harmony:regular", "harmony"}, {"ios:compact", "ios"}, {"ios:regular", "ios"}, {"macos:regular", "macos"},
	} {
		record := uiplacementsadapt.Record{Stored: original}
		oldView, err := uiplacementsadapt.Project(record, oldRecommendation, tc.scope)
		if err != nil {
			t.Fatal(err)
		}
		newView, err := uiplacementsadapt.Project(record, before.Recommendation, tc.scope)
		if err != nil {
			t.Fatal(err)
		}
		for _, region := range []assistantwire.UIPlacementRegionID{ConversationHeader, footer, preview, inbox, overview} {
			if got, want := placementsOn(newView, tc.scope, region, tc.host), placementsOn(oldView, tc.scope, region, tc.host); !slices.Equal(got, want) {
				t.Errorf("%s %s changed across the upgrade: %v, want %v", tc.scope, region, got, want)
			}
		}
	}

	editMessage := assistantwire.UIPlacementTarget{Scope: scope, RegionID: footer, ID: messageEdit}
	selectText := assistantwire.UIPlacementTarget{Scope: scope, RegionID: footer, ID: "core/message.select-text"}
	patch := func(revision assistantwire.UIPlacementRevision, status int, ops ...assistantwire.UIPlacementOp) {
		t.Helper()
		req := assistantwire.UIPlacementPatch{Owner: legacy.Owner, Revision: revision, Operations: ops}
		recorded := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, hub, "full", encode(t, req))
		if recorded.Code != status {
			t.Fatalf("PATCH returned %d, want %d: %s", recorded.Code, status, recorded.Body)
		}
	}
	hide := assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: &selectText, Visibility: "hidden"}
	patch(before.Layout.Revision, http.StatusBadRequest, hide)
	adopt := assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: before.Layout.Revision, RecommendationDigest: oldRecommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: editMessage, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: selectText, Leaf: assistantwire.UIPlacementLeafBinding},
		},
	}
	patch(before.Layout.Revision, http.StatusConflict, adopt)
	adopt.RecommendationDigest = before.Recommendation.Digest
	patch(before.Layout.Revision, http.StatusOK, adopt)
	requireFooter := func(want ...string) assistantwire.UIPlacementRevision {
		t.Helper()
		state := get()
		if got := placementsOn(state.Effective, scope, footer, "web"); !slices.Equal(got, want) {
			t.Fatalf("footer = %v, want %v", got, want)
		}
		raw, _ := store.Raw(key)
		compactView, err := uiplacementsadapt.Project(uiplacementsadapt.Record{Stored: raw}, state.Recommendation, "web:compact")
		if err != nil {
			t.Fatal(err)
		}
		if got := placementsOn(compactView, "web:compact", footer, "web"); !slices.Equal(got, []string{"core/message.copy=pinned"}) {
			t.Fatalf("web:regular adoption changed web:compact: %v", got)
		}
		return state.Layout.Revision
	}
	revision := requireFooter("core/message.copy=pinned", "core/message.edit=pinned", "core/message.select-text=more")
	patch(revision, http.StatusOK, hide,
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpMoveBefore, Target: &selectText, BeforeID: editMessage.ID})
	revision = requireFooter("core/message.copy=pinned", "core/message.select-text=hidden", "core/message.edit=pinned")
	patch(revision, http.StatusOK,
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: &selectText, Leaf: assistantwire.UIPlacementLeafVisibility},
		assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpClearOverride, Target: &selectText, Leaf: assistantwire.UIPlacementLeafOrder})
	revision = requireFooter("core/message.copy=pinned", "core/message.edit=pinned", "core/message.select-text=more")

	// The old Web Copy remains accepted while iPhone opts into its own binding and menu default.
	iosCopy := assistantwire.UIPlacementTarget{Scope: "ios:compact", RegionID: footer, ID: messageCopy}
	patch(revision, http.StatusOK, assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: iosCopy, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: iosCopy, Leaf: assistantwire.UIPlacementLeafVisibility},
		},
	})
	requireFooter("core/message.copy=pinned", "core/message.edit=pinned", "core/message.select-text=more")
	native := get().Effective
	if got := placementsOn(native, "ios:compact", footer, "ios"); !slices.Equal(got, []string{"core/message.copy=more"}) {
		t.Fatalf("iPhone footer after adoption = %v", got)
	}
	if got := placementsOn(native, "ios:regular", footer, "ios"); len(got) != 0 {
		t.Fatalf("iPhone adoption reached the regular iOS footer: %v", got)
	}

	// Adopt one new bucket entry and one tail entry without widening their scope or losing the prior edit override.
	followAll := assistantwire.UIPlacementTarget{Scope: scope, RegionID: overview, ID: "core/overview.follow-all"}
	download := assistantwire.UIPlacementTarget{Scope: scope, RegionID: preview, ID: "core/files.archive-entry-download"}
	revision = get().Layout.Revision
	patch(revision, http.StatusOK, assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: followAll, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: followAll, Leaf: assistantwire.UIPlacementLeafVisibility},
			{Target: download, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: download, Leaf: assistantwire.UIPlacementLeafVisibility},
		},
	})
	effective := get().Effective
	if got := placementsOn(effective, scope, overview, "web"); !slices.Equal(got, []string{"core/overview.follow-all=pinned"}) {
		t.Errorf("regular Web Overview after adoption = %v", got)
	}
	if got := placementsOn(effective, scope, preview, "web"); !slices.Equal(got, []string{"core/files.edit=hidden", "core/files.archive-entry-download=pinned"}) {
		t.Errorf("regular Web preview after adoption = %v", got)
	}
	if got := placementsOn(effective, "web:compact", overview, "web"); len(got) != 0 {
		t.Errorf("regular Web adoption reached compact Web Overview: %v", got)
	}
	if got := placementsOn(effective, "web:compact", preview, "web"); !slices.Equal(got, []string{"core/files.edit=pinned"}) {
		t.Errorf("regular Web adoption changed compact Web preview: %v", got)
	}

	// Phase 5 already offered Edit on Web. Confirm the native binding and its menu default on iPhone alone.
	iosEdit := assistantwire.UIPlacementTarget{Scope: "ios:compact", RegionID: preview, ID: "core/files.edit"}
	revision = get().Layout.Revision
	patch(revision, http.StatusOK, assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{
			{Target: iosEdit, Leaf: assistantwire.UIPlacementLeafBinding},
			{Target: iosEdit, Leaf: assistantwire.UIPlacementLeafVisibility},
		},
	})
	after := get()
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		host  string
		want  string
	}{
		{"ios:compact", "ios", "core/files.edit=more"},
		{"ios:regular", "ios", ""},
		{"web:compact", "web", "core/files.edit=pinned"},
		{scope, "web", "core/files.edit=hidden core/files.archive-entry-download=pinned"},
	} {
		if got, want := placementsOn(after.Effective, tc.scope, preview, tc.host), strings.Fields(tc.want); !slices.Equal(got, want) {
			t.Errorf("%s preview after native adoption = %v, want %v", tc.scope, got, want)
		}
	}
}

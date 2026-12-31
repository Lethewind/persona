package uiplacementshttp

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPublicRecommendationProjectsWebSecondaryPages(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil)
	state := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)

	if digest := publicRecommendation().Digest; digest == "" || digest != state.Recommendation.Digest {
		t.Fatalf("rebuilding the recommendation changed the digest from %q to %q", state.Recommendation.Digest, digest)
	}

	for _, tc := range []struct {
		region assistantwire.UIPlacementRegionID
		want   string
		phone  string
	}{
		{"core/agents.directory-actions", `
			core/agents.directory-search=pinned core/agents.directory-filters=pinned core/agents.directory-grouping=pinned
			core/agents.directory-sort=pinned core/agents.directory-style=more core/agents.directory-new-agent=pinned
			core/agents.directory-new-terminal=more core/agents.directory-shell=more
			core/agents.directory-terminal-history=pinned core/agents.directory-new-in-group=pinned
			core/agents.directory-group-actions=more`, `
			core/agents.directory-search=pinned core/agents.directory-filters=pinned core/agents.directory-grouping=pinned
			core/agents.directory-sort=more core/agents.directory-style=more core/agents.directory-new-agent=more
			core/agents.directory-new-terminal=more core/agents.directory-shell=more
			core/agents.directory-terminal-history=pinned core/agents.directory-new-in-group=pinned
			core/agents.directory-group-actions=more`},
		{"core/agents.row-menu", `
			core/agents.row-seen=more core/agents.row-promote-unread=hidden core/agents.row-attach=more core/agents.row-open-spatial=more
			core/agents.row-open-split=more core/agents.row-pin=more core/agents.row-select=hidden core/agents.row-rename=more core/agents.row-mute=more
			core/agents.row-snooze=hidden
			core/agents.row-hand-off=more core/agents.row-link-todo=more core/agents.row-unlink-todo=more
			core/agents.row-move-direction=more core/agents.row-copy-folder=more core/agents.row-copy-resume=more
			core/agents.row-archive=more core/agents.row-close=more core/agents.row-delete=more`, ""},
		{"core/agents.worktree-actions", `
			core/agents.worktree-open=more core/agents.worktree-new-agent=more core/agents.worktree-new-child=more
			core/agents.worktree-project-groups=hidden
			core/agents.worktree-rename=more core/agents.worktree-copy-name=more core/agents.worktree-copy-path=more
			core/agents.worktree-parent=more core/agents.worktree-close=more core/agents.worktree-delete=more
			core/agents.worktree-close-space=more`, ""},
		{"core/agents.history-actions", `
			core/agents.history-filter=pinned core/agents.history-resume=pinned core/agents.history-refresh=pinned
			core/agents.history-restore=pinned core/agents.history-compare-runs=more`, ""},
		{"core/agents.workspace-board-toolbar", `
			core/agents.board-select=pinned core/agents.board-move=more core/agents.board-pin=more core/agents.board-rename=more
			core/agents.board-reorder=more`, ""},
		{"core/agents.launch-bar", `
			core/agents.launch-machine=pinned core/agents.launch-workspace=pinned core/agents.launch-empty-start=pinned
			core/agents.launch-recent-setups=pinned core/agents.launch-worktree=hidden core/agents.launch-compare-runs=hidden
			core/agents.launch-engine-host=hidden`, ""},
		{"core/files.browser-toolbar", `
			core/files.tree=more core/files.hidden-files=more core/files.touched-only=hidden core/files.new-folder=more core/files.new-text=more
			core/files.upload=pinned core/files.open=more core/files.download=more core/files.rename=more core/files.move=more
			core/files.copy-to=more core/files.copy-path=pinned core/files.delete=more`, ""},
		{"core/files.workspace-tabs", `
			core/files.workspace-browser=pinned core/files.workspace-git=pinned core/files.workspace-changes=pinned
			core/files.workspace-review=pinned core/files.git-refresh=pinned core/files.git-history=pinned
			core/files.diff-scope=pinned core/files.diff-view=pinned core/files.review-commit=pinned
			core/files.worktree-menu=more`, ""},
		{"core/files.preview-toolbar", `
			core/files.view-mode=pinned core/files.edit=pinned core/files.review-comments=pinned core/files.publish-review=more
			core/files.preview-reload=more core/files.preview-history=more core/files.preview-port=pinned
			core/files.archive-entry-download=pinned core/files.archive-filter=pinned`, ""},
		{"core/terminal.history-and-pane-actions", `
			core/terminal.new=pinned core/terminal.history=pinned core/terminal.rename-tab=more core/terminal.close-tab=more
			core/terminal.shortcuts=pinned core/terminal.wrap=more core/terminal.files=more core/terminal.settings=more
			core/terminal.reconnect=more core/terminal.pane-actions=more`, ""},
		{"core/inbox.detail-toolbar", `
			core/inbox.link-task=pinned core/inbox.create-todo=pinned core/inbox.open-source=more core/inbox.hand-off=more
			core/inbox.detail-status=pinned core/inbox.reply-quote=pinned core/inbox.handoff-images=hidden`, `
			core/inbox.link-task=more core/inbox.create-todo=more core/inbox.open-source=more core/inbox.hand-off=more
			core/inbox.detail-status=pinned core/inbox.reply-quote=pinned core/inbox.handoff-images=hidden`},
		{"core/inbox.list-toolbar", `
			core/inbox.filters=pinned core/inbox.search=pinned core/inbox.folders=pinned core/inbox.source-scopes=pinned
			core/inbox.history=pinned core/inbox.history-refresh=pinned core/inbox.selection-actions=pinned`, ""},
		{"core/overview.header", "core/overview.follow-all=pinned", ""},
		{"core/tasks.board-toolbar", "core/tasks.board-find=pinned core/tasks.open-detail=pinned module/task-workspace/board-mode=hidden module/task-workspace/panorama=hidden", ""},
		{"core/tasks.direction-okr", "module/task-workspace/direction-okr=pinned", ""},
		{"core/tasks.detail-toolbar", `
			core/tasks.split=hidden core/tasks.merge=hidden core/tasks.parent=hidden
			core/tasks.subtask=hidden core/tasks.trace=hidden core/tasks.add-gate=hidden
			core/tasks.add-decision=hidden core/tasks.external-run=hidden
			core/tasks.done-check=more core/tasks.quiet=more core/tasks.refresh=more core/tasks.delete=more
			core/tasks.open-deliverables=pinned core/tasks.handoff=pinned core/tasks.watch-info=pinned
			core/tasks.role-pipeline=hidden core/tasks.story-diagram=hidden core/tasks.story-claim-link=hidden core/tasks.story-latest-claim=hidden
				core/tasks.story-recorded-claim=hidden core/tasks.story-reported-claim=hidden core/tasks.story-summary-change=hidden
				core/tasks.story-scene-change=hidden core/tasks.story-event-evidence=hidden
				core/tasks.story-history-events=hidden core/tasks.story-origin-event=hidden core/tasks.story-prior-decisions=hidden
				core/tasks.story-journey-body=hidden core/tasks.story-scene-journey=hidden core/tasks.story-shared-journey=hidden core/tasks.agent-steps=hidden`, ""},
		{"core/schedules.automation-toolbar", `
			core/schedules.new-routine=pinned core/schedules.run-routine=more core/schedules.skip-next=more
			core/schedules.edit-routine=more core/schedules.delete-routine=more core/schedules.remove-watch=pinned
			core/schedules.refresh-subscriptions=pinned core/schedules.filter-sources=pinned
			core/schedules.usage-task-outcomes=hidden`, ""},
		{"core/devices.actions", `
			core/devices.view-mode=pinned core/devices.load-definition=pinned core/devices.add-computer=pinned
			core/devices.copy-setup=pinned core/devices.share-setup=pinned core/devices.connection-details=pinned
			core/devices.paired-devices=pinned core/devices.work-dir=hidden`, `
			core/devices.view-mode=pinned core/devices.load-definition=hidden core/devices.add-computer=pinned
			core/devices.copy-setup=pinned core/devices.share-setup=pinned core/devices.connection-details=pinned
			core/devices.paired-devices=pinned core/devices.work-dir=hidden`},
		{"core/projects.spaces-actions", `
			core/projects.space-history=pinned core/projects.space-new-chat=pinned core/projects.space-refresh=pinned
			core/projects.space-pin=more core/projects.space-mute=more core/projects.space-edit-readme=more
			core/projects.space-archive=more core/projects.space-link-todo=pinned core/projects.space-unlink-todo=more`, `
			core/projects.space-history=pinned core/projects.space-new-chat=pinned core/projects.space-refresh=more
			core/projects.space-pin=more core/projects.space-mute=more core/projects.space-edit-readme=more
			core/projects.space-archive=more core/projects.space-link-todo=pinned core/projects.space-unlink-todo=more`},
		{"core/messages.workspace-toolbar", `
			core/messages.pin=pinned core/messages.refresh=pinned core/messages.new-collaboration=pinned
			core/messages.settings=pinned core/messages.collaboration-mentions=pinned
			core/messages.collaboration-quarantine=pinned core/messages.collaboration-next-round=hidden
			core/messages.collaboration-chair-advice=hidden core/messages.collaboration-result-links=hidden`, `
			core/messages.pin=pinned core/messages.refresh=more core/messages.new-collaboration=pinned
			core/messages.settings=pinned core/messages.collaboration-mentions=pinned
			core/messages.collaboration-quarantine=pinned core/messages.collaboration-next-round=hidden
			core/messages.collaboration-chair-advice=hidden core/messages.collaboration-result-links=hidden`},
		{"core/web-and-document-preview.toolbar", `
			core/web-and-document-preview.copy-link=more core/web-and-document-preview.open-tab=pinned
			core/web-and-document-preview.reload=hidden core/web-and-document-preview.outline=hidden
			core/web-and-document-preview.comments=hidden`, ""},
		{"core/composer.attachment-preview-tools", `
			core/composer.attachment-annotate-box=hidden core/composer.attachment-annotate-pen=hidden
			core/composer.attachment-crop=hidden`, ""},
		{"core/message.attachment-actions", `
			core/message.attachment-edit=hidden core/message.attachment-download=hidden
			core/message.attachment-comment=hidden core/message.attachment-open-in-files=hidden`, ""},
		{"core/conversation.side-chat-actions", `
			core/conversation.side-chat-new=hidden core/conversation.side-chat-history=hidden
			core/conversation.derived-chat-search=hidden core/conversation.derived-chat-filter=hidden`, ""},
		{"core/conversation.search-topics-and-pins", "core/conversation.pins-share=hidden", ""},
		{"core/extensions.published-pages-toolbar", `
			core/extensions.published-refresh=hidden core/extensions.published-filter=hidden
			core/extensions.published-sign-out=hidden core/extensions.published-delete=hidden`, ""},
		{"core/knowledge.toolbar", "core/knowledge.search=hidden core/knowledge.filter-kind=hidden", ""},
		{"core/execution.pool-studio-actions", `
			core/execution.pool-usage=hidden core/execution.pool-definitions=hidden
			core/execution.topology-zones=hidden`, ""},
		{"core/devices.screen-sharing-toolbar", "core/devices.screen-share-mode=hidden", ""},
		{"core/shell.desktop-and-spatial-chrome", "core/shell.desktop-search=hidden core/shell.split-stage-presets=hidden", ""},
	} {
		t.Run(tc.region.String(), func(t *testing.T) {
			// A shared bucket serves Web regular. Only Web compact can inherit the phone menu defaults.
			want := strings.Fields(tc.want)
			phone := want
			if tc.phone != "" {
				phone = strings.Fields(tc.phone)
			}
			for _, projection := range []struct {
				scope assistantwire.UIPlacementScope
				want  []string
			}{
				{"regular", want}, {"compact", want}, {"web:compact", phone},
			} {
				got := placementsOn(state.Effective, projection.scope, tc.region, "web")
				if !slices.Equal(got, projection.want) {
					t.Errorf("%s placements = %v, want %v", projection.scope, got, projection.want)
				}
			}
		})
	}
}

func TestPublicRecommendationProjectsNativeSecondaryPages(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil)
	state := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)

	// Compare the full scope projection so an unsupported control fails alongside a wrong default.
	for _, tc := range []struct {
		region                       assistantwire.UIPlacementRegionID
		android, harmony, ios, macos string
		harmonyRegular               *string
	}{
		{
			region:  "core/inbox.list-toolbar",
			android: "filters=pinned search=pinned source-scopes=pinned selection-actions=pinned collaboration-groups=hidden",
			harmony: `
				filters=pinned search=pinned folders=pinned source-scopes=pinned history=pinned
				history-refresh=pinned selection-actions=pinned sources=hidden compose=hidden`,
			ios: `
				filters=pinned search=pinned folders=pinned source-scopes=pinned history=pinned
				selection-actions=pinned`,
			macos: "history=pinned",
		},
		{
			region:  "core/inbox.detail-toolbar",
			android: "hand-off=pinned detail-status=pinned reply-quote=pinned",
			harmony: "create-todo=pinned hand-off=pinned detail-status=pinned reply-quote=pinned",
			ios:     "create-todo=more open-source=pinned hand-off=pinned detail-status=more reply-quote=more",
		},
		{
			region:  "core/tasks.board-toolbar",
			android: "board-find=pinned open-detail=pinned open-workspace=hidden",
			harmony: "board-find=pinned open-detail=pinned create=hidden board-refresh=hidden",
			ios:     "board-find=pinned open-detail=pinned create=hidden",
		},
		{
			region: "core/tasks.list-toolbar",
			ios:    "list-complete=hidden list-delete=hidden list-open=hidden",
		},
		{
			region:  "core/tasks.detail-toolbar",
			android: "done-check=pinned quiet=more delete=more",
			harmony: "add-gate=hidden external-run=hidden done-check=pinned quiet=pinned delete=pinned open-deliverables=pinned handoff=pinned mark-seen=hidden",
			ios: `
				add-gate=hidden quiet=more delete=more handoff=pinned edit=hidden rename=hidden
				link-agent=hidden mark-seen=hidden`,
		},
		{
			region: "core/agents.directory-actions",
			android: `
				directory-search=more directory-filters=pinned directory-grouping=pinned directory-sort=more
				directory-style=more directory-new-agent=pinned directory-terminal-history=more
				directory-new-in-group=pinned directory-group-actions=more directory-include-hidden=hidden directory-bots=hidden`,
			harmony: `
				directory-search=more directory-filters=pinned directory-grouping=pinned directory-style=more
				directory-new-agent=pinned directory-new-in-group=more directory-group-actions=more`,
			ios: `
				directory-search=hidden directory-filters=pinned directory-grouping=more directory-sort=more
				directory-style=more directory-new-agent=pinned directory-shell=more directory-new-in-group=pinned
				directory-group-actions=more`,
			macos: "directory-search=pinned directory-filters=pinned",
			harmonyRegular: new(`
				directory-search=pinned directory-filters=pinned directory-grouping=more directory-new-agent=pinned
				directory-new-in-group=more directory-group-actions=more`),
		},
		{
			region: "core/agents.row-menu",
			android: `
				row-seen=more row-attach=more row-pin=more row-rename=more row-mute=more row-hand-off=more
				row-link-todo=more row-unlink-todo=more row-copy-folder=more row-copy-resume=more row-archive=more
				row-close=more row-delete=more row-share=hidden row-fork=hidden`,
			harmony: "row-seen=more row-pin=more row-rename=more row-mute=more row-close=more row-delete=more",
			ios: `
				row-seen=more row-attach=more row-pin=more row-rename=more row-mute=more row-hand-off=more
				row-link-todo=more row-unlink-todo=more row-move-direction=more row-copy-folder=more
				row-copy-resume=more row-close=more row-delete=more`,
		},
		{
			region: "core/agents.worktree-actions",
			android: `
				worktree-new-child=more worktree-project-groups=hidden worktree-rename=more worktree-copy-name=more worktree-copy-path=more
				worktree-delete=more`,
			harmony: `
				worktree-open=more worktree-new-agent=more worktree-new-child=more worktree-rename=more
				worktree-copy-name=more worktree-copy-path=more worktree-parent=more worktree-delete=more
				worktree-close-space=more`,
			ios: `
				worktree-open=more worktree-new-agent=more worktree-new-child=more worktree-rename=more
				worktree-copy-name=more worktree-copy-path=more worktree-parent=more worktree-delete=more`,
		},
		{
			region: "core/agents.history-actions",
			android: `
				history-filter=pinned history-resume=pinned history-refresh=pinned history-restore=pinned
				history-compare-runs=more`,
			harmony: "history-filter=pinned history-restore=pinned",
			ios:     "history-restore=pinned",
		},
		{
			region:  "core/agents.workspace-board-toolbar",
			android: "board-select=pinned board-move=more board-pin=more board-rename=more board-reorder=more",
		},
		{region: "core/agents.launch-bar"},
		{
			region:  "core/terminal.history-and-pane-actions",
			android: "new=pinned shortcuts=hidden wrap=more settings=pinned find=hidden line-input=hidden",
			harmony: "new=pinned history=pinned rename-tab=pinned close-tab=pinned shortcuts=pinned",
			ios: `
				new=pinned history=pinned rename-tab=more close-tab=more shortcuts=pinned wrap=pinned
				settings=pinned reconnect=pinned`,
		},
		{
			region:  "core/files.preview-toolbar",
			android: "view-mode=more preview-reload=more preview-share=hidden",
			harmony: `
				view-mode=pinned edit=pinned preview-port=pinned archive-entry-download=pinned
				archive-filter=pinned`,
			ios: `
				view-mode=more edit=more preview-reload=more preview-port=pinned archive-entry-download=more
				archive-filter=pinned`,
		},
		{
			region:  "core/files.browser-toolbar",
			android: "hidden-files=more download=more rename=more move=more copy-path=more delete=more open-terminal-here=hidden download-folder-zip=hidden compress=hidden browser-share=hidden",
			harmony: `
				hidden-files=more new-folder=more new-text=more upload=more open=more download=more rename=more
				move=more copy-to=more copy-path=more delete=more`,
			ios: `
				hidden-files=more new-folder=more new-text=more upload=more download=more rename=more move=more
				copy-to=more copy-path=more delete=more`,
		},
		{
			region: "core/files.workspace-tabs",
			android: `
				workspace-browser=pinned workspace-git=pinned workspace-review=hidden git-refresh=pinned git-history=pinned
				git-branches=hidden git-stashes=hidden git-push=hidden git-stage-all=hidden`,
			harmony:        "workspace-browser=more workspace-git=more git-refresh=more git-history=pinned",
			harmonyRegular: new("workspace-browser=pinned workspace-git=pinned git-refresh=more git-history=pinned"),
			ios: `
				workspace-browser=more workspace-git=more workspace-review=pinned git-history=pinned
				diff-scope=pinned review-commit=pinned`,
		},
		{
			region:  "core/web-and-document-preview.toolbar",
			android: "copy-link=more open-tab=more open-app=hidden share=hidden",
			ios:     "copy-link=more open-tab=more",
		},

		{region: "core/overview.header"},
		{region: "core/schedules.automation-toolbar"},
		{region: "core/devices.actions", harmony: "remove-machine=hidden"},
		{
			region: "core/navigation.drawer-actions",
			harmony: "drawer-spaces=hidden drawer-directions=hidden drawer-full-search=hidden " +
				"drawer-standing-auth=hidden drawer-published-pages=hidden drawer-starred=hidden",
		},
		{
			region:  "core/shell.peer-menu",
			harmony: "peer-notifications=hidden new-chat-machine=hidden search-sessions=hidden",
		},
		{
			region:  "core/spaces.assistant-menu",
			harmony: "new-assistant=hidden manage-assistants=hidden",
		},
		{region: "core/knowledge.toolbar", harmony: "map=hidden"},
		{region: "core/projects.spaces-actions", android: "space-edit-readme=hidden space-archive=hidden"},
		{region: "core/messages.workspace-toolbar", android: "new-collaboration=hidden collaboration-mentions=hidden"},
		{region: "core/todos.calendar-options", android: "device-events=hidden"},
		{region: "core/published.card-actions", android: "manage-data=hidden permanent-delete=hidden"},
		{region: "core/conversation.delivery-actions", android: "stop-background-and-send=hidden"},
		{region: "core/conversation.header-overflow", android: `
			todo-detail=hidden attach-live=hidden side-sessions=hidden resume-terminal=hidden take-over=hidden
			continue-takeover=hidden review-session=hidden review-session-with=hidden peers=hidden fork-session=hidden`,
			ios:     "panel-remove-task=hidden botmux-display-mode=hidden",
			harmony: "review-session=hidden review-session-with=hidden"},
	} {
		t.Run(tc.region.String(), func(t *testing.T) {
			harmonyRegular := tc.harmony
			if tc.harmonyRegular != nil {
				harmonyRegular = *tc.harmonyRegular
			}
			for _, projection := range []struct {
				scope assistantwire.UIPlacementScope
				want  string
			}{
				{"android:compact", tc.android}, {"android:regular", tc.android},
				{"harmony:compact", tc.harmony}, {"harmony:regular", harmonyRegular},
				{"ios:compact", tc.ios}, {"ios:regular", tc.ios}, {"macos:regular", tc.macos},
			} {
				host, _, _ := strings.Cut(projection.scope.String(), ":")
				namespace, _, _ := strings.Cut(tc.region.String(), ".")
				want := strings.Fields(projection.want)
				for i, entry := range want {
					want[i] = namespace + "." + entry
				}
				got := placementsOn(state.Effective, projection.scope, tc.region, host)
				if !slices.Equal(got, want) {
					t.Errorf("%s placements = %v, want %v", projection.scope, got, want)
				}
			}
		})
	}
}

func TestTerminalShortcutsKeepExistingPinsOffAndroidUntilChosen(t *testing.T) {
	const region assistantwire.UIPlacementRegionID = "core/terminal.history-and-pane-actions"
	const shortcuts = "core/terminal.shortcuts"
	legacy := assistantwire.UIPlacementLayout{Baseline: []assistantwire.UIPlacementBucket{{
		Scope: "global", RegionID: region, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement(shortcuts, pinned, "web", "harmony", "ios"),
		},
	}}}
	selected := assistantwire.UIPlacementLayout{
		Baseline: publicRecommendation().Baseline,
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope: "android:compact", RegionID: region, Entries: []assistantwire.UIPlacementEntry{{ID: shortcuts, Visibility: more}},
		}},
	}
	for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
		if got := placementsOn(projectPublic(t, legacy, scope), scope, region, "android"); len(got) != 0 {
			t.Fatalf("%s inherited other clients' shortcuts: %v", scope, got)
		}
		want := shortcuts + "=hidden"
		if scope == "android:compact" {
			want = shortcuts + "=more"
		}
		if got := placementsOn(projectPublic(t, selected, scope), scope, region, "android"); !slices.Contains(got, want) {
			t.Errorf("%s: got %v, want %s", scope, got, want)
		}
	}
}

func TestPublicRecommendationInheritsSecondaryPageScopes(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
	get := func() assistantwire.UIPlacementState {
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)
	}
	before := get()
	const region assistantwire.UIPlacementRegionID = "core/agents.directory-actions"
	const id assistantwire.UIPlacementID = "core/agents.directory-search"
	patch := assistantwire.UIPlacementPatch{
		Owner: before.Layout.Owner, Revision: before.Layout.Revision,
	}
	for _, change := range []struct {
		scope      assistantwire.UIPlacementScope
		visibility assistantwire.UIPlacementVisibility
	}{
		{"global", "hidden"},
		{"compact", "more"},
		{"harmony:compact", "pinned"},
	} {
		patch.Operations = append(patch.Operations, assistantwire.UIPlacementOp{
			Op:         assistantwire.UIPlacementOpSetVisibility,
			Target:     &assistantwire.UIPlacementTarget{Scope: change.scope, RegionID: region, ID: id},
			Visibility: change.visibility,
		})
	}
	response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "example-hub", "full", encode(t, patch)), http.StatusOK)

	after := get()
	if after.Recommendation.Digest != before.Recommendation.Digest {
		t.Fatal("editing the layout changed the recommendation digest")
	}
	for _, tc := range []struct {
		scope assistantwire.UIPlacementScope
		want  string
	}{
		{"harmony:compact", "pinned"},
		{"android:compact", "more"}, {"ios:compact", "more"}, {"web:compact", "more"},
		{"harmony:regular", "hidden"}, {"android:regular", "hidden"}, {"ios:regular", "hidden"}, {"macos:regular", "hidden"},
	} {
		host, _, _ := strings.Cut(tc.scope.String(), ":")
		got := placementsOn(after.Effective, tc.scope, region, host)
		if !slices.Contains(got, id.String()+"="+tc.want) {
			t.Errorf("%s search should be %s in %v", tc.scope, tc.want, got)
		}
	}
}

// A saved Web/iOS review pin predates the Android binding. Opting in on a phone must leave tablets alone.
func TestAndroidWorkspaceReviewAdoptionIsScoped(t *testing.T) {
	const region = "core/files.workspace-tabs"
	const review = "core/files.workspace-review"
	client := composerFixture(t, assistantwire.UIPlacementBucket{
		Scope: "global", RegionID: region,
		Entries: []assistantwire.UIPlacementEntry{hostedPlacement(review, pinned, "web", "ios")},
	})
	before := client.get(t, presentationPath)
	for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
		if got := placementsOn(before.Effective, scope, region, "android"); len(got) != 0 {
			t.Fatalf("%s inherited an existing review pin: %v", scope, got)
		}
	}
	target := assistantwire.UIPlacementTarget{Scope: "android:compact", RegionID: region, ID: review}
	client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK,
		assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
			Confirmed: []assistantwire.UIPlacementConfirmation{{Target: target, Leaf: "binding"}, {Target: target, Leaf: "visibility"}}},
		assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: more},
	)
	after := client.get(t, presentationPath)
	for scope, want := range map[assistantwire.UIPlacementScope][]string{
		"android:compact": {review + "=more"},
		"android:regular": nil,
		"web:compact":     {review + "=pinned"},
		"ios:compact":     {review + "=pinned"},
	} {
		host, _, _ := strings.Cut(scope.String(), ":")
		if got := placementsOn(after.Effective, scope, region, host); !slices.Equal(got, want) {
			t.Errorf("%s got %v, want %v", scope, got, want)
		}
	}
}

// Android pre-adoption entries must stay visible even after the same shared leaf is adopted and hidden
// on Web, and adopting a different Android entry must not activate or hide the others (#45619).
func TestAndroidHeaderOverflowPreAdoptionIsScoped(t *testing.T) {
	const hub = "example-hub"
	region := assistantwire.UIPlacementRegionID("core/conversation.header-overflow")
	attach := assistantwire.UIPlacementID("core/conversation.attach-live")
	todo := assistantwire.UIPlacementID("core/conversation.todo-detail")
	owner := assistantwire.UIPlacementOwnerRef{
		Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: hub, ManagerID: "carrier",
	}

	// A Web adoption/hide lives in the web scope; an Android adoption of a different entry lives in the
	// android scope. Neither may activate or hide the unadopted Android pre-adoption entries.
	layout := assistantwire.UIPlacementLayout{Owner: owner, Revision: "seeded-cross-scope", Baseline: []assistantwire.UIPlacementBucket{
		{Scope: "web:compact", RegionID: region, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement(attach, hidden, "web"),
		}},
		{Scope: "android:compact", RegionID: region, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement(todo, hidden, "android"),
		}},
	}}
	store := &platformtest.MemStore{}
	key, original := settingKey(owner), encode(t, layout)
	store.SetRaw(key, original)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil,
		WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()))
	get := func() assistantwire.UIPlacementState {
		return response[assistantwire.UIPlacementState](t,
			uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&resolved=android", hub, "full", nil), http.StatusOK)
	}
	find := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope,
		id assistantwire.UIPlacementID) assistantwire.UIPlacementResolvedEntry {
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == region && b.Mount == "" {
				for _, e := range b.Entries {
					if e.ID == id {
						return e
					}
				}
			}
		}
		t.Fatalf("missing %s in %s resolved buckets", id, scope)
		return assistantwire.UIPlacementResolvedEntry{}
	}

	got := get()
	for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
		if e := find(got.Resolved, scope, attach); e.Visibility != more {
			t.Fatalf("%s attach resolved = %+v, want pre-adoption more despite Web hide", scope, e)
		}
	}
	if e := find(got.Resolved, "android:compact", todo); e.Visibility != hidden {
		t.Fatalf("android-adopted todo resolved = %+v, want hidden", e)
	}
	if raw, _ := store.Raw(key); !bytes.Equal(raw, original) {
		t.Fatal("resolved read rewrote the stored layout")
	}
}

package uiplacementshttp

import "github.com/nwverse/persona/server/internal/assistantwire"

func globalFilePreviewBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/files.preview-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/files.view-mode", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.edit", pinned, "web", "harmony", "ios"),
				web("core/files.review-comments", pinned),
				web("core/files.publish-review", more),
				hostedPlacement("core/files.preview-reload", more, "web", "android", "ios"),
				web("core/files.preview-history", more),
				hostedPlacement("core/files.preview-port", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.archive-entry-download", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.archive-filter", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.preview-share", hidden, "android"),
			},
		},
	}
}

func globalWorkspaceBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/files.browser-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/files.tree", more),
				hostedPlacement("core/files.hidden-files", more, "web", "android", "harmony", "ios"),
				// Filetree touched-only filter: a new optional Web entry starts hidden per Core UI Governance.
				web("core/files.touched-only", hidden),
				hostedPlacement("core/files.new-folder", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.new-text", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.upload", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.open", more, "web", "harmony"),
				hostedPlacement("core/files.download", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.rename", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.move", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.copy-to", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.copy-path", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.delete", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.open-terminal-here", hidden, "android"),
				hostedPlacement("core/files.download-folder-zip", hidden, "android"),
				hostedPlacement("core/files.compress", hidden, "android"),
				hostedPlacement("core/files.browser-share", hidden, "android"),
			},
		},
		{
			Scope: "global", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/files.workspace-browser", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.workspace-git", pinned, "web", "android", "harmony", "ios"),
				web("core/files.workspace-changes", pinned),
				hostedPlacement("core/files.workspace-review", pinned, "web", "ios", "android"),
				hostedPlacement("core/files.git-refresh", pinned, "web", "android", "harmony"),
				hostedPlacement("core/files.git-history", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.git-branches", hidden, "android"),
				hostedPlacement("core/files.git-stashes", hidden, "android"),
				hostedPlacement("core/files.git-push", hidden, "android"),
				hostedPlacement("core/files.git-stage-all", hidden, "android"),
				hostedPlacement("core/files.diff-scope", pinned, "web", "ios"),
				web("core/files.diff-view", pinned),
				hostedPlacement("core/files.review-commit", pinned, "web", "ios"),
				web("core/files.worktree-menu", more),
			},
		},
		{
			Scope: "global", RegionID: "core/terminal.history-and-pane-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/terminal.new", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/terminal.history", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.rename-tab", more, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.close-tab", more, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.shortcuts", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/terminal.wrap", more, "web", "android", "ios"),
				web("core/terminal.files", more),
				hostedPlacement("core/terminal.settings", more, "web", "android", "ios"),
				hostedPlacement("core/terminal.reconnect", more, "web", "ios"),
				web("core/terminal.pane-actions", more),
				hostedPlacement("core/terminal.find", hidden, "android"),
				hostedPlacement("core/terminal.line-input", hidden, "android"),
			},
		},
	}
}

func globalLinkPreviewBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/web-and-document-preview.toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/web-and-document-preview.copy-link", more, "web", "android", "ios"),
				hostedPlacement("core/web-and-document-preview.open-tab", pinned, "web", "android", "ios"),
				hostedPlacement("core/web-and-document-preview.open-app", hidden, "android"),
				hostedPlacement("core/web-and-document-preview.share", hidden, "android"),
			},
		},
	}
}

func nativeFilePreviewDefaults() []assistantwire.UIPlacementBucket {
	androidPreviewDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.view-mode", Visibility: more},
	}
	iosPreviewDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.view-mode", Visibility: more},
		{ID: "core/files.edit", Visibility: more},
		{ID: "core/files.archive-entry-download", Visibility: more},
	}
	return []assistantwire.UIPlacementBucket{
		{Scope: "android:compact", RegionID: "core/files.preview-toolbar", Entries: androidPreviewDefaults},
		{Scope: "android:regular", RegionID: "core/files.preview-toolbar", Entries: androidPreviewDefaults},
		{Scope: "ios:compact", RegionID: "core/files.preview-toolbar", Entries: iosPreviewDefaults},
		{Scope: "ios:regular", RegionID: "core/files.preview-toolbar", Entries: iosPreviewDefaults},
	}
}

func nativeWorkspaceDefaults() []assistantwire.UIPlacementBucket {
	fileBrowserMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.upload", Visibility: more},
		{ID: "core/files.copy-path", Visibility: more},
	}
	androidFileBrowserDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.copy-path", Visibility: more},
	}
	androidWorkspaceDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.workspace-review", Visibility: hidden},
	}
	iosWorkspaceMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.workspace-browser", Visibility: more},
		{ID: "core/files.workspace-git", Visibility: more},
	}
	harmonyTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.rename-tab", Visibility: pinned},
		{ID: "core/terminal.close-tab", Visibility: pinned},
	}
	iosTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.wrap", Visibility: pinned},
		{ID: "core/terminal.settings", Visibility: pinned},
		{ID: "core/terminal.reconnect", Visibility: pinned},
	}
	androidTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.settings", Visibility: pinned},
		{ID: "core/terminal.shortcuts", Visibility: hidden},
	}
	return []assistantwire.UIPlacementBucket{
		{Scope: "harmony:compact", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "harmony:regular", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "ios:compact", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "android:compact", RegionID: "core/files.browser-toolbar", Entries: androidFileBrowserDefaults},
		{Scope: "android:regular", RegionID: "core/files.browser-toolbar", Entries: androidFileBrowserDefaults},
		{
			Scope: "harmony:compact", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/files.workspace-browser", Visibility: more},
				{ID: "core/files.workspace-git", Visibility: more},
				{ID: "core/files.git-refresh", Visibility: more},
			},
		},
		{
			Scope: "harmony:regular", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{{ID: "core/files.git-refresh", Visibility: more}},
		},
		{Scope: "android:compact", RegionID: "core/files.workspace-tabs", Entries: androidWorkspaceDefaults},
		{Scope: "android:regular", RegionID: "core/files.workspace-tabs", Entries: androidWorkspaceDefaults},
		{Scope: "ios:compact", RegionID: "core/files.workspace-tabs", Entries: iosWorkspaceMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/files.workspace-tabs", Entries: iosWorkspaceMenuDefaults},
		{Scope: "harmony:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: harmonyTerminalDefaults},
		{Scope: "harmony:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: harmonyTerminalDefaults},
		{Scope: "ios:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: iosTerminalDefaults},
		{Scope: "ios:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: iosTerminalDefaults},
		{Scope: "android:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: androidTerminalDefaults},
		{Scope: "android:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: androidTerminalDefaults},
	}
}

func nativeLinkPreviewDefaults() []assistantwire.UIPlacementBucket {
	linkPreviewMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/web-and-document-preview.open-tab", Visibility: more},
	}
	return []assistantwire.UIPlacementBucket{
		{Scope: "android:compact", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "android:regular", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "ios:compact", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
	}
}

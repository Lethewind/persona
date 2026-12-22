package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type guidePatchBadgeKind int

const (
	guidePatchBadgeNone guidePatchBadgeKind = iota
	guidePatchBadgePending
	guidePatchBadgeVerified
	guidePatchBadgeRevised
)

func visiblePersonalNotes(notes []guide.PersonalNote, viewData guide.View) []guide.PersonalNote {
	visibleChaps := make(map[string]bool, len(viewData.Chapters))
	for _, c := range viewData.Chapters {
		visibleChaps[c.ID] = true
	}
	visibleEntries := make(map[string]bool, len(viewData.Entries))
	for _, e := range viewData.Entries {
		visibleEntries[e.ID] = true
	}
	var out []guide.PersonalNote
	for _, note := range notes {
		if note.ChapterID != "" && !visibleChaps[note.ChapterID] {
			continue
		}
		if note.EntryID != "" && !visibleEntries[note.EntryID] {
			continue
		}
		out = append(out, note)
	}
	return out
}

func notesForEntry(notes []guide.PersonalNote, entryID string) []guide.PersonalNote {
	var out []guide.PersonalNote
	for _, note := range notes {
		if note.EntryID == entryID {
			out = append(out, note)
		}
	}
	return out
}

func guideEntryPatchStates(queries guideQueries, viewData guide.View) map[string]guidePatchBadgeKind {
	out := make(map[string]guidePatchBadgeKind)
	entryMap := indexVisibleEntries(viewData.Entries)
	for _, review := range queries.reviews {
		for _, id := range review.CandidateIDs {
			if _, visible := entryMap[id]; !visible {
				continue
			}
			if slices.Contains(review.ReviewedIDs, id) {
				if out[id] == guidePatchBadgePending {
					continue
				}
				entry := entryMap[id]
				if entry.Revision > 1 {
					out[id] = guidePatchBadgeRevised
				} else {
					out[id] = guidePatchBadgeVerified
				}
			} else {
				out[id] = guidePatchBadgePending
			}
		}
	}
	return out
}

func guideItemPatchBadge(gt guideUIText, state guidePatchBadgeKind, version string) *wire.Badge {
	switch state {
	case guidePatchBadgePending:
		return &wire.Badge{Text: gt.patchBadgePending, Tone: wire.ToneCaution}
	case guidePatchBadgeRevised:
		label := gt.patchBadgeRevised
		if version != "" {
			label += " · " + version
		}
		return &wire.Badge{Text: label, Tone: wire.TonePositive}
	case guidePatchBadgeVerified:
		label := gt.patchBadgeVerified
		if version != "" {
			label += " · " + version
		}
		return &wire.Badge{Text: label, Color: "blue"}
	default:
		return nil
	}
}

func guideHeaderPatchBadge(gt guideUIText, status guidePatchStatus, hasNews bool) *wire.Badge {
	if !hasNews {
		return nil
	}
	switch {
	case len(status.Pending) > 0:
		return &wire.Badge{Text: fmt.Sprintf("%s %d", gt.patchBadgePending, len(status.Pending)), Tone: wire.ToneCaution}
	case status.Complete:
		return &wire.Badge{Text: gt.patchBadgeVerified, Tone: wire.TonePositive}
	case status.Total == 0:
		return &wire.Badge{Text: gt.patchBadgeNew, Tone: wire.ToneCaution}
	default:
		return &wire.Badge{Text: gt.patchBadgePending, Tone: wire.ToneCaution}
	}
}

func (a *app) guideMineSections(
	gt guideUIText,
	viewData guide.View,
	book guide.Guide,
	st pageState,
	stageIdx int,
	totalStages int,
	hasNextStage bool,
) []wire.Section {
	var out []wire.Section

	// 1. Honest warning callout when switching from unrestricted back to spoiler-safe mode
	if st.GuideSpoilerNotice {
		out = append(out, wire.Section{
			Key:       "guide-spoiler-honest-notice",
			Title:     gt.spoilerSectionTitle,
			Icon:      wire.NavIconLock,
			IconColor: "amber",
			Items: []wire.Component{{
				Type:      wire.ComponentRow,
				Key:       "guide-spoiler-honest-row",
				Title:     gt.spoilerHonestTitle,
				Subtitle:  gt.spoilerHonestBody,
				Icon:      wire.NavIconWarning,
				IconColor: "amber",
				Badge:     &wire.Badge{Text: guideSpoilerLabel(gt, book.ReaderState.SpoilerPolicy), Tone: wire.ToneCaution},
			}},
		})
	}

	// 2. Stage Progress & Spoiler Policy Settings
	stageTitle := stageTitleInView(viewData, viewData.CurrentStage)
	ratio := float64(stageIdx+1) / float64(max(1, totalStages))
	progressItems := []wire.Component{
		{
			Type:   wire.ComponentProgress,
			Key:    "guide-mine-progress",
			Label:  stageTitle,
			Ratio:  pluginkit.Ratio(ratio),
			Detail: fmt.Sprintf(gt.stageProgressFmt, stageIdx+1, totalStages),
		},
	}
	if hasNextStage {
		progressItems = append(progressItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-mine-advance",
			Title:  gt.advanceStageBtn,
			Action: &wire.Action{ID: guideStageAdvanceAction},
		})
	}
	progressItems = append(progressItems,
		wire.Component{
			Type:  wire.ComponentField,
			Key:   "guide-spoiler-policy-field",
			Kind:  wire.FieldKindChoice,
			Name:  guideSpoilerField,
			Label: gt.spoilerSectionTitle,
			Value: string(book.ReaderState.SpoilerPolicy),
			Choices: []wire.Choice{
				{Value: string(guide.CurrentStageOnly), Title: gt.spoilerCurrentOnly},
				{Value: string(guide.AllowNextStage), Title: gt.spoilerAllowNext},
				{Value: string(guide.Unrestricted), Title: gt.spoilerUnrestricted},
			},
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-spoiler-save-btn",
			Title:  gt.spoilerSaveBtn,
			Action: &wire.Action{ID: guideSpoilerSaveAction, Submit: true},
		},
	)
	out = append(out, wire.Section{
		Key:    "guide-progress-settings",
		Title:  gt.progressSectionTitle,
		Icon:   wire.NavIconLock,
		Footer: gt.spoilerCurrentDesc,
		Items:  progressItems,
	})

	// 3. Favorited visible entries
	entryMap := indexVisibleEntries(viewData.Entries)
	var favItems []wire.Component
	for _, favID := range book.ReaderState.FavoriteIDs {
		entry, ok := entryMap[favID]
		if !ok {
			continue
		}
		icon, color := guideKindMeta(entry.Kind)
		favItems = append(favItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-fav-" + entry.ID,
			Title:     truncateRunes(entry.Title, 100),
			Subtitle:  truncateRunes(joinWithDot(guideKindTitle(gt, string(entry.Kind)), entry.Summary), 160),
			Icon:      icon,
			IconColor: color,
			Badge:     &wire.Badge{Text: gt.wikiFavoritedBadge, Tone: wire.TonePositive},
			Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
			Actions: []wire.RowAction{{
				Title:  gt.wikiUnfavoriteBtn,
				Action: wire.Action{ID: guideFavTogglePrefix + entry.ID},
			}},
		})
	}
	if len(favItems) == 0 {
		favItems = []wire.Component{emptyWithIcon(gt.favoritesEmpty, wire.NavIconStar)}
	}
	out = append(out, wire.Section{
		Key:     "guide-favorites",
		Title:   gt.favoritesSectionTitle,
		Icon:    wire.NavIconStar,
		Columns: 2,
		Items:   favItems,
	})

	// 4. Personal Notes List + Add/Edit Form (with clear player-ownership guarantee)
	chapMap := make(map[string]guide.Chapter, len(viewData.Chapters))
	for _, c := range viewData.Chapters {
		chapMap[c.ID] = c
	}
	notes := visiblePersonalNotes(book.PersonalNotes, viewData)
	var editingNote *guide.PersonalNote
	noteItems := make([]wire.Component, 0, len(notes)+6)
	noteItems = append(noteItems, wire.Component{
		Type:  wire.ComponentText,
		Key:   "guide-notes-ownership",
		Text:  gt.notesOwnershipNotice,
		Style: "secondary",
	})
	if len(notes) == 0 {
		noteItems = append(noteItems, emptyWithIcon(gt.notesEmpty, wire.NavIconEdit))
	} else {
		for i := range notes {
			n := notes[i]
			if st.GuideEditNoteID != "" && n.ID == st.GuideEditNoteID {
				cp := n
				editingNote = &cp
			}
			label := gt.noteTargetGeneral
			var badge *wire.Badge
			switch {
			case n.Detached:
				badge = &wire.Badge{Text: gt.noteDetachedBadge, Tone: wire.ToneCaution}
			case n.ChapterID != "":
				if c, ok := chapMap[n.ChapterID]; ok {
					label = fmt.Sprintf(gt.noteTargetChapterFmt, truncateRunes(c.Title, 40))
				}
			case n.EntryID != "":
				if e, ok := entryMap[n.EntryID]; ok {
					label = fmt.Sprintf(gt.noteTargetEntryFmt, truncateRunes(e.Title, 40))
				}
			}
			noteItems = append(noteItems, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "guide-note-" + n.ID,
				Title:     truncateRunes(label, 80),
				Subtitle:  truncateRunes(n.Body, 240),
				Icon:      wire.NavIconEdit,
				IconColor: "green",
				Badge:     badge,
				Action:    &wire.Action{ID: guideNoteEditPrefix + n.ID},
				Actions: []wire.RowAction{{
					Title:  gt.noteEditAction,
					Action: wire.Action{ID: guideNoteEditPrefix + n.ID},
				}},
			})
		}
	}

	// Build note composer / editor form
	targetChoices := []wire.Choice{{Value: "", Title: gt.noteTargetGeneral}}
	for _, c := range viewData.Chapters {
		targetChoices = append(targetChoices, wire.Choice{
			Value: "chapter:" + c.ID,
			Title: fmt.Sprintf(gt.noteTargetChapterFmt, truncateRunes(c.Title, 48)),
		})
	}
	for _, e := range viewData.Entries {
		targetChoices = append(targetChoices, wire.Choice{
			Value: "entry:" + e.ID,
			Title: fmt.Sprintf(gt.noteTargetEntryFmt, truncateRunes(e.Title, 48)),
		})
	}

	defaultTarget := ""
	defaultBody := ""
	saveBtnTitle := gt.noteSaveBtn
	formHeading := gt.noteAddTitle
	if editingNote != nil {
		formHeading = gt.noteEditTitle
		saveBtnTitle = gt.noteUpdateBtn
		defaultBody = editingNote.Body
		if editingNote.ChapterID != "" {
			defaultTarget = "chapter:" + editingNote.ChapterID
		} else if editingNote.EntryID != "" {
			defaultTarget = "entry:" + editingNote.EntryID
		}
	} else if st.GuideChapterID != "" {
		if _, ok := chapMap[st.GuideChapterID]; ok {
			defaultTarget = "chapter:" + st.GuideChapterID
		}
	}

	noteItems = append(noteItems,
		wire.Component{Type: wire.ComponentDivider, Key: "guide-note-form-divider"},
		wire.Component{Type: wire.ComponentText, Key: "guide-note-form-heading", Text: formHeading, Style: "headline"},
		wire.Component{
			Type:    wire.ComponentField,
			Key:     "guide-note-target-field",
			Kind:    wire.FieldKindChoice,
			Name:    guideNoteTargetField,
			Label:   gt.noteTargetLabel,
			Value:   defaultTarget,
			Choices: targetChoices,
		},
		wire.Component{
			Type:        wire.ComponentField,
			Key:         "guide-note-body-field",
			Kind:        wire.FieldKindText,
			Name:        guideNoteBodyField,
			Label:       gt.noteBodyLabel,
			Value:       defaultBody,
			Placeholder: gt.noteBodyHint,
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-note-save-btn",
			Title:  saveBtnTitle,
			Action: &wire.Action{ID: guideNoteSaveAction, Submit: true},
		},
	)
	if editingNote != nil {
		noteItems = append(noteItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-note-cancel-btn",
			Title:  gt.noteCancelBtn,
			Action: &wire.Action{ID: guideNoteCancelAction},
		})
	}

	out = append(out, wire.Section{
		Key:    "guide-personal-notes",
		Title:  gt.notesSectionTitle,
		Icon:   wire.NavIconEdit,
		Footer: gt.notesOwnershipNotice,
		Items:  noteItems,
	})
	return out
}

func (a *app) guideEntryNotesSection(gt guideUIText, entry guide.Entry, notes []guide.PersonalNote, st pageState) wire.Section {
	var editing *guide.PersonalNote
	items := make([]wire.Component, 0, len(notes)+5)
	items = append(items, wire.Component{
		Type:  wire.ComponentText,
		Key:   "guide-entry-notes-owner",
		Text:  gt.notesOwnershipNotice,
		Style: "secondary",
	})
	for i := range notes {
		n := notes[i]
		if st.GuideEditNoteID != "" && n.ID == st.GuideEditNoteID {
			cp := n
			editing = &cp
		}
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-entry-note-" + n.ID,
			Title:     truncateRunes(n.Body, 200),
			Icon:      wire.NavIconEdit,
			IconColor: "green",
			Action:    &wire.Action{ID: guideNoteEditPrefix + n.ID},
		})
	}
	bodyVal := ""
	btnLabel := gt.noteSaveBtn
	if editing != nil {
		bodyVal = editing.Body
		btnLabel = gt.noteUpdateBtn
	}
	items = append(items,
		wire.Component{
			Type:        wire.ComponentField,
			Key:         "guide-entry-note-body",
			Kind:        wire.FieldKindText,
			Name:        guideNoteBodyField,
			Label:       gt.noteBodyLabel,
			Value:       bodyVal,
			Placeholder: gt.noteBodyHint,
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-entry-note-save",
			Title:  btnLabel,
			Action: &wire.Action{ID: guideNoteSaveAction, Submit: true},
		},
	)
	if editing != nil {
		items = append(items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-entry-note-cancel",
			Title:  gt.noteCancelBtn,
			Action: &wire.Action{ID: guideNoteCancelAction},
		})
	}
	return wire.Section{
		Key:    "guide-entry-notes",
		Title:  gt.notesSectionTitle,
		Icon:   wire.NavIconEdit,
		Footer: gt.notesOwnershipNotice,
		Items:  items,
	}
}

func (a *app) guideUpdatesAndSourcesSections(
	gt guideUIText,
	queries guideQueries,
	book guide.Guide,
	status guidePatchStatus,
	hasNews bool,
	entryPatchState map[string]guidePatchBadgeKind,
) []wire.Section {
	viewData := queries.view
	entryMap := indexVisibleEntries(viewData.Entries)
	var out []wire.Section

	// 1. S16 Patch Update & Item-Level Review Section
	var patchItems []wire.Component
	if !hasNews && len(queries.reviews) == 0 {
		patchItems = append(patchItems, emptyWithIcon(gt.patchNoNews, wire.NavIconCheck))
	} else {
		latestPost := a.latestCachedOfficialNews(viewData.AppID)
		patchDate := ""
		if status.Date > 0 {
			patchDate = time.Unix(status.Date, 0).UTC().Format(time.DateOnly)
		}
		patchTitle := status.Title
		if patchTitle == "" && latestPost != nil && len(viewData.Stages) == len(book.Stages) {
			if status.Total == 0 && !status.Complete {
				patchTitle = latestPost.Title
			}
		}
		statusText := gt.patchNewDetected
		statusBadge := &wire.Badge{Text: gt.patchBadgeNew, Tone: wire.ToneCaution}
		switch {
		case status.Complete:
			statusText = gt.patchVerifiedAll
			statusBadge = &wire.Badge{Text: gt.patchBadgeVerified, Tone: wire.TonePositive}
		case len(status.Pending) > 0:
			statusText = fmt.Sprintf(gt.patchPendingFmt, len(status.Pending))
			statusBadge = &wire.Badge{Text: fmt.Sprintf("%s %d", gt.patchBadgePending, len(status.Pending)), Tone: wire.ToneCaution}
		case status.Total > 0 && !status.Complete:
			statusText = gt.patchLockedPendingNote
			statusBadge = &wire.Badge{Text: gt.patchBadgePending, Tone: wire.ToneCaution}
		}

		subParts := []string{}
		if patchDate != "" {
			subParts = append(subParts, patchDate)
		}
		if patchTitle != "" {
			subParts = append(subParts, truncateRunes(patchTitle, 100))
		}
		if status.GID != "" {
			subParts = append(subParts, "GID "+status.GID)
		}
		patchItems = append(patchItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-patch-summary",
			Title:     statusText,
			Subtitle:  strings.Join(subParts, " · "),
			Icon:      wire.NavIconInfo,
			IconColor: "amber",
			Badge:     statusBadge,
		})

		if status.Total > 0 {
			reviewedCount := len(status.Reviewed)
			ratio := float64(reviewedCount) / float64(status.Total)
			patchItems = append(patchItems, wire.Component{
				Type:   wire.ComponentProgress,
				Key:    "guide-patch-progress",
				Label:  gt.patchAffectedTitle,
				Ratio:  pluginkit.Ratio(ratio),
				Detail: fmt.Sprintf("%d / %d", reviewedCount, status.Total),
			})
		}

		if hasNews && status.Total == 0 && !status.Complete {
			patchItems = append(patchItems, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "guide-patch-track-btn",
				Title:  gt.patchCheckBtn,
				Action: &wire.Action{ID: guidePatchTrackAction},
			})
		}
		if len(status.Pending) > 0 {
			patchItems = append(patchItems, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "guide-patch-review-all",
				Title:  gt.patchMarkAllBtn,
				Action: &wire.Action{ID: guideReviewAllAction},
			})
		}
		if !status.Complete && len(status.Pending) == 0 && status.Total > 0 {
			patchItems = append(patchItems, wire.Component{
				Type:  wire.ComponentText,
				Key:   "guide-patch-locked-note",
				Text:  gt.patchLockedPendingNote,
				Style: "secondary",
			})
		}

		// List affected visible entries with individual Pending / Verified / Revised badges and 1-click verify
		if len(status.Pending) > 0 || len(status.Reviewed) > 0 {
			patchItems = append(patchItems, wire.Component{
				Type: wire.ComponentDivider,
				Key:  "guide-patch-items-divider",
			})
			for _, eid := range status.Pending {
				entry, ok := entryMap[eid]
				if !ok {
					continue
				}
				icon, color := guideKindMeta(entry.Kind)
				patchItems = append(patchItems, wire.Component{
					Type:      wire.ComponentRow,
					Key:       "guide-patch-pending-" + entry.ID,
					Title:     truncateRunes(entry.Title, 100),
					Subtitle:  truncateRunes(joinWithDot(guideKindTitle(gt, string(entry.Kind)), entry.Summary), 160),
					Icon:      icon,
					IconColor: color,
					Badge:     guideItemPatchBadge(gt, guidePatchBadgePending, entry.VerifiedVersion),
					Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
					Actions: []wire.RowAction{{
						Title:  gt.patchMarkReviewedBtn,
						Action: wire.Action{ID: guideReviewEntryPrefix + entry.ID},
					}},
				})
			}
			for _, eid := range status.Reviewed {
				entry, ok := entryMap[eid]
				if !ok {
					continue
				}
				icon, color := guideKindMeta(entry.Kind)
				state := entryPatchState[entry.ID]
				if state == guidePatchBadgeNone {
					state = guidePatchBadgeVerified
				}
				patchItems = append(patchItems, wire.Component{
					Type:      wire.ComponentRow,
					Key:       "guide-patch-done-" + entry.ID,
					Title:     truncateRunes(entry.Title, 100),
					Subtitle:  truncateRunes(joinWithDot(guideKindTitle(gt, string(entry.Kind)), entry.Summary), 160),
					Icon:      icon,
					IconColor: color,
					Badge:     guideItemPatchBadge(gt, state, entry.VerifiedVersion),
					Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
				})
			}
		}
	}

	out = append(out, wire.Section{
		Key:   "guide-updates-section",
		Title: gt.updatesSectionTitle,
		Icon:  wire.NavIconBolt,
		Items: patchItems,
	})

	// 2. Visible Sources Section (Title, Published Date, Applicable Version, Note, HTTPS Link)
	var srcItems []wire.Component
	if len(viewData.Sources) == 0 {
		srcItems = []wire.Component{emptyWithIcon(gt.sourcesEmpty, wire.NavIconLink)}
	} else {
		for _, src := range viewData.Sources {
			srcItems = append(srcItems, guideSourceComponents(gt, src, "guide-src-")...)
		}
	}
	out = append(out, wire.Section{
		Key:   "guide-sources-section",
		Title: gt.sourcesSectionTitle,
		Icon:  wire.NavIconLink,
		Items: srcItems,
	})

	return out
}

func guideSourceComponents(gt guideUIText, src guide.Source, keyPrefix string) []wire.Component {
	var metaParts []string
	if !src.PublishedAt.IsZero() {
		metaParts = append(metaParts, fmt.Sprintf(gt.sourcePublishedFmt, src.PublishedAt.UTC().Format(time.DateOnly)))
	}
	if src.Version != "" {
		metaParts = append(metaParts, fmt.Sprintf(gt.sourceVersionFmt, src.Version))
	}
	if src.Note != "" {
		metaParts = append(metaParts, truncateRunes(src.Note, 120))
	}
	out := []wire.Component{{
		Type:  wire.ComponentLink,
		Key:   keyPrefix + "link-" + src.ID,
		URL:   src.URL,
		Title: truncateRunes(src.Title, 120),
	}}
	if len(metaParts) > 0 {
		out = append(out, wire.Component{
			Type:  wire.ComponentText,
			Key:   keyPrefix + "meta-" + src.ID,
			Text:  strings.Join(metaParts, " · "),
			Style: "secondary",
		})
	}
	return out
}

func (a *app) readGuideForEdit(scope workspace.Scope, appID uint32) (workspace.ObjectRef, guide.Guide, error) {
	ref, err := guideRef(scope, appID)
	if err != nil {
		return workspace.ObjectRef{}, guide.Guide{}, err
	}
	book, _, err := a.guideStore().Read(scope, ref)
	return ref, book, err
}

func (a *app) commitGuidePlayerEdit(scope workspace.Scope, ref workspace.ObjectRef, change guide.PlayerEdit) error {
	store := a.guideStore()
	for range 3 {
		_, storageVersion, err := store.Read(scope, ref)
		if err != nil {
			return err
		}
		_, _, err = store.EditPlayer(scope, ref, workspace.Edit[guide.PlayerEdit]{
			ExpectedRevision: storageVersion,
			RequestID:        guideRequestID("player"),
			Operation:        change,
		})
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			continue
		}
		return err
	}
	return errors.New("player edit conflict")
}

func (a *app) handleGuideStageAdvance(ctx context.Context, _ *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 {
		return nil, true, invalid(t.invalidAction)
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	idx := slices.IndexFunc(book.Stages, func(s guide.Stage) bool { return s.ID == book.ReaderState.CurrentStage })
	if idx < 0 || idx >= len(book.Stages)-1 {
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.atFinalStageToast}, true, nil
	}
	nextStage := book.Stages[idx+1]
	reader := book.ReaderState
	reader.CurrentStage = nextStage.ID
	reader.LastReadAt = a.clock().UTC()
	// Move reading focus to the first chapter of the newly unlocked stage if one exists
	for _, chap := range book.Chapters {
		if chap.Stage == nextStage.ID {
			reader.LastChapterID = chap.ID
			st.GuideChapterID = chap.ID
			break
		}
	}
	if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader}); err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	return &wire.ActionResult{
		View:  a.page(ctx, t, *st, false),
		Toast: fmt.Sprintf(gt.advancedToastFmt, nextStage.Title),
	}, true, nil
}

func (a *app) handleGuideStageSelect(ctx context.Context, _ *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState, stageID string) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 || stageID == "" {
		return nil, true, invalid(t.invalidAction)
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	idx := slices.IndexFunc(book.Stages, func(s guide.Stage) bool { return s.ID == stageID })
	if idx < 0 {
		return nil, true, invalid(t.invalidAction)
	}
	reader := book.ReaderState
	reader.CurrentStage = stageID
	reader.LastReadAt = a.clock().UTC()
	if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader}); err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.savedToast}, true, nil
}

func (a *app) handleGuideSpoilerSave(ctx context.Context, r *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 {
		return nil, true, invalid(t.invalidAction)
	}
	rawPolicy := r.Values[guideSpoilerField]
	if !validGuideSpoilerPolicy(rawPolicy) {
		return nil, true, invalid(t.invalidAction)
	}
	nextPolicy := guide.SpoilerPolicy(rawPolicy)
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	wasUnrestricted := book.ReaderState.SpoilerPolicy == guide.Unrestricted
	reader := book.ReaderState
	reader.SpoilerPolicy = nextPolicy
	// Ensure LastChapterID remains valid if switching to a stricter spoiler policy
	preview := book
	preview.ReaderState = reader
	projected := preview.Project()
	if reader.LastChapterID != "" && projected.LastChapterID != reader.LastChapterID {
		reader.LastChapterID = ""
		st.GuideChapterID = ""
	}
	if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader}); err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	st.GuideTab = guideTabMine
	toast := gt.spoilerSavedToast
	if wasUnrestricted && nextPolicy != guide.Unrestricted {
		st.GuideSpoilerNotice = true
		toast = gt.spoilerHonestTitle
	} else {
		st.GuideSpoilerNotice = false
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: toast}, true, nil
}

func (a *app) handleGuideFavoriteToggle(ctx context.Context, _ *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState, entryID string) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 || !workspace.ObjectID(entryID).Valid() {
		return nil, true, invalid(t.invalidAction)
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	reader := book.ReaderState
	if idx := slices.Index(reader.FavoriteIDs, entryID); idx >= 0 {
		reader.FavoriteIDs = slices.Delete(slices.Clone(reader.FavoriteIDs), idx, idx+1)
	} else {
		queries, qErr := a.guideStore().Queries(scope, ref)
		if qErr != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		if _, err := queries.Entry(entryID); err != nil {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.guideNotFound}, true, nil
		}
		reader.FavoriteIDs = append(slices.Clone(reader.FavoriteIDs), entryID)
	}
	if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader}); err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.savedToast}, true, nil
}

func (a *app) handleGuideNoteSave(ctx context.Context, r *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 {
		return nil, true, invalid(t.invalidAction)
	}
	body := cleanText(strings.TrimSpace(r.Values[guideNoteBodyField]), guideMaxNoteRunes)
	if body == "" {
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.noteEmptyError}, true, nil
	}
	ref, _, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	queries, err := a.guideStore().Queries(scope, ref)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}

	noteID := st.GuideEditNoteID
	if noteID == "" {
		noteID = guideRequestID("note")
	}
	note := guide.PersonalNote{
		ID:   noteID,
		Body: body,
	}
	if st.GuideEntryID != "" {
		if _, err := queries.Entry(st.GuideEntryID); err != nil {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.guideNotFound}, true, nil
		}
		note.EntryID = st.GuideEntryID
	} else {
		target := strings.TrimSpace(r.Values[guideNoteTargetField])
		if cid, ok := strings.CutPrefix(target, "chapter:"); ok && cid != "" {
			if _, err := queries.Chapter(cid); err == nil {
				note.ChapterID = cid
			}
		} else if eid, ok := strings.CutPrefix(target, "entry:"); ok && eid != "" {
			if _, err := queries.Entry(eid); err == nil {
				note.EntryID = eid
			}
		}
	}

	if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Note: &note}); err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	st.GuideEditNoteID = ""
	if st.GuideEntryID == "" {
		st.GuideTab = guideTabMine
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.noteSavedToast}, true, nil
}

func (a *app) handleGuidePatchTrack(ctx context.Context, t *text, gt guideUIText, scope workspace.Scope, st *pageState) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 {
		return nil, true, invalid(t.invalidAction)
	}
	post := a.latestCachedOfficialNews(st.GuideAppID)
	if post == nil || post.GID == "" {
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchNoNews}, true, nil
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	allowExcerpt := a.steamData != nil && a.steamData.config.TokenConfig.AllowsPatchNotesSummary()
	if _, _, err := a.guideStore().TrackNews(scope, ref, book.Revision, guideRequestID("track"), *post, allowExcerpt); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.conflictToast}, true, nil
		}
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	st.GuideTab = guideTabUpdates
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchCheckedToast}, true, nil
}

func (a *app) handleGuideReviewEntry(ctx context.Context, _ *ext.UIRequest, t *text, gt guideUIText, scope workspace.Scope, st *pageState, entryID string) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 || !workspace.ObjectID(entryID).Valid() {
		return nil, true, invalid(t.invalidAction)
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	queries, err := a.guideStore().Queries(scope, ref)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	var targetPatch *guide.PatchID
	for _, review := range queries.reviews {
		if slices.Contains(review.CandidateIDs, entryID) && !slices.Contains(review.ReviewedIDs, entryID) {
			pid := review.PatchID
			targetPatch = &pid
			break
		}
	}
	if targetPatch == nil {
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchMarkedToast}, true, nil
	}
	patch := guide.Patch{Review: &guide.Review{PatchID: *targetPatch, EntryIDs: []string{entryID}}}
	if _, _, err := a.guideStore().Apply(scope, ref, workspace.Edit[guide.Patch]{
		ExpectedRevision: book.Revision,
		RequestID:        guideRequestID("review"),
		Operation:        patch,
	}); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.conflictToast}, true, nil
		}
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	if st.GuideEntryID == "" {
		st.GuideTab = guideTabUpdates
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchMarkedToast}, true, nil
}

func (a *app) handleGuideReviewAll(ctx context.Context, t *text, gt guideUIText, scope workspace.Scope, st *pageState) (*wire.ActionResult, bool, error) {
	if st.GuideAppID == 0 {
		return nil, true, invalid(t.invalidAction)
	}
	ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	queries, err := a.guideStore().Queries(scope, ref)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	status, ok := queries.LatestUpdate(a)
	if !ok || len(status.Pending) == 0 {
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchMarkedToast}, true, nil
	}
	patch := guide.Patch{Review: &guide.Review{PatchID: status.PatchID, EntryIDs: status.Pending}}
	if _, _, err := a.guideStore().Apply(scope, ref, workspace.Edit[guide.Patch]{
		ExpectedRevision: book.Revision,
		RequestID:        guideRequestID("reviewall"),
		Operation:        patch,
	}); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.conflictToast}, true, nil
		}
		return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
	}
	st.GuideTab = guideTabUpdates
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.patchMarkedToast}, true, nil
}

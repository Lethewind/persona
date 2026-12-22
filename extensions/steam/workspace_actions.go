package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/wire"
)

type workspaceProposal struct {
	Digest  string              `json:"digest"`
	Stage   string              `json:"stage,omitempty"`
	Policy  guide.SpoilerPolicy `json:"policy,omitempty"`
	Expires time.Time           `json:"expires"`
}

func proposalDigest(call wire.ConnectorCallParams, request wire.WorkspaceApplyRequest) string {
	data, _ := json.Marshal([]any{call.ConversationID, call.OriginDeviceID, call.Track, call.TrackKind, call.Categories, request})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (a *app) workspaceAction(ctx context.Context, call wire.ConnectorCallParams, execute *wire.ConnectorDoParams) (any, error) {
	var request wire.WorkspaceApplyRequest
	if call.Name != workspaceApplyName || len(call.Args) > 32768 || !utf8.Valid(call.Args) || wire.ValidateJSON("WorkspaceApplyRequest", call.Args) != nil ||
		!decodeArgs(call.Args, &request) || request.BaseRevision == 0 || execute != nil && execute.RequestID != string(request.RequestID) {
		return nil, invalid("Expected a bounded, revisioned Steam workspace change.")
	}
	var changed []wire.WorkspaceEntryID
	for _, operation := range request.Operations {
		if slices.Contains(changed, operation.EntryID) || strings.TrimSpace(operation.Text) == "" {
			return nil, invalid("Expected one nonempty change per entry.")
		}
		changed = append(changed, operation.EntryID)
	}
	binding, err := a.workspaceTarget(ctx, call, workspaceSelector{Scope: request.Scope, ObjectRef: request.ObjectRef}, execute != nil)
	if err != nil {
		return nil, err
	}
	digest, key, now := proposalDigest(call, request), string(request.RequestID), a.clock()
	if execute == nil {
		proposal := workspaceProposal{Digest: digest, Expires: now.Add(24 * time.Hour)}
		card, err := a.describeWorkspace(binding.target, request, &proposal)
		if err != nil {
			return nil, err
		}
		err = a.refs.proposals.Update(func(entries map[string]workspaceProposal) (bool, error) {
			maps.DeleteFunc(entries, func(_ string, entry workspaceProposal) bool { return !now.Before(entry.Expires) })
			if existing, ok := entries[key]; ok {
				if existing.Digest != digest || existing.Stage != proposal.Stage || existing.Policy != proposal.Policy {
					return false, workspace.ErrIdempotencyConflict
				}
				return false, nil
			}
			entries[key] = proposal
			return true, nil
		})
		return card, err
	}
	var proposal workspaceProposal
	if err := a.refs.proposals.View(func(entries map[string]workspaceProposal) { proposal = entries[key] }); err != nil {
		return nil, err
	}
	if proposal.Digest != digest || !now.Before(proposal.Expires) {
		return nil, workspace.ErrContextRef
	}
	change, err := a.commitWorkspace(binding.target, request, proposal)
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Updated %d entries in %s %s; kept personal notes.", len(changed), request.Scope, request.ObjectRef)
	if textFor(a.locale) == &chinese {
		summary = fmt.Sprintf("已更新 %s %s 的 %d 项内容，保留私人笔记。", request.Scope, request.ObjectRef, len(changed))
	}
	return encodeSteamTool(wire.WorkspaceApplyResult{Scope: request.Scope, ObjectRef: request.ObjectRef, RequestID: request.RequestID,
		Revision: int64(change.Revision), Changed: changed, Summary: wire.WorkspaceSummary(summary)}, nil)
}

func (a *app) describeWorkspace(target workspace.ObjectRef, request wire.WorkspaceApplyRequest, proposal *workspaceProposal) (wire.ConnectorDescribeResult, error) {
	var card wire.ConnectorDescribeResult
	var name, impact string
	base := workspace.Revision(request.BaseRevision)
	switch target.Kind() {
	case "collection":
		list, err := a.collections.read(target.Scope(), target)
		if err != nil {
			return card, err
		}
		if err := workspace.CheckRevision(list.Revision, base); err != nil {
			return card, err
		}
		ops, err := collectionChanges(request.Operations)
		if err != nil {
			return card, err
		}
		_, change, err := collection.Apply(list, ops, collection.Authority{}, a.clock())
		if err != nil {
			return card, err
		}
		name, impact = fmt.Sprintf("%q", list.Name), change.Summary
	case "guide":
		book, _, err := a.guides.Read(target.Scope(), target)
		if err != nil {
			return card, err
		}
		proposal.Stage, proposal.Policy = book.ReaderState.CurrentStage, book.ReaderState.SpoilerPolicy
		_, impact, err = reviseVisibleGuide(book, request, a.clock())
		if err != nil {
			return card, err
		}
		name = fmt.Sprintf("%q (AppID %d)", book.GameName, book.AppID)
	default:
		return card, workspace.ErrScope
	}
	card.Action = wire.ConnectorAction{Name: "Update Steam workspace", Visible: "Only you"}
	card.Summary = fmt.Sprintf("Update %s (revision %d): %s. Keep personal notes, reading progress and global rules.", name, base, impact)
	if textFor(a.locale) == &chinese {
		card.Action = wire.ConnectorAction{Name: "更新 Steam 工作对象", Visible: "仅自己"}
		card.Summary = fmt.Sprintf("更新 %s（版本 %d）：%s。保留私人笔记、阅读进度和全局偏好。", name, base, impact)
	}
	for _, operation := range request.Operations {
		card.Summary += fmt.Sprintf("\n%s: %q", operation.EntryID, operation.Text)
	}
	return card, nil
}

func (a *app) commitWorkspace(target workspace.ObjectRef, request wire.WorkspaceApplyRequest, proposal workspaceProposal) (workspace.ChangeSummary, error) {
	base, key := workspace.Revision(request.BaseRevision), string(request.RequestID)
	switch target.Kind() {
	case "collection":
		ops, err := collectionChanges(request.Operations)
		if err != nil {
			return workspace.ChangeSummary{}, err
		}
		edit := workspace.Edit[[]collection.Operation]{ExpectedRevision: base, RequestID: key, Operation: ops}
		change, _, err := a.collections.apply(target.Scope(), target, edit, collection.Authority{})
		return change, err
	case "guide":
		edit := workspace.Edit[wire.WorkspaceApplyRequest]{ExpectedRevision: base, RequestID: key, Operation: request}
		change, _, err := commitGuide(a.guides, target.Scope(), target, edit, func(book guide.Guide, update wire.WorkspaceApplyRequest) (guide.Guide, string, error) {
			if book.ReaderState.CurrentStage != proposal.Stage || book.ReaderState.SpoilerPolicy != proposal.Policy {
				return guide.Guide{}, "", workspace.ErrContextRef
			}
			updated, _, err := reviseVisibleGuide(book, update, a.clock())
			return updated, "Updated visible guide content", err
		})
		return change, err
	default:
		return workspace.ChangeSummary{}, workspace.ErrScope
	}
}

func collectionChanges(changes []wire.WorkspaceChange) ([]collection.Operation, error) {
	var ops []collection.Operation
	for _, change := range changes {
		id, text := string(change.EntryID), change.Text
		var op collection.Operation
		if raw, game := strings.CutPrefix(id, "game_"); game {
			appID, valid := parseStrictAppID(raw)
			if !valid {
				return nil, workspace.ErrObjectRef
			}
			op.AppID = appID
			switch {
			case change.Op == wire.WorkspaceChangeKindAddEntry:
				op.Kind, op.Reason = collection.Add, text
			case text == "shortlisted" || text == "candidate":
				op.Kind, op.State = collection.Move, collection.State(text)
			case strings.HasPrefix(text, "reject: "):
				op.Kind, op.Reason = collection.Reject, strings.TrimPrefix(text, "reject: ")
			case strings.HasPrefix(text, "reason: "):
				op.Kind, op.Reason = collection.SetReason, strings.TrimPrefix(text, "reason: ")
			default:
				return nil, workspace.ErrScope
			}
		} else if change.Op == wire.WorkspaceChangeKindUpdateEntry {
			rule, remove := strings.CutPrefix(id, "remove_")
			if rule != "like" && rule != "avoid" {
				return nil, workspace.ErrScope
			}
			op.Kind, op.Change = collection.UpdatePreferences, collection.RuleChange{Rule: collection.Rule(rule), Tag: text, Remove: remove}
		}
		if !collaborativeOperation(op) {
			return nil, workspace.ErrScope
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func reviseVisibleGuide(book guide.Guide, request wire.WorkspaceApplyRequest, now time.Time) (guide.Guide, string, error) {
	view := book.Project()
	var patch guide.Patch
	var impact []string
	for _, change := range request.Operations {
		key := string(change.EntryID)
		chapter := slices.IndexFunc(view.Chapters, func(item guide.Chapter) bool { return guideEntryKey("chapter", item.ID) == key })
		entry := slices.IndexFunc(view.Entries, func(item guide.Entry) bool { return guideEntryKey("wiki", item.ID) == key })
		switch {
		case change.Op == wire.WorkspaceChangeKindAddEntry:
			kind, id, _ := strings.Cut(key, "_")
			title, body, ok := strings.Cut(change.Text, "\n")
			if chapter >= 0 || entry >= 0 || !ok || !workspace.ObjectID(id).Valid() || strings.TrimSpace(body) == "" {
				return guide.Guide{}, "", errors.New("expected a new chapter or Wiki ID, title and body")
			}
			switch kind {
			case "chapter":
				patch.Chapters = append(patch.Chapters, guide.Chapter{ID: id, Stage: view.CurrentStage, Title: title, Body: body})
			case "wiki":
				patch.Entries = append(patch.Entries, guide.Entry{ID: id, Stage: view.CurrentStage, Kind: guide.General, Title: title, Body: body})
			default:
				return guide.Guide{}, "", workspace.ErrScope
			}
			impact = append(impact, fmt.Sprintf("add %s %q", kind, title))
		case chapter >= 0:
			item := view.Chapters[chapter]
			item.Body = change.Text
			patch.Chapters = append(patch.Chapters, item)
			impact = append(impact, fmt.Sprintf("revise chapter %q", item.Title))
		case entry >= 0:
			item := view.Entries[entry]
			item.Body = change.Text
			patch.Entries = append(patch.Entries, item)
			impact = append(impact, fmt.Sprintf("revise Wiki %q", item.Title))
		default:
			return guide.Guide{}, "", workspace.ErrScope
		}
	}
	updated, err := book.ApplyVisible(workspace.Revision(request.BaseRevision), patch, now)
	return updated, strings.Join(impact, "; "), err
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type collectionTools struct {
	store      *collectionStore
	data       *steamData
	target     workspace.ObjectRef
	binding    workspace.ContextRef
	sources    collectionSources
	writable   bool
	language   string
	capacities map[uint32]verifiedCapacity
}

func (tools collectionTools) authorize(ctx context.Context, write bool) (workspace.Scope, string, error) {
	if write && !tools.writable {
		return workspace.Scope{}, "", workspace.ErrScope
	}
	caller, account, err := tools.data.collectionCaller(ctx, write)
	if err != nil {
		return workspace.Scope{}, "", err
	}
	if err := checkCollection(caller, tools.target); err != nil {
		return workspace.Scope{}, "", err
	}
	if _, err := tools.binding.Resolve(caller, tools.target, tools.data.wishlistNow()); err != nil {
		return workspace.Scope{}, "", err
	}
	return caller, account, nil
}

type collectionReadItem struct {
	AppID           uint32           `json:"appid"`
	State           collection.State `json:"state"`
	Reason          string           `json:"reason,omitempty"`
	RejectionReason string           `json:"rejection_reason,omitempty"`
	Locked          bool             `json:"locked,omitempty"`
}

type collectionReadResult struct {
	collectionHeader
	Preferences     collection.Preferences   `json:"effective_preferences"`
	ProfileRevision workspace.Revision       `json:"profile_revision"`
	Counts          map[collection.State]int `json:"counts"`
	Total           int                      `json:"total"`
	NextOffset      int                      `json:"next_offset,omitempty"`
	Items           []collectionReadItem     `json:"items,omitempty"`
}

func (tools collectionTools) effective(caller workspace.Scope, list collection.Collection, session collection.SessionConstraints) (collection.Preferences, workspace.Revision, error) {
	for _, tags := range [][]string{session.Likes, session.Avoid, session.HardExcludes} {
		if len(tags) > 32 {
			return collection.Preferences{}, 0, errors.New("too many session tags")
		}
		for _, tag := range tags {
			if strings.TrimSpace(tag) == "" || utf8.RuneCountInString(tag) > 48 {
				return collection.Preferences{}, 0, errors.New("invalid session tag")
			}
		}
	}
	global, revision, err := tools.store.preferences(caller, tools.target)
	if err != nil {
		return collection.Preferences{}, 0, err
	}
	return collection.Resolve(global, list.Preferences, session), revision, nil
}

func (tools collectionTools) Read(ctx context.Context, raw json.RawMessage) (collectionReadResult, error) {
	var args struct {
		listArgs
		Items   bool                          `json:"items"`
		State   collection.State              `json:"state"`
		Query   string                        `json:"query"`
		Session collection.SessionConstraints `json:"session"`
	}
	if !decodeArgs(raw, &args) || !args.valid() || utf8.RuneCountInString(args.Query) > 100 {
		return collectionReadResult{}, errors.New("invalid collection read")
	}
	caller, _, err := tools.authorize(ctx, false)
	if err != nil {
		return collectionReadResult{}, err
	}
	list, err := tools.store.read(caller, tools.target)
	if err != nil {
		return collectionReadResult{}, err
	}
	prefs, revision, err := tools.effective(caller, list, args.Session)
	if err != nil {
		return collectionReadResult{}, err
	}
	result := collectionReadResult{collectionHeader: headerFor(list), Preferences: prefs, ProfileRevision: revision, Counts: make(map[collection.State]int)}
	query := strings.ToLower(strings.TrimSpace(args.Query))
	for _, item := range list.Items {
		result.Counts[item.State]++
		if args.State != "" && args.State != item.State {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(appIDText(item.AppID)+" "+item.Reason+" "+item.RejectionReason), query) {
			continue
		}
		result.Total++
		if args.Items && result.Total > args.Offset && len(result.Items) < args.limit() {
			result.Items = append(result.Items, collectionReadItem{AppID: item.AppID, State: item.State, Reason: item.Reason, RejectionReason: item.RejectionReason, Locked: item.Locked})
		}
	}
	if end := args.Offset + len(result.Items); args.Items && end < result.Total {
		result.NextOffset = end
	}
	return result, nil
}

type collectionQueryResult struct {
	Revision   workspace.Revision    `json:"revision"`
	Candidates []candidateEvaluation `json:"candidates,omitempty"`
	Coverage   *collectionCoverage   `json:"coverage,omitempty"`
	Proposal   string                `json:"pending_user_confirmation,omitempty"`
}

func (tools collectionTools) Query(ctx context.Context, raw json.RawMessage) (collectionQueryResult, error) {
	var args struct {
		listArgs
		Kind     string                        `json:"kind"`
		AppIDs   []uint32                      `json:"appids"`
		Session  collection.SessionConstraints `json:"session"`
		Rule     collection.RuleChange         `json:"change"`
		Currency string                        `json:"currency"`
		Watch    *bool                         `json:"watch"`
	}
	if !decodeArgs(raw, &args) || !args.valid() || len(args.AppIDs) > defaultToolLimit {
		return collectionQueryResult{}, errors.New("invalid collection query")
	}
	caller, account, err := tools.authorize(ctx, false)
	if err != nil {
		return collectionQueryResult{}, err
	}
	if args.Kind == "coop" && (!tools.sources.Friends || !tools.data.config.FriendsRadarEnabled) {
		return collectionQueryResult{}, workspace.ErrScope
	}
	list, err := tools.store.read(caller, tools.target)
	if err != nil {
		return collectionQueryResult{}, err
	}
	for index, id := range args.AppIDs {
		if _, ok := list.Item(id); !ok || slices.Contains(args.AppIDs[:index], id) {
			return collectionQueryResult{}, errors.New("expected distinct collection items")
		}
	}
	result := collectionQueryResult{Revision: list.Revision}
	language := storePageLanguage(tools.language)
	switch args.Kind {
	case "evaluate":
		if len(args.AppIDs) == 0 {
			return collectionQueryResult{}, errors.New("select candidates to evaluate")
		}
		prefs, _, err := tools.effective(caller, list, args.Session)
		if err != nil {
			return collectionQueryResult{}, err
		}
		result.Candidates, _, err = tools.data.collectionCandidates(account, language, list, args.AppIDs, prefs, tools.sources)
		if err != nil {
			return collectionQueryResult{}, err
		}
	case "coop":
		result.Coverage, err = tools.data.collectionGroup(ctx, account, list, args.AppIDs, args.listArgs, language, tools.capacities)
		if err != nil {
			return collectionQueryResult{}, err
		}
	case "profile.propose_change":
		if !slices.Contains([]collection.Rule{collection.Like, collection.Avoid, collection.Exclude}, args.Rule.Rule) || strings.TrimSpace(args.Rule.Tag) == "" || utf8.RuneCountInString(args.Rule.Tag) > 48 {
			return collectionQueryResult{}, errors.New("invalid profile proposal")
		}
		verb := "Add"
		if args.Rule.Remove {
			verb = "Remove"
		}
		result.Proposal = fmt.Sprintf("%s global %s rule %q? No preference has been changed.", verb, args.Rule.Rule, args.Rule.Tag)
	case "watch.propose_change":
		if !tools.sources.Prices || len(args.AppIDs) != 1 || args.Watch == nil || *args.Watch && !market.ValidCurrency(args.Currency) {
			return collectionQueryResult{}, errors.New("invalid price watch proposal")
		}
		result.Proposal = fmt.Sprintf("Stop watching AppID %d? The saved target will remain.", args.AppIDs[0])
		if *args.Watch {
			result.Proposal = fmt.Sprintf("Watch AppID %d locally in %s? No target or notification settings will change.", args.AppIDs[0], args.Currency)
		}
	default:
		return collectionQueryResult{}, errors.New("unknown collection query")
	}
	return result, nil
}

type collectionApproval struct {
	Summary string `json:"summary"`
	target  workspace.ObjectRef
	binding workspace.ContextRef
	edit    workspace.Edit[[]collection.Operation]
}

func collaborativeOperation(op collection.Operation) bool {
	if op.Name != "" || op.Scenario != "" || op.Players != 0 || op.Members != nil || op.Budget != (collection.Budget{}) {
		return false
	}
	if op.Kind == collection.UpdatePreferences {
		return op.AppID == 0 && op.Reason == "" && op.State == "" && op.Change.Rule != collection.Exclude
	}
	if op.Change != (collection.RuleChange{}) {
		return false
	}
	switch op.Kind {
	case collection.Add, collection.SetReason, collection.Reject:
		return op.State == ""
	case collection.Move:
		return op.Reason == ""
	default:
		return false
	}
}

func (tools collectionTools) Describe(ctx context.Context, raw json.RawMessage) (collectionApproval, error) {
	var args struct {
		BaseRevision workspace.Revision     `json:"base_revision"`
		RequestID    string                 `json:"request_id"`
		Operations   []collection.Operation `json:"operations"`
	}
	if !decodeArgs(raw, &args) || args.BaseRevision == 0 || !workspace.ObjectID(args.RequestID).Valid() {
		return collectionApproval{}, errors.New("expected base_revision, request_id and incremental operations")
	}
	caller, _, err := tools.authorize(ctx, true)
	if err != nil {
		return collectionApproval{}, err
	}
	list, err := tools.store.read(caller, tools.target)
	if err != nil {
		return collectionApproval{}, err
	}
	if err := workspace.CheckRevision(list.Revision, args.BaseRevision); err != nil {
		return collectionApproval{}, err
	}
	for _, op := range args.Operations {
		if !collaborativeOperation(op) {
			return collectionApproval{}, errors.New("operation not available to collaborators")
		}
	}
	_, change, err := collection.Apply(list, args.Operations, collection.Authority{}, tools.data.wishlistNow())
	if err != nil {
		return collectionApproval{}, err
	}
	description := fmt.Sprintf("%q (revision %d): %s.", list.Name, list.Revision, change.Summary)
	for _, op := range args.Operations {
		if op.Kind == collection.SetReason || op.Reason != "" {
			description += fmt.Sprintf(" AppID %d reason: %q.", op.AppID, op.Reason)
		}
	}
	return collectionApproval{Summary: description + " Personal notes and global rules are unchanged.", target: tools.target, binding: tools.binding,
		edit: workspace.Edit[[]collection.Operation]{ExpectedRevision: args.BaseRevision, RequestID: args.RequestID, Operation: args.Operations}}, nil
}

func (tools collectionTools) Apply(ctx context.Context, approval collectionApproval) (workspace.ChangeSummary, bool, error) {
	caller, _, err := tools.authorize(ctx, true)
	if err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	if approval.target != tools.target || approval.binding != tools.binding {
		return workspace.ChangeSummary{}, false, workspace.ErrContextRef
	}
	return tools.store.apply(caller, tools.target, approval.edit, collection.Authority{})
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func boundCollection(t *testing.T) collectionTools {
	t.Helper()
	store := newCollectionStore("")
	data := newFakeSteam(t, time.Second).data("", fixtureID, "US", time.Now)
	caller, target := collectionRef(t, fixtureID, "friday")
	createCollection(t, store, target, collection.Operation{Kind: collection.SetTeam, Players: 3, Members: []string{fixtureID2}}, collection.Operation{Kind: collection.Add, AppID: 42, Reason: "quick"}, collection.Operation{Kind: collection.Add, AppID: 43})
	personal := workspace.Edit[collection.PersonalEdit]{RequestID: "note", ExpectedRevision: 1, Operation: collection.PersonalEdit{AppID: 42, Note: new("personal secret")}}
	if _, _, err := store.annotate(caller, target, personal); err != nil {
		t.Fatal(err)
	}
	rule := workspace.Edit[collection.RuleChange]{RequestID: "global", Operation: collection.RuleChange{Rule: collection.Exclude, Tag: "horror"}}
	if _, _, err := store.applyGlobal(caller, target, rule, collectionOwner); err != nil {
		t.Fatal(err)
	}
	binding, err := workspace.NewContextRef(target, "items", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return collectionTools{store: store, data: data, target: target, binding: binding, writable: true, language: "english"}
}

func assertCollectionPrivacy(t *testing.T, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{fixtureID, fixtureID2, "user_note", "secret", "members"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("private field %q in %s", private, raw)
		}
	}
}

func TestCollectionToolsReadAndQuery(t *testing.T) {
	tools := boundCollection(t)
	ctx := t.Context()
	summary, err := tools.Read(ctx, nil)
	if err != nil || summary.Revision != 2 || summary.Total != 2 || len(summary.Items) != 0 || summary.Counts[collection.Candidate] != 2 {
		t.Fatal(summary, err)
	}
	assertCollectionPrivacy(t, summary)
	page, err := tools.Read(ctx, json.RawMessage(`{"items":true,"limit":1,"state":"candidate","session":{"hard_excludes":["pvp"]}}`))
	if err != nil || page.NextOffset != 1 || len(page.Items) != 1 || len(page.Preferences.HardExcludes) != 2 {
		t.Fatal(page, err)
	}
	assertCollectionPrivacy(t, page)
	filtered, err := tools.Read(ctx, json.RawMessage(`{"items":true,"query":"quick"}`))
	if err != nil || filtered.Total != 1 || filtered.Items[0].AppID != 42 || len(filtered.Preferences.HardExcludes) != 1 {
		t.Fatal(filtered, err)
	}
	if _, err := tools.Read(ctx, json.RawMessage(`{"items":true,"limit":500}`)); err == nil {
		t.Fatal("unbounded page")
	}
	data := tools.data
	data.library.Read(ctx, fixtureID, libraryTTL, false, func(context.Context) (*gameList, problem) {
		return &gameList{Games: []game{{AppID: 42, PlaytimeForever: 99}}}, ""
	})
	if err := data.backlog.Set(fixtureID, 42, BacklogEntry{Rating: 4, Tags: []string{"horror"}, Note: "secret"}); err != nil {
		t.Fatal(err)
	}
	data.publicStore.details.Read(ctx, "US/english/42", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 42, Price: &storePrice{Currency: "USD", Final: 350}}, ""
	})
	if err := data.stores.targets.Set(fixtureID, WishlistTarget{AppID: 42, Currency: "USD", MaxUnits: 400, Watched: true, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	request := json.RawMessage(`{"kind":"evaluate","appids":[42,43]}`)
	limited, err := tools.Query(ctx, request)
	if err != nil || limited.Candidates[0].Ownership != unknownEvidence || limited.Candidates[0].Rating != 0 || limited.Candidates[0].Offer != nil {
		t.Fatal(limited, err)
	}
	tools.sources = collectionSources{Library: true, Prices: true}
	result, err := tools.Query(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	game := result.Candidates[0]
	if !game.Excluded || game.Ownership != confirmedEvidence || game.Rating != 4 || game.PlaytimeMinutes != 99 || !game.Offer.TargetMet || !game.Offer.Watched || result.Candidates[1].Ownership != rejectedEvidence {
		t.Fatal(result)
	}
	assertCollectionPrivacy(t, result)
	for _, raw := range []string{`{"kind":"coop"}`, `{"kind":"evaluate","appids":[99]}`, `{"kind":"evaluate","appids":[42,42]}`, `{"kind":"evaluate","appids":[42],"account":"other"}`} {
		if _, err := tools.Query(ctx, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestCollectionToolsApprovalAndReplay(t *testing.T) {
	tools := boundCollection(t)
	ctx := t.Context()
	raw := json.RawMessage(`{"base_revision":2,"request_id":"edit1","operations":[{"op":"set_reason","appid":42,"reason":"short sessions"},{"op":"reject","appid":43,"reason":"too long"},{"op":"update_preferences","change":{"rule":"like","tag":"coop"}}]}`)
	approval, err := tools.Describe(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Friday", "42", "short sessions", "43", "too long", "coop"} {
		if !strings.Contains(approval.Summary, want) {
			t.Fatal(approval.Summary)
		}
	}
	assertCollectionPrivacy(t, approval)
	before, err := tools.Read(ctx, nil)
	if err != nil || before.Revision != 2 {
		t.Fatal(before, err)
	}
	for _, allowed := range []bool{false, true} {
		tools.writable = allowed
		result, changed, err := tools.Apply(ctx, approval)
		if !allowed {
			if err == nil || changed {
				t.Fatal("wrote after permission revoked")
			}
		} else if err != nil || !changed || result.Revision != 3 {
			t.Fatal(result, err)
		}
	}
	if result, changed, err := tools.Apply(ctx, approval); err != nil || changed || result.Revision != 3 {
		t.Fatal(result, err)
	}
	if _, err := tools.Describe(ctx, raw); err == nil {
		t.Fatal("approved stale edit")
	}
	current, err := tools.store.read(tools.target.Scope(), tools.target)
	if err != nil || current.Items[0].UserNote != "personal secret" || current.Items[0].Reason != "short sessions" || current.Items[1].State != collection.Rejected || len(current.Preferences.Likes) != 1 {
		t.Fatal(current, err)
	}
	for _, op := range []string{
		`{"op":"replace","items":[]}`, `{"op":"set_reason","appid":42,"user_note":"changed"}`, `{"op":"set_team","members":[]}`, `{"op":"archive"}`,
		`{"op":"restore","appid":43}`, `{"op":"add","appid":43}`, `{"op":"update_preferences","change":{"rule":"exclude","tag":"horror","remove":true}}`, `{"op":"update_preferences","confirmed":true,"change":{"rule":"exclude","tag":"fps"}}`,
	} {
		if _, err := tools.Describe(ctx, json.RawMessage(`{"base_revision":3,"request_id":"invalid","operations":[`+op+`]}`)); err == nil {
			t.Errorf("accepted %s", op)
		}
	}
	tools.data = newFakeSteam(t, time.Second).data("", fixtureID2, "US", time.Now)
	if _, _, err := tools.Apply(ctx, approval); !errors.Is(err, workspace.ErrScope) {
		t.Fatal(err)
	}
	if _, err := tools.Read(ctx, nil); !errors.Is(err, workspace.ErrScope) {
		t.Fatal(err)
	}
	if _, err := tools.Query(ctx, json.RawMessage(`{"kind":"evaluate","appids":[42]}`)); !errors.Is(err, workspace.ErrScope) {
		t.Fatal(err)
	}
}

func TestCollectionToolsProposalsAreNotWrites(t *testing.T) {
	tools := boundCollection(t)
	tools.sources.Prices = true
	ctx := t.Context()
	for _, request := range []string{
		`{"kind":"profile.propose_change","change":{"rule":"exclude","tag":"horror","remove":true}}`,
		`{"kind":"watch.propose_change","appids":[42],"watch":true,"currency":"USD"}`,
	} {
		result, err := tools.Query(ctx, json.RawMessage(request))
		if err != nil || result.Proposal == "" {
			t.Fatal(result, err)
		}
	}
	if targets, err := tools.data.stores.targets.List(fixtureID); err != nil || len(targets) != 0 {
		t.Fatal(targets, err)
	}
	summary, err := tools.Read(ctx, nil)
	if err != nil || summary.ProfileRevision != 1 || len(summary.Preferences.HardExcludes) != 1 || summary.Revision != 2 {
		t.Fatal(summary, err)
	}
	for _, raw := range []string{
		`{"base_revision":2,"operations":[{"op":"add","appid":98}]}`,
		`{"request_id":"no_base","operations":[{"op":"add","appid":98}]}`,
		`{"base_revision":2,"request_id":"wrong_fields","operations":[{"op":"move","appid":42,"state":"shortlisted","reason":"not applied"}]}`,
		`{"base_revision":2,"request_id":"private","operations":[{"op":"update_preferences","change":{"rule":"exclude","tag":"grind"}}]}`,
	} {
		if _, err := tools.Describe(ctx, json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestCollectionWatchCurrencyDoesNotFollowLegacyRule(t *testing.T) {
	tools := boundCollection(t)
	tools.sources.Prices = true
	tools.data.config.WishlistTargetPrices = "42:USD:500"
	tools.data.config.InboxEventsEnabled = true
	if err := tools.store.setWatch(t.Context(), tools.data, tools.target, 42, "EUR", true); err != nil {
		t.Fatal(err)
	}
	tools.data.publicStore.details.Read(t.Context(), "US/english/42", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 42, Price: &storePrice{Currency: "USD", Final: 350}}, ""
	})
	result, err := tools.Query(t.Context(), json.RawMessage(`{"kind":"evaluate","appids":[42]}`))
	if err != nil {
		t.Fatal(err)
	}
	offer := result.Candidates[0].Offer
	if !offer.Watched || !offer.CurrencyMismatch || offer.Monitored || !offer.TargetMet {
		t.Fatal(offer)
	}
}

func TestCollectionApprovalBoundToObjectAndVersion(t *testing.T) {
	tools := boundCollection(t)
	ctx := t.Context()
	request := json.RawMessage(`{"base_revision":2,"request_id":"ahead","operations":[{"op":"add","appid":44}]}`)
	approval, err := tools.Describe(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	other := tools
	_, other.target = collectionRef(t, fixtureID, "another")
	if _, _, err := other.Apply(ctx, approval); err == nil {
		t.Fatal("cross-object write")
	}
	other = tools
	other.binding = workspace.ContextRef{}
	if _, err := other.Read(ctx, nil); err == nil {
		t.Fatal("unbound read")
	}
	if _, _, err := other.Apply(ctx, approval); err == nil {
		t.Fatal("unbound write")
	}
	edit := workspace.Edit[collection.PersonalEdit]{ExpectedRevision: 2, RequestID: "lock", Operation: collection.PersonalEdit{AppID: 42, Locked: new(true)}}
	if _, _, err := tools.store.annotate(tools.target.Scope(), tools.target, edit); err != nil {
		t.Fatal(err)
	}
	var conflict *workspace.ErrRevisionConflict
	if _, _, err := tools.Apply(ctx, approval); !errors.As(err, &conflict) {
		t.Fatal(err)
	}
}

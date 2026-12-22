package collection

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

var (
	now  = time.Unix(1800000000, 0).UTC()
	user = Authority{User: true, Confirmed: true}
)

func change(t *testing.T, current Collection, authority Authority, ops ...Operation) Collection {
	t.Helper()
	next, summary, err := Apply(current, ops, authority, now)
	if err != nil || summary.Summary == "" || summary.Revision != current.Revision+1 || next.Revision != summary.Revision {
		t.Fatalf("apply: %+v, %v", summary, err)
	}
	return next
}

func TestLifecycle(t *testing.T) {
	team := []string{"friend1", "friend2"}
	current := change(t, Collection{ID: "friday"}, user, Operation{Kind: Create, Name: "Friday", Scenario: Coop, Players: 3, Members: team}, Operation{Kind: Add, AppID: 42, Reason: "quick rounds"})
	team[0] = "other"
	if current.Members[0] != "friend1" || current.Items[0].State != Candidate {
		t.Fatal(current)
	}
	for _, op := range []Operation{
		{Kind: Add, AppID: 42}, {Kind: Move, AppID: 42, State: Rejected}, {Kind: Move, AppID: 42, State: "oops"},
		{Kind: Reject, AppID: 42}, {Kind: Restore, AppID: 42}, {Kind: Add}, {Kind: SetReason, AppID: 88, Reason: "none"},
	} {
		if _, _, err := Apply(current, []Operation{op}, user, now); err == nil {
			t.Errorf("accepted %+v", op)
		}
	}
	short := change(t, current, Authority{}, Operation{Kind: Move, AppID: 42, State: Shortlisted})
	played := change(t, short, user, Operation{Kind: Move, AppID: 42, State: Played})
	rejected := change(t, played, user, Operation{Kind: Reject, AppID: 42, Reason: "grindy"})
	if current.Items[0].State != Candidate || short.Items[0].State != Shortlisted || played.Items[0].State != Played || rejected.Items[0].RejectionReason != "grindy" {
		t.Fatal("previous snapshots changed or decision lost")
	}
	for _, op := range []Operation{{Kind: Add, AppID: 42}, {Kind: Move, AppID: 42, State: Candidate}, {Kind: Restore, AppID: 42}, {Kind: SetReason, AppID: 42, Reason: "play it"}} {
		if _, _, err := Apply(rejected, []Operation{op}, Authority{Confirmed: true}, now); err == nil {
			t.Errorf("silently resurrected: %+v", op)
		}
	}
	restored := change(t, rejected, user, Operation{Kind: Restore, AppID: 42})
	if restored.Items[0].State != Candidate || restored.Items[0].RejectionReason != "" {
		t.Fatal(restored)
	}
	archived := change(t, restored, user, Operation{Kind: Archive})
	if _, _, err := Apply(archived, []Operation{{Kind: Add, AppID: 2}}, user, now); err == nil {
		t.Fatal("edited archive")
	}
	if reopened := change(t, archived, user, Operation{Kind: Unarchive}); reopened.Archived || reopened.ID != "friday" {
		t.Fatal(reopened)
	}
}

func TestAtomicBoundedEditsAndPrivateFields(t *testing.T) {
	current := change(t, Collection{ID: "solo"}, user, Operation{Kind: Create, Name: "Solo", Scenario: Solo, Players: 1}, Operation{Kind: Add, AppID: 1})
	current, _, err := Annotate(current, PersonalEdit{AppID: 1, Note: new("private")}, now)
	if err != nil {
		t.Fatal(err)
	}
	updated := change(t, current, Authority{}, Operation{Kind: SetReason, AppID: 1, Reason: "new"})
	if updated.Items[0].UserNote != "private" || current.Items[0].Reason != "" {
		t.Fatal(updated)
	}
	current, _, err = Annotate(current, PersonalEdit{AppID: 1, Locked: new(true)}, now)
	if err != nil || current.Items[0].UserNote != "private" {
		t.Fatal("lost note on lock")
	}
	if _, _, err := Apply(current, []Operation{{Kind: Add, AppID: 2}, {Kind: Reject, AppID: 1, Reason: "no"}}, Authority{}, now); err == nil || len(current.Items) != 1 {
		t.Fatal("locked item changed or partial batch committed")
	}
	for len(current.Items) < MaxItems {
		current.Items = append(current.Items, CandidateItem{AppID: uint32(len(current.Items) + 1), State: Candidate})
	}
	if _, _, err := Apply(current, []Operation{{Kind: Add, AppID: 9999}}, user, now); err == nil {
		t.Fatal("unbounded items")
	}
}

func TestLayeredPreferences(t *testing.T) {
	hard := RuleChange{Rule: Exclude, Tag: "Horror"}
	global, _, err := ApplyGlobal(GlobalPreferences{}, hard, user)
	if err != nil {
		t.Fatal(err)
	}
	global.Likes = []string{"coop", "strategy"}
	for _, actor := range []Authority{{}, {Confirmed: true}, {User: true}} {
		if _, _, err := ApplyGlobal(global, RuleChange{Rule: Exclude, Tag: "horror", Remove: true}, actor); !errors.Is(err, ErrConfirmation) {
			t.Fatalf("removed without explicit confirmation: %v", err)
		}
		if _, _, err := ApplyGlobal(global, RuleChange{Rule: Exclude, Tag: "grind"}, actor); !errors.Is(err, ErrConfirmation) {
			t.Fatalf("inferred exclusion persisted: %v", err)
		}
	}
	current := change(t, Collection{ID: workspace.ObjectID("deck")}, user, Operation{Kind: Create, Name: "Deck", Scenario: Deck, Players: 1}, Operation{Kind: UpdatePreferences, Change: RuleChange{Rule: Exclude, Tag: "pvp"}})
	if _, _, err := Apply(current, []Operation{{Kind: UpdatePreferences, Change: RuleChange{Rule: Exclude, Tag: "PvP", Remove: true}}}, Authority{}, now); !errors.Is(err, ErrConfirmation) {
		t.Fatal(err)
	}
	next := change(t, current, Authority{}, Operation{Kind: UpdatePreferences, Change: RuleChange{Rule: Avoid, Tag: "strategy"}})
	effective := Resolve(global, next.Preferences, SessionConstraints{Likes: []string{"horror"}, HardExcludes: []string{"grind"}})
	if !reflect.DeepEqual(effective.HardExcludes, []string{"horror", "pvp", "grind"}) || !slices.Contains(effective.Avoid, "strategy") || !slices.Equal(effective.Likes, []string{"coop"}) {
		t.Fatalf("bad precedence: %+v", effective)
	}
	if len(current.Preferences.Avoid) != 0 || len(next.Preferences.HardExcludes) != 1 || len(global.HardExcludes) != 1 {
		t.Fatal("mutated stored layers")
	}
	cleared, _, err := ApplyGlobal(global, RuleChange{Rule: Exclude, Tag: "HORROR", Remove: true}, user)
	if err != nil || len(cleared.HardExcludes) != 0 || len(global.HardExcludes) != 1 {
		t.Fatal(err)
	}
}

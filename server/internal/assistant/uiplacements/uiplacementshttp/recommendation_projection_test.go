package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var publicScopes = []assistantwire.UIPlacementScope{
	"global", "compact", "regular", "web:compact", "web:regular", "ios:compact", "ios:regular",
	"macos:regular", "android:compact", "android:regular", "harmony:compact", "harmony:regular",
}

func projectPublic(t *testing.T, layout assistantwire.UIPlacementLayout, scope assistantwire.UIPlacementScope) []assistantwire.UIPlacementBucket {
	t.Helper()
	layout.Owner = assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}
	layout.Revision = "accepted"
	view, err := uiplacementsadapt.Project(uiplacementsadapt.Record{Stored: encode(t, layout)}, publicRecommendation(), scope)
	if err != nil {
		t.Fatalf("%s: %v", scope, err)
	}
	return view
}

func TestPublicRecommendationProjections(t *testing.T) {
	rec := publicRecommendation()
	var snapshot strings.Builder
	fmt.Fprintln(&snapshot, "recommendation", rec.Digest)
	for _, scope := range publicScopes {
		view := projectPublic(t, assistantwire.UIPlacementLayout{Baseline: rec.Baseline}, scope)
		fmt.Fprintf(&snapshot, "%s %x\n", scope, sha256.Sum256(encode(t, view)))
		host, _, device := strings.Cut(scope.String(), ":")
		if !device {
			continue
		}
		for _, bucket := range view {
			var entries []string
			for _, entry := range bucket.Entries {
				if slices.Contains(entry.Binding.Hosts, host) {
					entries = append(entries, entry.ID.String()+"="+string(entry.Visibility))
				}
			}
			if len(entries) > 0 {
				fmt.Fprintln(&snapshot, scope, bucket.RegionID, strings.Join(entries, " "))
			}
		}
	}
	const path = "testdata/public_projections.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(snapshot.String()), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.String() != string(want) {
		t.Fatalf("public recommendation or projection changed (digest %s); review the diff with UPDATE_GOLDEN=1", rec.Digest)
	}
}

func TestChatWidthIsOptInOnRegularWebOnly(t *testing.T) {
	target := assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: "core/conversation.chat-width"}
	check := func(state assistantwire.UIPlacementState, visibility assistantwire.UIPlacementVisibility) {
		t.Helper()
		for _, scope := range publicScopes {
			var want assistantwire.UIPlacementEntry
			if scope == target.Scope && visibility != "" {
				want = web(target.ID, visibility)
			}
			if got := composerEntry(composerBucket(state.Effective, scope, ConversationHeader), target.ID); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got %+v, want %+v", scope, got, want)
			}
		}
	}
	check(composerFixture(t).get(t, presentationPath), hidden)
	client := composerFixture(t, []assistantwire.UIPlacementBucket{}...)
	before := client.get(t, presentationPath)
	check(before, "")
	adopt := assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{{Target: target, Leaf: "binding"}}}
	set := assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: pinned}
	edited := client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK, adopt, set)
	check(client.get(t, presentationPath), pinned)
	set.Visibility = more
	client.patch(t, presentationPath, edited.Revision, http.StatusOK, set)
	check(client.get(t, legacyPath), more)
}

func TestOptionalHeaderUpgradePreservesPinsAndOverflow(t *testing.T) {
	fixture := readComposerBehavior(t).HeaderUpgrade
	scope := fixture.Addition.Scope
	addition := composerBucket(publicRecommendation().Baseline, scope, ConversationHeader)
	if !reflect.DeepEqual(addition, fixture.Addition) {
		t.Fatalf("recommended header addition = %+v, want %+v", addition, fixture.Addition)
	}
	layout := assistantwire.UIPlacementLayout{
		Baseline:  []assistantwire.UIPlacementBucket{fixture.Previous},
		Overrides: []assistantwire.UIPlacementBucket{fixture.Override},
	}
	var expected []assistantwire.UIPlacementEntry
	for _, id := range fixture.Expected.Pinned {
		expected = append(expected, web(id, pinned))
	}
	for _, id := range fixture.Expected.More {
		expected = append(expected, web(id, more))
	}
	check := func() {
		t.Helper()
		bucket := composerBucket(projectPublic(t, layout, scope), scope, ConversationHeader)
		if !reflect.DeepEqual(bucket.Entries, expected) || !reflect.DeepEqual(bucket.Limit, fixture.Previous.Limit) {
			t.Fatalf("header = %+v, want entries %+v and the original limit", bucket, expected)
		}
	}
	check()
	layout.Baseline = append(layout.Baseline, addition)
	for _, id := range fixture.Expected.Hidden {
		expected = append(expected, web(id, hidden))
	}
	check()
}

func TestPublicRecommendationPreservesAcceptedLayouts(t *testing.T) {
	for _, region := range []assistantwire.UIPlacementRegionID{"", "core/composer.actions", "core/composer.status-bar"} {
		name := "unadopted"
		layout := assistantwire.UIPlacementLayout{Baseline: []assistantwire.UIPlacementBucket{}}
		if region != "" {
			name = region.String() + " only"
			for _, bucket := range publicRecommendation().Baseline {
				if bucket.RegionID == region && bucket.Scope == "global" {
					layout.Baseline = append(layout.Baseline, bucket)
				}
			}
			if len(layout.Baseline) != 1 {
				t.Fatalf("expected one global %s bucket", region)
			}
		}
		t.Run(name, func(t *testing.T) {
			for _, scope := range publicScopes {
				view := projectPublic(t, layout, scope)
				want := slices.Clone(layout.Baseline)
				for index := range want {
					want[index].Scope = scope
				}
				if !reflect.DeepEqual(view, want) {
					t.Errorf("%s: got %s, want %s", scope, encode(t, view), encode(t, want))
				}
			}
		})
	}
}

func TestLegacyPublicProjectionKeepsOrderAndScopedOverrides(t *testing.T) {
	const direction, activity = "core/conversation.move-direction", "core/conversation.background-activity"
	legacy := assistantwire.UIPlacementLayout{
		Baseline: []assistantwire.UIPlacementBucket{
			{Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(ConversationTasks, "pinned", "web"),
				hostedPlacement(direction, "pinned", "web"),
				hostedPlacement("core/conversation.retired", "pinned", "web"),
				hostedPlacement(activity, "pinned", "web"),
			}},
			{Scope: "compact", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: "more"}}},
		},
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope: "web:compact", RegionID: ConversationHeader, Order: []assistantwire.UIPlacementID{activity, direction},
			Entries: []assistantwire.UIPlacementEntry{{ID: direction, Visibility: "hidden"}},
		}},
	}
	for _, scope := range publicScopes {
		want := []string{"core/conversation.tasks=pinned", direction + "=pinned", activity + "=pinned"}
		if strings.HasSuffix(scope.String(), "compact") {
			want[0] = "core/conversation.tasks=more"
		}
		if scope == "web:compact" {
			want[1], want[2] = activity+"=pinned", direction+"=hidden"
		}
		view := projectPublic(t, legacy, scope)
		if got := placementsOn(view, scope, ConversationHeader, "web"); len(view) != 1 || !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", scope, got, want)
		}
	}
}

func TestWebActionAdoptionKeepsExistingSlotsAndOtherWidths(t *testing.T) {
	const (
		agents = "core/navigation.sidebar-agents"
		tasks  = "core/tasks.detail-toolbar"
		menu   = "core/message.more"
	)
	client := composerFixture(t,
		assistantwire.UIPlacementBucket{Scope: "global", RegionID: agents, Entries: []assistantwire.UIPlacementEntry{web("core/navigation.sidebar-agents-display", pinned)}},
		assistantwire.UIPlacementBucket{Scope: "global", RegionID: tasks, Entries: []assistantwire.UIPlacementEntry{web("core/tasks.refresh", more)}},
	)
	before := client.get(t, presentationPath)
	targets := []assistantwire.UIPlacementTarget{
		{Scope: "web:compact", RegionID: menu, ID: "core/message.send-to-parent"},
		{Scope: "web:compact", RegionID: agents, ID: "core/navigation.sidebar-agents-archives"},
		{Scope: "web:compact", RegionID: tasks, ID: "core/tasks.add-gate"},
		{Scope: "web:compact", RegionID: tasks, ID: "core/tasks.split"},
	}
	adopt := assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest}
	var edits []assistantwire.UIPlacementOp
	for _, target := range targets {
		adopt.Confirmed = append(adopt.Confirmed, assistantwire.UIPlacementConfirmation{Target: target, Leaf: "binding"})
		edits = append(edits, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: more})
	}
	client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK, append([]assistantwire.UIPlacementOp{adopt}, edits...)...)
	for _, path := range []string{presentationPath, legacyPath} {
		after := client.get(t, path)
		for _, scope := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
			for _, target := range targets {
				if got := composerEntry(composerBucket(before.Effective, scope, target.RegionID), target.ID); got.ID != "" {
					t.Fatalf("recommendation changed the accepted %s layout: %+v", scope, got)
				}
				var want assistantwire.UIPlacementEntry
				if scope == target.Scope {
					want = web(target.ID, more)
				}
				if got := composerEntry(composerBucket(after.Effective, scope, target.RegionID), target.ID); !reflect.DeepEqual(got, want) {
					t.Errorf("%s %s: got %+v, want %+v", path, scope, got, want)
				}
			}
		}
	}
}

func TestAndroidMessageSelectionAdoptionPreservesForwardAndCopy(t *testing.T) {
	// The existing layout puts Forward ahead of Copy. Each new action is adopted separately.
	client := composerFixture(t, assistantwire.UIPlacementBucket{
		Scope: "global", RegionID: messageFooter, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement("core/message.forward", more, "android"),
			hostedPlacement(messageCopy, pinned, "android"),
		},
	})
	existing := []string{"core/message.forward=more", "core/message.copy=pinned"}
	check := func(want []string) {
		t.Helper()
		for _, path := range []string{presentationPath, legacyPath} {
			state := client.get(t, path)
			for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
				expected := existing
				if scope == "android:compact" {
					expected = want
				}
				if got := placementsOn(state.Effective, scope, messageFooter, "android"); !slices.Equal(got, expected) {
					t.Fatalf("%s %s: got %v, want %v", path, scope, got, expected)
				}
			}
		}
	}
	check(existing)
	want := slices.Clone(existing)
	for _, id := range []assistantwire.UIPlacementID{"core/message.select-messages", "core/message.export-image"} {
		before := client.get(t, presentationPath)
		target := assistantwire.UIPlacementTarget{Scope: "android:compact", RegionID: messageFooter, ID: id}
		adopt := assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
			Confirmed: []assistantwire.UIPlacementConfirmation{{Target: target, Leaf: "binding"}}}
		set := assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: more}
		client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK, adopt, set)
		want = append(want, id.String()+"=more")
		check(want)
	}
}

func TestHarmonyMenuAdoptionDoesNotReorderExistingTools(t *testing.T) {
	const composer = "core/composer.actions"
	client := composerFixture(t,
		assistantwire.UIPlacementBucket{Scope: "global", RegionID: messageFooter, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement("core/message.forward", more, "harmony"), hostedPlacement(messageCopy, more, "harmony"),
		}},
		assistantwire.UIPlacementBucket{Scope: "global", RegionID: composer, Entries: []assistantwire.UIPlacementEntry{
			hostedPlacement("core/composer.reference-session", more, "harmony"), hostedPlacement("core/composer.attach-local", more, "harmony"),
		}},
	)
	before := client.get(t, presentationPath)
	ask := assistantwire.UIPlacementTarget{Scope: "harmony:regular", RegionID: messageFooter, ID: "core/message.ask-on-side"}
	inbox := assistantwire.UIPlacementTarget{Scope: "harmony:regular", RegionID: composer, ID: "core/composer.reference-inbox"}
	client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK,
		assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
			Confirmed: []assistantwire.UIPlacementConfirmation{{Target: ask, Leaf: "binding"}, {Target: inbox, Leaf: "binding"}}},
		assistantwire.UIPlacementOp{Op: "set_visibility", Target: &ask, Visibility: more},
		assistantwire.UIPlacementOp{Op: "set_visibility", Target: &inbox, Visibility: hidden},
	)
	for _, path := range []string{presentationPath, legacyPath} {
		after := client.get(t, path)
		for _, scope := range []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"} {
			for _, tc := range []struct {
				region             assistantwire.UIPlacementRegionID
				existing, addition string
			}{
				{messageFooter, "core/message.forward=more core/message.copy=more", "core/message.ask-on-side=more"},
				{composer, "core/composer.reference-session=more core/composer.attach-local=more", "core/composer.reference-inbox=hidden"},
			} {
				want := strings.Fields(tc.existing)
				if got := placementsOn(before.Effective, scope, tc.region, "harmony"); !slices.Equal(got, want) {
					t.Fatalf("recommendation changed the accepted layout: %s %v", scope, got)
				}
				if scope == ask.Scope {
					want = append(want, tc.addition)
				}
				if got := placementsOn(after.Effective, scope, tc.region, "harmony"); !slices.Equal(got, want) {
					t.Errorf("%s %s: got %v, want %v", path, scope, got, want)
				}
			}
		}
	}
}

func TestLeaderTimelineRetiredFromRecommendationButLegacyOverrideTolerated(t *testing.T) {
	const (
		chromeRegion   assistantwire.UIPlacementRegionID = "core/conversation.chrome"
		leaderTimeline assistantwire.UIPlacementID       = "core/conversation.leader-timeline"
	)
	liveNames := []string{
		"core/conversation.nav-rail=pinned",
		"core/conversation.relation-bar=pinned",
		"core/conversation.topics-bar=pinned",
		"core/conversation.pinned-anchor-bar=pinned",
		"core/conversation.goal-bar=pinned",
		"core/conversation.running-status-bar=pinned",
		"core/conversation.queue-strip=pinned",
	}

	// 1. The graduated leader-timeline leaf is no longer in the fresh recommendation on any scope.
	fresh := composerFixture(t).get(t, presentationPath)
	for _, scope := range publicScopes {
		if got := composerEntry(composerBucket(fresh.Effective, scope, chromeRegion), leaderTimeline); got.ID != "" {
			t.Errorf("fresh %s still recommends retired leader-timeline: %+v", scope, got)
		}
	}

	// 2. A historical layout whose frozen baseline JSON still carries the retired leaf is accepted (the
	// GET below succeeds and the document round-trips). The current-domain projection prunes ids the
	// catalog no longer knows, so the seven live chrome slots project unchanged for every web scope;
	// the raw stored document is preserved rather than rewritten on read, so old client data survives.
	legacyEntries := append([]assistantwire.UIPlacementEntry{
		web("core/conversation.nav-rail", pinned),
		web("core/conversation.relation-bar", pinned),
		web("core/conversation.topics-bar", pinned),
		web("core/conversation.pinned-anchor-bar", pinned),
		web("core/conversation.goal-bar", pinned),
		web("core/conversation.running-status-bar", pinned),
		web("core/conversation.queue-strip", pinned),
	}, web(leaderTimeline, pinned))
	client := composerFixture(t)
	client.store.SetRaw(settingKey(client.owner), encode(t, assistantwire.UIPlacementLayout{
		Owner: client.owner, Revision: "first",
		Baseline:  []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: chromeRegion, Entries: legacyEntries}},
		Overrides: []assistantwire.UIPlacementBucket{},
	}))
	before := client.get(t, presentationPath)
	for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
		got := placementsOn(before.Effective, scope, chromeRegion, "web")
		if !slices.Equal(got, liveNames) {
			t.Fatalf("legacy layout %s: got %v, want live-only %v", scope, got, liveNames)
		}
	}
	var raw json.RawMessage
	if found, err := client.store.Setting(context.Background(), settingKey(client.owner), &raw); err != nil || !found {
		t.Fatalf("legacy baseline store read: found=%v err=%v", found, err)
	}
	if !strings.Contains(string(raw), string(leaderTimeline)) {
		t.Fatalf("stored legacy baseline was rewritten/dropped on read: %s", raw)
	}
}

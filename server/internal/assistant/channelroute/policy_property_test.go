package channelroute_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func invalidPoliciesForTest(t *testing.T) (channel.PrivatePolicy, channel.GroupPolicy) {
	t.Helper()
	var bad struct {
		Private channel.PrivatePolicy
		Group   channel.GroupPolicy
	}
	if err := json.Unmarshal([]byte(`{"Private":"bogus_private","Group":"bogus_group"}`), &bad); err != nil {
		t.Fatal(err)
	}
	return bad.Private, bad.Group
}

func TestRoutingFailClosedZeroUnknownCaseAndWhitespace(t *testing.T) {
	t.Run("zero routing always fails closed to channel target", func(t *testing.T) {
		var zero channelroute.Routing
		for _, m := range []channel.Message{
			{ChatKind: channel.ChatKindDirect, ChatID: "dm", TopicID: "t", Thread: "dm:t"},
			{ChatKind: channel.ChatKindGroup, ChatID: "g", TopicID: "t", Thread: "g:t"},
			{ChatKind: channel.ChatKindTopic, ChatID: "g", TopicID: "t", Thread: "g:t"},
			{ChatKind: "", ChatID: "g", TopicID: "t", Thread: "opaque"},
			channelroute.GuestThreadMessage("dm", "root"),
		} {
			if got := zero.Keys(m); got != (channelroute.Keys{}) {
				t.Fatalf("zero Routing.Keys(%+v) = %+v, want zero Keys", m, got)
			}
		}
	})

	t.Run("unknown, uppercase, and whitespace-padded ThreadModes fail closed", func(t *testing.T) {
		view := channel.View{Capabilities: channel.Capabilities{Threads: true}}
		samples := []channel.Message{
			{ChatKind: channel.ChatKindDirect, ChatID: "dm", TopicID: "t", Thread: "dm:t"},
			{ChatKind: channel.ChatKindGroup, ChatID: "g", TopicID: "t", Thread: "g:t"},
			{ChatKind: channel.ChatKindTopic, ChatID: "g", TopicID: "t", Thread: "g:t"},
			channelroute.GuestThreadMessage("dm", "root"),
		}
		for _, mode := range []channel.ThreadMode{
			"unknown_mode",
			"PER_TOPIC",
			"PER_CHAT_AND_TOPIC",
			" per_topic ",
			"\tper_group_and_topic\n",
			"CHANNEL_DEFAULT",
		} {
			r := channelroute.For(view, mode)
			for _, m := range samples {
				if got := r.Keys(m); got != (channelroute.Keys{}) {
					t.Fatalf("mode %q Keys(%+v) = %+v, want zero Keys", mode, m, got)
				}
			}
		}
	})

	t.Run("case-sensitive ChatKind and whitespace-padded known kinds", func(t *testing.T) {
		view := channel.View{Capabilities: channel.Capabilities{Threads: true}}
		r := channelroute.For(view, channel.ThreadModePerChatAndTopic)

		// Uppercase ChatKind is unrecognized and falls back to opaque thread instead of DirectKey/GroupKey.
		for _, kind := range []channel.ChatKind{"DIRECT", "Direct", "GROUP", "Group", "TOPIC", "Topic"} {
			got := r.Keys(channel.Message{ChatKind: kind, ChatID: "c1", Thread: "opaque"})
			if got.Primary() != "opaque" || got.Alias() != "" || got.Topic() != "" {
				t.Fatalf("uppercase kind %q routed to %+v, want opaque fallback", kind, got)
			}
		}

		// Whitespace-padded lowercase kinds normalize identically to trimmed kinds.
		for _, tc := range []struct {
			padded, clean channel.ChatKind
			wantPrimary   string
		}{
			{" direct ", channel.ChatKindDirect, channelroute.DirectKey("c1")},
			{"\tgroup\n", channel.ChatKindGroup, channelroute.GroupKey("c1")},
			{" topic ", channel.ChatKindTopic, channelroute.TopicKey("c1", "t1")},
		} {
			topicID := ""
			if tc.clean == channel.ChatKindTopic {
				topicID = "t1"
			}
			gotPadded := r.Keys(channel.Message{ChatKind: tc.padded, ChatID: " c1 ", TopicID: " " + topicID + " ", Thread: " leg "})
			gotClean := r.Keys(channel.Message{ChatKind: tc.clean, ChatID: "c1", TopicID: topicID, Thread: "leg"})
			if gotPadded != gotClean || gotPadded.Primary() != tc.wantPrimary {
				t.Fatalf("kind %q: padded=%+v clean=%+v wantPrimary=%q", tc.padded, gotPadded, gotClean, tc.wantPrimary)
			}
		}
	})

	t.Run("GuestWindowRoute under active policyConfig", func(t *testing.T) {
		guest := channelroute.GuestThreadMessage("dm_guest", "om_root")
		withThreads := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
		noThreads := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: false}}

		// Under target private policy with active policyConfig (e.g. shared group policy), GuestWindowRoute delegates
		// to legacy empty-mode behavior when Threads is enabled, and fails closed when Threads is disabled.
		rTargetThreads := channelroute.ForSaved(withThreads, channel.ThreadModeChannelDefault, channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), nil)
		got := rTargetThreads.Keys(guest)
		if got.Primary() != channelroute.DirectKey("dm_guest") || got.Alias() != "dm_guest:om_root" || got.DirectChat() != "" {
			t.Fatalf("target+shared GuestWindowRoute (threads=true) = %+v, want DirectKey + legacy alias", got)
		}

		rTargetNoThreads := channelroute.ForSaved(noThreads, channel.ThreadModeChannelDefault, channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), nil)
		if got := rTargetNoThreads.Keys(guest); got != (channelroute.Keys{}) {
			t.Fatalf("target+shared GuestWindowRoute (threads=false) = %+v, want zero Keys", got)
		}

		// Under per_chat private policy with active policyConfig, GuestWindowRoute must not collapse topics into the window.
		rPerChat := channelroute.ForSaved(withThreads, channel.ThreadModeChannelDefault, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), nil)
		gotPerChat := rPerChat.Keys(guest)
		wantTopic := channelroute.TopicKey("dm_guest", "om_root")
		if gotPerChat.Primary() != wantTopic || gotPerChat.Alias() != "dm_guest:om_root" || gotPerChat.Topic() != wantTopic {
			t.Fatalf("per_chat+message GuestWindowRoute = %+v, want structured topic %q", gotPerChat, wantTopic)
		}
	})

	t.Run("hybrid per-group override handles flat group and incomplete topic fallback", func(t *testing.T) {
		view := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
		r := channelroute.ForSaved(
			view,
			channel.ThreadModeChannelDefault,
			channel.PrivatePolicyTarget(),
			channel.GroupPolicyShared(),
			[]channel.GroupOverride{channel.NewGroupOverride("g_hybrid", channel.GroupPolicyHybrid())},
		)
		flat := r.Keys(channel.Message{ChatKind: channel.ChatKindGroup, ChatID: "g_hybrid", Thread: "opaque"})
		if flat.Primary() != channelroute.GroupKey("g_hybrid") || flat.Alias() != "" || flat.Topic() != "" {
			t.Fatalf("hybrid override flat group = %+v, want GroupKey without alias", flat)
		}
		incompleteTopic := r.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g_hybrid", TopicID: "", Thread: "opaque"})
		if incompleteTopic.Primary() != "opaque" || incompleteTopic.Alias() != "" || incompleteTopic.Topic() != "" {
			t.Fatalf("hybrid override incomplete topic = %+v, want opaque fallback", incompleteTopic)
		}
		withTopic := r.Keys(channel.Message{ChatKind: channel.ChatKindGroup, ChatID: "g_hybrid", TopicID: "omt_1", Thread: "opaque"})
		wantTopic := channelroute.TopicKey("g_hybrid", "omt_1")
		if withTopic.Primary() != wantTopic || withTopic.Alias() != "opaque" || withTopic.Topic() != wantTopic {
			t.Fatalf("hybrid override topic message = %+v, want %q + opaque alias", withTopic, wantTopic)
		}
	})
}

func TestParseOverridesValidatePolicyAndInputBounds(t *testing.T) {
	badPrivate, badGroup := invalidPoliciesForTest(t)

	// Exact max entries boundary: 100 succeeds, 101 fails even if all entries are duplicates of one chat.
	hundred := make([]channel.GroupOverride, 100)
	for i := range hundred {
		hundred[i] = channel.NewGroupOverride(fmt.Sprintf("g-%03d", i), channel.GroupPolicyHybrid())
	}
	parsed, err := channelroute.ParseOverrides(hundred)
	if err != nil || len(parsed) != 100 {
		t.Fatalf("100 overrides: len=%d err=%v, want 100 nil", len(parsed), err)
	}
	dups101 := make([]channel.GroupOverride, 101)
	for i := range dups101 {
		dups101[i] = channel.NewGroupOverride("same-group", channel.GroupPolicyTopic())
	}
	if _, err := channelroute.ParseOverrides(dups101); err == nil {
		t.Fatal("101 duplicate overrides must exceed the 100-entry limit")
	}

	// Exact chat_id length boundary: 256 trimmed succeeds (even with surrounding whitespace), 257 fails.
	exact256 := strings.Repeat("a", 256)
	parsed256, err := channelroute.ParseOverrides([]channel.GroupOverride{
		channel.NewGroupOverride("  "+exact256+"  ", channel.GroupPolicyShared()),
	})
	if err != nil || len(parsed256) != 1 || parsed256[0].ChatID() != exact256 {
		t.Fatalf("256-char trimmed chat_id: parsed=%+v err=%v", parsed256, err)
	}
	if _, err := channelroute.ParseOverrides([]channel.GroupOverride{
		channel.NewGroupOverride(strings.Repeat("a", 257), channel.GroupPolicyShared()),
	}); err == nil {
		t.Fatal("257-char chat_id must fail")
	}
	if _, err := channelroute.ParseOverrides([]channel.GroupOverride{
		channel.NewGroupOverride("g1", channel.GroupPolicy{}),
	}); err == nil {
		t.Fatal("zero group_policy in override must fail ParseOverrides")
	}

	// ValidatePolicy checks overrides for empty chat_id, duplicate chat_id, zero policy, and invalid policy.
	for name, overrides := range map[string][]channel.GroupOverride{
		"empty chat_id":  {channel.NewGroupOverride("", channel.GroupPolicyHybrid())},
		"duplicate chat": {channel.NewGroupOverride("g1", channel.GroupPolicyHybrid()), channel.NewGroupOverride("g1", channel.GroupPolicyTopic())},
		"zero policy":    {channel.NewGroupOverride("g1", channel.GroupPolicy{})},
		"invalid policy": {channel.NewGroupOverride("g1", badGroup)},
	} {
		if err := channelroute.ValidatePolicy(channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(), overrides); err == nil {
			t.Errorf("ValidatePolicy(%s) succeeded, want error", name)
		}
	}
	if err := channelroute.ValidatePolicy(channel.PrivatePolicy{}, channel.GroupPolicy{}, nil); err != nil {
		t.Fatalf("zero ValidatePolicy failed: %v", err)
	}

	// ValidatePolicyInput covers all nil / valid / invalid pointer combinations.
	if err := channelroute.ValidatePolicyInput(nil, nil, nil); err != nil {
		t.Fatalf("all-nil ValidatePolicyInput: %v", err)
	}
	validP := channel.PrivatePolicyPerChat()
	validG := channel.GroupPolicyMessage()
	validO := []channel.GroupOverride{channel.NewGroupOverride(" g1 ", channel.GroupPolicyTopic())}
	if err := channelroute.ValidatePolicyInput(&validP, &validG, &validO); err != nil {
		t.Fatalf("valid ValidatePolicyInput: %v", err)
	}
	if err := channelroute.ValidatePolicyInput(&badPrivate, nil, nil); err == nil {
		t.Fatal("invalid private pointer must fail ValidatePolicyInput")
	}
	if err := channelroute.ValidatePolicyInput(nil, &badGroup, nil); err == nil {
		t.Fatal("invalid group pointer must fail ValidatePolicyInput")
	}
	badO := []channel.GroupOverride{channel.NewGroupOverride(" ", channel.GroupPolicyTopic())}
	if err := channelroute.ValidatePolicyInput(nil, nil, &badO); err == nil {
		t.Fatal("invalid overrides pointer must fail ValidatePolicyInput")
	}
}

func TestApplyRoutingUpdateAllBranches(t *testing.T) {
	badPrivate, badGroup := invalidPoliciesForTest(t)
	threadsView := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
	plainView := channel.View{ID: "plain", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: false}}

	t.Run("explicit legacy threadMode clears policy and overrides", func(t *testing.T) {
		mode := channel.ThreadModePerGroupAndTopic
		curOv := []channel.GroupOverride{channel.NewGroupOverride("g1", channel.GroupPolicyShared())}
		gotMode, gotP, gotG, gotOv, err := channelroute.ApplyRoutingUpdate(
			threadsView, &mode, nil, nil, nil,
			channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), curOv,
		)
		if err != nil || gotMode != mode || !gotP.IsZero() || !gotG.IsZero() || gotOv != nil {
			t.Fatalf("legacy write = (%q, %q, %q, %v, %v)", gotMode, gotP, gotG, gotOv, err)
		}
	})

	t.Run("all-nil update is a no-op", func(t *testing.T) {
		curOv := []channel.GroupOverride{channel.NewGroupOverride("g1", channel.GroupPolicyShared())}
		gotMode, gotP, gotG, gotOv, err := channelroute.ApplyRoutingUpdate(
			threadsView, nil, nil, nil, nil,
			channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), curOv,
		)
		if err != nil || gotMode != channel.ThreadModePerChatAndTopic || gotP != channel.PrivatePolicyPerChat() ||
			gotG != channel.GroupPolicyMessage() || !reflect.DeepEqual(gotOv, curOv) {
			t.Fatalf("no-op update altered state: (%q, %q, %q, %+v, %v)", gotMode, gotP, gotG, gotOv, err)
		}
	})

	t.Run("clearing existing overrides retains effective policies", func(t *testing.T) {
		empty := []channel.GroupOverride{}
		curOv := []channel.GroupOverride{channel.NewGroupOverride("g1", channel.GroupPolicyShared())}
		gotMode, gotP, gotG, gotOv, err := channelroute.ApplyRoutingUpdate(
			threadsView, nil, nil, nil, &empty,
			channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), curOv,
		)
		if err != nil || gotMode != channel.ThreadModePerTopic || gotP != channel.PrivatePolicyTarget() ||
			gotG != channel.GroupPolicyTopic() || len(gotOv) != 0 {
			t.Fatalf("clear overrides = (%q, %q, %q, %+v, %v)", gotMode, gotP, gotG, gotOv, err)
		}
	})

	t.Run("explicitly clearing both policies and overrides resets to channel_default", func(t *testing.T) {
		zeroP := channel.PrivatePolicy{}
		zeroG := channel.GroupPolicy{}
		empty := []channel.GroupOverride{}
		gotMode, gotP, gotG, gotOv, err := channelroute.ApplyRoutingUpdate(
			threadsView, nil, &zeroP, &zeroG, &empty,
			channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(),
			[]channel.GroupOverride{channel.NewGroupOverride("g1", channel.GroupPolicyTopic())},
		)
		if err != nil || gotMode != channel.ThreadModeChannelDefault || !gotP.IsZero() || !gotG.IsZero() || gotOv != nil {
			t.Fatalf("zero reset = (%q, %q, %q, %+v, %v)", gotMode, gotP, gotG, gotOv, err)
		}
	})

	t.Run("private-only update from empty legacy mode respects Capabilities.Threads", func(t *testing.T) {
		perChat := channel.PrivatePolicyPerChat()
		_, p1, g1, _, err := channelroute.ApplyRoutingUpdate(threadsView, nil, &perChat, nil, nil, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
		if err != nil || p1 != perChat || g1 != channel.GroupPolicyTopic() {
			t.Fatalf("threads=true default group = %q/%q err=%v, want per_chat/topic", p1, g1, err)
		}
		_, p2, g2, _, err := channelroute.ApplyRoutingUpdate(plainView, nil, &perChat, nil, nil, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
		if err != nil || p2 != perChat || g2 != channel.GroupPolicyDefault() {
			t.Fatalf("threads=false default group = %q/%q err=%v, want per_chat/default", p2, g2, err)
		}
	})

	t.Run("invalid inputs return errors", func(t *testing.T) {
		badOv := []channel.GroupOverride{channel.NewGroupOverride("", channel.GroupPolicyTopic())}
		if _, _, _, _, err := channelroute.ApplyRoutingUpdate(threadsView, nil, &badPrivate, nil, nil, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil); err == nil {
			t.Fatal("invalid private must fail")
		}
		if _, _, _, _, err := channelroute.ApplyRoutingUpdate(threadsView, nil, nil, &badGroup, nil, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil); err == nil {
			t.Fatal("invalid group must fail")
		}
		if _, _, _, _, err := channelroute.ApplyRoutingUpdate(threadsView, nil, nil, nil, &badOv, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil); err == nil {
			t.Fatal("invalid overrides must fail")
		}
	})
}

func TestTargetOverrideForCompleteMatrix(t *testing.T) {
	base := channel.View{
		ID:           "chat",
		Source:       channel.SourcePlugin,
		Installed:    true,
		Target:       &channel.Target{Kind: channel.TargetMain},
		Capabilities: channel.Capabilities{Threads: true},
	}
	transportHit := map[string]*channel.TargetOverride{
		"chat": {Mode: channel.TargetOverrideThreads},
	}
	transportEmpty := map[string]*channel.TargetOverride{}

	for _, tc := range []struct {
		name      string
		view      channel.View
		mode      channel.ThreadMode
		private   channel.PrivatePolicy
		group     channel.GroupPolicy
		overrides []channel.GroupOverride
		transport map[string]*channel.TargetOverride
		wantMode  string // "" means nil
	}{
		{"nil target returns nil", channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true}, channel.ThreadModePerTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, ""},
		{"market channel returns nil", channel.View{ID: "chat", Source: channel.SourceMarket, Target: base.Target}, channel.ThreadModePerTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, ""},
		{"policy per_chat+hybrid overrides transport", base, "", channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), nil, transportHit, channel.TargetOverrideChatsAndTopics},
		{"policy per_chat+default overrides transport", base, "", channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault(), nil, transportHit, channel.TargetOverrideChatsAndTopics},
		{"legacy per_topic on plugin", base, channel.ThreadModePerTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, channel.TargetOverrideTopics},
		{"legacy per_chat_and_topic on plugin", base, channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, channel.TargetOverrideChatsAndTopics},
		{"legacy channel_default clears transport hint", base, channel.ThreadModeChannelDefault, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, ""},
		{"empty mode falls back to transport map hit", base, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportHit, channel.TargetOverrideThreads},
		{"empty mode with empty non-nil transport clears legacy threads hint", base, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transportEmpty, ""},
		{"empty mode with nil transport falls back to Capabilities.Threads", base, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, nil, channel.TargetOverrideThreads},
		{"empty mode with nil transport and no threads returns nil", channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Target: base.Target}, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, nil, ""},
		{"uninstalled plugin ignores legacy mode and nil transport fallback", channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: false, Target: base.Target, Capabilities: channel.Capabilities{Threads: true}}, channel.ThreadModePerTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := channelroute.TargetOverrideFor(tc.view, tc.mode, tc.private, tc.group, tc.overrides, tc.transport)
			if tc.wantMode == "" {
				if got != nil {
					t.Fatalf("TargetOverrideFor = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.Mode != tc.wantMode {
				t.Fatalf("TargetOverrideFor = %+v, want Mode=%q", got, tc.wantMode)
			}
		})
	}
}

func TestDisplayRoutingFromLegacyModesAndUnmutatedInput(t *testing.T) {
	for _, tc := range []struct {
		mode        channel.ThreadMode
		wantPrivate channel.PrivatePolicy
		wantGroup   channel.GroupPolicy
	}{
		{channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()},
		{channel.ThreadModePerGroupAndTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid()},
		{channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()},
		{channel.ThreadModeChannelDefault, channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()},
		{"", channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()},
	} {
		p, g, ov := channelroute.DisplayRouting(tc.mode, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
		if p != tc.wantPrivate || g != tc.wantGroup || len(ov) != 0 {
			t.Fatalf("DisplayRouting(%q) = (%q, %q, %v), want (%q, %q, empty)", tc.mode, p, g, ov, tc.wantPrivate, tc.wantGroup)
		}
	}

	raw := []channel.GroupOverride{
		channel.NewGroupOverride("g-z", channel.GroupPolicyShared()),
		channel.NewGroupOverride("g-a", channel.GroupPolicyTopic()),
		channel.NewGroupOverride("g-m", channel.GroupPolicyHybrid()),
	}
	orig := slices.Clone(raw)
	_, _, sorted := channelroute.DisplayRouting("", channel.PrivatePolicyTarget(), channel.GroupPolicyDefault(), raw)
	if !reflect.DeepEqual(raw, orig) {
		t.Fatalf("DisplayRouting mutated caller overrides: %+v", raw)
	}
	if len(sorted) != 3 || sorted[0].ChatID() != "g-a" || sorted[1].ChatID() != "g-m" || sorted[2].ChatID() != "g-z" {
		t.Fatalf("sorted overrides = %+v", sorted)
	}
}

func TestRevisionWithPolicyFeishuAndInvariance(t *testing.T) {
	view := channel.View{ID: "examplechat", Enabled: true}
	target := &channel.Target{Kind: channel.TargetConversation, MachineID: "m1", SessionID: "s1", Title: "Initial Title"}

	// Inactive policy delegates identically to Revision.
	revLegacy := channelroute.Revision(view, 3, target, channel.ThreadModePerTopic, 12, nil)
	revNoPolicy := channelroute.RevisionWithPolicy(view, 3, target, channel.ThreadModePerTopic, 12, nil,
		channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
	if revNoPolicy != revLegacy || len(revLegacy) != 64 {
		t.Fatalf("inactive RevisionWithPolicy = %q, legacy = %q", revNoPolicy, revLegacy)
	}
	// Caller's target.Title must not be cleared by Revision.
	if target.Title != "Initial Title" {
		t.Fatalf("Revision mutated caller target.Title to %q", target.Title)
	}
	// nil features uses channel.DefaultFeatures and differs from an explicit empty feature map.
	revDefaultMap := channelroute.Revision(view, 3, target, channel.ThreadModePerTopic, 12, channel.DefaultFeatures)
	if revDefaultMap != revLegacy {
		t.Fatalf("nil features rev %q != DefaultFeatures rev %q", revLegacy, revDefaultMap)
	}
	revEmptyMap := channelroute.Revision(view, 3, target, channel.ThreadModePerTopic, 12, map[string]bool{})
	if revEmptyMap == revLegacy {
		t.Fatal("explicit empty features map should differ from DefaultFeatures")
	}
	// Changing target.Title never alters revision.
	otherTitle := *target
	otherTitle.Title = "Completely Different Title"
	if channelroute.Revision(view, 3, &otherTitle, channel.ThreadModePerTopic, 12, nil) != revLegacy {
		t.Fatal("target.Title change altered revision")
	}

	// Built-in Feishu hashes view.Target and view.Features, ignoring caller's target/features arguments.
	feishuA := channel.View{
		Source: channel.SourceBuiltin, Kind: channel.KindIM,
		ID:       channel.Feishu,
		Enabled:  true,
		Target:   &channel.Target{Kind: channel.TargetMain, Title: "Title A"},
		Features: []channel.Feature{{ID: "cards", On: true}, {ID: "board", On: false}},
	}
	feishuATitleB := feishuA
	feishuATitleB.Target = &channel.Target{Kind: channel.TargetMain, Title: "Title B"}
	revF1 := channelroute.Revision(feishuA, 1, &channel.Target{Kind: channel.TargetNew}, "", 0, map[string]bool{"ignored": true})
	revF2 := channelroute.Revision(feishuATitleB, 1, nil, "", 0, map[string]bool{"other": false})
	if revF1 != revF2 {
		t.Fatalf("Feishu revision should ignore caller target/features and view target.Title: %q vs %q", revF1, revF2)
	}
	plugin := feishuA
	plugin.Source = channel.SourcePlugin
	if channelroute.Revision(plugin, 1, target, "", 0, nil) == channelroute.Revision(plugin, 1, nil, "", 0, nil) {
		t.Fatal("a plugin with the same channel ID must use the caller's target")
	}
	feishuFlipped := feishuA
	feishuFlipped.Features = []channel.Feature{{ID: "cards", On: false}, {ID: "board", On: false}}
	if channelroute.Revision(feishuFlipped, 1, nil, "", 0, nil) == revF1 {
		t.Fatal("Feishu feature toggle did not change revision")
	}

	// Active policy changes revision and is order-independent across overrides.
	ovAB := []channel.GroupOverride{
		channel.NewGroupOverride("g-a", channel.GroupPolicyShared()),
		channel.NewGroupOverride("g-b", channel.GroupPolicyTopic()),
	}
	ovBA := []channel.GroupOverride{ovAB[1], ovAB[0]}
	revPolicyAB := channelroute.RevisionWithPolicy(view, 3, target, channel.ThreadModePerTopic, 12, nil,
		channel.PrivatePolicyTarget(), channel.GroupPolicyMessage(), ovAB)
	revPolicyBA := channelroute.RevisionWithPolicy(view, 3, target, channel.ThreadModePerTopic, 12, nil,
		channel.PrivatePolicyTarget(), channel.GroupPolicyMessage(), ovBA)
	if revPolicyAB != revPolicyBA {
		t.Fatalf("override order altered revision: %q vs %q", revPolicyAB, revPolicyBA)
	}
	if revPolicyAB == revLegacy {
		t.Fatal("active policy revision collided with legacy revision")
	}
	if ovBA[0].ChatID() != "g-b" {
		t.Fatal("RevisionWithPolicy mutated caller overrides slice")
	}
}

func TestRapidKeySpaceInjectivityAndDisjointness(t *testing.T) {
	keyPart := rapid.OneOf(
		rapid.String(),
		rapid.StringMatching(`[a-z0-9:_/\- ]{0,16}`),
		rapid.SampledFrom([]string{"", ":", "0:", "1:a", "v2:topic:", "v2:group:", "v2:direct:", "a:b:c"}),
	)
	var distinctPairsChecked int
	rapid.Check(t, func(rt *rapid.T) {
		c1 := keyPart.Draw(rt, "c1")
		t1 := keyPart.Draw(rt, "t1")
		c2 := keyPart.Draw(rt, "c2")
		t2 := keyPart.Draw(rt, "t2")

		tk1, tk2 := channelroute.TopicKey(c1, t1), channelroute.TopicKey(c2, t2)
		if (c1 == c2 && t1 == t2) != (tk1 == tk2) {
			rt.Fatalf("TopicKey injectivity broken: (%q,%q)->%q vs (%q,%q)->%q", c1, t1, tk1, c2, t2, tk2)
		}
		if c1 != c2 || t1 != t2 {
			distinctPairsChecked++
		}

		gk1, gk2 := channelroute.GroupKey(c1), channelroute.GroupKey(c2)
		dk1, dk2 := channelroute.DirectKey(c1), channelroute.DirectKey(c2)
		if (c1 == c2) != (gk1 == gk2) || (c1 == c2) != (dk1 == dk2) {
			rt.Fatalf("GroupKey/DirectKey injectivity broken for %q vs %q", c1, c2)
		}
		// TopicKey, GroupKey, and DirectKey spaces must be pairwise disjoint for all inputs.
		if tk1 == gk2 || tk1 == dk2 || gk1 == dk2 {
			rt.Fatalf("key namespace collision: topic=%q group=%q direct=%q", tk1, gk2, dk2)
		}
	})
	if distinctPairsChecked == 0 {
		t.Fatal("no distinct pairs exercised")
	}
}

func TestRapidParseOverridesDeduplicationAndSortInvariance(t *testing.T) {
	validGroupPolicies := []channel.GroupPolicy{
		channel.GroupPolicyDefault(),
		channel.GroupPolicyHybrid(),
		channel.GroupPolicyTopic(),
		channel.GroupPolicyMessage(),
		channel.GroupPolicyShared(),
	}
	var duplicateCases, multiEntryCases int

	rapid.Check(t, func(rt *rapid.T) {
		// Drawing >= 8 entries from 6 chat IDs guarantees duplicate collisions by pigeonhole principle.
		n := rapid.IntRange(8, 28).Draw(rt, "count")
		raw := make([]channel.GroupOverride, n)
		// Independent specification model: first-seen trimmed chat order, last policy wins.
		specOrder := make([]string, 0, n)
		specPolicy := make(map[string]channel.GroupPolicy, n)

		for i := range n {
			baseID := rapid.SampledFrom([]string{"g1", "g2", "g3", "g4", "g5", "oc:chat_6"}).Draw(rt, fmt.Sprintf("id%d", i))
			if i == 1 && baseID == raw[0].ChatID() {
				baseID = "oc:chat_other"
			}
			padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, fmt.Sprintf("pl%d", i))
			padR := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, fmt.Sprintf("pr%d", i))
			pol := rapid.SampledFrom(validGroupPolicies).Draw(rt, fmt.Sprintf("pol%d", i))
			raw[i] = channel.NewGroupOverride(padL+baseID+padR, pol)

			if _, seen := specPolicy[baseID]; !seen {
				specOrder = append(specOrder, baseID)
			} else {
				duplicateCases++
			}
			specPolicy[baseID] = pol
		}

		parsed, err := channelroute.ParseOverrides(raw)
		if err != nil {
			rt.Fatalf("ParseOverrides failed on valid inputs: %v", err)
		}
		if len(parsed) != len(specOrder) {
			rt.Fatalf("parsed len = %d, want %d", len(parsed), len(specOrder))
		}
		for i, chatID := range specOrder {
			if parsed[i].ChatID() != chatID || parsed[i].GroupPolicy() != specPolicy[chatID] {
				rt.Fatalf("entry %d = %+v, want (%q, %q)", i, parsed[i], chatID, specPolicy[chatID])
			}
		}

		// Idempotency: re-parsing canonical output yields identical slice.
		reparsed, err := channelroute.ParseOverrides(parsed)
		if err != nil || !reflect.DeepEqual(reparsed, parsed) {
			rt.Fatalf("ParseOverrides not idempotent: %+v vs %+v (err=%v)", reparsed, parsed, err)
		}
		// Any ParseOverrides output must pass ValidatePolicy.
		if err := channelroute.ValidatePolicy(channel.PrivatePolicy{}, channel.GroupPolicy{}, parsed); err != nil {
			rt.Fatalf("ValidatePolicy rejected ParseOverrides output: %v", err)
		}

		// SortOverrides is permutation-invariant and non-mutating over unique entries.
		if len(parsed) >= 2 {
			multiEntryCases++
			shuffled := slices.Clone(parsed)
			for i := len(shuffled) - 1; i > 0; i-- {
				j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap%d", i))
				shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
			}
			beforeShuffle := slices.Clone(shuffled)
			s1 := channelroute.SortOverrides(parsed)
			s2 := channelroute.SortOverrides(shuffled)
			if !reflect.DeepEqual(s1, s2) {
				rt.Fatalf("SortOverrides depended on input order:\n %+v\n %+v", s1, s2)
			}
			if !reflect.DeepEqual(shuffled, beforeShuffle) {
				rt.Fatal("SortOverrides mutated input slice")
			}
			if !reflect.DeepEqual(channelroute.SortOverrides(s1), s1) {
				rt.Fatal("SortOverrides is not idempotent")
			}
		}
	})

	if duplicateCases == 0 || multiEntryCases == 0 {
		t.Fatalf("property test was vacuous: duplicates=%d multiEntry=%d", duplicateCases, multiEntryCases)
	}
}

func TestRapidRevisionWithPolicyOrderAndDisplayInvariance(t *testing.T) {
	allPrivate := []channel.PrivatePolicy{{}, channel.PrivatePolicyTarget(), channel.PrivatePolicyPerChat()}
	allGroup := []channel.GroupPolicy{
		{}, channel.GroupPolicyDefault(), channel.GroupPolicyHybrid(),
		channel.GroupPolicyTopic(), channel.GroupPolicyMessage(), channel.GroupPolicyShared(),
	}
	nonZeroGroup := allGroup[1:]
	allModes := []channel.ThreadMode{
		"", channel.ThreadModeChannelDefault, channel.ThreadModePerGroupAndTopic,
		channel.ThreadModePerTopic, channel.ThreadModePerChatAndTopic,
	}
	var shuffledOverridesChecked int

	rapid.Check(t, func(rt *rapid.T) {
		enabled := rapid.Bool().Draw(rt, "enabled")
		version := rapid.Uint64Range(0, 10).Draw(rt, "version")
		mode := rapid.SampledFrom(allModes).Draw(rt, "mode")
		idleHours := rapid.IntRange(0, 48).Draw(rt, "idleHours")
		priv := rapid.SampledFrom(allPrivate).Draw(rt, "private")
		grp := rapid.SampledFrom(allGroup).Draw(rt, "group")

		// Unique chat IDs for overrides.
		chatPool := []string{"g1", "g2", "g3", "g4", "g5"}
		ovCount := rapid.IntRange(0, len(chatPool)).Draw(rt, "ovCount")
		overrides := make([]channel.GroupOverride, ovCount)
		for i := range ovCount {
			overrides[i] = channel.NewGroupOverride(chatPool[i], rapid.SampledFrom(nonZeroGroup).Draw(rt, fmt.Sprintf("ov%d", i)))
		}
		shuffled := slices.Clone(overrides)
		for i := len(shuffled) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("shuf%d", i))
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		if len(overrides) >= 2 {
			shuffledOverridesChecked++
		}

		features := map[string]bool{
			channel.FeatureAsks:   rapid.Bool().Draw(rt, "fAsks"),
			channel.FeaturePushes: rapid.Bool().Draw(rt, "fPushes"),
		}
		view1 := channel.View{
			ID: "examplechat", Name: "English Name", Enabled: enabled,
			State: channel.StateConnected, Error: "", Plugin: "ext-a",
			Capabilities: channel.Capabilities{Threads: true, MaxText: 4000},
		}
		view2 := channel.View{
			ID: "examplechat", Name: "Different Localized Name", Enabled: enabled,
			State: channel.StateError, Error: "transient error", Plugin: "ext-b",
			Capabilities: channel.Capabilities{Threads: false, MaxText: 100},
		}
		target1 := &channel.Target{Kind: channel.TargetConversation, MachineID: "m1", SessionID: "s1", Title: "Title One"}
		target2 := &channel.Target{Kind: channel.TargetConversation, MachineID: "m1", SessionID: "s1", Title: "Title Two"}

		r1 := channelroute.RevisionWithPolicy(view1, version, target1, mode, idleHours, features, priv, grp, overrides)
		r2 := channelroute.RevisionWithPolicy(view2, version, target2, mode, idleHours, features, priv, grp, shuffled)
		if r1 != r2 || len(r1) != 64 {
			rt.Fatalf("display fields or override order changed revision: %q vs %q", r1, r2)
		}
		if !channelroute.PolicyActive(priv, grp, overrides) {
			if rLeg := channelroute.Revision(view1, version, target1, mode, idleHours, features); r1 != rLeg {
				rt.Fatalf("inactive policy revision %q != legacy %q", r1, rLeg)
			}
		}
		// Changing Enabled must change revision.
		viewFlipped := view1
		viewFlipped.Enabled = !view1.Enabled
		if channelroute.RevisionWithPolicy(viewFlipped, version, target1, mode, idleHours, features, priv, grp, overrides) == r1 {
			rt.Fatal("flipping Enabled did not change revision")
		}
	})

	if shuffledOverridesChecked == 0 {
		t.Fatal("no multi-override shuffles exercised")
	}
}

func TestRapidRoutingKeysInvariantsAndWhitespaceEquivalence(t *testing.T) {
	allModes := []channel.ThreadMode{
		"", channel.ThreadModeChannelDefault, channel.ThreadModePerGroupAndTopic,
		channel.ThreadModePerTopic, channel.ThreadModePerChatAndTopic, "unknown_mode",
	}
	nonZeroPrivate := []channel.PrivatePolicy{channel.PrivatePolicyTarget(), channel.PrivatePolicyPerChat()}
	nonZeroGroup := []channel.GroupPolicy{
		channel.GroupPolicyDefault(), channel.GroupPolicyHybrid(),
		channel.GroupPolicyTopic(), channel.GroupPolicyMessage(), channel.GroupPolicyShared(),
	}
	ws := rapid.SampledFrom([]string{"", " ", "\t", " \n "})

	var policyDirectChecked, policyGroupChecked, overrideChecked, legacyChecked int

	rapid.Check(t, func(rt *rapid.T) {
		threadsCap := rapid.Bool().Draw(rt, "threadsCap")
		view := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: threadsCap}}
		mode := rapid.SampledFrom(allModes).Draw(rt, "mode")
		priv := rapid.SampledFrom(nonZeroPrivate).Draw(rt, "private")
		grp := rapid.SampledFrom(nonZeroGroup).Draw(rt, "group")
		ovChat := rapid.SampledFrom([]string{"g1", "g2", "dm1"}).Draw(rt, "ovChat")
		ovPol := rapid.SampledFrom(nonZeroGroup).Draw(rt, "ovPol")
		overrides := []channel.GroupOverride{channel.NewGroupOverride(ovChat, ovPol)}

		chatID := rapid.SampledFrom([]string{"", "g1", "g2", "dm1", "a:b"}).Draw(rt, "chatID")
		topicID := rapid.SampledFrom([]string{"", "t1", "t:2"}).Draw(rt, "topicID")
		thread := rapid.SampledFrom([]string{"", "opaque", "g1:t1", channelroute.TopicKey("g1", "t1"), channelroute.GroupKey("g1")}).Draw(rt, "thread")
		padL, padR := ws.Draw(rt, "padL"), ws.Draw(rt, "padR")

		legacySaved := channelroute.ForSaved(view, mode, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
		legacyDirect := channelroute.For(view, mode)
		policySaved := channelroute.ForSaved(view, mode, priv, grp, overrides)
		sentinelSaved := channelroute.ForSaved(view, mode, priv, grp,
			[]channel.GroupOverride{channel.NewGroupOverride("sentinel_unused_chat", channel.GroupPolicyDefault())})

		for _, kind := range []channel.ChatKind{channel.ChatKindDirect, channel.ChatKindGroup, channel.ChatKindTopic, "future", "DIRECT"} {
			cleanMsg := channel.Message{ChatKind: kind, ChatID: chatID, TopicID: topicID, Thread: thread}
			paddedMsg := channel.Message{
				ChatKind: channel.ChatKind(padL + string(kind) + padR),
				ChatID:   padL + chatID + padR,
				TopicID:  padL + topicID + padR,
				Thread:   padL + thread + padR,
			}

			// 1. Legacy routing invariants and ForSaved <-> For identity.
			legacyChecked++
			lk := legacySaved.Keys(cleanMsg)
			if lk != legacySaved.Keys(paddedMsg) {
				rt.Fatalf("legacy whitespace changed Keys: clean=%+v padded=%+v", lk, legacySaved.Keys(paddedMsg))
			}
			if lk != legacyDirect.Keys(cleanMsg) {
				rt.Fatalf("ForSaved without policy diverged from For: got %+v want %+v", lk, legacyDirect.Keys(cleanMsg))
			}
			if lk.Alias() != "" && lk.Alias() == lk.Primary() {
				rt.Fatalf("legacy self-alias: %+v", lk)
			}
			if lk.Topic() != "" && lk.Topic() != lk.Primary() && lk.Topic() != lk.Alias() {
				rt.Fatalf("legacy Topic not in {Primary, Alias}: %+v", lk)
			}
			if lk.Primary() == "" && (lk.Alias() != "" || lk.Topic() != "") {
				rt.Fatalf("legacy unrouted Keys leaked alias/topic: %+v", lk)
			}

			// 2. Active policy routing invariants.
			keys := policySaved.Keys(cleanMsg)
			if keys != policySaved.Keys(paddedMsg) {
				rt.Fatalf("policy whitespace changed Keys: clean=%+v padded=%+v", keys, policySaved.Keys(paddedMsg))
			}
			if keys.Alias() != "" && keys.Alias() == keys.Primary() {
				rt.Fatalf("policy self-alias: %+v", keys)
			}
			if keys.Topic() != "" && keys.Topic() != keys.Primary() && keys.Topic() != keys.Alias() {
				rt.Fatalf("policy Topic not in {Primary, Alias}: %+v", keys)
			}

			knownKind := kind.Known()
			// 3. Per-group override isolation: never affects direct chats or non-matching chat IDs.
			if knownKind == channel.ChatKindDirect || chatID != ovChat {
				overrideChecked++
				if gotSentinel := sentinelSaved.Keys(cleanMsg); keys != gotSentinel {
					rt.Fatalf("override for %q altered non-matching message %+v: with=%+v sentinel=%+v",
						ovChat, cleanMsg, keys, gotSentinel)
				}
			}

			// 4. Independent group-policy invariants (including per-group override precedence).
			if knownKind == channel.ChatKindGroup || knownKind == channel.ChatKindTopic {
				policyGroupChecked++
				effectiveGroup := grp
				if ovChat == chatID {
					effectiveGroup = ovPol
				}
				switch effectiveGroup {
				case channel.GroupPolicyDefault():
					if keys != (channelroute.Keys{}) {
						rt.Fatalf("GroupPolicyDefault routed group message %+v to %+v", cleanMsg, keys)
					}
				case channel.GroupPolicyShared():
					if keys.Topic() != "" {
						rt.Fatalf("GroupPolicyShared exposed Topic()=%q for %+v", keys.Topic(), cleanMsg)
					}
					if chatID != "" && keys.Primary() != channelroute.GroupKey(chatID) {
						rt.Fatalf("GroupPolicyShared primary = %q, want GroupKey(%q)", keys.Primary(), chatID)
					}
				case channel.GroupPolicyMessage():
					if chatID != "" && keys.Primary() != channelroute.GroupKey(chatID) {
						rt.Fatalf("GroupPolicyMessage primary = %q, want GroupKey(%q)", keys.Primary(), chatID)
					}
					if chatID != "" && topicID != "" && keys.Alias() != channelroute.TopicKey(chatID, topicID) {
						rt.Fatalf("GroupPolicyMessage alias = %q, want TopicKey", keys.Alias())
					}
				}
				if keys.Primary() == "" && (keys.Alias() != "" || keys.Topic() != "") {
					rt.Fatalf("group unrouted Keys leaked alias/topic: %+v", keys)
				}
			}

			// 5. Direct-chat primary invariant under target vs per_chat private policies.
			if knownKind == channel.ChatKindDirect {
				policyDirectChecked++
				if priv == channel.PrivatePolicyTarget() {
					if keys.Primary() != "" {
						rt.Fatalf("PrivatePolicyTarget routed DM %+v to primary %q", cleanMsg, keys.Primary())
					}
				} else if priv == channel.PrivatePolicyPerChat() {
					if chatID != "" && topicID != "" && keys.Primary() != channelroute.TopicKey(chatID, topicID) {
						rt.Fatalf("per_chat DM topic primary = %q, want TopicKey", keys.Primary())
					}
					if chatID != "" && topicID == "" && keys.Primary() != channelroute.DirectKey(chatID) {
						rt.Fatalf("per_chat bare DM primary = %q, want DirectKey", keys.Primary())
					}
				}
			}
		}
	})

	if policyDirectChecked == 0 || policyGroupChecked == 0 || overrideChecked == 0 || legacyChecked == 0 {
		t.Fatalf("property test coverage was vacuous: direct=%d group=%d override=%d legacy=%d",
			policyDirectChecked, policyGroupChecked, overrideChecked, legacyChecked)
	}
}

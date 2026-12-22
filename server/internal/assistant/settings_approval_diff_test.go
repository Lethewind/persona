package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSettingsNotesApprovalCardShowsLateEditAndFullInput(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	prefix := strings.Repeat("保留不变的背景说明行。\n", 20)
	before := prefix + "偏好：默认输出长报告。"
	after := prefix + "偏好：优先给简短结论。"
	setSettings(t, s, func(v *Settings) {
		n := before
		v.Notes = &n
	})

	args, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.notes", "value": after})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: args})
	}()

	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected approval card for assistant.notes")
	}
	if !strings.Contains(card.Summary, "默认输出长报告") || !strings.Contains(card.Summary, "优先给简短结论") {
		t.Fatalf("summary clipped away late edit: %q", card.Summary)
	}
	var raw map[string]any
	if err := json.Unmarshal(card.ToolInput, &raw); err != nil {
		t.Fatalf("decode tool_input: %v (%s)", err, string(card.ToolInput))
	}
	if raw["key"] != "assistant.notes" || raw["action"] != "set" {
		t.Fatalf("unexpected tool_input metadata: %+v", raw)
	}
	if raw["before"] != before || raw["after"] != after {
		t.Fatalf("tool_input missing full before/after: got before=%q after=%q", raw["before"], raw["after"])
	}
	if raw["redacted"] == true {
		t.Fatalf("non-sensitive setting should not be marked redacted: %+v", raw)
	}

	allow := true
	resRaw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: resRaw}); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.IsError || s.notes(ctx) != after {
			t.Fatalf("approved notes write failed: %+v, saved=%q", out, s.notes(ctx))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not return after approval")
	}
}

func TestSettingsNotesRejectsConcurrentChangePast120Chars(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	prefix := strings.Repeat("Unchanged leading context for profile notes. ", 6) // > 250 chars
	initial := prefix + "\nSection A: v1\nSection B: tail-v1"
	proposed := prefix + "\nSection A: v1\nSection B: tail-v2"
	concurrent := prefix + "\nSection A: concurrent-edit\nSection B: tail-v1"

	setSettings(t, s, func(v *Settings) {
		n := initial
		v.Notes = &n
	})

	args, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.notes", "value": proposed})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: args})
	}()

	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected approval card")
	}
	// Simulate a concurrent write after character 120 while the card is pending.
	setSettings(t, s, func(v *Settings) {
		n := concurrent
		v.Notes = &n
	})

	allow := true
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); !answerEnded(err, "approval_stale") {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.IsError || len(out.Content) == 0 || !strings.Contains(out.Content[0].Text, "fresh approval") {
			t.Fatalf("expected stale fresh-approval outcome after concurrent change past 120 chars, got: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not return")
	}
	if got := s.notes(ctx); got != concurrent {
		t.Fatalf("concurrent write was overwritten: got %q, want %q", got, concurrent)
	}
}

func TestSettingsProposalDigestRejectsIdenticalClippedSummary(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	prefix := strings.Repeat("same-prefix-", 20)
	current := prefix + "before-a"
	setting := ownSetting{
		Setting: Setting{Key: "assistant.custom_text", Title: "Custom text", Actions: []string{"set"}},
		set: func(_ context.Context, raw json.RawMessage) (*ownChange, error) {
			var next string
			if err := json.Unmarshal(raw, &next); err != nil {
				return nil, err
			}
			snapshot := current
			return &ownChange{
				preview:        &settingChangePreview{before: snapshot, after: next},
				proposalDigest: settingProposalDigest("assistant.custom_text", "set", snapshot, next),
				// Deliberately clipped summary that hides changes past 120 chars.
				cardText: func(l i18n.Lang) string { return clipped(l, snapshot) + " -> " + clipped(l, next) },
				apply: func(context.Context) (string, error) {
					current = next
					return "saved", nil
				},
			}, nil
		},
	}

	target := prefix + "after-z"
	val, _ := json.Marshal(target)
	type actionOut struct {
		text string
		err  error
	}
	done := make(chan actionOut, 1)
	go func() {
		text, err := s.ownSettingAction(ctx, ToolCall{MachineID: "server", SessionID: "c1"}, setting, "set", val)
		done <- actionOut{text: text, err: err}
	}()

	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected card")
	}
	// Mutate past 120 chars so clipped cardText remains identical while exact digest changes.
	current = prefix + "before-concurrent"
	allow := true
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); !answerEnded(err, "approval_stale") {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || !strings.Contains(got.text, "fresh approval") {
			t.Fatalf("expected fresh-approval stale outcome under identical clipped summary, got %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ownSettingAction did not return")
	}
	if current != prefix+"before-concurrent" {
		t.Fatalf("stale apply overwrote current value: %q", current)
	}
}

func TestSettingsDirectionPromptApprovalCardCarriesFullBeforeAfter(t *testing.T) {
	s, _ := notesEnv(t)
	setSettings(t, s, func(v *Settings) { v.Main = "main_chat" })
	before := strings.Repeat("Context line.\n", 20) + "Old final rule."
	after := strings.Repeat("Context line.\n", 20) + "New final rule."
	if _, _, err := s.setDirectionNotes(context.Background(), "conv_lead", before, nil); err != nil {
		t.Fatal(err)
	}
	done := setDirectionSetting(s, "main_chat", `{"old":"Old final rule.","new":"New final rule."}`)
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected direction prompt approval card")
	}
	answerDirectionSettingCard(t, s, card.ID, false)
	_ = waitDirectionSetting(t, done)

	var raw map[string]any
	if err := json.Unmarshal(card.ToolInput, &raw); err != nil {
		t.Fatalf("decode tool_input: %v", err)
	}
	if raw["key"] != "direction.conv_lead.prompt" || raw["before"] != before || raw["after"] != after {
		t.Fatalf("direction prompt tool_input missing full diff payload: %+v", raw)
	}
}

func TestSettingsNonSensitiveShortSettingExposesRedactedValueInToolInput(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "c1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.main_tasks_quiet","value":false}`),
		})
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected approval card")
	}
	allow := false
	resRaw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: resRaw}); err != nil {
		t.Fatal(err)
	}
	<-done

	var raw map[string]any
	if err := json.Unmarshal(card.ToolInput, &raw); err != nil {
		t.Fatalf("decode tool_input: %v", err)
	}
	if raw["key"] != "assistant.main_tasks_quiet" || raw["action"] != "set" || raw["value"] != false {
		t.Fatalf("unexpected short setting tool_input: %+v", raw)
	}
	if _, hasBefore := raw["before"]; hasBefore {
		t.Fatalf("short bool setting should not emit before/after diff payload: %+v", raw)
	}
}

func TestSettingsSensitiveKeysStrictlyRedacted(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())

	// Every registered non-sensitive setting in assistant must not be falsely flagged as sensitive.
	for _, st := range append(s.allOwnSettings(ctx), s.modelGroupOwnSettings()...) {
		if isSensitiveSettingKey(st.Key) {
			t.Errorf("registered non-sensitive setting %q falsely classified as sensitive", st.Key)
		}
	}
	if isSensitiveSettingKey("direction.auth-token-check.prompt") {
		t.Error("direction prompt key falsely classified as sensitive")
	}

	// End-to-end check: a sensitive ownSetting never leaks plaintext into Summary or ToolInput,
	// yet still rejects concurrent mutations via its exact full-content digest.
	beforeSecret := "example-old-secret-value-9999"
	afterSecret := "example-new-secret-value-8888"
	currentSecret := beforeSecret
	setting := ownSetting{
		Setting: Setting{Key: "provider.api_key", Title: "Provider API key", Actions: []string{"set"}},
		set: func(_ context.Context, raw json.RawMessage) (*ownChange, error) {
			var next string
			if err := json.Unmarshal(raw, &next); err != nil {
				return nil, err
			}
			snap := currentSecret
			return &ownChange{
				preview:        &settingChangePreview{before: snap, after: next, redacted: true},
				proposalDigest: settingProposalDigest("provider.api_key", "set", snap, next),
				cardText:       func(i18n.Lang) string { return "Change API key: " + snap + " -> " + next },
				apply: func(context.Context) (string, error) {
					currentSecret = next
					return "updated", nil
				},
			}, nil
		},
	}

	val, _ := json.Marshal(afterSecret)
	type actionOut struct {
		text string
		err  error
	}
	done := make(chan actionOut, 1)
	go func() {
		text, err := s.ownSettingAction(ctx, ToolCall{MachineID: "server", SessionID: "c1"}, setting, "set", val)
		done <- actionOut{text: text, err: err}
	}()

	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("expected card for sensitive setting")
	}
	for _, secret := range []string{beforeSecret, afterSecret} {
		if strings.Contains(card.Summary, secret) {
			t.Fatalf("sensitive plaintext %q leaked into card.Summary: %q", secret, card.Summary)
		}
		if strings.Contains(string(card.ToolInput), secret) {
			t.Fatalf("sensitive plaintext %q leaked into card.ToolInput: %s", secret, string(card.ToolInput))
		}
	}
	var raw map[string]any
	if err := json.Unmarshal(card.ToolInput, &raw); err != nil {
		t.Fatalf("decode tool_input: %v", err)
	}
	if raw["redacted"] != true || raw["key"] != "provider.api_key" {
		t.Fatalf("sensitive tool_input missing redacted flag: %+v", raw)
	}
	for _, forbidden := range []string{"before", "after", "value"} {
		if _, exists := raw[forbidden]; exists {
			t.Fatalf("sensitive tool_input must not contain %q: %+v", forbidden, raw)
		}
	}

	// Mutate secret concurrently and verify stale rejection still works despite redacted display.
	currentSecret = "example-concurrent-secret-7777"
	allow := true
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); !answerEnded(err, "approval_stale") {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || !strings.Contains(got.text, "fresh approval") {
			t.Fatalf("expected fresh-approval stale outcome for concurrently modified sensitive setting, got %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ownSettingAction did not return")
	}
	if currentSecret != "example-concurrent-secret-7777" {
		t.Fatalf("stale approval overwrote sensitive setting: %q", currentSecret)
	}
}

func TestOwnerChangeMatchesChecksExactDigest(t *testing.T) {
	item := ownerActionItem{
		Display:       "clipped summary",
		DisplayDigest: settingProposalDigest("assistant.notes", "set", "before-v1", "after-v1"),
	}
	same := &ownChange{}
	if !ownerChangeMatches(same, "clipped summary", item.DisplayDigest, item) {
		t.Fatal("expected matching display and digest to pass")
	}
	if ownerChangeMatches(same, "clipped summary", settingProposalDigest("assistant.notes", "set", "before-v2", "after-v1"), item) {
		t.Fatal("expected mismatched digest to fail even when clipped display matches")
	}
}

// awaitCard polls for the one card on the phone for up to 5 seconds; safe to call from a goroutine (it never stops the test).
func awaitCard(s *Service) (proto.Interaction, bool) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(5 * time.Second)
	for {
		if qs := s.pendingQuestions(); len(qs) == 1 {
			return qs[0], true
		}
		select {
		case <-tick.C:
		case <-deadline:
			return proto.Interaction{}, false
		}
	}
}

// A successful model-profile write after the tier card was shown invalidates that card.
func TestModelTiersSettingRejectsStaleApproval(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{"review": {Launcher: "claude"}}, nil)
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1",
			Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"review","remove":true}}`)})
	}()
	card, ok := awaitCard(s)
	if !ok || !strings.Contains(card.Summary, "Economy · review") {
		t.Fatalf("missing tier approval: %+v", card)
	}
	var shown struct {
		Diff struct {
			Version int
			Groups  []struct {
				Title      string
				Candidates []struct{ Change, Order, Launcher string }
			}
		} `json:"settings_diff"`
	}
	if err := json.Unmarshal(card.ToolInput, &shown); err != nil || shown.Diff.Version != 1 || len(shown.Diff.Groups) != 1 {
		t.Fatalf("missing prepared tier diff: %s (%v)", card.ToolInput, err)
	}
	if group := shown.Diff.Groups[0]; group.Title != "Economy · review" || len(group.Candidates) != 1 ||
		group.Candidates[0].Change != "removed" || group.Candidates[0].Order != "1" || group.Candidates[0].Launcher != "claude" {
		t.Fatalf("incorrect deletion card: %s", card.ToolInput)
	}
	if _, err := s.models().SaveModelProfile(ctx, nil, "economy", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Description = "edited meanwhile"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: new(true)})}); !answerEnded(err, "approval_stale") {
		t.Fatal(err)
	}
	result := <-done
	if result.IsError || !strings.Contains(result.Content[0].Text, "changed after the card") {
		t.Fatalf("stale approval: %+v", result)
	}
	ps, _ := storedTiers(t, s)
	if _, ok := tierOf(ps, "economy", "review"); !ok {
		t.Fatal("a stale approval removed the tier")
	}
}

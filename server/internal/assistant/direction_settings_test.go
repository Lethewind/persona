//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func directionSettingNotes(s *Service) string { return s.directionOf("conv_lead").Notes }

func directionPromptEnv(t *testing.T, before string) (*Service, *fakeHub) {
	t.Helper()
	s, f := notesEnv(t)
	setSettings(t, s, func(v *Settings) { v.Main = "main_chat" })
	if _, _, err := s.setDirectionNotes(context.Background(), "conv_lead", before, nil); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func callDirectionSettingOn(s *Service, machine, session, args string) directionSettingCall {
	r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: machine, SessionID: session, Arguments: json.RawMessage(args)})
	return directionSettingCall{text: r.Content[0].Text, isErr: r.IsError}
}

// Direction notes are discoverable and readable from any assistant conversation; only the main conversation or the
// direction's own active lead may propose a change. A refused side conversation raises no card or write.
func TestDirectionPromptSettingReadAndMainOnly(t *testing.T) {
	const before = "# Rules\n\nVerify on a real phone."
	s, _ := directionPromptEnv(t, before)
	if got := callDirectionSetting(s, "side_chat", `{"action":"get","key":"direction.conv_lead.prompt"}`); got.isErr || got.text != before {
		t.Fatalf("side-chat get = %+v, want the complete notes", got)
	}
	if got := callDirectionSetting(s, "side_chat", `{"action":"list","query":"direction.conv_lead.prompt"}`); got.isErr || !strings.Contains(got.text, "direction.conv_lead.prompt") || !strings.Contains(got.text, "Weather") || !strings.Contains(got.text, "own lead") {
		t.Fatalf("list does not accurately describe the named direction setting: %+v", got)
	}
	if got := callDirectionSetting(s, "side_chat", `{"action":"get","key":"direction.nope.prompt"}`); !got.isErr || !strings.Contains(got.text, "no such direction") {
		t.Fatalf("unknown-direction get = %+v, want an explicit refusal", got)
	}
	if got := callDirectionSetting(s, "side_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":"overwritten"}`); !got.isErr || !strings.Contains(got.text, "only the main conversation") {
		t.Fatalf("side-chat set = %+v, want a location refusal", got)
	}
	if pending := s.pendingQuestions(); len(pending) != 0 || directionSettingNotes(s) != before {
		t.Fatalf("refused side-chat set raised card=%+v or changed notes=%q", pending, directionSettingNotes(s))
	}
}

func runDirectionSettingCard(t *testing.T, s *Service, machine, session, args string, allow bool, beforeAnswer func(proto.Interaction), want ...string) directionSettingCall {
	t.Helper()
	done := make(chan directionSettingCall, 1)
	go func() { done <- callDirectionSettingOn(s, machine, session, args) }()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("no owner confirmation card")
	}
	if beforeAnswer != nil {
		beforeAnswer(card)
	}
	answerDirectionSettingCard(t, s, card.ID, allow, want...)
	return waitDirectionSetting(t, done)
}

func TestDirectionPromptSettingLeadSelfEditAndBoundaries(t *testing.T) {
	const before, otherBefore = "# Rules\n\nVerify on a real phone.", "# Infra\n\nCheck backups."
	s, f := directionPromptEnv(t, before)
	f.hello.Assistant.AutoApproveReversibleSettings = true
	if _, _, err := s.setDirectionNotes(context.Background(), "conv_other", otherBefore, nil); err != nil {
		t.Fatal(err)
	}
	// Guided mode: active lead self-edit still requires an owner confirmation card.
	const singleEdit = `{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"Verify on a real phone.","new":"Verify on phone and web."}}`
	got := runDirectionSettingCard(t, s, "server", "conv_lead", singleEdit, false, func(card proto.Interaction) {
		if card.Kind != proto.IxPermission || !strings.Contains(card.Summary, "Weather") || directionSettingNotes(s) != before {
			t.Fatalf("lead self-edit card=%+v notes=%q", card, directionSettingNotes(s))
		}
	})
	if got.isErr || !strings.Contains(got.text, "declined") || directionSettingNotes(s) != before {
		t.Fatalf("denied lead self-edit = %+v, notes=%q", got, directionSettingNotes(s))
	}

	// Autonomous mode: active trusted lead applies reversible single and batch self-edits cardlessly under audit.
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = settings.OrchestrationAutonomous })
	if !s.autonomousCaller(context.Background(), "server", "conv_lead").Allowed() {
		t.Fatal("expected conv_lead to be a trusted autonomous caller")
	}
	got = callDirectionSettingOn(s, "server", "conv_lead", singleEdit)
	const after = "# Rules\n\nVerify on phone and web."
	if got.isErr || !strings.Contains(got.text, "direction.conv_lead.prompt") || directionSettingNotes(s) != after || len(s.pendingQuestions()) != 0 {
		t.Fatalf("autonomous lead self-edit = %+v, pending=%d, notes=%q", got, len(s.pendingQuestions()), directionSettingNotes(s))
	}

	// Cross-direction, side-chat, worker/wrong-machine (including spoofed main ID), standing auth, and auto-review stay refused.
	for _, tc := range []struct{ name, machine, session, args, want string }{
		{"cross-direction", "server", "conv_lead", `{"action":"set","key":"direction.conv_other.prompt","value":"hijacked"}`, "own active lead"},
		{"side-chat", "server", "side_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":"hijacked"}`, "own active lead"},
		{"worker-agent", "box", "worker_1", `{"action":"set","key":"direction.conv_lead.prompt","value":"hijacked"}`, "own active lead"},
		{"wrong-machine-same-id", "box", "conv_lead", `{"action":"set","key":"direction.conv_lead.prompt","value":"hijacked"}`, "own active lead"},
		{"spoofed-main-prompt", "box", "main_chat", `{"action":"set","key":"direction.conv_other.prompt","value":"hijacked"}`, "own active lead"},
		{"spoofed-main-autoreview", "box", "main_chat", `{"action":"set","key":"direction.conv_lead.auto_review_policy","value":"off"}`, "only the main conversation"},
		{"spoofed-main-standing", "box", "main_chat", `{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[]}}`, "only the main conversation"},
		{"standing-auth-lead", "server", "conv_lead", `{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[]}}`, "only the main conversation"},
		{"auto-review-lead", "server", "conv_lead", `{"action":"set","key":"direction.conv_lead.auto_review_policy","value":"off"}`, "only the main conversation"},
	} {
		if got := callDirectionSettingOn(s, tc.machine, tc.session, tc.args); !got.isErr || !strings.Contains(got.text, tc.want) || len(s.pendingQuestions()) != 0 {
			t.Fatalf("%s = %+v, pending=%d, want error containing %q", tc.name, got, len(s.pendingQuestions()), tc.want)
		}
	}
	if directionSettingNotes(s) != after || s.directionOf("conv_other").Notes != otherBefore {
		t.Fatalf("refused edits mutated notes: lead=%q other=%q", directionSettingNotes(s), s.directionOf("conv_other").Notes)
	}
	const batchEdit = `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"Verify on phone and web.","new":"Verify on phone, web, and watch."}}]}`
	got = callDirectionSettingOn(s, "server", "conv_lead", batchEdit)
	if got.isErr || directionSettingNotes(s) != "# Rules\n\nVerify on phone, web, and watch." || !s.taskLessons(t.Context()) || len(s.pendingQuestions()) != 0 {
		t.Fatalf("autonomous batch lead self-edit = %+v, pending=%d, notes=%q", got, len(s.pendingQuestions()), directionSettingNotes(s))
	}
	// Main routed on a non-default host keeps scope for direction prompts and standing authorizations; the new default host is rejected.
	setSettings(t, s, func(v *Settings) { v.MachineID, v.MainMachineID = "other", "server" })
	for _, tc := range []struct{ args, want string }{
		{`{"action":"set","key":"direction.conv_other.prompt","value":"spoofed-on-default"}`, "own active lead"},
		{`{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[]}}`, "only the main conversation"},
	} {
		if got := callDirectionSettingOn(s, "other", "main_chat", tc.args); !got.isErr || !strings.Contains(got.text, tc.want) || len(s.pendingQuestions()) != 0 {
			t.Fatalf("default host spoofed main (%s) = %+v, pending=%d, want %q", tc.args, got, len(s.pendingQuestions()), tc.want)
		}
	}
	got = callDirectionSettingOn(s, "server", "main_chat", `{"action":"set","key":"direction.conv_other.prompt","value":"# Infra\n\nCheck daily backups."}`)
	if got.isErr || s.directionOf("conv_other").Notes != "# Infra\n\nCheck daily backups." || len(s.pendingQuestions()) != 0 {
		t.Fatalf("main edit on conv_other = %+v, pending=%d, notes=%q", got, len(s.pendingQuestions()), s.directionOf("conv_other").Notes)
	}
	standingArgs := `{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[]}}`
	if got := callDirectionSettingOn(s, "server", "main_chat", standingArgs); got.isErr || !strings.Contains(got.text, "unchanged") {
		t.Fatalf("routed main standing_authorizations = %+v, want success", got)
	}
	// Archived (even before Leaders repair) and ended direction leads cannot self-edit.
	s.archived.mu.Lock()
	s.archived.loaded, s.archived.m = true, map[string]*convArchived{"conv_other": {MachineID: "server", At: time.Now()}}
	s.archived.mu.Unlock()
	if got := callDirectionSetting(s, "conv_other", `{"action":"set","key":"direction.conv_other.prompt","value":"archived edit"}`); !got.isErr || !strings.Contains(got.text, "own active lead") {
		t.Fatalf("archived lead self-edit = %+v, want refusal", got)
	}
	if _, err := s.endDirection(context.Background(), "conv_other"); err != nil {
		t.Fatal(err)
	}
	if got := callDirectionSetting(s, "conv_other", `{"action":"set","key":"direction.conv_other.prompt","value":"ended edit"}`); !got.isErr || !strings.Contains(got.text, "own active lead") || len(s.pendingQuestions()) != 0 || s.directionOf("conv_other").Notes != "# Infra\n\nCheck daily backups." {
		t.Fatalf("ended lead self-edit = %+v, pending=%d, notes=%q", got, len(s.pendingQuestions()), s.directionOf("conv_other").Notes)
	}
}

func TestDirectionPromptEditRejectsNullAndOverlappingFragments(t *testing.T) {
	for _, tc := range []struct{ name, before, value string }{
		{"null new", "alpha", `{"old":"alpha","new":null}`},
		{"overlapping old", "ababa", `{"old":"aba","new":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if after, err := directionPromptEdit(tc.before, json.RawMessage(tc.value)); err == nil {
				t.Fatalf("edit = %q, nil error; want rejection before any card", after)
			}
		})
	}
}

// Fragment edits are exact and unambiguous. Invalid edits fail before a card or write, rather than silently replacing
// the whole prompt or guessing which occurrence the owner meant.
func TestDirectionPromptSettingFragmentValidation(t *testing.T) {
	const before = "alpha\n\nrepeat\n\nrepeat"
	s, _ := directionPromptEnv(t, before)
	for _, tc := range []struct{ name, value, want string }{
		{"empty old", `{"old":"","new":"x"}`, "old must not be empty"},
		{"missing old", `{"old":"missing","new":"x"}`, "was not found"},
		{"ambiguous old", `{"old":"repeat","new":"x"}`, "more than once"},
		{"missing new", `{"old":"alpha"}`, "old and new"},
		{"unknown field", `{"old":"alpha","new":"x","extra":true}`, "old and new"},
		{"null", `null`, "whole-prompt string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := callDirectionSetting(s, "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":`+tc.value+`}`); !got.isErr || !strings.Contains(got.text, tc.want) {
				t.Fatalf("set = %+v, want an error containing %q", got, tc.want)
			}
			if pending := s.pendingQuestions(); len(pending) != 0 || directionSettingNotes(s) != before {
				t.Fatalf("invalid edit raised card=%+v or changed notes=%q", pending, directionSettingNotes(s))
			}
		})
	}
}

// A late edit must be visible on the card, not clipped away by the unchanged prefix. Deny it after inspection so this
// check also leaves the stored notes untouched.
func TestDirectionPromptSettingCardShowsChangedLateFragment(t *testing.T) {
	for _, tc := range []struct{ name, prefix string }{
		{"ASCII", strings.Repeat("Long unchanged context. ", 20)},
		{"CJK", strings.Repeat("前", 140)},
		{"emoji", strings.Repeat("🙂", 140)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.prefix + "\n\nOld final rule."
			s, _ := directionPromptEnv(t, before)
			var card proto.Interaction
			got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"Old final rule.","new":"New final rule."}}`, false, func(c proto.Interaction) { card = c })
			if got.isErr || directionSettingNotes(s) != before {
				t.Fatalf("denied late-fragment edit = %+v, notes=%q", got, directionSettingNotes(s))
			}
			for _, want := range []string{"Old final rule.", "New final rule."} {
				if !strings.Contains(card.Summary, want) {
					t.Errorf("confirmation card %q hides the changed fragment %q", card.Summary, want)
				}
			}
		})
	}
}

// A fragment may be deleted without replacing the rest of the prompt. An edit that leaves the text unchanged returns
// immediately without asking the owner to approve a no-op.
func TestDirectionPromptSettingFragmentDeletionAndNoOp(t *testing.T) {
	const before = "alpha\n\nremove me\n\nomega"
	s, _ := directionPromptEnv(t, before)
	if got := callDirectionSetting(s, "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"remove me","new":"remove me"}}`); got.isErr || !strings.Contains(got.text, "unchanged") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("no-op set = %+v, pending=%+v", got, s.pendingQuestions())
	}
	if got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"\n\nremove me","new":""}}`, true, nil); got.isErr || directionSettingNotes(s) != "alpha\n\nomega" {
		t.Fatalf("approved fragment deletion = %+v, notes=%q", got, directionSettingNotes(s))
	}
}

// The real manager chain: read the notes, propose a one-paragraph replacement from the main conversation, inspect the
// owner's before → after card, and approve it through the normal interaction action. Only then do the saved notes, the
// lead's role policy and the next direction Agent's first-prompt context change. A whole-string set then replaces all.
func TestDirectionPromptSettingOwnerApprovalChain(t *testing.T) {
	const before = "# Rules\n\nVerify before merge.\n\nNo Friday deploys."
	s, _ := directionPromptEnv(t, before)
	if got := callDirectionSetting(s, "main_chat", `{"action":"get","key":"direction.conv_lead.prompt"}`); got.isErr || got.text != before {
		t.Fatalf("initial get = %+v", got)
	}
	got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":{"old":"Verify before merge.","new":"Run server tests before merge."}}`, true, func(card proto.Interaction) {
		for _, want := range []string{"Weather", "Verify before merge.", "Run server tests before merge."} {
			if !strings.Contains(card.Summary, want) {
				t.Errorf("confirmation card %q does not contain %q", card.Summary, want)
			}
		}
		if got := directionSettingNotes(s); got != before {
			t.Fatalf("notes changed before approval to %q", got)
		}
	})
	const partial = "# Rules\n\nRun server tests before merge.\n\nNo Friday deploys."
	if got.isErr || !strings.Contains(got.text, "direction.conv_lead.prompt") || directionSettingNotes(s) != partial {
		t.Fatalf("approved partial set = %+v, notes=%q", got, directionSettingNotes(s))
	}
	if got := callDirectionSetting(s, "side_chat", `{"action":"get","key":"direction.conv_lead.prompt"}`); got.isErr || got.text != partial {
		t.Fatalf("post-approval get = %+v", got)
	}
	if policy := dispatchedPolicy(t, s, "conv_lead"); !strings.Contains(policy, "Run server tests before merge.") || strings.Contains(policy, "Verify before merge.") {
		t.Fatalf("lead policy did not take the approved notes: %q", policy)
	}
	if prompt := s.withProjectContext(context.Background(), "box", "/code/weather/ios", "", "Fix the login page"); !strings.Contains(prompt, "Run server tests before merge.") || strings.Contains(prompt, "Verify before merge.") {
		t.Fatalf("new Agent prompt did not take the approved notes: %q", prompt)
	}
	if got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":"# Rules\n\nWhole replacement."}`, true, nil); got.isErr || directionSettingNotes(s) != "# Rules\n\nWhole replacement." {
		t.Fatalf("approved whole set = %+v, notes=%q", got, directionSettingNotes(s))
	}
}

// Current Leaders membership, notes_at and the write are serialized with direction end. The direction clock fires
// under the direction lock after the membership check but before the write. If ending the direction finishes there,
// approval must be stale; if the approved write holds the settings change lock, ending waits and may succeed after it.
func TestDirectionPromptSettingDirectionEndDuringApprovalIsSerialized(t *testing.T) {
	s, _ := directionPromptEnv(t, "before")
	change, err := s.setDirectionPromptSetting(context.Background(), "conv_lead", "Weather", json.RawMessage(`"after"`))
	if err != nil {
		t.Fatal(err)
	}
	b := &s.directions
	oldNow := b.now
	t.Cleanup(func() { b.now = oldNow })
	reachedWrite, finishWrite := make(chan struct{}), make(chan struct{})
	b.now = func() time.Time { close(reachedWrite); <-finishWrite; return time.Now() }
	applyDone := make(chan error, 1)
	go func() { _, err := change.apply(context.Background()); applyDone <- err }()
	<-reachedWrite
	endDone := make(chan error, 1)
	go func() {
		_, err := s.updateSettings(context.Background(), func(v *Settings) error { v.Leaders = []string{"conv_other"}; return nil })
		endDone <- err
	}()
	endedBeforeWrite := false
	var endErr error
	select {
	case endErr = <-endDone:
		endedBeforeWrite = true
	case <-time.After(50 * time.Millisecond):
	}
	close(finishWrite)
	applyErr := <-applyDone
	if !endedBeforeWrite {
		endErr = <-endDone
	}
	if endErr != nil {
		t.Fatal(endErr)
	}
	if endedBeforeWrite {
		if !errors.Is(applyErr, approvalops.ErrStale) || directionSettingNotes(s) != "before" {
			t.Fatalf("direction ended before write: approval=%v notes=%q", applyErr, directionSettingNotes(s))
		}
		return
	}
	if applyErr != nil || directionSettingNotes(s) != "after" {
		t.Fatalf("approval serialized before direction end: err=%v notes=%q", applyErr, directionSettingNotes(s))
	}
}

// Denial and a concurrent edit both leave the owner's newer state alone. In particular, approval does not rebase a
// stale proposal merely because its clipped before/after card text still looks the same.
func TestDirectionPromptSettingDenialAndStaleCardChangeNothing(t *testing.T) {
	t.Run("denied", func(t *testing.T) {
		s, _ := directionPromptEnv(t, "before")
		if got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":"after"}`, false, nil); got.isErr || !strings.Contains(got.text, "declined") || directionSettingNotes(s) != "before" {
			t.Fatalf("denied set = %+v, notes=%q", got, directionSettingNotes(s))
		}
	})
	t.Run("stale", func(t *testing.T) {
		s, _ := directionPromptEnv(t, "before")
		got := runDirectionSettingCard(t, s, "server", "main_chat", `{"action":"set","key":"direction.conv_lead.prompt","value":"approved proposal"}`, true, func(proto.Interaction) {
			if _, _, err := s.setDirectionNotes(context.Background(), "conv_lead", "newer app edit", nil); err != nil {
				t.Fatal(err)
			}
		}, "approval_stale")
		if got.isErr || !strings.Contains(got.text, "fresh approval") || directionSettingNotes(s) != "newer app edit" {
			t.Fatalf("stale approval = %+v, notes=%q", got, directionSettingNotes(s))
		}
	})
}

func TestDirectionsApprovalUsesNamesAndKeepsExactValuesInDetails(t *testing.T) {
	ctx, hub := t.Context(), newFakeHub().withMachine()
	s := newTestService(t, hub)
	first, second, third, added := leadID(0), leadID(1), leadID(2), leadID(3)
	hub.setSessions("server",
		proto.Session{SessionID: first, MachineID: "server", Title: "Old title", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: added, MachineID: "server", Title: "Plant care", Assistant: true, Status: proto.StatusIdle},
	)
	setSettings(t, s, func(v *Settings) { v.Main = "main-chat" })
	if _, err := s.makeDirection(ctx, first, "", "", ""); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{first, second, third} })
	if err := s.setDirectionName(ctx, first, "Weekend plans", "owner"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]string{third, added, first})
	change, err := s.setLeaders(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	lang := i18n.En
	diff := change.cardDiff(lang)
	fields := diff.Groups[0].Fields
	if len(fields) != 3 || fields[0].Label != "Removed" || fields[1].Before != "Plant care (position 2)" ||
		!strings.HasPrefix(fields[2].Before, "Weekend plans") || fields[2].After == nil || !strings.HasSuffix(*fields[2].After, "Weekend plans") {
		t.Fatalf("unexpected direction changes: %+v", fields)
	}
	if got := diff.Groups[0].Note; !strings.Contains(got, "unfinished tasks") {
		t.Fatalf("missing handoff consequence: %q", got)
	}
	visible, _ := json.Marshal(diff)
	for _, id := range []string{first, second, third, added} {
		if strings.Contains(string(visible), id) || strings.Contains(change.card(lang), id) {
			t.Fatalf("full ID %q is visible", id)
		}
	}
	input := settings.CardToolInput(settings.ToolName, "assistant.leaders", "Directions", "set", raw, change.approvalPreview(lang, "Directions", "", false), false)
	var payload struct {
		Before, After *string
		Details       struct{ Before, After []string }
	}
	if err := json.Unmarshal(input, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Before != nil || payload.After != nil || !slices.Equal(payload.Details.Before, []string{first, second, third}) ||
		!slices.Equal(payload.Details.After, []string{third, added, first}) {
		t.Fatalf("incorrect details: %+v", payload)
	}
	want := settings.ProposalDigest("assistant.leaders", "set", strings.Join([]string{first, second, third}, "\n"), strings.Join([]string{third, added, first}, "\n"))
	if change.proposalDigest != want {
		t.Fatal("proposal digest did not use the exact lists")
	}
}

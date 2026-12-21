package cardpolicy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestApprovalResultTextWordingByStatus(t *testing.T) {
	id := "ix_test"
	text := "The owner declined the operation."
	for status, want := range map[string]string{
		"resolved":  "applied",
		"approved":  "approved",
		"covered":   "covered by a newer Always allow",
		"denied":    "denied",
		"expired":   "expired",
		"replaced":  "replaced",
		"stale":     "stale and cancelled",
		"cancelled": "cancelled",
		"dismissed": "dismissed",
		"failed":    "left with an uncertain execution outcome",
		"unknown":   "finished",
	} {
		got := ApprovalResultText(id, status, text)
		if !strings.Contains(got, "Approval "+id+" is "+want+" and is no longer pending.") ||
			!strings.HasSuffix(got, text) {
			t.Errorf("ApprovalResultText(%q) = %q, want status word %q", status, got, want)
		}
	}
}

func TestApprovalResultTextWithSummary(t *testing.T) {
	got := ApprovalResultTextWithSummary("ix_1", "denied", "Edit the config", "nothing ran")
	want := "Approval ix_1 is denied and is no longer pending. Original request: Edit the config. nothing ran"
	if got != want {
		t.Fatalf("with summary = %q, want %q", got, want)
	}
	if got := ApprovalResultText("ix_1", "denied", "nothing ran"); got !=
		"Approval ix_1 is denied and is no longer pending. nothing ran" {
		t.Fatalf("without summary = %q", got)
	}
}

func TestQuestionInvalidationText(t *testing.T) {
	if got := QuestionInvalidationText("q1", "Roll out?"); !strings.Contains(got, "Question q1 was cancelled") ||
		!strings.Contains(got, "Roll out?") || !strings.Contains(got, "fresh ask_user card") {
		t.Fatalf("summary text = %q", got)
	}
	if got := QuestionInvalidationText("q1", ""); !strings.Contains(got, "Question q1 was cancelled") ||
		strings.Contains(got, "Original question:") {
		t.Fatalf("empty summary text = %q", got)
	}
}

func TestConsumedContinuationText(t *testing.T) {
	got := ConsumedContinuationText("ix_c")
	if !strings.Contains(got, "Approval ix_c is no longer pending") ||
		!strings.Contains(got, "one-time continuation was already consumed") {
		t.Fatalf("consumed text = %q", got)
	}
}

func TestRecoveredTerminalStatus(t *testing.T) {
	allow := true
	deny := false
	cases := []struct {
		name       string
		ix         proto.Interaction
		status     string
		resolution *proto.Resolution
		want       string
	}{
		{"non-resolved passes through", proto.Interaction{}, "denied", nil, "denied"},
		{"plain allow stays resolved", proto.Interaction{}, "resolved", &proto.Resolution{Allow: &allow}, "resolved"},
		{"detachable allow becomes approved", proto.Interaction{Detachable: true}, "resolved", &proto.Resolution{Allow: &allow}, "approved"},
		{"detachable remembered allow becomes covered", proto.Interaction{Detachable: true}, "resolved", &proto.Resolution{Allow: &allow, Remembered: true}, "covered"},
		{"deny becomes denied", proto.Interaction{Detachable: true}, "resolved", &proto.Resolution{Allow: &deny}, "denied"},
		{"nil resolution stays resolved", proto.Interaction{Detachable: true}, "resolved", nil, "resolved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecoveredTerminalStatus(tc.ix, tc.status, tc.resolution); got != tc.want {
				t.Fatalf("RecoveredTerminalStatus = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRestartInvalidationNotified(t *testing.T) {
	cases := []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{"ask_user notifies", proto.Interaction{ToolName: "ask_user", MachineID: "mac", SessionID: "s1"}, true},
		{"clarifiable card notifies", proto.Interaction{CanClarify: true, MachineID: "mac", SessionID: "s1"}, true},
		{"resumable stays quiet", proto.Interaction{ToolName: "ask_user", Resumable: true, MachineID: "mac", SessionID: "s1"}, false},
		{"missing machine stays quiet", proto.Interaction{ToolName: "ask_user", SessionID: "s1"}, false},
		{"missing session stays quiet", proto.Interaction{ToolName: "ask_user", MachineID: "mac"}, false},
		{"coding agent bash card stays quiet", proto.Interaction{ToolName: "Bash", MachineID: "mac", SessionID: "s1"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RestartInvalidationNotified(tc.ix); got != tc.want {
				t.Fatalf("RestartInvalidationNotified = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSafeInteractionSummaryKeepsSafeContextAndHidesSecrets(t *testing.T) {
	secret := "SUPER_SECRET_PROMPT"
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		deny string
	}{
		{
			name: "secret flag",
			ix: proto.Interaction{
				ID: "ix_sec_1", Kind: proto.IxScreen, Secret: true, ToolName: "secret_prompt",
				Summary: "Enter root password " + secret,
			},
			deny: secret,
		},
		{
			name: "secret field",
			ix: proto.Interaction{
				ID: "ix_sec_2", Kind: proto.IxPermission, ToolName: proto.SecretRunTool, ToolTitle: "Password command",
				Summary: "Run sudo -S sh -c 'echo SECRET_CMD_ARG'",
				Fields:  []proto.Field{{Key: "password", Label: "Password", Secret: true}},
			},
			deny: "SECRET_CMD_ARG",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeInteractionSummary(tc.ix)
			if strings.Contains(got, tc.deny) {
				t.Fatalf("SafeInteractionSummary = %q leaked %q", got, tc.deny)
			}
			if got == "" {
				t.Fatal("SafeInteractionSummary returned empty label")
			}
		})
	}
}

func TestSafeInteractionSummaryUsesQuestionAndPlan(t *testing.T) {
	ix := proto.Interaction{
		Kind:     proto.IxQuestion,
		ToolName: "ask_user",
		Questions: []proto.Question{{
			Question: "Roll out the new billing flag?",
		}},
	}
	if got := SafeInteractionSummary(ix); !strings.Contains(got, "Roll out the new billing flag?") {
		t.Fatalf("question summary = %q", got)
	}
	plan := "# Plan\n\n## Steps\n\n1. Ship it\n"
	if got := SafeInteractionSummary(proto.Interaction{Kind: proto.IxPlan, Plan: plan}); got == "" {
		t.Fatal("plan summary empty")
	}
}

func TestValidateClarifyQuestion(t *testing.T) {
	for _, q := range []string{"", " \n\t "} {
		if err := ValidateClarifyQuestion(q); err == nil {
			t.Fatalf("invalid question %q accepted", q)
		}
	}
	long := strings.Repeat("界", ClarifyQuestionRunes+1)
	if err := ValidateClarifyQuestion(long); err == nil {
		t.Fatal("over-long question accepted")
	}
	if err := ValidateClarifyQuestion(strings.Repeat("界", ClarifyQuestionRunes)); err != nil {
		t.Fatalf("boundary question rejected: %v", err)
	}
	if err := ValidateClarifyQuestion("  why now?  "); err != nil {
		t.Fatalf("plain question rejected: %v", err)
	}
}

func TestDraftAgeNoticeLocalesAndThreshold(t *testing.T) {
	created := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	now := created.Add(3 * time.Hour)
	cases := []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Drafted 3 hours ago."},
		{i18n.ZhHans, "这是 3 小时前起草的"},
		{i18n.Ja, "これは3時間前に作成されました"},
	}
	for _, tc := range cases {
		if got := DraftAgeNotice(tc.lang, created, now); !strings.Contains(got, tc.want) {
			t.Errorf("%s notice = %q, want contains %q", tc.lang, got, tc.want)
		}
	}
	if got := DraftAgeNotice(i18n.En, created, created.Add(time.Minute)); got != "" {
		t.Errorf("young card notice = %q, want empty", got)
	}
	if got := DraftAgeNotice(i18n.En, time.Time{}, now); got != "" {
		t.Errorf("zero created notice = %q, want empty", got)
	}
}

func TestDetachedContinuationText(t *testing.T) {
	ix := proto.Interaction{ID: "ix_det", ToolInput: json.RawMessage(`{"command":"printf hello"}`)}
	plain := DetachedContinuationText(ix, proto.Resolution{})
	for _, want := range []string{
		"approved one retry of this exact tool call",
		`{"command":"printf hello"}`,
		"one-time grant is consumed by that retry",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain continuation missing %q in %q", want, plain)
		}
	}
	// An edited body whose exact input cannot be rewritten keeps the original
	// input wording instead of claiming the edited JSON is the retry input.
	fallback := DetachedContinuationText(ix, proto.Resolution{EditedText: "edited body"})
	if !strings.Contains(fallback, "original unmodified input") || strings.Contains(fallback, "Use the normal edited-answer path") {
		t.Fatalf("fallback continuation wording wrong: %q", fallback)
	}
	// Waiting resolution carries the pending dismissal and the fixed wait text.
	waiting := WaitingResolution("ix_wait")
	if !waiting.Dismiss || !waiting.Pending || waiting.ApprovalID != "ix_wait" ||
		!strings.Contains(waiting.Message, "not executed") {
		t.Fatalf("WaitingResolution = %+v", waiting)
	}
}

func TestApplyStalenessNoticeIdempotent(t *testing.T) {
	created := time.Now().Add(-2 * time.Hour)
	ix := proto.Interaction{CreatedAt: created, Summary: "Existing summary"}
	once := ApplyStalenessNotice(ix, i18n.En, time.Now())
	if !strings.HasPrefix(once.Summary, "Drafted 2 hours ago.") || !strings.Contains(once.Summary, "Existing summary") {
		t.Fatalf("prepended summary = %q", once.Summary)
	}
	twice := ApplyStalenessNotice(once, i18n.En, time.Now())
	if twice.Summary != once.Summary {
		t.Fatalf("second application changed summary:\n%s\nvs\n%s", twice.Summary, once.Summary)
	}
	empty := ApplyStalenessNotice(proto.Interaction{CreatedAt: created}, i18n.En, time.Now())
	if !strings.Contains(empty.Summary, "Drafted") {
		t.Fatalf("empty summary got = %q", empty.Summary)
	}
}

func TestApplyCoordinationNoticeIdempotentAndPreservesFrozenW0Fields(t *testing.T) {
	rawInput := json.RawMessage(`{"channel":"lark","target":"oc_1","text":"hello"}`)
	ix := proto.Interaction{
		ID:            "ix_coord_1",
		ToolName:      "message_send",
		Summary:       "Send to Release Group",
		EditableText:  "Exact approved body",
		DraftSHA256:   "sha256:frozen-hash",
		ToolInput:     rawInput,
		DefaultSender: "lark:user",
		SenderOptions: []proto.SenderOption{{Key: "lark:user", Label: "You"}},
	}
	notice := "Another message was sent to this chat at 14:20 (user, message_send)."

	// Empty notice is a strict no-op.
	if same := ApplyCoordinationNotice(ix, i18n.En, "   "); same.Summary != ix.Summary {
		t.Fatalf("empty notice modified summary: %q", same.Summary)
	}

	once := ApplyCoordinationNotice(ix, i18n.En, notice)
	if !strings.HasPrefix(once.Summary, notice+"\n\n") || !strings.HasSuffix(once.Summary, ix.Summary) {
		t.Fatalf("unexpected summary after coordination notice: %q", once.Summary)
	}
	// Idempotent on repeat application, including combined with ApplyStalenessNotice (coordination before staleness).
	twice := ApplyCoordinationNotice(once, i18n.En, notice)
	if twice.Summary != once.Summary {
		t.Fatalf("second application duplicated notice:\n%s\nvs\n%s", twice.Summary, once.Summary)
	}
	aged := ix
	aged.CreatedAt = time.Now().Add(-3 * time.Hour)
	now := time.Now()
	pass1 := ApplyStalenessNotice(ApplyCoordinationNotice(aged, i18n.En, notice), i18n.En, now)
	pass2 := ApplyStalenessNotice(ApplyCoordinationNotice(pass1, i18n.En, notice), i18n.En, now)
	if pass2.Summary != pass1.Summary {
		t.Fatalf("combined ApplyCoordinationNotice+ApplyStalenessNotice not idempotent:\n%s\nvs\n%s", pass2.Summary, pass1.Summary)
	}
	// Empty base summary uses notice verbatim.
	bare := ApplyCoordinationNotice(proto.Interaction{ID: "ix_bare"}, i18n.En, notice)
	if bare.Summary != notice {
		t.Fatalf("bare summary = %q, want %q", bare.Summary, notice)
	}
	// Strictly preserves all W0 frozen payload & sender fields.
	if once.EditableText != ix.EditableText ||
		once.DraftSHA256 != ix.DraftSHA256 ||
		string(once.ToolInput) != string(ix.ToolInput) ||
		once.DefaultSender != ix.DefaultSender ||
		len(once.SenderOptions) != 1 || once.SenderOptions[0] != ix.SenderOptions[0] {
		t.Fatalf("ApplyCoordinationNotice mutated W0 payload fields: %+v", once)
	}
	// Composes cleanly with ApplyStalenessNotice.
	staleIx := ix
	staleIx.CreatedAt = time.Now().Add(-2 * time.Hour)
	composed := ApplyCoordinationNotice(ApplyStalenessNotice(staleIx, i18n.En, time.Now()), i18n.En, notice)
	if !strings.Contains(composed.Summary, "Drafted 2 hours ago.") || !strings.Contains(composed.Summary, notice) {
		t.Fatalf("composed staleness+coordination summary = %q", composed.Summary)
	}
}

func TestOriginSendWakeTextMentionsCardAndWithdrawWithoutBody(t *testing.T) {
	got := OriginSendWakeText("ix_pending_42", "Another message was sent to this chat at 14:20 (user, message_send).")
	for _, want := range []string{"ix_pending_42", "ask_user_withdraw", "14:20"} {
		if !strings.Contains(got, want) {
			t.Errorf("OriginSendWakeText missing %q: %q", want, got)
		}
	}
}

func TestInteractionEndedAndUserHandledResult(t *testing.T) {
	for status, want := range map[string]string{"resolved": "interaction ix_1 was already answered",
		"dismissed": "interaction ix_1 was dismissed", "expired": "interaction ix_1 expired",
		"cancelled": "interaction ix_1 was cancelled", "": "no pending interaction ix_1 (use agents_list)"} {
		if got := InteractionEnded("ix_1", status); got == nil || got.Error() != want {
			t.Errorf("InteractionEnded(%q) = %v, want %q", status, got, want)
		}
	}
	yes, no := true, false
	for want, res := range map[string]proto.Resolution{"allowed": {Allow: &yes}, "denied": {Allow: &no},
		"approved": {Approve: &yes}, "rejected": {Approve: &no}, "answered": {}} {
		if got := UserHandledResult(res); got != want {
			t.Errorf("UserHandledResult(%+v) = %q, want %q", res, got, want)
		}
	}
}

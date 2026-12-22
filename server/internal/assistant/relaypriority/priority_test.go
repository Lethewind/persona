package relaypriority

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseAndRank(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"normal", "", false},
		{" NORMAL ", "", false},
		{"urgent", Urgent, false},
		{" Urgent ", Urgent, false},
		{"p0", P0, false},
		{"P0", P0, false},
		{"high", "", true},
		{"critical", "", true},
		{"p1", "", true},
	} {
		got, err := Parse(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("Parse(%q) err = %v, wantErr = %v", tc.raw, err, tc.wantErr)
		}
		if tc.wantErr && !errors.Is(err, ErrInvalidPriority) {
			t.Fatalf("Parse(%q) err = %v, want ErrInvalidPriority", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("Parse(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if !(Rank(P0, false) == 0 && Rank("", true) == 0 && Rank(Urgent, false) == 1 && Rank("", false) == 2) {
		t.Fatalf("unexpected priority ranks: p0=%d owner=%d urgent=%d normal=%d",
			Rank(P0, false), Rank("", true), Rank(Urgent, false), Rank("", false))
	}
	if IsUrgent("", false) || !IsUrgent(Urgent, false) || !IsUrgent(P0, false) || !IsUrgent("", true) {
		t.Fatal("IsUrgent mismatch")
	}
	for _, tc := range []struct {
		tool     string
		priority string
		want     int
	}{
		{"conversation_send", P0, 0},
		{"conversation_send", " P0 ", 0},
		{"conversation_send", Urgent, 1},
		{"conversation_send", "Urgent", 1},
		{"conversation_send", Normal, 2},
		{"conversation_send", "", 2},
		{"conversation_send", "invalid", 2},
		{"supervise", "", 2},
		{"supervise", P0, 2},
		{"task_notice", Urgent, 2},
	} {
		if got := QueueTier(tc.tool, tc.priority); got != tc.want {
			t.Fatalf("QueueTier(%q, %q) = %d, want %d", tc.tool, tc.priority, got, tc.want)
		}
	}
}

func TestValidateRelayMatrix(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rawPriority   string
		interrupt     bool
		hasOwnerQuote bool
		fromMain      bool
		urgentEnabled bool
		wantNorm      string
		wantUrgent    bool
		wantInterject bool
		wantErr       error
	}{
		{
			name:          "default off normal request passes with zero effect",
			rawPriority:   "",
			urgentEnabled: false,
		},
		{
			name:          "default off urgent request keeps normal queue behavior",
			rawPriority:   "urgent",
			fromMain:      true,
			urgentEnabled: false,
			wantNorm:      Urgent,
			wantUrgent:    false,
			wantInterject: false,
		},
		{
			name:          "invalid priority fails closed even when switch is off",
			rawPriority:   "highest",
			urgentEnabled: false,
			wantErr:       ErrInvalidPriority,
		},
		{
			name:          "ordinary non-main cannot send p0 without owner quote",
			rawPriority:   "p0",
			urgentEnabled: true,
			wantErr:       ErrInterruptUnauthorized,
		},
		{
			name:          "ordinary non-main cannot send urgent without owner quote",
			rawPriority:   "urgent",
			urgentEnabled: true,
			wantErr:       ErrInterruptUnauthorized,
		},
		{
			name:          "ordinary non-main cannot interrupt even with urgent priority",
			rawPriority:   "urgent",
			interrupt:     true,
			urgentEnabled: true,
			wantErr:       ErrInterruptUnauthorized,
		},
		{
			name:          "interrupt without urgent priority fails closed even from main",
			rawPriority:   "normal",
			interrupt:     true,
			fromMain:      true,
			urgentEnabled: true,
			wantErr:       ErrInterruptRequiresUrgent,
		},
		{
			name:          "main urgent interrupt succeeds when switch is enabled",
			rawPriority:   "urgent",
			interrupt:     true,
			fromMain:      true,
			urgentEnabled: true,
			wantNorm:      Urgent,
			wantUrgent:    true,
			wantInterject: true,
		},
		{
			name:          "main urgent interrupt keeps normal queue behavior when switch is disabled",
			rawPriority:   "p0",
			interrupt:     true,
			fromMain:      true,
			urgentEnabled: false,
			wantNorm:      P0,
			wantUrgent:    false,
			wantInterject: false,
		},
		{
			name:          "non-main with verified owner quote may send p0 interrupt when enabled",
			rawPriority:   "p0",
			interrupt:     true,
			hasOwnerQuote: true,
			urgentEnabled: true,
			wantNorm:      P0,
			wantUrgent:    true,
			wantInterject: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			norm, urg, interject, err := ValidateRelay(tc.rawPriority, tc.interrupt, tc.hasOwnerQuote, tc.fromMain, tc.urgentEnabled)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if norm != tc.wantNorm || urg != tc.wantUrgent || interject != tc.wantInterject {
				t.Fatalf("got (%q, %v, %v), want (%q, %v, %v)", norm, urg, interject, tc.wantNorm, tc.wantUrgent, tc.wantInterject)
			}
		})
	}
}

func TestValidateA2AMatrix(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rawPriority     string
		ownerAuthorized bool
		interrupt       bool
		callerIsMain    bool
		callerIsDevice  bool
		wantNorm        string
		wantErr         error
	}{
		{"normal default", "", false, false, false, false, "", nil},
		{"invalid priority fails closed", "bogus", false, false, true, false, "", ErrInvalidPriority},
		{"ordinary session cannot spoof owner_authorized", "urgent", true, false, false, false, "", ErrOwnerAuthorizedForbidden},
		{"main may set owner_authorized and interrupt", "", true, true, true, false, "", nil},
		{"owner device may set owner_authorized and interrupt", "urgent", true, true, false, true, Urgent, nil},
		{"interrupt requires urgent or owner_authorized", "normal", false, true, true, false, "", ErrInterruptRequiresUrgent},
		{"ordinary session cannot interrupt with urgent", "urgent", false, true, false, false, "", ErrInterruptUnauthorized},
		{"main may interrupt with urgent", "urgent", false, true, true, false, Urgent, nil},
		{"p0 interrupt allowed", "p0", false, true, false, false, P0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateA2A(tc.rawPriority, tc.ownerAuthorized, tc.interrupt, tc.callerIsMain, tc.callerIsDevice)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.wantNorm {
				t.Fatalf("norm = %q, want %q", got, tc.wantNorm)
			}
		})
	}
}

func TestA2ABusyEligibleAndNextCheck(t *testing.T) {
	// Default off: never busy-eligible.
	if allow, intr := A2ABusyEligible(true, false, false, true, true, true, "claude", proto.StatusWorking, false); allow || intr {
		t.Fatalf("default off must not allow busy delivery: allow=%v intr=%v", allow, intr)
	}
	// PriorityQueue on for live Claude assistant allows front-queueing without interrupt.
	if allow, intr := A2ABusyEligible(true, true, false, false, true, true, "claude", proto.StatusWorking, false); !allow || intr {
		t.Fatalf("priorityQueue claude assistant: allow=%v intr=%v, want true/false", allow, intr)
	}
	// Non-Claude assistant without interrupt stays queued.
	if allow, intr := A2ABusyEligible(true, true, false, false, true, true, "agy", proto.StatusWorking, false); allow || intr {
		t.Fatalf("priorityQueue non-claude without interrupt: allow=%v intr=%v, want false/false", allow, intr)
	}
	// UrgentInterrupt on with interrupt: true on working session allows preemption.
	if allow, intr := A2ABusyEligible(true, false, true, true, true, true, "agy", proto.StatusWorking, false); !allow || !intr {
		t.Fatalf("urgentInterrupt working agy: allow=%v intr=%v, want true/true", allow, intr)
	}
	// Starting session is never interrupted.
	if allow, intr := A2ABusyEligible(true, true, true, true, true, true, "claude", proto.StatusWorking, true); allow || intr {
		t.Fatalf("starting session must not allow busy delivery: allow=%v intr=%v", allow, intr)
	}

	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	// Default-off queued task keeps next_check = nil.
	if next := A2ANextCheck(true, false, false, false, false, false, base, base, 0); next != nil {
		t.Fatalf("default-off queued next_check = %v, want nil", next)
	}
	// Queued task with alertMins schedules at created + alertMins.
	if next := A2ANextCheck(true, false, false, false, false, true, base, base.Add(time.Minute), 10); next == nil || !next.Equal(base.Add(10*time.Minute)) {
		t.Fatalf("queued alert next_check = %v, want %v", next, base.Add(10*time.Minute))
	}
	// Queued task with pending returning alert or urgent preemption schedules immediately (+1s).
	if next := A2ANextCheck(true, false, false, true, false, true, base, base.Add(time.Minute), 10); next == nil || !next.Equal(base.Add(time.Minute+time.Second)) {
		t.Fatalf("queued returning alert next_check = %v, want +1s", next)
	}
	if next := A2ANextCheck(true, false, false, false, true, false, base, base.Add(time.Minute), 0); next == nil || !next.Equal(base.Add(time.Minute+time.Second)) {
		t.Fatalf("queued urgent preempt next_check = %v, want +1s", next)
	}
}

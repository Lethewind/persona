package permissions

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
)

func TestAnOldClientCannotReachFullAccessUnconfirmed(t *testing.T) {
	for _, tier := range []string{dispatchcap.TierDefault, dispatchcap.TierAcceptEdits, dispatchcap.TierAuto} {
		var s Settings
		var watch *bool
		s.SetTier(tier, &watch)
		if err := s.SetDefaultMode(dispatchcap.TierFullAccess, false, &watch); !errors.Is(err, ErrConfirmRequired) || s.Tier() != tier || s.Autonomous() || *watch {
			t.Fatalf("%s: err %v, tier %s", tier, err, s.Tier())
		}
		if err := s.SetDefaultMode(dispatchcap.TierFullAccess, true, &watch); err != nil || s.Tier() != dispatchcap.TierFullAccess || !s.Autonomous() || !s.InSync(watch) {
			t.Fatalf("%s confirmed: err %v, tier %s", tier, err, s.Tier())
		}
	}
}

func TestNoTierModeWriteRequiresConfirmationOnlyForNewFullAccess(t *testing.T) {
	// A fresh profile with no tier and guided/empty orchestration: a new bypass write is refused until confirmed.
	var s Settings
	var watch *bool
	if err := s.SetDefaultMode(dispatchcap.TierFullAccess, false, &watch); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("new full access: err %v, want ErrConfirmRequired", err)
	}
	if s.DefaultMode() != "" || s.SavedTier() != "" || s.Autonomous() || watch != nil {
		t.Fatalf("refusal changed settings: mode=%q tier=%q autonomous=%v watch=%v", s.DefaultMode(), s.SavedTier(), s.Autonomous(), watch)
	}
	for _, mode := range []string{dispatchcap.TierDefault, dispatchcap.TierAcceptEdits, dispatchcap.TierAuto, "plan"} {
		if err := s.SetDefaultMode(mode, false, &watch); err != nil {
			t.Fatalf("ordinary mode %q refused: %v", mode, err)
		}
	}
	// A confirmed mode-only write persists just the mode: no tier, policy or watch derivation.
	if err := s.SetDefaultMode(dispatchcap.TierFullAccess, true, &watch); err != nil {
		t.Fatalf("confirmed full access: %v", err)
	}
	if s.DefaultMode() != dispatchcap.TierFullAccess || s.SavedTier() != "" || s.SavedPolicy() != "" ||
		s.Autonomous() || watch != nil || s.SavedReversible() != nil {
		t.Fatalf("confirmed write derived fields: mode=%q tier=%q policy=%q autonomous=%v watch=%v reversible=%v",
			s.DefaultMode(), s.SavedTier(), s.SavedPolicy(), s.Autonomous(), watch, s.SavedReversible())
	}
	// Re-saving the same stored full-access value needs no new confirmation.
	if err := s.SetDefaultMode(dispatchcap.TierFullAccess, false, &watch); err != nil {
		t.Fatalf("same-value re-save refused: %v", err)
	}
	// A downgrade is immediate, and reaching full access again is a new escalation.
	if err := s.SetDefaultMode(dispatchcap.TierDefault, false, &watch); err != nil {
		t.Fatalf("downgrade refused: %v", err)
	}
	if err := s.SetDefaultMode(dispatchcap.TierFullAccess, false, &watch); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("re-escalation after downgrade: err %v", err)
	}
	if err := s.SetDefaultMode(dispatchcap.TierFullAccess, true, &watch); err != nil || s.DefaultMode() != dispatchcap.TierFullAccess {
		t.Fatalf("confirmed re-escalation: err=%v mode=%q", err, s.DefaultMode())
	}

	// An old archive already storing bypass with guided policy keeps the value readable and re-savable unchanged,
	// without being treated as a tier or as autonomous.
	legacy := Settings{v: stored{DefaultPermissionMode: dispatchcap.TierFullAccess, OrchestrationPolicy: OrchestrationGuided}}
	var legacyWatch *bool
	if err := legacy.SetDefaultMode(dispatchcap.TierFullAccess, false, &legacyWatch); err != nil {
		t.Fatalf("legacy same-value re-save refused: %v", err)
	}
	if legacy.SavedTier() != "" || legacy.SavedPolicy() != OrchestrationGuided || legacy.Autonomous() || legacyWatch != nil {
		t.Fatalf("legacy archive was reconciled on a same-value write: %+v", legacy.v)
	}
	if err := legacy.SetDefaultMode(dispatchcap.TierDefault, false, &legacyWatch); err != nil {
		t.Fatalf("legacy downgrade refused: %v", err)
	}

	// Legacy autonomous policy already resolves to full access: the mode write is allowed, still without deriving fields.
	autonomous := Settings{v: stored{OrchestrationPolicy: OrchestrationAutonomous}}
	var autonomousWatch *bool
	if err := autonomous.SetDefaultMode(dispatchcap.TierFullAccess, false, &autonomousWatch); err != nil {
		t.Fatalf("autonomous legacy mode write refused: %v", err)
	}
	if autonomous.SavedTier() != "" || autonomous.SavedPolicy() != OrchestrationAutonomous || !autonomous.Autonomous() ||
		autonomousWatch != nil {
		t.Fatalf("autonomous write changed derived state: %+v", autonomous.v)
	}
}

func TestGuidedEndsFullAccessAndEverythingItDrove(t *testing.T) {
	var s Settings
	var watch *bool
	s.SetPolicy(OrchestrationAutonomous, &watch)
	if s.Tier() != dispatchcap.TierFullAccess || !*watch || !s.ApprovesReversible(false) || !s.InSync(watch) {
		t.Fatalf("autonomous: %+v", s)
	}
	s.SetPolicy(OrchestrationGuided, &watch)
	if s.Tier() != dispatchcap.TierDefault || *watch || s.ApprovesReversible(true) || s.Autonomous() || !s.InSync(watch) {
		t.Fatalf("guided: %+v", s)
	}
}

func TestASetTierDecidesOverWhatIsStored(t *testing.T) {
	s := Settings{v: stored{PermissionTier: dispatchcap.TierDefault, OrchestrationPolicy: OrchestrationAutonomous, DefaultPermissionMode: dispatchcap.TierFullAccess}}
	if s.Autonomous() || !s.SavedAutonomous() {
		t.Fatal("the policy in force and the stored one were mixed up")
	}
	if p := s.Projected(); p.SavedAutonomous() || p.DefaultMode() != dispatchcap.TierDefault {
		t.Fatalf("projected %+v", p)
	}
}

// The tier a change of the policy leaves is the one its writer leaves, for every state that can be stored.
func TestKeepsTierAsTheWriterDoes(t *testing.T) {
	tiers, kept := []string{"", "default", "acceptEdits", "auto", "bypassPermissions"}, 0
	for _, tier := range tiers {
		for _, mode := range append(tiers, "plan") {
			for _, policy := range []string{"", OrchestrationGuided, OrchestrationAutonomous} {
				for _, next := range []string{OrchestrationGuided, OrchestrationAutonomous} {
					before := state(tier, mode, policy, nil)
					after, watch := before, (*bool)(nil)
					after.SetPolicy(next, &watch)
					want := after.Tier() == before.Tier()
					if got := before.KeepsTier(OrchestrationPolicyKey, "set", json.RawMessage(`"`+next+`"`)); got != want {
						t.Errorf("tier %q, mode %q, policy %q set to %s: %v, want %v", tier, mode, policy, next, got, want)
					}
					if tier == dispatchcap.TierFullAccess && next == OrchestrationGuided && want {
						t.Error("full access outlives guided")
					}
					if want {
						kept++
					}
				}
			}
		}
	}
	var none Settings
	if kept == 0 || none.KeepsTier("assistant.agent_card_supervision", "set", json.RawMessage(`"guided"`)) ||
		none.KeepsTier(OrchestrationPolicyKey, "reset", nil) || none.KeepsTier(OrchestrationPolicyKey, "set", json.RawMessage(`{`)) {
		t.Error("another setting, another action or an unreadable value counts as one that keeps the tier")
	}
}

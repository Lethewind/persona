package entry

import "testing"

func TestClaimBirthChannel(t *testing.T) {
	cases := []struct {
		name string
		e    *Entry
		want string
	}{
		{"nil entry", nil, ""},
		{"about me", &Entry{Origin: SelfReport}, "about_me"},
		{"onboarding", &Entry{Origin: FromOnboarding}, "onboarding"},
		{"behavior", &Entry{Origin: Behavior}, ""},
		{"empty origin", &Entry{}, ""},
		{"assistant note", &Entry{Origin: OriginAssistantNote}, ""},
		{"legacy handwritten", &Entry{Origin: Handwritten}, ""},
		{"behavior with a trust level", &Entry{Origin: Behavior, TrustLevel: "user_confirmed"}, ""},
		{"seed, empty trust", &Entry{Origin: Seed}, "seed_confirmed"},
		{"seed, blank trust", &Entry{Origin: Seed, TrustLevel: "   "}, "seed_confirmed"},
		{"seed, confirmed", &Entry{Origin: Seed, TrustLevel: "user_confirmed"}, "seed_confirmed"},
		{"seed, confirmed with case and spaces", &Entry{Origin: Seed, TrustLevel: " User_Confirmed\t"}, "seed_confirmed"},
		{"seed, hypothesis", &Entry{Origin: Seed, TrustLevel: "hypothesis"}, "seed_other"},
		{"seed, hypothesis upper case", &Entry{Origin: Seed, TrustLevel: " HYPOTHESIS "}, "seed_other"},
		{"seed, unknown trust", &Entry{Origin: Seed, TrustLevel: "synth-unknown"}, "seed_other"},
		{"origin case is not folded", &Entry{Origin: Origin("Seed")}, ""},
	}
	for _, c := range cases {
		if got := ClaimBirthChannel(c.e); got != c.want {
			t.Errorf("%s: ClaimBirthChannel = %q, want %q", c.name, got, c.want)
		}
	}
}

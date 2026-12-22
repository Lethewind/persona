package entry

// ClaimBirthChannel is the raw birth channel (one of the ClaimBorn* values)
// of an entry's groups, as LegacyClaims and the writers take it: "about me"
// notes, first-run answers and imported seeds have one; every other origin,
// and a nil entry, has none (""). A seed counts as confirmed when its trust
// level normalizes to SeedTrustUserConfirmed, an empty level included; any
// other level (a hypothesis or an unknown value) is seed_other.
func ClaimBirthChannel(e *Entry) string {
	if e == nil {
		return ""
	}
	switch e.Origin {
	case SelfReport:
		return ClaimBornAboutMe
	case FromOnboarding:
		return ClaimBornOnboarding
	case Seed:
		if NormalizeSeedTrustLevel(e.TrustLevel) == SeedTrustUserConfirmed {
			return ClaimBornSeedConfirmed
		}
		return ClaimBornSeedOther
	}
	return ""
}

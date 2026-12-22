package main

import (
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	openSettingsAction  = "open_settings"
	steamSettingsURL    = "persona://settings/extensions/" + extensionID
	steamProfileSelfURL = "https://steamcommunity.com/my/"
	steamAPIKeyURL      = "https://steamcommunity.com/dev/apikey"
	steamPrivacyURL     = "https://steamcommunity.com/my/edit/settings"
)

func unavailablePage(t *text, issue problem) *wire.View {
	switch issue {
	case problemSetup:
		return setupGuidePage(t)
	case problemKeyRequiredForVanity:
		return vanityRecoveryPage(t)
	case problemPrivate, problemGameDetails:
		return privacyRecoveryPage(t, issue)
	case problemKey:
		return keyRejectedPage(t)
	case problemInvalidID:
		return invalidIDPage(t)
	default:
		return &wire.View{Title: "Steam", Sections: []wire.Section{{
			Title: t.overview,
			Items: []wire.Component{emptyWithIcon(t.message(issue, false), wire.NavIconInfo), button(t.refresh, "refresh")},
		}}}
	}
}

func setupGuidePage(t *text) *wire.View {
	return setupGuideView(t, "", false)
}

func setupGuideView(t *text, state string, withBack bool) *wire.View {
	g := t.guide
	introItems := make([]wire.Component, 0, 2)
	if withBack {
		introItems = append(introItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "setup-back",
			Title:  t.back,
			Action: &wire.Action{ID: "back"},
		})
	}
	introItems = append(introItems, wire.Component{
		Type:     wire.ComponentHeader,
		Key:      "setup-header",
		Title:    g.introTitle,
		Subtitle: g.introSubtitle,
		Badges: []wire.Badge{
			{Text: g.zeroSession, Tone: wire.TonePositive},
			{Text: g.readOnly, Color: "blue"},
		},
		Facts: []wire.Fact{
			{Label: g.tierNoKeyLabel, Value: g.tierNoKeyValue, Icon: wire.NavIconStar},
			{Label: g.tierWithKeyLabel, Value: g.tierWithKeyValue, Icon: wire.NavIconUnlock},
		},
	})
	intro := wire.Section{
		Key:       "setup-intro",
		Title:     g.introSection,
		Icon:      wire.NavIconShield,
		IconColor: "green",
		Span:      wire.SectionSpanFull,
		Link:      &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
		Items:     introItems,
	}

	step1 := wire.Section{
		Key:       "setup-step-1-sec",
		Title:     g.step1Section,
		Icon:      wire.NavIconPerson,
		IconColor: "blue",
		Items: []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-1",
				Title:     g.step1Title,
				Subtitle:  g.step1Detail,
				Icon:      wire.NavIconInfo,
				IconColor: "blue",
			},
			{
				Type:  wire.ComponentLink,
				Key:   "setup-link-profile",
				Title: g.linkProfile,
				URL:   steamProfileSelfURL,
			},
		},
	}

	step2 := wire.Section{
		Key:       "setup-step-2-sec",
		Title:     g.step2Section,
		Icon:      wire.NavIconUnlock,
		IconColor: "indigo",
		Items: []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-2-public",
				Title:     g.step2PublicTitle,
				Subtitle:  g.step2PublicDetail,
				Icon:      wire.NavIconStar,
				IconColor: "green",
				Badge:     &wire.Badge{Text: g.step2PublicBadge, Tone: wire.TonePositive},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-2-key",
				Title:     g.step2KeyTitle,
				Subtitle:  g.step2KeyDetail,
				Icon:      wire.NavIconShield,
				IconColor: "indigo",
				Badge:     &wire.Badge{Text: g.step2KeyBadge, Color: "indigo"},
			},
			{
				Type:  wire.ComponentLink,
				Key:   "setup-link-apikey",
				Title: g.linkAPIKey,
				URL:   steamAPIKeyURL,
			},
		},
	}

	step3 := wire.Section{
		Key:       "setup-step-3-sec",
		Title:     g.step3Section,
		Icon:      wire.NavIconLock,
		IconColor: "amber",
		Items: []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-3-public",
				Title:     g.step3PublicTitle,
				Subtitle:  g.step3PublicDetail,
				Icon:      wire.NavIconCheck,
				IconColor: "green",
				Badge:     &wire.Badge{Text: g.publicBadge, Tone: wire.TonePositive},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-3-playtime",
				Title:     g.step3PlayTitle,
				Subtitle:  g.step3PlayDetail,
				Icon:      wire.NavIconWarning,
				IconColor: "amber",
				Badge:     &wire.Badge{Text: g.important, Tone: wire.ToneCaution},
			},
			{
				Type:  wire.ComponentLink,
				Key:   "setup-link-privacy",
				Title: g.linkPrivacy,
				URL:   steamPrivacyURL,
			},
		},
	}

	step4 := wire.Section{
		Key:       "setup-step-4-sec",
		Title:     g.step4Section,
		Icon:      wire.NavIconSettings,
		IconColor: "blue",
		Footer:    t.message(problemSetup, false),
		Items: []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       "setup-step-4-settings",
				Title:     g.step4Title,
				Subtitle:  g.step4Detail,
				Icon:      wire.NavIconSettings,
				IconColor: "blue",
			},
			{
				Type:   wire.ComponentButton,
				Key:    "setup-open-settings",
				Title:  g.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "setup-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}

	return &wire.View{
		Title:    "Steam",
		Layout:   wire.LayoutColumns,
		State:    state,
		Sections: []wire.Section{intro, step1, step2, step3, step4},
	}
}

func publicOverviewSection(t *text) wire.Section {
	g := t.guide
	return wire.Section{
		Key:    "public-overview",
		Title:  t.overview,
		Link:   &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
		Footer: t.message(problemKeyRequired, false),
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "public-mode-header",
				Title:    g.publicTitle,
				Subtitle: g.publicSubtitle,
				Badges: []wire.Badge{
					{Text: g.publicActiveBadge, Tone: wire.TonePositive},
					{Text: g.zeroSession, Color: "blue"},
				},
			},
			aiComposeRow(t, t.overviewUI.recommend, gameRecommendAction),
			{
				Type:      wire.ComponentRow,
				Key:       "public-mode-unlock",
				Title:     g.publicUnlockTitle,
				Subtitle:  g.publicUnlockDetail,
				Icon:      wire.NavIconUnlock,
				IconColor: "indigo",
			},
			{
				Type:  wire.ComponentLink,
				Key:   "public-link-apikey",
				Title: g.linkAPIKey,
				URL:   steamAPIKeyURL,
			},
			{
				Type:  wire.ComponentLink,
				Key:   "public-link-privacy",
				Title: g.linkPrivacy,
				URL:   steamPrivacyURL,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "public-open-settings",
				Title:  g.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "public-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}
}

func vanityRecoveryPage(t *text) *wire.View {
	g := t.guide
	section := wire.Section{
		Title:     t.overview,
		Icon:      wire.NavIconWarning,
		IconColor: "amber",
		Footer:    t.message(problemKeyRequiredForVanity, false),
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "recovery-vanity-header",
				Title:    g.vanityTitle,
				Subtitle: g.vanitySubtitle,
				Badges:   []wire.Badge{{Text: g.actionNeeded, Tone: wire.ToneCaution}},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-vanity-opt-a",
				Title:     g.vanityOptATitle,
				Subtitle:  g.vanityOptADesc,
				Icon:      wire.NavIconPerson,
				IconColor: "green",
				Badge:     &wire.Badge{Text: g.vanityOptABadge, Tone: wire.TonePositive},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-vanity-opt-b",
				Title:     g.vanityOptBTitle,
				Subtitle:  g.vanityOptBDesc,
				Icon:      wire.NavIconUnlock,
				IconColor: "indigo",
				Badge:     &wire.Badge{Text: g.vanityOptBBadge, Color: "indigo"},
			},
			{
				Type:  wire.ComponentLink,
				Key:   "recovery-vanity-profile",
				Title: g.linkProfile,
				URL:   steamProfileSelfURL,
			},
			{
				Type:  wire.ComponentLink,
				Key:   "recovery-vanity-apikey",
				Title: g.linkAPIKey,
				URL:   steamAPIKeyURL,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-vanity-open-settings",
				Title:  g.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-vanity-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}
	return &wire.View{Title: "Steam", Sections: []wire.Section{section}}
}

func privacyChecklistItems(t *text, keyPrefix string) []wire.Component {
	g := t.guide
	return []wire.Component{
		{
			Type:      wire.ComponentRow,
			Key:       keyPrefix + "-profile",
			Title:     g.privacyProfileTitle,
			Subtitle:  g.privacyProfileDetail,
			Icon:      wire.NavIconPerson,
			IconColor: "amber",
			Badge:     &wire.Badge{Text: g.publicBadge, Tone: wire.ToneCaution},
		},
		{
			Type:      wire.ComponentRow,
			Key:       keyPrefix + "-games",
			Title:     g.privacyGamesTitle,
			Subtitle:  g.privacyGamesDetail,
			Icon:      wire.NavIconList,
			IconColor: "amber",
			Badge:     &wire.Badge{Text: g.publicBadge, Tone: wire.ToneCaution},
		},
		{
			Type:      wire.ComponentRow,
			Key:       keyPrefix + "-playtime",
			Title:     g.privacyPlaytimeTitle,
			Subtitle:  g.privacyPlaytimeDetail,
			Icon:      wire.NavIconWarning,
			IconColor: "amber",
			Badge:     &wire.Badge{Text: g.uncheckBadge, Tone: wire.ToneCaution},
		},
		{
			Type:  wire.ComponentLink,
			Key:   keyPrefix + "-link",
			Title: g.linkPrivacy,
			URL:   steamPrivacyURL,
		},
	}
}

func privacyRecoverySection(t *text, issue problem, keyPrefix string, includeRefresh bool) wire.Section {
	items := privacyChecklistItems(t, keyPrefix)
	if includeRefresh {
		items = append(items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    keyPrefix + "-refresh",
			Title:  t.refresh,
			Action: &wire.Action{ID: "refresh"},
		})
	}
	return wire.Section{
		Title:     t.guide.privacySectionTitle,
		Icon:      wire.NavIconLock,
		IconColor: "amber",
		Footer:    t.message(issue, false),
		Items:     items,
	}
}

func privacyRecoveryPage(t *text, issue problem) *wire.View {
	return &wire.View{
		Title:    "Steam",
		Sections: []wire.Section{privacyRecoverySection(t, issue, "recovery-privacy", true)},
	}
}

func keyRejectedPage(t *text) *wire.View {
	g := t.guide
	section := wire.Section{
		Title:     t.overview,
		Icon:      wire.NavIconWarning,
		IconColor: "red",
		Footer:    t.message(problemKey, false),
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "recovery-key-header",
				Title:    g.keyTitle,
				Subtitle: g.keySubtitle,
				Badges:   []wire.Badge{{Text: g.keyRejected, Tone: wire.ToneDanger}},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-key-check",
				Title:     g.keyCheckTitle,
				Subtitle:  g.keyCheckDetail,
				Icon:      wire.NavIconUnlock,
				IconColor: "amber",
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-key-settings",
				Title:     g.keySettingsTitle,
				Subtitle:  g.keySettingsDetail,
				Icon:      wire.NavIconSettings,
				IconColor: "blue",
			},
			{
				Type:  wire.ComponentLink,
				Key:   "recovery-key-link",
				Title: g.linkAPIKey,
				URL:   steamAPIKeyURL,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-key-open-settings",
				Title:  g.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-key-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}
	return &wire.View{Title: "Steam", Sections: []wire.Section{section}}
}

func invalidIDPage(t *text) *wire.View {
	g := t.guide
	section := wire.Section{
		Title:     t.overview,
		Icon:      wire.NavIconWarning,
		IconColor: "amber",
		Footer:    t.message(problemInvalidID, false),
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "recovery-id-header",
				Title:    g.invalidIDTitle,
				Subtitle: g.invalidIDSubtitle,
				Badges:   []wire.Badge{{Text: g.invalidID, Tone: wire.ToneCaution}},
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-id-formats",
				Title:     g.invalidIDFormatsTitle,
				Subtitle:  g.invalidIDFormatsDetail,
				Icon:      wire.NavIconPerson,
				IconColor: "blue",
			},
			{
				Type:      wire.ComponentRow,
				Key:       "recovery-id-settings",
				Title:     g.invalidIDSettingsTitle,
				Subtitle:  g.invalidIDSettingsDetail,
				Icon:      wire.NavIconSettings,
				IconColor: "blue",
			},
			{
				Type:  wire.ComponentLink,
				Key:   "recovery-id-link",
				Title: g.linkProfile,
				URL:   steamProfileSelfURL,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-id-open-settings",
				Title:  g.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "recovery-id-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}
	return &wire.View{Title: "Steam", Sections: []wire.Section{section}}
}

func compactIssueCard(t *text, issue problem, p *player) *wire.View {
	g := t.guide
	switch issue {
	case problemSetup:
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "card-setup",
					Title:     g.cardSetupTitle,
					Subtitle:  g.cardSetupDetail,
					Icon:      wire.NavIconSettings,
					IconColor: "blue",
					Badge:     &wire.Badge{Text: g.cardSetupBadge, Tone: wire.ToneNeutral},
				}},
			}},
		}
	case problemKeyRequiredForVanity:
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "card-vanity",
					Title:     g.cardVanityTitle,
					Subtitle:  g.cardVanityDetail,
					Icon:      wire.NavIconWarning,
					IconColor: "amber",
					Badge:     &wire.Badge{Text: g.cardVanityBadge, Tone: wire.ToneCaution},
				}},
			}},
		}
	case problemKey:
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "card-key",
					Title:     g.cardKeyTitle,
					Subtitle:  g.cardKeyDetail,
					Icon:      wire.NavIconWarning,
					IconColor: "red",
					Badge:     &wire.Badge{Text: g.cardKeyBadge, Tone: wire.ToneDanger},
				}},
			}},
		}
	case problemInvalidID:
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "card-invalid-id",
					Title:     g.cardInvalidIDTitle,
					Subtitle:  g.cardInvalidIDDetail,
					Icon:      wire.NavIconWarning,
					IconColor: "amber",
					Badge:     &wire.Badge{Text: g.cardInvalidIDBadge, Tone: wire.ToneCaution},
				}},
			}},
		}
	case problemCountry:
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "card-country",
					Title:     g.cardCountryTitle,
					Subtitle:  g.cardCountryDetail,
					Icon:      wire.NavIconWarning,
					IconColor: "amber",
					Badge:     &wire.Badge{Text: g.cardCountryBadge, Tone: wire.ToneCaution},
				}},
			}},
		}
	case problemPrivate:
		name := t.status
		if p != nil && p.Name != "" {
			name = p.Name
		}
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "card-private",
			Title:    name,
			Subtitle: t.presence(p),
			Badge:    &wire.Badge{Text: g.privateBadge, Tone: wire.ToneCaution},
		}
		if p != nil {
			row.Avatar = playerAvatar(p, name)
		} else {
			row.Icon = wire.NavIconLock
			row.IconColor = "amber"
		}
		return &wire.View{
			Title: t.overview,
			Sections: []wire.Section{{
				Footer: g.cardPrivateFooter,
				Items:  []wire.Component{row},
			}},
			RefreshAfter: int(presenceTTL.Seconds()),
		}
	default:
		if p == nil && issue != "" {
			return &wire.View{
				Title: t.overview,
				Sections: []wire.Section{{
					Items: []wire.Component{{
						Type:      wire.ComponentRow,
						Key:       "card-unavailable",
						Title:     t.unknown,
						Subtitle:  t.message(issue, false),
						Icon:      wire.NavIconInfo,
						IconColor: "gray",
					}},
				}},
				RefreshAfter: int(presenceTTL.Seconds()),
			}
		}
		return nil
	}
}

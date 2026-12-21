package externalsources_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestRepairDestinationsAreAbsoluteInRenderedSnapshot(t *testing.T) {
	const web = "https://hub.example"
	cases := []struct {
		name     string
		incident connectorwire.SyncIncident
		wantPath string
	}{
		{name: "connector", incident: connectorwire.SyncIncident{Category: "connector"},
			wantPath: "/settings?tab=sources"},
		{name: "mail behind", incident: connectorwire.SyncIncident{Category: connectorwire.SyncCategoryMail},
			wantPath: "/settings?tab=sources"},
		{name: "mail reconnect", incident: connectorwire.SyncIncident{Category: connectorwire.SyncCategoryMail,
			Health: connectorwire.SyncHealth{State: connectorwire.SyncReconnect}},
			wantPath: "/settings?tab=connectors&connector=mail"},
		{name: "lark", incident: connectorwire.SyncIncident{Category: connectorwire.SyncCategoryLark},
			wantPath: "/settings?tab=connectors&connector=feishu-bot"},
		{name: "subscription", incident: connectorwire.SyncIncident{Category: connectorwire.SyncCategorySubscription},
			wantPath: "/settings?tab=sources"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.incident.Source = "private-source"
			tc.incident.Health.Subject = "private@example.com"
			tc.incident.Health.Code = "private-upstream-detail"
			want := web + tc.wantPath
			if got := externalsources.RepairURL(tc.incident, web); got != want {
				t.Fatalf("RepairURL = %q, want %q", got, want)
			}
			copyText := externalsources.Copy("en", tc.incident, web)
			if !strings.Contains(copyText, want) {
				t.Fatalf("copy lacks absolute repair URL %q: %q", want, copyText)
			}
			rendered := prompts.RenderSnapshot(prompts.Snapshot{
				Now: time.Now(), SourceSyncHeading: "Source sync", SourceSync: []string{copyText},
			})
			if !strings.Contains(rendered, want) {
				t.Fatalf("rendered radar entry lacks %q: %s", want, rendered)
			}
			for _, private := range []string{"private-source", "private@example.com", "private-upstream-detail"} {
				if strings.Contains(rendered, private) {
					t.Fatalf("rendered entry disclosed %q: %s", private, rendered)
				}
			}
		})
	}
}

func TestNotificationLinkStaysPushLinkOK(t *testing.T) {
	link := deeplink.Settings("", "")
	if link != "/settings" || !assistantwire.PushLinkOK(link) {
		t.Fatalf("notification link %q would be dropped by PushLinkOK", link)
	}
	for _, delivered := range []string{
		"https://hub.example/settings?tab=sources",
		"persona://open/settings?tab=sources",
	} {
		if assistantwire.PushLinkOK(delivered) {
			t.Fatalf("test premise changed: absolute/query link %q unexpectedly accepted", delivered)
		}
	}
}

func TestRepairURLFallsBackToAppDeepLink(t *testing.T) {
	incident := connectorwire.SyncIncident{Category: connectorwire.SyncCategoryLark}
	if got, want := externalsources.RepairURL(incident, ""), "persona://open/settings?tab=connectors&connector=feishu-bot"; got != want {
		t.Fatalf("RepairURL = %q, want %q", got, want)
	}
}

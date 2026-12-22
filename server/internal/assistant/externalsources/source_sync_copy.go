// Source-sync radar copy with resolvable repair links.
package externalsources

import (
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
)

type destination struct {
	category, repair, reconnect, path string
}

func destinationFor(incident connectorwire.SyncIncident) destination {
	d := destination{category: "source-sync.connector", repair: "source-sync.inbox_settings",
		reconnect: "source-sync.reconnect", path: deeplink.Settings("sources", "")}
	switch incident.Category {
	case connectorwire.SyncCategoryMail:
		d.category = "source-sync.mail"
		if incident.Health.State == connectorwire.SyncReconnect {
			d.repair = "source-sync.mail_settings"
			d.path = deeplink.Settings("connectors", "mail")
		}
	case connectorwire.SyncCategoryLark:
		d.category, d.repair, d.reconnect = "source-sync.lark", "source-sync.lark_settings", "source-sync.lark_reconnect"
		d.path = deeplink.Settings("connectors", "feishu-bot")
	case connectorwire.SyncCategorySubscription:
		d.category = "source-sync.subscription"
	}
	return d
}

// RepairPath is the category-specific settings destination inside the web app.
func RepairPath(incident connectorwire.SyncIncident) string {
	return destinationFor(incident).path
}

// RepairURL is an absolute hub web link when its public address is known, and
// otherwise the app-link contract that native clients can resolve.
func RepairURL(incident connectorwire.SyncIncident, web string) string {
	path := RepairPath(incident)
	if link := deeplink.Web(web, path); link != "" {
		return link
	}
	return deeplink.App(path)
}

// Copy renders only the category and health state. Source identifiers,
// subjects and upstream error codes never enter this text.
func Copy(lang i18n.Lang, incident connectorwire.SyncIncident, web string) string {
	d := destinationFor(incident)
	key := "source-sync.behind"
	if incident.Health.State == connectorwire.SyncReconnect {
		key = d.reconnect
	}
	entry := deeplink.Web(web, d.path)
	if entry == "" {
		entry = deeplink.App(d.path)
	}
	return i18n.T(lang, key, i18n.Args{"source": i18n.T(lang, d.category), "repair": i18n.T(lang, d.repair), "entry": entry})
}

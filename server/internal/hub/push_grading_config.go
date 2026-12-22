// push_grading_config.go is the hub-root seam for the pure push-grading configuration model.
// The parse/merge/validation/serialization rules live in internal/hub/pushburst/grading_config.go
// (a library with no Hub, Store or I/O dependency); this file only keeps the historical lowercase
// names as aliases and one-line adapters so the hub's store, layer and HTTP wiring stay unchanged.
package hub

import (
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

type (
	pushGradingOption[T any]    = pushburst.Option[T]
	pushGradingConfig           = pushburst.GradingConfig
	pushGradingActionsConfig    = pushburst.GradingActionsConfig
	pushGradingNotifyUserConfig = pushburst.GradingNotifyUserConfig
	pushGradingCardsConfig      = pushburst.GradingCardsConfig
	pushGradingActions          = pushburst.GradingActions
	pushGradingNotifyUser       = pushburst.GradingNotifyUser
	pushGradingCards            = pushburst.GradingCards
	pushGradingEffective        = pushburst.GradingEffective
)

func defaultPushGradingEffective() pushGradingEffective {
	return pushburst.DefaultEffective()
}

func parsePushGradingConfig(raw []byte) (pushGradingConfig, error) {
	return pushburst.ParseConfig(raw)
}

func resolvePushGrading(base, layer *pushGradingConfig, layerSource string) pushGradingEffective {
	return pushburst.Resolve(base, layer, layerSource)
}

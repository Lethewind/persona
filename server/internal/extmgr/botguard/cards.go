package botguard

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
)

// The platform echoes the card action's own value. Only a first tenure
// accepts unmarked legacy actions. A hand-back always stamps fresh cards.
func CurrentCard(a *botcard.CardAction, held capabilitywire.Tenure) bool {
	if held.Owner != capabilitywire.OwnerBuiltin {
		return false
	}
	stamp, _ := a.Action.Value["tenure"].(string)
	if held == capabilitywire.FirstTenure() {
		return stamp == ""
	}
	return stamp == strconv.FormatInt(held.Generation, 10)
}

func MarkCard(raw string, held capabilitywire.Tenure) string {
	if held.Generation <= 1 {
		return raw
	}
	var doc any
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return raw
	}
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				visit(child)
			}
		case map[string]any:
			if action, ok := v["value"].(map[string]any); ok {
				if action["a"] != nil || action["_menu"] != nil {
					action["tenure"] = strconv.FormatInt(held.Generation, 10)
				}
			}
			for _, child := range v {
				visit(child)
			}
		}
	}
	visit(doc)
	out, _ := json.Marshal(doc)
	return string(out)
}

// UpdateCard retries only a definite content rejection, never an unknown delivery or an invalid target.
func UpdateCard(ctx context.Context, api botport.Client, id, kind, card string, logf func(string, ...any)) error {
	// A message this hub sent as a text/rich-text fallback is not a card: the PATCH below would
	// answer 230001 "This message is NOT a card" and the content/button retries could not fix it.
	// Fail with that target-type error locally so callers post a fresh card instead.
	if kind != "" && kind != botcard.TypeInteractive {
		logf("bots: card update skipped for known %s message %s; a fresh card is needed", kind, id)
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card"}
	}

	err := api.UpdateCard(ctx, id, card)
	if err != nil && botcard.NotCard(err) {
		// Feishu knows the target is not a card even though the hub's ring does not (a restart
		// or an evicted kind): target-type, never strip/retry content or buttons.
		logf("bots: card update targets a non-card message %s (code=%d: %v); a fresh card is needed",
			id, botcard.ErrorCode(err), err)
		return err
	}
	if err != nil && botcard.CardRejected(err) {
		if strippedImg, ok := botcard.StripImages(card); ok {
			logf("bots: card update refused (code=%d: %v); retrying without images", botcard.ErrorCode(err), err)
			card = strippedImg
			err = api.UpdateCard(ctx, id, card)
		}
	}
	if err != nil && botcard.CardRejected(err) {
		if stripped, ok := botcard.StripLinkButtons(card); ok {
			logf("bots: card update refused (code=%d: %v); retrying without link buttons", botcard.ErrorCode(err), err)
			err = api.UpdateCard(ctx, id, stripped)
		}
	}
	return err
}

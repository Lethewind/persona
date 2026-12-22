// Package larkgate adapts the Lark CLI classifier to the node's gate port.
// The node applies session and owner restrictions to these inputs.
//
//persona:layer library
package larkgate

import (
	"strings"

	rules "github.com/nwverse/persona/server/extensions/lark/larkgate"
)

// Promote the classification methods without exposing the classifier as a field.
type classifier = rules.Classifier

// Gate supplies the classifier and the host's shortcut policy to larkgateport.Gate.
type Gate struct{ classifier }

// New returns a stateless gate for the Lark node registration.
func New() *Gate { return &Gate{} }

// CLIBotOutbound limits the bot exception to the two documented IM shortcuts.
// The actor flag by itself never exempts a raw API call, mail or a comment.
func (g *Gate) CLIBotOutbound(path string, args []string) bool {
	return (path == "/im/+messages-send" || path == "/im/+messages-reply") && g.CLIBotActor(args)
}

// CLIBypassSafe supplies the CLI risk input to the node's access decision.
func (g *Gate) CLIBypassSafe(path, risk string, args []string) bool {
	if g.CLIRead("CLI", risk) {
		return true
	}
	if _, boundary, ok := g.ClassifyAction("CLI", path); ok && boundary != rules.BoundaryOrdinary {
		return boundary == rules.BoundaryOutbound && g.CLIBotOutbound(path, args)
	}
	lower := strings.ToLower(path)
	if lower != path {
		if _, boundary, ok := g.ClassifyAction("CLI", lower); ok && boundary != rules.BoundaryOrdinary {
			return boundary == rules.BoundaryOutbound && g.CLIBotOutbound(path, args)
		}
	}
	if g.IsOutboundEmit("CLI", path) || (lower != path && g.IsOutboundEmit("CLI", lower)) {
		return g.CLIBotOutbound(path, args)
	}
	return risk == "write"
}

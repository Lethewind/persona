package models

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A model_route failure ("Unknown model ID: X", #35897) is evidence against the one model that could not be routed,
// not against the channel: the same launcher still starts a different model it lists. The record keeps that model
// (RouteModel) so the gates that know which model a start asks for can let another one through; a gate that does
// not know (a start on the launcher's default, which is what a check runs) still finds the launcher unusable.

// failedRouteModel is the model a model_route failure names: the one the result says it ran, else the one the raw
// error's last "Unknown model ID:" line names (routeModelID). "" when neither says for certain: the failure then holds
// against the whole launcher. The raw error, not the one-line summary the record keeps, is read: the summary joins the
// error with the next line of detail, which would read as part of the id (#35918 review).
func failedRouteModel(model, rawErr string) string {
	if m := strings.TrimSpace(model); m != "" {
		return m
	}
	const marker = "unknown model id:"
	lines := strings.Split(textfmt.StripTerminalEscapes(rawErr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if j := strings.Index(strings.ToLower(lines[i]), marker); j >= 0 {
			return routeModelID(lines[i][j+len(marker):])
		}
	}
	return ""
}

// routeModelID is the model id that opens rest, the words after "Unknown model ID:" on their line: a quoted id, else
// the words up to the first sentence break (". ", "; ", ", ", " - "). An id is one token, or a display label whose
// every later word starts with a capital, a digit or "(" ("Gemini 4 Neon (Medium)"); anything else ("gemini-x see
// logs", an unclosed quote) is no id for certain, and "" makes the failure the launcher's.
func routeModelID(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return ""
	}
	if q := rest[0]; q == '"' || q == '\'' || q == '`' {
		end := strings.IndexByte(rest[1:], q)
		if end < 0 {
			return ""
		}
		return plausibleRouteModel(strings.TrimSpace(rest[1:1+end]), true)
	}
	for _, brk := range []string{". ", "; ", ", ", " - ", "\t"} {
		if i := strings.Index(rest, brk); i >= 0 {
			rest = rest[:i]
		}
	}
	return plausibleRouteModel(strings.TrimRight(strings.TrimSpace(rest), ".,;:"), false)
}

// plausibleRouteModel is id when it reads as a model id or label (routeModelID), else "". Quotes say where a quoted
// id ends, so its words need no capitals.
func plausibleRouteModel(id string, quoted bool) string {
	if id == "" || utf8.RuneCountInString(id) > 80 {
		return ""
	}
	for _, r := range id {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_.:/()[]@+", r) {
			return ""
		}
	}
	words := strings.Fields(id)
	for i := 1; i < len(words) && !quoted; i++ {
		if r, _ := utf8.DecodeRuneInString(words[i]); !unicode.IsUpper(r) && !unicode.IsDigit(r) && r != '(' {
			return ""
		}
	}
	return strings.Join(words, " ")
}

// nextRouteModel is what a record keeps after a result of kind on it: the failing model (RouteModel) while every
// model_route failure in a row names the same one, else wide (RouteWide: the whole launcher) once two different
// models fail to route or a failure names none, and stays wide until something other than a model_route failure is
// recorded. A failing model_route record from before RouteWide that names no model takes the next failure's model.
func nextRouteModel(old LauncherHealth, kind string, r HealthResult, rawErr string) (model string, wide bool) {
	if r.Ok || kind != ErrKindModelRoute {
		return "", false
	}
	model = failedRouteModel(r.Model, rawErr)
	if model == "" {
		return "", true
	}
	if old.Kind == ErrKindModelRoute && old.Failing() {
		if old.RouteWide || old.RouteModel != "" && !proto.SameLauncherModel(old.RouteModel, model) {
			return "", true
		}
	}
	return model, false
}

// RouteModelOnly reports whether r fails only on its RouteModel: a failing model_route record that names the model.
func (r LauncherHealth) RouteModelOnly() bool {
	return r.Kind == ErrKindModelRoute && r.RouteModel != "" && r.Failing()
}

// routeSpares reports whether r's model_route failure leaves model on launcher usable: model is named and is neither
// the model that failed to route nor one of that model's known aliases on the launcher.
func (c *Component) routeSpares(ctx context.Context, r LauncherHealth, machine, launcher, model string) bool {
	model = strings.TrimSpace(model)
	if !r.RouteModelOnly() || model == "" {
		return false
	}
	if proto.SameLauncherModel(model, r.RouteModel) {
		return false
	}
	return !modelsMatch(model, r.RouteModel, c.LauncherModelAliases(ctx, machine, launcher, model),
		c.LauncherModelAliases(ctx, machine, launcher, r.RouteModel))
}

// LauncherUnusableFor is LauncherUnusable for a start that asks for model ("" for the launcher's default): a
// model_route failure on another model leaves it usable; any other failure is the launcher's (#35897).
func (c *Component) LauncherUnusableFor(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	r, bad := c.LauncherUnusable(ctx, machine, launcher)
	if bad && c.routeSpares(ctx, r, machine, launcher, model) {
		return r, false
	}
	return r, bad
}

// LauncherUnusableNowFor is LauncherUnusableNow for a start that asks for model: a model_route failure on another
// model neither refuses it nor spends a probe on the launcher's default.
func (c *Component) LauncherUnusableNowFor(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	if r, bad := c.LauncherUnusableFor(ctx, machine, launcher, model); !bad {
		return r, false
	}
	r, bad := c.LauncherUnusableNow(ctx, machine, launcher)
	if bad && c.routeSpares(ctx, r, machine, launcher, model) {
		return r, false
	}
	return r, bad
}

// dropSparedRouteFlags leaves out of a launch's unhealthy flags those whose every failing record is a model_route
// failure on a model other than model ("": nothing is left out).
func (c *Component) dropSparedRouteFlags(ctx context.Context, d ExecDecl, flags []assistantwire.LaunchMachineFlagInput, model string) []assistantwire.LaunchMachineFlagInput {
	if strings.TrimSpace(model) == "" || len(flags) == 0 {
		return flags
	}
	spared := func(f assistantwire.LaunchMachineFlagInput) bool {
		routes, found := d.unhealthyPairRoutes[f.Machine], false
		for i, pair := range d.unhealthyPairs[f.Machine] {
			if pair != [2]string{f.Runtime, f.Channel} {
				continue
			}
			if i >= len(routes) || !c.routeSpares(ctx, routes[i], f.Machine, routes[i].Launcher, model) {
				return false
			}
			found = true
		}
		return found
	}
	return slices.DeleteFunc(slices.Clone(flags), spared)
}

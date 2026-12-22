package runtimeextras

import (
	"bufio"
	"cmp"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CursorModelList parses `cursor-agent models` output ("<id> - <display name> [(current, default)]") and folds
// multi-level effort variants into one row per base model (keeping -fast tracks as their own folded row).
func CursorModelList(out []byte) ([]proto.AgentModel, error) {
	type rawEntry struct {
		id        string
		name      string
		isCurrent bool
		isDefault bool
	}
	clean := textfmt.StripTerminalEscapes(string(out))
	var raw []rawEntry
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(clean))
	for sc.Scan() {
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			switch r {
			case '\u200b', '\u200c', '\u200d', '\ufeff':
				return -1
			default:
				return r
			}
		}, sc.Text()))
		if line == "" || strings.EqualFold(line, "Available models") || strings.HasPrefix(line, "Tip:") {
			continue
		}
		if strings.EqualFold(line, "No models available for this account.") {
			return nil, errors.New("Cursor CLI has no models available for this account")
		}
		body, isCurrent, isDefault := cutCursorModelTags(line)
		id, name, hasSep := strings.Cut(body, " - ")
		if hasSep {
			id, name = strings.TrimSpace(id), strings.TrimSpace(name)
		} else if strings.IndexFunc(body, unicode.IsSpace) >= 0 {
			continue
		} else {
			id, name = body, body
		}
		if !proto.ValidModelID(id) || seen[id] {
			continue
		}
		seen[id] = true
		raw = append(raw, rawEntry{id: id, name: cmp.Or(name, id), isCurrent: isCurrent, isDefault: isDefault})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("Cursor CLI model catalog returned no models")
	}

	explicitGroups := map[string]int{}
	for _, r := range raw {
		if gid, eff, _ := splitCursorModelVariant(r.id); eff != "" {
			explicitGroups[gid]++
		}
	}
	type groupItem struct {
		rawEntry
		effort string
	}
	type modelGroup struct {
		id    string
		fast  bool
		items []groupItem
	}
	groups := map[string]*modelGroup{}
	var order []string
	for _, r := range raw {
		gid, eff, fast := splitCursorModelVariant(r.id)
		if eff != "" && explicitGroups[gid] == 1 && !slices.ContainsFunc(raw, func(o rawEntry) bool { return o.id == gid }) {
			// A single level-like ID with no sibling variants stays a standalone model.
			gid, eff = r.id, ""
		} else if eff == "" && explicitGroups[r.id] > 0 {
			// A bare base ID alongside explicit level variants (e.g. gpt-5.3-codex) stands for medium.
			gid, eff = r.id, "medium"
		}
		g := groups[gid]
		if g == nil {
			g = &modelGroup{id: gid, fast: fast}
			groups[gid] = g
			order = append(order, gid)
		}
		g.items = append(g.items, groupItem{rawEntry: r, effort: eff})
	}

	uiEfforts := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	models := make([]proto.AgentModel, 0, len(order))
	currentIdx, defaultIdx := -1, -1
	for _, gid := range order {
		g := groups[gid]
		idx := len(models)
		hasCur := slices.ContainsFunc(g.items, func(it groupItem) bool { return it.isCurrent })
		hasDef := slices.ContainsFunc(g.items, func(it groupItem) bool { return it.isDefault })
		if hasCur && currentIdx < 0 {
			currentIdx = idx
		}
		if hasDef && defaultIdx < 0 {
			defaultIdx = idx
		}
		if len(g.items) == 1 && g.items[0].effort == "" {
			it := g.items[0]
			models = append(models, proto.AgentModel{ID: it.id, Name: it.name})
			continue
		}
		effortModels := make(map[string]string, len(g.items))
		var aliases []string
		activeEffort := ""
		for _, it := range g.items {
			if it.effort != "" && effortModels[it.effort] == "" {
				effortModels[it.effort] = it.id
			}
			if it.id != gid && !slices.Contains(aliases, it.id) {
				aliases = append(aliases, it.id)
			}
			if it.isCurrent && it.effort != "" && slices.Contains(uiEfforts, it.effort) {
				activeEffort = it.effort
			} else if activeEffort == "" && it.isDefault && it.effort != "" && slices.Contains(uiEfforts, it.effort) {
				activeEffort = it.effort
			}
		}
		var efforts []string
		var effortOptions []proto.ModelEffortOption
		for _, level := range uiEfforts {
			if concrete := effortModels[level]; concrete != "" {
				efforts = append(efforts, level)
				effortOptions = append(effortOptions, proto.ModelEffortOption{ID: proto.EffortID(level), Model: concrete})
			}
		}
		defEffort := activeEffort
		if defEffort == "" && len(efforts) > 0 {
			switch {
			case slices.Contains(efforts, "high"):
				defEffort = "high"
			case slices.Contains(efforts, "medium"):
				defEffort = "medium"
			default:
				defEffort = efforts[len(efforts)-1]
			}
		}
		models = append(models, proto.AgentModel{
			ID:            gid,
			Name:          stripCursorEffortName(g.items[0].name, g.fast),
			Efforts:       efforts,
			DefaultEffort: defEffort,
			EffortOptions: effortOptions,
			EffortModels:  effortModels,
			Aliases:       aliases,
		})
	}
	if currentIdx >= 0 {
		models[currentIdx].Default = true
	} else if defaultIdx >= 0 {
		models[defaultIdx].Default = true
	}
	return models, nil
}

func splitCursorModelVariant(id string) (groupID, effort string, fast bool) {
	stem := id
	if base, ok := strings.CutSuffix(stem, "-fast"); ok && base != "" {
		fast, stem = true, base
	}
	for _, suf := range []struct{ raw, norm string }{
		{"extra-high", "xhigh"},
		{"minimal", "minimal"},
		{"medium", "medium"},
		{"xhigh", "xhigh"},
		{"none", "none"},
		{"high", "high"},
		{"low", "low"},
		{"max", "max"},
	} {
		if base, ok := strings.CutSuffix(stem, "-"+suf.raw); ok && base != "" {
			if fast {
				return base + "-fast", suf.norm, true
			}
			return base, suf.norm, false
		}
	}
	return id, "", fast
}

func stripCursorEffortName(name string, fast bool) string {
	s := strings.TrimSpace(name)
	hadFast := false
	if fast && len(s) > 5 && strings.EqualFold(s[len(s)-5:], " fast") {
		hadFast = true
		s = strings.TrimSpace(s[:len(s)-5])
	}
	lower := strings.ToLower(s)
	for _, tail := range []string{" extra high", " xhigh", " minimal", " medium", " high", " low", " none", " max"} {
		if strings.HasSuffix(lower, tail) && len(s) > len(tail) {
			s = strings.TrimSpace(s[:len(s)-len(tail)])
			break
		}
	}
	if (fast || hadFast) && (len(s) < 5 || !strings.EqualFold(s[len(s)-5:], " fast")) {
		s += " Fast"
	}
	return cmp.Or(s, name)
}

func cutCursorModelTags(line string) (body string, isCurrent, isDefault bool) {
	open := strings.LastIndex(line, " (")
	if open <= 0 || !strings.HasSuffix(line, ")") || open+2 == len(line)-1 {
		return line, false, false
	}
	for part := range strings.SplitSeq(line[open+2:len(line)-1], ",") {
		switch strings.TrimSpace(part) {
		case "current":
			isCurrent = true
		case "default":
			isDefault = true
		default:
			return line, false, false
		}
	}
	return strings.TrimSpace(line[:open]), isCurrent, isDefault
}

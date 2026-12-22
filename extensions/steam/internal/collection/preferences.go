package collection

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type Preferences struct {
	Likes        []string `json:"likes,omitempty"`
	Avoid        []string `json:"avoid,omitempty"`
	HardExcludes []string `json:"hard_excludes,omitempty"`
}

type GlobalPreferences Preferences
type CollectionPreferences Preferences
type SessionConstraints Preferences

type Rule string

const (
	Like    Rule = "like"
	Avoid   Rule = "avoid"
	Exclude Rule = "exclude"
	maxTags      = 32
)

type RuleChange struct {
	Rule   Rule   `json:"rule"`
	Tag    string `json:"tag"`
	Remove bool   `json:"remove,omitempty"`
}

func normalize(tag string) string { return strings.ToLower(strings.TrimSpace(tag)) }

func (prefs *Preferences) prefer(tag string, like bool) {
	if tag == "" || slices.Contains(prefs.HardExcludes, tag) {
		return
	}
	preferred, other := &prefs.Likes, &prefs.Avoid
	if !like {
		preferred, other = other, preferred
	}
	*other = slices.DeleteFunc(*other, func(value string) bool { return value == tag })
	if !slices.Contains(*preferred, tag) {
		*preferred = append(*preferred, tag)
	}
}

func Resolve(global GlobalPreferences, scene CollectionPreferences, session SessionConstraints) Preferences {
	layers := []Preferences{Preferences(global), Preferences(scene), Preferences(session)}
	var result Preferences
	for _, layer := range layers {
		for _, raw := range layer.HardExcludes {
			if tag := normalize(raw); tag != "" && !slices.Contains(result.HardExcludes, tag) {
				result.HardExcludes = append(result.HardExcludes, tag)
			}
		}
	}
	for _, layer := range layers {
		for _, tag := range layer.Likes {
			result.prefer(normalize(tag), true)
		}
		for _, tag := range layer.Avoid {
			result.prefer(normalize(tag), false)
		}
	}
	return result
}

func (prefs Preferences) change(edit RuleChange, actor Authority) (Preferences, string, error) {
	tag := normalize(edit.Tag)
	if !validText(tag, 48) {
		return prefs, "", errors.New("invalid preference tag")
	}
	var tags *[]string
	switch edit.Rule {
	case Like:
		tags = &prefs.Likes
	case Avoid:
		tags = &prefs.Avoid
	case Exclude:
		if !actor.User || !actor.Confirmed {
			return prefs, "", ErrConfirmation
		}
		tags = &prefs.HardExcludes
	default:
		return prefs, "", errors.New("unknown preference rule")
	}
	verb := "Add"
	index := slices.Index(*tags, tag)
	if edit.Remove {
		if index < 0 {
			return prefs, "", errors.New("preference not found")
		}
		*tags = slices.Delete(slices.Clone(*tags), index, index+1)
		verb = "Remove"
	} else {
		if index >= 0 || len(*tags) >= maxTags {
			return prefs, "", errors.New("duplicate or excess preference")
		}
		if edit.Rule == Exclude {
			*tags = append(slices.Clone(*tags), tag)
		} else {
			if slices.Contains(prefs.HardExcludes, tag) {
				return prefs, "", errors.New("tag is excluded")
			}
			prefs.Likes, prefs.Avoid = slices.Clone(prefs.Likes), slices.Clone(prefs.Avoid)
			prefs.prefer(tag, edit.Rule == Like)
		}
	}
	return prefs, fmt.Sprintf("%s %s rule %q", verb, edit.Rule, tag), nil
}

func ApplyGlobal(current GlobalPreferences, edit RuleChange, actor Authority) (GlobalPreferences, workspace.ChangeSummary, error) {
	if !actor.User {
		return current, workspace.ChangeSummary{}, ErrConfirmation
	}
	next, description, err := Preferences(current).change(edit, actor)
	if err != nil {
		return current, workspace.ChangeSummary{}, err
	}
	return GlobalPreferences(next), workspace.ChangeSummary{ChangedIDs: []workspace.ObjectID{"global"}, Summary: description}, nil
}

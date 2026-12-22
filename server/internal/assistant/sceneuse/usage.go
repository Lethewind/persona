package sceneuse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Using information by its categories and the scene it goes to (#13246, docs/assistant/health.md "Using information
// by scene"). Collecting is not limited; what a piece of information may do is decided where it is used, by one
// function, usage, from what the information is (its categories, whether they are all known, the track it came from)
// and where it goes (one of seven scenes). It never reads a track's name or kind: a track takes part only through
// its default categories, which every piece of information from it carries.

// Scene is where a piece of information is used.
type Scene int

const (
	// sceneSourceTrack: inside the track it came from (its conversations, its scheduled tasks, its channel with only
	// the user and the bot).
	SceneSourceTrack Scene = iota + 1
	// sceneElsewhere: in the main chat or another track.
	SceneElsewhere
	// sceneHandOff: handed to an agent or another computer (a dispatch's first message, agent_send, agent_start, a
	// task plan).
	SceneHandOff
	// sceneLockScreen: on the lock screen and in pushes (APNs, Persona Link, the phone's local notifications, briefing
	// cards).
	SceneLockScreen
	// sceneOthers: sent to other people (Lark, WeChat, mail, a comment, a connector's write, a channel's all-cards).
	SceneOthers
	// sceneExtension: read by a third-party extension (session lists, transcripts, cards, to-dos, the feed, memory, the
	// knowledge base).
	SceneExtension
	// sceneKBWrite: written to the shared knowledge base.
	SceneKBWrite
)

var scenes = []Scene{SceneSourceTrack, SceneElsewhere, SceneHandOff, SceneLockScreen, SceneOthers, SceneExtension, SceneKBWrite}

// Scenes is the seven scenes, in their order: a copy, which the caller may change.
func Scenes() []Scene { return slices.Clone(scenes) }

// UsageRule is what a piece of information may do in a scene.
type UsageRule int

const (
	// usageAllow: used as it is.
	UsageAllow UsageRule = iota + 1
	// usageRelevant: used where it is relevant (recall, prefetch by the task's or the question's words).
	UsageRelevant
	// usageMinimal: used only when the conversation, the question or the task carries its categories, and only what
	// is needed; never in a standing context.
	UsageMinimal
	// usageRedact: only that there is news, without its words, title, conversation, track or task.
	UsageRedact
	// usageConfirm: confirmed on the phone each time, with no "always allow".
	UsageConfirm
	// usageDeny: not used.
	UsageDeny
)

// InfoUse is what usage knows of a piece of information.
type InfoUse struct {
	// Categories are the information categories it carries (normalCategories); none is general.
	Categories []string
	// Known: its categories were all told. Information not tagged yet, or whose tagging failed or timed out, is not
	// known: it is used as usual in its own track and taken for sensitive everywhere else.
	Known bool
	// SourceTrack is the track it came from ("" the main track).
	SourceTrack string
	// Rules are its source track's usage rules (TrackKindConfig.Usage, #13472): each makes one scene stricter for
	// information of one category ("*" all of it), never looser (tightensUsage checked them when they were saved).
	Rules []assistantwire.TrackUsageRule
}

// Sensitive: info carries a category other than general, or its categories are not known.
func (info InfoUse) Sensitive() bool { return !info.Known || len(info.Categories) > 0 }

// Usage is what info may do in scene sc (docs/assistant/health.md "Using information by scene"); grant is the reading
// extension's, for sceneExtension only. General information is used as usual everywhere, by relevance outside its
// track; sensitive information (or information whose categories are not known) is used freely in its own track only:
// elsewhere only when on topic, handed out or sent to others only once the phone confirmed it, on the lock screen
// only as news, and read by an extension only with a grant for each of its categories. Writing to the knowledge base
// (SceneKBWrite) is collection rather than outbound sharing: known categories are allowed so sensitivity metadata can
// be preserved for use-side gates, while unknown information (such as an unregistered track) is denied. What the source
// track's kind and the track itself tighten (info.Rules) comes on top; it can only make a rule stricter (for example,
// the isolated Health space explicitly denies kb_write).
func (t Tables) Usage(info InfoUse, sc Scene, grant Grant) UsageRule {
	return t.tightened(info, sc, BaseUsage(info, sc, grant))
}

// tightened is rule, made stricter by every one of info's track rules for scene sc that covers it: a rule for "*"
// covers all of its information, one for a category covers it when it carries that category or its categories are
// not known (it may carry any). A rule never loosens: the stricter of the two wins.
func (t Tables) tightened(info InfoUse, sc Scene, rule UsageRule) UsageRule {
	for _, r := range info.Rules {
		rsc, ok := t.scenes[r.Scene]
		if !ok || rsc != sc {
			continue
		}
		if r.Category != t.all && info.Known && !slices.Contains(info.Categories, r.Category) {
			continue
		}
		if more, ok := t.rules[r.Rule]; ok && more > rule {
			rule = more
		}
	}
	return rule
}

// BaseUsage is usage before the track's rules: the assistant's own rule for info in scene sc.
func BaseUsage(info InfoUse, sc Scene, grant Grant) UsageRule {
	sensitive := info.Sensitive()
	switch sc {
	case SceneSourceTrack:
		return UsageAllow
	case SceneElsewhere:
		if sensitive {
			return UsageMinimal
		}
		return UsageRelevant
	case SceneHandOff:
		if sensitive {
			return UsageConfirm
		}
		return UsageRelevant
	case SceneLockScreen:
		if sensitive {
			return UsageRedact
		}
		return UsageAllow
	case SceneOthers:
		if sensitive {
			return UsageConfirm
		}
		return UsageAllow
	case SceneExtension:
		if sensitive && (grant == nil || !grant.Covers(info)) {
			return UsageDeny
		}
		return UsageAllow
	case SceneKBWrite:
		if !info.Known {
			return UsageDeny
		}
		return UsageAllow
	}
	return UsageDeny // a scene this manager does not know: the strict side
}

// SceneName returns the stable wire name for sc, or "unknown" for an unrecognized scene.
func SceneName(sc Scene) string {
	switch sc {
	case SceneSourceTrack:
		return "source_track"
	case SceneElsewhere:
		return "elsewhere"
	case SceneHandOff:
		return "hand_off"
	case SceneLockScreen:
		return "lock_screen"
	case SceneOthers:
		return "others"
	case SceneExtension:
		return "extension"
	case SceneKBWrite:
		return "kb_write"
	default:
		return "unknown"
	}
}

// RuleName returns the stable wire name for r, or "unknown" for an unrecognized rule.
func RuleName(r UsageRule) string {
	switch r {
	case UsageAllow:
		return "allow"
	case UsageRelevant:
		return "relevant"
	case UsageMinimal:
		return "minimal"
	case UsageRedact:
		return "redact"
	case UsageConfirm:
		return "confirm"
	case UsageDeny:
		return "deny"
	default:
		return "unknown"
	}
}

// CategorySummary returns a safe, deterministic label for info's matched categories ("unknown", "general", or sorted
// comma-separated category names) without echoing any user content.
func CategorySummary(info InfoUse) string {
	if !info.Known {
		if len(info.Categories) == 0 {
			return "unknown"
		}
		cats := slices.Clone(info.Categories)
		slices.Sort(cats)
		cats = slices.Compact(cats)
		return strings.Join(append(cats, "unknown"), ", ")
	}
	if len(info.Categories) == 0 {
		return "general"
	}
	cats := slices.Clone(info.Categories)
	slices.Sort(cats)
	cats = slices.Compact(cats)
	return strings.Join(cats, ", ")
}

// FormatDenyError builds an observable policy refusal error that names the scene, rule, and matched categories without
// echoing sensitive content.
func FormatDenyError(sc Scene, rule UsageRule, info InfoUse, prefix string) error {
	return fmt.Errorf("%s (scene: %s, rule: %s, categories: %s)", prefix, SceneName(sc), RuleName(rule), CategorySummary(info))
}

// FormatKBWriteDeny builds an observable refusal error when a track's policy denies knowledge-base writes.
func FormatKBWriteDeny(space string, info InfoUse) error {
	if space == "health" {
		return FormatDenyError(SceneKBWrite, UsageDeny, info,
			"the health space doesn't write the knowledge base: health information stays in its conversations and memory")
	}
	return fmt.Errorf("%s. %s", FormatDenyError(SceneKBWrite, UsageDeny, info,
		"this space doesn't write the knowledge base: blocked by policy"), kbWriteDeniedNext)
}

// kbWriteDeniedNext follows a policy refusal of a knowledge-base write: what a retry gets, and the way forward (#36517).
const kbWriteDeniedNext = "Nothing was saved, and retrying or rewording gets the same answer: this space's policy keeps it out of " +
	"the knowledge base. Keep it in this conversation; only the owner can let this space write the knowledge base"

// EvaluateKBWrite decides a knowledge-base write: plaintext credentials are always hard-denied with their matched
// credential kinds disclosed; otherwise Usage(info, SceneKBWrite) decides whether the write is allowed (returning any
// known sensitive categories to attach as metadata on the stored entry) or denied with an observable error.
// tagErr affects only the explanation, never the decision.
func EvaluateKBWrite(t Tables, info InfoUse, credentialKinds []string, tagErr error) ([]string, error) {
	if len(credentialKinds) > 0 {
		kinds := slices.Clone(credentialKinds)
		slices.Sort(kinds)
		kinds = slices.Compact(kinds)
		return nil, errors.New("this isn't written to the knowledge base: plaintext credentials are not stored (categories: " +
			strings.Join(kinds, ", ") + "; policy: credentials are never written to the knowledge base). Nothing was saved")
	}
	if rule := t.Usage(info, SceneKBWrite, nil); rule == UsageDeny {
		// A rule that denies even known text takes precedence over a temporary tagging failure.
		if tagErr != nil && !info.Known {
			known := info
			known.Known = true
			if t.Usage(known, SceneKBWrite, nil) != UsageDeny {
				reason := "the category tagging model failed"
				if errors.Is(tagErr, context.DeadlineExceeded) {
					reason = "category tagging timed out"
				}
				return nil, fmt.Errorf("%s. Nothing was saved. You can retry later.", FormatDenyError(SceneKBWrite, rule, info,
					"this isn't written to the knowledge base: "+reason))
			}
		}
		return nil, fmt.Errorf("%s. %s", FormatDenyError(SceneKBWrite, rule, info,
			"this isn't written to the knowledge base: blocked by policy"), kbWriteDeniedNext)
	}
	if len(info.Categories) == 0 {
		return nil, nil
	}
	cats := slices.Clone(info.Categories)
	slices.Sort(cats)
	return slices.Compact(cats), nil
}

// TrackRules returns a track's effective usage rules. Any track carrying sensitive default categories
// (isolated private spaces such as Health or custom sensitive-default tracks) implicitly carries
// kb_write:*:deny so its conversations never write to the shared knowledge base.
func TrackRules(defaultCats []string, rules []assistantwire.TrackUsageRule) []assistantwire.TrackUsageRule {
	if len(defaultCats) == 0 {
		return rules
	}
	for _, r := range rules {
		if r.Scene == "kb_write" && r.Category == "*" && r.Rule == "deny" {
			return rules
		}
	}
	return append(slices.Clone(rules), assistantwire.TrackUsageRule{Scene: "kb_write", Category: "*", Rule: "deny"})
}

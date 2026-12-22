package sceneuse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// wire is the Tables the assistant root builds from track_kinds.go's maps, with the same names (assistantwire's
// TrackUsageRule documents them); the library has no copy of its own.
var wire = NewTables(
	map[string]Scene{"source_track": SceneSourceTrack, "elsewhere": SceneElsewhere, "hand_off": SceneHandOff,
		"lock_screen": SceneLockScreen, "others": SceneOthers, "extension": SceneExtension, "kb_write": SceneKBWrite},
	map[string]UsageRule{"allow": UsageAllow, "relevant": UsageRelevant, "minimal": UsageMinimal, "redact": UsageRedact,
		"confirm": UsageConfirm, "deny": UsageDeny},
	"*")

// never is a Grant that covers nothing.
type never struct{}

func (never) Covers(InfoUse) bool { return false }

// always is a Grant that covers everything, as an extension the user owns.
type always struct{}

func (always) Covers(InfoUse) bool { return true }

// unasked is a Grant that fails the test when asked: BaseUsage asks a grant only of sensitive information.
type unasked struct{ t *testing.T }

func (g unasked) Covers(info InfoUse) bool {
	g.t.Helper()
	g.t.Errorf("a grant was asked of general information %+v", info)
	return false
}

// rootGrant is the root's extensionGrant's rule (its sceneuse_wire.go), for the nil Grant's test: an extension the user
// owns covers everything; a third-party one covers information whose categories are all known and all granted.
type rootGrant struct {
	owner      bool
	categories []string
}

func (g rootGrant) Covers(info InfoUse) bool {
	if g.owner {
		return true
	}
	if !info.Known {
		return false
	}
	for _, c := range info.Categories {
		if !slices.Contains(g.categories, c) {
			return false
		}
	}
	return true
}

// sensitiveKinds are the shapes of sensitive information: untagged, unknown with a category told so far, known with
// one category, known with two.
var sensitiveKinds = []struct {
	name string
	info InfoUse
}{
	{"untagged", InfoUse{SourceTrack: "qa"}},
	{"unknown, finance so far", InfoUse{Categories: []string{"finance"}, SourceTrack: "qa"}},
	{"health", InfoUse{Categories: []string{"health"}, Known: true, SourceTrack: "qa"}},
	{"finance", InfoUse{Categories: []string{"finance"}, Known: true, SourceTrack: "qa"}},
	{"relationships", InfoUse{Categories: []string{"relationships"}, Known: true, SourceTrack: "qa"}},
	{"emotion", InfoUse{Categories: []string{"emotion"}, Known: true, SourceTrack: "qa"}},
	{"legal_id", InfoUse{Categories: []string{"legal_id"}, Known: true, SourceTrack: "qa"}},
	{"finance and health", InfoUse{Categories: []string{"finance", "health"}, Known: true, SourceTrack: "qa"}},
}

// general is information whose categories are all known, and none.
var general = InfoUse{Known: true, SourceTrack: "qa"}

func TestScenesAreTheSevenInOrderAndACopy(t *testing.T) {
	want := []Scene{SceneSourceTrack, SceneElsewhere, SceneHandOff, SceneLockScreen, SceneOthers, SceneExtension, SceneKBWrite}
	got := Scenes()
	if !slices.Equal(got, want) {
		t.Fatalf("Scenes() = %v, want %v", got, want)
	}
	for i, sc := range want {
		if int(sc) != i+1 {
			t.Errorf("scene %d is %d: the docs number the scenes 1 to 7", i+1, sc)
		}
	}
	got[0] = SceneKBWrite
	if again := Scenes(); !slices.Equal(again, want) {
		t.Errorf("Scenes() after its answer was changed = %v, want %v", again, want)
	}
}

func TestRulesGoFromTheLoosestToTheStrictest(t *testing.T) {
	order := []UsageRule{UsageAllow, UsageRelevant, UsageMinimal, UsageRedact, UsageConfirm, UsageDeny}
	for i, r := range order {
		if int(r) != i+1 {
			t.Errorf("rule %d is %d: a track rule is stricter when it is greater", i+1, r)
		}
	}
}

func TestSensitive(t *testing.T) {
	if general.Sensitive() {
		t.Errorf("general information is sensitive")
	}
	for _, k := range sensitiveKinds {
		if !k.info.Sensitive() {
			t.Errorf("%s is not sensitive", k.name)
		}
	}
}

// The assistant's own rule (docs/assistant/health.md "Using information by scene"): seven scenes, for general, known
// sensitive categories, and unknown information; a scene this manager does not know takes the strict side.
func TestBaseUsageTable(t *testing.T) {
	table := []struct {
		sc                                  Scene
		general, knownSensitive, unknownUse UsageRule
	}{
		{SceneSourceTrack, UsageAllow, UsageAllow, UsageAllow},
		{SceneElsewhere, UsageRelevant, UsageMinimal, UsageMinimal},
		{SceneHandOff, UsageRelevant, UsageConfirm, UsageConfirm},
		{SceneLockScreen, UsageAllow, UsageRedact, UsageRedact},
		{SceneOthers, UsageAllow, UsageConfirm, UsageConfirm},
		{SceneExtension, UsageAllow, UsageDeny, UsageDeny},
		{SceneKBWrite, UsageAllow, UsageAllow, UsageDeny},
	}
	if len(table) != len(Scenes()) {
		t.Fatalf("the table has %d scenes, want %d", len(table), len(Scenes()))
	}
	for _, row := range table {
		if got := BaseUsage(general, row.sc, never{}); got != row.general {
			t.Errorf("general in scene %d = %d, want %d", row.sc, got, row.general)
		}
		if got := wire.Usage(general, row.sc, never{}); got != row.general {
			t.Errorf("Usage of general in scene %d = %d, want %d", row.sc, got, row.general)
		}
		for _, k := range sensitiveKinds {
			want := row.knownSensitive
			if !k.info.Known {
				want = row.unknownUse
			}
			if got := BaseUsage(k.info, row.sc, never{}); got != want {
				t.Errorf("%s in scene %d = %d, want %d", k.name, row.sc, got, want)
			}
			if got := wire.Usage(k.info, row.sc, never{}); got != want {
				t.Errorf("Usage of %s in scene %d = %d, want %d", k.name, row.sc, got, want)
			}
		}
	}
	for _, sc := range []Scene{0, SceneKBWrite + 1, 99, -1} {
		for _, info := range []InfoUse{general, sensitiveKinds[0].info} {
			if got := wire.Usage(info, sc, always{}); got != UsageDeny {
				t.Errorf("scene %d for %+v = %d, want deny", sc, info, got)
			}
		}
	}
}

// Extensions (scene 6): a grant is asked only of sensitive information, and a nil Grant covers nothing, as the root's
// zero extensionGrant covers no sensitive information (it is what the root passes where no extension reads).
func TestBaseUsageExtensionGrants(t *testing.T) {
	if got := BaseUsage(general, SceneExtension, unasked{t}); got != UsageAllow {
		t.Errorf("general information for an extension = %d, want allow", got)
	}
	if got := BaseUsage(general, SceneExtension, nil); got != UsageAllow {
		t.Errorf("general information for no grant = %d, want allow", got)
	}
	for _, k := range sensitiveKinds {
		for _, c := range []struct {
			name  string
			grant Grant
			want  UsageRule
		}{
			{"nil", nil, UsageDeny},
			{"the root's zero grant", rootGrant{}, UsageDeny},
			{"a grant of nothing", never{}, UsageDeny},
			{"an owner's", rootGrant{owner: true}, UsageAllow},
			{"a grant of everything", always{}, UsageAllow},
		} {
			if got := BaseUsage(k.info, SceneExtension, c.grant); got != c.want {
				t.Errorf("%s with %s = %d, want %d", k.name, c.name, got, c.want)
			}
		}
		for _, sc := range Scenes() {
			if nilRule, zero := BaseUsage(k.info, sc, nil), BaseUsage(k.info, sc, rootGrant{}); nilRule != zero {
				t.Errorf("%s in scene %d: nil grant %d, the root's zero grant %d", k.name, sc, nilRule, zero)
			}
		}
	}
	granted := rootGrant{categories: []string{"finance", "health"}}
	for _, c := range []struct {
		name string
		info InfoUse
		want UsageRule
	}{
		{"both granted", InfoUse{Categories: []string{"finance", "health"}, Known: true, SourceTrack: "qa"}, UsageAllow},
		{"one of two granted", InfoUse{Categories: []string{"finance", "legal_id"}, Known: true}, UsageDeny},
		{"untagged, every category granted", sensitiveKinds[0].info, UsageDeny},
	} {
		if got := wire.Usage(c.info, SceneExtension, granted); got != c.want {
			t.Errorf("%s = %d, want %d", c.name, got, c.want)
		}
	}
}

func rule(scene, category, r string) assistantwire.TrackUsageRule {
	return assistantwire.TrackUsageRule{Scene: scene, Category: category, Rule: r}
}

// A track's rules (info.Rules) come on top of the assistant's own and only ever make it stricter.
func TestUsageTrackRules(t *testing.T) {
	with := func(info InfoUse, rules ...assistantwire.TrackUsageRule) InfoUse {
		info.Rules = rules
		return info
	}
	finance := InfoUse{Categories: []string{"finance"}, Known: true, SourceTrack: "qa"}
	health := InfoUse{Categories: []string{"health"}, Known: true, SourceTrack: "qa"}
	untagged := InfoUse{SourceTrack: "qa"}
	for _, c := range []struct {
		name  string
		info  InfoUse
		sc    Scene
		grant Grant
		want  UsageRule
	}{
		{"* covers general information",
			with(general, rule("lock_screen", "*", "redact")), SceneLockScreen, never{}, UsageRedact},
		{"* covers untagged information",
			with(untagged, rule("lock_screen", "*", "deny")), SceneLockScreen, never{}, UsageDeny},
		{"* covers a category", with(finance, rule("others", "*", "deny")), SceneOthers, never{}, UsageDeny},
		{"a category's rule covers it", with(finance, rule("others", "finance", "deny")), SceneOthers, never{}, UsageDeny},
		{"a category's rule covers untagged information",
			with(untagged, rule("others", "finance", "deny")), SceneOthers, never{}, UsageDeny},
		{"a category's rule does not cover another known category",
			with(health, rule("others", "finance", "deny")), SceneOthers, never{}, UsageConfirm},
		{"a category's rule does not cover general information",
			with(general, rule("others", "finance", "deny")), SceneOthers, never{}, UsageAllow},
		{"a rule never loosens unknown kb_write",
			with(untagged, rule("kb_write", "*", "allow")), SceneKBWrite, never{}, UsageDeny},
		{"a track rule tightens known kb_write to deny",
			with(finance, rule("kb_write", "finance", "deny")), SceneKBWrite, never{}, UsageDeny},
		{"a wildcard track rule tightens known kb_write to deny",
			with(health, rule("kb_write", "*", "deny")), SceneKBWrite, never{}, UsageDeny},
		{"a rule never loosens the lock screen",
			with(untagged, rule("lock_screen", "*", "relevant")), SceneLockScreen, never{}, UsageRedact},
		{"a looser rule beside a stricter one",
			with(finance, rule("hand_off", "*", "deny"), rule("hand_off", "finance", "allow")),
			SceneHandOff, never{}, UsageDeny},
		{"the stricter of two rules, in either order",
			with(finance, rule("lock_screen", "finance", "deny"), rule("lock_screen", "*", "confirm")),
			SceneLockScreen, never{}, UsageDeny},
		{"a rule for another scene", with(untagged, rule("lock_screen", "*", "deny")), SceneOthers, never{}, UsageConfirm},
		{"an unknown scene's rule is ignored",
			with(general, rule("lockscreen", "*", "deny")), SceneLockScreen, never{}, UsageAllow},
		{"an unknown rule is ignored",
			with(general, rule("lock_screen", "*", "block")), SceneLockScreen, never{}, UsageAllow},
		{"a rule's scene name is not a rule name",
			with(general, rule("deny", "*", "deny")), SceneLockScreen, never{}, UsageAllow},
		{"a rule's rule name is not a scene name",
			with(general, rule("lock_screen", "*", "lock_screen")), SceneLockScreen, never{}, UsageAllow},
		{"a rule tightens even an owner's extension",
			with(general, rule("extension", "*", "deny")), SceneExtension, always{}, UsageDeny},
		{"a granted extension within the rules",
			with(finance, rule("extension", "health", "deny")), SceneExtension, always{}, UsageAllow},
		{"the track's own scene",
			with(finance, rule("source_track", "finance", "minimal")), SceneSourceTrack, never{}, UsageMinimal},
	} {
		if got := wire.Usage(c.info, c.sc, c.grant); got != c.want {
			t.Errorf("%s = %d, want %d", c.name, got, c.want)
		}
	}
	reversed := with(finance, rule("lock_screen", "*", "confirm"), rule("lock_screen", "finance", "deny"))
	if got := wire.Usage(reversed, SceneLockScreen, never{}); got != UsageDeny {
		t.Errorf("the stricter of two rules, reversed = %d, want deny", got)
	}
}

// A rule never makes any scene looser than the assistant's own rule, whatever it names.
func TestUsageNeverLooserThanBaseUsage(t *testing.T) {
	infos := []InfoUse{general}
	for _, k := range sensitiveKinds {
		infos = append(infos, k.info)
	}
	wireScenes := []string{"source_track", "elsewhere", "hand_off", "lock_screen", "others", "extension", "kb_write"}
	for _, base := range infos {
		for _, sc := range Scenes() {
			for _, wireScene := range wireScenes {
				for _, r := range []string{"allow", "relevant", "minimal", "redact", "confirm", "deny"} {
					for _, cat := range []string{"*", "finance", "health"} {
						info := base
						info.Rules = []assistantwire.TrackUsageRule{rule(wireScene, cat, r)}
						if got, own := wire.Usage(info, sc, never{}), BaseUsage(info, sc, never{}); got < own {
							t.Errorf("%+v in scene %d = %d, looser than the assistant's own %d", info, sc, got, own)
						}
					}
				}
			}
		}
	}
}

// The Tables are the root's names, not the library's: another name for every category is what all says, and "*" is
// then a category like any other; the zero Tables knows no name.
func TestUsageReadsItsTables(t *testing.T) {
	every := NewTables(map[string]Scene{"ls": SceneLockScreen}, map[string]UsageRule{"no": UsageDeny}, "every")
	info := general
	info.Rules = []assistantwire.TrackUsageRule{rule("ls", "every", "no")}
	if got := every.Usage(info, SceneLockScreen, never{}); got != UsageDeny {
		t.Errorf("all's name = %d, want deny", got)
	}
	info.Rules = []assistantwire.TrackUsageRule{rule("ls", "*", "no")}
	if got := every.Usage(info, SceneLockScreen, never{}); got != UsageAllow {
		t.Errorf("\"*\" where all is another name = %d, want allow", got)
	}
	info.Rules = []assistantwire.TrackUsageRule{rule("lock_screen", "*", "deny")}
	if got := every.Usage(info, SceneLockScreen, never{}); got != UsageAllow {
		t.Errorf("a name the Tables do not have = %d, want allow", got)
	}
	var zero Tables
	for _, k := range append([]InfoUse{general}, sensitiveKinds[0].info) {
		k.Rules = []assistantwire.TrackUsageRule{rule("lock_screen", "*", "deny"), rule("lock_screen", "", "deny")}
		for _, sc := range Scenes() {
			if got, own := zero.Usage(k, sc, never{}), BaseUsage(k, sc, never{}); got != own {
				t.Errorf("the zero Tables for %s in scene %d = %d, want the assistant's own %d", fmt.Sprint(k.Categories), sc, got, own)
			}
		}
	}
}

func TestKBWriteTagFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("private detail: %w", context.DeadlineExceeded), "category tagging timed out"},
		{fmt.Errorf("private detail"), "category tagging model failed"},
	} {
		cats, err := EvaluateKBWrite(wire, InfoUse{}, nil, tc.err)
		if cats != nil || err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "Nothing was saved. You can retry later.") ||
			strings.Contains(err.Error(), "private detail") || strings.Contains(err.Error(), "policy") {
			t.Fatalf("tag failure: %v, %v", cats, err)
		}
	}
	denied := InfoUse{Rules: []assistantwire.TrackUsageRule{rule("kb_write", "*", "deny")}}
	for _, kinds := range [][]string{nil, {"api_token"}} {
		_, before := EvaluateKBWrite(wire, denied, kinds, nil)
		_, after := EvaluateKBWrite(wire, denied, kinds, context.DeadlineExceeded)
		if before == nil || after == nil || before.Error() != after.Error() {
			t.Fatalf("denial changed: %v -> %v", before, after)
		}
	}
}

func TestEvaluateKBWriteAndObservableDenyErrors(t *testing.T) {
	// General write is allowed with no sensitive categories.
	cats, err := EvaluateKBWrite(wire, general, nil, nil)
	if err != nil || len(cats) != 0 {
		t.Fatalf("general write = (%v, %v), want (nil, nil)", cats, err)
	}

	// Known sensitive topic categories are allowed and returned sorted/deduped for metadata tagging.
	knownSensitive := InfoUse{Categories: []string{"relationships", "finance", "finance"}, Known: true}
	cats, err = EvaluateKBWrite(wire, knownSensitive, nil, nil)
	if err != nil || !slices.Equal(cats, []string{"finance", "relationships"}) {
		t.Fatalf("known sensitive write = (%v, %v), want ([finance relationships], nil)", cats, err)
	}

	// Plaintext credentials are hard-denied even for general text, disclosing matched credential kinds without echoing secrets.
	cats, err = EvaluateKBWrite(wire, general, []string{"api_token", "private_key", "api_token"}, nil)
	if err == nil || len(cats) != 0 {
		t.Fatalf("credential write = (%v, %v), want refusal", cats, err)
	}
	for _, want := range []string{"plaintext credentials", "categories: api_token, private_key", "credentials are never written"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("credential refusal %q missing %q", err.Error(), want)
		}
	}

	// Unknown track is denied with observable scene, rule, and categories.
	if _, err := EvaluateKBWrite(wire, InfoUse{SourceTrack: "qa-unknown"}, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "scene: kb_write") ||
		!strings.Contains(err.Error(), "rule: deny") ||
		!strings.Contains(err.Error(), "categories: unknown") ||
		!strings.Contains(err.Error(), "retrying or rewording gets the same answer") {
		t.Fatalf("unknown track refusal = %v, want observable scene/rule/categories and that a retry gets the same answer", err)
	}

	// Track with explicit kb_write deny rule (such as Health) is denied with observable categories.
	healthDenied := InfoUse{
		Categories:  []string{"health"},
		Known:       true,
		SourceTrack: "health",
		Rules:       []assistantwire.TrackUsageRule{rule("kb_write", "*", "deny")},
	}
	if _, err := EvaluateKBWrite(wire, healthDenied, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "scene: kb_write") ||
		!strings.Contains(err.Error(), "rule: deny") ||
		!strings.Contains(err.Error(), "categories: health") {
		t.Fatalf("health track refusal = %v, want observable health category", err)
	}

	// Track-level refusal helper discloses scene, rule, and categories for health and custom spaces.
	healthErr := FormatKBWriteDeny("health", healthDenied)
	for _, want := range []string{"health space", "knowledge base", "scene: kb_write", "rule: deny", "categories: health"} {
		if !strings.Contains(healthErr.Error(), want) {
			t.Fatalf("FormatKBWriteDeny(health) = %q, missing %q", healthErr.Error(), want)
		}
	}
	customErr := FormatKBWriteDeny("qa-no-kb", InfoUse{Known: true, SourceTrack: "qa-no-kb"})
	for _, want := range []string{"knowledge base", "scene: kb_write", "rule: deny", "categories: general"} {
		if !strings.Contains(customErr.Error(), want) {
			t.Fatalf("FormatKBWriteDeny(custom) = %q, missing %q", customErr.Error(), want)
		}
	}

	// Generic FormatDenyError covers all scenes and rules.
	if got := FormatDenyError(SceneExtension, UsageDeny, InfoUse{Categories: []string{"legal_id"}, Known: true}, "blocked").Error(); got != "blocked (scene: extension, rule: deny, categories: legal_id)" {
		t.Fatalf("FormatDenyError = %q", got)
	}
	for _, sc := range Scenes() {
		if SceneName(sc) == "unknown" {
			t.Errorf("SceneName(%d) = unknown", sc)
		}
	}
	for _, r := range []UsageRule{UsageAllow, UsageRelevant, UsageMinimal, UsageRedact, UsageConfirm, UsageDeny} {
		if RuleName(r) == "unknown" {
			t.Errorf("RuleName(%d) = unknown", r)
		}
	}
}

func TestTrackRulesImplicitlyDenyKBWriteForSensitiveDefaults(t *testing.T) {
	if got := TrackRules(nil, nil); len(got) != 0 {
		t.Fatalf("general defaults = %+v, want empty", got)
	}
	got := TrackRules([]string{"finance"}, nil)
	if len(got) != 1 || got[0] != (assistantwire.TrackUsageRule{Scene: "kb_write", Category: "*", Rule: "deny"}) {
		t.Fatalf("sensitive defaults = %+v, want implicit kb_write:*:deny", got)
	}
	// Existing explicit kb_write:*:deny is not duplicated.
	if dup := TrackRules([]string{"health"}, got); len(dup) != 1 {
		t.Fatalf("existing rule duplicated: %+v", dup)
	}
	// Effective rules cause Usage(SceneKBWrite) to deny for custom sensitive-default tracks.
	info := InfoUse{Categories: []string{"finance"}, Known: true, SourceTrack: "qa-finance", Rules: got}
	if rule := wire.Usage(info, SceneKBWrite, never{}); rule != UsageDeny {
		t.Fatalf("sensitive-default track kb_write = %d, want deny", rule)
	}
}

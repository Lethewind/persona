package dispatchcontrol

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ValidateRules checks the existing organization policy without changing its stored representation.
func ValidateRules(count int, rule func(int) (string, []string, string), expiry *time.Time, allowNoExpiry bool, now time.Time, dispatchClasses, dispatchActions []string, dispatchPolicyMaxRules, dispatchPolicyMaxMessageRunes int, dispatchPolicyMaxExpiry time.Duration) error {
	if count == 0 {
		return errors.New("dispatch_policy.rules must name at least one rule")
	}
	if count > dispatchPolicyMaxRules {
		return fmt.Errorf("dispatch_policy.rules has %d entries; at most %d", count, dispatchPolicyMaxRules)
	}
	seen := map[string]bool{}
	for i := 0; i < count; i++ {
		class, deny, message := rule(i)
		if !slices.Contains(dispatchClasses, class) {
			return fmt.Errorf("dispatch_policy.rules[%d].conversation_class must be one of %v", i, dispatchClasses)
		}
		if seen[class] {
			return fmt.Errorf("dispatch_policy.rules[%d] repeats conversation_class %q", i, class)
		}
		seen[class] = true
		if len(deny) == 0 {
			return fmt.Errorf("dispatch_policy.rules[%d].deny must name at least one action", i)
		}
		for _, action := range deny {
			if !slices.Contains(dispatchActions, action) {
				return fmt.Errorf("dispatch_policy.rules[%d].deny has an unknown action %q; allowed: %v", i, action, dispatchActions)
			}
		}
		if n := len([]rune(message)); n > dispatchPolicyMaxMessageRunes {
			return fmt.Errorf("dispatch_policy.rules[%d].message is %d runes; at most %d", i, n, dispatchPolicyMaxMessageRunes)
		}
	}
	if expiry == nil {
		if !allowNoExpiry {
			return errors.New("dispatch_policy.expires_at is required on this route")
		}
		return nil
	}
	if !expiry.After(now) {
		return errors.New("dispatch_policy.expires_at must be in the future")
	}
	// Only an extension's policy is bounded: it proves it is still installed by refreshing it. The owner's own
	// settings write may keep an expiry as far ahead as they choose.
	if !allowNoExpiry {
		if max := now.Add(dispatchPolicyMaxExpiry); expiry.After(max) {
			return fmt.Errorf("dispatch_policy.expires_at must be at most %s ahead", dispatchPolicyMaxExpiry)
		}
	}
	return nil
}

// Refusal builds the localized dispatch refusal line and appends the rule's
// own note when it has one.
func Refusal(lang i18n.Lang, key string, args i18n.Args, note string) error {
	line := i18n.T(lang, "assistant-dispatch_policy."+key, args)
	if strings.TrimSpace(note) != "" {
		line += " " + strings.TrimSpace(note)
	}
	return errors.New(line)
}

package connectorwire

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// WritePolicy is what a connector declares about one of its write actions (Manifest.WritePolicies,
// docs/extensions/connectors.md "Write policies"). It is a promise the owner sees at install, and the hub holds the
// connector to the parts it can check; it never lets a write through on its own.
type WritePolicy struct {
	// Action is the exact action name (no pattern).
	Action string `json:"action"`
	// Reversible: what the action does can be undone afterwards (it appends to a versioned ledger, say). Only a
	// reversible action may share one approval card across a batch of writes to the same resource.
	Reversible bool `json:"reversible,omitempty"`
	// ResourceArg is the top-level string argument naming what the action writes to (a rulebook's slug, a list's id).
	// A batch approval, and a ledger check, holds only for that one value.
	ResourceArg string `json:"resource_arg,omitempty"`
	// Ledger names a hub-guarded ledger that is the action's only effect: LedgerRulebook means the action only writes
	// or withdraws rules of the managed rulebook named by ResourceArg, through assistant.entries.write /
	// assistant.entries.withdraw, which the hub authorizes itself (the rulebook's writers). Requires Reversible and
	// ResourceArg.
	Ledger string `json:"ledger,omitempty"`
}

// LedgerRulebook is WritePolicy.Ledger for the managed rulebooks (docs/assistant/rulebooks.md).
const LedgerRulebook = "rulebook"

// writePolicyArg says whether s is a ResourceArg: a plain top-level field name, a lowercase letter then lowercase
// letters, digits or _, at most 64 bytes.
func writePolicyArg(s string) bool {
	if s == "" || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// sensitiveWriteWords are explicit credential/password words in an action's name.
// Ordinary words such as pin, key, token, login, or auth are excluded here so benign
// actions (pin_message, update_doc_key, report_token_usage) are not misclassified.
var sensitiveWriteWords = map[string]bool{
	"secret": true, "secrets": true, "credential": true, "credentials": true,
	"password": true, "passwords": true, "oauth": true, "otp": true,
}

// nameWords are the lowercase words of an action's name.
func nameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// KeptVerb says whether any word of an action's name is a verb whose writes the owner keeps for themselves
// (proto.ConnectorVerbDecisionClass: sending as them, money, irreversible changes such as delete). Such an action
// never shares a card nor skips one.
func KeptVerb(name string) bool {
	for _, w := range nameWords(name) {
		if proto.ConnectorVerbDecisionClass(w).Valid() {
			return true
		}
	}
	return false
}

// SensitiveWriteName says whether an action's name has a word that marks it as touching credentials
// (sensitiveWriteWords). The hub's verb classes (send, pay, delete…) are checked by the caller, which knows them.
func SensitiveWriteName(name string) bool {
	for _, w := range nameWords(name) {
		if sensitiveWriteWords[w] {
			return true
		}
	}
	return false
}

// CheckWritePolicies holds a connector's write policies to their shape: each names an exact action of connector id
// (id_…, no pattern) once, a valid resource argument, a known ledger with what it needs, and no action whose name
// marks it as touching credentials. outwardVerb reports a verb class the hub keeps for the owner (sending, paying,
// irreversible): a policy for such an action is refused too.
func CheckWritePolicies(id string, policies []WritePolicy, outwardVerb func(action string) bool) error {
	seen := map[string]bool{}
	for i, p := range policies {
		where := fmt.Sprintf("write_policies[%d]", i)
		if p.Action == "" || strings.ContainsAny(p.Action, "*?[\\] \t\n") || !strings.HasPrefix(p.Action, id+"_") || len(p.Action) == len(id)+1 {
			return fmt.Errorf("%s: action %q must be one exact action of connector %s (%s_…)", where, p.Action, id, id)
		}
		if seen[p.Action] {
			return fmt.Errorf("%s: action %q is listed more than once", where, p.Action)
		}
		seen[p.Action] = true
		if p.ResourceArg != "" && !writePolicyArg(p.ResourceArg) {
			return fmt.Errorf("%s: resource_arg %q must be a top-level field name (lowercase letters, digits, _)", where, p.ResourceArg)
		}
		switch p.Ledger {
		case "":
		case LedgerRulebook:
			if !p.Reversible || p.ResourceArg == "" {
				return fmt.Errorf("%s: ledger %q needs reversible and resource_arg", where, p.Ledger)
			}
		default:
			return fmt.Errorf("%s: ledger %q is not known (only %q)", where, p.Ledger, LedgerRulebook)
		}
		if SensitiveWriteName(p.Action) || outwardVerb != nil && outwardVerb(p.Action) {
			return fmt.Errorf("%s: %s sends, pays, deletes or touches credentials: it is always confirmed and takes no write policy", where, p.Action)
		}
	}
	return nil
}

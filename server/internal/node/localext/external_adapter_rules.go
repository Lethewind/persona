// External launcher adapter inventory rules (tracking issue #33387,
// W10-1c3). A local adapter registration is read once from the node's startup
// environment; its inventory is a public DTO, never an extensible map. These
// are the fail-closed decode, identity and validation rules the node root's
// adapter registry applies. They are pure over their arguments and stay free
// of *Node state, process wiring and host IO.
package localext

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Adapter inventory bounds.
const (
	ExternalAdapterConfigLimit = 64 << 10
	ExternalAdapterTargetLimit = 256
	ExternalAdapterModelLimit  = 4096
)

// ExternalAdapterFailure is the stable static-code error the root RPC layer
// maps to the adapter refusal vocabulary.
func ExternalAdapterFailure(code string) error { return &rpc.Error{Code: code, Message: code} }

// ExternalAdapterKnownCode reports whether code is one of the adapter's stable
// refusal codes.
func ExternalAdapterKnownCode(code string) bool {
	switch code {
	case "", "adapter_protocol_unsupported", "adapter_runtime_unsupported", "adapter_purpose_unsupported",
		"adapter_platform_unsupported", "adapter_config_conflict", "adapter_credentials_missing", "adapter_target_not_found",
		"adapter_model_not_found", "adapter_revision_mismatch", "adapter_timeout", "adapter_inventory_invalid", "adapter_unavailable":
		return true
	}
	return false
}

// DecodeExternalAdapterJSON decodes the public DTO itself, not an extensible
// map: paths, URLs, env and args have no place in inventory. It also rejects
// duplicate members, extra JSON values and invalid UTF-8.
func DecodeExternalAdapterJSON(data []byte, dst any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid adapter JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if err := externalAdapterJSONValue(d, 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("invalid adapter JSON")
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func externalAdapterJSONValue(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("invalid adapter JSON")
	}
	t, err := d.Token()
	if err != nil {
		return err
	}
	kind, container := t.(json.Delim)
	if !container {
		return nil
	}
	keys := map[string]bool{}
	for d.More() {
		if kind == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			if !ok || s != strings.ToLower(s) || keys[s] {
				return errors.New("invalid adapter JSON")
			}
			keys[s] = true
		}
		if err := externalAdapterJSONValue(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

// ValidateExternalInventory validates an adapter inventory and normalizes its
// capability intersections and default unavailable codes in place.
func ValidateExternalInventory(inv *proto.ExternalInventory) error {
	invalid := func() error { return ExternalAdapterFailure("adapter_inventory_invalid") }
	if inv.Targets == nil || len(inv.Targets) > ExternalAdapterTargetLimit {
		return invalid()
	}
	ids, count := map[string]bool{}, 0
	for i := range inv.Targets {
		t := &inv.Targets[i]
		if !ExternalAdapterToken(t.ID, 128, "_-.:") || ids[t.ID] || !ExternalAdapterText(t.Name, 160, false) ||
			!ExternalAdapterToken(t.Engine, 32, "_-.") || !ExternalAdapterToken(t.Revision, 160, "_-.:") ||
			!ExternalAdapterKnownCode(t.UnavailableCode) || t.Models == nil {
			return invalid()
		}
		ids[t.ID] = true
		switch t.CredentialState {
		case "configured", "missing", "unknown":
		default:
			return invalid()
		}
		caps := &t.Capabilities
		if !ExternalAdapterCapabilities(caps.Contexts) || !ExternalAdapterCapabilities(caps.Runtimes) ||
			!ExternalAdapterCapabilities(caps.Platforms) {
			return invalid()
		}
		caps.Contexts = ExternalAdapterIntersection(caps.Contexts, "main-chat")
		caps.Runtimes = ExternalAdapterIntersection(caps.Runtimes, "cli")
		caps.Platforms = ExternalAdapterIntersection(caps.Platforms, "posix")
		if t.UnavailableCode == "" {
			switch {
			case t.Engine != "claude-code", len(caps.Runtimes) == 0:
				t.UnavailableCode = "adapter_runtime_unsupported"
			case len(caps.Contexts) == 0:
				t.UnavailableCode = "adapter_purpose_unsupported"
			case len(caps.Platforms) == 0:
				t.UnavailableCode = "adapter_platform_unsupported"
			case t.CredentialState == "missing":
				t.UnavailableCode = "adapter_credentials_missing"
			}
		}
		models, defaults := map[string]bool{}, 0
		for _, m := range t.Models {
			count++
			if count > ExternalAdapterModelLimit || models[m.ID] || !ValidateExternalModel(m) {
				return invalid()
			}
			models[m.ID] = true
			if m.Default {
				defaults++
			}
		}
		if defaults > 1 {
			return invalid()
		}
	}
	return nil
}

// ExternalAdapterCapabilities validates one capability list: non-nil, bounded
// and unique canonical tokens.
func ExternalAdapterCapabilities(values []string) bool {
	if values == nil || len(values) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, value := range values {
		if !ExternalAdapterToken(value, 32, "_-.") || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

// ExternalAdapterIntersection keeps only the supported capability, returning an
// empty list when the value is absent.
func ExternalAdapterIntersection(values []string, supported string) []string {
	if slices.Contains(values, supported) {
		return []string{supported}
	}
	return []string{}
}

// ValidateExternalModel validates one advertised model and its effort, tier
// and price shapes.
func ValidateExternalModel(m proto.AgentModel) bool {
	if !ExternalAdapterModelID(m.ID) || !ExternalAdapterText(m.Name, 160, false) ||
		!ExternalAdapterText(m.Description, 512, true) || (m.Resolved != "" && !ExternalAdapterModelID(m.Resolved)) ||
		len(m.Efforts) > 8 || len(m.ServiceTiers) > 16 || m.Custom {
		return false
	}
	seen := map[string]bool{}
	for _, effort := range m.Efforts {
		if !slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, effort) || seen[effort] {
			return false
		}
		seen[effort] = true
	}
	if m.DefaultEffort != "" && !seen[m.DefaultEffort] {
		return false
	}
	clear(seen)
	for _, tier := range m.ServiceTiers {
		if !ExternalAdapterToken(tier.ID, 64, "_-.") || seen[tier.ID] || !ExternalAdapterText(tier.Name, 160, false) ||
			!ExternalAdapterText(tier.Description, 512, true) {
			return false
		}
		seen[tier.ID] = true
	}
	if p := m.Price; p != nil {
		valid := func(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 1e6 }
		if !valid(p.Input) || !valid(p.Output) {
			return false
		}
		for _, n := range []*float64{p.CacheRead, p.CacheWrite, p.CacheWrite1h} {
			if n != nil && !valid(*n) {
				return false
			}
		}
	}
	return true
}

// ExternalAdapterModelID validates a raw model identity beyond proto's own
// grammar: no scheme, no network marker and no path separator.
func ExternalAdapterModelID(value string) bool {
	if !proto.ValidModelID(value) || strings.Contains(value, "//") ||
		strings.Contains(strings.ToLower(value), "www.") {
		return false
	}
	for _, scheme := range []string{"http:", "https:", "file:", "mailto:", "data:", "ftp:", "ssh:"} {
		if strings.HasPrefix(strings.ToLower(value), scheme) {
			return false
		}
	}
	return true
}

// ExternalAdapterToken validates a bounded identifier over alphanumerics plus
// the extra allowed punctuation.
func ExternalAdapterToken(value string, limit int, extra string) bool {
	if value == "" || len(value) > limit || !ExternalAdapterAlnum(value[0]) {
		return false
	}
	for i := range len(value) {
		if !ExternalAdapterAlnum(value[i]) && !strings.ContainsRune(extra, rune(value[i])) {
			return false
		}
	}
	return true
}

// ExternalAdapterAlnum reports whether c is an ASCII alphanumeric byte.
func ExternalAdapterAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// ExternalAdapterText validates a human-facing field: bounded, trimmed,
// UTF-8, printable and free of injection markers.
func ExternalAdapterText(value string, limit int, optional bool) bool {
	if value == "" {
		return optional
	}
	if len(value) > limit || strings.TrimSpace(value) != value || !utf8.ValidString(value) ||
		strings.ContainsAny(value, "=\\`$<>") || strings.Contains(value, "--") {
		return false
	}
	lower := strings.ToLower(value)
	for _, marker := range []string{"://", "www.", "https:", "http:", "file:", "mailto:", "data:"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	for _, c := range value {
		if c == utf8.RuneError || !unicode.IsPrint(c) || unicode.Is(unicode.Cf, c) {
			return false
		}
	}
	return true
}

// CloneExternalTarget returns a deep copy of one advertised target, including
// its slices and price pointers, so registry snapshots never alias the
// mutable inventory decoded for a refresh.
func CloneExternalTarget(t proto.ExternalTarget) proto.ExternalTarget {
	t.Capabilities.Contexts = slices.Clone(t.Capabilities.Contexts)
	t.Capabilities.Runtimes = slices.Clone(t.Capabilities.Runtimes)
	t.Capabilities.Platforms = slices.Clone(t.Capabilities.Platforms)
	t.Models = slices.Clone(t.Models)
	for i := range t.Models {
		m := &t.Models[i]
		m.Efforts = slices.Clone(m.Efforts)
		m.ServiceTiers = slices.Clone(m.ServiceTiers)
		if m.Price != nil {
			p := *m.Price
			for _, n := range []**float64{&p.CacheRead, &p.CacheWrite, &p.CacheWrite1h} {
				if *n != nil {
					v := **n
					*n = &v
				}
			}
			m.Price = &p
		}
	}
	return t
}

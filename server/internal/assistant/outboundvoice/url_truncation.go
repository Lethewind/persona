package outboundvoice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrURLQueryTruncated is returned by message_send when one or more outbound URLs
// are missing substantive query parameters present on authoritative full URLs from
// accepted project memory or recent real messages.
var ErrURLQueryTruncated = errors.New("url_query_truncated")

// AllowTruncatedURLParam is the explicit opt-in boolean parameter on message_send
// that bypasses the URL query-truncation guard when a bare URL is genuinely intentional.
const AllowTruncatedURLParam = "allow_truncated_url"

// HasOutboundHTTPURL reports whether text appears to contain any http(s) URL.
func HasOutboundHTTPURL(text string) bool {
	return textfmt.HasHTTPURL(text)
}

// CheckOutboundTextURLTruncation inspects text against ordered authoritative URL
// sources (highest-trust / most-recent first) and returns a structured error wrapping
// ErrURLQueryTruncated if any URL is missing substantive query parameters.
func CheckOutboundTextURLTruncation(text string, authoritativeSources ...[]string) error {
	matches := textfmt.FindTruncatedURLs(text, authoritativeSources...)
	if len(matches) == 0 {
		return nil
	}
	return FormatURLTruncationError(matches)
}

// FormatURLTruncationError formats detected URL truncations as a structured,
// actionable error returned directly to the Agent before any approval card or send.
func FormatURLTruncationError(matches []textfmt.URLTruncationMatch) error {
	if len(matches) == 0 {
		return nil
	}
	type truncatedURLItem struct {
		URL               string   `json:"url"`
		MissingQueryKeys  []string `json:"missing_query_keys"`
		AuthoritativeURLs []string `json:"authoritative_urls"`
	}
	type payload struct {
		Code          string             `json:"code"`
		AllowParam    string             `json:"allow_param"`
		TruncatedURLs []truncatedURLItem `json:"truncated_urls"`
	}
	items := make([]truncatedURLItem, 0, len(matches))
	for _, m := range matches {
		items = append(items, truncatedURLItem{
			URL:               m.URL(),
			MissingQueryKeys:  m.MissingQueryKeys(),
			AuthoritativeURLs: m.AuthoritativeURLs(),
		})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload{
		Code:          ErrURLQueryTruncated.Error(),
		AllowParam:    AllowTruncatedURLParam,
		TruncatedURLs: items,
	})
	return fmt.Errorf(
		"%w: outbound message_send blocked because URL(s) are missing substantive query parameters found in authoritative project memory or recent messages; replace with the full authoritative URL or re-call message_send with %s=true if the bare URL is intentional: %s",
		ErrURLQueryTruncated,
		AllowTruncatedURLParam,
		strings.TrimSpace(buf.String()),
	)
}

// PrePrepareTargetExcludedByVisibility reports whether rawTarget (or its canonical chat alias)
// is explicitly excluded by cfg.Chats before prepareOutboundRequest runs, preventing read oracles
// against hidden chats during pre-send URL checks.
func PrePrepareTargetExcludedByVisibility(cfg *assistantwire.InboxVisibilityConfig, channel, rawTarget string) bool {
	if cfg == nil || len(cfg.Chats) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(rawTarget)
	aliases := []string{trimmed}
	if chat := MessageTarget(trimmed); chat != "" && chat != trimmed {
		aliases = append(aliases, chat)
	} else if feed, ok := LarkChatFeed(trimmed); ok && feed != "" && feed != trimmed {
		aliases = append(aliases, feed)
	}
	return AnyAliasExcludedByChats(cfg, channel, trimmed, aliases, nil)
}

// IsOutboundPreTransportError reports whether err failed before contacting the
// outbound message transport.
func IsOutboundPreTransportError(err error, preTransportSentinels ...error) bool {
	if errors.Is(err, ErrApprovedTextMismatch) {
		return true
	}
	for _, sentinel := range preTransportSentinels {
		if sentinel != nil && errors.Is(err, sentinel) {
			return true
		}
	}
	var rpcErr *rpc.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == assistantwire.CodeInboxSendUnrecorded
}

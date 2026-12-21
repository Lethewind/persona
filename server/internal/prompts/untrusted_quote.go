package prompts

import "strings"

// RenderUntrustedQuotedContent wraps quoted or forwarded content that may carry untrusted external data (a third
// party's message or card a channel hands on) inside <untrusted_quoted_content>, its angle brackets escaped so the
// content cannot close the tag (shared/untrusted_quote). A turn carrying the tag is an external-data turn
// (internal/assistant/autonomy DetectExternalDataTurn).
func RenderUntrustedQuotedContent(raw string) string {
	escaped := strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(raw)
	return strings.TrimSpace(render("shared/untrusted_quote", struct{ Text string }{Text: escaped}))
}

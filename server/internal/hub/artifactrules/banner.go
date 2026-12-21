package artifactrules

import "bytes"

// BannerHTML is the fixed "Published with Persona" badge injected into an entry HTML page when the operator
// enables the banner. It is a static, self-contained inline element.
const BannerHTML = `<div style="position:fixed;right:12px;bottom:10px;z-index:2147483647;font:12px/1.3 -apple-system,BlinkMacSystemFont,sans-serif;padding:4px 8px;border-radius:6px;background:rgba(15,23,42,.72);color:#f8fafc;pointer-events:none">Published with Persona</div>`

// InjectBanner appends the banner before the last </body> tag (case-insensitive); pages without one get it
// appended. It never changes the bytes outside the insertion point.
func InjectBanner(htmlBytes []byte) []byte {
	low := bytes.ToLower(htmlBytes)
	idx := bytes.LastIndex(low, []byte("</body>"))
	if idx < 0 {
		return append(bytes.Clone(htmlBytes), []byte(BannerHTML)...)
	}
	out := make([]byte, 0, len(htmlBytes)+len(BannerHTML))
	out = append(out, htmlBytes[:idx]...)
	out = append(out, []byte(BannerHTML)...)
	out = append(out, htmlBytes[idx:]...)
	return out
}

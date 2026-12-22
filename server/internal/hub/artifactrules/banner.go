package artifactrules

import "bytes"

// BannerHTML is the fixed "Published with Persona" badge injected into an entry HTML page when the operator
// enables the banner. It is a static, self-contained inline element.
const BannerHTML = `<div style="position:fixed;right:12px;bottom:10px;z-index:2147483647;font:12px/1.3 -apple-system,BlinkMacSystemFont,sans-serif;padding:4px 8px;border-radius:6px;background:rgba(15,23,42,.72);color:#f8fafc;pointer-events:none">Published with Persona</div>`

// InjectBanner appends the banner before the last </body> tag (case-insensitive); pages without one get it
// appended. It never changes the bytes outside the insertion point.
func InjectBanner(htmlBytes []byte) []byte {
	idx := lastIndexASCIICaseInsensitive(htmlBytes, "</body>")
	if idx < 0 {
		return append(bytes.Clone(htmlBytes), []byte(BannerHTML)...)
	}
	out := make([]byte, 0, len(htmlBytes)+len(BannerHTML))
	out = append(out, htmlBytes[:idx]...)
	out = append(out, []byte(BannerHTML)...)
	out = append(out, htmlBytes[idx:]...)
	return out
}

// lastIndexASCIICaseInsensitive returns the byte offset of the last ASCII case-insensitive match of
// lowerNeedle (lowercase ASCII) in haystack, or -1 if absent. Scanning haystack directly avoids
// byte-offset drift from Unicode runes whose UTF-8 byte length changes under bytes.ToLower.
func lastIndexASCIICaseInsensitive(haystack []byte, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return len(haystack)
	}
	if len(haystack) < n {
		return -1
	}
	for i := len(haystack) - n; i >= 0; i-- {
		matched := true
		for j := 0; j < n; j++ {
			b := haystack[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

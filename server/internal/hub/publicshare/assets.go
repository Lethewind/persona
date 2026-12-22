package publicshare

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
)

func WriteAsset(w http.ResponseWriter, r *http.Request, asset *db.ReviewSnapshotAsset) bool {
	data := asset.Data
	if asset.MimeType == "image/svg+xml" {
		cleaned, err := sanitizeSVGBytes(asset.Data)
		if err != nil {
			return false
		}
		data = cleaned
	}
	Headers(w)
	// Isolate standalone asset tabs via sandbox CSP while still allowing <img> rendering.
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Type", asset.MimeType)
	w.Header().Set("Content-Disposition", cmp.Or(mime.FormatMediaType("inline", map[string]string{"filename": asset.Filename}), "inline"))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
	return true
}

func ValidateAsset(declaredMime string, data []byte) (string, []byte, error) {
	mt, _, err := mime.ParseMediaType(declaredMime)
	if err != nil {
		mt = ""
	}
	switch mt {
	case "image/png":
		if !bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return "", nil, errors.New("PNG header mismatch")
		}
		return mt, data, nil
	case "image/jpeg":
		if !bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
			return "", nil, errors.New("JPEG header mismatch")
		}
		return mt, data, nil
	case "image/gif":
		if !bytes.HasPrefix(data, []byte("GIF87a")) && !bytes.HasPrefix(data, []byte("GIF89a")) {
			return "", nil, errors.New("GIF header mismatch")
		}
		return mt, data, nil
	case "image/webp":
		if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
			return "", nil, errors.New("WEBP header mismatch")
		}
		return mt, data, nil
	case "image/svg+xml":
		clean, err := sanitizeSVGBytes(data)
		if err != nil {
			return "", nil, err
		}
		return mt, clean, nil
	default:
		return "", nil, errors.New("unsupported asset mime type")
	}
}

var allowedSVGElements = map[string]bool{
	"svg": true, "g": true, "path": true, "rect": true, "circle": true, "ellipse": true,
	"line": true, "polyline": true, "polygon": true, "text": true, "tspan": true,
	"defs": true, "lineargradient": true, "radialgradient": true, "stop": true,
	"clippath": true, "mask": true, "pattern": true, "marker": true, "title": true,
	"desc": true, "symbol": true, "use": true,
}

const (
	svgXMLNamespace   = "http://www.w3.org/2000/svg"
	xlinkXMLNamespace = "http://www.w3.org/1999/xlink"
)

var allowedSVGAttrs = map[string]bool{
	"viewbox": true, "width": true, "height": true,
	"x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "rx": true, "ry": true,
	"d": true, "points": true, "transform": true, "fill": true, "fill-opacity": true,
	"fill-rule": true, "stroke": true, "stroke-width": true, "stroke-opacity": true,
	"stroke-linecap": true, "stroke-linejoin": true, "stroke-dasharray": true,
	"opacity": true, "id": true, "class": true, "preserveaspectratio": true,
	"offset": true, "stop-color": true, "stop-opacity": true,
	"gradientunits": true, "gradienttransform": true, "patternunits": true,
	"clip-path": true, "mask": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"markerwidth": true, "markerheight": true, "refx": true, "refy": true, "orient": true,
	"font-family": true, "font-size": true, "font-weight": true, "text-anchor": true,
	"dominant-baseline": true, "dx": true, "dy": true, "textlength": true,
	"href": true, "xlink:href": true, "role": true, "aria-label": true,
}

var cssPresentationSVGAttrs = map[string]bool{
	"fill": true, "stroke": true, "stop-color": true, "clip-path": true,
	"mask": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"transform": true, "gradienttransform": true, "font-family": true,
}

func isSafeSVGFragmentRef(val string) bool {
	if len(val) < 2 || val[0] != '#' {
		return false
	}
	for _, r := range val[1:] {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '#', '/', '\\', ':', '?', '&', '"', '\'', '(', ')', '<', '>', ';':
			return false
		}
	}
	return true
}

func allSVGURLsAreLocalFragments(val string) bool {
	lower := strings.ToLower(val)
	pos := 0
	for {
		rel := strings.Index(lower[pos:], "url(")
		if rel < 0 {
			return true
		}
		start := pos + rel + len("url(")
		endRel := strings.IndexByte(lower[start:], ')')
		if endRel < 0 {
			return false
		}
		inner := strings.TrimSpace(lower[start : start+endRel])
		if len(inner) >= 2 && ((inner[0] == '"' && inner[len(inner)-1] == '"') || (inner[0] == '\'' && inner[len(inner)-1] == '\'')) {
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
		}
		if !isSafeSVGFragmentRef(inner) {
			return false
		}
		pos = start + endRel + 1
	}
}

func stripASCIIControlsAndSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// sanitizeSVGBytes parses an SVG XML stream and strips active/scriptable elements
// (<script>, <foreignObject>, etc.), foreign namespaces, event handlers (on*), external URLs, and unsafe attributes.
func sanitizeSVGBytes(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("SVG must be valid UTF-8")
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	hasRootSVG := false
	rootClosed := false
	rootHasXLinkNS := false
	depth := 0
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("invalid SVG XML")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if rootClosed {
				return nil, errors.New("SVG must have a single root element")
			}
			allowedNS := t.Name.Space == "" || t.Name.Space == svgXMLNamespace
			name := strings.ToLower(t.Name.Local)
			if !hasRootSVG {
				if skipDepth > 0 || name != "svg" || !allowedNS {
					return nil, errors.New("SVG root element must be <svg>")
				}
				hasRootSVG = true
			} else if skipDepth > 0 || !allowedNS || !allowedSVGElements[name] {
				skipDepth++
				continue
			}
			cleanAttrs := make([]xml.Attr, 0, len(t.Attr)+2)
			seenAttrs := make(map[string]bool, len(t.Attr)+2)
			if depth == 0 {
				cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: svgXMLNamespace})
				seenAttrs["xmlns"] = true
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Space, "xmlns") && strings.EqualFold(a.Name.Local, "xlink") && a.Value == xlinkXMLNamespace {
						cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns:xlink"}, Value: xlinkXMLNamespace})
						seenAttrs["xmlns:xlink"] = true
						rootHasXLinkNS = true
						break
					}
				}
			}
			for _, a := range t.Attr {
				if (a.Name.Space == "" && strings.EqualFold(a.Name.Local, "xmlns")) || strings.EqualFold(a.Name.Space, "xmlns") {
					continue
				}
				attrLocal := strings.ToLower(a.Name.Local)
				attrName := attrLocal
				emitLocal := a.Name.Local
				isXLink := false
				if a.Name.Space != "" {
					if a.Name.Space == xlinkXMLNamespace || strings.EqualFold(a.Name.Space, "xlink") {
						attrName = "xlink:" + attrLocal
						emitLocal = "xlink:" + a.Name.Local
						isXLink = true
					} else {
						continue
					}
				}
				if strings.HasPrefix(attrName, "on") || !allowedSVGAttrs[attrName] || seenAttrs[attrName] {
					continue
				}
				val := strings.TrimSpace(a.Value)
				if attrName == "href" || attrName == "xlink:href" {
					// Only internal fragment references (#id) are permitted in frozen SVGs.
					if !isSafeSVGFragmentRef(val) {
						continue
					}
				}
				compactLower := strings.ToLower(stripASCIIControlsAndSpace(val))
				if strings.Contains(compactLower, "javascript:") || strings.Contains(compactLower, "vbscript:") || strings.Contains(compactLower, "data:") {
					continue
				}
				if cssPresentationSVGAttrs[attrName] && strings.ContainsRune(val, '\\') {
					continue
				}
				if strings.Contains(strings.ToLower(val), "url(") && !allSVGURLsAreLocalFragments(val) {
					continue
				}
				if isXLink && !rootHasXLinkNS && !seenAttrs["xmlns:xlink"] {
					cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns:xlink"}, Value: xlinkXMLNamespace})
					seenAttrs["xmlns:xlink"] = true
				}
				seenAttrs[attrName] = true
				cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: emitLocal}, Value: a.Value})
			}
			outStart := xml.StartElement{Name: xml.Name{Local: t.Name.Local}, Attr: cleanAttrs}
			if err := enc.EncodeToken(outStart); err != nil {
				return nil, err
			}
			depth++
		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if err := enc.EncodeToken(xml.EndElement{Name: xml.Name{Local: t.Name.Local}}); err != nil {
				return nil, err
			}
			depth--
			if depth == 0 && hasRootSVG {
				rootClosed = true
			}
		case xml.CharData:
			if skipDepth > 0 {
				continue
			}
			if !hasRootSVG || rootClosed {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, errors.New("invalid SVG XML")
				}
				continue
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}
		case xml.Comment, xml.Directive, xml.ProcInst:
			// Strip comments, DOCTYPE directives, and processing instructions.
			continue
		}
	}
	if !hasRootSVG {
		return nil, errors.New("missing <svg> root element")
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func SanitizeAssetFilename(name, ref string) string {
	base := strings.TrimSpace(name)
	if base == "" {
		base = path.Base(strings.ReplaceAll(ref, "\\", "/"))
	}
	base = filepath.Base(base)
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return -1
		}
		return r
	}, base)
	if base == "" || base == "." || base == ".." {
		return "asset"
	}
	if len(base) > 120 {
		cut := 120
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		base = base[:cut]
	}
	return base
}

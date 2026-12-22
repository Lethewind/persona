// Package rig loads rig2d-pack v1 and renders animated frames.
package rig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Keep image references inside an os.Root and bound untrusted input.

const (
	pkFormat  = "rig2d-pack"
	pkVersion = 1

	// pkMaxSide is the largest canvas side a pack may have (MAX_SIDE).
	pkMaxSide = 4096

	// Bounds for untrusted file reads. pack.json/SHA256SUMS are text; PNG
	// bytes and decoded pixels are capped independently.
	pkMaxTextBytes  = 16 << 20
	pkMaxImageBytes = 128 << 20
	pkMaxPixels     = int64(pkMaxSide) * int64(pkMaxSide)

	pkSumsFile = "SHA256SUMS"

	// Rig defaults for a 512x512 canvas; scaled with min(W, H) / 512.
	pkDefaultPinMargin = 16.0
	pkDefaultTurnPx    = 3.0
	pkDefaultFaceTurn  = 7.0
	pkDefaultBreathAmp = 1.6

	pkFaceScaleX  = 0.69
	pkFaceScaleY  = 0.6
	pkFaceDrop    = 0.06
	pkFaceFeather = 0.78
	pkBodyOverlap = 0.045
	pkBodyFeather = 1.33
)

var (
	pkIDRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	pkVariantRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	pkNameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	pkSumLineRE = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)
	pkPNGSig    = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

	pkRequiredEyeStates   = []string{"open", "half", "closed"}
	pkRequiredMouthShapes = []string{"X", "A", "I", "U", "E", "O"}
	pkRegionNames         = []string{"head", "face", "body", "hair"}
	pkLookKeys            = []string{"eyes", "mouth_rest", "brows", "overlays", "deform", "gaze"}
)

// PackError is a pack directory missing, malformed or inconsistent. The
// message is one line naming file and field, matching rig2d.pack.PackError.
type PackError struct {
	Msg string
}

func (e *PackError) Error() string { return e.Msg }

func pkPackError(format string, args ...any) error {
	return &PackError{Msg: fmt.Sprintf(format, args...)}
}

// pkIsExtensionKey reports keys starting with "_" or "x-": comments and
// extensions, accepted anywhere and ignored.
func pkIsExtensionKey(key string) bool {
	return strings.HasPrefix(key, "_") || strings.HasPrefix(key, "x-")
}

// pkShow renders a short JSON rendering of a bad value for an error message,
// mirroring pack._show (compact Python json.dumps, raw UTF-8, 80 char cap).
func pkShow(v any) string {
	text := pkShowValue(v)
	if utf8.RuneCountInString(text) <= 80 {
		return text
	}
	r := []rune(text)
	return string(r[:77]) + "..."
}

func pkShowString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func pkShowValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case string:
		return pkShowString(x)
	case json.Number:
		return x.String()
	case float64:
		if math.IsNaN(x) {
			return "NaN"
		}
		if math.IsInf(x, 1) {
			return "Infinity"
		}
		if math.IsInf(x, -1) {
			return "-Infinity"
		}
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatFloat(x, 'f', 0, 64) + ".0"
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = pkShowValue(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case Doc:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, pkShowString(k)+": "+pkShowValue(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprintf("%v", v)
	}
}

// pkPyG formats a float like Python's f"{x:g}" (six significant digits).
func pkPyG(v float64) string {
	return strconv.FormatFloat(v, 'g', 6, 64)
}

func pkListRepr(keys []string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "'" + k + "'"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func pkFail(field, expected string, got any) error {
	return pkPackError("pack.json: %s: expected %s, got %s", field, expected, pkShow(got))
}

// pkFloat extracts a JSON number. Booleans are not numbers.
func pkFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// pkInt extracts a JSON integer token (512, not 512.0), mirroring Python's
// isinstance(v, int) check after json decoding.
func pkInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		s := x.String()
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return int(n), true
	case int:
		return x, true
	case int64:
		return int(x), true
	}
	return 0, false
}

func pkFiniteNumber(v any) (float64, bool) {
	f, ok := pkFloat(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func pkObj(v any, field string, required, optional []string) (Doc, error) {
	m, ok := v.(Doc)
	if !ok {
		return nil, pkFail(field, "an object", v)
	}
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, k := range required {
		allowed[k] = true
	}
	for _, k := range optional {
		allowed[k] = true
	}
	var unknown []string
	for k := range m {
		if !allowed[k] && !pkIsExtensionKey(k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		keys := append(append([]string{}, required...), optional...)
		sort.Strings(keys)
		return nil, pkFail(field, "only the keys "+pkListRepr(keys), unknown[0])
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			return nil, pkPackError("pack.json: %s: missing required key '%s'", field, k)
		}
	}
	out := Doc{}
	for k, val := range m {
		if !pkIsExtensionKey(k) {
			out[k] = val
		}
	}
	return out, nil
}

func pkNum(v any, field string, lo, hi float64, what string) (float64, error) {
	f, ok := pkFiniteNumber(v)
	if !ok || f < lo || f > hi {
		rng := ""
		if !(math.IsInf(lo, -1) && math.IsInf(hi, 1)) {
			rng = " in [" + pkPyG(lo) + ", " + pkPyG(hi) + "]"
		}
		return 0, pkFail(field, what+rng, v)
	}
	return f, nil
}

func pkIntRange(v any, field string, lo, hi int) (int, error) {
	n, ok := pkInt(v)
	if !ok || n < lo || n > hi {
		return 0, pkFail(field, fmt.Sprintf("an integer in [%d, %d]", lo, hi), v)
	}
	return n, nil
}

func pkStr(v any, field string, re *regexp.Regexp, what string) (string, error) {
	s, ok := v.(string)
	if !ok || (re != nil && !re.MatchString(s)) || (re == nil && s == "") {
		expected := what
		if re != nil {
			expected = what + " matching " + re.String()
		}
		return "", pkFail(field, expected, v)
	}
	return s, nil
}

func pkNumbers(v any, field string, n int, what string) ([]float64, error) {
	a, ok := v.([]any)
	if !ok || len(a) != n {
		return nil, pkFail(field, what, v)
	}
	out := make([]float64, n)
	for i, x := range a {
		f, ok := pkFiniteNumber(x)
		if !ok {
			return nil, pkFail(field, what, v)
		}
		out[i] = f
	}
	return out, nil
}

func pkColor(v any, field string) ([3]int, error) {
	a, ok := v.([]any)
	if !ok || len(a) != 3 {
		return [3]int{}, pkFail(field, "[r, g, b] with integers 0..255", v)
	}
	var c [3]int
	for i, x := range a {
		n, ok := pkInt(x)
		if !ok || n < 0 || n > 255 {
			return [3]int{}, pkFail(field, "[r, g, b] with integers 0..255", v)
		}
		c[i] = n
	}
	return c, nil
}

func pkRect(v any, field string, wCanvas, hCanvas int) ([4]int, error) {
	a, ok := v.([]any)
	if !ok || len(a) != 4 {
		return [4]int{}, pkFail(field, "[x, y, w, h] (integers)", v)
	}
	var r [4]int
	for i, x := range a {
		n, ok := pkInt(x)
		if !ok {
			return [4]int{}, pkFail(field, "[x, y, w, h] (integers)", v)
		}
		r[i] = n
	}
	x, y, w, h := r[0], r[1], r[2], r[3]
	if w < 1 || h < 1 || x < 0 || y < 0 || x+w > wCanvas || y+h > hCanvas {
		return [4]int{}, pkFail(field,
			fmt.Sprintf("[x, y, w, h] with w, h >= 1 inside the %dx%d canvas", wCanvas, hCanvas), v)
	}
	return r, nil
}

func pkRectRepr(r [4]int) string {
	return fmt.Sprintf("[%d, %d, %d, %d]", r[0], r[1], r[2], r[3])
}

func pkPath(v any, field string) (string, error) {
	s, ok := v.(string)
	if !ok || s == "" {
		return "", pkFail(field, "a relative path to a .png file", v)
	}
	parts := strings.Split(s, "/")
	bad := strings.Contains(s, `\`) || strings.HasPrefix(s, "/") ||
		strings.Contains(parts[0], ":")
	if !bad {
		for _, p := range parts {
			if p == "" || p == "." || p == ".." {
				bad = true
				break
			}
		}
	}
	if bad || !strings.HasSuffix(strings.ToLower(s), ".png") {
		return "", pkFail(field,
			"a relative path to a .png file (forward slashes, no '..', no absolute path)", v)
	}
	return s, nil
}

func pkSortedKeys(m Doc) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func pkNamedFiles(v any, field string, required ...string) (Doc, error) {
	m, ok := v.(Doc)
	if !ok || len(m) == 0 {
		return nil, pkFail(field, "a non-empty object {name: path}", v)
	}
	out := Doc{}
	for _, name := range pkSortedKeys(m) {
		if pkIsExtensionKey(name) {
			continue
		}
		if _, err := pkStr(name, field+" key", pkNameRE, "a name"); err != nil {
			return nil, err
		}
		p, err := pkPath(m[name], field+"."+name)
		if err != nil {
			return nil, err
		}
		out[name] = p
	}
	var missing []string
	for _, n := range required {
		if _, ok := out[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return nil, pkPackError("pack.json: %s: missing required %s (required: %s)",
			field, strings.Join(missing, ", "), strings.Join(required, ", "))
	}
	return out, nil
}

func pkStateFiles(v any, field string, states map[string]bool) (Doc, error) {
	if s, ok := v.(string); ok {
		p, err := pkPath(s, field)
		if err != nil {
			return nil, err
		}
		return Doc{"open": p}, nil
	}
	out, err := pkNamedFiles(v, field)
	if err != nil {
		return nil, err
	}
	var openLike []string
	for s := range states {
		if s != "half" && s != "closed" {
			openLike = append(openLike, s)
		}
	}
	sort.Strings(openLike)
	for _, state := range pkSortedKeys(out) {
		allowed := false
		for _, s := range openLike {
			if s == state {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, pkFail(field+"."+state,
				"an open-like eye state of this part ("+strings.Join(openLike, ", ")+
					"; the iris is never drawn in half/closed: paint it into those sprites)", state)
		}
	}
	return out, nil
}

// pkRound rounds a float to digits decimal places with ties-to-even, matching
// Python's round on the exact binary value.
func pkRound(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	rat := new(big.Rat).SetFloat64(v)
	if rat == nil {
		return v
	}
	pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	scaled := new(big.Rat).Mul(rat, new(big.Rat).SetInt(pow))
	num := new(big.Int).Set(scaled.Num())
	den := scaled.Denom()
	floor := new(big.Int).Quo(num, den)
	rem := new(big.Int).Rem(num, den)
	if num.Sign() < 0 && rem.Sign() != 0 {
		floor.Sub(floor, big.NewInt(1))
		rem.Add(rem, den)
	}
	twice := new(big.Int).Mul(rem, big.NewInt(2))
	cmp := twice.Cmp(den)
	k := new(big.Int).Set(floor)
	switch {
	case cmp > 0:
		k.Add(k, big.NewInt(1))
	case cmp == 0:
		if k.Bit(0) == 1 {
			k.Add(k, big.NewInt(1))
		}
	}
	res := new(big.Rat).SetFrac(k, pow)
	f, _ := res.Float64()
	return f
}

func pkRoundInt(v float64) int {
	return int(pkRound(v, 0))
}

// pkRoundNP mirrors rounding of a numpy float64 scalar by Python's built-in
// round(): np.round(x, d) evaluates rint(x*10^d)/10^d in float64, which differs
// from Python's exact decimal rounding at binary tie-adjacent values. The mask
// region box returns numpy scalars in the reference loader, so its derived defaults use it.
func pkRoundNP(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	pow := math.Pow10(digits)
	return math.RoundToEven(v*pow) / pow
}

// pkNormalize converts decoded JSON numbers (json.Number) to float64 so the
// normalized Spec is JSON-like: numbers float64, arrays []any, objects Doc.
func pkNormalize(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case Doc:
		m := make(Doc, len(x))
		for k, val := range x {
			m[k] = pkNormalize(val)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i := range x {
			a[i] = pkNormalize(x[i])
		}
		return a
	default:
		return v
	}
}

func pkClone(v any) any {
	switch x := v.(type) {
	case Doc:
		if x == nil {
			return nil
		}
		m := make(Doc, len(x))
		for k, val := range x {
			m[k] = pkClone(val)
		}
		return m
	case []any:
		if x == nil {
			return nil
		}
		a := make([]any, len(x))
		for i := range x {
			a[i] = pkClone(x[i])
		}
		return a
	default:
		return x
	}
}

func pkDoc(v any) Doc {
	m, _ := v.(Doc)
	return m
}

func pkDocOf(m Doc, key string) Doc {
	return pkDoc(m[key])
}

func pkStringSlice(keys Doc) []string {
	return pkSortedKeys(keys)
}

// ---------------------------------------------------------------- parsing

func pkParseEyePart(v any, field string, index int, size [2]int, used map[string]bool) (Doc, error) {
	e, err := pkObj(v, field, []string{"rect", "states"}, []string{"name", "iris"})
	if err != nil {
		return nil, err
	}
	defaultName := "eyes"
	if index != 0 {
		defaultName = fmt.Sprintf("eyes%d", index+1)
	}
	name, err := pkStr(pkOr(e, "name", defaultName), field+".name", pkNameRE, "a name")
	if err != nil {
		return nil, err
	}
	if used[name] {
		return nil, pkFail(field+".name", "a name not used by another eye part", name)
	}
	used[name] = true
	rect, err := pkRect(e["rect"], field+".rect", size[0], size[1])
	if err != nil {
		return nil, err
	}
	states, err := pkNamedFiles(e["states"], field+".states", pkRequiredEyeStates...)
	if err != nil {
		return nil, err
	}
	part := Doc{
		"name":   name,
		"rect":   []any{float64(rect[0]), float64(rect[1]), float64(rect[2]), float64(rect[3])},
		"states": states,
		"iris":   nil,
	}
	if _, ok := e["iris"]; !ok {
		return part, nil
	}
	f := field + ".iris"
	irisIn, err := pkObj(e["iris"], f, []string{"image", "centers", "range"}, []string{"clip", "over"})
	if err != nil {
		return nil, err
	}
	centersIn, ok := irisIn["centers"].([]any)
	if !ok || len(centersIn) == 0 {
		return nil, pkFail(f+".centers", "a non-empty list of [x, y] (one per eye in the rect)", irisIn["centers"])
	}
	x, y, w, h := rect[0], rect[1], rect[2], rect[3]
	centers := make([]any, 0, len(centersIn))
	for i, c := range centersIn {
		cxy, err := pkNumbers(c, fmt.Sprintf("%s.centers[%d]", f, i), 2, "[x, y] canvas coordinates")
		if err != nil {
			return nil, err
		}
		cx, cy := cxy[0], cxy[1]
		if !(float64(x) <= cx && cx <= float64(x+w) &&
			float64(y) <= cy && cy <= float64(y+h)) {
			return nil, pkFail(fmt.Sprintf("%s.centers[%d]", f, i),
				"a point inside the eye rect "+pkRectRepr(rect), c)
		}
		centers = append(centers, []any{cx, cy})
	}
	rng, err := pkNumbers(irisIn["range"], f+".range", 2, "[rx, ry] (pixels, >= 0)")
	if err != nil {
		return nil, err
	}
	if rng[0] < 0 || rng[1] < 0 {
		return nil, pkFail(f+".range", "[rx, ry] (pixels, >= 0)", irisIn["range"])
	}
	stateSet := map[string]bool{}
	for s := range states {
		stateSet[s] = true
	}
	clip := Doc{}
	if _, ok := irisIn["clip"]; ok {
		clip, err = pkStateFiles(irisIn["clip"], f+".clip", stateSet)
		if err != nil {
			return nil, err
		}
	}
	over := Doc{}
	if _, ok := irisIn["over"]; ok {
		over, err = pkStateFiles(irisIn["over"], f+".over", stateSet)
		if err != nil {
			return nil, err
		}
	}
	image, err := pkPath(irisIn["image"], f+".image")
	if err != nil {
		return nil, err
	}
	part["iris"] = Doc{
		"image":   image,
		"centers": centers,
		"range":   []any{rng[0], rng[1]},
		"clip":    clip,
		"over":    over,
	}
	return part, nil
}

func pkOr(m Doc, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

func pkParseParts(v any, size [2]int) (Doc, error) {
	p, err := pkObj(v, "parts", []string{"eyes", "mouth"}, []string{"brows", "overlays"})
	if err != nil {
		return nil, err
	}
	eyesIn, ok := p["eyes"].([]any)
	if !ok {
		eyesIn = []any{p["eyes"]}
	}
	if len(eyesIn) == 0 {
		return nil, pkFail("parts.eyes", "an eye part object or a non-empty list of them", p["eyes"])
	}
	used := map[string]bool{}
	eyes := make([]any, 0, len(eyesIn))
	for i, e := range eyesIn {
		part, err := pkParseEyePart(e, fmt.Sprintf("parts.eyes[%d]", i), i, size, used)
		if err != nil {
			return nil, err
		}
		eyes = append(eyes, part)
	}
	firstStates := pkDoc(eyes[0])["states"].(Doc)
	firstKeys := pkSortedKeys(firstStates)
	firstSet := map[string]bool{}
	for _, k := range firstKeys {
		firstSet[k] = true
	}
	for i := 1; i < len(eyes); i++ {
		st := pkDoc(eyes[i])["states"].(Doc)
		keys := pkSortedKeys(st)
		if len(keys) != len(firstKeys) {
			return nil, pkFail(fmt.Sprintf("parts.eyes[%d].states", i),
				"the same states as parts.eyes[0] ("+strings.Join(firstKeys, ", ")+")", keys)
		}
		for _, k := range keys {
			if !firstSet[k] {
				return nil, pkFail(fmt.Sprintf("parts.eyes[%d].states", i),
					"the same states as parts.eyes[0] ("+strings.Join(firstKeys, ", ")+")", keys)
			}
		}
	}
	m, err := pkObj(p["mouth"], "parts.mouth", []string{"rect", "shapes"}, nil)
	if err != nil {
		return nil, err
	}
	mouthRect, err := pkRect(m["rect"], "parts.mouth.rect", size[0], size[1])
	if err != nil {
		return nil, err
	}
	mouthShapes, err := pkNamedFiles(m["shapes"], "parts.mouth.shapes", pkRequiredMouthShapes...)
	if err != nil {
		return nil, err
	}
	mouth := Doc{
		"rect":   []any{float64(mouthRect[0]), float64(mouthRect[1]), float64(mouthRect[2]), float64(mouthRect[3])},
		"shapes": mouthShapes,
	}
	var brows any
	if _, ok := p["brows"]; ok {
		b, err := pkObj(p["brows"], "parts.brows", []string{"rect", "states"}, nil)
		if err != nil {
			return nil, err
		}
		br, err := pkRect(b["rect"], "parts.brows.rect", size[0], size[1])
		if err != nil {
			return nil, err
		}
		states, err := pkNamedFiles(b["states"], "parts.brows.states")
		if err != nil {
			return nil, err
		}
		brows = Doc{
			"rect":   []any{float64(br[0]), float64(br[1]), float64(br[2]), float64(br[3])},
			"states": states,
		}
	}
	overlays := Doc{}
	ov, exists := p["overlays"]
	if !exists {
		ov = Doc{}
	}
	ovm, ok := ov.(Doc)
	if !ok {
		return nil, pkFail("parts.overlays", "an object {name: {rect, image}}", ov)
	}
	for _, name := range pkSortedKeys(ovm) {
		if pkIsExtensionKey(name) {
			continue
		}
		f := "parts.overlays." + name
		if _, err := pkStr(name, "parts.overlays key", pkNameRE, "a name"); err != nil {
			return nil, err
		}
		o, err := pkObj(ovm[name], f, []string{"rect", "image"}, nil)
		if err != nil {
			return nil, err
		}
		r, err := pkRect(o["rect"], f+".rect", size[0], size[1])
		if err != nil {
			return nil, err
		}
		img, err := pkPath(o["image"], f+".image")
		if err != nil {
			return nil, err
		}
		overlays[name] = Doc{
			"rect":  []any{float64(r[0]), float64(r[1]), float64(r[2]), float64(r[3])},
			"image": img,
		}
	}
	return Doc{
		"eyes":     eyes,
		"mouth":    mouth,
		"brows":    brows,
		"overlays": overlays,
	}, nil
}

// pkOverrideFiles validates a {name: path} override and checks names are known.
func pkOverrideFiles(src any, f string, known Doc) (Doc, error) {
	got, err := pkNamedFiles(src, f)
	if err != nil {
		return nil, err
	}
	knownKeys := pkSortedKeys(known)
	for _, name := range pkSortedKeys(got) {
		if _, ok := known[name]; !ok {
			return nil, pkFail(f+"."+name,
				"one of the names defined in parts ("+strings.Join(knownKeys, ", ")+")", name)
		}
	}
	return got, nil
}

func pkParseOverrides(v any, field string, parts Doc) (Doc, error) {
	p, err := pkObj(v, field, nil, []string{"eyes", "mouth", "brows", "overlays"})
	if err != nil {
		return nil, err
	}
	out := Doc{}
	if _, ok := p["eyes"]; ok {
		eyesIn, ok := p["eyes"].([]any)
		if !ok {
			eyesIn = []any{p["eyes"]}
		}
		outEyes := Doc{}
		partsEyes := parts["eyes"].([]any)
		names := make([]string, len(partsEyes))
		for i, e := range partsEyes {
			names[i] = pkDoc(e)["name"].(string)
		}
		for i, ev := range eyesIn {
			f := fmt.Sprintf("%s.eyes[%d]", field, i)
			e, err := pkObj(ev, f, nil, []string{"name", "states", "iris"})
			if err != nil {
				return nil, err
			}
			idx := i
			if _, hasName := e["name"]; hasName {
				name, err := pkStr(e["name"], f+".name", nil, "a string")
				if err != nil {
					return nil, err
				}
				found := -1
				for j, n := range names {
					if n == name {
						found = j
						break
					}
				}
				if found < 0 {
					return nil, pkFail(f+".name",
						"the name of an eye part ("+strings.Join(names, ", ")+")", e["name"])
				}
				idx = found
			} else if i >= len(names) {
				return nil, pkFail(f, fmt.Sprintf("at most %d entries (one per eye part)", len(names)), ev)
			}
			eye := pkDoc(partsEyes[idx])
			entry := Doc{}
			if _, ok := e["states"]; ok {
				states, err := pkOverrideFiles(e["states"], f+".states", pkDoc(eye["states"]))
				if err != nil {
					return nil, err
				}
				entry["states"] = states
			}
			if _, ok := e["iris"]; ok {
				if eye["iris"] == nil {
					return nil, pkFail(f+".iris", "no iris override (this eye part has no iris)", e["iris"])
				}
				io, err := pkObj(e["iris"], f+".iris", nil, []string{"image", "clip", "over"})
				if err != nil {
					return nil, err
				}
				ir := Doc{}
				if _, ok := io["image"]; ok {
					img, err := pkPath(io["image"], f+".iris.image")
					if err != nil {
						return nil, err
					}
					ir["image"] = img
				}
				eyeIris := pkDoc(eye["iris"])
				for _, key := range []string{"clip", "over"} {
					if _, ok := io[key]; !ok {
						continue
					}
					stateSet := map[string]bool{}
					for s := range pkDoc(eye["states"]) {
						stateSet[s] = true
					}
					states, err := pkStateFiles(io[key], f+".iris."+key, stateSet)
					if err != nil {
						return nil, err
					}
					base := pkDoc(eyeIris[key])
					for _, state := range pkSortedKeys(states) {
						if _, ok := base[state]; !ok {
							return nil, pkFail(fmt.Sprintf("%s.iris.%s.%s", f, key, state),
								"a state that parts gives an iris "+key+" for", state)
						}
					}
					ir[key] = states
				}
				entry["iris"] = ir
			}
			outEyes[strconv.Itoa(idx)] = entry
		}
		out["eyes"] = outEyes
	}
	if _, ok := p["mouth"]; ok {
		m, err := pkObj(p["mouth"], field+".mouth", []string{"shapes"}, nil)
		if err != nil {
			return nil, err
		}
		shapes, err := pkOverrideFiles(m["shapes"], field+".mouth.shapes", pkDoc(pkDoc(parts["mouth"])["shapes"]))
		if err != nil {
			return nil, err
		}
		out["mouth"] = Doc{"shapes": shapes}
	}
	if _, ok := p["brows"]; ok {
		if parts["brows"] == nil {
			return nil, pkFail(field+".brows", "no brows override (parts has no brows)", p["brows"])
		}
		b, err := pkObj(p["brows"], field+".brows", []string{"states"}, nil)
		if err != nil {
			return nil, err
		}
		states, err := pkOverrideFiles(b["states"], field+".brows.states",
			pkDoc(pkDoc(parts["brows"])["states"]))
		if err != nil {
			return nil, err
		}
		out["brows"] = Doc{"states": states}
	}
	if _, ok := p["overlays"]; ok {
		ov, ok := p["overlays"].(Doc)
		if !ok {
			return nil, pkFail(field+".overlays", "an object {name: {image}}", p["overlays"])
		}
		outOverlays := Doc{}
		known := pkDoc(parts["overlays"])
		for _, name := range pkSortedKeys(ov) {
			if pkIsExtensionKey(name) {
				continue
			}
			if _, ok := known[name]; !ok {
				return nil, pkFail(field+".overlays."+name,
					"an overlay defined in parts ("+strings.Join(pkSortedKeys(known), ", ")+")", name)
			}
			o, err := pkObj(ov[name], field+".overlays."+name, []string{"image"}, nil)
			if err != nil {
				return nil, err
			}
			img, err := pkPath(o["image"], field+".overlays."+name+".image")
			if err != nil {
				return nil, err
			}
			outOverlays[name] = Doc{"image": img}
		}
		out["overlays"] = outOverlays
	}
	return out, nil
}

func pkParseVariants(v any, parts Doc, background [3]int) ([]any, error) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, pkFail("variants", "a non-empty list of {id, label, base}", v)
	}
	seen := map[string]bool{}
	out := make([]any, 0, len(list))
	bgNorm := []any{float64(background[0]), float64(background[1]), float64(background[2])}
	for i, entry := range list {
		f := fmt.Sprintf("variants[%d]", i)
		e, err := pkObj(entry, f, []string{"id", "base"}, []string{"label", "background", "parts"})
		if err != nil {
			return nil, err
		}
		vid, err := pkStr(e["id"], f+".id", pkVariantRE, "a variant id")
		if err != nil {
			return nil, err
		}
		if seen[vid] {
			return nil, pkFail(f+".id", "a unique variant id", vid)
		}
		seen[vid] = true
		label, err := pkStr(pkOr(e, "label", vid), f+".label", nil, "a string")
		if err != nil {
			return nil, err
		}
		base, err := pkPath(e["base"], f+".base")
		if err != nil {
			return nil, err
		}
		bg := bgNorm
		if _, ok := e["background"]; ok {
			c, err := pkColor(e["background"], f+".background")
			if err != nil {
				return nil, err
			}
			bg = []any{float64(c[0]), float64(c[1]), float64(c[2])}
		}
		overrides := Doc{}
		if _, ok := e["parts"]; ok {
			overrides, err = pkParseOverrides(e["parts"], f+".parts", parts)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, Doc{
			"id":         vid,
			"label":      label,
			"base":       base,
			"background": bg,
			"parts":      overrides,
		})
	}
	return out, nil
}

func pkParseRegion(v any, field string) (Doc, error) {
	r, err := pkObj(v, field, nil, []string{"ellipse", "rect", "mask", "feather"})
	if err != nil {
		return nil, err
	}
	shapes := []string{}
	for _, k := range []string{"ellipse", "rect", "mask"} {
		if _, ok := r[k]; ok {
			shapes = append(shapes, k)
		}
	}
	if len(shapes) != 1 {
		return nil, pkFail(field, `exactly one of "ellipse", "rect", "mask"`, v)
	}
	if _, ok := r["mask"]; ok {
		if _, hasFeather := r["feather"]; hasFeather {
			return nil, pkFail(field+".feather", "no feather with a mask (paint the falloff into the mask)", r["feather"])
		}
		mask, err := pkPath(r["mask"], field+".mask")
		if err != nil {
			return nil, err
		}
		return Doc{"mask": mask}, nil
	}
	shape := Doc{}
	var defaultFeather float64
	if _, ok := r["ellipse"]; ok {
		nums, err := pkNumbers(r["ellipse"], field+".ellipse", 4, "[cx, cy, rx, ry] with rx, ry > 0")
		if err != nil {
			return nil, err
		}
		if nums[2] <= 0 || nums[3] <= 0 {
			return nil, pkFail(field+".ellipse", "[cx, cy, rx, ry] with rx, ry > 0", r["ellipse"])
		}
		defaultFeather = 0.25 * math.Min(nums[2], nums[3])
		shape["ellipse"] = []any{nums[0], nums[1], nums[2], nums[3]}
	} else {
		nums, err := pkNumbers(r["rect"], field+".rect", 4, "[x, y, w, h] with w, h > 0")
		if err != nil {
			return nil, err
		}
		if nums[2] <= 0 || nums[3] <= 0 {
			return nil, pkFail(field+".rect", "[x, y, w, h] with w, h > 0", r["rect"])
		}
		defaultFeather = 0.125 * math.Min(nums[2], nums[3])
		shape["rect"] = []any{nums[0], nums[1], nums[2], nums[3]}
	}
	if _, ok := r["feather"]; ok {
		feather, err := pkNum(r["feather"], field+".feather", 0, 4096, "a number")
		if err != nil {
			return nil, err
		}
		shape["feather"] = feather
	} else {
		shape["feather"] = pkRound(defaultFeather, 2)
	}
	return shape, nil
}

// pkMaskValue mirrors mask_from_rgba's luma x alpha (OpenCV BT.601 fixed
// point coefficients followed by cv2.multiply(scale=1/255) rounding).
func pkMaskValue(img *image.NRGBA, x, y int) uint8 {
	i := img.PixOffset(x, y)
	r, g, b, a := int(img.Pix[i]), int(img.Pix[i+1]), int(img.Pix[i+2]), int(img.Pix[i+3])
	luma := (4899*r + 9617*g + 1868*b + 8192) >> 14
	v := (luma*a + 127) / 255
	if v > 255 {
		v = 255
	}
	return uint8(v)
}

func pkRegionBox(region Doc, images map[string]*image.NRGBA, field string) (cx, cy, halfW, halfH float64, err error) {
	if e, ok := region["ellipse"].([]any); ok {
		return e[0].(float64), e[1].(float64), e[2].(float64), e[3].(float64), nil
	}
	if rc, ok := region["rect"].([]any); ok {
		x, y, w, h := rc[0].(float64), rc[1].(float64), rc[2].(float64), rc[3].(float64)
		return x + w/2, y + h/2, w / 2, h / 2, nil
	}
	maskPath := region["mask"].(string)
	img := images[maskPath]
	if img == nil {
		return 0, 0, 0, 0, pkPackError("%s (%s.mask): image not loaded", maskPath, field)
	}
	b := img.Bounds()
	minX, maxX, minY, maxY := -1, -1, -1, -1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if pkMaskValue(img, x, y) >= 128 {
				if minX < 0 || x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if minY < 0 || y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if minX < 0 {
		return 0, 0, 0, 0, pkPackError("%s (%s.mask): the mask is empty (no pixel >= 50%%)", maskPath, field)
	}
	return (float64(minX) + float64(maxX)) / 2, (float64(minY) + float64(maxY)) / 2,
		(float64(maxX-minX) + 1) / 2, (float64(maxY-minY) + 1) / 2, nil
}

func pkScaledRegion(region Doc, sx, sy, drop, featherMul float64) Doc {
	if _, ok := region["mask"]; ok {
		return pkClone(region).(Doc)
	}
	out := Doc{}
	if e, ok := region["ellipse"].([]any); ok {
		cx, cy, rx, ry := e[0].(float64), e[1].(float64), e[2].(float64), e[3].(float64)
		out["ellipse"] = []any{
			pkRound(cx, 2),
			pkRound(cy+drop*ry, 2),
			pkRound(rx*sx, 2),
			pkRound(ry*sy, 2),
		}
	} else {
		rc := region["rect"].([]any)
		x, y, w, h := rc[0].(float64), rc[1].(float64), rc[2].(float64), rc[3].(float64)
		cx := x + w/2
		cy := y + h/2 + drop*h/2
		out["rect"] = []any{
			pkRound(cx-w*sx/2, 2),
			pkRound(cy-h*sy/2, 2),
			pkRound(w*sx, 2),
			pkRound(h*sy, 2),
		}
	}
	oldFeather := region["feather"].(float64)
	out["feather"] = pkRound(oldFeather*featherMul, 2)
	return out
}

func pkParseDeformers(v any) (Doc, error) {
	m, ok := v.(Doc)
	if !ok {
		return nil, pkFail("rig.deformers", "an object {name: [{at, radius, move}, ...]}", v)
	}
	out := Doc{}
	for _, name := range pkSortedKeys(m) {
		if pkIsExtensionKey(name) {
			continue
		}
		f := "rig.deformers." + name
		if _, err := pkStr(name, "rig.deformers key", pkNameRE, "a name"); err != nil {
			return nil, err
		}
		pts, ok := m[name].([]any)
		if !ok {
			pts = []any{m[name]}
		}
		if len(pts) == 0 {
			return nil, pkFail(f, "a non-empty list of {at, radius, move}", m[name])
		}
		parsed := make([]any, 0, len(pts))
		for i, p := range pts {
			d, err := pkObj(p, fmt.Sprintf("%s[%d]", f, i), []string{"at", "radius", "move"}, nil)
			if err != nil {
				return nil, err
			}
			at, err := pkNumbers(d["at"], fmt.Sprintf("%s[%d].at", f, i), 2, "[x, y] canvas coordinates")
			if err != nil {
				return nil, err
			}
			radius, err := pkNum(d["radius"], fmt.Sprintf("%s[%d].radius", f, i), 0.5, 4096, "a radius in pixels")
			if err != nil {
				return nil, err
			}
			move, err := pkNumbers(d["move"], fmt.Sprintf("%s[%d].move", f, i), 2, "[dx, dy] pixels at weight 1")
			if err != nil {
				return nil, err
			}
			parsed = append(parsed, Doc{
				"at":     []any{at[0], at[1]},
				"radius": radius,
				"move":   []any{move[0], move[1]},
			})
		}
		out[name] = parsed
	}
	return out, nil
}

func pkResolveRig(v any, size [2]int) (Doc, error) {
	r, err := pkObj(v, "rig", []string{"regions"},
		[]string{"neck", "pin_margin", "pin_edges", "motion_scale", "head", "breath", "deformers"})
	if err != nil {
		return nil, err
	}
	regionsV, err := pkObj(r["regions"], "rig.regions", []string{"head"}, []string{"face", "body", "hair"})
	if err != nil {
		return nil, err
	}
	regions := Doc{}
	for _, name := range pkRegionNames {
		if rv, ok := regionsV[name]; ok {
			region, err := pkParseRegion(rv, "rig.regions."+name)
			if err != nil {
				return nil, err
			}
			regions[name] = region
		}
	}
	w, h := float64(size[0]), float64(size[1])
	s := math.Min(w, h) / 512.0
	rig := Doc{"regions": regions}
	if _, ok := r["neck"]; ok {
		nxy, err := pkNumbers(r["neck"], "rig.neck", 2, "[x, y] canvas coordinates")
		if err != nil {
			return nil, err
		}
		nx, ny := nxy[0], nxy[1]
		if !(0 <= nx && nx <= w-1 && 0 <= ny && ny <= h-1) {
			return nil, pkFail("rig.neck", fmt.Sprintf("a point inside the %dx%d canvas", size[0], size[1]), r["neck"])
		}
		rig["neck"] = []any{nx, ny}
	}
	pinDefault := float64(max(1, pkRoundInt(pkDefaultPinMargin*s)))
	pinMargin, err := pkNum(pkOr(r, "pin_margin", pinDefault), "rig.pin_margin", 1, math.Min(w, h)/2, "pixels")
	if err != nil {
		return nil, err
	}
	rig["pin_margin"] = pinMargin
	pins := []any{true, true, true, true}
	if _, ok := r["pin_edges"]; ok {
		pinList, ok := r["pin_edges"].([]any)
		if !ok || len(pinList) != 4 {
			return nil, pkFail("rig.pin_edges", "[left, top, right, bottom] booleans", r["pin_edges"])
		}
		for _, b := range pinList {
			if _, ok := b.(bool); !ok {
				return nil, pkFail("rig.pin_edges", "[left, top, right, bottom] booleans", r["pin_edges"])
			}
		}
		pins = pinList
	}
	rig["pin_edges"] = pins
	motionDefault := pkRound(s, 6)
	motionScale, err := pkNum(pkOr(r, "motion_scale", motionDefault), "rig.motion_scale", 0.01, 64, "a number")
	if err != nil {
		return nil, err
	}
	rig["motion_scale"] = motionScale
	headIn := Doc{}
	if hv, ok := r["head"]; ok {
		headIn, err = pkObj(hv, "rig.head", nil, []string{"turn_px", "face_turn_px"})
		if err != nil {
			return nil, err
		}
	}
	turn, err := pkNum(pkOr(headIn, "turn_px", pkRound(pkDefaultTurnPx*s, 3)),
		"rig.head.turn_px", -256, 256, "a number")
	if err != nil {
		return nil, err
	}
	faceTurn, err := pkNum(pkOr(headIn, "face_turn_px", pkRound(pkDefaultFaceTurn*s, 3)),
		"rig.head.face_turn_px", -256, 256, "a number")
	if err != nil {
		return nil, err
	}
	rig["head"] = Doc{"turn_px": turn, "face_turn_px": faceTurn}
	breathIn := Doc{}
	if bv, ok := r["breath"]; ok {
		breathIn, err = pkObj(bv, "rig.breath", nil, []string{"amp_px", "ground"})
		if err != nil {
			return nil, err
		}
	}
	amp, err := pkNum(pkOr(breathIn, "amp_px", pkRound(pkDefaultBreathAmp*s, 3)),
		"rig.breath.amp_px", -256, 256, "a number")
	if err != nil {
		return nil, err
	}
	breath := Doc{"amp_px": amp}
	if _, ok := breathIn["ground"]; ok {
		ground, err := pkNum(breathIn["ground"], "rig.breath.ground", -16*pkMaxSide, 16*pkMaxSide, "a number")
		if err != nil {
			return nil, err
		}
		breath["ground"] = ground
	}
	rig["breath"] = breath
	deformersIn := any(Doc{})
	if dv, ok := r["deformers"]; ok {
		deformersIn = dv
	}
	deformers, err := pkParseDeformers(deformersIn)
	if err != nil {
		return nil, err
	}
	rig["deformers"] = deformers
	return rig, nil
}

func pkFillRigDefaults(rig Doc, size [2]int, images map[string]*image.NRGBA) error {
	w, h := float64(size[0]), float64(size[1])
	regions := pkDoc(rig["regions"])
	head := pkDoc(regions["head"])
	cx, cy, _, hh, err := pkRegionBox(head, images, "rig.regions.head")
	if err != nil {
		return err
	}
	bottom := cy + hh
	// Mask boxes come back as numpy float64 scalars in the reference loader; their rounds
	// use numpy's scale-and-rint semantics. Ellipse/rect boxes are plain
	// Python floats and use exact decimal rounding.
	round2 := pkRound
	if _, isMask := head["mask"]; isMask {
		round2 = pkRoundNP
	}
	if _, ok := regions["face"]; !ok {
		regions["face"] = pkScaledRegion(head, pkFaceScaleX, pkFaceScaleY, pkFaceDrop, pkFaceFeather)
	}
	if _, ok := regions["body"]; !ok {
		top := math.Min(h-1.0, round2(bottom-pkBodyOverlap*2*hh, 2))
		feather := 0.25 * hh
		if f, ok := head["feather"].(float64); ok {
			feather = f
		}
		regions["body"] = Doc{
			"rect":    []any{0.0, top, w, h - top},
			"feather": round2(feather*pkBodyFeather, 2),
		}
	}
	if _, ok := rig["neck"]; !ok {
		nx := round2(math.Min(math.Max(cx, 0.0), w-1.0), 2)
		ny := round2(math.Min(math.Max(bottom, 0.0), h-1.0), 2)
		rig["neck"] = []any{nx, ny}
	}
	breath := pkDoc(rig["breath"])
	ground, ok := breath["ground"].(float64)
	if !ok {
		ground = h
		breath["ground"] = ground
	}
	neckY := rig["neck"].([]any)[1].(float64)
	if ground < neckY+1.0 {
		return pkFail("rig.breath.ground",
			fmt.Sprintf("a y below the neck (%s) by at least 1 px", pkPyG(neckY)), ground)
	}
	rebuilt := Doc{}
	for _, name := range pkRegionNames {
		if r, ok := regions[name]; ok {
			rebuilt[name] = r
		}
	}
	rig["regions"] = rebuilt
	return nil
}

func pkParsePoster(v any, size [2]int) (Doc, error) {
	p, err := pkObj(v, "poster", nil, []string{"crop"})
	if err != nil {
		return nil, err
	}
	if _, ok := p["crop"]; !ok {
		return Doc{"crop": []any{0.0, 0.0, float64(size[0]), float64(size[1])}}, nil
	}
	crop, err := pkRect(p["crop"], "poster.crop", size[0], size[1])
	if err != nil {
		return nil, err
	}
	if crop[2] < 16 || crop[3] < 16 {
		return nil, pkFail("poster.crop", "[x, y, w, h] with w, h >= 16", p["crop"])
	}
	return Doc{"crop": []any{float64(crop[0]), float64(crop[1]), float64(crop[2]), float64(crop[3])}}, nil
}

func pkParseLook(v any, field string, parts Doc, deformers Doc) (Doc, error) {
	look, err := pkObj(v, field, nil, pkLookKeys)
	if err != nil {
		return nil, err
	}
	browStates := Doc{}
	if b := pkDoc(parts["brows"]); b != nil {
		browStates = pkDoc(b["states"])
	}
	type nameCheck struct {
		key   string
		names Doc
		what  string
	}
	checks := []nameCheck{
		{"eyes", pkDoc(pkDoc(parts["eyes"].([]any)[0])["states"]), "an eye state"},
		{"mouth_rest", pkDoc(pkDoc(parts["mouth"])["shapes"]), "a mouth shape"},
		{"brows", browStates, "a brow state"},
	}
	for _, c := range checks {
		if _, ok := look[c.key]; !ok {
			continue
		}
		val := look[c.key]
		s, isStr := val.(string)
		if !isStr {
			return nil, pkFail(field+"."+c.key,
				c.what+" ("+pkNameList(c.names)+")", val)
		}
		if _, ok := c.names[s]; !ok {
			return nil, pkFail(field+"."+c.key,
				c.what+" ("+pkNameList(c.names)+")", val)
		}
	}
	weightChecks := []struct {
		key   string
		known Doc
		lo    float64
		hi    float64
	}{
		{"overlays", pkDoc(parts["overlays"]), 0.0, 1.0},
		{"deform", deformers, -2.0, 2.0},
	}
	for _, c := range weightChecks {
		if _, ok := look[c.key]; !ok {
			continue
		}
		m, ok := look[c.key].(Doc)
		if !ok {
			return nil, pkFail(field+"."+c.key, "an object {name: weight}", look[c.key])
		}
		for _, name := range pkSortedKeys(m) {
			if _, ok := c.known[name]; !ok {
				return nil, pkFail(field+"."+c.key+"."+name,
					"a name defined in the pack ("+pkJoinNames(c.known, "none")+")", name)
			}
			if _, err := pkNum(m[name], field+"."+c.key+"."+name, c.lo, c.hi, "a number"); err != nil {
				return nil, err
			}
		}
	}
	if _, ok := look["gaze"]; ok {
		g, err := pkNumbers(look["gaze"], field+".gaze", 2, "[x, y] in -1..1")
		if err != nil {
			return nil, err
		}
		if g[0] < -1 || g[0] > 1 || g[1] < -1 || g[1] > 1 {
			return nil, pkFail(field+".gaze", "[x, y] in -1..1", look["gaze"])
		}
	}
	return pkNormalize(look).(Doc), nil
}

func pkNameList(names Doc) string {
	return pkJoinNames(names, "the pack has none")
}

func pkJoinNames(names Doc, empty string) string {
	keys := pkSortedKeys(names)
	if len(keys) == 0 {
		return empty
	}
	return strings.Join(keys, ", ")
}

func pkParseIdle(v any) (Doc, error) {
	m, ok := v.(Doc)
	if !ok {
		return nil, pkFail("idle", "an object", v)
	}
	idle := Doc{}
	for k, val := range m {
		if !pkIsExtensionKey(k) {
			idle[k] = val
		}
	}
	if _, ok := idle["blink_every_s"]; ok {
		nums, err := pkNumbers(idle["blink_every_s"], "idle.blink_every_s", 2, "[min, max] seconds, 0 < min <= max <= 60")
		if err != nil {
			return nil, err
		}
		lo, hi := nums[0], nums[1]
		if !(0 < lo && lo <= hi && hi <= 60) {
			return nil, pkFail("idle.blink_every_s",
				"[min, max] seconds, 0 < min <= max <= 60", idle["blink_every_s"])
		}
	}
	return pkNormalize(idle).(Doc), nil
}

// pkParseListen reads the optional listen object, how readily the character
// reacts while the user speaks, and fills in what it leaves out: the
// temperament's defaults, and the quiet ones without a temperament.
func pkParseListen(v any) (Doc, error) {
	m, err := pkObj(v, "listen", nil, []string{"temperament", "react", "intensity_max"})
	if err != nil {
		return nil, err
	}
	temperament := "quiet"
	if t, ok := m["temperament"]; ok {
		s, _ := t.(string)
		if _, known := listenTemperaments[s]; !known {
			return nil, pkFail("listen.temperament", `"quiet" or "lively"`, t)
		}
		temperament = s
	}
	l := listenTemperaments[temperament]
	if r, ok := m["react"]; ok {
		if l.React, err = pkNum(r, "listen.react", 0, 1, "a number"); err != nil {
			return nil, err
		}
	}
	if c, ok := m["intensity_max"]; ok {
		if l.IntensityMax, err = pkNum(c, "listen.intensity_max", 0.1, 1, "a number"); err != nil {
			return nil, err
		}
	}
	return Doc{"temperament": l.Temperament, "react": l.React, "intensity_max": l.IntensityMax}, nil
}

// ---------------------------------------------------------------- image refs

type pkRef struct {
	rel   string
	field string
	w, h  int
	exact bool
	what  string
}

func pkImageRefs(spec Doc) []pkRef {
	var refs []pkRef
	w := int(spec["size"].([]any)[0].(float64))
	h := int(spec["size"].([]any)[1].(float64))
	parts := pkDoc(spec["parts"])

	addParts := func(p Doc, prefix string, only Doc) {
		eyes := parts["eyes"].([]any)
		for i, eyeAny := range eyes {
			eye := pkDoc(eyeAny)
			rect := eye["rect"].([]any)
			ew, eh := int(rect[2].(float64)), int(rect[3].(float64))
			var src Doc
			if only == nil {
				src = eye
			} else {
				oe := pkDoc(only["eyes"])
				src = pkDoc(oe[strconv.Itoa(i)])
			}
			for _, state := range pkSortedKeys(pkDoc(src["states"])) {
				path := src["states"].(Doc)[state].(string)
				refs = append(refs, pkRef{path, fmt.Sprintf("%s.eyes[%d].states.%s", prefix, i, state),
					ew, eh, true, "the rect's w x h"})
			}
			var iris Doc
			if only == nil {
				iris = pkDoc(eye["iris"])
			} else {
				iris = pkDoc(src["iris"])
			}
			if iris != nil {
				if img, ok := iris["image"].(string); ok {
					refs = append(refs, pkRef{img, fmt.Sprintf("%s.eyes[%d].iris.image", prefix, i),
						ew, eh, false, "the eye rect's w x h; crop the iris to its own size"})
				}
				for _, key := range []string{"clip", "over"} {
					for _, state := range pkSortedKeys(pkDoc(iris[key])) {
						path := iris[key].(Doc)[state].(string)
						refs = append(refs, pkRef{path, fmt.Sprintf("%s.eyes[%d].iris.%s.%s", prefix, i, key, state),
							ew, eh, true, "the eye rect's w x h"})
					}
				}
			}
		}
		mouth := pkDoc(p["mouth"])
		if only != nil {
			mouth = pkDoc(only["mouth"])
		}
		mouthRect := pkDoc(parts["mouth"])["rect"].([]any)
		mw, mh := int(mouthRect[2].(float64)), int(mouthRect[3].(float64))
		for _, shape := range pkSortedKeys(pkDoc(mouth["shapes"])) {
			path := mouth["shapes"].(Doc)[shape].(string)
			refs = append(refs, pkRef{path, prefix + ".mouth.shapes." + shape, mw, mh, true, "the rect's w x h"})
		}
		var brows Doc
		if only == nil {
			brows = pkDoc(p["brows"])
		} else {
			brows = pkDoc(only["brows"])
		}
		if brows != nil {
			br := pkDoc(parts["brows"])["rect"].([]any)
			bw, bh := int(br[2].(float64)), int(br[3].(float64))
			for _, state := range pkSortedKeys(pkDoc(brows["states"])) {
				path := brows["states"].(Doc)[state].(string)
				refs = append(refs, pkRef{path, prefix + ".brows.states." + state, bw, bh, true, "the rect's w x h"})
			}
		}
		overlays := pkDoc(p["overlays"])
		if only != nil {
			overlays = pkDoc(only["overlays"])
		}
		topOverlays := pkDoc(parts["overlays"])
		for _, name := range pkSortedKeys(overlays) {
			o := pkDoc(overlays[name])
			path := o["image"].(string)
			rect := pkDoc(topOverlays[name])["rect"].([]any)
			ow, oh := int(rect[2].(float64)), int(rect[3].(float64))
			refs = append(refs, pkRef{path, prefix + ".overlays." + name + ".image", ow, oh, true, "the rect's w x h"})
		}
	}

	addParts(parts, "parts", nil)
	variants := spec["variants"].([]any)
	for i, vAny := range variants {
		v := pkDoc(vAny)
		refs = append(refs, pkRef{v["base"].(string), fmt.Sprintf("variants[%d].base", i),
			w, h, true, "the canvas size"})
		addParts(parts, fmt.Sprintf("variants[%d].parts", i), pkDoc(v["parts"]))
	}
	rigRegions := pkDoc(pkDoc(spec["rig"])["regions"])
	for _, name := range pkSortedKeys(rigRegions) {
		region := pkDoc(rigRegions[name])
		if mask, ok := region["mask"].(string); ok {
			refs = append(refs, pkRef{mask, "rig.regions." + name + ".mask", w, h, true, "the canvas size"})
		}
	}
	return refs
}

// ---------------------------------------------------------------- PNG decode

func pkDecodePNG(data []byte, where string) (*image.NRGBA, error) {
	if len(data) < len(pkPNGSig) || !bytes.Equal(data[:len(pkPNGSig)], pkPNGSig) {
		return nil, pkPackError("%s: not a PNG file", where)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, pkPackError("%s: cannot decode PNG", where)
	}
	if int64(cfg.Width) > pkMaxSide || int64(cfg.Height) > pkMaxSide ||
		int64(cfg.Width)*int64(cfg.Height) > pkMaxPixels {
		return nil, pkPackError("%s: image exceeds the %dx%d pixel limit", where, pkMaxSide, pkMaxSide)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img == nil {
		return nil, pkPackError("%s: cannot decode PNG", where)
	}
	nrgba, err := pkToNRGBA(img)
	if err != nil {
		return nil, pkPackError("%s: cannot decode PNG: %s", where, err.Error())
	}
	return nrgba, nil
}

func pkU16ToU8(v uint16) uint8 {
	return uint8((uint32(v) + 128) / 257)
}

func pkToNRGBA(img image.Image) (*image.NRGBA, error) {
	b := img.Bounds()
	dst := image.NewNRGBA(b)
	switch im := img.(type) {
	case *image.NRGBA:
		copy(dst.Pix, im.Pix)
		return dst, nil
	case *image.RGBA:
		// Opaque truecolor PNG: straight bytes with alpha 255.
		copy(dst.Pix, im.Pix)
		return dst, nil
	case *image.Gray:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				g := im.GrayAt(x, y).Y
				i := dst.PixOffset(x, y)
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = g, g, g, 255
			}
		}
		return dst, nil
	case *image.Gray16:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				g := pkU16ToU8(im.Gray16At(x, y).Y)
				i := dst.PixOffset(x, y)
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = g, g, g, 255
			}
		}
		return dst, nil
	case *image.NRGBA64:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c := im.NRGBA64At(x, y)
				i := dst.PixOffset(x, y)
				dst.Pix[i+0] = pkU16ToU8(c.R)
				dst.Pix[i+1] = pkU16ToU8(c.G)
				dst.Pix[i+2] = pkU16ToU8(c.B)
				dst.Pix[i+3] = pkU16ToU8(c.A)
			}
		}
		return dst, nil
	case *image.RGBA64:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c := im.RGBA64At(x, y)
				i := dst.PixOffset(x, y)
				dst.Pix[i+0] = pkU16ToU8(c.R)
				dst.Pix[i+1] = pkU16ToU8(c.G)
				dst.Pix[i+2] = pkU16ToU8(c.B)
				dst.Pix[i+3] = pkU16ToU8(c.A)
			}
		}
		return dst, nil
	case *image.Paletted:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				idx := im.ColorIndexAt(x, y)
				c := im.Palette[idx]
				nr, ok := c.(color.NRGBA)
				if !ok {
					nr = color.NRGBAModel.Convert(c).(color.NRGBA)
				}
				i := dst.PixOffset(x, y)
				dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = nr.R, nr.G, nr.B, nr.A
			}
		}
		return dst, nil
	default:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				nr := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				i := dst.PixOffset(x, y)
				dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = nr.R, nr.G, nr.B, nr.A
			}
		}
		return dst, nil
	}
}

// ---------------------------------------------------------------- checksums

// pkSha256Listing returns the SHA256SUMS text for {relpath: hex digest},
// sorted by path: "<hex>  <path>\n" lines.
func pkSha256Listing(fileHashes map[string]string) string {
	paths := make([]string, 0, len(fileHashes))
	for p := range fileHashes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(fileHashes[p])
		b.WriteString("  ")
		b.WriteString(p)
		b.WriteByte('\n')
	}
	return b.String()
}

// DumpJSON renders pack.json-style JSON with the compact/readable layout of
// rig2d.pack.dump_json. Map keys are emitted sorted because Go maps carry no
// insertion order.
func DumpJSON(value any, indent int) string {
	flat := pkShowValue(pkNormalize(value))
	if _, ok := value.(Doc); !ok {
		if _, ok := value.([]any); !ok {
			return flat
		}
	}
	if len(flat) == 0 || pkIsEmptyContainer(value) {
		return flat
	}
	if indent > 0 && utf8.RuneCountInString(flat)+2*indent <= 100 {
		return flat
	}
	pad := strings.Repeat("  ", indent)
	var text string
	if m, ok := value.(Doc); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]string, 0, len(keys))
		for _, k := range keys {
			items = append(items, pkShowString(k)+": "+DumpJSON(m[k], indent+1))
		}
		text = "{\n" + strings.Join(pkIndentItems(items, pad), ",\n") + "\n" + pad + "}"
	} else if a, ok := value.([]any); ok {
		items := make([]string, len(a))
		for i, v := range a {
			items[i] = DumpJSON(v, indent+1)
		}
		text = "[\n" + strings.Join(pkIndentItems(items, pad), ",\n") + "\n" + pad + "]"
	} else {
		return flat
	}
	if indent == 0 {
		return text + "\n"
	}
	return text
}

func pkIsEmptyContainer(v any) bool {
	switch x := v.(type) {
	case Doc:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

func pkIndentItems(items []string, pad string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = pad + "  " + it
	}
	return out
}

// ---------------------------------------------------------------- root files

// pkOpenRegular opens rel inside r after rejecting every symbolic link along
// the path and requiring the final component to be a regular file.
func pkOpenRegular(r *os.Root, rel string) (*os.File, error) {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, comp := range parts {
		if comp == "" || comp == "." || comp == ".." {
			return nil, pkPackError("%s: invalid pack path", rel)
		}
		if cur == "" {
			cur = comp
		} else {
			cur = cur + "/" + comp
		}
		fi, err := r.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, pkPackError("symbolic links are not allowed in a pack")
		}
	}
	fi, err := r.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, pkPackError("not a regular file")
	}
	f, err := r.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func pkReadBounded(f *os.File, limit int64, where string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, pkPackError("%s: cannot read (%s)", where, pkErrText(err))
	}
	if int64(len(data)) > limit {
		return nil, pkPackError("%s: file exceeds the %d byte read limit", where, limit)
	}
	return data, nil
}

func pkErrText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func pkCheckSums(r *os.Root, hashes map[string]string) error {
	f, err := pkOpenRegular(r, pkSumsFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if pe, ok := err.(*PackError); ok {
			return pkPackError("%s: %s", pkSumsFile, pe.Msg)
		}
		return pkPackError("%s: cannot read (%s)", pkSumsFile, pkErrText(err))
	}
	defer f.Close()
	raw, err := pkReadBounded(f, pkMaxTextBytes, pkSumsFile)
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) {
		return pkPackError("%s: invalid UTF-8", pkSumsFile)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	listed := Doc{}
	for n, line := range lines {
		line = strings.TrimRight(line, "\n")
		m := pkSumLineRE.FindStringSubmatch(line)
		if m == nil {
			return pkPackError("%s: line %d: expected '<sha256 hex>  <path>', got %s",
				pkSumsFile, n+1, pkShow(line))
		}
		listed[m[2]] = m[1]
	}
	hashPaths := make([]string, 0, len(hashes))
	for rel := range hashes {
		hashPaths = append(hashPaths, rel)
	}
	sort.Strings(hashPaths)
	for _, rel := range hashPaths {
		digest := hashes[rel]
		want, ok := listed[rel].(string)
		if !ok {
			return pkPackError("%s: %s is not listed (re-run the importer, or delete %s)",
				pkSumsFile, rel, pkSumsFile)
		}
		if want != digest {
			return pkPackError("%s: %s changed since import: expected sha256 %s..., got %s... "+
				"(re-run the importer, or delete %s)",
				pkSumsFile, rel, want[:12], digest[:12], pkSumsFile)
		}
	}
	var extra []string
	for p := range listed {
		if _, ok := hashes[p]; !ok {
			extra = append(extra, p)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		return pkPackError("%s: lists %s, which pack.json does not reference", pkSumsFile, extra[0])
	}
	return nil
}

// ---------------------------------------------------------------- Load

// Load reads and validates the pack in directory. It returns a *Pack whose Spec
// is the fully normalized pack.json and Images holds every referenced PNG
// decoded to NRGBA. Every problem is a one-line *PackError.
func Load(dir string) (*Pack, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		realDir, _ = filepath.Abs(dir)
	}
	root, err := os.OpenRoot(realDir)
	if err != nil {
		return nil, pkPackError("%s: not a directory", dir)
	}
	defer root.Close()

	pj, err := pkOpenRegular(root, "pack.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, pkPackError("%s: no pack.json (not a pack directory)", dir)
		}
		if pe, ok := err.(*PackError); ok {
			return nil, pkPackError("pack.json: %s", pe.Msg)
		}
		return nil, pkPackError("pack.json: cannot read (%s) in %s", pkErrText(err), realDir)
	}
	defer pj.Close()
	raw, err := pkReadBounded(pj, pkMaxTextBytes, "pack.json")
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, pkPackError("pack.json: invalid JSON: invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var docAny any
	if err := dec.Decode(&docAny); err != nil {
		return nil, pkPackError("pack.json: invalid JSON: %s", err.Error())
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, pkPackError("pack.json: invalid JSON: unexpected trailing data")
	}
	doc, isDoc := docAny.(Doc)
	if !isDoc || doc["format"] != pkFormat {
		got := docAny
		if isDoc {
			got = doc["format"]
		}
		return nil, pkPackError("pack.json: format: expected \"%s\", got %s", pkFormat, pkShow(got))
	}
	version, versionOK := pkInt(doc["version"])
	if !versionOK || version != pkVersion {
		return nil, pkPackError("pack.json: version: expected %d (this loader reads format v%d), got %s",
			pkVersion, pkVersion, pkShow(doc["version"]))
	}
	d, err := pkObj(doc, "(top level)",
		[]string{"format", "version", "id", "size", "variants", "parts", "rig"},
		[]string{"label", "background", "expressions", "idle", "listen", "poster"})
	if err != nil {
		return nil, err
	}
	sizeList, ok := d["size"].([]any)
	if !ok || len(sizeList) != 2 {
		return nil, pkFail("size", "[W, H]", d["size"])
	}
	w, err := pkIntRange(sizeList[0], "size[0] (W)", 64, pkMaxSide)
	if err != nil {
		return nil, err
	}
	h, err := pkIntRange(sizeList[1], "size[1] (H)", 64, pkMaxSide)
	if err != nil {
		return nil, err
	}
	size := [2]int{w, h}
	background := [3]int{0, 0, 0}
	if _, ok := d["background"]; ok {
		background, err = pkColor(d["background"], "background")
		if err != nil {
			return nil, err
		}
	}
	parts, err := pkParseParts(d["parts"], size)
	if err != nil {
		return nil, err
	}
	rig, err := pkResolveRig(d["rig"], size)
	if err != nil {
		return nil, err
	}
	id, err := pkStr(d["id"], "id", pkIDRE, "an id")
	if err != nil {
		return nil, err
	}
	label, err := pkStr(pkOr(d, "label", d["id"]), "label", nil, "a string")
	if err != nil {
		return nil, err
	}
	variants, err := pkParseVariants(d["variants"], parts, background)
	if err != nil {
		return nil, err
	}
	poster, err := pkParsePoster(pkOr(d, "poster", Doc{}), size)
	if err != nil {
		return nil, err
	}
	spec := Doc{
		"format":     pkFormat,
		"version":    float64(pkVersion),
		"id":         id,
		"label":      label,
		"size":       []any{float64(w), float64(h)},
		"background": []any{float64(background[0]), float64(background[1]), float64(background[2])},
		"variants":   variants,
		"parts":      parts,
		"rig":        rig,
		"poster":     poster,
	}
	exprsIn := Doc{}
	if ev, ok := d["expressions"]; ok {
		em, ok := ev.(Doc)
		if !ok {
			return nil, pkFail("expressions", "an object {name: look}", ev)
		}
		exprsIn = em
	}
	expressions := Doc{}
	for _, name := range pkSortedKeys(exprsIn) {
		if pkIsExtensionKey(name) {
			continue
		}
		if _, err := pkStr(name, "expressions key", pkNameRE, "a name"); err != nil {
			return nil, err
		}
		look, err := pkParseLook(exprsIn[name], "expressions."+name, parts, pkDoc(rig["deformers"]))
		if err != nil {
			return nil, err
		}
		expressions[name] = look
	}
	spec["expressions"] = expressions
	idle, err := pkParseIdle(pkOr(d, "idle", Doc{}))
	if err != nil {
		return nil, err
	}
	spec["idle"] = idle
	listen, err := pkParseListen(pkOr(d, "listen", Doc{}))
	if err != nil {
		return nil, err
	}
	spec["listen"] = listen

	var decodedBytes int64
	images := map[string]*image.NRGBA{}
	hashes := map[string]string{"pack.json": pkSHA256Hex(raw)}
	for _, ref := range pkImageRefs(spec) {
		img, seen := images[ref.rel]
		if !seen {
			f, openErr := pkOpenRegular(root, ref.rel)
			if openErr != nil {
				if pe, ok := openErr.(*PackError); ok {
					return nil, pkPackError("%s (%s): %s", ref.rel, ref.field, pe.Msg)
				}
				return nil, pkPackError("%s (%s): cannot read (%s)", ref.rel, ref.field, pkErrText(openErr))
			}
			data, readErr := pkReadBounded(f, pkMaxImageBytes, ref.rel+" ("+ref.field+")")
			f.Close()
			if readErr != nil {
				return nil, readErr
			}
			hashes[ref.rel] = pkSHA256Hex(data)
			decoded, decErr := pkDecodePNG(data, ref.rel+" ("+ref.field+")")
			if decErr != nil {
				return nil, decErr
			}
			decodedBytes += int64(len(decoded.Pix))
			if decodedBytes > 512<<20 {
				return nil, pkPackError("decoded pack exceeds 512 MiB")
			}
			img = decoded
			images[ref.rel] = img
		}
		gotW, gotH := img.Bounds().Dx(), img.Bounds().Dy()
		bad := false
		if ref.exact {
			bad = gotW != ref.w || gotH != ref.h
		} else {
			bad = gotW > ref.w || gotH > ref.h
		}
		if bad {
			limitWord := ""
			if !ref.exact {
				limitWord = "at most "
			}
			return nil, pkPackError("%s (%s): image is %dx%d, expected %s%dx%d (%s)",
				ref.rel, ref.field, gotW, gotH, limitWord, ref.w, ref.h, ref.what)
		}
	}
	if err := pkFillRigDefaults(rig, size, images); err != nil {
		return nil, err
	}
	if err := pkCheckSums(root, hashes); err != nil {
		return nil, err
	}
	listing := pkSha256Listing(hashes)
	sum := sha256.Sum256([]byte(listing))
	crop := poster["crop"].([]any)
	return &Pack{
		Dir:    realDir,
		ID:     id,
		Label:  label,
		SHA256: hex.EncodeToString(sum[:]),
		W:      w,
		H:      h,
		Spec:   spec,
		Images: images,
		Poster: [4]int{
			int(crop[0].(float64)), int(crop[1].(float64)),
			int(crop[2].(float64)), int(crop[3].(float64)),
		},
	}, nil
}

func pkSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// VariantParts returns the normalized parts (eyes always a list) with variant
// index's file overrides applied, as a deep copy. It mirrors Pack.variant_parts.
func (p *Pack) VariantParts(index int) Doc {
	variants, ok := p.Spec["variants"].([]any)
	if !ok || index < 0 || index >= len(variants) {
		return nil
	}
	v := pkDoc(variants[index])
	parts := pkClone(p.Spec["parts"]).(Doc)
	over := pkDoc(v["parts"])

	if eyesOver := pkDoc(over["eyes"]); eyesOver != nil {
		eyes := parts["eyes"].([]any)
		for key, eyeOverAny := range eyesOver {
			idx, err := strconv.Atoi(key)
			if err != nil || idx < 0 || idx >= len(eyes) {
				continue
			}
			eye := pkDoc(eyes[idx])
			eyeOver := pkDoc(eyeOverAny)
			if states := pkDoc(eyeOver["states"]); states != nil {
				dst := pkDoc(eye["states"])
				for name, path := range states {
					dst[name] = path
				}
			}
			if irisOver := pkDoc(eyeOver["iris"]); irisOver != nil {
				iris := pkDoc(eye["iris"])
				if iris == nil {
					continue
				}
				for key, value := range irisOver {
					if key == "image" {
						iris["image"] = value
						continue
					}
					sub := pkDoc(iris[key])
					if sub == nil {
						sub = Doc{}
						iris[key] = sub
					}
					if updates, ok := value.(Doc); ok {
						for name, path := range updates {
							sub[name] = path
						}
					}
				}
			}
		}
	}
	if mouthOver := pkDoc(over["mouth"]); mouthOver != nil {
		updates := pkDoc(mouthOver["shapes"])
		dst := pkDoc(pkDoc(parts["mouth"])["shapes"])
		for name, path := range updates {
			dst[name] = path
		}
	}
	if browsOver := pkDoc(over["brows"]); browsOver != nil {
		if brows := pkDoc(parts["brows"]); brows != nil {
			updates := pkDoc(browsOver["states"])
			dst := pkDoc(brows["states"])
			for name, path := range updates {
				dst[name] = path
			}
		}
	}
	if overlaysOver := pkDoc(over["overlays"]); overlaysOver != nil {
		overlays := pkDoc(parts["overlays"])
		for name, ovAny := range overlaysOver {
			ov := pkDoc(ovAny)
			if dst := pkDoc(overlays[name]); dst != nil {
				dst["image"] = ov["image"]
			}
		}
	}
	return parts
}

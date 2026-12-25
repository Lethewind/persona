package protectedapps

import (
	"encoding/json"
	"flag"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

// Property tests for the rules of check.go: each holds for every argument the generators below can write. They
// change no rule; a change that breaks one is caught here before it reaches a Mac.

// rapidChecksMu serializes writes to rapid's process-wide -rapid.checks flag; pgregory.net/rapid v1.3.0 has no
// per-call checks option, so tests calling checkProperty must not call t.Parallel().
var rapidChecksMu sync.Mutex

// checkProperty runs prop for propertyRounds rounds, the same count on every machine whatever -rapid.checks says
// (-short runs none: a fifth of them would not be the property).
func checkProperty(t *testing.T, prop func(*rapid.T)) {
	t.Helper()
	if testing.Short() {
		t.Skip("property tests do not run in -short mode")
	}
	rapidChecksMu.Lock()
	previous := flag.Lookup("rapid.checks").Value.String()
	if err := flag.Set("rapid.checks", strconv.Itoa(propertyRounds)); err != nil {
		rapidChecksMu.Unlock()
		t.Fatal(err)
	}
	defer func() {
		err := flag.Set("rapid.checks", previous)
		rapidChecksMu.Unlock()
		if err != nil {
			t.Errorf("restore rapid.checks: %v", err)
		}
	}()
	rapid.Check(t, prop)
}

const propertyRounds = 200

// cyrillicLookalike maps Latin letters to Cyrillic confusables that normalizeUnicodeSecurity folds back to ASCII.
var cyrillicLookalike = map[rune]rune{
	'a': 'а', 'c': 'с', 'e': 'е', 'i': 'і', 'o': 'о', 'p': 'р', 's': 'ѕ', 'x': 'х', 'y': 'у',
	'A': 'А', 'C': 'С', 'E': 'Е', 'I': 'І', 'O': 'О', 'P': 'Р', 'S': 'Ѕ', 'X': 'Х', 'Y': 'У',
}

// mangledName is System Settings as a call may spell it: one of its names or bundle ids, with its case changed,
// a Latin letter swapped for a Cyrillic lookalike (е for e, о for o, ...), a space doubled or made unbreakable
// (U+00A0), zero-width spaces (U+200B) scattered in, and space around it.
var mangledName = rapid.Custom(func(t *rapid.T) string {
	n := protectedName.Draw(t, "name")
	switch rapid.IntRange(0, 3).Draw(t, "case") {
	case 1:
		n = strings.ToUpper(n)
	case 2:
		n = strings.ToLower(n)
	case 3:
		n = strings.Map(func(r rune) rune {
			if rapid.Bool().Draw(t, "upper") {
				return unicode.ToUpper(r)
			}
			return r
		}, n)
	}
	for range rapid.IntRange(0, 2).Draw(t, "swaps") {
		s := []rune(n)
		var at []int
		for i, r := range s {
			if _, ok := cyrillicLookalike[r]; ok {
				at = append(at, i)
			}
		}
		if len(at) == 0 {
			break
		}
		i := at[rapid.IntRange(0, len(at)-1).Draw(t, "at")]
		s[i] = cyrillicLookalike[s[i]]
		n = string(s)
	}
	var b strings.Builder
	for _, r := range n {
		if rapid.Bool().Draw(t, "zeroWidth") {
			b.WriteString("\u200b")
		}
		if r == ' ' {
			switch rapid.IntRange(0, 2).Draw(t, "space") {
			case 1:
				b.WriteString("  ")
			case 2:
				b.WriteRune(0x00a0)
			default:
				b.WriteRune(r)
			}
			continue
		}
		b.WriteRune(r)
	}
	n = b.String()
	if rapid.Bool().Draw(t, "pad") {
		n = strings.Repeat(" ", rapid.IntRange(1, 3).Draw(t, "padLeft")) + n + strings.Repeat(" ", rapid.IntRange(1, 3).Draw(t, "padRight"))
	}
	return n
})

// settingsIDsList and sameWindowList are those maps' keys, sorted, for a stable generator.
func settingsIDsList() []string { return sortedKeys(settingsIDs) }

func sameWindowList() []string { return sortedKeys(sameWindow) }

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// protectedName is System Settings as a call may spell it: one of the names macOS gives it, one of its bundle ids.
var protectedName = rapid.SampledFrom(append(slices.Clone(settingsNames), settingsIDsList()...))

// statusString is a get_window_state answer's since_status: any text (including arbitrary UTF-8), a known status in
// upper case, or a known one.
var statusString = rapid.OneOf(
	rapid.StringMatching(`[ -~]{0,12}`),
	rapid.String(),
	rapid.Map(rapid.StringMatching(`[a-z ]{1,12}`), func(s string) string { return strings.ToUpper(s) }),
	rapid.SampledFrom(append([]string{"other_window"}, sameWindowList()...)),
)

// screenTools are the acting tools whose place on the screen is decided by the windows.
var screenTools = rapid.SampledFrom([]string{"click", "double_click", "right_click", "scroll", "drag", "move_cursor",
	"type_text", "press_key", "hotkey", "set_value"})

// screenArgs is a call's arguments with no protected app named, so that the windows decide it.
var screenArgs = rapid.Custom(func(t *rapid.T) json.RawMessage {
	args := map[string]any{}
	for _, k := range []string{"x", "y", "from_x", "from_y", "to_x", "to_y"} {
		if rapid.Bool().Draw(t, k) {
			args[k] = rapid.Float64Range(-3000, 3000).Draw(t, k)
		}
	}
	if rapid.Bool().Draw(t, "scope") {
		args["scope"] = "desktop"
	}
	if rapid.Bool().Draw(t, "display") {
		args["display_id"] = "display-2"
	}
	if rapid.Bool().Draw(t, "desktopTarget") {
		args["target"] = map[string]any{"kind": "desktop", "display_id": rapid.SampledFrom([]any{"2", 69733382, "primary"}).Draw(t, "displayID")}
	}
	if rapid.Bool().Draw(t, "benignWindow") {
		args["pid"] = 656
		args["window_id"] = 159
	}
	if rapid.Bool().Draw(t, "token") {
		args["element_token"] = "s0000024a:5"
	}
	if rapid.Bool().Draw(t, "key") {
		args["key"] = rapid.StringN(1, 12, 12).Draw(t, "key")
	}
	return mustJSON(t, args)
})

// unreadableMac simulates list_windows or list_apps failures (failed call or malformed/empty windows payload).
type unreadableMac struct {
	apps       bool
	windows    bool
	badWindows string // when windows is true and badWindows is non-empty, return badWindows as ok=true
}

func (u unreadableMac) read(tool string, _ map[string]any) (json.RawMessage, bool) {
	switch tool {
	case "list_apps":
		return json.RawMessage(`{"apps":[{"name":"Notes","bundle_id":"com.apple.Notes","pid":656,"running":true,"active":true}]}`), u.apps
	case "list_windows":
		if u.badWindows != "" {
			return json.RawMessage(u.badWindows), true
		}
		return json.RawMessage(`{"windows":[` +
			`{"window_id":159,"pid":656,"app_name":"Notes","layer":0,"z_index":3,"is_on_screen":true,"bounds":{"x":0,"y":0,"width":2000,"height":1200}},` +
			`{"window_id":18640,"pid":3341,"app_name":"System Settings","layer":0,"z_index":17,"is_on_screen":true,` +
			`"bounds":{"x":945,"y":196,"width":723,"height":625}}]}`), u.windows
	}
	return nil, false
}

// anyJSON is an arbitrary JSON value: primitive, array, or object.
var anyJSON = rapid.Custom(func(t *rapid.T) string {
	var gen *rapid.Generator[any]
	leaf := rapid.OneOf(
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.Float64Range(-1e6, 1e6), func(f float64) any { return f }),
		rapid.Map(rapid.StringN(0, 4, 16), func(s string) any { return s }),
	)
	gen = rapid.OneOf(leaf,
		rapid.Map(rapid.SliceOfN(rapid.Deferred(func() *rapid.Generator[any] { return gen }), 0, 3), func(s []any) any { return s }),
		rapid.Map(rapid.MapOfN(rapid.StringMatching(`[a-zA-Z_][a-zA-Z0-9_]{0,8}`), rapid.Deferred(func() *rapid.Generator[any] { return gen }), 0, 4),
			func(m map[string]any) any { return m }),
	)
	raw, _ := json.Marshal(gen.Draw(t, "value"))
	return string(raw)
})

// mustJSON is args as a call's arguments.
func mustJSON(t *rapid.T, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal %v: %v", args, err)
	}
	return raw
}

// 1. A call that names System Settings, however spelled, is refused whatever is on the screen.
func TestPropertiesNamedSettingsRefused(t *testing.T) {
	checkProperty(t, func(t *rapid.T) {
		name := mangledName.Draw(t, "name")
		m := behindEdge()
		switch rapid.IntRange(0, 3).Draw(t, "screen") {
		case 1:
			m.settings = false
		case 2:
			m.gone = true
		case 3:
			m.broken = true
		}
		args, tool := map[string]any{"app": name}, "click"
		switch rapid.IntRange(0, 4).Draw(t, "form") {
		case 1:
			args, tool = map[string]any{"name": name}, "launch_app"
		case 2:
			args, tool = map[string]any{"bundle_id": name}, "kill_app"
		case 3:
			args, tool = map[string]any{"app": name, "element_token": "s00000099:3"}, "type_text"
		case 4:
			args, tool = map[string]any{"steps": []map[string]any{{"click": map[string]any{"app": name}}}}, "run_steps"
		}
		v := NewLook(m.read, nil).Check("this Mac", tool, mustJSON(t, args))
		if v.Rule != "named" || !strings.Contains(v.Why, "Persona never operates") {
			t.Fatalf("named %q as %s: %+v", name, tool, v)
		}
	})
}

// 2. A read-only tool goes without extra screen reads, whatever its arguments and whatever is on the screen.
func TestPropertiesReadOnlyToolsGo(t *testing.T) {
	tools := sortedKeys(reads)
	for _, broken := range []bool{false, true} {
		checkProperty(t, func(t *rapid.T) {
			m := behindEdge()
			m.broken = broken
			m.extra = `{"window_id": 900, "pid": 98, "app_name": "universalAccessAuthWarn", "layer": 0, "z_index": 30, "is_on_screen": true,
				"bounds": {"x": 700, "y": 300, "width": 260, "height": 300}}`
			tool := rapid.SampledFrom(tools).Draw(t, "tool")
			var args json.RawMessage
			if rapid.IntRange(0, 3).Draw(t, "namedArg") == 0 {
				args = mustJSON(t, map[string]any{"app": mangledName.Draw(t, "app")})
			} else {
				args = json.RawMessage(anyJSON.Draw(t, "args"))
			}
			if v := NewLook(m.read, nil).Check("this Mac", tool, args); v != (Verdict{}) {
				t.Fatalf("screen unreadable %v: %s %s: %+v", broken, tool, args, v)
			}
			if len(m.reads) != 0 {
				t.Fatalf("read-only tool %s triggered screen reads: %v", tool, m.reads)
			}
		})
	}
}

// 3. When the windows (or apps, for untargeted keys) cannot be read, an acting call whose place depends on them is
// refused or left unchecked, never let go in silence.
func TestPropertiesUnreadableScreenNeverLetsGo(t *testing.T) {
	keyToolGen := rapid.SampledFrom(sortedKeys(keyTools))
	checkProperty(t, func(t *rapid.T) {
		if rapid.IntRange(0, 3).Draw(t, "mode") == 0 {
			// list_windows succeeds with System Settings on screen, but list_apps fails: untargeted keys must not go.
			tool := keyToolGen.Draw(t, "keyTool")
			args := mustJSON(t, map[string]any{"key": rapid.StringN(1, 8, 8).Draw(t, "key")})
			m := unreadableMac{apps: false, windows: true}
			if v := NewLook(m.read, nil).Check("this Mac", tool, args); v.Why == "" || v.Rule != "unplaced" {
				t.Fatalf("apps unreadable for untargeted %s %s: %+v", tool, args, v)
			}
			return
		}
		tool := screenTools.Draw(t, "tool")
		args := screenArgs.Draw(t, "args")
		badPayload := rapid.SampledFrom([]string{"", `{}`, `null`, `{bad`}).Draw(t, "badWindows")
		m := unreadableMac{apps: rapid.Bool().Draw(t, "apps"), windows: false, badWindows: badPayload}
		if v := NewLook(m.read, nil).Check("this Mac", tool, args); v.Why != Unchecked || v.Rule != "unchecked" {
			t.Fatalf("windows unreadable (%q): %s %s: %+v", badPayload, tool, args, v)
		}
	})
}

// 4. ownerOf's answer is one of three, matches known statuses, caches its read, and maps unknown statuses to unknown.
func TestPropertiesTokenOwnerIsBounded(t *testing.T) {
	checkProperty(t, func(t *rapid.T) {
		status := statusString.Draw(t, "status")
		ok := rapid.Bool().Draw(t, "ok")
		w := Window{ID: rapid.IntRange(1, 99999).Draw(t, "window"), PID: rapid.IntMin(1).Draw(t, "pid")}
		calls := 0
		read := func(tool string, args map[string]any) (json.RawMessage, bool) {
			calls++
			if tool != "get_window_state" {
				t.Fatalf("read %s: only System Settings' window is read", tool)
			}
			if args["since"] != "s1" || args["pid"] != w.PID || args["window_id"] != w.ID {
				t.Fatalf("read %v: not since s1 of window %+v", args, w)
			}
			if !ok {
				return nil, false // the read itself failed
			}
			out, _ := json.Marshal(map[string]string{"since_status": status})
			return out, true
		}
		l := NewLook(read, nil)
		want := unknownOwner
		if ok {
			switch {
			case status == "other_window":
				want = otherWindow
			case sameWindow[status]:
				want = thisWindow
			}
		}
		for range 2 { // read once, then answered from the look's cache
			o := l.ownerOf("s1", w)
			if o != unknownOwner && o != thisWindow && o != otherWindow {
				t.Fatalf("since_status %q: owner %d is none of the three", status, o)
			}
			if o != want {
				t.Fatalf("since_status %q (ok=%v): owner %d, want %d", status, ok, o, want)
			}
		}
		if calls != 1 {
			t.Fatalf("ownerOf made %d reads for the same snapshot/window, want 1", calls)
		}
	})
}

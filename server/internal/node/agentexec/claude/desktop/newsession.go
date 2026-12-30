package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartMode is the permission mode a new desktop-app session starts in for a
// requested mode (#9350). The app imports a transcript in the mode of its last
// user line that names one, else the settings' defaultMode, and always lowers
// bypassPermissions to acceptEdits for an imported session; auto it keeps,
// unless device policy withholds auto mode. So no mode, and bypassPermissions
// (which the app would not keep), start in auto, the closest mode the app runs
// an imported session in; default, acceptEdits, auto and plan are kept as asked.
func StartMode(mode string) string {
	switch mode {
	case "default", "acceptEdits", "auto", "plan":
		return mode
	}
	return "auto"
}

// TitleMax bounds how many characters of the first message name a new chat in
// the desktop/Codex app sidebar.
const TitleMax = 40

// placeholderTitle names a new session before the manager names it from the
// first message: its folder's base name.
func placeholderTitle(dir string) string { return filepath.Base(dir) }

// PromptTitle names a new chat from the first non-empty line of prompt, spaces
// folded and cut at TitleMax; with no usable line it falls back to the
// folder's base name.
func PromptTitle(prompt, dir string) string {
	line := ""
	for _, l := range strings.Split(prompt, "\n") {
		if l = strings.Join(strings.FieldsFunc(l, unicode.IsSpace), " "); l != "" {
			line = l
			break
		}
	}
	if line == "" {
		return placeholderTitle(dir)
	}
	if utf8.RuneCountInString(line) > TitleMax {
		line = strings.TrimSpace(string([]rune(line)[:TitleMax])) + "…"
	}
	return line
}

// SeedEnv drops the variables that would make a seeded CLI inherit another
// Claude Code's identity: its own config dir, the Codex home, the Electron
// node flag, plus the Persona-assistant-only names supplied by the node kernel.
// The input is cloned so the caller's environment slice is never mutated.
func SeedEnv(env, extraDrop []string) []string {
	return seedEnv(env, extraDrop, runtime.GOOS == "windows")
}

func seedEnv(env, extraDrop []string, caseInsensitive bool) []string {
	drop := map[string]bool{
		"CLAUDE_CONFIG_DIR":    true,
		"CODEX_HOME":           true,
		"ELECTRON_RUN_AS_NODE": true,
	}
	for _, k := range extraDrop {
		if caseInsensitive {
			k = strings.ToUpper(k)
		}
		if k != "" {
			drop[k] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		if caseInsensitive {
			k = strings.ToUpper(k)
		}
		return drop[k]
	})
}

// StampMode rewrites the user lines of the transcript at path that name no
// permissionMode, writing mode into them, so the desktop app imports the
// session in mode. Every other line is kept byte for byte and the file is
// replaced whole.
func StampMode(path, mode string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, stamped, lastMode, err := stampModeBytes(b, mode)
	if err != nil {
		return err
	}
	if !stamped {
		if lastMode == mode {
			return nil // a retry after the mode was already written
		}
		return errors.New("the transcript has no user line to carry it")
	}
	return localpath.WriteAtomic(path, bytes.NewReader(out))
}

// stampModeBytes applies the permission-mode stamp to one transcript body. It
// reports whether at least one line was stamped and the mode of the last user
// line that already named one. The plan-mode rule rejects a body whose last
// named mode is not plan, matching the node behavior.
func stampModeBytes(b []byte, mode string) (out []byte, stamped bool, lastMode string, err error) {
	quotedMode, err := json.Marshal(mode)
	if err != nil {
		return nil, false, "", err
	}
	field := make([]byte, 0, len(`{"permissionMode":`)+len(quotedMode)+1)
	field = append(field, `{"permissionMode":`...)
	field = append(field, quotedMode...)
	field = append(field, ',')

	lines := bytes.SplitAfter(b, []byte("\n"))
	for i, line := range lines {
		body := bytes.TrimRight(line, "\r\n")
		trimmed := bytes.TrimLeft(body, " \t")
		var row struct {
			Type           string          `json:"type"`
			PermissionMode json.RawMessage `json:"permissionMode"`
		}
		if len(trimmed) < 2 || trimmed[0] != '{' || json.Unmarshal(trimmed, &row) != nil || row.Type != "user" {
			continue
		}
		leadLen := len(body) - len(trimmed)
		if len(row.PermissionMode) > 0 {
			var obj map[string]json.RawMessage
			if json.Unmarshal(trimmed, &obj) != nil {
				continue
			}
			if rawVal, ok := obj["permissionMode"]; ok {
				val := bytes.TrimSpace(rawVal)
				if !bytes.Equal(val, []byte("null")) {
					var existing string
					if json.Unmarshal(val, &existing) != nil {
						continue
					}
					if existing != "" {
						lastMode = existing
						continue
					}
				}
				// Replace explicit null or "" in place so we never emit a duplicate
				// permissionMode key whose trailing value shadows the stamped mode.
				obj["permissionMode"] = quotedMode
				marshaled, merr := json.Marshal(obj)
				if merr != nil {
					continue
				}
				next := make([]byte, 0, leadLen+len(marshaled)+len(line)-len(body))
				next = append(next, body[:leadLen]...)
				next = append(next, marshaled...)
				next = append(next, line[len(body):]...)
				lines[i] = next
				stamped, lastMode = true, mode
				continue
			}
		}
		next := make([]byte, 0, leadLen+len(field)+len(trimmed)-1+len(line)-len(body))
		next = append(next, body[:leadLen]...)
		next = append(next, field...)
		next = append(next, trimmed[1:]...)
		next = append(next, line[len(body):]...)
		if !json.Valid(bytes.TrimRight(next, "\r\n")) {
			continue
		}
		lines[i] = next
		stamped, lastMode = true, mode
	}
	if mode == proto.ModePlan && lastMode != mode {
		return nil, false, lastMode, errors.New("the transcript could not be stamped in plan mode")
	}
	return bytes.Join(lines, nil), stamped, lastMode, nil
}

package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// runflow_w9b.go holds the lean pure cores for the node root package's Claude one-shot entrypoint parsing,
// auth-status parsing and settings/config decisions (W9-A2b, #33387). The node package keeps the effectful
// drivers, the process-wide caches and locks, and the shared node types; the cores here take only standard
// types and return values, so they stay unit-testable without a Node.

// ---------------------------------------------------------------------------
// One-shot transcript entrypoints
// ---------------------------------------------------------------------------

// A program running Claude Code's command line once (`claude -p`: entrypoint "sdk-cli") writes a transcript like any
// session's; a script doing it all day filled the offline list with them and pushed the user's own sessions out of its 80
// (#3828). The offline list leaves out a transcript that is such a run from its first entrypoint to its last (the
// last read within OneShotLastReach of the end, the first, only then, within FirstEntrypointReach of the start): a
// session the user had in a terminal and then went on with through `claude -p -c`, or the other way round, is listed.
// So is everything Persona has a hand in: whatever was started under its state directory (the assistant's, any
// manager's, a health space's, a guest's; its path and its resolved one), a session the node keeps state for (none is
// left out while that state still loads), a fork, a kept session. The Agent SDKs' runs ("sdk-ts", "sdk-py") are listed:
// interactive hosts run the user's sessions through them. A host that runs the command line itself writes "sdk-cli"
// like a script (Paseo does): its sessions are listed by the host while it lists them, and the ones it no longer lists
// (archived there) are the transcripts it names as its own (runtimeunlisted.go, #4521), which the offline list keeps.
// Codex's one-shot runs are left out the same way (codex_hierarchy.go programRun).

// The last entrypoint is read a tail's worth at a time, up to OneShotLastReach from the end. Claude Code writes one
// on every message line, but after a run's last message it may write more than a tail of lines that carry none
// (api-request-blob, up to 10 KB a line then; last-prompt, mode…; 14 KB on one Mac, #4551). Lines without an entrypoint
// are Claude Code's own records: someone going on with the session writes one ("cli") on their first message.
//
// The first is looked for from the start only when the last is a one-shot run. FirstEntrypointReach is much larger: a
// first record can carry a long prompt, an image or a snapshot, and a few hundred KB has been seen (the same bound
// startedOnAgentSDK uses). The start never grows, and the usual first key is in the first chunk, so the deeper bound
// costs nothing on the common path; a run whose first entrypoint is past it is listed, as before.
const (
	OneShotTail      = 8 << 10
	OneShotLastReach = 64 << 10
	// FirstEntrypointReach bounds the first-entrypoint reads that share ReadFirstEntrypoint.
	FirstEntrypointReach = 8 << 20
)

// ReadEntrypoints returns the first and last entrypoints of transcript p ("" where none is within reach; the first is
// read only when the last is a one-shot run's). It is the pure file reader behind the node's size/mtime cache.
func ReadEntrypoints(p string, size int64) (first, last string) {
	f, err := os.Open(p)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	read := func(off, n int64) []byte {
		buf := make([]byte, n)
		got, _ := f.ReadAt(buf, off)
		return buf[:got]
	}
	key := []byte(`"entrypoint":"`)
	value := func(buf []byte, i int) string {
		if i < 0 {
			return ""
		}
		rest := buf[i+len(key):]
		if j := bytes.IndexByte(rest, '"'); j >= 0 {
			return string(rest[:j])
		}
		return ""
	}
	var tail []byte
	i := -1
	for back := int64(0); i < 0 && back < min(size, OneShotLastReach); back += OneShotTail {
		off := max(size-back-OneShotTail, 0)
		tail = append(read(off, size-back-off), tail...) // a key cut at the chunk's start is whole once the next is read
		i = bytes.LastIndex(tail, key)
	}
	last = value(tail, i)
	if !transcript.ClaudeOneShot(last) {
		return "", last // only a one-shot run's start matters
	}
	first = ReadFirstEntrypoint(io.NewSectionReader(f, 0, size), FirstEntrypointReach)
	return first, last
}

// ReadFirstEntrypoint returns the first entrypoint value in the first reach bytes of r. Reads are OneShotTail sized;
// head keeps the bytes read so a key cut by a chunk boundary is found whole and a value cut by one can finish.
func ReadFirstEntrypoint(r io.Reader, reach int64) string {
	key := []byte(`"entrypoint":"`)
	var head []byte
	buf := make([]byte, OneShotTail)
	at := -1 // where the first entrypoint's value starts, once its key was found
	for int64(len(head)) < reach {
		want := min(int64(OneShotTail), reach-int64(len(head)))
		n, err := r.Read(buf[:want])
		if n > 0 {
			from := 0
			if at < 0 {
				from = max(0, len(head)-len(key)+1)
			}
			head = append(head, buf[:n]...)
			if at < 0 {
				if i := bytes.Index(head[from:], key); i >= 0 {
					at = from + i + len(key)
				}
			}
			if at >= 0 {
				if j := bytes.IndexByte(head[at:], '"'); j >= 0 {
					return string(head[at : at+j])
				}
			}
		}
		if err != nil || n == 0 {
			return ""
		}
	}
	return ""
}

// OneShotPair reports whether both ends of a transcript are a one-shot `claude -p` entrypoint.
func OneShotPair(first, last string) bool {
	return transcript.ClaudeOneShot(first) && transcript.ClaudeOneShot(last)
}

// HasPersonaProjectPrefix reports whether the project directory name base carries one of Persona's state-directory
// project prefixes (each normalized directory plus "-").
func HasPersonaProjectPrefix(base string, personaPrefixes []string) bool {
	for _, prefix := range personaPrefixes {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

// nonAlnum is the project-directory normalization Claude Code uses: every character but letters and digits becomes "-".
var nonAlnum = lazyre.New(`[^A-Za-z0-9]`)

// NormalizeProjectPrefix turns a state directory path into its Claude Code project prefix: its normalized form with a
// trailing "-" so it prefixes every project directory under it.
func NormalizeProjectPrefix(dir string) string {
	return nonAlnum.ReplaceAllString(dir, "-") + "-"
}

// PersonaProjectPrefixes normalizes the candidate state directories (each root and its resolved path) into the distinct
// project prefixes Persona's own transcripts live under.
func PersonaProjectPrefixes(dirs []string) []string {
	var out []string
	for _, dir := range dirs {
		name := NormalizeProjectPrefix(dir)
		if !containsString(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// ClassifyOneShotProgram is the pure classification core of the node's oneShotIsProgram: the session kind/flags, the
// unlisted/forked row maps and the Persona project prefixes. The node adds its live state-loading/state-table gate on
// top, because that reads the Node's mutable session book. A line a one-shot run wrote is a program's prompt unless one
// of these exceptions holds.
func ClassifyOneShotProgram(s *proto.Session, p string, unlisted, forked map[string]bool, personaPrefixes []string) bool {
	id := s.SessionID
	if s.SourceKind == proto.SourceRuntime || s.SourceKind == proto.SourceClaudeDesktop || s.StartedByPersona ||
		unlisted[id] || forked[id] {
		return false
	}
	base := filepath.Base(filepath.Dir(p))
	if HasPersonaProjectPrefix(base, personaPrefixes) {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Claude auth status parsing and version/profile decisions
// ---------------------------------------------------------------------------

// AuthMinVersion is the minimum Claude Code version that supports `claude auth login / status / logout` (2.1.41). An
// older claude would reject the arguments (or, without --json, take them for a prompt), so it is not asked.
var AuthMinVersion = [3]int{2, 1, 41}

// AuthVersionAtLeast says whether version v ("2.1.318", "2.1.0-beta") is min or later; false when it is not one. It is
// the verbatim version comparison the auth preflight uses.
func AuthVersionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.SplitN(v, "-", 2)[0], ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

// HasAssistantProfile reports whether an auth request carries assistant context: with purpose "assistant", a
// conversation id or a config directory, the node checks the profile that conversation or a new assistant
// conversation runs in rather than the machine's default login (#14424).
func HasAssistantProfile(purpose, conversation, configDir string) bool {
	return purpose == "assistant" || conversation != "" || configDir != ""
}

// terminalEscapes strips OSC and CSI escape sequences an interactive zsh/banner may print before the JSON.
var terminalEscapes = lazyre.New(`\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-9;?]*[A-Za-z]`)

// tokenLike matches a value that looks like a credential rather than a source name, so a key itself is never reported
// as apiKeySource. The pattern is the node package's verbatim tokenLike source.
var tokenLike = lazyre.New(`Bearer\s+[^\s"']+|\b(?:sk|vk|at|ak|pk|rk|plat|trxp_ak|ghp|gho|xox[bp])[-_][A-Za-z0-9._+/=-]{8,}|[A-Za-z0-9_+=-]{28,}`)

// ParseAuthStatus reads `claude auth status --json`'s object out of what the shell printed (an interactive zsh may
// print banners and escape codes first): the last JSON object with a boolean loggedIn. Only the fields ClaudeAuthStatus
// carries are read; the account's email and organization stay here.
func ParseAuthStatus(out string) (proto.ClaudeAuthStatus, bool) {
	out = terminalEscapes.ReplaceAllString(out, "")
	var found *proto.ClaudeAuthStatus
	for i := strings.IndexByte(out, '{'); i >= 0; {
		var r struct {
			LoggedIn     *bool  `json:"loggedIn"`
			AuthMethod   string `json:"authMethod"`
			APIProvider  string `json:"apiProvider"`
			APIKeySource string `json:"apiKeySource"`
		}
		dec := json.NewDecoder(strings.NewReader(out[i:]))
		if dec.Decode(&r) == nil && r.LoggedIn != nil {
			st := proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn, AuthMethod: r.AuthMethod, APIProvider: r.APIProvider,
				KeySource: KeySourceName(r.APIKeySource)}
			if *r.LoggedIn {
				st.State = proto.ClaudeLoggedIn
			}
			found = &st
			i += int(dec.InputOffset())
		} else {
			i++
		}
		next := strings.IndexByte(out[i:], '{')
		if next < 0 {
			break
		}
		i += next
	}
	if found == nil {
		return proto.ClaudeAuthStatus{}, false
	}
	return *found, true
}

// KeySourceName keeps a key's source only when it is a name (ANTHROPIC_API_KEY, apiKeyHelper, "/login managed key"),
// never something that could be a key itself.
func KeySourceName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 40 || tokenLike.MatchString(s) {
		return ""
	}
	return s
}

// AuthStatusCommandLine assembles the exact shell line an auth-status run executes: the launcher command, the
// --settings fragment (built by the node), the subcommand, and the </dev/null redirect off Windows.
func AuthStatusCommandLine(command, settings string, windows bool) string {
	line := command + settings + ` auth status --json`
	if !windows {
		line += " </dev/null"
	}
	return line
}

// AuthTimeoutStatus is the unknown/timeout status a run past its bound reports, carrying the probed version.
func AuthTimeoutStatus(version string) proto.ClaudeAuthStatus {
	return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: proto.ClaudeAuthTimeout, Version: version}
}

// ProfileNotSignedInMessage builds the actionable message for a new dedicated profile Claude Code explicitly reports
// signed out. quotedDir is the shell-quoted CLAUDE_CONFIG_DIR value the node resolves.
func ProfileNotSignedInMessage(quotedDir, launcher string) string {
	return "the new conversation's dedicated Claude Code profile is not signed in; on this computer run " +
		"CLAUDE_CONFIG_DIR=" + quotedDir + " " + launcher +
		` and sign in, or start a new conversation with config_dir "legacy" to reuse an existing login`
}

// ---------------------------------------------------------------------------
// Claude settings catalog, validation and JSON merge decisions
// ---------------------------------------------------------------------------

// EffortAuto is the value that removes effortLevel so Claude Code uses the model default.
const EffortAuto = "auto"

// SettingSpec is one Claude Code /config option the app may change. Only these keys are read or written; everything
// else in settings.json (of each config directory, claudedirs.go) is preserved as is. The record keeps its fields
// unexported; the node maps it onto its shared ClaudeSetting shape.
type SettingSpec struct {
	key     string
	title   string
	detail  string
	typ     string // bool | enum | string
	options []string
	def     any
}

// NewSettingSpec builds a catalog entry.
func NewSettingSpec(key, title, detail, typ string, options []string, def any) SettingSpec {
	return SettingSpec{key: key, title: title, detail: detail, typ: typ, options: options, def: def}
}

// Key is the settings.json key (dotted for a nested object leaf).
func (s SettingSpec) Key() string { return s.key }

// Title is the English-catalog title (the node localizes the mode/effort rows).
func (s SettingSpec) Title() string { return s.title }

// Detail is the catalog detail text.
func (s SettingSpec) Detail() string { return s.detail }

// Type is bool, enum or string.
func (s SettingSpec) Type() string { return s.typ }

// Options are the enum choices.
func (s SettingSpec) Options() []string { return s.options }

// Default is the default value (nil when the account/plan decides).
func (s SettingSpec) Default() any { return s.def }

// SettingsCatalog is the verbatim Claude setting catalog and default values. The Chinese title/detail strings are
// product copy that must remain byte-identical to the node catalog.
func SettingsCatalog() []SettingSpec {
	return []SettingSpec{
		NewSettingSpec("awaySummaryEnabled", "回来时先说进展", "离开 5 分钟以上再回来时，Claude 先简单说说这段时间做了什么", "bool", nil, true),
		NewSettingSpec("alwaysThinkingEnabled", "每次都先想清楚", "每次回答前都先仔细想一想，更准，但更慢、更费额度", "bool", nil, false),
		NewSettingSpec("enableWorkflows", "动态工作流", "允许 Claude 一次安排好几个 Agent 一起干活，开 ultracode 要先打开它。不设时由账号方案决定，组织策略也可能不让用", "bool", nil, nil),
		// settings.json accepts only low through xhigh; max belongs to session controls.
		// "auto" removes the key so Claude Code uses the model's default.
		NewSettingSpec("effortLevel", "", "", "enum", []string{EffortAuto, "low", "medium", "high", "xhigh"}, EffortAuto),
		// The mode a session starts in when nothing picks one: the Agents page's "Follow" and a planned task the assistant
		// left unset (the hub reads it for the plan card, assistant/tasks_permission.go, #3026).
		NewSettingSpec(proto.ClaudeDefaultModeSetting, "", "", "enum", proto.PermissionModes, "default"),
		NewSettingSpec("language", "回复语言", "Claude 回答用哪种语言，比如「中文」", "string", nil, ""),
		NewSettingSpec("promptSuggestionEnabled", "猜你下一句", "在输入框里先替你写出可能要说的下一句", "bool", nil, true),
		NewSettingSpec("spinnerTipsEnabled", "等待时的小提示", "Claude 干活时，在终端底部显示使用小技巧", "bool", nil, true),
		NewSettingSpec("prefersReducedMotion", "减少动画", "终端里少放动画", "bool", nil, false),
		NewSettingSpec("autoUpdatesChannel", "更新渠道", "Claude Code 自己更新时，装最新版还是稳定版", "enum", []string{"latest", "stable"}, "latest"),
	}
}

// ValidateSettingValue checks a proposed value against the catalog type/options. It returns the exact node error for an
// invalid value; nil means accepted. A nil value (removal) is always accepted.
func ValidateSettingValue(key, typ string, options []string, value any) error {
	if value == nil {
		return nil
	}
	switch typ {
	case "bool":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be true or false", key)
		}
	case "enum":
		s, _ := value.(string)
		valid := false
		for _, o := range options {
			valid = valid || o == s
		}
		if !valid {
			return fmt.Errorf("%s must be one of %v", key, options)
		}
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%s must be a string", key)
		}
	}
	return nil
}

// EffortMaxIgnored reports whether a read effort value is the legacy "max" that settings.json rejects: it is shown as
// an ignored value rather than the applied one.
func EffortMaxIgnored(value any) (string, bool) {
	if s, ok := value.(string); ok && s == "max" {
		return s, true
	}
	return "", false
}

// SettingsFilePath is the pure path join for a config directory's settings.json. The node applies EvalSymlinks to the
// result so a symlinked file target is edited.
func SettingsFilePath(dir string) string { return filepath.Join(dir, "settings.json") }

// EditSettingJSON is the pure read-modify-write decision for one settings.json edit: parse b (empty means a missing
// file), set or remove key (a dotted key names a leaf inside an object), and return the indented JSON to write. It never
// touches the filesystem or a lock; the node keeps those. The sink decodes into json.RawMessage maps rather than
// generic any maps.
//
// value nil or the empty string removes the key/leaf (the object stays with whatever else it holds, e.g.
// permissions.allow). A non-object parent where an object is expected is an error naming path and the object key,
// matching the node's prior generic-map merge exactly (including a JSON null parent, which is replaced).
func EditSettingJSON(path string, b []byte, key string, value any) ([]byte, error) {
	raw := map[string]json.RawMessage{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	if obj, leaf, nested := strings.Cut(key, "."); nested {
		m, err := nestedObject(raw, obj, path)
		if err != nil {
			return nil, err
		}
		if value == nil || value == "" {
			delete(m, leaf) // the object stays, with whatever else it holds (permissions.allow …)
			if m != nil {
				encoded, err := json.Marshal(m)
				if err != nil {
					return nil, err
				}
				raw[obj] = encoded
			}
		} else {
			if m == nil {
				m = map[string]json.RawMessage{}
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			m[leaf] = encoded
			objBytes, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			raw[obj] = objBytes
		}
	} else if value == nil || value == "" {
		delete(raw, key)
	} else {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		raw[key] = encoded
	}
	return json.MarshalIndent(raw, "", "  ")
}

// nestedObject returns raw[obj] as an editable RawMessage map. A missing key or JSON null yields a nil map with no
// error; a present non-object (array/string/number/bool) yields the same not-an-object error the node produced.
func nestedObject(raw map[string]json.RawMessage, obj, path string) (map[string]json.RawMessage, error) {
	rawObj, present := raw[obj]
	if !present {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(rawObj)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s: %s is not an object", path, obj)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, fmt.Errorf("%s: %s is not an object", path, obj)
	}
	return m, nil
}

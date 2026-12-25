// Package ownercard tells, from what a card says, whether it is the owner's own to decide rather than its
// supervisor's or its custody chain's: a form or a
// secret, an owner action, and an approval or terminal dialog whose action goes out in the owner's name, spends money
// or deletes, and the trusted decision class of such a card. Any rung may deny one; only the owner allows it.
//
//persona:layer library
package ownercard

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/shellread"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// OutboundVerbs are the write verbs (connector.WriteVerb) of a connector's tool that put words out under the owner's
// name: such a write left to the owner is kind 3.
var OutboundVerbs = []string{"send", "reply", "forward", "comment", "publish", "share", "invite", "react"}

// secretOrForm: ix asks for a password, for fields or is an MCP server's form.
func secretOrForm(ix proto.Interaction) bool {
	return ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation
}

// SupervisedScreen is a terminal dialog of an agent its task's supervisor decides on, as it decides on the agent's
// tool permissions (#13752): a parsed dialog with a question and options to pick, a command approval Claude Code asks
// on its own screen (a safety check its hooks never see, "Dangerous rmdir operation…") among them. Unparsed screens,
// typed values, secrets and forms are not: the supervisor could not read them, so they stay with the user.
func SupervisedScreen(ix proto.Interaction) bool {
	if !SafeScreenDialog(ix) {
		return false
	}
	return slices.ContainsFunc(ix.Dialog.Options, func(o screen.Option) bool { return o.Kind == "" && o.Label != "" })
}

func SafeScreenDialog(ix proto.Interaction) bool {
	return ix.Kind == proto.IxScreen && !ix.Private && !ix.Secret && len(ix.Fields) == 0 &&
		ix.Dialog != nil && strings.TrimSpace(ix.Dialog.Question) != ""
}

func isRoutineCLIStartupDialog(d *screen.Dialog) bool {
	if d == nil {
		return false
	}
	for _, o := range d.Options {
		label := strings.ToLower(strings.TrimSpace(o.Label))
		trust := label == "yes, i trust this folder" || label == "yes, allow external imports"
		bypass := label == "yes, i accept" && strings.Contains(d.Detail+" "+d.Question, "Bypass Permissions mode")
		if trust || bypass {
			return true
		}
	}
	return false
}

// Screen says why supervised terminal dialog ix is the user's to decide, not its supervisor's ("" when the
// supervisor may pick its option): Claude's startup trust, external imports and Bypass Permissions confirmations,
// and a command that would send, reply or comment in the user's name, spend money or delete (ApprovalWords).
// The supervisor hands those to the user with ask_escalate.
func Screen(ix proto.Interaction) string {
	return ScreenForTrusted(ix, false)
}

// StartupFolderTrusted reports whether folder trust entries cover a startup screen for a session.
// Writable folder trust covers any session; read-only folder trust applies only when session
// metadata is present and its effective permission mode is proto.ModePlan.
func StartupFolderTrusted(hasSession bool, permissionMode string, covered func(readonly bool) bool) bool {
	if covered == nil {
		return false
	}
	if covered(false) {
		return true
	}
	return hasSession && permissionMode == proto.ModePlan && covered(true)
}

// ScreenForTrusted is Screen with hub-verified startup trust (session running in a tasks.trust
// directory or with bypassPermissions enabled). Routine CLI startup dialogs ("Yes, I trust this
// folder", "Yes, allow external imports", and "Yes, I accept" on "Bypass Permissions mode") stay
// with the supervisor when trustedStartup is true; all redlines (unparsed screens, rate limits,
// deletion risk, money/irreversible/outward prompts, private/free-text screens) remain owner-only.
func ScreenForTrusted(ix proto.Interaction, trustedStartup bool) string {
	d := ix.Dialog
	if d == nil {
		return "is not a dialog a supervisor can read"
	}
	if d.Question == "Approaching rate limits" {
		return "changes the model or future reminders, which only the user chooses"
	}
	if !trustedStartup && isRoutineCLIStartupDialog(d) {
		return "authorizes the agent's access, which only the user grants"
	}
	if d.Risk == screen.RiskDelete {
		return "may delete files (" + textfmt.Clip(textfmt.OneLine(d.Warning), 80) + ")"
	}
	text, allowSourceFilename := screenRiskTextContext(d)
	var hit []string
	for _, w := range userApprovalMatchWords {
		if approvalWordInText(text, w, allowSourceFilename) && !slices.Contains(hit, w) {
			hit = append(hit, w)
		}
	}
	if len(hit) > 0 {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (%s)", strings.Join(hit, ", "))
	}
	return ""
}

// ScreenClass classifies a hub-produced terminal screen card (createScreenInteraction) that
// stays with the owner — either because a supervisor cannot read or answer it (!SupervisedScreen: unparsed
// raw terminal screens, free-text-only prompts, or private screens) or because Screen reserves the parsed
// dialog for the owner — into its trusted DecisionClass. Ordinary parsed dialogs supervisors decide on
// return "" so they keep their supervisor route; secrets and forms return "" so they keep agent_secret_form.
func ScreenClass(ix proto.Interaction) proto.DecisionClass {
	return ScreenClassForTrusted(ix, false)
}

// ScreenClassForTrusted classifies a hub-produced terminal screen card with hub-verified startup
// trust, staying strictly aligned with ScreenForTrusted so routing and DecisionClass never diverge.
func ScreenClassForTrusted(ix proto.Interaction, trustedStartup bool) proto.DecisionClass {
	if ix.Kind != proto.IxScreen || secretOrForm(ix) {
		return ""
	}
	d := ix.Dialog
	if d == nil || d.Question == "Approaching rate limits" {
		return proto.DecisionInPerson
	}
	if !trustedStartup && isRoutineCLIStartupDialog(d) {
		return proto.DecisionInPerson
	}
	if d.Risk == screen.RiskDelete {
		return proto.DecisionIrreversible
	}
	text, allowSourceFilename := screenRiskTextContext(d)
	if class := approvalWordsDecisionClass(text, allowSourceFilename); class.Valid() {
		return class
	}
	if !SupervisedScreen(ix) {
		return proto.DecisionInPerson
	}
	return ""
}

// approvalWordsDecisionClass maps the owner-decision risk words shared by Screen and Approval
// to their trusted DecisionClass (money, irreversible, or outward), or "" when none match. English words
// match at ASCII word boundaries (approvalWordInText), so identifiers such as sender, commentary and
// deletegate never stamp a trusted class; inflected forms map to their base word's class. The caller passes
// the same source-filename and compound-word policy used by its owner-only gate so routing and the trusted
// class never diverge.
func approvalWordsDecisionClass(text string, allowSourceFilename bool) proto.DecisionClass {
	for _, w := range []string{"购买", "付费", "续费", "充值"} { // i18n-ignore: matched against the card
		if approvalWordInText(text, w, allowSourceFilename) {
			return proto.DecisionMoney
		}
	}
	for _, w := range []string{"删除", "delete", "deleted", "deletes", "deleting"} { // i18n-ignore: matched against the card
		if approvalWordInText(text, w, allowSourceFilename) {
			return proto.DecisionIrreversible
		}
	}
	for _, w := range []string{
		"发消息", "回复", "评论", "comment", "commented", "comments", "commenting", // i18n-ignore: matched against the card
		"send", "sends", "sending", "sendmail", "resend", "resends", "resending", "发送", // i18n-ignore: matched against the card
	} {
		if approvalWordInText(text, w, allowSourceFilename) {
			return proto.DecisionOutward
		}
	}
	return ""
}

// ApprovalWords are the riskyWords (agents_work_turns.go) that make an approval the user's own rather than its
// supervisor's: what goes out in their name (a message, a reply, a comment), spending money, and deleting. Pushing,
// merging and deploying are not among them: those are the supervisor's within the task the user asked for.
var ApprovalWords = []string{"发消息", "回复", "评论", "comment", "send", "发送", "删除", "delete", "购买", "付费", "续费", "充值"} // i18n-ignore: matched against the card

// userApprovalInflectedWords are explicit English forms and compounds of the risk words above. Whole-identifier
// boundaries must not lose sending/commenting/deleting, which the old substring match covered; resend and sendmail
// are genuine outward actions even though their "send" prefix is not itself at an identifier boundary. Single-case
// words such as sender and commentary stay non-matches everywhere, while underscore/camelCase identifiers such as
// comment_id, send_to, sending_status and delete_after stay non-matches in read-only file tools and command-free
// dialogs.
var userApprovalInflectedWords = []string{
	"sending", "sends", "resend", "resends", "resending", "sendmail",
	"commenting", "comments", "commented", "deleting", "deletes", "deleted",
} // i18n-ignore: matched against the card

// userApprovalMatchWords is the text matched at identifier boundaries (approvalWordInText): the shared risk words
// plus their inflected forms. Structural tool actions are classified before this text fallback (Approval).
var userApprovalMatchWords = slices.Concat(ApprovalWords, userApprovalInflectedWords)

// readonlyFileReferenceTools are the only tools whose text may treat a risk word plus a source-file suffix as a
// filename. They only inspect or reference files. Bash, other command-execution tools and unknown tools never get
// this exemption, so "python3 delete.py --all" and "node send.js" remain owner-only actions rather than filenames.
var readonlyFileReferenceTools = map[string]bool{"Read": true, "Grep": true, "Glob": true, "LS": true}

// nonASCIIOnly returns s with ASCII bytes replaced by spaces, or "" when s is pure ASCII. This lets non-ASCII risk
// words in a tool name keep matching the text fallback without re-exposing ASCII tool identifiers (such as
// list_comments or get_comments) to English inflected-word matching.
func nonASCIIOnly(s string) string {
	hasNonASCII := false
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return ""
	}
	b := []byte(s)
	for i, c := range b {
		if c < utf8.RuneSelf {
			b[i] = ' '
		}
	}
	return string(b)
}

var localTerminalInputPrompt = lazyre.New(`(?i)\b(?:would you like to )?send input to (?:an existing )?terminal\b(?:[ \t]+[0-9]+\b)?\??`)
var terminalInputMarker = lazyre.New(`(?i)\binput:`)

// stripLocalTerminalInputPrompt removes only the local input prompt, preserving the payload from Input: onward.
// Only numeric terminal IDs are consumed, so adjacent action words cannot disappear with the prompt.
func stripLocalTerminalInputPrompt(text string) string {
	end := len(text)
	if marker := terminalInputMarker.FindStringIndex(text); marker != nil {
		end = marker[0]
	}
	return localTerminalInputPrompt.ReplaceAllString(text[:end], "") + text[end:]
}

// stripLocalTerminalInputToolInput decodes the fields produced by Codex's approvalCard before stripping the local
// terminal-input prompt. Scanning the serialized JSON would leave escaped newlines in place and could expose the
// prompt's "send" as risk text instead of preserving the actual payload from "Input:" onward.
func stripLocalTerminalInputToolInput(raw json.RawMessage) string {
	rawText := string(raw)
	if !strings.HasPrefix(strings.TrimSpace(rawText), "{") {
		return rawText
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return rawText
	}
	changed := false
	for _, key := range []string{"title", "detail"} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			continue
		}
		stripped := stripLocalTerminalInputPrompt(text)
		if stripped == text {
			continue
		}
		encoded, err := json.Marshal(stripped)
		if err != nil {
			return rawText
		}
		fields[key] = encoded
		changed = true
	}
	if !changed {
		return rawText
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return rawText
	}
	return string(normalized)
}

// stripShellComments removes unquoted shell comments (# ...) from each line of a Bash command
// while preserving quoted strings and inline tokens like https://example.com/#frag.
func stripShellComments(cmd string) string {
	var out strings.Builder
	out.Grow(len(cmd))
	inSingle, inDouble, escaped := false, false, false
	atWordStart := true
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == '\n' {
			inSingle, inDouble, escaped = false, false, false
			atWordStart = true
			out.WriteByte(c)
			continue
		}
		if escaped {
			escaped = false
			atWordStart = false
			out.WriteByte(c)
			continue
		}
		if !inSingle && c == '\\' {
			escaped = true
			atWordStart = false
			out.WriteByte(c)
			continue
		}
		if !inDouble && c == '\'' {
			inSingle = !inSingle
			atWordStart = false
			out.WriteByte(c)
			continue
		}
		if !inSingle && c == '"' {
			inDouble = !inDouble
			atWordStart = false
			out.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble && c == '#' && atWordStart {
			for i+1 < len(cmd) && cmd[i+1] != '\n' {
				i++
			}
			continue
		}
		atWordStart = !inSingle && !inDouble && (c == ' ' || c == '\t' || c == ';' || c == '&' || c == '|' || c == '(')
		out.WriteByte(c)
	}
	return out.String()
}

// bashCommandFromInput extracts the executable command from a structured Bash ToolInput JSON object,
// excluding metadata prose fields such as "description" and stripping unquoted shell comments.
// Returns the raw command (with comments intact for AST parsing) alongside the comment-stripped fallback.
func bashCommandFromInput(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", false
	}
	rawCmd, ok := fields["command"]
	if !ok {
		return "", false
	}
	var cmd string
	if err := json.Unmarshal(rawCmd, &cmd); err != nil || strings.TrimSpace(cmd) == "" {
		return "", false
	}
	return cmd, true
}

// bashRiskTextOrFallback parses cmd with mvdan.cc/sh/v3/syntax to avoid scanning natural-language
// payloads of ordinary local development commands (such as git commit -m messages or read-only
// search/test arguments) while preserving all destructive/outward redlines. Any unparseable or
// dynamic shell construct fails closed to the full comment-stripped command text (appending any
// explicit Git redline markers found in the AST so destructive flags like `-D` / `-f` / `--hard`
// are never lost when a prefix assignment, redirect, or sibling command forces fallback).
func bashRiskTextOrFallback(cmd string) string {
	astText, ok := bashRiskText(cmd)
	if ok {
		return astText
	}
	fallback := stripShellComments(cmd)
	if astText != "" {
		return astText + "\n" + fallback
	}
	return fallback
}

// structuredNonShellTool reports whether ix invokes a structured MCP or reversible internal tool
// whose risk is governed by its explicit tool verb and structured metadata rather than prose keyword
// scanning over free-form JSON arguments.
func structuredNonShellTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if strings.HasPrefix(lower, "mcp__") {
		return true
	}
	switch lower {
	case "todo_complete", "todo_reopen", LegacyTodoUpdateTool, TaskUpdateTool, "kb_search", "kb_agent_search", "persona_tools_search", "persona_settings":
		return true
	}
	return false
}

// permissionRiskTextContext is shared verbatim by Approval and PermissionClass so routing and the
// trusted DecisionClass cannot disagree about either the matched text or its boundary policy. Text preserves
// original casing so command-execution contexts (!allowSourceFilename) can detect camelCase action boundaries
// (such as deleteMany or sendMessage). ASCII tool names are classified structurally by toolApprovalAction rather
// than fed into English inflected-word matching, keeping plural read-only tools such as list_comments and
// get_comments with the supervisor while preserving non-ASCII tool-name matching.
func permissionRiskTextContext(ix proto.Interaction) (text string, allowSourceFilename bool) {
	if ix.ToolName == "Bash" {
		if cmd, ok := bashCommandFromInput(ix.ToolInput); ok {
			return bashRiskTextOrFallback(cmd), false
		}
	}
	parts := []string{stripLocalTerminalInputPrompt(ix.ToolTitle), stripLocalTerminalInputPrompt(ix.Summary),
		stripLocalTerminalInputPrompt(ix.Reason), ix.Plan, ix.EditableText, stripLocalTerminalInputToolInput(ix.ToolInput)}
	if nonASCII := nonASCIIOnly(ix.ToolName); nonASCII != "" {
		parts = append([]string{nonASCII}, parts...)
	}
	return strings.Join(parts, "\n"), readonlyFileReferenceTools[ix.ToolName]
}

// screenRiskTextContext is shared verbatim by Screen and ScreenClass. A dialog carrying a command is a
// command-execution context even if its question also names a source file; only a command-free question may exempt
// filenames such as send.go and snake_case/camelCase identifiers. Text preserves original casing for camelCase
// boundary detection when d.Command != "".
func screenRiskTextContext(d *screen.Dialog) (text string, allowSourceFilename bool) {
	if d.Command != "" && shellread.Command(d.Command) {
		return strings.Join([]string{d.Question, d.Description}, "\n"), true
	}
	cmd := d.Command
	if cmd != "" {
		cmd = bashRiskTextOrFallback(cmd)
	}
	return strings.Join([]string{d.Question, cmd, d.Description}, "\n"), d.Command == ""
}

func asciiLowerByte(b byte) bool { return b >= 'a' && b <= 'z' }
func asciiUpperByte(b byte) bool { return b >= 'A' && b <= 'Z' }
func asciiDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// asciiAlphaNumByte reports whether b is an ASCII letter or digit.
func asciiAlphaNumByte(b byte) bool {
	return asciiLowerByte(b) || asciiUpperByte(b) || asciiDigitByte(b)
}

// asciiWordByte reports whether b continues an ASCII identifier: a letter, a digit or an underscore.
func asciiWordByte(b byte) bool {
	return asciiAlphaNumByte(b) || b == '_'
}

// asciiLower folds ASCII uppercase letters to lowercase while preserving exact byte offsets for all UTF-8 text.
func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if asciiUpperByte(s[i]) {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		if asciiUpperByte(c) {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// approvalWordBoundary reports whether text[at:end] stands at a valid word boundary in original-case text.
// In read-only / command-free contexts (!splitCompound), letters, digits and underscores continue an identifier,
// so comment_id, send_to, sending_status, delete_after and sendMessage stay non-matches. In command-execution
// contexts (splitCompound), underscores and camelCase transitions (such as delete_users, send_email,
// send_newsletter, deleteMany and sendMessage) also act as word boundaries, while single-case words such as
// commentary, deletegate and sender remain non-matches.
func approvalWordBoundary(text string, at, end int, splitCompound bool) bool {
	if !splitCompound {
		beforeWord := at > 0 && asciiWordByte(text[at-1])
		afterWord := end < len(text) && asciiWordByte(text[end])
		return !beforeWord && !afterWord
	}
	leftOK := at == 0 || !asciiAlphaNumByte(text[at-1]) ||
		(asciiLowerByte(text[at-1]) || asciiDigitByte(text[at-1])) && asciiUpperByte(text[at]) ||
		asciiUpperByte(text[at-1]) && asciiUpperByte(text[at]) && at+1 < end && asciiLowerByte(text[at+1])
	if !leftOK {
		return false
	}
	return end == len(text) || !asciiAlphaNumByte(text[end]) ||
		asciiLowerByte(text[end-1]) && asciiUpperByte(text[end]) ||
		asciiUpperByte(text[end-1]) && asciiUpperByte(text[end]) && end+1 < len(text) && asciiLowerByte(text[end+1])
}

// sourceFilenameSuffix reports whether the text after a matched action word makes it a source-code filename,
// such as send.go or delete.go. Punctuation elsewhere still separates action words normally.
func sourceFilenameSuffix(text string) bool {
	for _, ext := range []string{".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".rs", ".swift", ".kt", ".java",
		".c", ".cc", ".cpp", ".h", ".hpp", ".rb", ".php", ".cs", ".m", ".mm", ".sh"} {
		if strings.HasPrefix(text, ext) && (len(text) == len(ext) || !asciiWordByte(text[len(ext)])) {
			return true
		}
	}
	return false
}

// approvalWordInText matches an English risk word at ASCII word boundaries on original-case text. When
// allowSourceFilename is true (read-only file tools and command-free dialogs), underscores continue an identifier
// and a word immediately followed by a source-file suffix names a file (send.go). When allowSourceFilename is false
// (command-execution contexts such as Bash, unknown tools and command-bearing dialogs), source suffixes are not
// exempted and both underscore and camelCase boundaries separate action words, catching commands such as
// delete_users, deleteMany, sendMessage, send_email and send_newsletter.sh while keeping single-case identifiers
// such as commentary and deletegate quiet. Non-ASCII risk words retain substring matching.
func approvalWordInText(text, word string, allowSourceFilename bool) bool {
	if word == "" {
		return false
	}
	for _, r := range word {
		if r > 127 {
			return strings.Contains(text, word)
		}
	}
	lowerText := asciiLower(text)
	lowerWord := asciiLower(word)
	for rest := lowerText; ; {
		i := strings.Index(rest, lowerWord)
		if i < 0 {
			return false
		}
		at := len(lowerText) - len(rest) + i
		end := at + len(lowerWord)
		if approvalWordBoundary(text, at, end, !allowSourceFilename) &&
			!(allowSourceFilename && sourceFilenameSuffix(lowerText[end:])) {
			return true
		}
		rest = rest[i+1:]
	}
}

// userApprovalActionVerbs are tool-name verbs that delete or spend even when the payload has no risk word.
// Outward verbs use the connector gate's existing list (OutboundVerbs in card_layers.go).
var userApprovalActionVerbs = []string{"delete", "remove", "destroy", "erase", "purge", "trash", "buy", "purchase", "pay", "charge"}

// toolNameWords splits a tool name into lowercase segments at underscores, dots, hyphens, spaces, other non-letter/
// non-digit separators, and camelCase transitions (including acronym-to-word transitions such as HTTPPostSend).
func toolNameWords(name string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && len(cur) > 0 && (unicode.IsLower(cur[len(cur)-1]) ||
			unicode.IsDigit(cur[len(cur)-1]) ||
			i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(cur[len(cur)-1])):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

// toolApprovalActionVerbClass maps a normalized tool-name segment to its trusted owner DecisionClass.
func toolApprovalActionVerbClass(word string) proto.DecisionClass {
	switch word {
	case "resend", "sendmail":
		return proto.DecisionOutward
	}
	if slices.Contains(OutboundVerbs, word) || slices.Contains(userApprovalActionVerbs, word) {
		return proto.ConnectorVerbDecisionClass(word)
	}
	return ""
}

// toolApprovalAction classifies a tool name into an owner-only action verb and its trusted DecisionClass. It is
// shared verbatim by Approval and PermissionClass so routing and producer-side classification never
// diverge. Scanning every tool-name segment catches multi-verb names such as add_comment, create_comment and
// add_delete (where connector.WriteVerb returns only the first write verb) as well as resend/sendmail segments
// (mcp__mail__resend, messages_resend, smtp__sendmail, messagesResend). Plural/read-only query names such as
// list_comments, get_comments and list_sent_items do not match; a read-only prefix never suppresses a later
// imperative risk verb (for example get_and_delete or get_comment), matching connector.WriteVerb's fail-closed rule.
func toolApprovalAction(toolName string) (string, proto.DecisionClass) {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "send_command_input", "send_input":
		// Bare local terminal input tools are not outward sends; namespaced tools still use the risk gate.
		return "", ""
	}
	var bestVerb string
	var bestClass proto.DecisionClass
	consider := func(word string) {
		class := toolApprovalActionVerbClass(word)
		if !class.Valid() {
			return
		}
		if !bestClass.Valid() || proto.HigherDecisionClass(bestClass, class) != bestClass {
			bestVerb = word
			bestClass = class
		}
	}
	if verb := connector.WriteVerb(toolName); verb != "" {
		consider(verb)
	}
	for _, w := range toolNameWords(toolName) {
		consider(w)
	}
	return bestVerb, bestClass
}

// localFileEditPermission reports whether ix's payload is local file data. Antigravity's ACP permission
// callback passes the display title to mapToolCall, so a local write arrives as "File <path>" with the
// original raw input instead of map.js's canonical Write/Edit name. Recognize that display shape only
// with a known string write/edit field; a path-like title alone never suppresses action classification.
func localFileEditPermission(ix proto.Interaction) bool {
	switch ix.ToolName {
	case "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch":
		return true
	}
	path, ok := strings.CutPrefix(ix.ToolName, "File ")
	if !ok || strings.TrimSpace(path) == "" {
		return false
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(ix.ToolInput, &input) != nil {
		return false
	}
	for _, key := range [...]string{
		"CodeContent", "Content", "content",
		"TargetContent", "Target", "old_string",
		"ReplacementContent", "Replacement", "new_string",
	} {
		raw, exists := input[key]
		if !exists {
			continue
		}
		var content string
		if json.Unmarshal(raw, &content) == nil {
			return true
		}
	}
	return false
}

func readOnlyShellPermission(ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission || ix.OutwardWrite || ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return false
	}
	return (ix.ReadOnlyCommand && ix.GatedCommand == nil) || shellread.PermissionCard(ix)
}

// Approval says why permission or plan card ix is the user's to allow, not its supervisor's ("" when the
// supervisor may allow it; either may always deny it): it asks for a form or a secret, it is an owner-action proposal
// or a secret hand-off, or its actual action goes out in the user's name, spends money or deletes. A local file edit's
// payload is data, not an outward or destructive action; known tool actions are classified structurally before the
// remaining text falls back to whole-word matching at identifier boundaries (userApprovalMatchWords).
func Approval(ix proto.Interaction) string {
	switch {
	case len(ix.Fields) > 0, ix.Secret, ix.Elicitation != nil:
		return "asks for a form or a secret, which only the user fills in"
	case ix.OwnerProposal, ix.ApprovalBatchID != "", ix.ToolName == proto.SecretHandoffTool:
		return "is an owner action"
	}
	if ix.ToolName == "watch_source" {
		if reason, _ := WatchAutoReplyOwnerOnly(ix); reason != "" {
			return reason
		}
		if reason, _ := WatchRunIfOwnerOnly(ix); reason != "" {
			return reason
		}
	}
	if ix.Kind == proto.IxPermission && (ix.ToolName == "Skill" || localFileEditPermission(ix) || readOnlyShellPermission(ix)) {
		// Skill only loads instructions and read-only shell inspections cannot write, spend, delete or act outward.
		return ""
	}
	if verb, _ := toolApprovalAction(ix.ToolName); verb != "" {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (tool action %s)", verb)
	}
	if ix.Kind == proto.IxPermission && structuredNonShellTool(ix.ToolName) {
		return ""
	}
	text, allowSourceFilename := permissionRiskTextContext(ix)
	var hit []string
	for _, w := range userApprovalMatchWords {
		if approvalWordInText(text, w, allowSourceFilename) && !slices.Contains(hit, w) {
			hit = append(hit, w)
		}
	}
	if len(hit) > 0 {
		return fmt.Sprintf("would send, reply or comment in the user's name, spend money or delete (%s)", strings.Join(hit, ", "))
	}
	return ""
}

func WatchAutoReplyOwnerOnly(ix proto.Interaction) (string, bool) {
	raw := strings.TrimSpace(string(ix.ToolInput))
	if raw == "" {
		return "", false
	}
	const unreadable = "has watch rule details the server cannot read"
	var card struct {
		Watch json.RawMessage `json:"watch"`
	}
	if raw[0] != '{' || connector.HasRepeatedField(json.RawMessage(raw)) || json.Unmarshal([]byte(raw), &card) != nil {
		return unreadable, true
	}
	watch := strings.TrimSpace(string(card.Watch))
	var fields struct {
		AckText string `json:"ack_text"`
	}
	if watch == "" || watch[0] != '{' || connector.HasRepeatedField(json.RawMessage(watch)) || json.Unmarshal([]byte(watch), &fields) != nil {
		return unreadable, true
	}
	if ix.DecisionClass == proto.DecisionOutward || ix.OutwardWrite || strings.TrimSpace(fields.AckText) != "" {
		return "sets up a fixed reply sent in the user's name whenever the watch matches", false
	}
	return "", false
}

// WatchRunIfOwnerOnly reports whether a watch_source confirmation card carries a local run_if command
// (or an unparseable/smuggled payload) that must stay with the owner rather than a supervisor or autonomous mode.
func WatchRunIfOwnerOnly(ix proto.Interaction) (string, bool) {
	raw := strings.TrimSpace(string(ix.ToolInput))
	if raw == "" {
		return "", false
	}
	const unreadable = "has watch rule details the server cannot read"
	var card struct {
		Watch json.RawMessage `json:"watch"`
		RunIf json.RawMessage `json:"run_if"`
	}
	if raw[0] != '{' || connector.HasRepeatedField(json.RawMessage(raw)) || json.Unmarshal([]byte(raw), &card) != nil {
		return unreadable, true
	}
	if topRunIf := strings.TrimSpace(string(card.RunIf)); topRunIf != "" && topRunIf != "null" {
		return unreadable, true
	}
	watch := strings.TrimSpace(string(card.Watch))
	var fields struct {
		RunIf json.RawMessage `json:"run_if"`
	}
	if watch == "" || watch[0] != '{' || connector.HasRepeatedField(json.RawMessage(watch)) || json.Unmarshal([]byte(watch), &fields) != nil {
		return unreadable, true
	}
	runIfRaw := strings.TrimSpace(string(fields.RunIf))
	if runIfRaw == "" || runIfRaw == "null" {
		return "", false
	}
	var check struct {
		Command string `json:"command"`
	}
	if runIfRaw[0] != '{' || connector.HasRepeatedField(json.RawMessage(runIfRaw)) || json.Unmarshal([]byte(runIfRaw), &check) != nil {
		return unreadable, true
	}
	return "sets up a local shell command that runs whenever the watch matches", false
}

// PermissionClass classifies a node- or Codex-originated permission card that Approval
// reserves for the owner (by tool action verb or owner-decision risk word) into its trusted six-class
// DecisionClass. Ordinary execution permissions, local file edits, Skill loads, secrets/forms, and
// already-marked OutwardWrite/OwnerProposal cards return "" so routing and existing sources stay unchanged.
func PermissionClass(ix proto.Interaction) proto.DecisionClass {
	if ix.Kind != proto.IxPermission || secretOrForm(ix) || ix.OutwardWrite ||
		ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.ToolName == proto.SecretHandoffTool {
		return ""
	}
	if ix.Elicitation != nil {
		return proto.DecisionInPerson
	}
	if ix.ToolName == "Skill" || localFileEditPermission(ix) || readOnlyShellPermission(ix) {
		return ""
	}
	if _, class := toolApprovalAction(ix.ToolName); class.Valid() {
		return class
	}
	if structuredNonShellTool(ix.ToolName) {
		return ""
	}
	text, allowSourceFilename := permissionRiskTextContext(ix)
	return approvalWordsDecisionClass(text, allowSourceFilename)
}

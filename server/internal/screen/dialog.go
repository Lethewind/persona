package screen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Defined in the contract package dialogwire (docs/server/architecture.md "Contract packages"); the old names stay.
type (
	Dialog = dialogwire.Dialog
	Option = dialogwire.Option
	Step   = dialogwire.Step
)

const (
	CursorSubmit      = dialogwire.CursorSubmit
	KindChat          = dialogwire.KindChat
	KindTypeSomething = dialogwire.KindTypeSomething
	RiskDelete        = dialogwire.RiskDelete
	DeadlineDeny      = dialogwire.DeadlineDeny
	DeadlineAllow     = dialogwire.DeadlineAllow
)

// DialogLines is how much of the screen a dialog is read from, the same when the card is made (hub) and when its
// answer is checked (node): the revision covers what the window shows.
const DialogLines = 40

// DialogPaneLines reads the whole visible pane (more rows than a pane shows; a visible read is capped at 400): what
// DialogRead picks a dialog's rows from (#23323).
const DialogPaneLines = 400

// DialogRead is the part of a whole visible pane (plain, as read) a dialog is read from: the bottom DialogLines rows,
// which a dialog was always read from (whole false), unless they start inside a permission prompt's command (CommandCut) and the pane
// shows the whole prompt above them. Then it is the pane from the prompt's top rule down (whole), so the prompt is read whole
// and all of its command is in Rev (#23323: the start of a command above the bottom rows was neither shown nor
// compared). That rule is the first one above the bottom rows, with no row of the conversation in between, and the rows
// from it read as a whole command prompt (its title, the whole box) asking the same question with the same options.
// Every other pane keeps the bottom rows, and with them its card and its revision: a prompt taller than the pane
// (Claude Code clips it: "↑ 18 more lines"), whose top no read reaches, and every other dialog, of which rows above the
// old read would let more of the conversation in (one with no rule over it: a rewind list, a model picker).
func DialogRead(pane string) (read string, whole bool) {
	starts := []int{0} // where each row of the pane begins
	for i := 0; i < len(pane); i++ {
		if pane[i] == '\n' && i+1 < len(pane) {
			starts = append(starts, i+1)
		}
	}
	bottom := max(0, len(starts)-DialogLines)
	if bottom == 0 {
		return pane, false
	}
	read = pane[starts[bottom]:]
	cut := ParseDialog(read)
	if cut == nil || !cut.CommandCut {
		return read, false
	}
	for i := bottom - 1; i >= 0; i-- {
		l := ""
		if row := dialogLines(pane[starts[i]:starts[i+1]]); len(row) > 0 {
			l = row[0]
		}
		if isHistory(l) {
			return read, false
		}
		if !isRule(l) {
			continue
		}
		d := ParseDialog(pane[starts[i]:])
		if d == nil || d.CommandCut || d.Command == "" || d.Question != cut.Question ||
			!slices.EqualFunc(d.Options, cut.Options, func(a, b Option) bool { return a.Key == b.Key && a.Label == b.Label }) {
			return read, false
		}
		return pane[starts[i]:], true
	}
	return read, false
}

var numberedRE = lazyre.New(`^([ \t]*)(?:([❯›>])[ \t]*)?(?:(\[[ ✔✓xX]\])[ \t]*)?(\d)\.[ \t]+(\S.*)$`)

// angleNumberedFooterRE is the Enter / Esc footer under an older numbered list drawn with an ASCII `>` cursor
// (`Press Enter to continue`). Without such a footer, `> 1. …` is a Markdown blockquote, not a selected option.
var angleNumberedFooterRE = lazyre.New(`(?i)\b(?:enter\b.*\b(?:continue|confirm|select|submit|set)|esc\b.*\b(?:cancel|close|go back|quit|skip))\b`)

// cursorRE is the selected row of an unnumbered list: `❯ No, exit`.
var cursorRE = lazyre.New(`^(\s*)❯\s+(\S.*)$`)

// angleCursorRE is the selected row of an unnumbered list drawn with a `>` cursor: `> Yes, I trust this folder`. A
// `> text` row is also what a prompt box or quoted output looks like, so unnumbered reads it only under navFooterRE.
var angleCursorRE = lazyre.New(`^(\s*)>\s+(\S.*)$`)

// boxRE is a multi-select option's check box before its label: `[ ] Phone`, `[✔] Computer`.
var boxRE = lazyre.New(`^\[([ ✔✓xX])\]\s*(.*)$`)

// previewRE is the box beside the options of a question with previews (AskUserQuestion's preview field), from the
// gap before it to the end of the row: `1. Yes         ┌──────────┐`, `2. Change      │ Line one │`.
var previewRE = lazyre.New(`\s{2,}[┌│└].*$`)

// previewNote is the hint under that box.
const previewNote = "Notes: press n to add notes"

// submitRE is the row under a multi-select question's options that sends them, maybe under the cursor.
var submitRE = lazyre.New(`^\s*(❯)?\s*(Submit|Next)$`)

func dialogLines(plain string) []string {
	lines := strings.Split(Plain(plain), "\n") // a colored read is the same dialog (#5538)
	for i, l := range lines {
		lines[i] = strings.TrimRight(strings.ReplaceAll(l, " ", " "), " ")
	}
	// A fresh pane taller than what claude has drawn reads as the dialog then blank rows down to the bottom (Claude
	// Code's Bypass Permissions confirmation on a start: 36 of them in a 50-row pane). The readers below look back
	// from the last row a fixed number of rows (dialogTop, the cursor's search), so those rows pushed the dialog out
	// and no card could offer its choices.
	return withoutBlankTail(lines)
}

// ParseDialog reads the dialog at the bottom of a plain screen, or nil when there is none.
func ParseDialog(plain string) *Dialog {
	if d := CodexRateLimitPicker(plain); d != nil {
		return d
	}
	lines := dialogLines(plain)
	if d := heldMessage(lines); d != nil { // before the generic readers: only its two choices, never "always deliver"
		return d
	}
	if d := numbered(lines); d != nil {
		return d
	}
	if d := rewindList(lines); d != nil {
		return d
	}
	return unnumbered(lines)
}

// DialogWhole says whether the dialog at the bottom of plain is shown from the rule that opens it: what a read of only
// the screen's bottom rows needs before it is taken for that dialog (#6318). A dialog taller than the read starts at
// the read's top (describe finds no rule), so its card would show part of it, a permission's command cut, and its
// revision would cover only those rows: another command with the same last rows would pass for it. The row it is read
// from is its question's first, else its first option's.
func DialogWhole(plain string) bool {
	d := ParseDialog(plain)
	if d == nil {
		return false
	}
	anchor := d.Question
	if anchor == "" && len(d.Options) > 0 {
		anchor = d.Options[0].Label
	}
	if r := []rune(strings.TrimSpace(anchor)); len(r) > 12 {
		anchor = string(r[:12])
	}
	if strings.TrimSpace(anchor) == "" {
		return false
	}
	lines := strings.Split(Plain(plain), "\n")
	for q := len(lines) - 1; q >= 0; q-- {
		if !strings.Contains(strings.ReplaceAll(lines[q], "\u00a0", " "), strings.TrimSpace(anchor)) {
			continue
		}
		for i := q - 1; i >= 0; i-- {
			if isRule(lines[i]) {
				return true
			}
		}
		return false
	}
	return false
}

// rewindList reads Claude Code's /rewind list as a dialog: one option per prompt row, the row under it ("notes.txt
// +1 -1", "No code changes") its detail (#4306). unnumbered took that row for an option of its own, so the card had
// an extra button and every button below it moved the cursor one prompt too far. Enter on a prompt only opens the
// confirmation screen, which numbered reads. The (current) row is no prompt to go back to and is left out; with the
// cursor on it nothing is read, as before.
func rewindList(lines []string) *Dialog {
	if !Choosing(strings.Join(lines, "\n")) {
		return nil
	}
	r := ParseRewind(strings.Join(lines[dialogTop(lines):], "\n")) // a panel in the conversation above picks nothing
	if r == nil || r.Kind != RewindList {
		return nil
	}
	cur := slices.IndexFunc(r.Rows, func(row RewindRow) bool { return row.Selected })
	if cur < 0 || r.Rows[cur].Current {
		return nil
	}
	// The prompts often repeat ("continue" with no code changes): scrolled one row, the window looks the same.
	d := &Dialog{Question: rewindListQuestion}
	window := fmt.Sprintf("%d/%d", r.Above, r.Below)
	for i, row := range r.Rows {
		if row.Current {
			continue
		}
		var keys []string
		for k := cur; k < i; k++ {
			keys = append(keys, "down")
		}
		for k := i; k < cur; k++ {
			keys = append(keys, "up")
		}
		key := strconv.Itoa(len(d.Options) + 1)
		if i == cur {
			d.Cursor = key
		}
		d.Options = append(d.Options, Option{Key: key, Label: row.Text, Detail: row.Changes, Keys: append(keys, "enter")})
	}
	hash(d, d.Question, window)
	return d
}

type row struct {
	i, n   int
	label  string
	indent int  // column where the label starts
	cursor bool // the ❯ is on it
}

// numbered reads the dialog's numbered options. Only rows from dialogTop down count: a numbered list in the agent's
// answer above the dialog ("I'll do three things: 1. … 2. …") is the conversation, and its numbers pick nothing.
// Nothing below dialogTop is the conversation — dialogTop stops under the last conversation row it finds, so a
// finished turn under the list ("✻ Cooked for 12s") is already outside the window read here.
func numbered(lines []string) *Dialog {
	top := dialogTop(lines)
	live := lines[top:]
	var rows []row
	for i := top; i < len(lines); i++ {
		l := lines[i]
		m := numberedRE.FindStringSubmatchIndex(l)
		if m == nil {
			continue
		}
		if m[4] >= 0 && l[m[4]:m[5]] == ">" && !angleNumberedCursor(live, i-top) {
			continue // Markdown blockquote (`> 1. …`), not an ASCII `>` dialog cursor
		}
		n, _ := strconv.Atoi(l[m[8]:m[9]])
		if n < 1 {
			continue
		}
		label := strings.TrimSpace(l[m[10]:m[11]])
		if m[6] >= 0 {
			label = l[m[6]:m[7]] + " " + label
		}
		rows = append(rows, row{i: i, n: n, label: label, indent: len([]rune(l[:m[10]])), cursor: m[4] >= 0})
	}
	// The last run 1, 2, 3… is the live dialog.
	start := -1
	for k := len(rows) - 1; k >= 0; k-- {
		if rows[k].n == 1 {
			start = k
			break
		}
	}
	if start < 0 {
		return nil
	}
	block := []row{rows[start]}
	for _, r := range rows[start+1:] {
		if r.n == block[len(block)-1].n+1 {
			block = append(block, r)
		}
	}
	if len(block) < 2 {
		return nil
	}
	// Options with previews: the box beside them shows the focused one's preview. It is no option's label or detail
	// (it changes as the cursor moves), and a number only moves the cursor there: enter picks (2026-11-04: the
	// number alone left the card answered and the question waiting).
	preview := false
	for k, r := range block {
		if l := previewRE.ReplaceAllString(r.label, ""); l != r.label {
			block[k].label, preview = l, true
		}
	}
	d := &Dialog{}
	for k, r := range block {
		end := min(len(lines), r.i+6)
		if k+1 < len(block) {
			end = block[k+1].i
		}
		o := Option{Key: strconv.Itoa(r.n), Label: r.label, Keys: []string{strconv.Itoa(r.n)}}
		if preview {
			o.Keys = append(o.Keys, "enter")
		}
		if m := boxRE.FindStringSubmatch(r.label); m != nil {
			d.Multi = true
			o.Label, o.Checked = strings.TrimSpace(m[2]), m[1] != " "
		} else if l, ok := strings.CutSuffix(r.label, " ✔"); ok { // the pick of an answered question, shown again
			o.Label, o.Checked = strings.TrimSpace(l), true
		}
		if r.cursor {
			d.Cursor = o.Key
		}
		var detail []string
		for _, l := range lines[r.i+1 : end] {
			if m := submitRE.FindStringSubmatch(l); m != nil && d.Multi {
				d.Submit = m[2]
				if m[1] != "" {
					d.Cursor = CursorSubmit
				}
				break
			}
			lead := len(l) - len(strings.TrimLeft(l, " "))
			if preview {
				l = previewRE.ReplaceAllString(l, "")
				if t := strings.TrimSpace(l); t != "" && (strings.ContainsRune("┌│└", []rune(t)[0]) || t == previewNote) {
					continue
				}
			}
			t := strings.TrimSpace(l)
			if t == "" || isRule(t) || lead < r.indent-1 {
				if len(detail) > 0 {
					break
				}
				continue
			}
			detail = append(detail, t)
		}
		o.Detail = joinWrapped(detail)
		d.Options = append(d.Options, o)
	}
	freeText(d, lines, block[0].i, block[len(block)-1].i)
	describe(d, lines, block[0].i)
	return d
}

// editHintRE is the hint Claude Code shows under a dialog that has a text field: "ctrl+g to edit in Vim" (the editor's
// name varies). A narrow pane may wrap it, so it is looked for in the rows under the choices joined into one.
var editHintRE = lazyre.New(`(?i)\bctrl[+-]g to edit\b`)

// freeText marks "Chat about this" and AskUserQuestion's free-text field among d's choices, whose rows in lines are
// first to last (#38023). Claude Code draws "Chat about this" as the last choice, and the field as the choice above it,
// labelled "Type something." ("Type something" in a multi-select question) until something is typed into it; then the
// typed text shows in its place (and checks it, in a multi-select question). Claude Code also asks questions of its
// own with the same picker and no field (Turn on the plugin …?: Not now, Turn it on, Chat about this), so that place
// alone does not make a choice the field: a choice there that is not labelled as the field holds typed text only on a
// dialog that shows it has one. That is check boxes (a multi-select question) or the tab bar (several questions), which
// only AskUserQuestion draws, every question of it with the field, or the edit hint under the choices, which only a
// dialog with a text field shows. A choice labelled like either anywhere else is one of the agent's choices. The field
// keeps its label and kind, the typed text goes in Text, so the dialog's revision does not change with what is typed.
func freeText(d *Dialog, lines []string, first, last int) {
	n := len(d.Options)
	chat := n > 0 && strings.EqualFold(d.Options[n-1].Label, "Chat about this")
	if chat {
		d.Options[n-1].Kind = KindChat
	}
	at := n - 1 // the field's place
	if chat {
		at--
	}
	if at < 0 {
		return
	}
	f := &d.Options[at]
	if l := strings.ToLower(f.Label); l == "type something" || l == "type something." {
		f.Kind = KindTypeSomething
		return
	}
	if !chat || at == 0 {
		return
	}
	shows := d.Multi || editHintRE.MatchString(strings.Join(lines[last+1:], " "))
	for i := first - 1; i >= 0 && !shows && !isRule(lines[i]); i-- {
		shows = tabsRE.MatchString(strings.TrimSpace(lines[i]))
	}
	if !shows {
		return
	}
	// As Claude labels it when empty: "Type something." under a single choice.
	label := "Type something"
	if !d.Multi {
		label += "."
	}
	f.Text, f.Label, f.Kind = f.Label, label, KindTypeSomething
}

// unnumbered reads a list without numbers whose cursor row is `❯ label` and whose other rows line up with it, under
// a footer of key hints (Claude's trust prompt): options are picked by arrow moves and enter. Like numbered, only rows
// from dialogTop down count (#4159): the user's own prompt above a panel without options (/help, a notice) is a
// `❯ label` too, and the row it wraps onto (or a command's `⎿` output) lines up with it as a second "option". So a list
// whose cursor sits at the left edge is taken for that prompt and not read; Claude Code 2.1.318 draws its lists' cursor
// at column 1 or 3 (trust prompt, /resume, /theme, /memory, rewind).
func unnumbered(lines []string) *Dialog {
	if !Choosing(strings.Join(lines, "\n")) {
		return nil
	}
	top := dialogTop(lines)
	cur := -1
	indent := 0
	// A `>` cursor counts only under an arrow-key footer in the last rows.
	angle := false
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 4; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if navFooterRE.MatchString(lines[i]) {
			angle = true
			break
		}
	}
	// The cursor is near the bottom; the options above it may run higher (a long list).
	for i := len(lines) - 1; i >= max(top, len(lines)-30); i-- {
		m := cursorRE.FindStringSubmatch(lines[i])
		if m == nil && angle {
			m = angleCursorRE.FindStringSubmatch(lines[i])
		}
		if m != nil {
			cur, indent = i, len([]rune(m[1]))+2
			break
		}
	}
	if cur < 0 {
		return nil
	}
	sibling := func(l string) bool {
		r := []rune(l)
		return len(r) > indent && strings.TrimSpace(string(r[:indent])) == "" && r[indent] != ' ' && !footerRE.MatchString(l)
	}
	first, last := cur, cur
	for first-1 >= top && sibling(lines[first-1]) {
		first--
	}
	for last+1 < len(lines) && sibling(lines[last+1]) {
		last++
	}
	if first == last {
		return nil
	}
	d := &Dialog{}
	for i := first; i <= last; i++ {
		label := strings.TrimSpace(lines[i])
		if i == cur {
			label = strings.TrimSpace(strings.TrimLeft(label, "❯>"))
		}
		var keys []string
		for k := cur; k < i; k++ {
			keys = append(keys, "down")
		}
		for k := i; k < cur; k++ {
			keys = append(keys, "up")
		}
		d.Options = append(d.Options, Option{Key: strconv.Itoa(i - first + 1), Label: label, Keys: append(keys, "enter")})
	}
	describe(d, lines, first)
	return d
}

// tabsRE is AskUserQuestion's tab bar: "←  ☒ Env  ☐ Platform  ✔ Submit  →" (a multi-select or multi-question dialog).
var tabsRE = lazyre.New(`^←\s+(.*?)\s+→$`)

// gapRE parts the tab bar's tabs (two spaces or more; a header may have one).
var gapRE = lazyre.New(`\s{2,}`)

// The review tab's lines (Claude Code 2.1.316).
const (
	reviewTitle      = "Review your answers"
	reviewIncomplete = "You have not answered all questions"
)

// steps reads the tab bar: each question's header and whether it is answered (☒), the Submit tab left out.
func steps(bar string) []Step {
	var out []Step
	for _, f := range gapRE.Split(bar, -1) {
		r := []rune(strings.TrimSpace(f))
		if len(r) < 2 || !strings.ContainsRune("☐☒✔", r[0]) {
			continue
		}
		label := strings.TrimSpace(string(r[1:]))
		if r[0] == '✔' && label == "Submit" {
			continue
		}
		out = append(out, Step{Label: label, Done: r[0] == '☒'})
	}
	return out
}

// describe fills header, question and detail from the lines above the options, up to the rule that opens the dialog.
func describe(d *Dialog, lines []string, first int) {
	top := 0
	for i := first - 1; i >= 0; i-- {
		if isRule(lines[i]) {
			top = i + 1
			break
		}
	}
	// No rule above the options: the dialog is taller than the read (or than the pane), which starts inside it.
	cut := top == 0
	var quoted, plain, plainRaw []string
	var plainAfterBlank []bool
	sawBlank := false
	var box command // the rows between the dashed rules around a command (╌╌╌)
	above := -1     // how many plain rows were above that box (-1: no box)
	afterCommand := 0
	rows := lines[top:first]
	rules := scanDashedRules(rows)
	var canCloseSuffix []bool
	lastRule := -1
	if len(rules) > 0 {
		canCloseSuffix = buildCanCloseSuffix(rules)
		lastRule = rules[len(rules)-1].rowIdx
	}
	ruleIdx := 0
	for i := 0; i < len(rows); i++ {
		l := rows[i]
		t := strings.TrimSpace(l)
		if ruleIdx < len(rules) && rules[ruleIdx].rowIdx == i {
			cand := rules[ruleIdx]
			k := ruleIdx
			ruleIdx++
			if box.open {
				// Close the command box only on a uniform rule matching the active box's dash rune and net width (and
				// preferring a later matching close when closing here would leave the remaining rules unbalanced), so
				// short, mixed, or inner dividers stay part of the command while a narrower subsequent box closes
				// against its own openWidth rather than the cumulative max width.
				if cand.rule == box.rule && canCloseWidth(box.openWidth, cand.width) &&
					(canCloseSuffix[k+1] || !hasLaterBalancedClose(rules, canCloseSuffix, k+1, box.rule, box.openWidth)) {
					box.open = false
					box.openWidth = 0
					box.width = max(box.width, cand.lineWidth)
					sawBlank = false
					continue
				}
			} else {
				if above < 0 && cut && len(plain) == 0 && len(quoted) > 0 {
					// The box's closing rule, its opening one (and the prompt's title) above the read: the │ rows over it
					// are the command's last rows, what is asked. Taken for an opening rule, it made them the warning,
					// which is not in Rev (another command ending in the same description and question passed for this
					// one), and every row under it a command row: the countdown with them, which moved Rev every second
					// (#23309). Not a Command: without the title it may be another box (a diff), and it is only the end of it.
					above, d.CommandCut = 0, true
					for _, row := range quoted {
						if row != "" {
							plain = append(plain, row)
							plainRaw = append(plainRaw, row)
							plainAfterBlank = append(plainAfterBlank, false)
						}
					}
					quoted = nil
					sawBlank = false
					continue
				}
				if above < 0 {
					above = len(plain)
				}
				box.open = true
				box.rule = cand.rule
				box.openWidth = cand.width
				box.width = max(box.width, cand.lineWidth)
				sawBlank = false
				continue
			}
		}
		if box.open {
			// The command, whatever its rows start with: 2.1.322 draws a │ before each, as before the warning under it,
			// which left the command out of the card and out of Rev. Its rows are what is asked, as in 2.1.316.
			row := strings.TrimSpace(strings.TrimPrefix(t, "│"))
			box.rows = append(box.rows, row)
			if row != "" {
				plain = append(plain, row)
				plainRaw = append(plainRaw, l)
				plainAfterBlank = append(plainAfterBlank, false)
			}
			continue
		}
		if above >= 0 && i < lastRule {
			// Rows between dashed command boxes stay in screen order in Command, Detail, Rev, and LegacyRev rather
			// than being treated as a trailing warning or countdown.
			if t == "" {
				sawBlank = true
				continue
			}
			row := strings.TrimSpace(strings.TrimPrefix(t, "│"))
			box.rows = append(box.rows, row)
			if row != "" {
				plain = append(plain, row)
				plainRaw = append(plainRaw, l)
				plainAfterBlank = append(plainAfterBlank, sawBlank && len(plain) > 1)
			}
			sawBlank = false
			continue
		}
		if text, n := deadlineRows(rows[i:]); n > 0 {
			// The countdown, wrapped onto two or three rows on a narrow pane: read as a question row, its seconds
			// moved Rev every second, and every answer was refused (#5265).
			d.Deadline, d.DeadlineAction, d.DeadlineIn = text, deadlineAction(text), deadlineSeconds(text)
			sawBlank = false
			i += n - 1
			continue
		}
		m := tabsRE.FindStringSubmatch(t)
		switch {
		case t == "":
			sawBlank = true
		case m != nil:
			// One question: its tab is the header. Several: which one is shown is only told by color, so no header;
			// the steps say which are answered.
			if st := steps(m[1]); len(st) == 1 {
				d.Header = st[0].Label
			} else {
				d.Steps = st
			}
			sawBlank = false
		case t == reviewTitle:
			d.Review = true
			sawBlank = false
		case strings.HasSuffix(t, reviewIncomplete):
			d.Incomplete = true
			sawBlank = false
		case strings.ContainsRune("☐□☒✔◻■", []rune(t)[0]):
			d.Header = strings.TrimSpace(string([]rune(t)[1:]))
			sawBlank = false
		case strings.HasPrefix(t, "│") || strings.HasPrefix(t, "|"):
			quoted = append(quoted, strings.TrimSpace(strings.TrimLeft(t, "│|")))
			sawBlank = false
		default:
			plain = append(plain, t)
			plainRaw = append(plainRaw, l)
			plainAfterBlank = append(plainAfterBlank, sawBlank && len(plain) > 1)
			sawBlank = false
			if len(plain) == 1 && commandPromptRE.MatchString(t) {
				if cmd, n := borderlessCommand(rows[i+1:]); len(cmd) > 0 {
					d.Command = strings.Join(cmd, "\n")
					for _, row := range cmd {
						plain = append(plain, row)
						plainRaw = append(plainRaw, row)
						plainAfterBlank = append(plainAfterBlank, false)
					}
					afterCommand = len(plain)
					i += n
				}
			}
		}
	}
	asks := len(plain) > 0 && strings.ContainsAny(plain[len(plain)-1], "?？")
	// What is asked, in the order it is on screen, for Rev: which wrapped row holds the question mark moves with the
	// pane's width, so Question and Detail are cut differently at another width (#5538). Keeping every visible row above
	// the options up to the solid rule in `asked` ensures no command content is ever dropped from Rev.
	asked := strings.Join(append(slices.Clone(quoted), plain...), "\n")
	var detail []string
	legacyQuestion, legacyDetail := "", ""
	useLegacy := false
	switch {
	case len(quoted) > 0 && asks:
		// A boxed note above a question that is asked in plain words (a permission prompt's warning): the note is
		// the warning, the question is the question.
		d.Warning = joinWrapped(quoted)
		asked = strings.Join(plain, "\n") // the warning is not in Rev
		d.Question = plain[len(plain)-1]
		detail = plain[:len(plain)-1]
	case len(quoted) > 0:
		d.Question = joinWrapped(quoted)
		detail = plain
	case len(plain) > 0:
		// Compute the pre-#5538 LegacyRev (Question, Detail) over all rows of plain before filtering scrollback history
		// or banner chrome for display, so older hubs/nodes and newer nodes always agree on LegacyRev and no visible
		// row is ever omitted from LegacyRev.
		legacyQ := -1
		for i := len(plain) - 1; i >= afterCommand; i-- {
			if strings.ContainsAny(plain[i], "?？") {
				legacyQ = i
				break
			}
		}
		if legacyQ < 0 {
			legacyQ = len(plain) - 1
		}
		legacyQuestion = plain[legacyQ]
		legacyDetail = strings.Join(append(slices.Clone(plain[:legacyQ]), plain[legacyQ+1:]...), "\n")
		useLegacy = true

		// The last line that asks something (a trust prompt ends in a "Security guide" link), without reaching back
		// into scrollback history above a non-command dialog. For command prompts without a question mark, the tail
		// line stays the confirmation prompt so the description above it stays Description. For other heading prompts
		// without a question mark (such as Codex's "Hooks need review"), pick the opening heading (joining lowercase
		// wrapped heading continuations) instead of a wrapped prose tail word.
		qMin := afterCommand
		if afterCommand == 0 && above < 0 {
			qMin = historyBodyStart(plain, plainRaw, plainAfterBlank)
		}
		q := -1
		for i := len(plain) - 1; i >= qMin; i-- {
			if strings.ContainsAny(plain[i], "?？") {
				q = i
				break
			}
		}
		if q >= 0 {
			d.Question = plain[q]
			detail = append(slices.Clone(plain[:q]), plain[q+1:]...)
		} else if afterCommand > 0 || above >= 0 {
			q = len(plain) - 1
			d.Question = plain[q]
			detail = plain[:q]
		} else {
			q = headingBodyStart(plain, plainRaw, plainAfterBlank)
			end := q + 1
			for end < len(plain) && !plainAfterBlank[end] && continuesHeading(plain[end-1], plain[end]) {
				end++
			}
			d.Question = joinWrapped(plain[q:end])
			detail = slices.Clone(plain[end:])
		}
	default:
		d.Question, d.Header = d.Header, ""
		asked = d.Question
	}
	d.Detail = strings.Join(detail, "\n")
	// A shell permission prompt puts its description before the dashed box or after the borderless command.
	if above > 0 && commandPromptRE.MatchString(plain[0]) {
		d.Command = box.text()
		d.Description = joinWrapped(plain[1:above])
	} else if afterCommand > 0 && afterCommand <= len(detail) {
		d.Description = joinWrapped(detail[afterCommand:])
	}
	if strings.HasPrefix(d.Warning, "Dangerous rm operation") {
		d.Risk = RiskDelete
	}
	if useLegacy {
		hashWithLegacy(d, asked, legacyQuestion, legacyDetail, "")
	} else {
		hash(d, asked, "")
	}
}

// historyBodyStart locates the first row after scrollback history in plain, without trimming `asked`.
func historyBodyStart(plain, plainRaw []string, plainAfterBlank []bool) int {
	for i := len(plain) - 1; i >= 0; i-- {
		if isHistory(plainRaw[i]) {
			return codexHistoryDialogStart(plain, plainRaw, plainAfterBlank, i)
		}
	}
	return 0
}

// headingBodyStart locates the opening heading row of a non-question, non-command dialog inside plain, skipping
// scrollback history, a full-width column-0 picker edge, or Claude Code's startup welcome banner without trimming `asked`.
func headingBodyStart(plain, plainRaw []string, plainAfterBlank []bool) int {
	for i := len(plain) - 1; i >= 0; i-- {
		if isFullPickerEdge(plainRaw[i]) {
			if i+1 < len(plain) {
				return i + 1
			}
			return 0
		}
		if isHistory(plainRaw[i]) {
			return codexHistoryDialogStart(plain, plainRaw, plainAfterBlank, i)
		}
	}
	return startupBannerEnd(plain, plainRaw, plainAfterBlank)
}

// codexHistoryDialogStart locates the first dialog row after a history row at histIdx. When a blank line separates a
// Codex/TRAE bullet from the dialog, it advances past the bullet's output block (and any deeper-indented tool-output
// paragraphs such as diff hunks or `+ Show details`), keeping a standalone heading directly under the bullet only when
// the heading and aligned sentence prose match Codex's "Hooks need review" prompt rather than a new dialog below it.
func codexHistoryDialogStart(plain, plainRaw []string, plainAfterBlank []bool, histIdx int) int {
	s := histIdx + 1
	if s >= len(plain) {
		return 0
	}
	if !codexHistoryRE.MatchString(plainRaw[histIdx]) {
		return s
	}
	firstBlank := -1
	for k := s; k < len(plain); k++ {
		if plainAfterBlank[k] {
			firstBlank = k
			break
		}
	}
	if firstBlank < 0 {
		for s < len(plain) && continuesCodexHistory(plain[s]) {
			s++
		}
		if s == len(plain) {
			return histIdx + 1
		}
		return s
	}
	if firstBlank > s && isHeadingParagraph(plain[s:firstBlank]) &&
		isCodexHooksPrompt(plain[s:firstBlank], plain[firstBlank:]) &&
		isProseBody(plain[firstBlank:], plainRaw[firstBlank:], plainAfterBlank[firstBlank:], leadingSpaces(plainRaw[s])) {
		return s
	}
	s = firstBlank
	lastPara := s
	for k := len(plain) - 1; k > s; k-- {
		if plainAfterBlank[k] {
			lastPara = k
			break
		}
	}
	dialogIndent := leadingSpaces(plainRaw[lastPara])
	for s < lastPara && leadingSpaces(plainRaw[s]) > dialogIndent {
		next := s + 1
		for next < lastPara && !plainAfterBlank[next] {
			next++
		}
		s = next
	}
	return s
}

// isCodexHooksPrompt reports whether heading and body match Codex's native "Hooks need review" trust prompt when
// placed directly under a Codex history bullet with a blank line before the explanatory body.
func isCodexHooksPrompt(heading, body []string) bool {
	if strings.Join(strings.Fields(joinWrapped(heading)), " ") != "Hooks need review" {
		return false
	}
	prose := strings.ToLower(strings.Join(strings.Fields(joinWrapped(body)), " "))
	return strings.Contains(prose, "new or changed") || strings.Contains(prose, "outside the sandbox")
}

// isProseBody reports whether every blank-separated paragraph in lines is sentence prose aligned with headingIndent
// (rather than a new heading, question, or deeper-indented tool output).
func isProseBody(lines, raw []string, afterBlank []bool, headingIndent int) bool {
	if len(lines) == 0 {
		return false
	}
	for pStart := 0; pStart < len(lines); {
		pEnd := pStart + 1
		for pEnd < len(lines) && !afterBlank[pEnd] {
			pEnd++
		}
		if leadingSpaces(raw[pStart]) != headingIndent || !isProseParagraph(lines[pStart:pEnd]) {
			return false
		}
		pStart = pEnd
	}
	return true
}

func isProseParagraph(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	for i := 0; i < len(lines); {
		if lines[i] == "" || strings.ContainsAny(lines[i], "?？") || isCodexListOrToolLine(lines[i]) {
			return false
		}
		end := i + 1
		for end < len(lines) && continuesHeading(lines[end-1], lines[end]) {
			if strings.ContainsAny(lines[end], "?？") {
				return false
			}
			end++
		}
		if !endsWithAny(lines[end-1], ".!。！") {
			return false
		}
		i = end
	}
	return true
}

func isCodexListOrToolLine(s string) bool {
	return strings.HasPrefix(s, "└") || strings.HasPrefix(s, "⎿") ||
		strings.HasPrefix(s, "• ") || strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "+ ")
}

// startupBannerEnd reports the first plain index after Claude Code's startup welcome banner, or 0 when plain does not
// begin with that banner. Requiring the opening welcome header, block-art rows, and a closing column-0 dotted divider
// followed by a blank line prevents isolated dotted lines inside scrolled command output from being stripped.
func startupBannerEnd(plain, plainRaw []string, plainAfterBlank []bool) int {
	if len(plain) < 3 || !strings.HasPrefix(plainRaw[0], "Welcome to Claude Code") {
		return 0
	}
	hasArt := false
	for i := 1; i < len(plain)-1; i++ {
		if strings.ContainsAny(plainRaw[i], "█▓░▐▛▜▝▘") {
			hasArt = true
		}
		if hasArt && plainAfterBlank[i+1] && strings.HasPrefix(plainRaw[i], ".......") &&
			strings.HasSuffix(strings.TrimRight(plainRaw[i], " "), ".......") &&
			displayWidth(strings.TrimRight(plainRaw[i], " ")) >= 40 {
			return i + 1
		}
	}
	return 0
}

// isFullPickerEdge reports a column-0, wide ▔ picker edge (excluding short or indented ▔ lines inside snippets).
func isFullPickerEdge(raw string) bool {
	return strings.HasPrefix(raw, "▔▔▔") && displayWidth(strings.TrimRight(raw, " ")) >= 20
}

// continuesCodexHistory reports whether next (with no intervening blank line) is a wrapped lowercase continuation or
// tool-output line of a Codex history entry rather than a new dialog heading placed immediately under a bullet.
func continuesCodexHistory(next string) bool {
	if next == "" {
		return false
	}
	if strings.HasPrefix(next, "└") || strings.HasPrefix(next, "⎿") || strings.HasPrefix(next, "• ") || strings.HasPrefix(next, "- ") {
		return true
	}
	return unicode.IsLower([]rune(next)[0])
}

func isHeadingParagraph(lines []string) bool {
	if len(lines) == 0 || lines[0] == "" || continuesCodexHistory(lines[0]) {
		return false
	}
	if !unicode.IsUpper([]rune(lines[0])[0]) || endsWithAny(lines[0], ".!?:。！？：") {
		return false
	}
	for i := 1; i < len(lines); i++ {
		if !continuesHeading(lines[i-1], lines[i]) {
			return false
		}
	}
	return !endsWithAny(lines[len(lines)-1], ".!?:。！？：")
}

func endsWithAny(s, chars string) bool {
	r := []rune(s)
	return len(r) > 0 && strings.ContainsRune(chars, r[len(r)-1])
}

func leadingSpaces(raw string) int {
	n := 0
	for _, r := range raw {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

// continuesHeading reports whether next is a lowercase wrapped continuation of a heading row that did not end a sentence.
func continuesHeading(prev, next string) bool {
	if prev == "" || next == "" {
		return false
	}
	prevRunes := []rune(prev)
	if strings.ContainsRune(".!?:。！？：", prevRunes[len(prevRunes)-1]) {
		return false
	}
	return unicode.IsLower([]rune(next)[0])
}

// commandPromptRE is the first row of a permission prompt for a shell command.
var commandPromptRE = lazyre.New(`^(Bash|PowerShell) command\b`)

// borderlessCommand reads the consecutive pipe rows immediately under the heading. A blank or description row
// separates them from any warning. Dashed prompts use their rules to delimit the command.
func borderlessCommand(rows []string) (cmd []string, n int) {
	for ; n < len(rows); n++ {
		t := strings.TrimSpace(rows[n])
		if t == "" && len(cmd) == 0 {
			continue
		}
		row, ok := strings.CutPrefix(t, "│")
		if !ok {
			row, ok = strings.CutPrefix(t, "|")
		}
		if !ok {
			break
		}
		cmd = append(cmd, strings.TrimPrefix(row, " "))
	}
	if len(cmd) > 0 && slices.ContainsFunc(rows[n:], func(l string) bool { return isDashedRule(strings.TrimSpace(l)) }) {
		return nil, 0
	}
	return cmd, n
}

// command is the box a permission prompt draws a command in: its rows, the widest rule line seen across its boxes
// (the pane's, for wrap reconstruction), and the active box's opening net dash width.
type command struct {
	rows      []string
	width     int
	openWidth int
	rule      rune
	open      bool
}

type dashedRuleInfo struct {
	rowIdx, width, lineWidth int
	rule                     rune
}

// dashedRule reports the uniform dash rune and net dash width of a trimmed rule row made of 8 or more identical dash
// runes. Mixed rows (such as `╌-------` or `-------╌`) return false so they stay ordinary command text.
func dashedRule(t string) (rune, int, bool) {
	var want rune
	n := 0
	for _, r := range t {
		if n == 0 {
			if !strings.ContainsRune("╌┄┈╍┅┉-", r) {
				return 0, 0, false
			}
			want = r
		} else if r != want {
			return 0, 0, false
		}
		n++
	}
	return want, n, n >= 8
}

func isDashedRule(t string) bool {
	_, _, ok := dashedRule(t)
	return ok
}

// canCloseWidth checks net-width compatibility for a box opened at openWidth: ±4 columns at >= 20 cols, scaling down
// to ±0 at width 8 so narrow inner dividers stay command text and much wider rules do not close a narrower box.
func canCloseWidth(openWidth, closeWidth int) bool {
	m := min(4, max(0, (openWidth-8)/3))
	return closeWidth >= openWidth-m && closeWidth <= openWidth+m
}

func scanDashedRules(rows []string) []dashedRuleInfo {
	var rules []dashedRuleInfo
	for i, l := range rows {
		if r, w, ok := dashedRule(strings.TrimSpace(l)); ok {
			rules = append(rules, dashedRuleInfo{rowIdx: i, rule: r, width: w, lineWidth: displayWidth(strings.TrimRightFunc(l, unicode.IsSpace))})
		}
	}
	return rules
}

// buildCanCloseSuffix reports for each rule index i whether rules[i:] can be partitioned into closed dashed boxes.
func buildCanCloseSuffix(rules []dashedRuleInfo) []bool {
	m := len(rules)
	suffix := make([]bool, m+1)
	suffix[m] = true
	for i := m - 1; i >= 0; i-- {
		for j := i + 1; j < m; j++ {
			if suffix[j+1] && rules[j].rule == rules[i].rule && canCloseWidth(rules[i].width, rules[j].width) {
				suffix[i] = true
				break
			}
		}
	}
	return suffix
}

func hasLaterBalancedClose(rules []dashedRuleInfo, suffix []bool, from int, rule rune, openWidth int) bool {
	for j := from; j < len(rules); j++ {
		if suffix[j+1] && rules[j].rule == rule && canCloseWidth(openWidth, rules[j].width) {
			return true
		}
	}
	return false
}

// text is the command with the rows the terminal wrapped joined back: a row was wrapped when the next row's first
// word would not have fitted after it (Claude Code 2.1.322 fills a box row up to the rule's width less 2, its " │ "
// included, and breaks between words), otherwise the command has a line break there. A word too long for a row is
// broken inside it, and gets a space where it was broken. For showing it, and for telling whether it is the command a
// hook waits on (hooks.ActiveAsks.Replaced); Rev leaves out all white space.
func (c command) text() string {
	var b strings.Builder
	for i, r := range c.rows {
		if i > 0 {
			prev := c.rows[i-1]
			next, _, _ := strings.Cut(r, " ")
			if prev != "" && r != "" && displayWidth(" │ "+prev)+1+displayWidth(next) > c.width-2 {
				b.WriteByte(' ')
			} else {
				b.WriteByte('\n')
			}
		}
		b.WriteString(r)
	}
	return strings.Trim(b.String(), "\n")
}

// displayWidth is how many columns s takes in a terminal: two for wide (CJK) characters.
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		if cjk(r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// hash sets Rev from what the dialog asks (asked: its question and detail rows, in screen order) and offers, and
// window: where a scrolled list's rows sit in it (the /rewind list's "↑ 1 more"), so the same rows one step further
// down are another dialog. window is shown nowhere. Rev leaves out all white space: the same dialog redrawn at another
// width (the pane resized) wraps its question and its options' details at other places, and an option's long label
// onto its detail row. Before #5538 that was another revision, and an answer to a card made before the resize was
// refused.
func hash(d *Dialog, asked, window string) {
	hashWithLegacy(d, asked, d.Question, d.Detail, window)
}

// hashWithLegacy sets Rev from what the dialog asks (asked: its question and detail rows, in screen order) and offers, and
// window: where a scrolled list's rows sit in it (the /rewind list's "↑ 1 more"), so the same rows one step further
// down are another dialog. window is shown nowhere. Rev leaves out all white space in prose: the same dialog redrawn at
// another width (the pane resized) wraps its question and its options' details at other places, and an option's long label
// onto its detail row. Before #5538 that was another revision, and an answer to a card made before the resize was
// refused. A shell command keeps its token-separating spaces in a separate segment: squashing them made `rm -r f/` and
// `rm -rf /` share a revision, so an old card could answer a different command. That squashed formula is not accepted
// as a fallback; LegacyRev stays the pre-#5538 formula for older hubs.
func hashWithLegacy(d *Dialog, asked, legacyQuestion, legacyDetail, window string) {
	d.Rev = revisionHash(d, asked, window)
	legacyHash(d, legacyQuestion, legacyDetail, window)
}

func revisionHash(d *Dialog, asked, window string) string {
	h := sha256.New()
	h.Write([]byte(squash(d.Header) + "\x00" + stoppedClocks(squash(asked))))
	if d.Command != "" {
		h.Write([]byte("\x00" + commandRev(d.Command)))
	}
	if window != "" {
		h.Write([]byte("\x00" + window))
	}
	for _, o := range d.Options {
		label := o.Label
		if o.Kind == KindTypeSomething { // its label is what is typed into it until it is read back as Text
			label = o.Kind
		}
		h.Write([]byte("\x00" + o.Key + "\x00" + squash(label+o.Detail)))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// commandRev keeps a shell command's real line breaks and the whitespace that
// is meaningful inside quotes or escaped, while collapsing unquoted runs of
// whitespace to one separator. The pane's own line wraps arrive already joined
// with a single space (command.text), so a command redrawn at another width
// keeps one revision; `echo a` / `echo b` on separate lines stays distinct from
// `echo a echo b`, and quoted spaces are not squashed away.
func commandRev(command string) string {
	var b strings.Builder
	for i, line := range strings.Split(command, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeCommandRevLine(&b, line)
	}
	return b.String()
}

// writeCommandRevLine normalizes one command line without touching quoted or
// escaped whitespace.
func writeCommandRevLine(b *strings.Builder, line string) {
	var quote rune
	escaped := false
	pendingSpace := false
	started := false
	flushSpace := func() {
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
	}
	for _, r := range line {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
			started = true
		case quote != 0:
			if r == '\\' && quote == '"' {
				escaped = true
			} else if r == quote {
				quote = 0
			}
			b.WriteRune(r)
			started = true
		case r == '\\':
			flushSpace()
			b.WriteRune(r)
			escaped = true
			started = true
		case r == '\'' || r == '"':
			flushSpace()
			quote = r
			b.WriteRune(r)
			started = true
		case unicode.IsSpace(r):
			if started {
				pendingSpace = true
			}
		default:
			flushSpace()
			b.WriteRune(r)
			started = true
		}
	}
}

// countdownClockRE is the clock of Claude Code's countdown (deadlineRE) in what a dialog asks, white space squashed out:
// "willautomaticallyblockthisrequestin1:58". Only a few letters may stand between the verb and "in", so a clock further on
// in a command is not one.
var countdownClockRE = lazyre.New(`(?i)(willautomatically(?:block|deny|allow|approve|accept|reject).{0,24}?in)\d+:\d{2}`)

// stoppedClocks is asked (squashed) with the clock of every countdown in it stopped. describe keeps the countdown out of
// what is asked; a row of it read as anything else (a layout describe does not know yet) would move Rev every second, and
// every answer would be refused until the countdown answered for the user (#5265, #23309). Only the clock is left out:
// the rest of the row is compared as before, and a dialog without a countdown hashes as it always has.
func stoppedClocks(asked string) string {
	return countdownClockRE.ReplaceAllString(asked, "${1}-:--")
}

// legacyHash sets LegacyRev: Rev as hubs and nodes before #5538 compute it, wrapped rows and all.
func legacyHash(d *Dialog, question, detail, window string) {
	h := sha256.New()
	h.Write([]byte(d.Header + "\x00" + question + "\x00" + detail))
	if window != "" {
		h.Write([]byte("\x00" + window))
	}
	for _, o := range d.Options {
		label := o.Label
		if o.Kind == KindTypeSomething { // its label is what is typed into it until it is read back as Text
			label = o.Kind
		}
		h.Write([]byte("\x00" + o.Key + "\x00" + label + "\x00" + o.Detail))
	}
	d.LegacyRev = hex.EncodeToString(h.Sum(nil))[:12]
}

// The countdown Claude Code adds when it will answer for the user (auto mode: "⚠ Claude Code will automatically
// block this request in 1:59, to avoid holding up an unattended session"; earlier builds say deny).
var (
	deadlineRE = lazyre.New(`(?i)^⚠?\s*.*\bwill automatically (block|deny|allow|approve|accept|reject)\b.*\bin (\d+):(\d{2})\b`)
	// deadlineEndRE ends its sentence.
	deadlineEndRE = lazyre.New(`(?i)(\bunattended session|\.)$`)
)

// deadlineRows reads the countdown from the first of rows, the rows of it a narrow pane wrapped it onto with it: its
// text, and how many rows it takes (0: rows[0] does not start one). It ends where its sentence does (a wider pane may
// leave only "session" on its last row, which is still the countdown), else at a blank row, a box or the question.
func deadlineRows(rows []string) (string, int) {
	first := strings.TrimSpace(rows[0])
	if !strings.HasPrefix(first, "⚠") && !strings.Contains(strings.ToLower(first), "will automatically") {
		return "", 0
	}
	var parts []string
	for n, l := range rows[:min(len(rows), 4)] {
		t := strings.TrimSpace(l)
		if n > 0 && (t == "" || isRule(t) || isDashedRule(t) || strings.HasPrefix(t, "⚠") ||
			strings.HasPrefix(t, "│") || strings.HasPrefix(t, "|") || strings.ContainsAny(t, "?？")) {
			break
		}
		parts = append(parts, t)
		if j := joinWrapped(parts); deadlineRE.MatchString(j) && deadlineEndRE.MatchString(j) {
			return strings.TrimSpace(strings.TrimPrefix(j, "⚠")), len(parts)
		}
	}
	if j := joinWrapped(parts); deadlineRE.MatchString(j) {
		return strings.TrimSpace(strings.TrimPrefix(j, "⚠")), len(parts)
	}
	return "", 0
}

// deadlineAction is what the countdown in text does when it runs out (DeadlineDeny, DeadlineAllow).
func deadlineAction(text string) string {
	m := deadlineRE.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	switch strings.ToLower(m[1]) {
	case "allow", "approve", "accept":
		return DeadlineAllow
	}
	return DeadlineDeny
}

// deadlineSeconds is how long the countdown in text has left.
func deadlineSeconds(text string) int {
	m := deadlineRE.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	min, _ := strconv.Atoi(m[2])
	sec, _ := strconv.Atoi(m[3])
	return min*60 + sec
}

// joinWrapped puts rows the terminal wrapped back into one text: no space where a row ends inside CJK text.
func joinWrapped(rows []string) string {
	var b strings.Builder
	var last rune
	for _, r := range rows {
		if r == "" {
			continue
		}
		next := []rune(r)[0]
		if b.Len() > 0 && !(cjk(last) || cjk(next)) {
			b.WriteByte(' ')
		}
		b.WriteString(r)
		rs := []rune(r)
		last = rs[len(rs)-1]
	}
	return b.String()
}

func cjk(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) ||
		(r >= 0x3000 && r <= 0x303f) || (r >= 0xff00 && r <= 0xffef)
}

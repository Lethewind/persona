package proto

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// secret.run: the commands the user approved on the password card, run by the target computer's node. The default
// delivers their typed password only to sudo -S stdin; explicit env delivery uses PERSONA_SECRET instead
// (docs/protocol/protocol.md "hub ↔ node", docs/assistant/assistant.md "Password card").

// MethodSecretRun is the node method.
const MethodSecretRun = "secret.run"

// SecretRunTool is the assistant's tool, and the tool name of its password card: only that tool makes such a card.
const SecretRunTool = "secret_run"

// Limits on a run, the same for the tool that asks it and the node that runs it.
const (
	SecretRunMaxCommands   = 5
	SecretRunMaxCommandLen = 1000 // characters
	SecretRunMaxPassword   = 4096 // bytes
	SecretRunMaxTimeout    = 30 * time.Minute
)

// SecretRunPath is the PATH the commands run with: a sudo (or anything else) earlier in the user's own PATH is not
// what runs; other tools need their absolute paths.
const SecretRunPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// Delivery is omitted or stdin for the original sudo -S-only contract. Env is an explicit one-off opt-in that puts the
// password in each approved command's own environment, never in its arguments.
const (
	SecretRunDeliveryStdin = "stdin"
	SecretRunDeliveryEnv   = "env"
	SecretRunEnvironment   = "PERSONA_SECRET"
)

// CodeSecretRunEnvElsewhere refuses an env approval from a client that did not prove it rendered the env warning.
const CodeSecretRunEnvElsewhere = "secret_run_env_elsewhere"

// SecretRunEnvInteraction reports whether ix explicitly requests environment delivery. Older specialized clients
// ignore the field and suppress Summary when commands exist, so the hub and manager must not let them approve it
// blindly (their ordinary sudo-looking card cannot give informed consent).
func SecretRunEnvInteraction(ix Interaction) bool {
	if ix.ToolName != SecretRunTool {
		return false
	}
	var input struct {
		Delivery string `json:"delivery"`
	}
	_ = json.Unmarshal(ix.ToolInput, &input)
	return input.Delivery == SecretRunDeliveryEnv
}

// SecretRunParams are secret.run's params. Check alone asks whether the node can run one at all (nothing runs).
type SecretRunParams struct {
	Check    bool     `json:"check,omitempty"`
	Commands []string `json:"commands,omitempty"`
	Delivery string   `json:"delivery,omitempty"`
	// Password is base64 in JSON. Whoever builds or decodes it zeroes the slice once the call is over.
	Password  []byte `json:"password,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"` // for the whole run
}

// SecretRunAnswer is secret.run's answer to a run: one result per command that ran, in order. The commands after the
// first that fails, times out or cannot start are left out: they did not run.
type SecretRunAnswer struct {
	Results []SecretRunResult `json:"results"`
}

// SecretRunResult is one command's outcome.
type SecretRunResult struct {
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"` // -1: killed (timed out) or never started
	TimedOut bool   `json:"timed_out"`
	// Output is stdout and stderr together, clipped to its end (Truncated when clipped). When it held the password,
	// none of it comes back (OutputWithheld): where a masked password sits could give a weak one away.
	Output         string `json:"output"`
	Truncated      bool   `json:"truncated"`
	OutputWithheld bool   `json:"output_withheld"`
}

// SecretRunCommandProblem is why command cannot go on a password card, "" when it can. v1 commands are one non-empty
// line of printable ASCII (0x20–0x7E) of at most SecretRunMaxCommandLen characters, so the card shows exactly what
// runs: no control character, no invisible one (a zero-width space in a file name), no look-alike letter or space.
func SecretRunCommandProblem(command string) string {
	if strings.TrimSpace(command) == "" {
		return "it is empty"
	}
	for i, r := range command { // until the first character outside ASCII, i counts characters
		if r < 0x20 || r > 0x7e {
			return fmt.Sprintf("character %d is %U, and only printable ASCII (letters, digits, punctuation, spaces) can go on the card", i+1, r)
		}
	}
	if len(command) > SecretRunMaxCommandLen {
		return fmt.Sprintf("it is longer than %d characters", SecretRunMaxCommandLen)
	}
	return ""
}

// SecretRunPurposeShows: text reads on the card as it is: no control character (Cc), format character (Cf: zero
// width, bidirectional overrides), line or paragraph separator (Zl, Zp), private-use (Co) or unassigned (Cn) code
// point, and valid UTF-8.
func SecretRunPurposeShows(text string) bool {
	for _, r := range text {
		if r == utf8.RuneError || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co, unicode.Cn) {
			return false
		}
	}
	return true
}

// ---- sudo -S ----

// SecretRunSudo is how a command runs sudo where a command starts: first, after an operator, and after NAME=value
// assignments or a word in secretRunCommandPrefix. A sudo anywhere else is an argument (which sudo, echo sudo). It is
// a convenience reading, not a parser: a sudo it cannot see (inside sh -c '…', behind an alias) is not counted.
type SecretRunSudo struct {
	Calls        int  // sudo calls
	WithoutStdin bool // one of them has neither -S nor --stdin among its options
	AfterPipe    bool // one of them reads a pipe (… | sudo), not the password
}

// GetsPassword: the command's stdin carries the password: it runs one sudo -S, not after a pipe. Any other command
// gets an empty stdin.
func (s SecretRunSudo) GetsPassword() bool { return s.Calls == 1 && !s.WithoutStdin && !s.AfterPipe }

// SecretRunSudoOf reads how command runs sudo.
func SecretRunSudoOf(command string) SecretRunSudo {
	var s SecretRunSudo
	secretRunSudoScan(command, false, &s, 0)
	return s
}

const secretRunMaxSubstDepth = 32

type casePhase uint8

const (
	caseNone casePhase = iota
	caseWord
	caseIn
	casePatternStart
	casePattern
	caseBody
)

type pipedGroup struct {
	kind  byte // '(', '{', 'i' (if), 'l' (while/until/for), 'c' (case)
	piped bool
	phase casePhase // non-zero only when kind == 'c'
}

func secretRunSudoScan(command string, inheritedPiped bool, s *SecretRunSudo, depth int) {
	if depth > secretRunMaxSubstDepth {
		return
	}
	words := secretRunShellWords(command)
	var groups []pipedGroup
	basePiped := inheritedPiped
	start, piped := true, basePiped
	pushGroup := func(kind byte) {
		groups = append(groups, pipedGroup{kind: kind, piped: piped})
		basePiped = piped
	}
	popGroup := func(kind byte) {
		for k := len(groups) - 1; k >= 0; k-- {
			if groups[k].kind == kind {
				groups = groups[:k]
				break
			}
		}
		if len(groups) > 0 {
			basePiped = groups[len(groups)-1].piped
		} else {
			basePiped = inheritedPiped
		}
		piped = basePiped
	}
	topCase := func() *pipedGroup {
		if len(groups) > 0 && groups[len(groups)-1].kind == 'c' {
			return &groups[len(groups)-1]
		}
		return nil
	}
	scanSubs := func(subs []string) {
		for _, sub := range subs {
			secretRunSudoScan(sub, piped, s, depth+1)
		}
	}
	for i := 0; i < len(words); i++ {
		w := words[i]
		if cg := topCase(); cg != nil && cg.phase != caseBody {
			switch cg.phase {
			case caseWord:
				if !w.op && !w.redir {
					scanSubs(w.subs)
					cg.phase = caseIn
					continue
				}
			case caseIn:
				if !w.op && !w.redir {
					scanSubs(w.subs)
					if !w.quoted && w.text == "in" {
						cg.phase = casePatternStart
					}
					continue
				}
			case casePatternStart:
				if w.op {
					switch w.text {
					case "(":
						cg.phase = casePattern
						continue
					case ")":
						cg.phase = caseBody
						start, piped = true, basePiped
						continue
					}
				} else if !w.redir {
					if !w.quoted && w.text == "esac" {
						popGroup('c')
						start = false
						continue
					}
					scanSubs(w.subs)
					cg.phase = casePattern
					continue
				}
			case casePattern:
				if w.op {
					switch w.text {
					case "|":
						continue
					case ")":
						cg.phase = caseBody
						start, piped = true, basePiped
						continue
					}
				} else if !w.redir {
					scanSubs(w.subs)
					continue
				}
			}
		}
		switch {
		case w.redir:
			if i+1 < len(words) && !words[i+1].op && !words[i+1].redir {
				scanSubs(words[i+1].subs)
				i++ // skip the redirection target without changing command-start or pipe state
			}
		case w.op:
			switch w.text {
			case "(":
				pushGroup('(')
				start = true
			case ")":
				popGroup('(')
				start = false
			case "|":
				start, piped = true, true
			case ";;":
				if cg := topCase(); cg != nil {
					cg.phase = casePatternStart
					start, piped = false, basePiped
				} else {
					start, piped = true, basePiped
				}
			default:
				start, piped = true, basePiped
			}
		default:
			scanSubs(w.subs)
			if !start {
				continue
			}
			if !w.quoted {
				switch w.text {
				case "{":
					pushGroup('{')
					continue
				case "}":
					popGroup('{')
					start = false
					continue
				case "if":
					pushGroup('i')
					continue
				case "fi":
					popGroup('i')
					start = false
					continue
				case "while", "until":
					pushGroup('l')
					continue
				case "for":
					pushGroup('l')
					start = false
					continue
				case "done":
					popGroup('l')
					start = false
					continue
				case "case":
					groups = append(groups, pipedGroup{kind: 'c', piped: piped, phase: caseWord})
					basePiped = piped
					start = false
					continue
				case "esac":
					popGroup('c')
					start = false
					continue
				}
			}
			switch {
			case path.Base(w.text) == "sudo":
				s.Calls++
				s.WithoutStdin = s.WithoutStdin || !sudoReadsStdin(words[i+1:])
				s.AfterPipe = s.AfterPipe || piped
				start = false
			case !w.quoted && secretRunCommandPrefix[w.text] || w.assignable:
			default:
				start = false
			}
		}
	}
}

// secretRunCommandPrefix are the words after which a command still starts: reserved words and commands that run the
// next one.
var secretRunCommandPrefix = map[string]bool{"!": true, "{": true, "if": true, "then": true, "else": true, "elif": true,
	"while": true, "until": true, "do": true, "command": true, "env": true, "exec": true, "nohup": true, "time": true}

// shellAssignment: w is NAME=value.
func shellAssignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	if !ok || name == "" {
		return false
	}
	for i, c := range name {
		if c != '_' && !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || i > 0 && '0' <= c && c <= '9') {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// shellWord is a word of a one-line shell command: quotes removed (quoted when any part of it was quoted or escaped),
// a command-separating operator (; ;; & | && || ( )), or a redirection operator (< > >> >| >& <& <> << <<-).
type shellWord struct {
	text       string
	quoted     bool
	assignable bool
	op         bool
	redir      bool
	subs       []string
}

// secretRunShellWords splits command into words and operators, well enough to find the sudo it calls.
func secretRunShellWords(command string) []shellWord {
	var out []shellWord
	var cur strings.Builder
	var subs []string
	inWord, quoted, seenEq, quotedBeforeEq := false, false, false, false
	flush := func() {
		if inWord {
			text := cur.String()
			out = append(out, shellWord{
				text:       text,
				quoted:     quoted,
				assignable: seenEq && !quotedBeforeEq && shellAssignment(text),
				subs:       subs,
			})
		}
		cur.Reset()
		subs = nil
		inWord, quoted, seenEq, quotedBeforeEq = false, false, false, false
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == ' ' || c == '\t':
			flush()
		case c == '#' && !inWord:
			return out
		case c == '<' || c == '>':
			if inWord && !quoted && len(subs) == 0 && isDigits(cur.String()) {
				// POSIX IO_NUMBER (e.g. 2>/dev/null, 2>&1) attaches to the redirection, not command args.
				cur.Reset()
				inWord, seenEq, quotedBeforeEq = false, false, false
			} else {
				flush()
			}
			end := i + 1
			if end < len(command) {
				next := command[end]
				if next == c || next == '&' || (c == '>' && next == '|') || (c == '<' && next == '>') {
					end++
					if c == '<' && next == '<' && end < len(command) && command[end] == '-' {
						end++
					}
				}
			}
			out = append(out, shellWord{text: command[i:end], redir: true})
			i = end - 1
		case (c == '&' || c == '|' || c == ';') && i+1 < len(command) && command[i+1] == c:
			flush()
			out = append(out, shellWord{text: command[i : i+2], op: true})
			i++
		case strings.IndexByte(";&|()", c) >= 0:
			flush()
			out = append(out, shellWord{text: string(c), op: true})
		case c == '$' && i+1 < len(command) && command[i+1] == '(':
			inner, end := extractParenSubst(command, i+1)
			subs = append(subs, inner)
			inWord = true
			if !seenEq {
				quotedBeforeEq = true
			}
			i = end
		case c == '`':
			inner, end := extractBacktickSubst(command, i, false)
			subs = append(subs, inner)
			inWord = true
			if !seenEq {
				quotedBeforeEq = true
			}
			i = end
		case c == '\\' && i+1 < len(command):
			i++
			cur.WriteByte(command[i])
			inWord, quoted = true, true
			if !seenEq {
				quotedBeforeEq = true
			}
		case c == '\'':
			end := strings.IndexByte(command[i+1:], '\'')
			if end < 0 {
				end = len(command) - i - 1
			}
			cur.WriteString(command[i+1 : i+1+end])
			i += end + 1
			inWord, quoted = true, true
			if !seenEq {
				quotedBeforeEq = true
			}
		case c == '"':
			if !seenEq {
				quotedBeforeEq = true
			}
			j := i + 1
			for j < len(command) && command[j] != '"' {
				switch {
				case command[j] == '\\' && j+1 < len(command):
					next := command[j+1]
					if next == '$' || next == '`' || next == '"' || next == '\\' {
						cur.WriteByte(next)
					} else {
						cur.WriteByte('\\')
						cur.WriteByte(next)
					}
					j += 2
				case command[j] == '$' && j+1 < len(command) && command[j+1] == '(':
					inner, end := extractParenSubst(command, j+1)
					subs = append(subs, inner)
					j = end + 1
				case command[j] == '`':
					inner, end := extractBacktickSubst(command, j, true)
					subs = append(subs, inner)
					j = end + 1
				default:
					cur.WriteByte(command[j])
					j++
				}
			}
			i = j
			inWord, quoted = true, true
		default:
			if c == '=' && !seenEq {
				seenEq = true
			}
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return out
}

// extractParenSubst extracts the inner command of $(...) starting at the opening '(' index, returning the inner text
// and the index of the matching ')' (or the last byte of s if unclosed).
func extractParenSubst(s string, open int) (string, int) {
	depth := 1
	for i := open + 1; i < len(s); {
		switch s[i] {
		case '\\':
			i += 2
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return s[open+1:], len(s) - 1
			}
			i += end + 2
		case '"':
			i = scanDoubleQuotedEnd(s, i) + 1
		case '`':
			_, end := extractBacktickSubst(s, i, false)
			i = end + 1
		case '(':
			depth++
			i++
		case ')':
			depth--
			if depth == 0 {
				return s[open+1 : i], i
			}
			i++
		default:
			i++
		}
	}
	return s[open+1:], len(s) - 1
}

// scanDoubleQuotedEnd returns the index of the closing '"' matching s[open], respecting backslash escapes and nested
// command substitutions inside double quotes.
func scanDoubleQuotedEnd(s string, open int) int {
	for i := open + 1; i < len(s); {
		switch {
		case s[i] == '"':
			return i
		case s[i] == '\\':
			i += 2
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '(':
			_, end := extractParenSubst(s, i+1)
			i = end + 1
		case s[i] == '`':
			_, end := extractBacktickSubst(s, i, true)
			i = end + 1
		default:
			i++
		}
	}
	return len(s) - 1
}

// extractBacktickSubst extracts and unescapes the inner command of `...` starting at the opening '`' index.
func extractBacktickSubst(s string, open int, inDoubleQuotes bool) (string, int) {
	var b strings.Builder
	for i := open + 1; i < len(s); {
		if s[i] == '`' {
			return b.String(), i
		}
		if s[i] == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '$' || next == '`' || next == '\\' || (inDoubleQuotes && next == '"') {
				b.WriteByte(next)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), len(s) - 1
}

// sudoArgShort / sudoArgLong are sudo's options that take an argument: in a cluster of short options the rest of it
// is the argument, else (and for a long one without =) the next word.
const sudoArgShort = "CDRTUcghprtu"

var sudoArgLong = map[string]bool{"--chdir": true, "--chroot": true, "--close-from": true, "--command-timeout": true,
	"--group": true, "--host": true, "--login-class": true, "--other-user": true, "--prompt": true, "--role": true,
	"--type": true, "--user": true}

// sudoReadsStdin: the options at the start of words (what follows a sudo) include -S, a short cluster with S, or --stdin.
func sudoReadsStdin(words []shellWord) bool {
	wantArg := false
	for i := 0; i < len(words); i++ {
		if words[i].redir {
			if i+1 < len(words) && !words[i+1].op && !words[i+1].redir {
				i++
			}
			continue
		}
		if words[i].op {
			return false
		}
		if wantArg {
			wantArg = false
			continue
		}
		w := words[i].text
		if w == "--" || w == "-" || !strings.HasPrefix(w, "-") {
			return false
		}
		if strings.HasPrefix(w, "--") {
			name, _, hasValue := strings.Cut(w, "=")
			if name == "--stdin" && !hasValue {
				return true
			}
			if sudoArgLong[name] && !hasValue {
				wantArg = true
			}
			continue
		}
		for j := 1; j < len(w); j++ {
			if w[j] == 'S' {
				return true
			}
			if strings.IndexByte(sudoArgShort, w[j]) >= 0 {
				if j == len(w)-1 {
					wantArg = true // its argument is the next non-redirection word
				}
				break
			}
		}
	}
	return false
}

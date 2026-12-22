package writeboundary

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (c *shellCheck) fileCommand(command string, args []shellWord, state *shellState) {
	if command == "sed" {
		c.sed(args, state)
		return
	}
	short, valuedShort, long, valuedLong := fileCommandOptions(command)
	paths, ok := fileOperandsWithArgs(args, short, valuedShort, long, valuedLong)
	if !ok {
		c.refuse("unverified shell file command", command)
		return
	}
	switch command {
	case "mv", "cp":
		c.transfer(command, args, paths, state)
	default:
		for _, path := range paths {
			c.writeTarget(state, path, command == "mkdir", command == "tee")
		}
	}
}

func fileCommandOptions(command string) (short, valuedShort string, long, valuedLong []string) {
	switch command {
	case "tee":
		return "ai", "", []string{"--append", "--ignore-interrupts"}, nil
	case "touch":
		return "amc", "dtr", []string{"--no-create"}, []string{"--date", "--reference"}
	case "mkdir":
		return "pv", "m", []string{"--parents", "--verbose"}, []string{"--mode"}
	case "rm":
		return "fdiIrRv", "", []string{"--force", "--recursive", "--interactive", "--verbose", "--one-file-system", "--preserve-root", "--dir"}, nil
	case "rmdir":
		return "v", "", []string{"--verbose", "--ignore-fail-on-non-empty"}, nil
	case "cp":
		return "aPfinprRuv", "", []string{"--archive", "--force", "--interactive", "--no-clobber", "--recursive", "--verbose", "--update", "--no-dereference", "--remove-destination"}, nil
	case "mv":
		return "finuv", "", []string{"--force", "--interactive", "--no-clobber", "--verbose", "--update"}, nil
	default:
		return "", "", nil, nil
	}
}

// fileOperandsWithArgs additionally accepts valued long options in valuedLong
// (either inline, e.g. --key=2,2, or consuming the next argument).
func fileOperandsWithArgs(args []shellWord, short, valuedShort string, long, valuedLong []string) ([]shellWord, bool) {
	var paths []shellWord
	options := true
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word.dynamic {
			return nil, false
		}
		if options && strings.HasPrefix(word.text, "-") && word.text != "-" {
			if word.text == "--" {
				options = false
			} else if strings.HasPrefix(word.text, "--") {
				flag, val, inline := strings.Cut(word.text, "=")
				if !inline && slices.Contains(long, flag) {
					continue
				}
				if slices.Contains(valuedLong, flag) {
					if inline {
						if val == "" {
							return nil, false
						}
						continue
					}
					if i+1 >= len(args) || args[i+1].dynamic {
						return nil, false
					}
					i++
					continue
				}
				return nil, false
			} else {
				flags := word.text[1:]
				for j := 0; j < len(flags); j++ {
					ch := flags[j]
					if strings.IndexByte(short, ch) >= 0 {
						continue
					}
					if strings.IndexByte(valuedShort, ch) >= 0 {
						if j+1 == len(flags) {
							if i+1 >= len(args) || args[i+1].dynamic {
								return nil, false
							}
							i++
						}
						break
					}
					return nil, false
				}
			}
		} else {
			paths = append(paths, word)
		}
	}
	return paths, true
}

func cpRecursive(args []shellWord) bool {
	for _, arg := range args {
		if arg.text == "--" {
			break
		}
		if arg.text == "--recursive" || arg.text == "--archive" {
			return true
		}
		if strings.HasPrefix(arg.text, "-") && !strings.HasPrefix(arg.text, "--") && strings.ContainsAny(arg.text[1:], "rRa") {
			return true
		}
	}
	return false
}

func (c *shellCheck) existingTreeSafe(root string) bool {
	info, err := os.Lstat(root)
	if err != nil {
		return os.IsNotExist(err)
	}
	if !info.IsDir() {
		return true
	}
	const maxEntries = 1024
	count := 0
	safe := true
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			safe = false
			return filepath.SkipAll
		}
		count++
		if count > maxEntries {
			safe = false
			return filepath.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if _, ok := c.writablePath(filepath.Dir(p), p, false); !ok {
				safe = false
				return filepath.SkipAll
			}
			return nil
		}
		if !d.IsDir() {
			info, infoErr := d.Info()
			if infoErr != nil || !info.Mode().IsRegular() || !singleFileLink(info) {
				safe = false
				return filepath.SkipAll
			}
		}
		return nil
	})
	return err == nil && safe
}

func (c *shellCheck) transfer(command string, args, paths []shellWord, state *shellState) {
	if len(paths) < 2 {
		c.refuse("unverified shell file command", command)
		return
	}
	recursive := command == "cp" && cpRecursive(args)
	target := paths[len(paths)-1]
	for _, cwd := range state.cwds {
		dir, ok := c.writablePath(cwd, target.text, true)
		if !ok {
			c.refuse("shell write outside writable roots", target.text)
			return
		}
		info, err := os.Stat(dir)
		isDir := err == nil && info.IsDir()
		for _, source := range paths[:len(paths)-1] {
			if command == "mv" {
				c.writeTarget(state, source, false, false)
			}
			if isDir {
				if recursive && len(source.text) > 0 && os.IsPathSeparator(source.text[len(source.text)-1]) && !c.existingTreeSafe(dir) {
					c.refuse("shell write outside writable roots", target.text)
					return
				}
				dest := dir + string(filepath.Separator) + filepath.Base(source.text)
				resolved, ok := c.writablePath(cwd, dest, false)
				if !ok || (recursive && !c.existingTreeSafe(resolved)) {
					c.refuse("shell write outside writable roots", dest)
					return
				}
			} else {
				resolved, ok := c.writablePath(cwd, target.text, false)
				if !ok || (recursive && !c.existingTreeSafe(resolved)) {
					c.refuse("shell write outside writable roots", target.text)
					return
				}
			}
		}
	}
}

// Restrict scripts to printing, deleting, quitting, line-number printing (=), transliteration (y),
// substitution using a common delimiter (/|#@:,) without e/w flags, and semicolon-chained or {}-grouped
// combinations of them. Sed's read/write/execute language is distinct from the outer shell AST.
func isInertSedScript(script string) bool {
	if strings.ContainsAny(script, "\r\n") {
		return false
	}
	p := sedParser{s: script}
	return p.parseList(false, 0) && p.pos == len(p.s)
}

const (
	sedSafeDelims = "/|#@:,"
	maxSedDepth   = 8
)

type sedParser struct {
	s   string
	pos int
}

func (p *sedParser) skipBlanks() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *sedParser) skipBlankAndSemicolons() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t' || p.s[p.pos] == ';') {
		p.pos++
	}
}

func (p *sedParser) parseList(inGroup bool, depth int) bool {
	if depth > maxSedDepth {
		return false
	}
	cmdCount := 0
	for {
		p.skipBlankAndSemicolons()
		if p.pos >= len(p.s) {
			return !inGroup && cmdCount > 0
		}
		if p.s[p.pos] == '}' {
			if !inGroup {
				return false
			}
			p.pos++
			return cmdCount > 0
		}
		if !p.parseCommand(depth) {
			return false
		}
		cmdCount++
		p.skipBlanks()
		if p.pos >= len(p.s) {
			return !inGroup
		}
		switch p.s[p.pos] {
		case ';':
			p.pos++
		case '}':
			if !inGroup {
				return false
			}
			p.pos++
			return true
		default:
			return false
		}
	}
}

func (p *sedParser) parseCommand(depth int) bool {
	hasAddr, ok := p.parseAddress(false)
	if !ok {
		return false
	}
	if hasAddr {
		p.skipBlanks()
		if p.pos < len(p.s) && p.s[p.pos] == ',' {
			p.pos++
			p.skipBlanks()
			second, secondOK := p.parseAddress(true)
			if !secondOK || !second {
				return false
			}
		}
		p.skipBlanks()
		if p.pos < len(p.s) && p.s[p.pos] == '!' {
			p.pos++
			p.skipBlanks()
		}
	}
	if p.pos >= len(p.s) {
		return false
	}
	switch p.s[p.pos] {
	case 'p', 'P', 'd', 'D', '=', 'n', 'N', 'h', 'H', 'g', 'G', 'x', 'z':
		p.pos++
		return true
	case 'q', 'Q':
		p.pos++
		p.skipBlanks()
		for p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
			p.pos++
		}
		return true
	case 's':
		p.pos++
		if p.pos >= len(p.s) || strings.IndexByte(sedSafeDelims, p.s[p.pos]) < 0 {
			return false
		}
		delim := p.s[p.pos]
		p.pos++
		if !p.skipRegex(delim) || !p.skipEscapedUntil(delim) {
			return false
		}
		for p.pos < len(p.s) {
			c := p.s[p.pos]
			if c != 'g' && c != 'i' && c != 'I' && c != 'm' && c != 'M' && c != 'p' && (c < '0' || c > '9') {
				break
			}
			p.pos++
		}
		return true
	case 'y':
		p.pos++
		if p.pos >= len(p.s) || strings.IndexByte(sedSafeDelims, p.s[p.pos]) < 0 {
			return false
		}
		delim := p.s[p.pos]
		p.pos++
		return p.skipEscapedUntil(delim) && p.skipEscapedUntil(delim)
	case '{':
		p.pos++
		return p.parseList(true, depth+1)
	default:
		return false
	}
}

func (p *sedParser) parseDigits() bool {
	start := p.pos
	for p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
		p.pos++
	}
	return p.pos > start
}

func (p *sedParser) parseAddress(allowRelative bool) (hasAddr, ok bool) {
	if p.pos >= len(p.s) {
		return false, true
	}
	c := p.s[p.pos]
	switch {
	case c == '$':
		p.pos++
		return true, true
	case allowRelative && (c == '+' || c == '~'):
		p.pos++
		if !p.parseDigits() {
			return false, false
		}
		return true, true
	case c >= '0' && c <= '9':
		p.parseDigits()
		if !allowRelative && p.pos < len(p.s) && p.s[p.pos] == '~' {
			p.pos++
			if !p.parseDigits() {
				return false, false
			}
		}
		return true, true
	case c == '/':
		p.pos++
		if !p.skipRegex('/') {
			return false, false
		}
		for p.pos < len(p.s) && (p.s[p.pos] == 'I' || p.s[p.pos] == 'M') {
			p.pos++
		}
		return true, true
	case c == '\\':
		if p.pos+1 >= len(p.s) || strings.IndexByte(sedSafeDelims, p.s[p.pos+1]) < 0 {
			return false, false
		}
		delim := p.s[p.pos+1]
		p.pos += 2
		if !p.skipRegex(delim) {
			return false, false
		}
		for p.pos < len(p.s) && (p.s[p.pos] == 'I' || p.s[p.pos] == 'M') {
			p.pos++
		}
		return true, true
	default:
		return false, true
	}
}

func (p *sedParser) skipRegex(delim byte) bool {
	for p.pos < len(p.s) {
		if p.s[p.pos] == '\\' {
			if p.pos+1 >= len(p.s) {
				return false
			}
			p.pos += 2
			continue
		}
		if p.s[p.pos] == '[' {
			if !p.skipBracketExpr() {
				return false
			}
			continue
		}
		if p.s[p.pos] == delim {
			p.pos++
			return true
		}
		p.pos++
	}
	return false
}

func (p *sedParser) skipBracketExpr() bool {
	// POSIX bracket expression: backslash is literal inside [...], so [\] closes at ].
	p.pos++ // consume '['
	if p.pos < len(p.s) && p.s[p.pos] == '^' {
		p.pos++
	}
	if p.pos < len(p.s) && p.s[p.pos] == ']' {
		p.pos++
	}
	for p.pos < len(p.s) {
		if p.s[p.pos] == '[' && p.pos+1 < len(p.s) {
			switch p.s[p.pos+1] {
			case ':':
				p.pos += 2
				start := p.pos
				for p.pos < len(p.s) && p.s[p.pos] >= 'a' && p.s[p.pos] <= 'z' {
					p.pos++
				}
				if p.pos == start || p.pos+1 >= len(p.s) || p.s[p.pos] != ':' || p.s[p.pos+1] != ']' {
					return false
				}
				p.pos += 2
				continue
			case '.', '=':
				return false
			}
		}
		if p.s[p.pos] == ']' {
			p.pos++
			return true
		}
		p.pos++
	}
	return false
}

func (p *sedParser) skipEscapedUntil(delim byte) bool {
	for p.pos < len(p.s) {
		if p.s[p.pos] == '\\' {
			if p.pos+1 >= len(p.s) {
				return false
			}
			p.pos += 2
			continue
		}
		if p.s[p.pos] == delim {
			p.pos++
			return true
		}
		p.pos++
	}
	return false
}

func (c *shellCheck) sed(args []shellWord, state *shellState) {
	var scripts, paths []shellWord
	inPlace, afterEnd, seenPos := false, false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic {
			c.refuse("unverified sed arguments", "sed")
			return
		}
		if !afterEnd && strings.HasPrefix(arg.text, "-") && len(arg.text) > 1 {
			if seenPos {
				// GNU sed permutes options after positional operands unless "--" precedes them,
				// which can activate -i/-e/-f or turn an earlier positional script into a target file.
				c.refuse("unverified sed arguments", "sed "+arg.text)
				return
			}
			switch {
			case arg.text == "--":
				afterEnd = true
				continue
			case arg.text == "--quiet" || arg.text == "--silent" || arg.text == "--regexp-extended" || arg.text == "--unbuffered" ||
				arg.text == "--null-data" || arg.text == "--posix" || arg.text == "--sandbox":
				continue
			case arg.text == "-e" || arg.text == "--expression":
				i++
				if i >= len(args) {
					c.refuse("unverified sed arguments", "sed "+arg.text)
					return
				}
				scripts = append(scripts, args[i])
				continue
			case strings.HasPrefix(arg.text, "--expression="):
				scripts = append(scripts, shellWord{text: strings.TrimPrefix(arg.text, "--expression=")})
				continue
			case arg.text == "--in-place" || strings.HasPrefix(arg.text, "--in-place="):
				inPlace = true
				if arg.text != "--in-place" && arg.text != "--in-place=" {
					c.refuse("unverified sed backup path", "sed "+arg.text)
					return
				}
				continue
			case strings.HasPrefix(arg.text, "--"):
				c.refuse("unverified sed arguments", "sed "+arg.text)
				return
			default:
				flags := arg.text[1:]
				for j := 0; j < len(flags); j++ {
					switch flags[j] {
					case 'n', 'E', 'r', 'u', 'z':
					case 'i':
						inPlace = true
						if j+1 < len(flags) {
							c.refuse("unverified sed backup path", "sed "+arg.text)
							return
						}
						// BSD sed may take a separate empty backup suffix. Only the empty suffix has no second write path.
						if i+1 < len(args) && args[i+1].text == "" && !args[i+1].dynamic {
							i++
						}
					case 'e':
						if j+1 < len(flags) {
							scripts = append(scripts, shellWord{text: flags[j+1:]})
						} else {
							i++
							if i >= len(args) {
								c.refuse("unverified sed arguments", "sed "+arg.text)
								return
							}
							scripts = append(scripts, args[i])
						}
						j = len(flags)
					default:
						c.refuse("unverified sed arguments", "sed "+arg.text)
						return
					}
				}
				continue
			}
		}
		seenPos = true
		if len(scripts) == 0 {
			scripts = append(scripts, arg)
		} else {
			paths = append(paths, arg)
		}
	}
	if len(scripts) == 0 || slices.ContainsFunc(scripts, func(script shellWord) bool {
		return script.dynamic || !isInertSedScript(script.text)
	}) {
		c.refuse("unverified sed script", "sed")
		return
	}
	if inPlace {
		for _, target := range paths {
			c.writeTarget(state, target, false, false)
		}
	}
}

package larkgate

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
)

// lark-cli (Feishu's official open-platform CLI, docs/plans/plan-lark-cli.md) in the assistant's Bash passes the same gate
// as ol (larkgate.go). lark-cli tells which commands write: every command's --help prints "Risk: read", "Risk: write"
// or "Risk: high-risk-write". Reads run at once; writes, and commands whose risk cannot be read, are confirmed on the
// phone with the whole command on the card. A command lark-cli does not have runs too: it changes nothing, and lark-cli
// itself tells the assistant so. `auth qrcode` only draws a URL as a QR code here, so it runs like a local download
// (#23263). Only the user may log in or out, change configuration or update lark-cli.

// LarkRisk asks lark-cli for a command's risk level ("" when it cannot say, LarkCLIMissing when lark-cli has no such
// command).
type LarkRisk func(words []string) string

// LarkCLIMissing is the risk of a command lark-cli says it does not have (larkgateport.RiskOf): run, it only fails with
// "unknown subcommand", so the gate treats it as a read.
const LarkCLIMissing = larkgateport.MissingCommand

// LarkCLIReads says a lark-cli risk level changes nothing on Feishu: a read, or a command lark-cli does not have.
func LarkCLIReads(risk string) bool { return risk == "read" || risk == LarkCLIMissing }

var (
	// lark-cli's own commands that only print: help, method schemas, the skills it carries, who is logged in.
	// Stable read commands also work when the manager has not configured CLI risk discovery, or the lookup gets no
	// answer (a wrapper on the login shell's PATH that cannot find the real lark-cli from the node's, #8389). Only an
	// unknown risk falls back here: what lark-cli reports wins. Each is "Risk: read" in lark-cli 1.0.54.
	LarkCLIKnownReads = map[string]bool{
		"docs/+fetch": true, "docs/+get": true, "docs/+read": true,
		"sheets/+cells-get": true, "sheets/+csv-get": true, "sheets/+read": true,
		"sheets/+meta": true, "sheets/+info": true, "sheets/+find": true,
		"wiki/+get": true, "wiki/+list": true, "drive/+list": true,
		"bitable/+records-list": true, "base/+records-list": true,
		"contact/+search-user": true, "im/+chat-messages-list": true, "im/+messages-search": true,
		"im/+messages-mget": true, "im/+threads-messages-list": true, "im/+chat-search": true,
	}
	// LarkCLILocalDownloads read message resources and save them to disk. The CLI rates the save a write.
	LarkCLILocalDownloads = map[string]bool{"im/+messages-resources-download": true}
	LarkCLIDownloadOutput = lazyre.New(`^(?:/tmp/)?lark-im-resources/[A-Za-z0-9_][A-Za-z0-9._-]{0,199}$`)
	LarkCLIRead           = map[string]bool{"schema": true, "skills": true, "whoami": true, "doctor": true, "help": true, "completion": true}
	LarkCLIAuthRead       = map[string]bool{"status": true, "check": true, "scopes": true, "list": true}
	LarkCLIEventRead      = map[string]bool{"list": true, "schema": true, "status": true}
	// LarkCLIRe: a lark-cli call anywhere in a command the gate cannot parse.
	LarkCLIRe = lazyre.New("(^|[\\s;&|(\"'`])(\\S*/)?lark-cli(\\s|[\"']|$)")
	// LarkCLINamed: lark-cli as a word of its own anywhere in a command, a variable's value (`L=lark-cli; $L …`)
	// included; what lets a whole-command card say it acts on Lark (wholeCommandTitle).
	LarkCLINamed = lazyre.New(`(^|[^A-Za-z0-9_.-])lark-cli([^A-Za-z0-9_.-]|$)`)
)

// IsLarkCLI sees through zsh's `=cmd` expansion (`=lark-cli …` runs the resolved path): the word still names lark-cli.
func IsLarkCLI(name string) bool {
	name = strings.TrimPrefix(name, "=")
	return name == "lark-cli" || filepath.Base(name) == "lark-cli"
}

// LarkProfileEnvName is the variable lark-cli takes its profile from when no --profile is given (lark-cli 1.0.98): the
// node sets it to lark.cli.profile in the assistant's environment (assistantLarkEnvNamed, #9123).
const LarkProfileEnvName = "LARKSUITE_CLI_PROFILE"

// LarkDownloadOpts carries local download path policy context for `lark-cli im +messages-resources-download`.
type LarkDownloadOpts struct {
	Remote      bool
	RelaxedPath bool // enabled only when policy.AllowLocalDownloadPaths && !remote && !inSpace && origin != originInbox && !guest
	Cwd         string
	Home        string
	StateDirs   []string
	SecretCheck func(rawPath, baseCwd string) bool
}

// ParseLarkCLI reads `lark-cli <words…> [flags]`: the words name the command (`im +messages-send`, `api POST
// /open-apis/…`), the flags are its input. ok is false when the gate cannot tell what the command is.
func ParseLarkCLI(args []string, risk LarkRisk, remote bool) (c LarkCall, deny string, ok bool) {
	return ParseLarkCLIWithOpts(args, risk, LarkDownloadOpts{Remote: remote})
}

// ParseLarkCLIArgs skips shell-expansion heuristics only for actual runtime argv.
func ParseLarkCLIArgs(args []string, risk LarkRisk, remote, actual bool) (c LarkCall, deny string, ok bool) {
	return ParseLarkCLIArgsWithOpts(args, risk, LarkDownloadOpts{Remote: remote}, actual)
}

func SplitLarkCLIArgs(args []string) ([]string, []string, bool) {
	return larkgateport.SplitCLIArgs(args, LarkCLIKnownBoolFlags, LarkCLIKnownValueFlags)
}

func ParseLarkCLIWithOpts(args []string, risk LarkRisk, opts LarkDownloadOpts) (c LarkCall, deny string, ok bool) {
	return ParseLarkCLIArgsWithOpts(args, risk, opts, false)
}

func ParseLarkCLIArgsWithOpts(args []string, risk LarkRisk, opts LarkDownloadOpts, actual bool) (c LarkCall, deny string, ok bool) {
	c = LarkCall{Gate: -1, CLI: true, Method: "CLI", Args: args}
	// The command words are collected with Cobra/pflag interspersed semantics: a flag may sit between the domain,
	// resource and verb (`im --as user +messages-send`), and a bare value flag consumes the next token. Stopping at
	// the first flag used to truncate the route to its domain, which let a send hide behind an interspersed flag.
	words, flags, leadingUnknown := SplitLarkCLIArgs(args)
	if leadingUnknown {
		return c, "", false // an unrecognized leading option could move or hide the command path
	}
	if !actual && (slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, "$") }) || LarkCLIDynamicFlagsUnsafe(flags)) {
		return c, "", false // a variable names the command, a sensitive flag, or a flag/positional slot: risk or actor is unknown
	}
	c.Path = "/" + strings.Join(words, "/")
	switch {
	case len(words) == 0:
		if FlagOn(flags, "-h", "--help", "-v", "--version") {
			c.Risk = "read"
			return c, "", true
		}
		return c, "", false
	case FlagOn(flags, "-h", "--help"):
		c.Risk = "read"
	case words[0] == "auth":
		if len(words) > 1 && LarkCLIAuthRead[words[1]] {
			c.Risk = "read"
			return c, "", true
		}
		if len(words) > 1 && words[1] == "qrcode" {
			// Draws a URL as a QR code on this machine: no login, no token, nothing sent (#23263).
			c.Path, c.Risk = "/auth/qrcode", "write"
			if LarkCLIQRCodeLocal(words[2:], flags, opts) {
				c.Risk = "read"
			}
			return c, "", true
		}
		return c, "lark-cli 的登录、退出和授权由他自己在 hub 所在的机器上做（lark-cli auth login），不要替他运行。", false
	case words[0] == "config" || words[0] == "profile" || words[0] == "update":
		return c, "不要改 lark-cli 的配置、配置档或版本：这些由他自己做。", false
	case FlagOn(flags, "--dry-run"):
		c.Risk = "read" // prints the request, runs nothing
	case LarkCLIRead[words[0]]:
		c.Risk = "read"
	case words[0] == "event" && len(words) > 1 && LarkCLIEventRead[words[1]]:
		c.Risk = "read"
	case words[0] == "api":
		if len(words) < 3 {
			return c, "", false
		}
		c.Method = strings.ToUpper(words[1])
		endpoint, err := url.ParseRequestURI(words[2])
		if err != nil || !HttpMethod.MatchString(c.Method) || !strings.HasPrefix(words[2], "/") || endpoint.Host != "" {
			return c, "", false
		}
		c.Path = path.Clean(endpoint.Path)
		c.Query, c.Body = endpoint.RawQuery, FlagValue(flags, "--data")
		if params := FlagValue(flags, "--params"); params != "" {
			c.Query = params
		}
	default:
		if risk != nil {
			c.Risk = risk(words)
		}
		if c.Risk == "" && (LarkCLIKnownReads[strings.Join(words, "/")] || LarkCLINamedRead(words)) {
			c.Risk = "read"
		}
		if len(words) == 2 && c.IsCLIResourceDownload() && (c.Risk == "" || c.Risk == "write" || c.Risk == "read") {
			safe, local := LarkCLISafeDownloadWithOpts(flags, opts)
			c.downloadLocal = local && !opts.Remote
			if safe {
				c.Risk = "read"
			} else if local || c.Risk == "read" {
				c.Risk = "write"
			}
		}
	}
	return c, "", true
}

// LarkCLIQRCodeFlags are the flags of `auth qrcode` (lark-cli 1.0.94 --help), true for those that take a value.
var LarkCLIQRCodeFlags = map[string]bool{"--output": true, "-o": true, "--size": true, "--ascii": false}

// LarkCLIQRCodeLocal says `lark-cli auth qrcode <url>` only prints a QR code or saves it where a local download may
// go: one URL, known flags, and every --output (pflag uses the last) a .png that passes the download path checks.
// Anything else, a remote runtime's output included, is confirmed instead (#23263).
func LarkCLIQRCodeLocal(positional, flags []string, opts LarkDownloadOpts) bool {
	var outputs []string
	for i := 0; i < len(flags); i++ {
		key, val, inline := strings.Cut(flags[i], "=")
		if !strings.HasPrefix(key, "-") {
			positional = append(positional, flags[i])
			continue
		}
		takesValue, known := LarkCLIQRCodeFlags[key]
		if !known {
			return false
		}
		if !takesValue {
			if inline {
				if _, err := strconv.ParseBool(val); err != nil {
					return false
				}
			}
			continue
		}
		if !inline {
			if i+1 == len(flags) {
				return false
			}
			i++
			val = flags[i]
		}
		if key == "--output" || key == "-o" {
			outputs = append(outputs, val)
		}
	}
	if len(positional) != 1 {
		return false
	}
	for _, out := range outputs {
		if !LarkCLIQRCodeOutputSafe(out, opts) {
			return false
		}
	}
	return true
}

// LarkCLIQRCodeOutputSafe: a .png in /tmp (directly, or in a private directory there) on this machine, or, with the
// operator's allow_local_download_paths, wherever a local download may go.
func LarkCLIQRCodeOutputSafe(out string, opts LarkDownloadOpts) bool {
	if opts.Remote || !strings.EqualFold(filepath.Ext(out), ".png") || strings.Contains(out, "..") {
		return false
	}
	if opts.RelaxedPath && SafeRelaxedLarkDownloadOutput(out, opts) {
		return true
	}
	if !strings.HasPrefix(out, "/tmp/") || strings.ContainsAny(out, "$`*?[]{}\\") || filepath.Clean(out) != out {
		return false
	}
	if filepath.Dir(out) == "/tmp" {
		// The shared directory itself: only a new file, or a regular file of this user's.
		info, err := os.Lstat(out)
		if os.IsNotExist(err) {
			return true
		}
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		owner := FileInfoSys(info, out)
		return owner.OK && owner.UID == os.Geteuid()
	}
	return filepath.Dir(filepath.Dir(out)) == "/tmp" && SafeLarkCLITempOutput(out)
}

func LarkCLINamedRead(words []string) bool { return larkgateport.NamedRead(words) }

// LarkCLIDownloadFlags are the flags of `im +messages-resources-download` (lark-cli 1.0.91 --help), true for those
// that take a value. The command has no -o: lark-cli rejects it today, but a later version may add one, so a word the
// list does not name keeps the download a write.
var LarkCLIDownloadFlags = map[string]bool{
	"--as": true, "--file-key": true, "--format": true, "-q": true, "--jq": true, "--message-id": true, "--output": true,
	"--type": true, "--dry-run": false, "--json": false,
}

func (c LarkCall) IsCLIResourceDownload() bool {
	return c.CLI && c.Method == "CLI" && LarkCLILocalDownloads[strings.TrimPrefix(c.Path, "/")]
}

// LarkCLISafeDownload verifies the shortcut's flags before classifying its effect as local. To skip approval, it
// also requires an explicit output and checks every occurrence (pflag uses the last). Without an output, the
// CLI may use the attachment's name. Only plain filenames in the two resource directories may skip approval unless
// the operator has explicitly enabled allow_local_download_paths in manager.json.
func LarkCLISafeDownload(flags []string, remote bool) (safe, local bool) {
	return LarkCLISafeDownloadWithOpts(flags, LarkDownloadOpts{Remote: remote})
}

func LarkCLISafeDownloadWithOpts(flags []string, opts LarkDownloadOpts) (safe, local bool) {
	hasOutput, safeOutputs := false, true
	for i := 0; i < len(flags); i++ {
		key, val, inline := strings.Cut(flags[i], "=")
		takesValue, known := LarkCLIDownloadFlags[key]
		if !known {
			return false, false
		}
		if !takesValue {
			continue
		}
		if !inline {
			if i+1 == len(flags) {
				return false, false
			}
			i++
			val = flags[i]
		}
		if key == "--output" {
			name := strings.TrimSpace(val)
			if name == "" || strings.HasPrefix(name, "//") || strings.HasPrefix(name, `\\`) {
				return false, false
			}
			hasOutput = true
			defaultSafe := !strings.Contains(val, "..") && LarkCLIDownloadOutput.MatchString(val)
			if defaultSafe && strings.HasPrefix(val, "/tmp/") {
				defaultSafe = !opts.Remote && SafeLarkCLITempOutput(val)
			}
			if defaultSafe {
				continue
			}
			if opts.RelaxedPath {
				safeOutputs = safeOutputs && SafeRelaxedLarkDownloadOutput(val, opts)
			} else {
				safeOutputs = false
			}
		}
	}
	return hasOutput && safeOutputs, true
}

func SafeRelaxedLarkDownloadOutput(val string, opts LarkDownloadOpts) bool {
	if opts.Remote {
		return false
	}
	// Reject empty, leading/trailing whitespace, control characters, leading "-", file: URIs,
	// unresolved shell variables/wildcards/braces, and raw ".." traversal segments.
	if val == "" || strings.TrimSpace(val) != val ||
		strings.HasPrefix(val, "-") || strings.HasPrefix(strings.ToLower(val), "file:") ||
		strings.ContainsAny(val, "$`*?[]{}") || strings.Contains(val, "..") {
		return false
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	// Reject ~otheruser syntax; allow ~/... only when home is known.
	if strings.HasPrefix(val, "~") && (!strings.HasPrefix(val, "~/") || opts.Home == "") {
		return false
	}
	expanded := proto.ExpandHome(val, opts.Home)
	if !filepath.IsAbs(expanded) {
		if opts.Cwd == "" || !filepath.IsAbs(opts.Cwd) {
			return false
		}
		expanded = filepath.Join(opts.Cwd, expanded)
	}
	clean := filepath.Clean(expanded)
	if clean == "/" || strings.HasSuffix(val, "/") || strings.HasSuffix(val, `\`) {
		return false
	}
	// Check both original and symlink-resolved targets against credential, state, system, and startup paths.
	candidates := InboxOriginalAndResolved(clean)
	if real := RealPath(clean); real != "" && !slices.Contains(candidates, real) {
		candidates = append(candidates, real)
	}
	for _, cand := range candidates {
		if larkgateport.MentionsConfigPath(cand) {
			return false
		}
		if ReadGuarded(cand, "", opts.Home, opts.StateDirs) {
			return false
		}
		if IsSystemOrShellStartupPath(cand, opts.Home) {
			return false
		}
	}
	if opts.SecretCheck != nil && opts.SecretCheck(val, opts.Cwd) {
		return false
	}
	for _, cand := range candidates {
		if !SafeDownloadFilesystemTarget(cand) {
			return false
		}
	}
	return true
}

var DownloadSystemDirs = []string{
	"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64",
	"/boot", "/dev", "/proc", "/sys", "/system", "/library",
	"/private/etc",
}

func IsSystemOrShellStartupPath(cand, home string) bool {
	clean := filepath.Clean(cand)
	lowerSlash := strings.ToLower(filepath.ToSlash(clean))
	for _, sysDir := range DownloadSystemDirs {
		if lowerSlash == sysDir || strings.HasPrefix(lowerSlash, sysDir+"/") {
			return true
		}
	}
	if home == "" {
		return false
	}
	homeClean := filepath.Clean(home)
	homes := []string{homeClean}
	if realHome := RealPath(homeClean); realHome != "" && realHome != homeClean {
		homes = append(homes, realHome)
	}
	for _, h := range homes {
		hSlash := strings.ToLower(filepath.ToSlash(h))
		if lowerSlash == hSlash {
			return true
		}
		prefix := hSlash
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if !strings.HasPrefix(lowerSlash, prefix) {
			continue
		}
		rel := strings.TrimPrefix(lowerSlash, prefix)
		parts := strings.Split(rel, "/")
		if len(parts) == 0 || parts[0] == "" {
			return true
		}
		// Reject top-level hidden dotfiles under $HOME (~/.bashrc, ~/.zshrc, ~/.profile, ~/.gitconfig, ...).
		if len(parts) == 1 && strings.HasPrefix(parts[0], ".") {
			return true
		}
		// Reject ~/.config/**, ~/.local/bin/**, and macOS ~/Library/LaunchAgents/** (case-insensitively).
		if parts[0] == ".config" {
			return true
		}
		if len(parts) >= 2 && parts[0] == ".local" && parts[1] == "bin" {
			return true
		}
		if len(parts) >= 2 && parts[0] == "library" && parts[1] == "launchagents" {
			return true
		}
	}
	return false
}

var DownloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp", "/tmp"}

const MaxDownloadSymlinkHops = 16

func DownloadTempRoots() []string {
	return DownloadTempRootsFor(DownloadSharedTempRoots, os.TempDir())
}

func DownloadTempRootsFor(base []string, envTempDir string) []string {
	roots := make([]string, 0, len(base)+2)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !filepath.IsAbs(clean) {
			return
		}
		slash := filepath.ToSlash(clean)
		if slash == "/" {
			return
		}
		if !slices.Contains(roots, slash) {
			roots = append(roots, slash)
		}
	}
	for _, root := range base {
		add(root)
	}
	if envTempDir != "" {
		cleanTmp := filepath.Clean(envTempDir)
		add(cleanTmp)
		if realTmp := RealPath(cleanTmp); realTmp != "" {
			add(realTmp)
		}
	}
	return roots
}

func SharedTempRootOf(clean string) string {
	return SharedTempRootOfWith(clean, DownloadTempRoots())
}

func SharedTempRootOfWith(clean string, roots []string) string {
	slash := filepath.ToSlash(filepath.Clean(clean))
	for _, root := range roots {
		if len(slash) < len(root) {
			continue
		}
		if !strings.EqualFold(slash[:len(root)], root) {
			continue
		}
		if len(slash) == len(root) || slash[len(root)] == '/' {
			return filepath.FromSlash(slash[:len(root)])
		}
	}
	return ""
}

func IsNonStickyWorldWritable(info os.FileInfo) bool {
	return info.Mode().Perm()&0o002 != 0 && info.Mode()&os.ModeSticky == 0
}

func SafeDownloadFilesystemTarget(clean string) bool {
	return SafeDownloadFilesystemTargetWith(clean, os.Geteuid(), FileInfoSys, DownloadTempRoots())
}

func SafeDownloadFilesystemTargetWith(clean string, uid int, ownerOf func(os.FileInfo, string) FileOwner, tempRoots []string) bool {
	return SafeDownloadFilesystemTargetVisit(clean, uid, ownerOf, tempRoots, map[string]uint8{}, 0)
}

func SafeDownloadFilesystemTargetVisit(clean string, uid int, ownerOf func(os.FileInfo, string) FileOwner, tempRoots []string, state map[string]uint8, depth int) bool {
	clean = filepath.Clean(clean)
	if !filepath.IsAbs(clean) || depth > MaxDownloadSymlinkHops {
		return false
	}
	if st := state[clean]; st == 2 {
		return true
	} else if st == 1 {
		return false
	}
	state[clean] = 1
	if info, err := os.Lstat(clean); err == nil {
		if !info.Mode().IsRegular() {
			return false
		}
		if owner := ownerOf(info, clean); !owner.OK || owner.UID != uid {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	tmpRoot := SharedTempRootOfWith(clean, tempRoots)
	for dir := filepath.Dir(clean); ; {
		info, err := os.Lstat(dir)
		if err == nil {
			isUnderTmp := tmpRoot != "" && dir != tmpRoot && Within(dir, tmpRoot)
			if isUnderTmp {
				if !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
					return false
				}
				if owner := ownerOf(info, dir); !owner.OK || owner.UID != uid {
					return false
				}
			} else if info.Mode()&os.ModeSymlink != 0 {
				targetInfo, statErr := os.Stat(dir)
				if statErr != nil || !targetInfo.IsDir() || IsNonStickyWorldWritable(targetInfo) {
					return false
				}
				linkTarget, readErr := os.Readlink(dir)
				if readErr != nil {
					return false
				}
				if !filepath.IsAbs(linkTarget) {
					linkTarget = filepath.Join(filepath.Dir(dir), linkTarget)
				}
				rel, relErr := filepath.Rel(dir, clean)
				if relErr != nil {
					return false
				}
				hopPath := filepath.Clean(filepath.Join(linkTarget, rel))
				if hopPath != clean && !SafeDownloadFilesystemTargetVisit(hopPath, uid, ownerOf, tempRoots, state, depth+1) {
					return false
				}
			} else if !info.IsDir() || IsNonStickyWorldWritable(info) {
				return false
			}
		} else if !os.IsNotExist(err) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	state[clean] = 2
	return true
}

// /tmp can be a system symlink (macOS). The resource directory beneath it and an existing output must be direct
// entries. lark-cli creates a missing directory privately and validates the final path again when saving.
func SafeLarkCLITempOutput(name string) bool {
	return SafeLarkCLITempOutputForUID(name, os.Geteuid(), FileInfoSys)
}

func SafeLarkCLITempOutputForUID(name string, uid int, ownerOf func(os.FileInfo, string) FileOwner) bool {
	if !filepath.IsAbs(name) {
		return false
	}
	dir := filepath.Dir(name)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return false
	}
	dirOwner := ownerOf(info, dir)
	if !dirOwner.OK || dirOwner.UID != uid {
		return false
	}
	info, err = os.Lstat(name)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	FileOwner := ownerOf(info, name)
	return FileOwner.OK && FileOwner.UID == uid
}

// CliRead: a lark-cli call that only reads (its own risk level, or a GET through `lark-cli api`).
func (c LarkCall) CliRead() bool {
	if c.Method == "CLI" {
		return LarkCLIReads(c.Risk)
	}
	return c.Method == "GET" || c.Method == "HEAD"
}

// FlagOn says a switch (--help, --dry-run…) is on. lark-cli's flags are pflag's: "--dry-run=false" turns it off,
// and a flag written without "=" may take the next word as its value ("--text --dry-run" sends the text
// "--dry-run"), so a bare switch counts only when the word before it is not a flag that may be waiting for one.
func FlagOn(flags []string, names ...string) bool {
	on := false
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		if f == "--" {
			break
		}
		if !strings.HasPrefix(f, "-") {
			continue
		}
		key, val, inline := strings.Cut(f, "=")
		matched := false
		for _, name := range names {
			if key == name {
				matched = true
				break
			}
		}
		if matched {
			on = true
			if inline {
				value, err := strconv.ParseBool(val)
				on = err == nil && value
			}
			continue
		}
		if !inline && !LarkCLIUnambiguousBoolFlag(key) {
			if !LarkCLIUnambiguousValueFlag(key) && i+1 < len(flags) && strings.HasPrefix(flags[i+1], "-") {
				return false
			}
			i++ // a value flag consumes even a dash-prefixed argument
		}
	}
	return on
}

var LarkCLIBoolFlags = map[string]bool{
	"--help": true, "-h": true, "--version": true, "-v": true, "--dry-run": true,
	"--reply-in-thread": true,
}

// LarkCLIUnambiguousBoolFlag reports whether key is known to take no value argument
// across every lark-cli subcommand (never overlapping LarkCLIKnownValueFlags).
func LarkCLIUnambiguousBoolFlag(key string) bool {
	return LarkCLIBoolFlags[key] || (LarkCLIKnownBoolFlags[key] && !LarkCLIKnownValueFlags[key])
}

// LarkCLIUnambiguousValueFlag reports whether key is known to always take a value argument
// across every lark-cli subcommand (never overlapping LarkCLIKnownBoolFlags or LarkCLIBoolFlags).
func LarkCLIUnambiguousValueFlag(key string) bool {
	return LarkCLIKnownValueFlags[key] && !LarkCLIKnownBoolFlags[key] && !LarkCLIBoolFlags[key]
}

// LarkCLIReadBoolFlags are read-side boolean flags that take no separate value argument.
var LarkCLIReadBoolFlags = map[string]bool{
	"--no-reactions": true, "--page-all": true, "--is-at-me": true, "--json": true, "--download-resources": true,
}

// LarkCLISensitiveFlags decide the actor, HTTP method, or whether a write runs for real; an expansion in
// their value keeps the call unclassifiable (#16755).
var LarkCLISensitiveFlags = map[string]bool{
	"--as": true, "--method": true, "-X": true, "--request": true,
	"--dry-run": true, "--help": true, "-h": true, "--version": true, "-v": true,
}

// LarkCLIDynamicFlagsUnsafe reports whether a variable or expansion appears outside an ordinary flag-value slot:
// in a flag name, a bare positional word after flags, after "--", or as the value of a sensitive flag (--as,
// --method, -X, --request, --dry-run, --help, --version).
func LarkCLIDynamicFlagsUnsafe(flags []string) bool {
	if !slices.ContainsFunc(flags, func(f string) bool { return strings.Contains(f, "$") }) {
		return false
	}
	afterDashDash := false
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		if afterDashDash {
			if strings.Contains(f, "$") {
				return true
			}
			continue
		}
		if f == "--" {
			afterDashDash = true
			continue
		}
		if !strings.HasPrefix(f, "-") {
			if strings.Contains(f, "$") {
				return true
			}
			continue
		}
		key, val, inline := strings.Cut(f, "=")
		if strings.Contains(key, "$") {
			return true
		}
		if inline {
			if LarkCLISensitiveFlags[key] && strings.Contains(val, "$") {
				return true
			}
			continue
		}
		if LarkCLIBoolFlags[key] || LarkCLIReadBoolFlags[key] {
			continue
		}
		if i+1 < len(flags) && !strings.HasPrefix(flags[i+1], "-") {
			i++
			if LarkCLISensitiveFlags[key] && strings.Contains(flags[i], "$") {
				return true
			}
			continue
		}
		if LarkCLISensitiveFlags[key] {
			return true
		}
	}
	return false
}

// FlagValue follows pflag's last-value semantics, including --name=value. A value flag consumes
// its next argument even when that argument starts with a dash; -- ends flag parsing.
func FlagValue(flags []string, name string) string {
	value := ""
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		if f == "--" {
			break
		}
		if !strings.HasPrefix(f, "-") {
			continue
		}
		key, val, inline := strings.Cut(f, "=")
		if !inline {
			if LarkCLIUnambiguousBoolFlag(key) {
				continue
			}
			if key != name {
				if i+1 >= len(flags) {
					// A trailing flag of unknown arity cannot change a value already parsed; keep it.
					break
				}
				// An unknown or ambiguous flag followed by another dash token may be a value flag consuming that
				// token as its value (so a later --as is not an option). Neither interpretation may retain an
				// earlier bot identity as a bypass exemption.
				if !LarkCLIUnambiguousValueFlag(key) && strings.HasPrefix(flags[i+1], "-") {
					return ""
				}
			}
			if i+1 >= len(flags) {
				if key == name {
					value = ""
				}
				break
			}
			i++
			val = flags[i]
		}
		if key == name {
			value = val
		}
	}
	return value
}

// larkCLIRisk asks lark-cli for the risk level of each command it is given, once per command.

// larkCLIBin is lark-cli's absolute path: lark.cli.bin as given, else looked up in a login shell (an npm install
// usually lives in a version manager's directory that only the user's shell puts on PATH); "" when it is not there.

// LarkLoginPATHRetry: how long a failed ask of the login shell's PATH stands before another try.
const LarkLoginPATHRetry = 5 * time.Minute

// LarkLoginPATHMark starts the line the login shell prints its PATH on, apart from what the user's shell startup
// prints.
const LarkLoginPATHMark = "__PERSONA_LOGIN_PATH__"

// larkLoginPATH is the login shell's PATH directories: the ones the assistant's Bash resolves programs in. Claude Code
// runs each command through the user's shell snapshot (larkgate_env.go), which restores that PATH, and an npm global
// lark-cli and the node it starts live in a version manager's directory that this process's own PATH need not have
// (#12483). Asked at most once per LarkLoginPATHRetry; nil when the shell cannot say.

// larkTrustedPATH returns the login shell's PATH directories plus the directory of the configured or resolved
// lark-cli binary, so explicit PATH prefixes pointing at lark-cli's bin directory stay trusted even when the login
// shell defaults to another version or accesses HOME through a symlink.

// ParseLoginPATH reads the last marked line of a login shell's output: its PATH directories. Anything else the shell
// printed (a profile's greeting) counts for nothing, and only absolute directories are kept. nil when the line is not
// there, so the ask is tried again later.
func ParseLoginPATH(out []byte) []string {
	path, seen := "", false
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), LarkLoginPATHMark); ok {
			path, seen = v, true
		}
	}
	if !seen {
		return nil
	}
	dirs := []string{}
	for _, d := range strings.Split(path, ":") {
		if d != "" && filepath.IsAbs(d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func LarkCLIProfile(c *proto.LarkCLI) []string {
	if c.Profile == "" {
		return nil
	}
	return []string{"--profile", c.Profile}
}

// LarkCLIEnv: lark-cli's own directory first on PATH, for an npm shim that runs `env node`.
func LarkCLIEnv(bin string) []string {
	return append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

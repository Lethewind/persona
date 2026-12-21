// Pure resume_argv mechanics for the Herdr cluster: the per-pane report lock,
// the shell quoting and length/sayability rules, the herdr version gate that
// decides whether a server keeps resume_argv, and the PowerShell restore-script
// writer. The node owns the launch-spec record and the command-line builders;
// these helpers are the execution-domain half of herdrresume.go.
//
// Faithful move; limits and quoting are unchanged.

package herdr

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// ResumeSource is the reporter Persona sends resume_argv as (a custom source).
const ResumeSource = "custom:persona"

// MaxResumeArgv is herdr's limit on a resume_argv's total length.
const MaxResumeArgv = 8192

// ResumeArgvMinHerdr is the first herdr that keeps a reported resume_argv.
var ResumeArgvMinHerdr = [3]int{0, 9, 2}

// PowerShellStartShell resolves the verified shell before a restore script is
// dispatched. The node wires its platform resolver; tests substitute it.
var PowerShellStartShell func() (string, error)

// VersionAtLeast reports whether v parses as x.y.z and is at least min.
func VersionAtLeast(v string, min [3]int) bool {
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

// DropsResume reports whether v is a herdr older than ResumeArgvMinHerdr. A
// version that does not parse is not taken to drop the command.
func DropsResume(v string) bool {
	return VersionAtLeast(v, [3]int{}) && !VersionAtLeast(v, ResumeArgvMinHerdr)
}

// Sayable reports whether herdr takes cmd as eval's argument: no apostrophe, no
// control character and within the length limit, counting "eval".
func Sayable(cmd string) bool {
	return !strings.Contains(cmd, "'") && len("eval")+len(cmd) <= MaxResumeArgv &&
		strings.IndexFunc(cmd, unicode.IsControl) < 0
}

// Dquote quotes s for a POSIX shell without apostrophes (herdr refuses them in
// resume_argv): as is when it needs no quoting, else in double quotes with \, ",
// $ and ` escaped.
func Dquote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == ':' || r == '=' || r == '+' || r == ',' ||
			r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
}

// PowerShellResumeArgv registers a retained private script in the temp dir.
func PowerShellResumeArgv(cmd string) ([]string, bool) {
	return PowerShellResumeArgvIn(os.TempDir(), cmd)
}

// PowerShellResumeArgvIn writes the retained UTF-8 restore script under dir and
// returns the invocation that dots it.
func PowerShellResumeArgvIn(dir, cmd string) ([]string, bool) {
	if PowerShellStartShell != nil {
		if _, err := PowerShellStartShell(); err != nil {
			return nil, false
		}
	}
	if dir == "" {
		return nil, false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false
	}
	sum := sha256.Sum256([]byte(cmd))
	path := filepath.Join(dir, fmt.Sprintf("agent-resume-%x.ps1", sum[:12]))
	if strings.ContainsAny(path, "'‘’‚‛") || strings.IndexFunc(path, unicode.IsControl) >= 0 || len(path)+1 > MaxResumeArgv {
		return nil, false
	}
	content := "$ErrorActionPreference = 'Stop'\n$global:LASTEXITCODE = 0\ntry {\n" + cmd + "\n} catch { [Console]::Error.WriteLine($_.ToString()); $global:LASTEXITCODE = 1 }\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return nil, false
	}
	return []string{".", path}, true
}

// ResumeLocks makes the resume reports of one herdr pane take turns.
type ResumeLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewResumeLocks returns an empty lock set.
func NewResumeLocks() *ResumeLocks { return &ResumeLocks{} }

// Lock waits for the pane's report in flight, if any, and returns the unlock.
func (r *ResumeLocks) Lock(pane string) func() {
	r.mu.Lock()
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	l := r.locks[pane]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[pane] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

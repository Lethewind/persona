package termhost

import "strings"

// promptShellNames are the programs a terminal returns to when its agent exits
// (the shared shell set). Windows PowerShell is added separately by
// IsWindowsPromptShell, since it is herdr's default Windows shell but is not in
// the POSIX-oriented shared set.
var promptShellNames = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true,
	"tcsh": true, "csh": true, "nu": true, "pwsh": true, "elvish": true, "xonsh": true,
}

// NormalizeShellName normalizes a Windows shell program without depending on
// the test machine's path semantics: backslashes become slashes, any directory
// prefix and a leading "-" login-shell marker are dropped and ".exe" is
// trimmed, all lower-cased.
func NormalizeShellName(shell string) string {
	shell = strings.ReplaceAll(shell, `\`, "/")
	shell = shell[strings.LastIndex(shell, "/")+1:]
	return strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(shell), "-"), ".exe")
}

// IsWindowsPromptShell reports whether a program in front of a Windows herdr
// pane is a shell Run Agent Here starts an Agent at the prompt of: the shared
// shells and Windows PowerShell, under any of their Windows names (case, a
// path, .exe). herdr's default shell on Windows is powershell.exe, which the
// shared shell set does not know. cmd.exe is not one: it reads neither the
// POSIX command nor the Git Bash handoff.
func IsWindowsPromptShell(name string) bool {
	name = NormalizeShellName(name)
	return name == "powershell" || promptShellNames[name]
}

// IsWindowsShellProgram reports whether name is a shell the classic pane
// dispatch distinguishes on Windows: cmd, Windows PowerShell, or one of the
// shared shells.
func IsWindowsShellProgram(name string) bool {
	name = NormalizeShellName(name)
	return name == "cmd" || name == "powershell" || promptShellNames[name]
}

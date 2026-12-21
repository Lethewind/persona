package termhost

import "testing"

func TestWindowsPromptShell(t *testing.T) {
	for name, want := range map[string]bool{
		`C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`: true, "POWERSHELL.EXE": true, "powershell": true,
		`C:\Users\u\pwsh7\pwsh.exe`: true, "pwsh": true, "C:/Program Files/Git/bin/bash.exe": true, "bash.exe": true, "-bash": true,
		"cmd.exe": false, `C:\WINDOWS\system32\cmd.exe`: false, "PING.EXE": false, "claude.exe": false, "node.exe": false, "": false,
	} {
		if got := IsWindowsPromptShell(name); got != want {
			t.Errorf("windowsPromptShell(%q) = %t, want %t", name, got, want)
		}
	}
}

package node

import (
	"runtime"

	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// Kept replaceable so launch-boundary tests exercise the Windows file lifecycle on any host.
var assistantCLIMCPFlags = func(flags []string) ([]string, func(), error) {
	return assistantCLIMCPFlagsForOS(runtime.GOOS, flags)
}

// assistantCLIMCPFlagsForOS keeps JSON out of Windows shell argv: Git Bash/MSYS can consume its doubled
// backslashes while parsing the incoming native command line (even builtin printf sees the loss).
// This happens before Bash launches a child; reproduced with native Claude, not an npm shim (#3402).
// The caller removes the file on failed start or process exit. Use a slash path for argv, without changing the JSON
// inside the file.
func assistantCLIMCPFlagsForOS(goos string, flags []string) ([]string, func(), error) {
	return assistant.CLIMCPFlagsForOS(goos, flags)
}

// privateAssistantMCPFlags also keeps credential-bearing registrations out of argv on Unix.
func privateAssistantMCPFlags(flags []string) ([]string, func(), error) {
	return assistant.PrivateMCPFlags(flags)
}

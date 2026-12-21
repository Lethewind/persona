// MCP config flag/file preparation for assistant CLI launches. The rule is
// node-free: private cache resolution and temp-file lifecycle live here so
// the Windows argv-shape suite can run without a *Node.
//
//persona:layer application
package assistant

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/localpath"
)

// CLIMCPFlagsForOS keeps inline MCP JSON out of Windows shell argv: Git
// Bash/MSYS can consume its doubled backslashes while parsing the incoming
// native command line (even builtin printf sees the loss, #3402). On other
// platforms flags pass through unchanged. The returned cleanup removes the
// private config file when one was created.
func CLIMCPFlagsForOS(goos string, flags []string) ([]string, func(), error) {
	if goos != "windows" {
		return flags, func() {}, nil
	}
	return PrivateMCPFlags(flags)
}

// PrivateMCPFlags writes the --mcp-config JSON to a private 0600 temp file and
// rewrites the flag value to a slash path, preserving the JSON bytes. It also
// keeps credential-bearing registrations out of argv on Unix.
func PrivateMCPFlags(flags []string) ([]string, func(), error) {
	cleanup := func() {}
	i := slices.Index(flags, "--mcp-config")
	if i < 0 || i+1 >= len(flags) {
		return nil, cleanup, errors.New("missing assistant MCP config")
	}
	dir, err := localpath.PrivateCacheDir("assistant-mcp")
	if err != nil {
		return nil, cleanup, err
	}
	// Resolve before launch: cmd.Dir is the conversation directory, not the node's cwd.
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, cleanup, err
	}
	f, err := os.CreateTemp(dir, "mcp-*.json") // 0600, unique even for overlapping resumes of one session
	if err != nil {
		return nil, cleanup, err
	}
	cleanup = func() { _ = os.Remove(f.Name()) }
	_, err = f.WriteString(flags[i+1]) // Preserve the JSON bytes, including paths and extension environment values.
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		cleanup()
		return nil, cleanup, err
	}
	args := slices.Clone(flags)
	args[i+1] = filepath.ToSlash(f.Name())
	return args, cleanup, nil
}

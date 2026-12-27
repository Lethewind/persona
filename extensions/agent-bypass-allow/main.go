// Bypass auto-allow (docs/extensions/agent-bypass-allow.md): Claude Code, Codex CLI, TRAE CLI and Antigravity CLI in bypass mode
// still stop on some calls, and an unattended agent waits there for a person. On the computers you pick, this
// extension installs a local hook (PermissionRequest for Claude/Codex/TRAE, PreToolUse for agy) that allows those calls,
// and only those: Bash, the read-only tools and subagents, in a bypassPermissions / always-proceed session, not about
// one of your own ask or deny rules.
//
// One program, three roles and an explicit cleanup command:
//
//	agent-bypass-allow hub     the hub's: the extension's page (hub.go)
//	agent-bypass-allow node    each computer's: installs and removes the hook, keeps its heartbeat (node.go)
//	agent-bypass-allow hook …  what each CLI runs before prompting (hook.go)
//	agent-bypass-allow uninstall-hooks <dir> ...  remove retained Codex and TRAE entries
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// Author metadata belongs in the signed market entry, not the runtime manifest.
func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic("invalid embedded extension manifest")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic("cannot encode embedded extension manifest")
	}
	return out
}

func main() {
	var m struct{ ID, Version string }
	_ = json.Unmarshal(manifest, &m)
	role := ""
	if len(os.Args) > 1 {
		role = os.Args[1]
	}
	switch role {
	case "uninstall-hooks":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: agent-bypass-allow uninstall-hooks <config-dir> ...")
			os.Exit(2)
		}
		failed := false
		for _, dir := range os.Args[2:] {
			abs, err := expand(dir)
			if err == nil {
				_, err = uninstallHook(codexHooksPath(abs))
			}
			if err != nil {
				logDirError(dir, sanitizeDirError(err))
				failed = true
			}
		}
		if failed {
			os.Exit(1)
		}
	case "hook":
		fs := flag.NewFlagSet("hook", flag.ContinueOnError)
		var a hookArgs
		fs.StringVar(&a.Harness, "harness", "claude", "the CLI harness: claude, codex or traex")
		fs.StringVar(&a.ConfigDir, "config-dir", "", "the CLI config directory the entry is in")
		fs.StringVar(&a.GeminiDir, "gemini-dir", "", "the Gemini/Antigravity config directory the entry is in")
		fs.StringVar(&a.AgyDir, "agy-dir", "", "the Antigravity CLI settings directory")
		fs.StringVar(&a.Data, "data", "", "the node program's data directory")
		fs.String("persona-extension", "", "the entry's tag")
		fs.SetOutput(os.Stderr)
		if fs.Parse(os.Args[2:]) != nil {
			return // a hook that cannot read its flags stays silent: Claude Code asks as usual
		}
		if a.Harness != "claude" && !isCodexHarness(a.Harness) {
			return
		}
		runHook(a, os.Stdin, os.Stdout, time.Now())
	case "node":
		n := &node{}
		ext.Main(n.program(m.ID, m.Version))
		n.cleanup()
	default:
		ext.Main((&hubApp{}).program(m.ID, m.Version))
	}
}

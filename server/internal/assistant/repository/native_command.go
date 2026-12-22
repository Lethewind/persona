package repository

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"mvdan.cc/sh/v3/syntax"
)

// Match ref updates and new branches in git push's summary. A successful exit can also report deletions or no changes.
var pushResult = lazyre.New(`(?m)^[ \t]*(?:(?:\+[ \t]+)?[[:xdigit:]]{3,}\.{2,3}[[:xdigit:]]{3,}|\*[ \t]+\[new branch\])[ \t]+[^\s]+[ \t]+->[ \t]+([^\s]+)`)

// NativeCommand reads an Agent's tool call (its tool name and input) as a native repository command: op is "create"
// for `gh pr create`, "push" for `git push`, "" otherwise, and cwd is the call's working directory when it named one.
// It recognizes only a directly executed shell command, not a quoted example, echo, conditional, script body or read
// command that happens to contain these words.
func NativeCommand(tool string, toolInput json.RawMessage) (op, cwd string) {
	switch tool {
	case "Bash", "bash", "exec_command", "functions.exec_command":
	default:
		return "", ""
	}
	var input struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
		Workdir string `json:"workdir"`
	}
	if json.Unmarshal(toolInput, &input) != nil {
		return "", ""
	}
	command := input.Command
	if command == "" {
		command = input.Cmd
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) != 1 || file.Stmts[0].Background || file.Stmts[0].Negated {
		return "", ""
	}
	call, ok := file.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) < 2 {
		return "", ""
	}
	if len(call.Args) >= 3 && call.Args[0].Lit() == "gh" && call.Args[1].Lit() == "pr" && call.Args[2].Lit() == "create" {
		for _, arg := range call.Args[3:] {
			flag, _, _ := strings.Cut(arg.Lit(), "=")
			if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.ContainsAny(flag[1:], "hw") {
				return "", ""
			}
			switch flag {
			case "":
				return "", ""
			case "-h", "--help", "--dry-run", "--web":
				return "", ""
			}
		}
		return "create", input.Workdir
	}
	if call.Args[0].Lit() != "git" || call.Args[1].Lit() != "push" {
		return "", ""
	}
	for _, arg := range call.Args[2:] {
		flag, _, _ := strings.Cut(arg.Lit(), "=")
		switch {
		case flag == "", flag == "-":
			return "", ""
		case strings.HasPrefix(flag, "--"):
			// Git also accepts unique option prefixes. Require the full spelling
			// of known publishing options so a dry run cannot prove publication.
			switch flag {
			case "--all", "--atomic", "--follow-tags", "--force", "--force-if-includes", "--force-with-lease",
				"--ipv4", "--ipv6", "--no-verify", "--porcelain", "--progress", "--push-option", "--quiet",
				"--recurse-submodules", "--repo", "--set-upstream", "--signed", "--tags", "--thin", "--verbose":
			default:
				return "", ""
			}
		case strings.HasPrefix(flag, "-"):
			if strings.Trim(flag[1:], "vqfu46") != "" && flag != "-o" {
				return "", ""
			}
		}
		if ref := strings.TrimPrefix(flag, "+"); strings.HasPrefix(ref, ":") && ref != ":" {
			return "", "" // an empty source deletes the destination ref
		}
	}
	return "push", input.Workdir
}

// PushedBranches are the branches a successful git push's summary in output updated or created.
func PushedBranches(output string) []string {
	var branches []string
	for _, match := range pushResult.FindAllStringSubmatch(output, -1) {
		branches = append(branches, strings.TrimPrefix(match[1], "refs/heads/"))
	}
	return branches
}

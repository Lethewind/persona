package proto

import (
	"slices"
	"testing"
)

// Hidden folders use the blocked folders' syntax: the same cleaning, validity and matcher.
func TestAgentDirPatterns(t *testing.T) {
	for in, want := range map[string]string{" ~/work/ ": "~/work", "/opt/b//": "/opt/b", "*botfarm*": "*botfarm*", "~/*": "~/*", "/opt/*": "/opt/*"} {
		if got, ok := CleanDirPattern(in); !ok || got != want {
			t.Errorf("clean %q = %q %v", in, got, ok)
		}
	}
	for _, everything := range []string{"", "~", "~/", "/", "//", "~/..", "*", "**", "*/", "/*", "/**", "//*/"} {
		if _, ok := CleanDirPattern(everything); ok {
			t.Errorf("%q covers everything", everything)
		}
	}
	rules := []HiddenAgentDir{{Pattern: "/work", Enabled: true}, {Pattern: "/off", Enabled: false}, {Pattern: "*botfarm*", Enabled: true}}
	patterns := HiddenAgentDirPatterns(rules)
	if !slices.Equal(patterns, []string{"/work", "*botfarm*"}) {
		t.Fatalf("enabled patterns %v", patterns)
	}
	for dir, want := range map[string]string{
		"/work/a/src": "/work", "/home/me/.bots/botfarm/workspaces/x": "*botfarm*", "/off/a": "", "/workshop": "",
	} {
		if got := DirPatternMatchedBy(dir, "/home/me", patterns); got != want {
			t.Errorf("%q matched by %q, want %q", dir, got, want)
		}
	}
	if got := ClaudeDirBlockedBy("/work/a", "", []string{"/work"}); got != DirPatternMatchedBy("/work/a", "", []string{"/work"}) {
		t.Fatal("the two lists match differently")
	}
	// Recursive "**" glob segments match zero or more nested directories (e.g. ephemeral automation workspaces).
	recPat := []string{"~/multica_workspaces_*/**/codex-home"}
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"/home/me/multica_workspaces_1/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/issue-42/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/issue-42/codex-home/sessions", true},
		{"/home/me/multica_workspaces_1/ws1/other-home", false},
		{"/home/me/.codex", false},
	} {
		if got := DirPatternMatchedBy(tc.dir, "/home/me", recPat) != ""; got != tc.want {
			t.Errorf("recursive glob %q: got %v, want %v", tc.dir, got, tc.want)
		}
	}
	if _, ok := CleanDirPattern("~/**"); ok {
		t.Error("~/** covers everything under home and must be rejected")
	}
}

func TestCleanDirPatternRejectsRecursiveWildcardCatchAlls(t *testing.T) {
	for _, everything := range []string{
		"/**/**", "/**/*", "/*/**", "**/*", "**/**", "*/**",
		"//**//*//", "/a/../**/*",
		"~/**/**", "~/*/**", "~/**/*", "~/a/../**",
	} {
		if got, ok := CleanDirPattern(everything); ok {
			t.Errorf("CleanDirPattern(%q) = (%q, true), want rejected catch-all", everything, got)
		}
	}
	for in, want := range map[string]string{
		"~/*":         "~/*",
		"/opt/*":      "/opt/*",
		"/opt/**":     "/opt/**",
		"~/work/**":   "~/work/**",
		"/*/*":        "/*/*",
		"*botfarm*":   "*botfarm*",
		"/opt/a/../b": "/opt/a/../b",
	} {
		if got, ok := CleanDirPattern(in); !ok || got != want {
			t.Errorf("CleanDirPattern(%q) = (%q, %v), want (%q, true)", in, got, ok, want)
		}
	}
}

// A Windows computer's folder can be named by its drive or share path, held to the same refusals as / and ~/
// patterns, and matched as #27781 matches it (#32635).
func TestWindowsDirPatterns(t *testing.T) {
	for in, want := range map[string]string{
		`C:\work`:                     `C:\work`,
		` D:/repos/bots/ `:            `D:/repos/bots`,
		`d:\Work\\`:                   `d:\Work`,
		`\\server\share\bots\`:        `\\server\share\bots`,
		`C:\Users\me\.automation\*`:   `C:\Users\me\.automation\*`,
		`C:\work\**\codex-home`:       `C:\work\**\codex-home`,
		`C:\*\*`:                      `C:\*\*`,
		`C:\Users\me`:                 `C:\Users\me`,
		`\\server\share\users\me\[a]`: `\\server\share\users\me\[a]`,
	} {
		got, ok := CleanDirPattern(in)
		if !ok || got != want || !ValidDirPattern(got) {
			t.Errorf("CleanDirPattern(%q) = (%q, %v), valid %v; want (%q, true), valid", in, got, ok, ValidDirPattern(got), want)
		}
	}
	for _, everything := range []string{`C:\`, `C:/`, `c:\\`, `C:\*`, `C:\**`, `C:\**\*`, `C:/*/**`, `C:\a\..\**`, `C:\..`,
		`\\server\share`, `\\server\share\`, `\\server\share\*`, `\\server\share\**`} {
		if got, ok := CleanDirPattern(everything); ok {
			t.Errorf("CleanDirPattern(%q) = (%q, true), want a refused catch-all", everything, got)
		}
	}
	for _, bad := range []string{`C:\work\[`, `\\*\share\x`, `\\server\sh?re\x`, `C:work`, `work\x`} {
		if ValidDirPattern(bad) {
			t.Errorf("ValidDirPattern(%q) = true", bad)
		}
	}
	if got := CleanClaudeDirPatterns([]string{`D:\claude-work\`, `C:\`, `D:\claude-work`}); !slices.Equal(got, []string{`D:\claude-work`}) {
		t.Errorf("CleanClaudeDirPatterns = %q", got)
	}
	if got := CleanCodexDirPatterns([]string{`E:/codex-homes/*`, `E:/**`}); !slices.Equal(got, []string{`E:/codex-homes/*`}) {
		t.Errorf("CleanCodexDirPatterns = %q", got)
	}
	const home = `C:\Users\me`
	patterns := []string{`d:/work`, `\\server\share\bots`, `C:\Users\me\.automation\*`}
	for dir, want := range map[string]string{
		`D:\Work\app\src`:                  `d:/work`,
		`D:\workshop`:                      "",
		`\\SERVER\Share\bots\x`:            `\\server\share\bots`,
		`C:\Users\me\.automation\claude-a`: `C:\Users\me\.automation\*`,
		`C:\Users\me\.automation`:          "",
		`E:\work`:                          "",
	} {
		if got := DirPatternMatchedBy(dir, home, patterns); got != want {
			t.Errorf("DirPatternMatchedBy(%q) = %q, want %q", dir, got, want)
		}
	}
}

// A home reached through a link: either name of it is the same folder, in the dir and in the pattern.
func TestDirPatternMatchedOnLinkedHome(t *testing.T) {
	const home, real = "/home/me", "/data/home/me"
	for _, c := range []struct {
		dir, pattern, real string
		want               bool
	}{
		{"/data/home/me/.bots/botfarm/workspaces/x", "~/.bots/botfarm/*", real, true},
		{"/data/home/me/.bots/botfarm", "~/.bots/botfarm", real, true},
		{"/home/me/.bots/botfarm/w", "/data/home/me/.bots/botfarm", real, true},
		{"/data/home/me/.bots/botfarm/workspaces/x", "~/.bots/botfarm/*", "", false}, // the node never said
		{"/data/home/meow/.bots/botfarm/x", "~/.bots/botfarm/*", real, false},
		{"/data/home/me/code", "~/.bots/botfarm/*", real, false},
	} {
		if got := DirPatternMatchedOn(c.dir, home, c.real, []string{c.pattern}) != ""; got != c.want {
			t.Errorf("%q by %q (real %q) = %v", c.dir, c.pattern, c.real, got)
		}
	}
	for dir, want := range map[string]string{"/data/home/me": home, "/data/home/me/x/": "/home/me/x", "/data/home/meow": "/data/home/meow", "/opt": "/opt"} {
		if got := HomeNamed(dir, home, real); got != want {
			t.Errorf("HomeNamed(%q) = %q", dir, got)
		}
	}
}

func TestDirPatternMatchedWindowsNodePaths(t *testing.T) {
	const home = `C:\Users\me`
	patterns := []string{
		"~/work",
		"~/.automation/*",
		"~/multica_workspaces_*/**/codex-home",
		"*botfarm",
		"/opt/bots",
	}
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{`C:\Users\me\work`, "~/work"},
		{`C:\Users\me\work\a\src`, "~/work"},
		{`c:/users/ME/WORK/sub/`, "~/work"},
		{`C:\Users\me\workshop`, ""},
		{`C:\Users\me\.automation\claude-a`, "~/.automation/*"},
		{`C:\Users\me\.automation\claude-a\nested`, "~/.automation/*"},
		{`C:\Users\me\.automation`, ""},
		{`C:\Users\me\multica_workspaces_1\codex-home`, "~/multica_workspaces_*/**/codex-home"},
		{`C:\Users\me\multica_workspaces_1\ws1\codex-home\sessions`, "~/multica_workspaces_*/**/codex-home"},
		{`C:\Users\me\multica_workspaces_1\ws1\other-home`, ""},
		{`C:\Users\me\my-botfarm\workspaces\x`, "*botfarm"},
		{`C:\Users\me\My-BotFarm\sub`, "*botfarm"},
		{`C:\opt\bots\sub`, ""},
		{`C:\`, ""},
	} {
		if got := DirPatternMatchedBy(tc.dir, home, patterns); got != tc.want {
			t.Errorf("DirPatternMatchedBy(%q, %q) = %q, want %q", tc.dir, home, got, tc.want)
		}
	}

	const uncHome = `\\server\share\users\me`
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{`\\server\share\users\me\work\app`, "~/work"},
		{`\\SERVER\SHARE\Users\Me\Work`, "~/work"},
		{`\\server\share\users\me\workshop`, ""},
	} {
		if got := DirPatternMatchedBy(tc.dir, uncHome, []string{"~/work"}); got != tc.want {
			t.Errorf("DirPatternMatchedBy(%q, %q) = %q, want %q", tc.dir, uncHome, got, tc.want)
		}
	}

	// Linked/junctioned Windows home via DirPatternMatchedOn.
	const realHome = `D:\Users\me`
	for _, tc := range []struct {
		dir, pattern string
		want         bool
	}{
		{`D:\Users\me\.bots\botfarm\workspaces\x`, "~/.bots/botfarm/*", true},
		{`d:/users/me/.bots/botfarm`, "~/.bots/botfarm", true},
		{`C:\Users\me\.bots\botfarm\w`, `D:\Users\me\.bots\botfarm`, true},
		{`D:\Users\meow\.bots\botfarm\x`, "~/.bots/botfarm/*", false},
		{`D:\Users\me\code`, "~/.bots/botfarm/*", false},
	} {
		if got := DirPatternMatchedOn(tc.dir, home, realHome, []string{tc.pattern}) != ""; got != tc.want {
			t.Errorf("DirPatternMatchedOn(%q, %q, %q, [%q]) = %v, want %v", tc.dir, home, realHome, tc.pattern, got, tc.want)
		}
	}
}

// Before a computer has said where its home is, a rule may match whatever it matches for a home that the folder is in, or that the two name
// under different roots. It does not match a folder that no such home puts in it.
func TestDirPatternMayMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, dir string
		want         bool
	}{
		{"~/bots", "/home/user/bots/helper", true},
		{"~/bots", "/data/home/user/bots", true},
		{"~/bots", "/Users/user/bots/helper", true},
		{"~/bots", "/root/bots/helper", true},
		{"~/bots", `C:\Users\user\bots\helper`, true},
		{`C:\Users\Example\bots`, `D:\users\example\Bots\helper`, true},
		{`C:\Users\Example\bots`, `D:\users\other\Bots\helper`, false},
		{"/home/Example/bots", "/data/home/example/bots", false},
		{"~/bots", "/srv/home/bots/helper", true}, // the home may be /srv/home
		{"~/bots", "/home/user/work/bots", true},  // or /home/user/work
		{"~/work/bots", "/home/user/bots", false},
		{"~/bots", "/srv/user/work", false},
		{"~/.orca/bots/*", "/home/user/.orca/bots/helper", true},
		{"/home/user/bots", "/data/home/user/bots/helper", true},
		{"/data/home/user/bots", "/home/user/bots/helper", true},
		{"/home/*/bots", "/data/home/user/bots", true},
		{"/home/user/bots", "/data/home/other/bots", false},
		{"/home/user/bots", "/data/home/user/work", false},
		{"/home/user/bots", "~/bots/helper", true},
		{"/home/user/bots", "~/work", false},
		{"/bots/helper", "/work/bots/helper", false},
		{"/bots/helper", "/bots/helper/notes", true},
		{"/bots/helper", "/home/user/bots/helper", false},
		{"*helper*", "/work/my-helper/x", true},
		{"~/bots", "", false},
		{"/home/user/bots", "", false},
		{"~/bots", "/home", false},
		{"~/bots", "/", false},
	} {
		if got := DirPatternMayMatch(c.dir, []string{"/nowhere", c.pattern}); got != c.want {
			t.Errorf("DirPatternMayMatch(%q, %q) = %t", c.dir, c.pattern, got)
		}
	}
}

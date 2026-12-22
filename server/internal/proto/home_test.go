package proto

import (
	"path/filepath"
	"testing"
)

func TestExpandHome(t *testing.T) {
	for _, c := range []struct{ in, home, want string }{
		{"~", "/home/user", "/home/user"},
		{"~/", "/home/user", filepath.Clean("/home/user")},
		{"~/src/app", "/home/user", filepath.Join("/home/user", "src", "app")},
		{"~/src/../app", "/home/user", filepath.Join("/home/user", "app")},
		{"/srv/app", "/home/user", "/srv/app"},
		{"", "/home/user", ""},
		{"~other/app", "/home/user", "~other/app"},
		{"src/~", "/home/user", "src/~"},
		// An unknown home leaves the path for whoever knows it (the node itself).
		{"~", "", "~"},
		{"~/src", "", "~/src"},
	} {
		if got := ExpandHome(c.in, c.home); got != c.want {
			t.Errorf("ExpandHome(%q, %q) = %q, want %q", c.in, c.home, got, c.want)
		}
	}
}

func TestExpandHomeNativeSeparators(t *testing.T) {
	home := t.TempDir()
	for _, input := range []string{`~\`, `~\src\app`, `~\src\..\app`} {
		want := input // A backslash is part of a POSIX filename, not a home separator.
		if filepath.Separator == '\\' {
			want = filepath.Join(home, input[2:])
		}
		if got := ExpandHome(input, home); got != want {
			t.Errorf("ExpandHome(%q) = %q, want %q", input, got, want)
		}
		if got := ExpandHome(input, ""); got != input {
			t.Errorf("unknown home changed %q to %q", input, got)
		}
	}
}

func TestExpandHomeWindowsNodePaths(t *testing.T) {
	for _, c := range []struct{ in, home, want string }{
		{"~", `C:\Users\me`, `C:\Users\me`},
		{"~/", `C:\Users\me`, `C:\Users\me`},
		{`~\`, `C:\Users\me`, `C:\Users\me`},
		{"~/src/app", `C:\Users\me`, `C:\Users\me\src\app`},
		{`~\src\app`, `C:\Users\me`, `C:\Users\me\src\app`},
		{"~/../me/.persona", `C:\Users\me`, `C:\Users\me\.persona`},
		{`~\..\me\.persona`, `C:\Users\me`, `C:\Users\me\.persona`},
		{"~/../../etc", `C:\Users\me`, `C:\etc`},
		{`~\src\..\app`, `c:/Users/me/`, `C:\Users\me\app`},
		{"~/src/app", `\\server\share\users\me`, `\\server\share\users\me\src\app`},
		{`~\src\app`, `\\server\share\users\me`, `\\server\share\users\me\src\app`},
		{"~/../../../other", `\\server\share\users\me`, `\\server\share\other`},
		{`~other\app`, `C:\Users\me`, `~other\app`},
	} {
		if got := ExpandHome(c.in, c.home); got != c.want {
			t.Errorf("ExpandHome(%q, %q) = %q, want %q", c.in, c.home, got, c.want)
		}
	}
}

func TestHomeNamedWindowsNodePaths(t *testing.T) {
	for _, c := range []struct {
		dir, home, real, want string
	}{
		{`D:\Users\me`, `C:\Users\me`, `D:\Users\me`, `C:\Users\me`},
		{`d:/users/me/work/app/`, `C:\Users\me`, `D:\Users\me`, `C:\Users\me\work\app`},
		{`D:\Users\meow\work`, `C:\Users\me`, `D:\Users\me`, `D:\Users\meow\work`},
		{`C:\Users\me\work`, `C:\Users\me`, `c:\users\me`, `C:\Users\me\work`},
		{`\\nas\data\me\work`, `\\server\share\me`, `\\nas\data\me`, `\\server\share\me\work`},
		{`E:\sub`, `C:\Users\me`, `E:\`, `C:\Users\me\sub`},
	} {
		if got := HomeNamed(c.dir, c.home, c.real); got != c.want {
			t.Errorf("HomeNamed(%q, %q, %q) = %q, want %q", c.dir, c.home, c.real, got, c.want)
		}
	}
}

func TestHomeNamedPOSIXPaths(t *testing.T) {
	for _, c := range []struct {
		dir, home, real, want string
	}{
		{"/data/home/me", "/home/me", "/data/home/me", "/home/me"},
		{"/data/home/me/work/app/", "/home/me", "/data/home/me", "/home/me/work/app"},
		{"/data/home/meow/work", "/home/me", "/data/home/me", "/data/home/meow/work"},
		{"/", "/home/me", "/", "/home/me"},
		{"/sub", "/home/me", "/", "/home/me/sub"},
		{"//sub/a/", "/home/me", "/", "/home/me/sub/a"},
		{"sub", "/home/me", "/", "sub"},
		{"", "/home/me", "/", ""},
		{"/home/me/work", "/", "/home/me", "/work"},
	} {
		if got := HomeNamed(c.dir, c.home, c.real); got != c.want {
			t.Errorf("HomeNamed(%q, %q, %q) = %q, want %q", c.dir, c.home, c.real, got, c.want)
		}
	}
}

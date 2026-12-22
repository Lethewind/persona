package writeboundary

import "testing"

func TestCheckCommandGitGrepClusteredShortOpenPagerFlag(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"git grep -n pattern",
		"git grep -in pattern",
		"git grep -eOpen",
		"git grep -neOpen",
		"git grep -e -Osh -- README.md",
		"git grep -eA -- -Osh",
		"git grep -A 3 -- -Osh",
		"git grep -e -- -- -Osh",
		"git grep -fOpen.txt",
		"git grep -n -- -Osh",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"git grep -Osh pattern",
		"git grep -nOsh pattern",
		"git grep -iO'sh -c \"touch " + f.repo + "/pwn\"' pattern",
		"git grep -inO sh pattern",
		"git grep -lOsh pattern",
		"git grep -n -iOsh pattern",
		"git grep -e -- -nOsh -e pattern -- README.md",
		"git grep -ne -- -nOsh -e pattern -- README.md",
		"git grep -f -- -nOsh pattern",
		"git grep -e -- --open-files-in-pager=sh -e pattern",
		"git grep --parent-basename -- -nOsh pattern",
		"git grep --pa -- -nOsh pattern",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

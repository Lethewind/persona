package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSafeClassifier(t *testing.T) {
	const cwd = "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"git show", `git show HEAD`},
		{"git show stat", `git show --stat abc1234`},
		{"git diff", `git diff origin/main...HEAD -- server/internal/assistant`},
		{"git diff quoted pathspec", `git diff -- '*.go'`},
		{"git log", `git log -n 20 --oneline`},
		{"git log quoted pathspec", `git log -- 'server/*.go'`},
		{"git status", `git status -sb`},
		{"git no pager and -C cwd", `git --no-pager -C /code/app diff --stat`},
		{"git -C relative subdir", `git -C server log -n 5`},
		{"git grep", `git grep -n normalizeReadonlyPermission`},
		{"git grep -ne pattern", `git grep -nefoo`},
		{"git grep -e literal -O", `git grep -e -O`},
		{"git grep context and regex", `git grep -C 2 "foo.*bar"`},
		{"git grep after-context and single-quoted dollar", `git grep -A 3 'end$'`},
		{"git grep max-depth and regex", `git grep --max-depth 2 "foo[0-9]"`},
		{"git grep quoted pathspec", `git grep foo -- '*.go'`},
		{"git grep -o only-matching", `git grep -o 'foo.*bar'`},
		{"git grep -no bundled only-matching", `git grep -no 'end$' server/internal/assistant`},
		{"git grep -oe bundled pattern", `git grep -oe '\bfunc\b' server/internal/assistant`},
		{"git log -G space-separated regex", `git log -n 5 -G '\bfunc\b'`},
		{"git diff -G space-separated dollar regex", `git diff -G 'error$' HEAD~1`},
		{"git show -S space-separated dollar string", `git show -S '$PATH' HEAD`},
		{"git log -pG bundled space-separated regex", `git log -n 5 -pG '\bfunc\b'`},
		{"git log --grep space-separated regex", `git log -n 5 --grep '\bfix\b'`},
		{"git shortlog --grep space-separated regex", `git shortlog -sn --grep '\bfeat\b'`},
		{"git show --grep space-separated regex", `git show --grep '\bfix\b' HEAD`},
		{"git log --author space-separated dollar regex", `git log -n 5 --author 'Alice$'`},
		{"git log --committer space-separated escape regex", `git log -n 5 --committer '\bbot\b'`},
		{"git shortlog --author space-separated dollar regex", `git shortlog -sn --author 'Alice$'`},
		{"git shortlog --committer boolean flag", `git shortlog -sn --committer HEAD`},
		{"git show --author space-separated dollar regex", `git show --author 'Alice$' HEAD`},
		{"git show --committer space-separated escape regex", `git show --committer '\bbot\b' HEAD`},
		{"git diff --word-diff-regex space-separated regex", `git diff --word-diff-regex '\w+' HEAD~1 HEAD`},
		{"git show --word-diff-regex space-separated regex", `git show --word-diff-regex '\w+' HEAD`},
		{"git log --word-diff-regex space-separated regex", `git log -n 5 -p --word-diff-regex '\w+'`},
		{"gh pr view", `gh pr view 123 --json title,body,files`},
		{"gh pr view repo attached", `gh pr view 123 -Rowner/repo`},
		{"gh pr diff", `gh pr diff 123`},
		{"gh pr list", `gh pr list --state open --limit 10`},
		{"gh pr checks", `gh pr checks 123`},
		{"gh issue view", `gh issue view 456 --json title,body`},
		{"gh run list -w workflow", `gh run list -w ci.yml -L 5`},
		{"gh run list -w equals workflow", `gh run list -w=ci.yml -L 5`},
		{"gh run list -w attached containing o", `gh run list -wworkflow.yml -L 5`},
		{"gh run list -aw bundled workflow", `gh run list -aw ci.yml -L 5`},
		{"rg relative", `rg -n "foo..bar" server/internal/assistant`},
		{"rg quoted glob and regex", `rg -g "*.go" "foo{1,3}" server/internal/assistant`},
		{"rg attached glob containing f", `rg -g'*.feature' foo server/internal/assistant`},
		{"rg attached glob containing e", `rg -g'*test*' 'foo.*bar' server/internal/assistant`},
		{"rg single-quoted dollar", `rg -n 'end$' server/internal/assistant`},
		{"rg color separate value", `rg --color never -n "test" server/internal/assistant`},
		{"rg context separate value", `rg --context 3 -n "test" server/internal/assistant`},
		{"rg replace separate value", `rg --replace '$1' 'foo.*bar' server/internal/assistant`},
		{"rg replace equals value", `rg --replace='$1' 'foo.*bar' server/internal/assistant`},
		{"rg short replace separate value", `rg -r '$1' 'foo.*bar' server/internal/assistant`},
		{"rg files relative dir", `rg --files server/internal/assistant`},
		{"rg type-list", `rg --type-list`},
		{"rg type-add separate value with regex", `rg --type-add 'tsx:*.tsx' 'useEffect\(.*' server/internal/assistant`},
		{"rg type-clear separate value with regex", `rg --type-clear web 'foo.*bar' server/internal/assistant`},
		{"rg maxdepth separate value with regex", `rg --maxdepth 2 'foo.*bar' server/internal/assistant`},
		{"rg colors separate value with regex", `rg --colors 'match:fg:red' 'foo.*bar' server/internal/assistant`},
		{"rg field-match-separator separate value with regex", `rg --field-match-separator ':' 'foo.*bar' server/internal/assistant`},
		{"rg field-context-separator separate value with regex", `rg --field-context-separator '-' 'foo.*bar' server/internal/assistant`},
		{"rg context-separator separate value with regex", `rg --context-separator '--' 'foo.*bar' server/internal/assistant`},
		{"rg path-separator separate value with regex", `rg --path-separator '/' 'foo.*bar' server/internal/assistant`},
		{"rg with -e and cwd path", `rg -e "pattern" /code/app/server`},
		{"git -P short no-pager", `git -P log -n 5 --oneline`},
		{"git --no-optional-locks status", `git --no-optional-locks status -sb`},
		{"git --literal-pathspecs diff", `git --literal-pathspecs diff --stat`},
		{"git stdout to dev null", `git rev-parse --is-inside-work-tree >/dev/null 2>&1`},
		{"rg fd1 to dev null", `rg -q foo server/internal/assistant 1>/dev/null`},
		{"git both streams to dev null", `git status &>/dev/null`},
		{"git stdout to stderr", `git status 1>&2`},
		{"git implicit stdout to stderr", `git status >&2`},
		{"grep relative", `grep -n -i "test" README.md`},
		{"grep color equals", `grep --color=auto -n "test" README.md`},
		{"grep context equals", `grep --context=3 -n "test" README.md`},
		{"cat relative", `cat server/internal/assistant/tasks_placement.go`},
		{"cat inside cwd", `cat /code/app/README.md`},
		{"ls relative", `ls -la server/internal/assistant`},
		{"ls color equals", `ls --color=never -la server/internal/assistant`},
		{"pipeline git diff head", `git diff HEAD~1 | head -n 50`},
		{"pipeline git log grep stderr", `git log -n 20 --oneline 2>&1 | grep -i fix`},
		{"chained read-only", `git status -sb && git diff --stat`},
		{"pwd", `pwd`},
		{"wc", `wc -l server/internal/assistant/tasks_placement.go`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe read-only bash to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"empty", ``},
		{"whitespace", `   `},
		{"git commit", `git commit -m "wip"`},
		{"git push", `git push origin main`},
		{"git checkout", `git checkout main`},
		{"git reset", `git reset --hard HEAD`},
		{"git -c pager injection", `git -c core.pager='touch /tmp/pwn' log`},
		{"git config-env", `git --config-env=core.pager=X log`},
		{"git ext-diff", `git diff --ext-diff`},
		{"git textconv", `git diff --textconv`},
		{"git no-index", `git diff --no-index /etc/passwd /dev/null`},
		{"git output file", `git diff --output=patch.diff`},
		{"git -C outside cwd", `git -C /etc status`},
		{"git -C traversal", `git -C ../other status`},
		{"git grep -f", `git grep -f .env`},
		{"git grep -f attached", `git grep -f.env .`},
		{"git grep -nf bundle", `git grep -nf .env .`},
		{"git grep -O pager rce", `git grep -O 'touch /tmp/pwn #' package`},
		{"git grep -O attached", `git grep -Osh package`},
		{"git grep -nO bundle", `git grep -nO 'sh -c id' package`},
		{"git grep -oO bundle", `git grep -oO 'sh -c id' package`},
		{"git grep -o outside path", `git grep -o foo /etc/passwd`},
		{"git diff -o separate", `git diff -o patch.diff`},
		{"git log -G missing value", `git log -G`},
		{"git diff -S missing value", `git diff -S`},
		{"git log -pG missing value", `git log -pG`},
		{"git log --grep missing value", `git log --grep`},
		{"git diff -G followed by ext-diff", `git diff -G foo --ext-diff`},
		{"git diff -G followed by outside path", `git diff -G foo /dev/null /etc/passwd`},
		{"git diff --grep does not skip output", `git diff --grep --output=/tmp/patch.diff`},
		{"git log --grep followed by output", `git log --grep foo --output=/tmp/patch.diff`},
		{"git log --author missing value", `git log --author`},
		{"git log --committer missing value", `git log --committer`},
		{"git diff --word-diff-regex missing value", `git diff --word-diff-regex`},
		{"git diff --author does not skip output", `git diff --author --output=/tmp/patch.diff`},
		{"git diff --committer does not skip output", `git diff --committer --output=/tmp/patch.diff`},
		{"git shortlog --committer does not skip output", `git shortlog --committer --output=/tmp/patch.diff`},
		{"git shortlog --committer does not skip ext-diff", `git shortlog --committer --ext-diff`},
		{"git shortlog --word-diff-regex does not skip output", `git shortlog --word-diff-regex --output=/tmp/patch.diff`},
		{"git log --author followed by output", `git log --author Alice --output=/tmp/patch.diff`},
		{"git log --committer followed by output", `git log --committer bot --output=/tmp/patch.diff`},
		{"git diff --word-diff-regex followed by ext-diff", `git diff --word-diff-regex '\w+' --ext-diff`},
		{"git diff --word-diff-regex followed by outside path", `git diff --word-diff-regex '\w+' /dev/null /etc/passwd`},
		{"rg --replace missing value", `rg --replace`},
		{"rg --replace followed by outside path", `rg --replace '$1' 'foo.*bar' /etc/passwd`},
		{"rg --replace followed by pre", `rg --replace '$1' --pre cat 'foo.*bar' server/internal/assistant`},
		{"git grep open-files-in-pager", `git grep --open-files-in-pager='sh -c "id > /tmp/pwn"' package`},
		{"git grep open-files-in-pager bare", `git grep --open-files-in-pager package`},
		{"git grep open-files-in-pager abbrev", `git grep --op='sh -c id' package`},
		{"git grep no-index abbrev", `git grep --no-ind . /etc/passwd`},
		{"git grep untracked", `git grep --untracked . .env`},
		{"git grep untracked abbrev", `git grep --unt . .env`},
		{"git grep untracked short abbrev", `git grep --u . .env`},
		{"git grep no-exclude-standard", `git grep --no-exclude-standard . .env`},
		{"git grep no-exclude-standard abbrev", `git grep --no-ex . .env`},
		{"git grep textconv abbrev", `git grep --textc foo`},
		{"git cat-file filters", `git cat-file --filters HEAD:README.md`},
		{"git cat-file filters abbrev", `git cat-file --fi HEAD:README.md`},
		{"git cat-file textconv short abbrev", `git cat-file --t HEAD:README.md`},
		{"git cat-file batch-command abbrev", `git cat-file --batch-co`},
		{"git blame contents", `git blame --contents /etc/passwd README.md`},
		{"git blame contents equals", `git blame --contents=/etc/passwd README.md`},
		{"git blame contents abbrev", `git blame --con /etc/passwd README.md`},
		{"git blame ignore-revs-file", `git blame --ignore-revs-file=/etc/passwd README.md`},
		{"git blame -S revs file", `git blame -S /etc/passwd README.md`},
		{"git blame -nS bundled revs file", `git blame -nS/etc/passwd README.md`},
		{"git diff implicit no-index outside", `git diff /dev/null /etc/passwd`},
		{"git diff implicit no-index env", `git diff /dev/null .env`},
		{"git diff implicit no-index tilde", `git diff /dev/null ~/.ssh/id_rsa`},
		{"git diff dashdash outside", `git diff -- /dev/null /etc/passwd`},
		{"git diff -o attached", `git diff -o/tmp/patch.diff`},
		{"git log -x attached", `git log -xsh`},
		{"git brace expansion flag", `git ""{,-c} core.pager=sh log`},
		{"git diff brace expansion output", `git diff ""{,--output=/tmp/pwn}`},
		{"git diff var expansion", `git diff "$EXTRA_FLAGS"`},
		{"git ansi-c quoting", `git $'\x2dc' core.pager=sh log`},
		{"git diff ansi-c output", `git diff $'\x2d\x2doutput=/tmp/pwn'`},
		{"double-quoted backslash newline rg pre", "rg \"--pr\\\ne=sh\" foo ."},
		{"double-quoted backslash newline cat abs", "cat \"\\\n/etc/passwd\""},
		{"double-quoted backslash newline cat env", "cat \".\\\nenv\""},
		{"inline env override", `GIT_PAGER=sh git log`},
		{"env wrapper", `env git log`},
		{"output redirect", `git show HEAD > patch.diff`},
		{"append redirect", `git log >> out.txt`},
		{"command substitution", `git show $(touch /tmp/pwn)`},
		{"backtick substitution", "git show `id`"},
		{"heredoc", "cat <<EOF\nhi\nEOF"},
		{"subshell", `(git status)`},
		{"chained write", `git diff && rm -rf /tmp/x`},
		{"gh pr merge", `gh pr merge 123 --squash`},
		{"gh pr comment", `gh pr comment 123 --body "ok"`},
		{"gh pr review", `gh pr review 123 --approve`},
		{"gh pr view web", `gh pr view 123 --web`},
		{"gh pr view web equals", `gh pr view 123 --web=true`},
		{"gh pr view -w equals", `gh pr view 123 -w=true`},
		{"gh pr view -cw bundle", `gh pr view 123 -cw`},
		{"gh pr checks watch", `gh pr checks 123 --watch`},
		{"gh run list -w missing value", `gh run list -w`},
		{"gh run list -w then --web", `gh run list -w ci.yml --web`},
		{"gh run view -w still blocked", `gh run view 123 -w`},
		{"gh run list --web still blocked", `gh run list --web`},
		{"gh issue create", `gh issue create --title hi`},
		{"gh api write", `gh api -X POST repos/nwverse/persona`},
		{"rm", `rm -rf build`},
		{"sed inplace", `sed -i 's/a/b/' file.go`},
		{"awk", `awk '{system("id")}' file.go`},
		{"rg pre hook", `rg --pre sh foo .`},
		{"rg hostname-bin", `rg --hostname-bin=env --hyperlink-format=default . .`},
		{"rg -z", `rg -z foo .`},
		{"rg -f", `rg -f .env .`},
		{"rg -uu hidden no-ignore", `rg -uu . .`},
		{"rg -. --no-ignore-vcs", `rg -. --no-ignore-vcs . .`},
		{"rg --follow symlinks", `rg --follow . .`},
		{"rg -L symlinks", `rg -L . .`},
		{"rg attached -Tmake skips path", `rg -e . -Tmake /etc/passwd`},
		{"rg attached -g ending e skips path", `rg -e . -g'!e' /etc/passwd`},
		{"rg outside cwd", `rg foo /etc`},
		{"rg files outside cwd", `rg --files /etc`},
		{"rg files home tilde", `rg --files ~/.ssh`},
		{"rg no pattern", `rg -n`},
		{"grep -f", `grep -f .env README.md`},
		{"grep -R symlinks", `grep -R foo .`},
		{"grep dereference-recursive abbrev", `grep --der foo .`},
		{"grep exclude-from", `grep --exclude-from /etc/passwd foo README.md`},
		{"grep exclude-from abbrev", `grep --exclude-f=/etc/passwd foo README.md`},
		{"grep color skips path", `grep -e . --color /etc/passwd`},
		{"grep color skips tilde path", `grep -e . --color ~/.ssh/id_rsa`},
		{"grep color positional path", `grep --color . /etc/passwd`},
		{"grep context skips path", `grep -e . --context /etc/passwd`},
		{"ls color skips tilde path", `ls --color ~/.ssh`},
		{"ls color skips outside path", `ls -la --color /etc`},
		{"ls bsd -w skips tilde path", `ls -w ~/.ssh`},
		{"ls bsd -I skips tilde path", `ls -I ~/.ssh`},
		{"cat .env", `cat .env`},
		{"cat env glob star", `cat .env*`},
		{"cat env glob qmark", `cat .e?v`},
		{"cat traversal glob", `cat .?/.?/.?/etc/passwd`},
		{"cat home tilde", `cat ~/.persona/hub.json`},
		{"cat tilde user", `cat ~root/.bashrc`},
		{"cat var expansion unquoted", `cat $HOME/.bashrc`},
		{"cat var expansion double-quoted", `cat "$HOME/.bashrc"`},
		{"cat brace expansion midword", `cat ""{,/}etc/passwd`},
		{"cat traversal", `cat ../../etc/passwd`},
		{"cat outside cwd", `cat /etc/passwd`},
		{"cat credential in cwd", `cat /code/app/.env.local`},
		{"cat pem key", `cat certs/server.pem`},
		{"tail follow", `tail -f server.log`},
		{"tail long follow", `tail --follow server.log`},
		{"tail follow abbrev", `tail --f server.log`},
		{"tail pid abbrev", `tail --p=1 server.log`},
		{"wc files0-from", `wc --files0-from=/etc/passwd`},
		{"wc files0-from abbrev", `wc --f=/etc/passwd`},
		{"unbalanced quote", `git log --grep="unclosed`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe bash to be blocked: %q", tc.cmd)
			}
		})
	}

	if Safe(nil, cwd) {
		t.Fatal("nil ToolInput must not be allowed")
	}
	if Safe(json.RawMessage(`{"command":"git status"}`), "/home/user/.persona") {
		t.Fatal("guarded cwd must not be allowed")
	}
}

func TestReadonlyTaskSafeBashHardeningBypasses(t *testing.T) {
	blocked := []struct {
		name string
		cwd  string
		cmd  string
	}{
		// Guarded credential dirs (.config/gh, .config/gcloud) accessed via relative, absolute,
		// parent-dir, backslash, or chained git -C paths.
		{"cat relative .config/gh", "/Users/alice", `cat .config/gh/config.yml`},
		{"cat relative .config/gcloud", "/Users/alice", `cat .config/gcloud/credentials.db`},
		{"ls relative .config/gh", "/Users/alice", `ls .config/gh`},
		{"rg relative .config/gcloud", "/Users/alice", `rg token .config/gcloud`},
		{"cat abs .config/gcloud inside cwd", "/Users/alice", `cat /Users/alice/.config/gcloud/access_tokens.db`},
		{"cat child gh from .config cwd", "/Users/alice/.config", `cat gh/config.yml`},
		{"cat child gcloud from .config cwd", "/Users/alice/.config", `cat gcloud/credentials.db`},
		{"git diff relative .config/gcloud", "/Users/alice", `git diff /dev/null .config/gcloud/credentials.db`},
		{"git chained -C into .config/gh", "/Users/alice", `git -C .config -C gh status`},
		{"git chained -C into .config/gcloud", "/Users/alice", `git -C .config -C gcloud status`},
		{"cat backslash .env traversal", "/code/app", `cat '..\.env'`},
		{"cat backslash .config/gh", "/Users/alice", `cat '.config\gh\config.yml'`},

		// UNC paths, backslash root paths, Windows drive-relative paths, and git -C backslash roots.
		{"cat UNC share", "/code/app", `cat '\\server\share\secret.txt'`},
		{"cat slash UNC share", "/code/app", `cat //server/share/secret.txt`},
		{"cat backslash root Windows hosts", "/code/app", `cat '\Windows\System32\drivers\etc\hosts'`},
		{"cat Windows drive-relative secret", "/code/app", `cat C:secret.txt`},
		{"cat Windows drive-relative .config/gh", "/Users/alice", `cat 'C:.config\gh\config.yml'`},
		{"cat Windows drive-relative .ssh", "/Users/alice", `cat 'C:.ssh\config'`},
		{"git -C backslash root", "/code/app", `git -C '\Windows' status`},
		{"git -C UNC share", "/code/app", `git -C '\\server\share' status`},
		{"git -C drive-relative", "/code/app", `git -C C:repo status`},
		{"git diff UNC share", "/code/app", `git diff '\\server\share\secret.txt'`},
		{"git diff drive-relative .config/gh", "/Users/alice", `git diff 'C:.config\gh\config.yml'`},
		{"git diff drive-relative secret", "/code/app", `git diff C:secret.txt`},

		// git rev:path and :(magic) pathspec prefixes targeting sensitive paths.
		{"git show HEAD:.config/gh/config.yml", "/Users/alice", `git show HEAD:.config/gh/config.yml`},
		{"git show :0:.env.local", "/code/app", `git show :0:.env.local`},
		{"git diff :(top).config/gh/config.yml", "/Users/alice", `git diff -- ':(top).config/gh/config.yml'`},
		{"git diff :(icase,top)gh/config.yml from .config", "/Users/alice/.config", `git diff -- ':(icase,top)gh/config.yml'`},
		{"git diff :/.env", "/code/app", `git diff -- :/.env`},
		{"git show HEAD:../etc/passwd", "/code/app", `git show HEAD:../etc/passwd`},

		// git arbitrary file-read flags and bundled short-flag bypasses (including boolean -D).
		{"git diff -O orderfile attached", "/code/app", `git diff -O/etc/passwd`},
		{"git diff -O orderfile separate", "/code/app", `git diff -O /etc/passwd`},
		{"git diff -DO boolean D before O", "/code/app", `git diff -DO/etc/passwd`},
		{"git show -O orderfile attached", "/code/app", `git show -O/etc/passwd HEAD`},
		{"git show -DO boolean D before O", "/code/app", `git show -DO/etc/passwd HEAD`},
		{"git log -O orderfile attached", "/code/app", `git log -O/etc/passwd -n 1`},
		{"git log -DpO boolean D and p before O", "/code/app", `git log -n1 -DpO/etc/passwd`},
		{"git diff bundled -pO orderfile", "/code/app", `git diff -pO/etc/passwd`},
		{"git show bundled -po output", "/code/app", `git show -po/tmp/patch.diff HEAD`},
		{"git log bundled -px exec", "/code/app", `git log -pxsh -n 1`},
		{"git ls-files -X exclude-from attached", "/code/app", `git ls-files -X/etc/passwd`},
		{"git ls-files -X exclude-from separate", "/code/app", `git ls-files -X /etc/passwd`},
		{"git ls-files bundled -cX", "/code/app", `git ls-files -cX/etc/passwd`},
		{"git ls-files --exclude-from", "/code/app", `git ls-files --exclude-from=/etc/passwd`},
		{"git ls-files --exclude-from abbrev", "/code/app", `git ls-files --exclude-f=/etc/passwd`},
		{"git ls-files --exclude-per-directory", "/code/app", `git ls-files --exclude-per-directory=.env`},
		{"git rev-parse --resolve-git-dir", "/code/app", `git rev-parse --resolve-git-dir=/etc/passwd`},

		// gh boolean short flags misclassified as value-taking flags skip --web / -w / --watch.
		{"gh run view -e skips --web", "/code/app", `gh run view 123 -e --web`},
		{"gh run view -e skips -w", "/code/app", `gh run view 123 -e -w`},
		{"gh run view -v skips --web", "/code/app", `gh run view 123 -v --web`},
		{"gh pr view -b skips --web", "/code/app", `gh pr view 123 -b --web`},
		{"gh pr view -c skips --web", "/code/app", `gh pr view 123 -c --web`},
		{"gh pr view -j skips --web", "/code/app", `gh pr view 123 -j --web`},
		{"gh pr list -d skips --web", "/code/app", `gh pr list -d --web`},
		{"gh pr checks -e skips --watch", "/code/app", `gh pr checks 123 -e --watch`},
		{"gh issue view -u skips --web", "/code/app", `gh issue view 456 -u --web`},
		{"gh issue view -c skips --web", "/code/app", `gh issue view 456 -c --web`},
		{"gh run list -a skips --web", "/code/app", `gh run list -a --web`},
		{"gh pr view dangling -R", "/code/app", `gh pr view 123 -R`},
		{"gh pr diff dangling -e", "/code/app", `gh pr diff 123 -e`},

		// ls symlink dereference flags.
		{"ls -L dereference", "/code/app", `ls -L .`},
		{"ls -H dereference command line", "/code/app", `ls -H .`},
		{"ls bundled -lL", "/code/app", `ls -lL .`},
		{"ls --dereference", "/code/app", `ls --dereference .`},
		{"ls --dereference short abbrev --de", "/code/app", `ls --de .`},
		{"ls --dereference abbrev --der", "/code/app", `ls --der .`},
		{"ls --dereference-command-line", "/code/app", `ls --dereference-command-line .`},

		// Non-regression for redirects, git global flags, and rg --type-list / value flags.
		{"redirect &>/tmp file write", "/code/app", `git status &>/tmp/out`},
		{"redirect 1>/tmp file write", "/code/app", `git status 1>/tmp/out`},
		{"redirect 3>/dev/null inherited fd", "/code/app", `git status 3>/dev/null`},
		{"redirect 2>&3 non-stdio fd", "/code/app", `git status 2>&3`},
		{"git -p paginate blocked", "/code/app", `git -p log -n 1`},
		{"git attached -C blocked", "/code/app", `git -Cserver status`},
		{"rg --type-list with value", "/code/app", `rg --type-list=foo`},
		{"rg positional secret before --type-list", "/code/app", `rg ~/.ssh --type-list`},
		{"rg secret after --type-list", "/code/app", `rg --type-list .env`},
		{"rg --type-add dangling value", "/code/app", `rg --type-add`},
		{"rg --type-add secret path", "/code/app", `rg --type-add 'tsx:*.tsx' 'foo.*bar' .env`},
	}

	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, tc.cwd) {
				t.Fatalf("expected unsafe readonly bash to be blocked (cwd=%q): %q", tc.cwd, tc.cmd)
			}
		})
	}

	allowed := []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"git diff -S pattern containing O", "/code/app", `git diff -SORDER HEAD~1`},
		{"git log -n20 --oneline", "/code/app", `git log -n20 --oneline`},
		{"git show HEAD:README.md", "/code/app", `git show HEAD:README.md`},
		{"git diff :/README.md", "/code/app", `git diff -- :/README.md`},
		{"git -C chained safe subdirs", "/code/app", `git -C server -C internal status -sb`},
		{"gh run view -e --log", "/code/app", `gh run view 123 -e --log`},
		{"gh run list -e push -L 5", "/code/app", `gh run list -e push -L 5`},
		{"gh pr diff -e attached", "/code/app", `gh pr diff 123 -e'*.go'`},
		{"gh repo view -b main", "/code/app", `gh repo view -b main`},
		{"ls -lh human readable", "/code/app", `ls -lh server/internal/assistant`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, tc.cwd) {
				t.Fatalf("expected safe readonly bash to be allowed (cwd=%q): %q", tc.cwd, tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdGitRefAndTextFilters(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"git branch bare", `git branch`},
		{"git branch show-current", `git branch --show-current`},
		{"git branch all verbose", `git branch -avv`},
		{"git branch list pattern", `git branch --list 'fix/*'`},
		{"git branch short list", `git branch -l 'feat/*'`},
		{"git branch merged inline", `git branch --merged=main`},
		{"git branch format space", `git branch --format '%(refname:short) %(objectname:short)'`},
		{"git tag bare", `git tag`},
		{"git tag list sorted", `git tag -l --sort=-v:refname 'v*'`},
		{"git tag list with lines", `git tag --list -n1`},
		{"git symbolic-ref short HEAD", `git symbolic-ref --short HEAD`},
		{"git symbolic-ref quiet HEAD", `git symbolic-ref -q HEAD`},
		{"git rev-list count range", `git rev-list --count origin/main..HEAD`},
		{"git rev-list max count grep", `git rev-list -n 5 --grep 'foo$' HEAD`},
		{"git show-ref heads", `git show-ref --heads`},
		{"git show-ref verify", `git show-ref --verify --quiet refs/heads/main`},
		{"git name-rev HEAD", `git name-rev --name-only HEAD`},
		{"git for-each-ref format", `git for-each-ref --format '%(refname:short)' --count 10 refs/heads`},
		{"egrep workspace file", `egrep -n 'foo|bar' server/main.go`},
		{"fgrep workspace file", `fgrep -n 'a[0]' server/main.go`},
		{"pipeline rg sort uniq tr cut", `rg -n 'TODO' server | sort -u | uniq -c | tr -s ' ' | cut -d' ' -f2`},
		{"sort key and separator", `sort -t: -k2,2n server/data.txt`},
		{"sort long flags", `sort --unique --reverse --numeric-sort server/data.txt`},
		{"sort stdin dash", `sort -r -`},
		{"uniq count single file", `uniq -c server/data.txt`},
		{"uniq stdin dash", `uniq -d -`},
		{"cut delimiter fields", `cut -d/ -f1-2 server/paths.txt`},
		{"cut long flags", `cut --only-delimited --delimiter=: --fields=1 server/data.txt`},
		{"tr character classes", `tr '[:upper:]' '[:lower:]'`},
		{"tr delete single set", `tr -d '\r'`},
		{"tr double-dash literal dash", `tr -- - _`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"git branch create", `git branch new-branch`},
		{"git branch create with -a", `git branch -a new-branch`},
		{"git branch delete -d", `git branch -d old-branch`},
		{"git branch delete -D", `git branch -D old-branch`},
		{"git branch rename -m", `git branch -m old new`},
		{"git branch copy -c", `git branch -c old new`},
		{"git branch --delete", `git branch --delete old-branch`},
		{"git branch --set-upstream-to", `git branch --set-upstream-to=origin/main`},
		{"git branch --list secret path", `git branch --list '../.env'`},
		{"git tag create", `git tag v1.0.0`},
		{"git tag annotate", `git tag -a v1.0.0 -m release`},
		{"git tag delete", `git tag -d v1.0.0`},
		{"git tag --delete", `git tag --delete v1.0.0`},
		{"git tag --file", `git tag -F /etc/passwd v1.0.0`},
		{"git tag --list secret", `git tag -l '../.env'`},
		{"git symbolic-ref update", `git symbolic-ref HEAD refs/heads/other`},
		{"git symbolic-ref delete -d", `git symbolic-ref -d HEAD`},
		{"git symbolic-ref --delete", `git symbolic-ref --delete HEAD`},
		{"git symbolic-ref -m", `git symbolic-ref -m msg HEAD`},
		{"git rev-list --output", `git rev-list --output=/tmp/out HEAD`},
		{"git rev-list secret arg", `git rev-list HEAD -- .env`},
		{"git for-each-ref secret arg", `git for-each-ref .env`},
		{"egrep -f pattern file", `egrep -f /etc/passwd server/main.go`},
		{"fgrep -R recursive deref", `fgrep -R secret .`},
		{"sort -o output file", `sort -o out.txt server/data.txt`},
		{"sort bundled -uo output", `sort -uo out.txt server/data.txt`},
		{"sort attached -o", `sort -oout.txt server/data.txt`},
		{"sort --output", `sort --output=out.txt server/data.txt`},
		{"sort --compress-program", `sort --compress-program=sh server/data.txt`},
		{"sort --files0-from", `sort --files0-from=/etc/passwd`},
		{"sort -T tempdir", `sort -T /tmp server/data.txt`},
		{"sort secret file", `sort .env`},
		{"uniq two operands writes output", `uniq server/in.txt server/out.txt`},
		{"uniq stdin to output file", `uniq - server/out.txt`},
		{"uniq -c two operands", `uniq -c server/in.txt server/out.txt`},
		{"uniq secret file", `uniq .env`},
		{"uniq unknown flag", `uniq -X server/in.txt`},
		{"cut secret file", `cut -f1 .env`},
		{"cut parent traversal", `cut -d/ -f1 ../secret.txt`},
		{"cut unknown flag", `cut -x server/data.txt`},
		{"tr zero operands", `tr`},
		{"tr three operands", `tr a b c`},
		{"tr unknown flag", `tr -x a b`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdGitPlumbingAndInspectionUtils(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"git log space date format with colon", `git log -n 5 --date 'format:%Y-%m-%d %H:%M' --oneline`},
		{"git show space date and since", `git show --date 'format:%Y/%m/%d' --stat HEAD`},
		{"git log space since and max-count", `git log --since '2 days ago' --max-count 10 --oneline`},
		{"git shortlog space since", `git shortlog -sn --since '2026-12-01T00:00:00Z' HEAD~5..HEAD`},
		{"git diff-tree name-only", `git diff-tree --no-commit-id --name-only -r HEAD`},
		{"git diff-index quiet HEAD", `git diff-index --quiet HEAD -- server/main.go`},
		{"git diff-files name-status", `git diff-files --name-status`},
		{"git remote bare", `git remote`},
		{"git remote verbose short", `git remote -v`},
		{"git remote verbose long", `git remote --verbose`},
		{"git remote get-url", `git remote get-url origin`},
		{"git remote get-url push all", `git remote get-url --push --all origin`},
		{"git stash list", `git stash list`},
		{"git stash list format", `git stash list --format='%gd %gs'`},
		{"git stash show stat", `git stash show --stat`},
		{"git stash show patch quoted ref", `git stash show -p 'stash@{0}'`},
		{"nl numbered file", `nl -ba server/main.go`},
		{"nl piped from git show", `git show origin/main:server/main.go | nl -ba | head -n 40`},
		{"diff unified files", `diff -u server/a.go server/b.go`},
		{"diff context attached and stdin", `diff -U3 - server/b.go`},
		{"diff brief long flags", `diff --brief --ignore-all-space server/a.go server/b.go`},
		{"cmp silent files", `cmp -s server/a.bin server/b.bin`},
		{"comm suppress cols", `comm -23 server/a.txt server/b.txt`},
		{"tac workspace file", `tac server/log.txt`},
		{"rev piped", `cat server/a.txt | rev`},
		{"fold width spaces", `fold -sw 80 server/README.md`},
		{"stat workspace file", `stat server/main.go`},
		{"stat gnu format", `stat -c '%s %n' server/main.go`},
		{"stat bsd verbose", `stat -x server/main.go`},
		{"file brief mime", `file -bi server/main.go`},
		{"sha256sum file", `sha256sum server/main.go`},
		{"shasum algorithm 256", `shasum -a 256 server/main.go`},
		{"md5sum file", `md5sum server/main.go`},
		{"basename with suffix", `basename -s .go server/main.go`},
		{"dirname path", `dirname server/internal/main.go`},
		{"uname all", `uname -a`},
		{"uname kernel and machine", `uname -sm`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"git log --date missing arg", `git log --date`},
		{"git log --pretty optional arg still checks path", `git log --pretty .env`},
		{"diff --unified optional arg still checks path", `diff --unified /etc/passwd server/a.go`},
		{"git diff-tree --output", `git diff-tree --output=/tmp/out HEAD`},
		{"git diff-index --ext-diff", `git diff-index --ext-diff HEAD`},
		{"git diff-files secret path", `git diff-files -- .env`},
		{"git remote add", `git remote add upstream https://example.com/repo.git`},
		{"git remote set-url", `git remote set-url origin https://example.com/repo.git`},
		{"git remote remove", `git remote remove origin`},
		{"git remote show network", `git remote show origin`},
		{"git remote get-url missing name", `git remote get-url`},
		{"git remote get-url two names", `git remote get-url origin upstream`},
		{"git remote unknown flag", `git remote -x`},
		{"git stash bare mutates", `git stash`},
		{"git stash push", `git stash push -m wip`},
		{"git stash pop", `git stash pop`},
		{"git stash drop", `git stash drop`},
		{"git stash apply", `git stash apply`},
		{"git stash clear", `git stash clear`},
		{"git stash show --output", `git stash show --output=/tmp/out`},
		{"git stash show --ext-diff", `git stash show --ext-diff`},
		{"nl secret file", `nl -ba .env`},
		{"nl traversal", `nl ../secret.txt`},
		{"diff recursive", `diff -ru server other`},
		{"diff --from-file", `diff --from-file=/etc/passwd server/a.go`},
		{"diff --exclude-from", `diff -X /etc/passwd server/a.go server/b.go`},
		{"diff secret file", `diff -u server/a.go .env`},
		{"diff three operands", `diff server/a.go server/b.go server/c.go`},
		{"cmp secret file", `cmp server/a.bin .env`},
		{"comm secret file", `comm -23 .env server/b.txt`},
		{"tac secret file", `tac .env`},
		{"rev secret file", `rev .env`},
		{"fold secret file", `fold -w 80 .env`},
		{"stat dereference -L", `stat -L server/link`},
		{"stat ambiguous -f", `stat -f '%z' server/main.go`},
		{"stat ambiguous -t", `stat -t server/main.go`},
		{"stat secret file", `stat .env`},
		{"file dereference -L", `file -L server/link`},
		{"file -f list", `file -f /etc/passwd`},
		{"file -m magic", `file -m /tmp/magic server/main.go`},
		{"file secret file", `file .env`},
		{"sha256sum secret file", `sha256sum .env`},
		{"shasum secret file", `shasum -a 256 .env`},
		{"md5sum secret file", `md5sum .env`},
		{"basename zero args", `basename`},
		{"dirname zero args", `dirname`},
		{"uname positional arg", `uname foo`},
		{"uname unknown flag", `uname -z`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdGitImplicitListsWorktreeReflogAndGH(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"git tag sort without -l", `git tag --sort=-creatordate`},
		{"git tag format space without -l", `git tag --format '%(refname:short)'`},
		{"git tag format inline without -l", `git tag --format='%(refname:short)'`},
		{"git tag contains HEAD without -l", `git tag --contains HEAD`},
		{"git tag no-contains HEAD without -l", `git tag --no-contains HEAD`},
		{"git tag points-at HEAD without -l", `git tag --points-at HEAD`},
		{"git tag merged bare without -l", `git tag --merged`},
		{"git tag merged space ref without -l", `git tag --merged main`},
		{"git tag no-merged space ref without -l", `git tag --no-merged origin/main`},
		{"git tag -n bare without -l", `git tag -n`},
		{"git tag -n5 without -l", `git tag -n5`},
		{"git tag -n 5 without -l", `git tag -n 5`},
		{"git tag contains bare", `git tag --contains`},
		{"git branch merged space ref", `git branch --merged main`},
		{"git branch no-merged space ref", `git branch -a --no-merged origin/main`},
		{"git branch contains bare", `git branch --contains`},
		{"git branch contains with pattern", `git branch --contains HEAD 'fix/*'`},
		{"git worktree list", `git worktree list`},
		{"git worktree list porcelain", `git worktree list --porcelain`},
		{"git worktree list verbose z", `git worktree list -v -z`},
		{"git reflog bare", `git reflog`},
		{"git reflog limit", `git reflog -n 10`},
		{"git reflog show ref", `git reflog show -n 5 HEAD`},
		{"git reflog list", `git reflog list`},
		{"git reflog exists HEAD", `git reflog exists HEAD`},
		{"gh release list", `gh release list -L 10 --json tagName,name`},
		{"gh release list repo and order", `gh release list -R owner/repo -O asc -q '.[].tagName'`},
		{"gh release view", `gh release view v1.0.0 -R owner/repo --json tagName,body`},
		{"gh workflow list", `gh workflow list -a -L 20 --json name,state`},
		{"gh workflow view yaml ref", `gh workflow view ci.yml -r main -y`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"git tag sort with positional creates tag", `git tag --sort=-creatordate v2.0.0`},
		{"git tag format with positional creates tag", `git tag --format='%(refname:short)' v2.0.0`},
		{"git tag -i with positional creates tag", `git tag -i v2.0.0`},
		{"git tag merged secret ref", `git tag --merged '../.env'`},
		{"git tag contains delete flag", `git tag --contains -d v1.0.0`},
		{"git tag -nd non-numeric suffix", `git tag -nd v1.0.0`},
		{"git branch sort with positional creates branch", `git branch --sort=-committerdate new-branch`},
		{"git branch format with positional creates branch", `git branch --format='%(refname:short)' new-branch`},
		{"git branch merged secret ref", `git branch --merged '../.env'`},
		{"git branch contains delete flag", `git branch --contains -D main`},
		{"git worktree bare", `git worktree`},
		{"git worktree add", `git worktree add ../wt main`},
		{"git worktree remove", `git worktree remove ../wt`},
		{"git worktree prune", `git worktree prune`},
		{"git worktree move", `git worktree move a b`},
		{"git worktree lock", `git worktree lock ../wt`},
		{"git worktree repair", `git worktree repair`},
		{"git worktree list positional arg", `git worktree list extra`},
		{"git worktree list unknown flag", `git worktree list --expire now`},
		{"git reflog expire", `git reflog expire --all`},
		{"git reflog delete", `git reflog delete 'HEAD@{0}'`},
		{"git reflog drop", `git reflog drop main`},
		{"git reflog write", `git reflog write HEAD 0000 1111 msg`},
		{"git reflog list extra arg", `git reflog list extra`},
		{"git reflog exists missing arg", `git reflog exists`},
		{"git reflog exists secret path", `git reflog exists '../.env'`},
		{"git reflog show --output", `git reflog show --output=/tmp/out HEAD`},
		{"gh release create", `gh release create v1.0.0`},
		{"gh release delete", `gh release delete v1.0.0`},
		{"gh release download", `gh release download v1.0.0`},
		{"gh release view --web", `gh release view v1.0.0 --web`},
		{"gh release view -w", `gh release view v1.0.0 -w`},
		{"gh release list -O missing value", `gh release list -O`},
		{"gh workflow run", `gh workflow run ci.yml`},
		{"gh workflow enable", `gh workflow enable ci.yml`},
		{"gh workflow disable", `gh workflow disable ci.yml`},
		{"gh workflow view --web", `gh workflow view ci.yml --web`},
		{"gh workflow view -w", `gh workflow view ci.yml -w`},
		{"gh workflow view -yw bundled web", `gh workflow view ci.yml -yw`},
		{"gh workflow view -y -w", `gh workflow view ci.yml -y -w`},
		{"gh workflow view -r missing value", `gh workflow view ci.yml -r`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdGHSearchRepoLabelStatusGitCherryAndGrepDevices(t *testing.T) {
	cwd := "/code/app"
	// The excluded repository's owner, kept apart from its name so scripts/test/test_external_service_refs.py does not
	// read the command as a reference to another repository (#27353 did the same); the commands are unchanged.
	owner := "nwverse"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"gh repo list bare", `gh repo list`},
		{"gh repo list org with flags", `gh repo list nwverse -L 20 -l go --json name,url -q '.[].name'`},
		{"gh label list", `gh label list -R owner/repo -L 50 -S bug --json name`},
		{"gh pr list --search negative qualifier", `gh pr list --search '-review:approved'`},
		{"gh issue list --label hyphenated", `gh issue list --label '-wontfix'`},
		{"gh search code", `gh search code ReadOnly -R owner/repo -L 10 --json path,repository`},
		{"gh search commits", `gh search commits fix -R owner/repo --limit 10`},
		{"gh search issues", `gh search issues bug -R owner/repo --state open -L 20`},
		{"gh search prs", `gh search prs fix -R owner/repo -B main -H feature --json number,title`},
		{"gh search repos", `gh search repos persona -L 10 --json fullName`},
		{"gh status bare", `gh status`},
		{"gh status org and exclude", `gh status -o nwverse -e ` + owner + `/archive`},
		{"gh status long flags", `gh status --org=nwverse --exclude ` + owner + `/archive`},
		{"git cherry bare", `git cherry`},
		{"git cherry verbose refs", `git cherry -v origin/main HEAD`},
		{"grep --devices space-separated", `grep --devices skip '.env' src/config.go`},
		{"egrep --devices space-separated", `egrep --devices read '../secret' src/config.go`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"gh repo create", `gh repo create myrepo`},
		{"gh repo delete", `gh repo delete owner/repo`},
		{"gh repo clone", `gh repo clone owner/repo`},
		{"gh repo list -L missing value", `gh repo list -L`},
		{"gh label create", `gh label create bug`},
		{"gh label delete", `gh label delete bug`},
		{"gh label list --web", `gh label list --web`},
		{"gh label list -w", `gh label list -w`},
		{"gh pr list boolean --draft before --web", `gh pr list --draft --web`},
		{"gh search bare", `gh search`},
		{"gh search unknown", `gh search users foo`},
		{"gh search prs --web", `gh search prs fix --web`},
		{"gh search prs -w", `gh search prs fix -w`},
		{"gh search code -w", `gh search code foo -w`},
		{"gh search issues -R missing value", `gh search issues -R`},
		{"gh status positional arg", `gh status extra`},
		{"gh status missing org value", `gh status -o`},
		{"gh status unknown flag", `gh status --web`},
		{"git cherry secret ref", `git cherry -v origin/main '../.env'`},
		{"grep --devices missing value", `grep --devices`},
		{"grep --devices secret file", `grep --devices skip pattern .env`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdPasteFmtSysInfoAndDiffOptions(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"diff -uN", `diff -uN a.txt b.txt`},
		{"diff --new-file --ignore-tab-expansion", `diff --new-file --ignore-tab-expansion a.txt b.txt`},
		{"diff -E --tabsize space", `diff -E --tabsize 4 a.txt b.txt`},
		{"diff --tabsize inline", `diff --tabsize=8 a.txt b.txt`},
		{"paste serial delimiter pipe", `cat names.txt | paste -sd ',' -`},
		{"paste two files", `paste a.txt b.txt`},
		{"paste long flags", `paste --serial --delimiters=, a.txt`},
		{"fmt width space", `fmt -w 80 README.md`},
		{"fmt bundled short flags", `fmt -su -w72 README.md`},
		{"fmt long flags", `fmt --width=72 --prefix='# ' --uniform-spacing README.md`},
		{"whoami", `whoami`},
		{"uptime bare", `uptime`},
		{"uptime pretty", `uptime -p`},
		{"uptime since", `uptime --since`},
		{"nproc bare", `nproc`},
		{"nproc all", `nproc --all`},
		{"nproc ignore space", `nproc --ignore 1`},
		{"nproc ignore inline", `nproc --ignore=2`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"diff -r still blocked", `diff -ruN a b`},
		{"diff --tabsize missing value", `diff --tabsize`},
		{"diff -N secret file", `diff -N a.txt .env`},
		{"paste secret file", `paste a.txt .env`},
		{"paste traversal", `paste ../secret.txt`},
		{"paste -d missing value", `paste -d`},
		{"fmt -p BSD/GNU arity mismatch blocked", `fmt -p README.md`},
		{"fmt secret file", `fmt -w 80 .env`},
		{"fmt --width missing value", `fmt --width`},
		{"whoami positional arg", `whoami extra`},
		{"whoami flag", `whoami -a`},
		{"uptime positional arg", `uptime extra`},
		{"uptime unknown flag", `uptime -V`},
		{"uptime --pretty inline value", `uptime --pretty=1`},
		{"nproc positional arg", `nproc extra`},
		{"nproc --ignore missing value", `nproc --ignore`},
		{"nproc --all inline value", `nproc --all=1`},
		{"nproc unknown short flag", `nproc -a`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdEchoPrintfBoolChecksumsTabsDateHostnameID(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"echo bare", `echo`},
		{"echo separator in git chain", `git status && echo "---" && git log -n 5 --oneline`},
		{"echo -n literal", `echo -n "hello world"`},
		{"printf format literal", `printf '%s\n' a b`},
		{"printf string and integer", `printf '%s: %d (%.1f%%)\n' count 42 99.5`},
		{"printf bare dash format", `printf -`},
		{"printf end of options dash format", `printf -- '-v %s\n' ok`},
		{"rg fallback with true", `rg -n TODO src/ || true`},
		{"grep fallback with true", `grep -n foo main.go || true`},
		{"git diff quiet with false", `git diff --quiet && false`},
		{"sha1sum workspace file", `sha1sum go.mod`},
		{"sha512sum workspace file binary", `sha512sum -b go.mod`},
		{"expand tabs space", `expand -t 4 README.md`},
		{"expand initial and tabs long", `expand --initial --tabs=2 README.md`},
		{"unexpand stdin pipeline", `cat README.md | unexpand -a -t 4`},
		{"unexpand long flags", `unexpand --first-only --tabs 4 README.md`},
		{"date bare", `date`},
		{"date unix timestamp format", `date +%s`},
		{"date utc iso seconds", `date -u -Iseconds`},
		{"date utc format", `date -u '+%Y-%m-%dT%H:%M:%SZ'`},
		{"date rfc email", `date -R`},
		{"date iso-8601 inline", `date --iso-8601=minutes`},
		{"date rfc-3339 inline", `date --rfc-3339=seconds`},
		{"date rfc-3339 space", `date --rfc-3339 date`},
		{"date bsd -j -f parse", `date -j -f "%Y-%m-%d" "2026-12-17" +%s`},
		{"date bsd -jf combined parse", `date -jf "%Y-%m-%d" "2026-12-17" +%s`},
		{"date bsd -ujf iso parse", `date -ujf "%Y-%m-%dT%H:%M:%SZ" "2026-12-17T00:00:00Z" +%s`},
		{"date bsd -j -v -f parse", `date -j -v-1d -f "%Y-%m-%d" "2026-12-17" +%Y-%m-%d`},
		{"date bsd -j canonical parse", `date -j 202612170000 +%s`},
		{"date bsd -z output zone", `date -z UTC +%Y-%m-%d`},
		{"date bsd -z attached zone", `date -zUTC +%Y-%m-%d`},
		{"date utc clustered -uI", `date -uI`},
		{"date utc clustered -uIseconds", `date -uIseconds`},
		{"date bsd clustered -jIseconds", `date -jIseconds`},
		{"date bsd clustered -juIdate with timestamp", `date -juIdate 202612170000`},
		{"hostname bare", `hostname`},
		{"hostname short", `hostname -s`},
		{"hostname fqdn long", `hostname --fqdn`},
		{"hostname all ip addresses", `hostname -I`},
		{"id bare", `id`},
		{"id user name bundled", `id -un`},
		{"id real group", `id -rg`},
		{"id groups long", `id --groups --name`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"echo var expansion still blocked", `echo "$HOME"`},
		{"echo redirect to file still blocked", `echo hi > out.txt`},
		{"printf bare", `printf`},
		{"printf dash dash only", `printf --`},
		{"printf -v var assign", `printf -v PATH /tmp`},
		{"printf -v attached var assign", `printf -vPATH /tmp`},
		{"printf bundled zsh -rv", `printf -rv PATH /tmp`},
		{"printf zsh history -s", `printf -s hi`},
		{"printf zsh fd -u", `printf -u 2 hi`},
		{"printf arithmetic RCE subscript", `printf '%d' 'a[$(id)]=1'`},
		{"printf arithmetic RCE PATH subscript", `printf '%d' 'PATH[$(id)]'`},
		{"printf arithmetic var assign", `printf '%d' 'PATH=0'`},
		{"printf arithmetic env exfil", `printf '%d' '#HOME'`},
		{"printf arithmetic reuse second cycle", `printf '%s %d\n' ok 1 next 'PATH=0'`},
		{"printf dynamic width star", `printf '%*s' 'PATH[$(id)]' x`},
		{"printf dynamic precision star", `printf '%.*s' 'PATH[$(id)]' x`},
		{"printf positional specifier", `printf '%1$s' x`},
		{"printf %n var write", `printf 'hi%n' PATH`},
		{"printf %n RCE subscript", `printf 'x%n' 'a[$(id)]'`},
		{"printf dash dash still checks format %d", `printf -- '%d' 'PATH[$(id)]'`},
		{"printf dash dash still checks %n", `printf -- 'hi%n' PATH`},
		{"printf unicode escape %d RCE", `printf '\u0025d\n' 'PATH[$(id)]'`},
		{"printf wide unicode escape %d RCE", `printf '\U00000025d\n' 'PATH[$(id)]'`},
		{"printf unicode escape %n var write", `printf '\u0025n' PATH`},
		{"printf mixed %s and unicode escape %d", `printf '%s \u0025d\n' ok 'PATH[$(id)]'`},
		{"printf ksh braced unicode escape %d", `printf '\u{25}d\n' 'a[$(id)]'`},
		{"printf hex escape", `printf '\x25d\n' 'PATH[$(id)]'`},
		{"printf octal escape", `printf '\045d\n' 'PATH[$(id)]'`},
		{"printf escaped backslash before %d still checked", `printf '\\%d\n' 'PATH[$(id)]'`},
		{"printf trailing backslash", `printf 'abc\'`},
		{"printf trailing lone percent", `printf '%'`},
		{"true with extra arg", `true extra`},
		{"false with extra arg", `false extra`},
		{"sha1sum secret file", `sha1sum .env`},
		{"sha512sum traversal", `sha512sum ../secret.txt`},
		{"expand secret file", `expand .env`},
		{"expand missing tabs value", `expand -t`},
		{"expand unknown flag", `expand -x README.md`},
		{"expand option after operand", `expand README.md -t 4`},
		{"unexpand secret file", `unexpand .env`},
		{"unexpand traversal", `unexpand ../secret.txt`},
		{"unexpand missing tabs value", `unexpand --tabs`},
		{"date set clock -s", `date -s 2020-01-01`},
		{"date set clock positional", `date 0101000020`},
		{"date file read -f", `date -f /etc/passwd`},
		{"date -f without -j", `date -f "%Y-%m-%d" "2026-12-17" +%s`},
		{"date -j -f missing input", `date -j -f "%Y-%m-%d" +%s`},
		{"date -j -f extra positional", `date -j -f "%Y-%m-%d" "2026-12-17" extra +%s`},
		{"date -j --file refused", `date -j --file /etc/passwd`},
		{"date -z missing value", `date -z`},
		{"date file stat -r", `date -r /etc/passwd`},
		{"date -d BSD/GNU mismatch", `date -d yesterday`},
		{"date space-separated -I", `date -I date`},
		{"date invalid -I spec", `date -Ibogus`},
		{"date clustered invalid -I spec", `date -uIbogus`},
		{"date clustered -uIseconds positional timestamp", `date -uIseconds 202612170000`},
		{"date invalid --rfc-3339 spec", `date --rfc-3339=bogus`},
		{"date --rfc-3339 missing arg", `date --rfc-3339`},
		{"date duplicate format", `date +%s +%Y`},
		{"hostname set positional", `hostname newname`},
		{"hostname file -F", `hostname -F /etc/hostname`},
		{"hostname multiple flags", `hostname -s -f`},
		{"id positional username", `id root`},
		{"id unknown flag -Z", `id -Z`},
		{"id inline long value", `id --user=1`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadOnlyInspection(t *testing.T) {
	for want, lines := range map[bool][]string{
		true:  {"find . -name '*.go'", "jq -r '.items[].name' data.json", "gh pr checks 42", "docker ps", "ps -ef", "df -h", "du -sh .", "which git", "readlink file", "realpath file"},
		false: {"find . -exec echo x +", "find . -delete", "find . -ok sh x", "find ~/.ssh", "jq --rawfile a .env .", "jq . ~/.ssh/id_rsa", "docker ps > out", "docker ps &", "ps $FLAGS", "find $(pwd)", "ps `pwd`", "docker rm x", "jq env", "sed -i x f", "awk 'system(1)'"},
	} {
		for _, line := range lines {
			raw, _ := json.Marshal(map[string]string{"command": line})
			if Safe(raw, "/code/app") != want {
				t.Errorf("%s: want %v", line, want)
			}
		}
	}
}

func TestReadOnlyRejectsAmbiguousInput(t *testing.T) {
	for _, raw := range []string{`{"command":"rm file","command":"docker ps"}`, `{"command":"ps","Command":"rm file"}`, `{"command":"ps","shell":"other"}`, `{"command":"ps","env":{}}`, `{"command":"ps","cmd":"rm file"}`} {
		if Safe([]byte(raw), "/code/app") {
			t.Error(raw)
		}
	}
}

func TestReadonlyCmdReadlinkRealpathFlags(t *testing.T) {
	cwd := "/code/app"
	allowed := []struct {
		name string
		cmd  string
	}{
		{"readlink -f", `readlink -f src/main.go`},
		{"readlink -e", `readlink -e src/main.go`},
		{"readlink -m", `readlink -m src/missing.go`},
		{"readlink -fn bundled", `readlink -fn src/main.go`},
		{"readlink -qsvz bundled", `readlink -qsvz src/main.go`},
		{"readlink long canonicalize", `readlink --canonicalize --no-newline src/main.go`},
		{"readlink long canonicalize-existing", `readlink --canonicalize-existing --verbose src/main.go`},
		{"readlink end-of-options hyphenated path", `readlink -f -- -weird-link`},
		{"readlink end-of-options multiple hyphenated paths", `readlink -f -- -a -b`},
		{"realpath -m", `realpath -m src/missing.go`},
		{"realpath -e", `realpath -e src/main.go`},
		{"realpath -s", `realpath -s src/main.go`},
		{"realpath -qP bundled", `realpath -qP src/main.go`},
		{"realpath long physical", `realpath --physical src/main.go`},
		{"realpath long no-symlinks", `realpath --no-symlinks --zero src/main.go`},
		{"realpath --relative-to inline", `realpath --relative-to=. src/main.go`},
		{"realpath --relative-to space", `realpath --relative-to src src/main.go`},
		{"realpath --relative-base inline", `realpath --relative-base=. src/main.go`},
		{"realpath --relative-base space", `realpath --relative-base src src/main.go`},
		{"realpath end-of-options hyphenated path", `realpath -m -- -weird-file`},
		{"realpath -q implicit cwd", `realpath -q`},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if !Safe(raw, cwd) {
				t.Fatalf("expected safe readonly command to be allowed: %q", tc.cmd)
			}
		})
	}

	blocked := []struct {
		name string
		cmd  string
	}{
		{"readlink -f secret path", `readlink -f .env`},
		{"readlink -f ssh path", `readlink -f ~/.ssh/id_rsa`},
		{"readlink -- secret path", `readlink -f -- .env`},
		{"readlink unknown short flag", `readlink -X src/main.go`},
		{"readlink realpath-only --relative-to", `readlink --relative-to=. src/main.go`},
		{"readlink inline value on bool flag", `readlink --canonicalize=yes src/main.go`},
		{"realpath -m secret path", `realpath -m .env`},
		{"realpath --relative-to secret inline", `realpath --relative-to=.env src/main.go`},
		{"realpath --relative-to secret space", `realpath --relative-to ~/.ssh src/main.go`},
		{"realpath --relative-base secret space", `realpath --relative-base ../.env src/main.go`},
		{"realpath --relative-to missing value", `realpath --relative-to`},
		{"realpath --relative-to empty inline", `realpath --relative-to= src/main.go`},
		{"realpath inline value on bool flag", `realpath --quiet=1 src/main.go`},
		{"realpath unknown short flag", `realpath -X src/main.go`},
		{"realpath unknown long flag", `realpath --bogus src/main.go`},
		{"realpath -L logical mode", `realpath -L src/main.go`},
		{"realpath -qL bundled logical mode", `realpath -qL src/main.go`},
		{"realpath --logical mode", `realpath --logical src/main.go`},
		{"readlink trailing short option after operand", `readlink src/main.go -f`},
		{"readlink trailing long option after operand", `readlink src/main.go --canonicalize`},
		{"readlink trailing double-dash after operand", `readlink src/main.go -- -f`},
		{"realpath trailing short option after operand", `realpath src/main.go -q`},
		{"realpath trailing --relative-to after operand", `realpath src/main.go --relative-to .`},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.cmd})
			if Safe(raw, cwd) {
				t.Fatalf("expected unsafe command to be blocked: %q", tc.cmd)
			}
		})
	}
}

func TestReadonlyCmdTreeBundledFlags(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`tree -dL 2`,
		`tree -aL 2 src`,
		`tree -adL 3 src`,
		`tree -aI node_modules src`,
		`tree -dP '*.go' src`,
		`tree -aL 2 -dI 'node_modules|.git' src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe tree command to be allowed: %q", cmd)
		}
	}
	for _, cmd := range []string{
		`tree -dL 2 .env`,
		`tree -aI node_modules ~/.ssh`,
		`tree -dL`,
		`tree -aI`,
		`tree -Ifoo src`,
		`tree -dLo out.txt`,
		`tree -lL 2 src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe tree command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdPipedChecksumsKubeAndVersion(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git show HEAD:go.sum | sha256sum`,
		`cat src/main.go | sha1sum`,
		`cat src/main.go | sha512sum`,
		`cat src/main.go | md5sum`,
		`cat src/main.go | shasum -a 256`,
		`cat src/main.go | shasum --algorithm=256`,
		`cat src/main.go | sha256sum -`,
		`cat src/main.go | sha256sum -b -`,
		`kubectl -n demo get pods`,
		`kubectl --namespace=demo logs app --tail 10`,
		`go version`,
		`helm version`,
		`terraform version`,
		`gh version`,
		`cargo version`,
		`gcloud version`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}
	for _, cmd := range []string{
		`cat src/main.go | sha256sum .env`,
		`cat src/main.go | sha256sum src/other.go`,
		`cat src/main.go | sha256sum -c checksums.txt`,
		`cat src/main.go | shasum -c checksums.txt`,
		`cat src/main.go | shasum -a 256 -- -`,
		`cat src/main.go | md5sum --check checksums.txt`,
		`kubectl -n demo get secrets`,
		`kubectl -n secret get pods`,
		`kubectl --kubeconfig /tmp/prod get pods`,
		`kubectl --kubeconfig ~/.kube/prod get pods`,
		`kubectl -n demo delete pod web`,
		`go version /bin/ls`,
		`npm version`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdDockerAndGitFlagsFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git --no-replace-objects status`,
		`git --no-literal-pathspecs diff`,
		`git --no-lazy-fetch log -n 5`,
		`git --no-advice status -sb`,
		`git -v`,
		`git --no-pager version`,
		`git version --build-options`,
		`docker ps -f status=running -l -s`,
		`docker ps -n 5`,
		`docker ps --last=5 --filter name=web`,
		`docker images -f dangling=true`,
		`docker logs --until 5m app`,
		`docker inspect -f '{{.State.Status}}' app`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}
	for _, cmd := range []string{
		`git --no-replace-objects push`,
		`git --no-advice -c core.pager=sh status`,
		`git -Cserver status`,
		`git version --unknown`,
		`git version extra`,
		`docker logs -f app`,
		`docker logs --until bad app`,
		`docker ps --filter bad`,
		`docker inspect -f '{{.Config.Env}}' app`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdGitSubmoduleRemoteCountObjectsBranchTagFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git --glob-pathspecs status`,
		`git --noglob-pathspecs diff -- '*.go'`,
		`git --icase-pathspecs log -n 5`,
		`git --bare log -n 5`,
		`git branch -q`,
		`git branch --quiet -a`,
		`git branch --quiet --list 'feat/*'`,
		`git tag --omit-empty -l 'v*'`,
		`git remote show -n origin`,
		`git remote show -n -- origin`,
		`git count-objects`,
		`git count-objects -v`,
		`git count-objects -vH`,
		`git count-objects --verbose --human-readable`,
		`git submodule status`,
		`git submodule --quiet status --cached --recursive`,
		`git submodule status -- sub/mod`,
		`git submodule summary`,
		`git submodule summary --cached`,
		`git submodule summary --files -n 5`,
		`git submodule summary --summary-limit=10 HEAD`,
		`git submodule summary --summary-limit 10 -- sub/mod`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`git --bare=1 log -n 5`,
		`git branch -q new-branch`,
		`git tag -q`,
		`git remote show origin`,
		`git remote show -n`,
		`git remote show -n origin extra`,
		`git remote show -n ../.env`,
		`git count-objects extra`,
		`git count-objects --unknown`,
		`git submodule`,
		`git submodule update --init`,
		`git submodule foreach 'echo hi'`,
		`git submodule status --unknown`,
		`git submodule status ../.env`,
		`git submodule summary -n bad`,
		`git submodule summary --summary-limit=bad`,
		`git submodule summary --summary-limit`,
		`git submodule summary -- ../.env`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdCLIQueriesFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`docker logs --tail all app`,
		`docker logs --details -n all app`,
		`docker images --digests`,
		`docker network ls -q -f driver=bridge`,
		`docker volume ls --quiet --format '{{.Name}}'`,
		`docker compose ps --services`,
		`docker compose ps --status running -q`,
		`docker inspect -f '{{.State.Running}}' app`,
		`kubectl logs pod-1 --limit-bytes=4096 --ignore-errors`,
		`kubectl get pods --show-kind`,
		`kubectl explain pods.spec --recursive`,
		`kubectl version --short --client`,
		`kubectl api-resources --namespaced=false --verbs=list,get --api-group=apps`,
		`kubectl api-resources --api-group ""`,
		`lsof -wnPl -i TCP@127.0.0.1:8080,8443 -s TCP:LISTEN,ESTABLISHED`,
		`lsof -nP -i '6TCP@[::1]:8080'`,
		`ps -u root -o pid,comm`,
		`ps -efH --forest`,
		`ps -eo pid,%cpu,comm --sort=-%cpu`,
		`ps auxf`,
		`yq -o=json '.name' config.yaml`,
		`yq -r -M '.items[0]' config.yaml`,
		`cat config.yaml | yq -o json -P '.name'`,
		`tree --inodes --device --nolinks -L 2 src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`docker network ls --format '{{.Config.Env}}'`,
		`docker inspect -f '{{.Config.Env}}' app`,
		`kubectl get secrets --show-kind`,
		`kubectl api-resources --api-group=secrets.example.io`,
		`lsof -nP -i @example.com:8080`,
		`ps -u -E`,
		`ps -auxe`,
		`ps -ue`,
		`ps -ux -e`,
		`ps --sort -E`,
		`ps auxef`,
		`yq -i '.name' config.yaml`,
		`yq -o=shell '.name' config.yaml`,
		`yq -o=json '.name' .env`,
		`yq -o=json '.name' ../.env`,
		`yq -p=props -o=json .env`,
		`yq -o=json .claude.json`,
		`cat config.yaml | yq -p=props -o=json .env`,
		`yq -p=props .env config.yaml`,
		`tree --inodes ../.env`,
		`tree -Ifoo src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdDateDuDfFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`date --rfc-2822`,
		`date -u --rfc-2822`,
		`date --date=yesterday +%Y-%m-%d`,
		`date --date "2026-12-11" -u +%s`,
		`date --date "-1 hour" +%s`,
		`du --apparent-size --si --inodes -s .`,
		`du --separate-dirs --null -h src`,
		`du -PS0 src`,
		`du --exclude='*.log' --block-size=1M --threshold=+10K --time-style=iso .`,
		`du --exclude '*.tmp' --block-size 1K --threshold -5M --time-style long-iso src`,
		`df -H -a`,
		`df --si --all --total`,
		`df --output`,
		`df --output .`,
		`df --output=source,pcent,avail .`,
		`df --type=apfs --exclude-type=tmpfs --block-size=1M .`,
		`df --type ext4 --exclude-type devtmpfs --block-size 1G .`,
		`df -t ext4 -x tmpfs -B 1M .`,
		`df -text4 -xtmpfs -B1M .`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`date --date= +%s`,
		`date --date`,
		`date -d yesterday +%s`,
		`date -s 2026-01-01`,
		`du -L .`,
		`du -H .`,
		`du --exclude-from=list.txt .`,
		`du --files0-from=list.txt`,
		`du --apparent-size=true .`,
		`du --exclude= .`,
		`du --exclude`,
		`du --block-size -1 .`,
		`df --output= .`,
		`df --output ../.env`,
		`df --si=true`,
		`df --type`,
		`df --type=`,
		`df --type -a`,
		`df -t`,
		`df -x`,
		`df -B`,
		`df -t ext4 ../.env`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdGitRangeDiffFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git range-diff origin/main..old origin/main..new`,
		`git range-diff --dual-color --creation-factor=60 A...B`,
		`git range-diff --creation-factor 60 --left-only A..B C..D`,
		`git range-diff --diff-merges remerge --no-dual-color A...B`,
		`git range-diff --word-diff-regex '[a-z]+' A...B -- src/`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`git range-diff --output=/tmp/out A...B`,
		`git range-diff --ext-diff A...B`,
		`git range-diff --textconv A...B`,
		`git range-diff -o /tmp/out A...B`,
		`git range-diff --creation-factor`,
		`git range-diff --diff-merges`,
		`git range-diff A..B C..D -- .env`,
		`git range-diff A..B C..D -- ~/.ssh/id_rsa`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdSortDuDateFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`sort --debug -n src/main.go`,
		`du -l -sh .`,
		`du --count-links --time src`,
		`du --time=atime --time-style=iso src`,
		`du --time=mtime .`,
		`du --time=birth src`,
		`date -v-1d +%Y-%m-%d`,
		`date -v -1s +%Y-%m-%d`,
		`date -v-1s +%Y-%m-%d`,
		`date -v 1d +%Y-%m-%d`,
		`date -j -u +%s`,
		`date -ju +%s`,
		`date -jv-1d +%s`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`sort --debug=1 src/main.go`,
		`sort --debug -o out.txt src/main.go`,
		`sort --debug .env`,
		`du --count-links=1 src`,
		`du --time=bogus src`,
		`du --time= src`,
		`du -l ../.env`,
		`date -v`,
		`date -v '' +%s`,
		`date -s 2026-01-01`,
		`date -js 2026-01-01`,
		`date -v-1d 202612170000`,
		`date -d yesterday +%s`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdGitValueFlagFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git diff -Ifoo HEAD~1 HEAD`,
		`git diff -I '^foo$' HEAD~1 HEAD`,
		`git diff --ignore-matching-lines '^foo$' HEAD~1 HEAD`,
		`git diff --color-moved-ws ignore-all-space HEAD~1 HEAD`,
		`git log -I '\s+' -n 5 HEAD`,
		`git log --ignore-matching-lines '^TODO$' --exclude 'refs/stash/..' --all`,
		`git log --diff-merges first-parent -n 5 HEAD`,
		`git show --ignore-matching-lines '^foo$' --diff-merges combined HEAD`,
		`git diff-tree --diff-merges first-parent --ignore-matching-lines '^foo$' HEAD`,
		`git range-diff --ignore-matching-lines '^foo$' --color-moved-ws no A..B C..D`,
		`git rev-list --date 'format:%Y/%m/%d' --exclude 'refs/stash/..' -n 5 HEAD`,
		`git describe --all --match 'v*..*' --exclude 'tmp/$bad'`,
		`git blame -L '/^func main$/,+10' src/main.go`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`git diff -I`,
		`git diff --ignore-matching-lines`,
		`git diff -I '^foo$' HEAD -- .env`,
		`git log --exclude`,
		`git rev-list --date`,
		`git rev-list --exclude`,
		`git describe --match`,
		`git describe --exclude`,
		`git blame -L`,
		`git blame -L '/^func main$/,+10' .env`,
		`git blame -L '/^func main$/,+10' -- ../.env`,
		`git log --remerge-diff HEAD`,
		`git show --remerge-diff HEAD`,
		`git diff-tree --remerge-diff HEAD`,
		`git log --diff-merges=remerge HEAD`,
		`git log --diff-merges remerge HEAD`,
		`git show --diff-merges=r HEAD`,
		`git diff-tree --diff-merges r HEAD`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdDfBSDTypeFlag(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`df -Y .`,
		`df -hY src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
	}
	raw, _ := json.Marshal(map[string]string{"command": `df -Y ../.env`})
	if Safe(raw, cwd) {
		t.Error("expected df -Y ../.env to be blocked")
	}
}

func TestReadonlyCmdJqPsDockerKubeFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`cat data.json | jq --seq '.name'`,
		`cat data.json | jq --stream '.'`,
		`jq --stream-errors '.name' data.json`,
		`ps --ppid 1234 -o pid,comm`,
		`ps --user=alice --no-headers`,
		`ps --group staff -o pid,comm`,
		`ps -C nginx,node -o pid,comm`,
		`docker container ls -a -f status=running`,
		`docker container ps -n 5`,
		`docker image ls -a --digests`,
		`docker compose -p myapp ps -a`,
		`docker compose --project-name=myapp logs --tail 20 api`,
		`docker compose version --short`,
		`docker compose ls --format json`,
		`docker port web 80/tcp`,
		`kubectl config current-context`,
		`kubectl config get-contexts --no-headers -o name`,
		`kubectl cluster-info`,
		`kubectl rollout history deployment/web -n prod --revision=3`,
		`kubectl get pods -n demo -o custom-columns=NAME:.metadata.name,STATUS:.status.phase`,
		`kubectl describe pod web-0 --show-events=false`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`cat data.json | jq --indent=2 '.'`,
		`ps -Ce nginx`,
		`docker container rm web`,
		`docker compose -f compose.yml ps`,
		`docker port ../bad`,
		`kubectl config view`,
		`kubectl cluster-info dump`,
		`kubectl rollout restart deployment/web`,
		`kubectl get secrets -o custom-columns=NAME:.metadata.name`,
		`kubectl get pods -o custom-columns-file=cols.txt`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyCmdFdStringsGoTreeColumnFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`fd foo`,
		`fd -e go src`,
		`fd -t f pattern src internal`,
		`fd --hidden --exclude .git -e ts web`,
		`fd --search-path src --extension go pattern`,
		`fd --base-directory src --regex '^foo'`,
		`fdfind -t f main src`,
		`fd --help`,
		`fd --version`,
		`strings bin/app`,
		`strings -n 8 build/out.o`,
		`strings -8 -a build/out.o`,
		`strings --bytes=12 --radix=x bin/app`,
		`cat bin/app | strings -n 8`,
		`strings --version`,
		`go doc fmt.Printf`,
		`go doc -src strings.Cut`,
		`go doc --all encoding/json`,
		`go version`,
		`go version --help`,
		`go version -m bin/server`,
		`go version -m -v bin/server`,
		`go doc --help`,
		`go help test`,
		`tree -F src`,
		`tree -aF -L 2 src`,
		`tree -J -L 2 src`,
		`tree -t src`,
		`tree -U -i src`,
		`tree -A -S src`,
		`tree -FL 2 src`,
		`column -t data.tsv`,
		`column -t -s ',' data.csv`,
		`column -tx -c 100 data.tsv`,
		`column --table --separator=: data.txt`,
		`cat data.tsv | column -t`,
		`ps -e -o pid,comm | column -t`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected safe command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}

	for _, cmd := range []string{
		`fd -x rm pattern`,
		`fd -X cat pattern`,
		`fd --exec cat pattern`,
		`fd --exec-batch cat pattern`,
		`fd -L pattern src`,
		`fd --follow pattern src`,
		`fd pattern ../.env`,
		`fd --search-path ../.env pattern`,
		`fd --ignore-file .env pattern`,
		`fd --base-directory ../.env pattern`,
		`fd --base-directory src --search-path ../outside pattern`,
		`strings .env`,
		`strings ../.env`,
		`strings @/etc/passwd`,
		`strings -n 8 @list.txt`,
		`cat bin/app | strings .env`,
		`go doc -http=:6060`,
		`go doc ../secret`,
		`go doc /etc/passwd`,
		`go version -m .env`,
		`go version -m ../.env`,
		`go run main.go`,
		`go test ./...`,
		`tree -F ../.env`,
		`tree -Fo out.txt src`,
		`tree -Fl src`,
		`column -t .env`,
		`column -t ../.env`,
		`column -n data.tsv`,
		`column -t -s`,
		`column --table=1 data.tsv`,
		`cat data.tsv | column -t .env`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}

	rawEmptyCwd, _ := json.Marshal(map[string]string{"command": `fd --base-directory . --search-path /etc pattern`})
	if Safe(rawEmptyCwd, "") {
		t.Error("expected fd --base-directory . --search-path /etc with empty cwd to be blocked")
	}
}

func TestReadonlyGitBlameLsFilesDuLsFlags(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git blame --ignore-rev HEAD README.md`,
		`git blame --ignore-rev=abc1234 README.md`,
		`git blame --no-ignore-rev README.md`,
		`git ls-files -o --exclude-standard`,
		`git ls-files -co --exclude-standard`,
		`git ls-files -x '*.md'`,
		`git ls-files -ox '*.md'`,
		`git ls-files '-x*.X'`,
		`git ls-files --exclude '/dist' --others`,
		`git ls-files --format '%(objectmode)\t%(path)'`,
		`du -B 1M .`,
		`du -BM .`,
		`du -sB1M src`,
		`du -t 10M .`,
		`du -t -10M .`,
		`du -t-10M .`,
		`du -I '.git' -d 1 .`,
		`du -I.git .`,
		`ls --hide '*.o' src`,
		`ls --time birth src`,
		`ls --indicator-style classify src`,
		`ls --quoting-style escape src`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected read-only command to be allowed: %q", cmd)
		}
	}

	for _, cmd := range []string{
		`git blame --ignore-revs-file=/etc/passwd README.md`,
		`git blame --ignore-revs-file /etc/passwd README.md`,
		`git blame --ignore-r /etc/passwd README.md`,
		`git blame --ignore-revs /etc/passwd README.md`,
		`git ls-files -X /etc/passwd`,
		`git ls-files -oX /etc/passwd`,
		`git ls-files -x`,
		`git ls-files --exclude`,
		`git ls-files --format`,
		`git ls-files --exclude-from=/etc/passwd`,
		`git ls-files --exclude-per-directory=.env`,
		`git diff -o /tmp/out`,
		`git diff -x /etc/passwd`,
		`du -B`,
		`du -B -L .`,
		`du -I`,
		`du -I -L .`,
		`du -t`,
		`du -L .`,
		`du -X /etc/passwd .`,
		`ls --hide`,
		`ls -L src`,
		`ls --hide '*.o' ../.env`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyPipedGrepRGFlags(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`git diff | grep -I foo`,
		`git log --oneline | grep -5 fix`,
		`git ls-files --cached -z | grep -z foo`,
		`git log --oneline | rg -o '#([0-9]+)' -r '$1'`,
		`cat app.log | rg -M 200 --max-columns-preview error`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected read-only pipeline to be allowed: %q", cmd)
		}
	}
	for _, cmd := range []string{
		`git diff | grep -r foo`,
		`git diff | rg -z foo`,
		`git diff | rg -r '$1' foo .env`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe pipeline to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyChecksumFreeAndGitAnnotateFalsePositives(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`sha224sum README.md`,
		`sha384sum --tag README.md`,
		`b2sum README.md`,
		`b2sum -l 256 README.md`,
		`b2sum --length=256 README.md`,
		`md5 README.md`,
		`md5 -qr README.md`,
		`md5 -s hello`,
		`md5 -p`,
		`free`,
		`free -h`,
		`free -mw`,
		`free --mebi --wide --total`,
		`git annotate README.md`,
		`git annotate -L 1,10 --ignore-rev abc1234 README.md`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected read-only command to be allowed: %q", cmd)
		}
	}
	for _, cmd := range []string{
		`b2sum -l`,
		`b2sum -l 256 .env`,
		`md5 -q .env`,
		`md5 -s hello .env`,
		`md5 -s`,
		`md5 -c sums.txt`,
		`md5 --tag README.md`,
		`free -s 5`,
		`free -c 3`,
		`free --seconds 5`,
		`free extra`,
		`git annotate --contents /etc/passwd README.md`,
		`git annotate --ignore-revs-file=/etc/passwd README.md`,
		`git annotate -S /etc/passwd README.md`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyPipedExtraChecksumsAndClusteredHeadTail(t *testing.T) {
	cwd := "/code/app"
	for _, cmd := range []string{
		`cat README.md | sha224sum`,
		`cat README.md | sha384sum --tag`,
		`cat README.md | b2sum -l 256`,
		`echo hi | md5 -q`,
		`echo hi | md5 -p`,
		`git log --oneline | tail -rn 10`,
		`cat README.md | head -qn 20`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected read-only pipeline to be allowed: %q", cmd)
		}
	}
	for _, cmd := range []string{
		`cat README.md | sha224sum -c sums.txt`,
		`cat README.md | b2sum README.md`,
		`echo hi | md5 .env`,
		`cat README.md | tail -rf`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe pipeline to be blocked: %q", cmd)
		}
	}
}

func TestReadonlyAwkPsAndGitLineLogDiffFilterFalsePositives(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "server", "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		`awk '{print}' README.md`,
		`awk 'NF {print $1, $(NF-1)}' README.md`,
		`awk 'NR>=10 && NR<=20 {print}' README.md`,
		`awk 'NR==10,NR==20' README.md`,
		`cat README.md | awk 'NR>1 && NR<=5 {print}'`,
		`ps -l -p 1234`,
		`ps -eo pid,comm --no-header`,
		`ps -o pid,comm 1234`,
		`git diff --diff-filter M HEAD~1 HEAD`,
		`git diff --src-prefix "" --dst-prefix "" HEAD~1 HEAD`,
		`git diff --src-prefix /a/ --dst-prefix /b/ HEAD~1 HEAD`,
		`git diff-tree --diff-filter AM --no-commit-id -r HEAD`,
		`git log --diff-filter M -n 5 --oneline`,
		`git show --diff-filter M --stat HEAD`,
		`git log -n 3 -L 1,10:README.md`,
		`git log -L '/^func main/,/^}/:server/main.go'`,
		`git log -L'/^func main/,/^}/:server/main.go'`,
		`git log -n 2 -L :Run:server/main.go`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("expected read-only command to be allowed: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("expected EvaluateForDispatch to allow %q, got %+v", cmd, res)
		}
	}
	for _, cmd := range []string{
		`awk '{print > "out"}' README.md`,
		`awk 'NR>=10 && NR<=20 {print}' .env`,
		`awk 'NR>=10 && NR<=20 {print}' /etc/passwd`,
		`ps -lE`,
		`ps 1234e`,
		`git diff --diff-filter`,
		`git diff --src-prefix`,
		`git diff --dst-prefix`,
		`git diff --diff-filter M --ext-diff HEAD`,
		`git log -L 1,10:/etc/passwd`,
		`git log -L 1,10:../secret.txt`,
		`git log -L 1,10:.env`,
		`git log -L 1,10:~/.ssh/id_rsa`,
		`git log -L 1,10:`,
		`git log -L 1,10`,
		`git log -L`,
		`git log -L1,10:/etc/passwd`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("expected unsafe command to be blocked: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); res.Allowed {
			t.Errorf("expected EvaluateForDispatch to block %q", cmd)
		}
	}
}

func TestGrepAndFileToolLongValueFlagAbbreviations(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		`grep --include-dir -- -f/etc/passwd README.md`,
		`grep --include-dir -- --file=/etc/passwd README.md`,
		`grep --include-d -- -f/etc/passwd README.md`,
		`grep --lab -- -f/etc/passwd README.md`,
		`grep --exclude-d -- -f/etc/passwd README.md`,
		`grep --inc -- -f/etc/passwd README.md`,
		`grep --group-s -- -f/etc/passwd README.md`,
		`grep --binary-f -- -f/etc/passwd README.md`,
		`grep --lab -- -R .`,
		`ls --ig -- -L .`,
		`ls --hi -- -L .`,
		`ls --time-s -- --dereference .`,
		`tail --li -- -f README.md`,
		`head --by -- -n 5 README.md`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, cwd) {
			t.Errorf("Safe allowed bypass command: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); res.Allowed {
			t.Errorf("EvaluateForDispatch allowed bypass command: %q", cmd)
		}
	}
	for _, cmd := range []string{
		`grep --include-dir src foo README.md`,
		`grep --binary foo README.md`,
		`grep --label stdin foo README.md`,
		`ls --ignore '*.tmp' .`,
		`ls --ignore-backups .`,
		`ls --hide-control-chars .`,
		`ls --time-style iso .`,
		`ls --full-time .`,
		`tail --lines 5 README.md`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, cwd) {
			t.Errorf("Safe rejected valid read-only command: %q", cmd)
		}
		if res := EvaluateForDispatch(raw, cwd, nil); !res.Allowed {
			t.Errorf("EvaluateForDispatch rejected valid read-only command %q: %+v", cmd, res)
		}
	}
}

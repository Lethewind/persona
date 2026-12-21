package shellread

import (
	"strings"
	"testing"
)

func TestStaticDispatch(t *testing.T) {
	for _, s := range []string{"./tool --help", "/tmp/x --help", "~/bin/run --version", "tool --help > out", "tool --help $(touch x)", "tool $FLAGS", "cat x &", "(ls)", "while true;do ls;done", "LANG=x bash -c 'echo hi' > out", "PATH=x cat x", "f(){ ls; }", "tool <input"} {
		if Static(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"LANG=C LC_ALL=C NO_COLOR=1 tool help status", "TZ=UTC CLICOLOR=0 grep x | head -n 1"} {
		if !Static(s) {
			t.Errorf("rejected %q", s)
		}
	}
}
func TestMetadataShapes(t *testing.T) {
	for want, lines := range map[bool][]string{
		true: {
			"tool --version", "gh -V", "gh a b c --help", "docker ps -h", "kubectl help get pods", "python3 --help",
			"go version", "helm version", "terraform version", "gh version", "cargo version", "gcloud version",
		},
		false: {
			"tool -V", "tool help", "tool help a b", "tool a -h", "tool a --help", "shutdown -h", "halt -h", "reboot --version",
			"kill -h", "sudo --help", "sh -c id", "env --help", "python3 help run", "node -h", "op --help", "git help checkout",
			"tool help a b c", "tool --help extra", "ls -h", "sort -h", "df -h",
			"go version /bin/ls", "go version -m /bin/ls", "helm version --kubeconfig /tmp/prod",
			"npm version", "npm version patch", "tool version", "aws version", "brew version",
		},
	} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok || MetadataQuery(w[0]) != want {
				t.Errorf("%s want %t", line, want)
			}
		}
	}
}

func TestStaticHomeExpansion(t *testing.T) {
	for _, line := range []string{"echo ~root", "gh api ~/.ssh/id_rsa", "cat ~", "LANG=~root cat f"} {
		if Static(line) {
			t.Errorf("accepted %s", line)
		}
	}
	for _, line := range []string{"echo '~root'", "echo \"~root\"", "echo \\~root", "git diff HEAD~1"} {
		if !Static(line) {
			t.Errorf("rejected %s", line)
		}
	}
	if !Command("echo ~root") {
		t.Error("permission card grammar unexpectedly changed")
	}
}

func TestContainerAndKubeOptions(t *testing.T) {
	for want, lines := range map[bool][]string{
		true: {
			"docker stats --no-stream", "docker logs --since 10m --tail=20 app", "docker logs --since=2025-01-01T12:00:00Z app",
			"docker ps --format '{{.ID}} | {{.Names}}'", "docker inspect --format '{{.State.Status}}' app", "docker inspect --format='{{.Name}}' app",
			"kubectl get pods -n demo -o wide", "kubectl logs app --since=5m --tail 10", "kubectl get pods,services -A",
			"kubectl -n demo get pods", "kubectl -n=demo get pods -o wide",
			"kubectl --namespace prod logs app --tail 20", "kubectl --namespace=kube-system describe pod coredns",
		},
		false: {
			"docker stats", "docker stats --no-stream=false", "docker logs --since", "docker logs --since bad app", "docker logs --tail app", "docker logs --tail -1 app",
			"docker ps --format", "docker ps --format '{{.ID}} {{json .Config.Env}}'", "docker inspect app", "docker inspect --format '{{.Config.Env}}' app",
			"docker inspect --format '{{.Mounts}}' app", "docker inspect --format '{{json .}}' app", "docker inspect --format '{{.Name}}' --format '{{.Env}}' app",
			"kubectl get externalsecrets -o yaml", "kubectl get sealedsecrets -A", "kubectl get vaultsecrets", "kubectl get pods,SealedSecrets", "kubectl get sec/x",
			"kubectl logs app --tail bad", "kubectl logs app --since", "kubectl get pods -n", "kubectl get pods -o", "kubectl get pods -o --raw", "kubectl get pods -o GoTemplateFile=x",
			"kubectl -n demo get secrets", "kubectl -n secret get pods", "kubectl -n sec get pods", "kubectl -n ../etc get pods",
			"kubectl -n demo delete pod x", "kubectl -n -A get pods", "kubectl -A get pods",
			"kubectl --kubeconfig /tmp/prod get pods", "kubectl -n demo", "kubectl -n get pods", "kubectl -- get pods",
			"kubectl --namespace= get pods",
		},
	} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok || (ContainerQuery(w[0]) || KubeQuery(w[0])) != want {
				t.Errorf("%q want %t", line, want)
			}
		}
	}
}

func TestStreamFilterAndTreeReadsReadOnlyForms(t *testing.T) {
	allowedFilters := [][]string{
		{"cat", "-n"},
		{"cat", "-b", "-s"},
		{"cat", "--number"},
		{"wc", "-l", "-w"},
		{"wc", "-L"},
		{"wc", "--lines", "--words"},
		{"head", "-c", "100"},
		{"head", "-c100"},
		{"head", "--lines=10"},
		{"head", "-q", "-n", "5"},
		{"tail", "-n", "+2"},
		{"tail", "-n+2"},
		{"tail", "--lines=+2"},
		{"tail", "-c", "64"},
		{"tail", "--quiet", "-n", "10"},
		{"grep", "-o", "foo"},
		{"grep", "-h", "-x", "foo"},
		{"grep", "-C", "3", "func"},
		{"grep", "-A2", "-B1", "-m5", "err"},
		{"grep", "-e", "foo", "-e", "bar"},
		{"grep", "--regexp=foo"},
		{"grep", "--ignore-case", "--only-matching", "foo"},
		{"grep", "--max-count=5", "--context=2", "foo"},
		{"grep", "--", "-foo"},
		{"rg", "-o", "-C", "2", "needle"},
		{"sed", "s/foo/bar/g"},
		{"sed", "-E", "s/a/b/g"},
		{"sed", "-n", "/pattern/p"},
		{"sed", "-n", "/start/,/end/p"},
		{"sed", "/^#/d"},
		{"sed", "-n", "10,+20p"},
		{"sed", "-n", "/keep/!d"},
		{"sed", "s/foo/bar/g; s/baz/qux/g"},
		{"sed", "-n", "/foo/{p;q;}"},
		{"sed", "-e", "1,5p", "-e", "10,15p"},
		{"sed", "y/abc/ABC/"},
		{"sed", "-n", "/foo/="},
		{"sed", "-u", "s/[a/b]/x/g"},
		{"awk", "-F:", "{print $1}"},
		{"awk", "-F", ",", "{print $1, $2}"},
		{"awk", "{print $NF}"},
		{"awk", "{print NR, $0}"},
		{"awk", "NR==1 {print $1}"},
		{"awk", "NR>1 {print $2, $NF}"},
	}
	for _, w := range allowedFilters {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refusedFilters := [][]string{
		{"cat", "file.txt"},
		{"cat", "-n", "file.txt"},
		{"wc", "--files0-from=list"},
		{"wc", "-l", "file.txt"},
		{"head", "-n", "5", "file.txt"},
		{"head", "-n", "+2"},
		{"tail", "-f"},
		{"tail", "-F"},
		{"tail", "--follow"},
		{"tail", "-n", "5", "file.txt"},
		{"grep", "-f", "pats.txt"},
		{"grep", "-r", "foo"},
		{"grep", "foo", "file.txt"},
		{"grep", "-e", "foo", "file.txt"},
		{"rg", "--pre=sh", "foo"},
		{"sed", "-i", "s/a/b/"},
		{"sed", "-f", "script.sed"},
		{"sed", "s/a/b/e"},
		{"sed", "s/a/b/w out.txt"},
		{"sed", "s/[a/b]/x/e"},
		{"sed", "s/[a\\]/x/e"},
		{"sed", "/foo/r /etc/passwd"},
		{"sed", "1p", "file.txt"},
		{"sed", "-e", "1p", "file.txt"},
		{"awk", "-f", "script.awk"},
		{"awk", "-v", "x=1", "{print $1}"},
		{"awk", "-F:", "{print $1}", "file.txt"},
		{"awk", "{system(\"id\")}"},
		{"awk", "{print $1 > \"out\"}"},
		{"awk", "{print ENVIRON[\"HOME\"]}"},
	}
	for _, w := range refusedFilters {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	allowedTree := [][]string{
		{"tree", "-L", "2", "-I", "node_modules", "--dirsfirst"},
		{"tree", "-L2", "-P", "*.go", "--noreport", "--gitignore", "--prune", "--si", "--du"},
		{"tree", "--", "src"},
		{"tree", "-dL", "2"},
		{"tree", "-aL", "2", "src"},
		{"tree", "-adL", "3", "src"},
		{"tree", "-aI", "node_modules", "src"},
		{"tree", "-dP", "*.go", "src"},
		{"tree", "-aL", "2", "-dI", "node_modules|.git", "src"},
	}
	for _, w := range allowedTree {
		if !TreeReads(w) {
			t.Errorf("TreeReads(%q) = false, want true", w)
		}
	}
	refusedTree := [][]string{
		{"tree", "-o", "out.txt"},
		{"tree", "--output", "out.txt"},
		{"tree", "-R"},
		{"tree", "-l"},
		{"tree", "-I"},
		{"tree", "-P"},
		{"tree", "-dL"},
		{"tree", "-dL", "abc"},
		{"tree", "-aI"},
		{"tree", "-aI", "-o", "out.txt"},
		{"tree", "-Ifoo"},
		{"tree", "-Pfoo"},
		{"tree", "-dLo", "out.txt"},
		{"tree", "-lL", "2"},
		{"tree", "-RL", "2"},
		{"tree", "-oL", "2"},
	}
	for _, w := range refusedTree {
		if TreeReads(w) {
			t.Errorf("TreeReads(%q) = true, want false", w)
		}
	}
}

func TestLsofQueryAndFdReadsFalsePositives(t *testing.T) {
	allowedLsof := [][]string{
		{"lsof", "-i", ":8080"},
		{"lsof", "-ti:8080"},
		{"lsof", "-ti", ":8080"},
		{"lsof", "-t", "-i", ":8080"},
		{"lsof", "-nP", "-i", "TCP:8080", "-s", "TCP:LISTEN"},
		{"lsof", "-nP", "-i4TCP:8080", "-sTCP:ESTABLISHED"},
		{"lsof", "-i6UDP:53"},
		{"lsof", "-i", "tcp:8000-8080"},
		{"lsof", "-a", "-p", "1234,5678", "-i", "TCP"},
		{"lsof", "-p1234,5678"},
		{"lsof", "-nPiU"},
		{"lsof", "-i", "-P"},
	}
	for _, w := range allowedLsof {
		if !LsofQuery(w) {
			t.Errorf("LsofQuery(%q) = false, want true", w)
		}
	}

	refusedLsof := [][]string{
		{"lsof", "-r"},
		{"lsof", "/etc/passwd"},
		{"lsof", "-i", "/etc/passwd"},
		{"lsof", "-i", "@example.com:80"},
		{"lsof", "-i", ":"},
		{"lsof", "-i", "TCP:"},
		{"lsof", "-p"},
		{"lsof", "-p", "1234,"},
		{"lsof", "-s"},
		{"lsof", "-s", "UDP:LISTEN"},
		{"lsof", "+D", "/etc"},
		{"lsof", "-c", "ssh"},
		{"lsof", "-u", "root"},
	}
	for _, w := range refusedLsof {
		if LsofQuery(w) {
			t.Errorf("LsofQuery(%q) = true, want false", w)
		}
	}

	allowedFd := [][]string{
		{"--no-hidden", "--no-follow", "--no-ignore-dot", "--no-ignore-global", "--no-require-git", "."},
		{"--changed-after", "1d", "--and", "test", "src"},
		{"--changed-after=2h", "--and=go$"},
	}
	for _, args := range allowedFd {
		if !FdReads(args) {
			t.Errorf("FdReads(%q) = false, want true", args)
		}
	}

	refusedFd := [][]string{
		{"--no-hidden=true"},
		{"--changed-after"},
		{"--and"},
		{"--and="},
		{"--exec", "rm"},
	}
	for _, args := range refusedFd {
		if FdReads(args) {
			t.Errorf("FdReads(%q) = true, want false", args)
		}
	}

	for _, cmd := range []string{
		"lsof -ti :8080",
		"lsof -nP -i TCP:8080 -s TCP:LISTEN",
		"fd --no-ignore-dot --changed-after 1d --and test src",
	} {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
}

func TestProcessAndContainerQueryFalsePositives(t *testing.T) {
	allowedPs := [][]string{
		{"ps", "-eo", "pid,comm"},
		{"ps", "-eo", "pid,ppid,%cpu,%mem,args", "--no-headers"},
		{"ps", "-eopid,comm"},
		{"ps", "-ao", "pid,comm"},
		{"ps", "-axo", "pid,command"},
		{"ps", "-ax"},
		{"ps", "-fp", "1234"},
		{"ps", "-fp1234,5678"},
		{"ps", "-efww"},
		{"ps", "-ww", "-p", "1234"},
		{"ps", "auxw"},
		{"ps", "auxww"},
		{"ps", "axw"},
		{"ps", "axww"},
		{"ps", "axo", "pid,command"},
		{"ps", "axwo", "pid,ppid,comm"},
		{"ps", "--pid", "1234,5678"},
		{"ps", "--pid=1234"},
		{"ps", "--format", "pid,comm"},
		{"ps", "--format=pid,ppid,args"},
		{"ps", "-o", "pid comm"},
	}
	for _, w := range allowedPs {
		if !ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = false, want true", w)
		}
	}

	refusedPs := [][]string{
		{"ps", "e"},
		{"ps", "eww"},
		{"ps", "auxe"},
		{"ps", "axe"},
		{"ps", "aex"},
		{"ps", "axeo", "pid,comm"},
		{"ps", "-E"},
		{"ps", "-eE"},
		{"ps", "-fE"},
		{"ps", "-eo"},
		{"ps", "-eo", "-p"},
		{"ps", "-eo", "   "},
		{"ps", "-fp"},
		{"ps", "-fp", "abc"},
		{"ps", "axo"},
		{"ps", "axo", "-p"},
		{"ps", "--pid"},
		{"ps", "--pid="},
		{"ps", "--pid=abc"},
		{"ps", "--format"},
		{"ps", "--format="},
		{"ps", "--format=-p"},
		{"ps", "--no-headers=true"},
		{"ps", "-Z"},
	}
	for _, w := range refusedPs {
		if ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = true, want false", w)
		}
	}

	allowedDocker := [][]string{
		{"docker", "ps", "-aq"},
		{"docker", "ps", "-qa"},
		{"docker", "images", "-aq"},
		{"docker", "stats", "--no-stream", "-aq"},
		{"docker", "logs", "-n", "50", "app"},
		{"docker", "logs", "-n=50", "app"},
		{"docker", "logs", "-n50", "app"},
		{"docker", "logs", "-t", "--tail", "20", "app"},
		{"docker", "logs", "--timestamps", "-n", "10", "app"},
		{"docker", "compose", "ps", "-a"},
		{"docker", "compose", "ps", "-q"},
		{"docker", "compose", "ps", "-aq"},
		{"docker", "compose", "ps", "--all", "--quiet"},
	}
	for _, w := range allowedDocker {
		if !ContainerQuery(w) {
			t.Errorf("ContainerQuery(%q) = false, want true", w)
		}
	}

	refusedDocker := [][]string{
		{"docker", "logs", "-f", "app"},
		{"docker", "logs", "-ft", "app"},
		{"docker", "logs", "-n", "bad", "app"},
		{"docker", "logs", "-n", "app"},
		{"docker", "logs", "-n50", "-f", "app"},
		{"docker", "logs", "--timestamps=true", "app"},
		{"docker", "logs", "-aq", "app"},
		{"docker", "stats", "-aq"},
		{"docker", "compose", "ps", "--format", "{{json .}}"},
		{"docker", "compose", "exec", "app", "sh"},
	}
	for _, w := range refusedDocker {
		if ContainerQuery(w) {
			t.Errorf("ContainerQuery(%q) = true, want false", w)
		}
	}

	for _, cmd := range []string{
		"ps -eo pid,comm --no-headers",
		"ps axo pid,command",
		"docker ps -aq",
		"docker logs -t -n 50 app",
		"docker compose ps -aq",
	} {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
}

func TestStreamFilterRipgrepAndGrepFlagsFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"rg", "-S", "needle"},
		{"rg", "--smart-case", "needle"},
		{"rg", "-N", "needle"},
		{"rg", "--no-line-number", "needle"},
		{"rg", "-I", "-H", "needle"},
		{"rg", "-P", "foo(?=bar)"},
		{"rg", "--pcre2", "foo(?=bar)"},
		{"rg", "-a", "needle"},
		{"rg", "--text", "needle"},
		{"rg", "-U", "foo\\nbar"},
		{"rg", "--multiline", "foo\\nbar"},
		{"rg", "--no-heading", "--trim", "--column", "needle"},
		{"rg", "--json", "--count-matches", "needle"},
		{"rg", "--color", "never", "needle"},
		{"rg", "--color", "ansi", "needle"},
		{"rg", "--color=always", "needle"},
		{"rg", "-SN", "-C", "2", "needle"},
		{"grep", "-a", "needle"},
		{"grep", "--text", "needle"},
		{"grep", "-P", "foo(?=bar)"},
		{"grep", "--perl-regexp", "foo(?=bar)"},
		{"grep", "-H", "needle"},
		{"grep", "--color=always", "needle"},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refused := [][]string{
		{"rg", "-E", "utf-8", "needle"},
		{"rg", "-h", "needle"},
		{"rg", "-L", "needle"},
		{"rg", "-f", "pats.txt"},
		{"rg", "--pre=sh", "needle"},
		{"rg", "--color", "invalid", "needle"},
		{"rg", "--color", "never", "needle", "file.txt"},
		{"rg", "--color"},
		{"grep", "--color", "never", "needle"},
		{"grep", "-S", "needle"},
		{"grep", "-N", "needle"},
		{"grep", "-a", "needle", "file.txt"},
	}
	for _, w := range refused {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}
}

func TestReadOnlyCommandLookup(t *testing.T) {
	for want, commands := range map[bool][]string{
		true: {
			`command -V ol`,
			`command -p -v ol`,
			`command -pv ol`,
			`command -pV ol`,
			`command -vp ol`,
			`command -v -p ol`,
			`command -v -- ol`,
			`command -pv op`,
			`command -p -v op`,
			`command -pv lark-cli`,
		},
		false: {
			`command -p op read op://vault/item/field`,
			`command -x -v op`,
			`command -p ol POST /messages '{"text":"hi"}'`,
			`command -p ol --help`,
			`command -- -v ol`,
		},
	} {
		for _, cmd := range commands {
			if got := CommandLookup(strings.Fields(cmd)); got != want {
				t.Errorf("%q: lookup = %v, want %v", cmd, got, want)
			}
		}
	}
}

func TestDockerAndGitMetadataReadOnlyFalsePositives(t *testing.T) {
	for want, lines := range map[bool][]string{
		true: {
			"docker logs --until 5m app",
			"docker logs --until=2025-01-01T12:00:00Z app",
			"docker logs --since 10m --until 5m --tail 20 app",
			"docker ps -l",
			"docker ps --latest",
			"docker ps -s",
			"docker ps --size",
			"docker ps -n 5",
			"docker ps -n=5",
			"docker ps -n5",
			"docker ps --last 5",
			"docker ps --last=5",
			"docker ps -f status=running",
			"docker ps -f=status=running",
			"docker ps --filter name=web",
			"docker ps --filter=label=app=web",
			"docker ps -f status=running --format '{{.ID}} | {{.Names}}'",
			"docker images -f dangling=true",
			"docker images --filter=reference=alpine:3.19",
			"docker inspect -f '{{.State.Status}}' app",
			"docker inspect -f='{{.Name}}' app",
		},
		false: {
			"docker logs -f app",
			"docker logs -f=true app",
			"docker logs --filter status=running app",
			"docker logs --until bad app",
			"docker logs --until -5m app",
			"docker logs --last 5 app",
			"docker logs -l app",
			"docker logs -s app",
			"docker ps --tail 5",
			"docker ps -n bad",
			"docker ps -nbad",
			"docker ps -n -1",
			"docker ps --last bad",
			"docker ps --filter bad",
			"docker ps --filter =running",
			"docker ps --filter status=",
			"docker ps -f --format '{{.Names}}'",
			"docker ps --until 5m",
			"docker images -l",
			"docker images -s",
			"docker images -n 5",
			"docker inspect -f '{{.Config.Env}}' app",
			"docker inspect -f '{{.Name}}' --format '{{.Image}}' app",
			"docker inspect --format '{{.Name}}' -f '{{.Image}}' app",
			"docker inspect --filter status=running --format '{{.Name}}' app",
			"docker stats --no-stream -f status=running",
		},
	} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok {
				t.Fatalf("SplitStatic(%q) = false", line)
			}
			if got := ContainerQuery(w[0]); got != want {
				t.Errorf("ContainerQuery(%q) = %t, want %t", line, got, want)
			}
		}
	}

	if !GitMetadata([]string{"-v"}) {
		t.Error("GitMetadata([-v]) = false, want true")
	}
	if GitMetadata([]string{"-v", "extra"}) {
		t.Error("GitMetadata([-v extra]) = true, want false")
	}
}

func TestStreamFilterAndKubeReadOnlyFalsePositives(t *testing.T) {
	allowedFilter := [][]string{
		// sed / awk stdin `--` terminator and GNU awk `--field-separator`
		{"sed", "-n", "--", "1,5p"},
		{"sed", "--", "s/foo/bar/g"},
		{"awk", "--", "{print $1}"},
		{"awk", "-F:", "--", "{print $1}"},
		{"awk", "--field-separator=:", "{print $1}"},
		{"awk", "--field-separator", ":", "{print $1}"},
		{"awk", "--field-separator=:", "--", "{print $1, $2}"},
		// grep / rg read-only flags
		{"grep", "--color", "needle"},
		{"grep", "--colour", "needle"},
		{"grep", "--colour=never", "needle"},
		{"grep", "--colour=auto", "needle"},
		{"grep", "--line-buffered", "needle"},
		{"grep", "-b", "needle"},
		{"grep", "--byte-offset", "needle"},
		{"grep", "-G", "needle"},
		{"grep", "--basic-regexp", "needle"},
		{"rg", "--line-buffered", "needle"},
		{"rg", "--block-buffered", "needle"},
		{"rg", "--no-context-separator", "-C", "2", "needle"},
		{"rg", "--passthru", "needle"},
		// jq read-only formatting flags, negative indices, and numeric slices
		{"jq", "-j", ".name"},
		{"jq", "--join-output", ".name"},
		{"jq", "-C", ".name"},
		{"jq", "--color-output", ".name"},
		{"jq", "-R", "."},
		{"jq", "--raw-input", "."},
		{"jq", "--tab", "."},
		{"jq", "--raw-output0", ".items[]"},
		{"jq", ".[-1]"},
		{"jq", ".items[-2].name"},
		{"jq", ".items[0:5]"},
		{"jq", ".items[:5]"},
		{"jq", ".items[2:]"},
		{"jq", ".items[-3:]"},
		{"jq", ".items[1:-1]"},
		{"jq", ".items[-5:-1] | length"},
	}
	for _, w := range allowedFilter {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refusedFilter := [][]string{
		{"sed", "-n", "--", "1,5p", "file.txt"},
		{"sed", "-e", "s/a/b/", "--", "file.txt"},
		{"sed", "--"},
		{"awk", "--", "{print $1}", "file.txt"},
		{"awk", "--field-separator=", "{print $1}"},
		{"awk", "--field-separator", "{print $1}"},
		{"awk", "--field-separator"},
		{"grep", "--colour=invalid", "needle"},
		{"grep", "--colour", "never", "needle"},
		{"rg", "--colour", "never", "needle"},
		{"rg", "--basic-regexp", "needle"},
		{"grep", "--passthru", "needle"},
		{"grep", "--block-buffered", "needle"},
		{"grep", "--no-context-separator", "needle"},
		{"jq", "-j", ".name", "file.json"},
		{"jq", "-R", ".", "file.txt"},
		{"jq", "--run-tests", "."},
	}
	for _, w := range refusedFilter {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	if !AwkReads([]string{"--field-separator=:", "{print $1}", "data.txt"}) {
		t.Error("AwkReads(--field-separator=: ...) = false, want true")
	}
	if !AwkReads([]string{"--field-separator", ":", "{print $1}", "data.txt"}) {
		t.Error("AwkReads(--field-separator : ...) = false, want true")
	}
	if !GitHubQuery([]string{"api", "repos/o/r/pulls", "--jq", ".[-1].number"}) {
		t.Error("GitHubQuery(api --jq .[-1].number) = false, want true")
	}

	allowedKube := [][]string{
		{"kubectl", "logs", "pod-1", "-p"},
		{"kubectl", "logs", "pod-1", "--previous"},
		{"kubectl", "logs", "pod-1", "--timestamps", "--tail", "50"},
		{"kubectl", "logs", "pod-1", "--all-containers", "--prefix"},
		{"kubectl", "logs", "pod-1", "--since-time=2026-12-16T00:00:00Z"},
		{"kubectl", "logs", "pod-1", "--since-time", "2026-12-16T00:00:00Z"},
		{"kubectl", "get", "pods", "--show-labels"},
		{"kubectl", "get", "pods", "--ignore-not-found"},
		{"kubectl", "get", "pods", "--field-selector=status.phase=Running"},
		{"kubectl", "get", "pods", "--field-selector", "spec.nodeName=node1"},
		{"kubectl", "get", "pods", "--sort-by=.metadata.creationTimestamp"},
		{"kubectl", "get", "pods", "--sort-by", ".status.startTime"},
		{"kubectl", "describe", "pod", "pod-1", "--ignore-not-found"},
		{"kubectl", "top", "pods", "--containers"},
		{"kubectl", "top", "pods", "--sort-by=cpu"},
		{"kubectl", "top", "nodes", "--sort-by", "memory"},
	}
	for _, w := range allowedKube {
		if !KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = false, want true", w)
		}
	}

	refusedKube := [][]string{
		{"kubectl", "get", "pods", "-p"},
		{"kubectl", "get", "pods", "--previous"},
		{"kubectl", "get", "pods", "--timestamps"},
		{"kubectl", "get", "pods", "--all-containers"},
		{"kubectl", "get", "pods", "--prefix"},
		{"kubectl", "get", "pods", "--containers"},
		{"kubectl", "logs", "pod-1", "--show-labels"},
		{"kubectl", "logs", "pod-1", "--since-time=not-a-timestamp"},
		{"kubectl", "logs", "pod-1", "--since-time=5m"},
		{"kubectl", "logs", "pod-1", "-f"},
		{"kubectl", "logs", "pod-1", "--follow"},
		{"kubectl", "get", "pods", "-w"},
		{"kubectl", "get", "pods", "--watch"},
		{"kubectl", "get", "pods", "--sort-by=cpu"},
		{"kubectl", "get", "pods", "--sort-by=.metadata..name"},
		{"kubectl", "get", "pods", "--sort-by=.secrets[0]"},
		{"kubectl", "top", "pods", "--sort-by=.metadata.name"},
		{"kubectl", "get", "secrets", "--show-labels"},
		{"kubectl", "get", "pods", "--field-selector=metadata.name=secret-pod"},
	}
	for _, w := range refusedKube {
		if KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = true, want false", w)
		}
	}
}

func TestCLIQueryReadOnlyFalsePositives(t *testing.T) {
	allowedDocker := []string{
		"docker logs --tail all app",
		"docker logs --tail=all app",
		"docker logs -n all app",
		"docker logs -n=all app",
		"docker logs -nall app",
		"docker logs --details --tail 50 app",
		"docker images --digests",
		"docker images -a --digests --no-trunc",
		"docker network ls -q",
		"docker network ls --quiet --no-trunc",
		"docker network ls -f driver=bridge",
		"docker network ls --filter=name=app --format '{{.ID}} | {{.Name}}'",
		"docker volume ls -q",
		"docker volume ls --quiet -f dangling=true",
		"docker volume ls --filter=driver=local --format '{{.Name}}'",
		"docker compose ps --services",
		"docker compose ps --status running",
		"docker compose ps --status=exited --status=running -q",
		"docker inspect -f '{{.State.Running}}' app",
		"docker inspect --format '{{.State.ExitCode}}' app",
		"docker inspect --format='{{.State.StartedAt}}' app",
		"docker inspect --format='{{.State.FinishedAt}}' app",
		"docker inspect --format='{{.State.OOMKilled}}' app",
		"docker inspect --format='{{.State.Pid}}' app",
		"docker inspect --format='{{.RestartCount}}' app",
		"docker inspect --format='{{.Id}}' app",
		"docker inspect --format='{{.Created}}' app",
	}
	for _, line := range allowedDocker {
		w, ok := SplitStatic(line)
		if !ok {
			t.Fatalf("SplitStatic(%q) = false", line)
		}
		if !ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = false, want true", line)
		}
	}

	refusedDocker := []string{
		"docker ps -n all",
		"docker ps -nall",
		"docker ps --last all",
		"docker logs --tail all --follow app",
		"docker ps --details",
		"docker ps --digests",
		"docker network ls --format '{{.Config.Env}}'",
		"docker network ls --format '{{.Name}}' --format '{{.ID}}'",
		"docker network ls -f",
		"docker network ls extra",
		"docker network rm net1",
		"docker volume ls --no-trunc",
		"docker volume ls --format '{{.Mounts}}'",
		"docker volume rm vol1",
		"docker compose ps --status invalid",
		"docker compose ps --status",
		"docker compose ps --services=true",
		"docker inspect -f '{{.Config.Env}}' app",
		"docker inspect -f '{{.Config.Cmd}}' app",
	}
	for _, line := range refusedDocker {
		w, ok := SplitStatic(line)
		if !ok {
			t.Fatalf("SplitStatic(%q) = false", line)
		}
		if ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = true, want false", line)
		}
	}

	allowedKube := [][]string{
		{"kubectl", "logs", "pod-1", "--limit-bytes", "4096"},
		{"kubectl", "logs", "pod-1", "--limit-bytes=4096"},
		{"kubectl", "logs", "-l", "app=web", "--max-log-requests", "10"},
		{"kubectl", "logs", "-l", "app=web", "--max-log-requests=10"},
		{"kubectl", "logs", "pod-1", "--ignore-errors"},
		{"kubectl", "logs", "pod-1", "--ignore-errors=true"},
		{"kubectl", "logs", "pod-1", "--ignore-errors=false"},
		{"kubectl", "get", "pods", "--show-kind"},
		{"kubectl", "get", "pods", "--show-kind=true"},
		{"kubectl", "explain", "pods.spec", "--recursive"},
		{"kubectl", "explain", "pods.spec", "--recursive=true"},
		{"kubectl", "version", "--short"},
		{"kubectl", "version", "--short=true", "--client"},
		{"kubectl", "api-resources", "--namespaced"},
		{"kubectl", "api-resources", "--namespaced=false"},
		{"kubectl", "api-resources", "--verbs=list,get"},
		{"kubectl", "api-resources", "--verbs", "list"},
		{"kubectl", "api-resources", "--api-group=apps"},
		{"kubectl", "api-resources", "--api-group=rbac.authorization.k8s.io"},
		{"kubectl", "api-resources", "--api-group="},
		{"kubectl", "api-resources", "--api-group", ""},
	}
	for _, w := range allowedKube {
		if !KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = false, want true", w)
		}
	}

	refusedKube := [][]string{
		{"kubectl", "get", "pods", "--limit-bytes=1024"},
		{"kubectl", "logs", "pod-1", "--limit-bytes=abc"},
		{"kubectl", "logs", "pod-1", "--max-log-requests=abc"},
		{"kubectl", "logs", "pod-1", "--ignore-errors=yes"},
		{"kubectl", "logs", "pod-1", "--show-kind"},
		{"kubectl", "get", "pods", "--recursive"},
		{"kubectl", "get", "pods", "--short"},
		{"kubectl", "get", "pods", "--namespaced=false"},
		{"kubectl", "api-resources", "--namespaced=maybe"},
		{"kubectl", "api-resources", "--verbs="},
		{"kubectl", "api-resources", "--verbs=list,"},
		{"kubectl", "api-resources", "--api-group", "-o"},
		{"kubectl", "api-resources", "--api-group=secrets.example.io"},
	}
	for _, w := range refusedKube {
		if KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = true, want false", w)
		}
	}

	allowedLsof := [][]string{
		{"lsof", "-w", "-nP", "-i", ":8080"},
		{"lsof", "-wnPl", "-i", ":80,443,8000-8010"},
		{"lsof", "-nP", "-i", "@127.0.0.1:8080"},
		{"lsof", "-nP", "-i", "TCP@127.0.0.1:8080"},
		{"lsof", "-nP", "-i", "4TCP@127.0.0.1:8080,8443"},
		{"lsof", "-nP", "-i", "TCP@localhost:8080"},
		{"lsof", "-nP", "-i", "@localhost"},
		{"lsof", "-nP", "-i", "6TCP@[::1]:8080"},
		{"lsof", "-nP", "-i", "@[::1]:8080"},
		{"lsof", "-nP", "-i", "@127.0.0.1"},
		{"lsof", "-nP", "-i", "TCP:8080", "-s", "TCP:LISTEN,ESTABLISHED"},
		{"lsof", "-nP", "-iTCP:8080", "-sTCP:LISTEN,CLOSE_WAIT"},
	}
	for _, w := range allowedLsof {
		if !LsofQuery(w) {
			t.Errorf("LsofQuery(%q) = false, want true", w)
		}
	}

	refusedLsof := [][]string{
		{"lsof", "-i", ":80,"},
		{"lsof", "-i", ":,80"},
		{"lsof", "-i", "@"},
		{"lsof", "-i", "@127.0.0.1:"},
		{"lsof", "-i", "@[::1]:"},
		{"lsof", "-i", "@::1:8080"},
		{"lsof", "-i", "4TCP@[::1]:8080"},
		{"lsof", "-i", "6TCP@127.0.0.1:8080"},
		{"lsof", "-i", "@[fe80::1%eth0]:8080"},
		{"lsof", "-i", "@example.com:8080"},
		{"lsof", "-s", "TCP:LISTEN,"},
		{"lsof", "-s", "TCP:,LISTEN"},
		{"lsof", "-s", "TCP:BOGUS"},
	}
	for _, w := range refusedLsof {
		if LsofQuery(w) {
			t.Errorf("LsofQuery(%q) = true, want false", w)
		}
	}

	allowedPs := [][]string{
		{"ps", "-u", "root"},
		{"ps", "-u", "root,www-data", "-o", "pid,comm"},
		{"ps", "-U", "1000"},
		{"ps", "-U", "1000,1001"},
		{"ps", "-G", "staff,wheel"},
		{"ps", "-efH"},
		{"ps", "-eLf"},
		{"ps", "-ef", "--forest"},
		{"ps", "-eo", "pid,ppid,%cpu,comm", "--sort=-%cpu"},
		{"ps", "-eo", "pid,rss,comm", "--sort", "pid,-rss"},
		{"ps", "auxf"},
		{"ps", "auxfw"},
		{"ps", "auxfww"},
		{"ps", "axf"},
		{"ps", "axfw"},
		{"ps", "axfww"},
	}
	for _, w := range allowedPs {
		if !ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = false, want true", w)
		}
	}

	refusedPs := [][]string{
		{"ps", "-u"},
		{"ps", "-u", "-E"},
		{"ps", "-u", "root,"},
		{"ps", "-uroot"},
		{"ps", "-auxe"},
		{"ps", "-auxeww"},
		{"ps", "-ue"},
		{"ps", "-ux", "-e"},
		{"ps", "-U"},
		{"ps", "-U", "-E"},
		{"ps", "-U1000"},
		{"ps", "-G"},
		{"ps", "-G", "-E"},
		{"ps", "-G0"},
		{"ps", "--forest=true"},
		{"ps", "--sort"},
		{"ps", "--sort="},
		{"ps", "--sort", "-E"},
		{"ps", "--sort=-E"},
		{"ps", "--sort=pid,"},
		{"ps", "auxef"},
		{"ps", "axfe"},
	}
	for _, w := range refusedPs {
		if ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = true, want false", w)
		}
	}

	allowedYqQuery := [][]string{
		{"yq", "-r", ".name"},
		{"yq", "--unwrapScalar", ".name"},
		{"yq", "-o=json", ".items[0]"},
		{"yq", "-o", "json", ".items[0]"},
		{"yq", "-ojson", ".items[0]"},
		{"yq", "-Poy", "."},
		{"yq", "-p", "json", "-o", "yaml", "-P", "-I", "2", "."},
		{"yq", "--input-format=toml", "--output-format=json", "--indent=4", "."},
		{"yq", "eval", "-o=json", "-M", "-N", ".metadata.name"},
		{"yq", "e", "-r", "-e", ".version"},
		{"yq", "-c", "-C", ".name"},
		{"yq", "-r", "--", ".name"},
	}
	for _, w := range allowedYqQuery {
		if !YqQuery(w) {
			t.Errorf("YqQuery(%q) = false, want true", w)
		}
	}

	refusedYqQuery := [][]string{
		{"yq", "-i", ".name"},
		{"yq", "--inplace", ".name"},
		{"yq", "--in-place", ".name"},
		{"yq", "-Pi", ".name"},
		{"yq", "-o=shell", ".name"},
		{"yq", "-o", "shell", ".name"},
		{"yq", "--output-format=shell", ".name"},
		{"yq", "--output-format", "unknown", ".name"},
		{"yq", "-o="},
		{"yq", "-o=", ".name"},
		{"yq", "-p", "unknown", ".name"},
		{"yq", "-I", "abc", ".name"},
		{"yq", "--from-file", "q.yq"},
		{"yq", "--eval-all", "."},
		{"yq", "-r", ".name", "config.yaml"},
		{"yq", "-r", "env(SECRET)"},
		{"yq", "--unwrapScalar=true", ".name"},
		{"yq", "-p=props", "-o=json", ".env"},
		{"yq", "-p=props", ".env.local"},
		{"yq", "-p=ini", ".pypirc"},
		{"yq", "-o=json", ".claude.json"},
		{"yq", "-o", "json", ".env"},
	}
	for _, w := range refusedYqQuery {
		if YqQuery(w) {
			t.Errorf("YqQuery(%q) = true, want false", w)
		}
	}

	allowedYqReads := [][]string{
		{"-r", ".name", "config.yaml"},
		{"-o=json", ".items[0]", "config.yaml"},
		{"-o", "json", "-P", "-I", "2", ".", "a.yaml", "b.yaml"},
		{"eval", "-o=json", ".version", "--", "config.yaml"},
		{"-p=json", "-o=yaml", ".", "-"},
	}
	for _, args := range allowedYqReads {
		if !YqReads(args) {
			t.Errorf("YqReads(%q) = false, want true", args)
		}
	}

	refusedYqReads := [][]string{
		{"-i", ".name", "config.yaml"},
		{"--inplace", ".name", "config.yaml"},
		{"-o=shell", ".name", "config.yaml"},
		{"-r", ".name", "-i"},
		{"--front-matter=extract", ".name", "doc.md"},
		{"-p=props", ".env", "config.yaml"},
		{"-o=json", ".claude.json", "config.yaml"},
	}
	for _, args := range refusedYqReads {
		if YqReads(args) {
			t.Errorf("YqReads(%q) = true, want false", args)
		}
	}

	for _, w := range [][]string{
		{"tree", "--inodes", "src"},
		{"tree", "--device", "--nolinks", "-L", "2", "src"},
	} {
		if !TreeReads(w) {
			t.Errorf("TreeReads(%q) = false, want true", w)
		}
	}
	for _, w := range [][]string{
		{"tree", "--inodes=true", "src"},
		{"tree", "-Ifoo", "src"},
		{"tree", "-Pfoo", "src"},
	} {
		if TreeReads(w) {
			t.Errorf("TreeReads(%q) = true, want false", w)
		}
	}
}

func TestStreamFilterAndFdJqSedGrepRgFalsePositives(t *testing.T) {
	allowedFilters := [][]string{
		{"jq"},
		{"jq", "-S"},
		{"jq", "-c"},
		{"jq", "--unbuffered"},
		{"jq", "--unbuffered", ".name"},
		{"jq", "--indent", "2", ".name"},
		{"jq", "--indent", "0"},
		{"sed", "-z", "s/a/b/g"},
		{"sed", "--null-data", "s/a/b/g"},
		{"sed", "--posix", "1,5p"},
		{"sed", "--sandbox", "1,5p"},
		{"grep", "-C", "2", "--no-group-separator", "func"},
		{"grep", "-C", "2", "--group-separator", "---", "func"},
		{"grep", "--group-separator=---", "func"},
		{"grep", "--no-ignore-case", "func"},
		{"grep", "-U", "func"},
		{"grep", "--binary", "func"},
		{"rg", "--passthrough", "func"},
		{"rg", "--crlf", "func"},
		{"rg", "--no-crlf", "func"},
		{"rg", "--no-unicode", "func"},
		{"rg", "--no-column", "func"},
		{"rg", "--stop-on-nonmatch", "func"},
		{"rg", "--no-follow", "func"},
	}
	for _, w := range allowedFilters {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refusedFilters := [][]string{
		{"jq", "--indent", "2", ".name", "file.json"},
		{"jq", "--indent", "abc", "."},
		{"jq", "--indent=2", "."},
		{"jq", "-S", "env"},
		{"jq", "-S", "file.json"},
		{"sed", "-z", "s/a/b/e"},
		{"sed", "-z", "1p", "file.txt"},
		{"grep", "--group-separator"},
		{"grep", "--no-group-separator=1", "func"},
		{"rg", "--follow", "func"},
		{"rg", "--unrestricted", "func"},
	}
	for _, w := range refusedFilters {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	allowedFd := [][]string{
		{"--regex", "foo.*bar"},
		{"--ignore-contain", ".git", "foo"},
		{"--ignore-contain=.git", "foo"},
		{"--strip-cwd-prefix=always", "foo"},
		{"--strip-cwd-prefix=auto", "foo"},
		{"--strip-cwd-prefix=never", "foo"},
		{"--max-buffer-time", "100ms", "foo"},
		{"--max-buffer-time=100ms", "foo"},
	}
	for _, args := range allowedFd {
		if !FdReads(args) {
			t.Errorf("FdReads(%q) = false, want true", args)
		}
	}

	refusedFd := [][]string{
		{"--strip-cwd-prefix=bogus", "foo"},
		{"--ignore-contain"},
		{"--regex=1", "foo"},
		{"--regex", "foo", "-x", "rm"},
	}
	for _, args := range refusedFd {
		if FdReads(args) {
			t.Errorf("FdReads(%q) = true, want false", args)
		}
	}
}

func TestDockerComposeKubeAndGHApiReadOnlyFalsePositives(t *testing.T) {
	allowedDocker := []string{
		`docker ps --format "table {{.ID}}\t{{.Names}}\t{{.Status}}"`,
		`docker ps --format 'table {{.ID}}\t{{.Names}}'`,
		`docker ps --format json`,
		`docker ps --format table`,
		`docker images --format "table {{.Repository}}\t{{.Tag}}\t{{.Size}}"`,
		`docker images --format json`,
		`docker network ls --format json`,
		`docker volume ls --format "table {{.Name}}\t{{.Driver}}"`,
		`docker stats --no-stream --format json`,
		`docker stats --no-stream --format "table {{.Name}}\t{{.CPUPerc}}"`,
		`docker version --format json`,
		`docker compose ps web`,
		`docker compose ps -q web api`,
		`docker compose ps --no-trunc --orphans=false --filter status=running web`,
		`docker compose ps --format json`,
		`docker compose ps --format "table {{.Name}}\t{{.Status}}"`,
		`docker compose logs --tail 50 web`,
		`docker compose logs --tail=all -t --no-color --no-log-prefix --since 10m --until 5m web api`,
		`docker compose logs -n20`,
	}
	for _, line := range allowedDocker {
		w, ok := SplitStatic(line)
		if !ok {
			t.Fatalf("SplitStatic(%q) = false", line)
		}
		if !ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = false, want true", line)
		}
	}

	refusedDocker := []string{
		`docker inspect --format json app`,
		`docker inspect --format table app`,
		`docker inspect --format "table {{.Name}}" app`,
		`docker ps --format "table {{.Config.Env}}"`,
		`docker ps --format "table {{.Mounts}}"`,
		`docker compose ps --format "{{json .}}"`,
		`docker compose ps --format "{{.Name}}" --format "{{.Status}}"`,
		`docker compose ps --format "{{.Config.Env}}"`,
		`docker compose ps -f compose.yml`,
		`docker compose ps ../bad`,
		`docker compose logs -f web`,
		`docker compose logs --follow web`,
		`docker compose logs --tail bad web`,
		`docker compose logs --since bad web`,
		`docker compose logs ../bad`,
	}
	for _, line := range refusedDocker {
		w, ok := SplitStatic(line)
		if !ok {
			t.Fatalf("SplitStatic(%q) = false", line)
		}
		if ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = true, want false", line)
		}
	}

	allowedKube := [][]string{
		{"kubectl", "get", "pods", "-L", "app,tier"},
		{"kubectl", "get", "nodes", "--label-columns=topology.kubernetes.io/zone"},
		{"kubectl", "explain", "deployment.spec", "--api-version=apps/v1"},
		{"kubectl", "explain", "pods", "--api-version", "v1"},
		{"kubectl", "top", "pods", "--containers", "--sum"},
		{"kubectl", "top", "pods", "--sum=true"},
	}
	for _, w := range allowedKube {
		if !KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = false, want true", w)
		}
	}

	refusedKube := [][]string{
		{"kubectl", "logs", "pod-1", "-L", "app"},
		{"kubectl", "get", "pods", "-L", ""},
		{"kubectl", "get", "pods", "-L", "app,secret"},
		{"kubectl", "get", "pods", "--api-version=v1"},
		{"kubectl", "explain", "pods", "--api-version=bad/v1/extra"},
		{"kubectl", "get", "pods", "--sum"},
		{"kubectl", "top", "pods", "--sum=maybe"},
	}
	for _, w := range refusedKube {
		if KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = true, want false", w)
		}
	}

	allowedGH := [][]string{
		{"api", "-X", "get", "repos/nwverse/persona"},
		{"api", "--method=head", "repos/nwverse/persona"},
		{"api", "--cache", "5m", "repos/nwverse/persona"},
		{"api", "--cache=1h", "--jq", ".name", "repos/nwverse/persona"},
	}
	for _, args := range allowedGH {
		if !GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = false, want true", args)
		}
	}

	refusedGH := [][]string{
		{"api", "-X", "post", "repos/nwverse/persona"},
		{"api", "--method=delete", "repos/nwverse/persona"},
		{"api", "--cache", "bad", "repos/nwverse/persona"},
		{"api", "--cache=-5m", "repos/nwverse/persona"},
		{"api", "--cache", "repos/nwverse/persona"},
	}
	for _, args := range refusedGH {
		if GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = true, want false", args)
		}
	}
}

func TestStreamHeadTailReadOnlyFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"tail", "-r"},
		{"tail", "-r", "-n", "10"},
		{"tail", "-v", "-z", "-n", "+2"},
		{"tail", "--verbose", "--zero-terminated", "-c", "4KiB"},
		{"head", "-v", "-z", "-n", "5"},
		{"head", "--verbose", "--zero-terminated", "-c", "4K"},
		{"head", "-c4MiB"},
		{"head", "--bytes=512b"},
		{"tail", "--bytes=+1KiB"},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refused := [][]string{
		{"head", "-r"},
		{"head", "-n", "+2"},
		{"head", "-c", "+4KiB"},
		{"head", "-c", "4KiBB"},
		{"tail", "-n", "-2"},
		{"tail", "-r", "file.txt"},
		{"tail", "-f"},
	}
	for _, w := range refused {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}
}

func TestGitHubAndTreeReadOnlyFalsePositives(t *testing.T) {
	allowedGH := [][]string{
		{"version"},
		{"--version"},
		{"auth", "status"},
		{"auth", "status", "-a", "-h", "github.com"},
		{"auth", "status", "--hostname", "github.com", "--no-refresh"},
		{"gist", "list", "-L", "20", "--public"},
		{"gist", "view", "abc123", "-f", "note.md", "--raw"},
		{"project", "list", "--owner", "@me", "--format", "json"},
		{"project", "view", "1", "--owner", "@me", "--format", "json"},
		{"project", "item-list", "1", "--owner", "@me", "-L", "50", "--query", "is:open"},
		{"project", "field-list", "1", "--owner", "@me"},
		{"ruleset", "list", "-R", "owner/repo", "-L", "20"},
		{"ruleset", "list", "-o", "nwverse", "--parents"},
		{"ruleset", "view", "42", "-o", "nwverse"},
		{"ruleset", "check", "main", "-R", "owner/repo", "--default"},
		{"cache", "list", "-R", "owner/repo", "-L", "20", "-k", "go-", "-S", "size_in_bytes", "-O", "desc"},
		{"alias", "list"},
		{"extension", "list"},
		{"api", "repos/o/r/pulls/1", "-H", "Accept: application/vnd.github.diff"},
		{"api", "repos/o/r/issues", "--header=X-GitHub-Api-Version: 2022-11-28", "--jq", ".[0].number"},
	}
	for _, args := range allowedGH {
		if !GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = false, want true", args)
		}
	}

	refusedGH := [][]string{
		{"auth", "status", "--show-token"},
		{"auth", "status", "-t"},
		{"auth", "status", "-at"},
		{"auth", "status", "--show-token=true"},
		{"auth", "token"},
		{"auth", "login"},
		{"gist", "view", "abc123", "--web"},
		{"gist", "view", "abc123", "-w"},
		{"gist", "create", "note.md"},
		{"project", "list", "--web"},
		{"project", "view", "1", "-w"},
		{"project", "create", "--owner", "@me"},
		{"ruleset", "list", "--web"},
		{"ruleset", "view", "42", "-w"},
		{"ruleset", "check", "main", "-w"},
		{"cache", "delete", "123"},
		{"alias", "set", "pv", "pr view"},
		{"extension", "install", "owner/gh-ext"},
		{"api", "repos/o/r", "-H", "Authorization: Bearer secret"},
		{"api", "repos/o/r", "--header", "Cookie: session=abc"},
		{"api", "repos/o/r", "--header=Proxy-Authorization: Basic x"},
		{"api", "repos/o/r", "-H", "@headers.txt"},
		{"api", "repos/o/r", "-H", "no-colon-header"},
	}
	for _, args := range refusedGH {
		if GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = true, want false", args)
		}
	}

	allowedTree := [][]string{
		{"tree", "--sort", "mtime", "src"},
		{"tree", "--sort=size", "src"},
		{"tree", "--filelimit", "50", "src"},
		{"tree", "--filelimit=50", "src"},
		{"tree", "--timefmt", "%Y-%m-%d", "src"},
		{"tree", "--timefmt=%Y-%m-%d", "src"},
		{"tree", "--charset", "ascii", "src"},
		{"tree", "--charset=utf-8", "src"},
	}
	for _, w := range allowedTree {
		if !TreeReads(w) {
			t.Errorf("TreeReads(%q) = false, want true", w)
		}
	}

	refusedTree := [][]string{
		{"tree", "--sort", "--", "-o", "out.txt", "."},
		{"tree", "--sort", "-o", "out.txt", "."},
		{"tree", "--sort=", "."},
		{"tree", "--filelimit", "abc", "."},
		{"tree", "--filelimit=abc", "."},
		{"tree", "--filelimit"},
		{"tree", "--charset", "-o", "out.txt", "."},
		{"tree", "--timefmt", ""},
	}
	for _, w := range refusedTree {
		if TreeReads(w) {
			t.Errorf("TreeReads(%q) = true, want false", w)
		}
	}

	t.Run("tree formatting and sorting short flags", func(t *testing.T) {
		for _, w := range [][]string{
			{"tree", "-F", "src"},
			{"tree", "-aF", "-L", "2", "src"},
			{"tree", "-J", "-L", "2", "src"},
			{"tree", "-t", "src"},
			{"tree", "-U", "src"},
			{"tree", "-i", "src"},
			{"tree", "-A", "src"},
			{"tree", "-S", "src"},
			{"tree", "-aFJtUiAS", "src"},
			{"tree", "-FL", "2", "src"},
		} {
			if !TreeReads(w) {
				t.Errorf("TreeReads(%q) = false, want true", w)
			}
			if !programReads(w[0], w[1:]) {
				t.Errorf("programReads(%q) = false, want true", w)
			}
		}
		for _, w := range [][]string{
			{"tree", "-Fo", "out.txt", "src"},
			{"tree", "-Fl", "src"},
			{"tree", "-FR", "src"},
		} {
			if TreeReads(w) {
				t.Errorf("TreeReads(%q) = true, want false", w)
			}
			if programReads(w[0], w[1:]) {
				t.Errorf("programReads(%q) = true, want false", w)
			}
		}
	})

	t.Run("column stdin stream filter", func(t *testing.T) {
		for _, w := range [][]string{
			{"column", "-t"},
			{"column", "-tx"},
			{"column", "-t", "-s", ","},
			{"column", "-ts,"},
			{"column", "--table", "--separator=:", "--output-separator", " | "},
			{"column", "--table", "--json", "--table-columns", "A,B"},
		} {
			if !StreamFilter(w) {
				t.Errorf("StreamFilter(%q) = false, want true", w)
			}
		}
		for _, w := range [][]string{
			{"column", "-t", "data.tsv"},
			{"column", "-n"},
			{"column", "-t", "-s"},
			{"column", "--table=1"},
			{"column", "--unknown"},
			{"column", "--", "data.tsv"},
		} {
			if StreamFilter(w) {
				t.Errorf("StreamFilter(%q) = true, want false", w)
			}
		}
	})
}

func TestCLIQueryJqPsDockerKubeFalsePositives(t *testing.T) {
	allowedJq := [][]string{
		{"jq", "--seq", ".name"},
		{"jq", "--stream", "."},
		{"jq", "--stream-errors", ".name"},
		{"jq", "--indent", "4", ".name"},
	}
	for _, w := range allowedJq {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if !JqFilterWithExpr(w) {
			t.Errorf("JqFilterWithExpr(%q) = false, want true", w)
		}
	}
	refusedJq := [][]string{
		{"jq", "-0", ".name"},
		{"jq", "--indent=2", ".name"},
		{"jq", "--seq=true", ".name"},
		{"jq", "--stream=true", ".name"},
		{"jq", "--seq", "env"},
		{"jq", "-L", "/tmp", ".name"},
		{"jq", "--seq", ".name", "secret.json"},
	}
	for _, w := range refusedJq {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	allowedPs := [][]string{
		{"ps", "--ppid", "1234", "-o", "pid,comm"},
		{"ps", "--ppid=1234,5678", "--no-headers"},
		{"ps", "--user", "alice", "-o", "pid,comm"},
		{"ps", "--user=alice,bob", "-f"},
		{"ps", "--group", "staff", "-o", "pid,comm"},
		{"ps", "--group=staff"},
		{"ps", "-C", "nginx,node", "-o", "pid,ppid,comm"},
		{"docker", "container", "ls", "-a"},
		{"docker", "container", "ps", "-q"},
	}
	for _, w := range allowedPs {
		if !ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = false, want true", w)
		}
	}
	refusedPs := [][]string{
		{"ps", "--ppid", "abc"},
		{"ps", "--ppid="},
		{"ps", "--user", "bad/user"},
		{"ps", "--group", ""},
		{"ps", "-Ce", "nginx"},
		{"ps", "-C"},
		{"ps", "-C", "-e"},
		{"docker", "container", "rm", "web"},
		{"docker", "container", "exec", "web", "id"},
	}
	for _, w := range refusedPs {
		if ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = true, want false", w)
		}
	}

	allowedDocker := []string{
		"docker container ls",
		"docker container ls -a -q -f status=running --format '{{.ID}} | {{.Names}}'",
		"docker container ps -n 5 --no-trunc",
		"docker image ls",
		"docker image ls -a --digests -f dangling=true --format json",
		"docker compose -p myapp ps -a",
		"docker compose --project-name myapp logs --tail 20 api",
		"docker compose --project-name=myapp ps --services",
		"docker compose version",
		"docker compose version --short",
		"docker compose version --format json",
		"docker compose ls -a -q --filter status=running --format json",
		"docker port web",
		"docker port web 80",
		"docker port web 80/tcp",
	}
	for _, line := range allowedDocker {
		w, ok := SplitStatic(line)
		if !ok || len(w) != 1 {
			t.Fatalf("SplitStatic(%q) failed", line)
		}
		if !ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = false, want true", line)
		}
	}
	refusedDocker := []string{
		"docker container rm web",
		"docker container inspect web",
		"docker container ls --format '{{.Config.Env}}'",
		"docker image rm alpine",
		"docker image ls --format '{{.Mounts}}'",
		"docker compose -f docker-compose.yml ps",
		"docker compose -p ../bad ps",
		"docker compose -p myapp exec api sh",
		"docker compose -p myapp up",
		"docker compose ls --format '{{.Config.Env}}'",
		"docker compose version --format '{{.Env}}'",
		"docker port",
		"docker port web 80/tcp extra",
		"docker port ../bad",
	}
	for _, line := range refusedDocker {
		w, ok := SplitStatic(line)
		if !ok || len(w) != 1 {
			t.Fatalf("SplitStatic(%q) failed", line)
		}
		if ContainerQuery(w[0]) {
			t.Errorf("ContainerQuery(%q) = true, want false", line)
		}
	}

	allowedKube := [][]string{
		{"kubectl", "config", "current-context"},
		{"kubectl", "config", "get-contexts"},
		{"kubectl", "config", "get-contexts", "--no-headers", "-o", "name"},
		{"kubectl", "config", "get-contexts", "staging"},
		{"kubectl", "cluster-info"},
		{"kubectl", "rollout", "history", "deployment/web", "-n", "prod"},
		{"kubectl", "rollout", "history", "deployment/web", "--revision=3", "-o", "yaml"},
		{"kubectl", "-n", "prod", "rollout", "history", "deployment/web", "--revision", "2"},
		{"kubectl", "get", "pods", "-n", "demo", "-o", "custom-columns=NAME:.metadata.name,STATUS:.status.phase"},
		{"kubectl", "get", "pods", "--output=custom-columns-no-headers=NAME:.metadata.name"},
		{"kubectl", "describe", "pod", "web-0", "--show-events=false"},
		{"kubectl", "describe", "pod", "web-0", "--show-events"},
	}
	for _, w := range allowedKube {
		if !KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = false, want true", w)
		}
	}
	refusedKube := [][]string{
		{"kubectl", "config", "view"},
		{"kubectl", "config", "use-context", "prod"},
		{"kubectl", "config", "current-context", "extra"},
		{"kubectl", "config", "get-contexts", "-o", "yaml"},
		{"kubectl", "-n", "demo", "config", "current-context"},
		{"kubectl", "cluster-info", "dump"},
		{"kubectl", "rollout", "restart", "deployment/web"},
		{"kubectl", "rollout", "undo", "deployment/web"},
		{"kubectl", "rollout", "status", "deployment/web"},
		{"kubectl", "rollout", "history", "deployment/web", "--revision=bad"},
		{"kubectl", "rollout", "history", "secret/creds"},
		{"kubectl", "get", "pods", "-o", "custom-columns="},
		{"kubectl", "get", "pods", "-o", "custom-columns-file=cols.txt"},
		{"kubectl", "get", "secrets", "-o", "custom-columns=NAME:.metadata.name"},
		{"kubectl", "get", "pods", "--show-events=false"},
		{"kubectl", "describe", "pod", "web-0", "--show-events=maybe"},
	}
	for _, w := range refusedKube {
		if KubeQuery(w) {
			t.Errorf("KubeQuery(%q) = true, want false", w)
		}
	}
}

func TestDateBSDReadOnlyFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"date", "-j", "-f", "%Y-%m-%d", "2026-12-17", "+%s"},
		{"date", "-jf", "%Y-%m-%d", "2026-12-17", "+%s"},
		{"date", "-u", "-j", "-f", "%Y-%m-%dT%H:%M:%SZ", "2026-12-17T00:00:00Z", "+%s"},
		{"date", "-ujf", "%Y-%m-%dT%H:%M:%SZ", "2026-12-17T00:00:00Z", "+%s"},
		{"date", "-j", "-v-1d", "-f", "%Y-%m-%d", "2026-12-17", "+%Y-%m-%d"},
		{"date", "-j", "202612170000", "+%s"},
		{"date", "-z", "UTC", "+%Y-%m-%d"},
		{"date", "-zUTC", "+%Y-%m-%d"},
	}
	for _, w := range allowed {
		if !programReads(w[0], w[1:]) {
			t.Errorf("programReads(%q) = false, want true", w)
		}
	}

	refused := [][]string{
		{"date", "-f", "/etc/passwd"},
		{"date", "-f", "%Y-%m-%d", "2026-12-17", "+%s"},
		{"date", "-j", "-f"},
		{"date", "-j", "-f", "", "2026-12-17", "+%s"},
		{"date", "-j", "-f", "%Y-%m-%d", "+%s"},
		{"date", "-j", "-f", "%Y-%m-%d", "2026-12-17", "extra", "+%s"},
		{"date", "-j", "--file", "/etc/passwd"},
		{"date", "-z"},
		{"date", "-z", "", "+%s"},
		{"date", "-js", "2026-01-01"},
		{"date", "202612170000"},
	}
	for _, w := range refused {
		if programReads(w[0], w[1:]) {
			t.Errorf("programReads(%q) = true, want false", w)
		}
	}
}

func TestStreamFilterGrepAndRGPipelineFlags(t *testing.T) {
	allowed := [][]string{
		{"grep", "-I", "foo"},
		{"grep", "-iI", "foo"},
		{"grep", "-z", "foo"},
		{"grep", "-T", "foo"},
		{"grep", "-5", "foo"},
		{"grep", "--null-data", "foo"},
		{"grep", "--binary-files=without-match", "foo"},
		{"grep", "--binary-files", "text", "foo"},
		{"grep", "--files-without-match", "foo"},
		{"grep", "--no-messages", "foo"},
		{"grep", "--initial-tab", "foo"},
		{"grep", "--null", "foo"},
		{"rg", "-p", "foo"},
		{"rg", "-0", "foo"},
		{"rg", "-o", "#([0-9]+)", "-r", "$1"},
		{"rg", "-o", "foo", "-r", ""},
		{"rg", "-or$1", "foo"},
		{"rg", "--replace", "$1", "foo"},
		{"rg", "--replace=", "foo"},
		{"rg", "-M", "200", "foo"},
		{"rg", "-M200", "foo"},
		{"rg", "--max-columns", "200", "--max-columns-preview", "foo"},
		{"rg", "--max-columns=120", "foo"},
		{"rg", "--heading", "--stats", "--multiline-dotall", "foo"},
		{"rg", "--no-stats", "--vimgrep", "--include-zero", "--pretty", "foo"},
		{"rg", "--null-data", "--binary", "--files-without-match", "--no-messages", "--null", "--no-config", "foo"},
		{"rg", "--context-separator", "---", "--field-context-separator", ":", "--field-match-separator", "=", "foo"},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	refused := [][]string{
		{"grep", "-r", "foo"},
		{"grep", "-M", "200", "foo"},
		{"grep", "-Z", "foo"},
		{"grep", "--binary-files=invalid", "foo"},
		{"grep", "--binary-files"},
		{"grep", "--replace", "$1", "foo"},
		{"grep", "--max-columns", "200", "foo"},
		{"grep", "-I", "foo", "secret.txt"},
		{"rg", "-z", "foo"},
		{"rg", "-5", "foo"},
		{"rg", "-L", "foo"},
		{"rg", "-r"},
		{"rg", "--replace"},
		{"rg", "-M", "abc", "foo"},
		{"rg", "--max-columns", "abc", "foo"},
		{"rg", "--binary-files=text", "foo"},
		{"rg", "--pre", "cat", "foo"},
		{"rg", "-r", "$1", "foo", "secret.txt"},
	}
	for _, w := range refused {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}
}

func TestDockerImageRefsAndCatUnbufferedFalsePositives(t *testing.T) {
	const digest64 = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	allowedDocker := [][]string{
		{"docker", "images", "alpine:3.19"},
		{"docker", "image", "ls", "ghcr.io/org/app:v1.2.3"},
		{"docker", "images", "localhost:5000/org/app:dev"},
		{"docker", "images", "registry.example.com:5000/team/svc"},
		{"docker", "images", "alpine@" + digest64},
		{"docker", "images", "ghcr.io/org/app:v1.2.3@" + digest64},
		{"docker", "inspect", "--format", "{{.Id}}", "alpine:3.19"},
		{"docker", "inspect", "--format", "{{.Created}}", "ghcr.io/org/app:v1.2.3"},
		{"docker", "inspect", "--format", "{{.Id}}", digest64},
	}
	for _, w := range allowedDocker {
		if !ContainerQuery(w) {
			t.Errorf("ContainerQuery(%q) = false, want true", w)
		}
	}
	refusedDocker := [][]string{
		{"docker", "images", "/etc/passwd"},
		{"docker", "images", "../secret"},
		{"docker", "images", "alpine:"},
		{"docker", "images", "alpine:3.19:extra"},
		{"docker", "images", "alpine@sha256:short"},
		{"docker", "images", "ghcr.io//app:v1"},
		{"docker", "images", "org/..:v1"},
		{"docker", "inspect", "--format", "{{.Id}}", "/etc/passwd"},
		{"docker", "logs", "alpine:3.19"},
		{"docker", "stats", "--no-stream", "alpine:3.19"},
	}
	for _, w := range refusedDocker {
		if ContainerQuery(w) {
			t.Errorf("ContainerQuery(%q) = true, want false", w)
		}
	}
	for _, w := range [][]string{{"cat", "-u"}, {"cat", "-nu"}} {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}
	if StreamFilter([]string{"cat", "-u", "file.txt"}) {
		t.Error("StreamFilter(cat -u file.txt) = true, want false")
	}
}

func TestStreamHeadTailClusteredShortFlags(t *testing.T) {
	allowed := [][]string{
		{"tail", "-rn", "10"},
		{"tail", "-rn10"},
		{"tail", "-qn", "+2"},
		{"tail", "-qn2"},
		{"tail", "-zn", "10"},
		{"tail", "-qrc", "4KiB"},
		{"tail", "-qc+4KiB"},
		{"head", "-qn", "20"},
		{"head", "-qn20"},
		{"head", "-vn", "5"},
		{"head", "-qc", "4KiB"},
		{"head", "-qc4KiB"},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}
	refused := [][]string{
		{"head", "-rn", "5"},
		{"head", "-qn", "+2"},
		{"head", "-qc", "+4KiB"},
		{"tail", "-rf"},
		{"tail", "-rF"},
		{"tail", "-qn", "-2"},
		{"tail", "-rn"},
		{"head", "-qn", "20", "file.txt"},
		{"tail", "-rn", "10", "file.txt"},
		{"head", "-"},
	}
	for _, w := range refused {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}
}

func TestAwkRangeFieldAndPsReadOnlyFalsePositives(t *testing.T) {
	allowedAwk := [][]string{
		{"awk", "{print}"},
		{"awk", "{print;}"},
		{"awk", "NF"},
		{"awk", "NF {print $1}"},
		{"awk", "NF>0 {print $1, $NF}"},
		{"awk", "NR>=10 && NR<=20"},
		{"awk", "NR>=10 && NR<=20 {print}"},
		{"awk", "NR>1 && NR<=50 {print $1, $2}"},
		{"awk", "NR==1 || NR==5 {print $0}"},
		{"awk", "NR==10,NR==20"},
		{"awk", "NR==10,NR==20 {print $1}"},
		{"awk", "{print $1, $(NF-1), $NF}"},
		{"awk", "-F:", "NR>=1 && NR<=5 {print $(NF - 1)}"},
	}
	for _, w := range allowedAwk {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if !AwkReads(w[1:]) {
			t.Errorf("AwkReads(%q) = false, want true", w[1:])
		}
	}
	if !AwkReads([]string{"NR>=10 && NR<=20 {print}", "app.log"}) {
		t.Error("AwkReads(NR>=10 && NR<=20 {print} app.log) = false, want true")
	}

	refusedAwk := [][]string{
		{"awk", "{print > \"out\"}"},
		{"awk", "{print | \"sh\"}"},
		{"awk", "{print $1 > out}"},
		{"awk", "NR>=10 && NR<=20 {print > out}"},
		{"awk", "NR==1 {system(\"id\")}"},
		{"awk", "{print ENVIRON[\"HOME\"]}"},
		{"awk", "{print}", "file.txt"},
		{"awk", "NR==10,NR==20", "file.txt"},
	}
	for _, w := range refusedAwk {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	allowedPs := [][]string{
		{"ps", "-l"},
		{"ps", "-el"},
		{"ps", "-l", "-p", "1234"},
		{"ps", "-ef", "--no-header"},
		{"ps", "-o", "pid,comm", "1234"},
		{"ps", "1234"},
		{"ps", "-o", "pid,comm", "1234", "5678"},
	}
	for _, w := range allowedPs {
		if !ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = false, want true", w)
		}
	}

	refusedPs := [][]string{
		{"ps", "-lE"},
		{"ps", "--no-header=true"},
		{"ps", "1234e"},
		{"ps", "auxe"},
		{"ps", "e"},
		{"ps", "eww"},
		{"ps", "1234,5678"},
	}
	for _, w := range refusedPs {
		if ProcessQuery(w) {
			t.Errorf("ProcessQuery(%q) = true, want false", w)
		}
	}
}

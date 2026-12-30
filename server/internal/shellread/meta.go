package shellread

import (
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var bare = lazyre.New("^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")
var sub = lazyre.New("^[A-Za-z0-9_+][A-Za-z0-9_+-]{0,63}$")

func BareName(s string) bool { return bare.MatchString(s) }

// DispatchCommandWord reports whether s is either a bare executable name or a clean POSIX absolute executable path
// whose basename is a bare executable name (rejecting relative ./ or ../ paths and dirty traversal segments).
func DispatchCommandWord(s string) bool {
	if BareName(s) {
		return true
	}
	if !strings.HasPrefix(s, "/") || strings.ContainsRune(s, '\\') || strings.Contains(s, "..") {
		return false
	}
	return path.Clean(s) == s && BareName(path.Base(s))
}

// Exclude executors and tools whose operands may be actions or writable files.
const MetaDenyList = "git op hostname sh bash zsh dash fish ksh csh tcsh env exec eval sudo su doas xargs nohup setsid chroot nsenter shutdown reboot halt poweroff kill pkill killall osascript powershell pwsh cmd source busybox timeout nice time watch ssh scp rsync rm mv cp mkdir touch tee dd chmod chown ln curl wget make npx pip pip3 bun deno vim vi emacs open start systemctl service mount umount printf echo cd export unset alias read trap exit return break continue set shift umask ulimit " +
	"rmdir unlink mkfifo mknod script sqlite3 pbcopy pbpaste sponge truncate install split csplit patch ed ex shred launchctl defaults plutil security crontab at yes xdg-open"

// Only these public command families parse help after a topic. Ordinary
// utilities can interpret every word after the first operand as another file.
const topicCommands = "gh docker kubectl go cargo personad helm terraform aws gcloud brew npm"

// Subset of topicCommands whose bare two-word "<cmd> version" subcommand is strictly read-only.
// Excludes npm (where "npm version <bump>" mutates files/git) and tools handled elsewhere.
const versionSubcommands = "go helm terraform gh cargo gcloud"

func listed(list, name string) bool { return strings.Contains(" "+list+" ", " "+name+" ") }

const unsafeTopics = "run exec x dlx start test build apply destroy provisioner ssh scp proxy port-forward"

var selectorID = lazyre.New("^[A-Za-z0-9_][A-Za-z0-9._:-]{0,63}$")

func selectorIdentifier(value string) bool {
	return selectorID.MatchString(value) && !strings.Contains(value, "..")
}

// MetadataQuery recognizes only complete queries with literal command and subcommand names.
func MetadataQuery(w []string) bool {
	if len(w) < 2 || len(w) > 8 || !BareName(w[0]) || listed(MetaDenyList, strings.ToLower(w[0])) {
		return false
	}
	if listed(topicCommands, w[0]) {
		return TopicHelp(w)
	}
	if len(w) == 2 {
		return w[1] == "--version" || w[1] == "--help"
	}
	// Unknown tools may interpret -h as an action. Keep their long form only.
	return w[len(w)-1] == "--help" && helpTopics(w)
}

// GatedHelp recognizes only literal topics and one final display flag.
// A denied gate must never inherit selector flags or arbitrary option values.
func GatedHelp(w []string) bool {
	if len(w) < 2 || len(w) > 5 || !BareName(w[0]) || listed(MetaDenyList, strings.ToLower(w[0])) {
		return false
	}
	switch w[len(w)-1] {
	case "--version":
		return len(w) == 2
	case "--help", "-h":
		for i := 1; i < len(w)-1; i++ {
			topic, action := strings.CutPrefix(w[i], "+")
			if action && i != len(w)-2 {
				return false
			}
			if !sub.MatchString(topic) || listed(unsafeTopics+" post put patch delete write", strings.ToLower(topic)) {
				return false
			}
		}
		return true
	}
	return false
}

// TopicHelp is the explicit help grammar of commands with subcommands.
func TopicHelp(w []string) bool {
	if len(w) < 2 || len(w) > 8 || !listed(topicCommands, w[0]) || !BareName(w[0]) {
		return false
	}
	last := w[len(w)-1]
	if len(w) == 2 && (last == "--version" || last == "-V" || last == "version" && listed(versionSubcommands, w[0])) {
		return true
	}
	if w[1] == "help" && len(w) <= 4 {
		for _, a := range w[2:] {
			if !sub.MatchString(a) {
				return false
			}
		}
		return true
	}
	return (last == "--help" || last == "-h") && helpTopics(w)
}

// Limit new options to display switches and named selectors. An arbitrary
// value-taking switch could load a config, run a script or select an output file.
func helpTopics(w []string) bool {
	args := w[1 : len(w)-1]
	plain := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if sub.MatchString(arg) {
			if listed(unsafeTopics, strings.ToLower(arg)) {
				return false
			}
			continue
		}
		plain = false
		switch arg {
		case "--json", "--yaml", "--plain", "--quiet", "-q":
			continue
		}
		flag, value, inline := strings.Cut(arg, "=")
		switch flag {
		case "--site", "--profile", "--context", "--region", "--zone", "--namespace", "--cluster",
			"--project", "--account", "--tenant", "--env", "--environment", "--format":
		default:
			return false
		}
		if !inline {
			i++
			if i >= len(args) {
				return false
			}
			value = args[i]
		}
		if !selectorIdentifier(value) || listed(unsafeTopics, strings.ToLower(value)) {
			return false
		}
	}
	if !listed(topicCommands, w[0]) && proto.ReadOnlyCLICommandDenied(w[0]) {
		return false
	}
	if plain {
		return len(w) <= 5
	}
	return true
}

// GitMetadata avoids topic help, which can start an external viewer.
func GitMetadata(w []string) bool {
	return len(w) == 1 && listed("--help --version version -h -v", w[0]) && !strings.Contains(w[0], " ") || len(w) == 2 && sub.MatchString(w[0]) && w[1] == "-h"
}

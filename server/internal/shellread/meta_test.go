package shellread

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestTopicHelpSelectors(t *testing.T) {
	for want, lines := range map[bool][]string{
		true: {
			"mycorp-cli --site staging db --help", "mycorp-cli --json db --help",
			"opsctl --profile=dev.eu:1 db --plain schema --help",
			"kubectl --context=dev get --quiet pods -h", "gh --yaml pr -q list --help",
			"aws --region us-west-2 --profile dev s3 ls --help",
		},
		false: {
			"gh --profile --help", "gh --site= repo --help", "gh --site --json repo --help",
			"gh --json=true repo --help", "gh --json repo --version", "gh --json repo --help extra",
			"gh --json repo --quiet exec --help", "docker --context dev compose run -h",
			"npm --quiet x tool -h", "mycorp-cli --json db build --help", "opsctl --site exec db --help",
			"gh --config=foo repo --help", "gh --output=json repo --help", "gh --script=x repo --help",
			"gh --file file repo -h", "gh -- repo --help", "gh -ojson repo -h",
			"python3 -q script --help", "env --quiet tool --help", "sh --plain cmd --help",
			"aws --region us-west-2 --profile dev --json s3 ls --help",
		},
	} {
		for _, line := range lines {
			w := strings.Fields(line)
			if MetadataQuery(w) != want || listed(topicCommands, w[0]) && TopicHelp(w) != want {
				t.Errorf("%q want %v", line, want)
			}
		}
	}
}

func TestRapidTopicHelpSelectors(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		value := rapid.StringMatching(`[A-Za-z0-9_]{1,12}`).Draw(t, "id") + "-1"
		bad := rapid.SampledFrom([]string{"/", "\\", "..", "$(", ";", "*", " ", "\n", "="}).Draw(t, "bad")
		for _, v := range []string{value, value + bad + "x"} {
			w := []string{"kubectl", "--context", v, "get", "-h"}
			if rapid.Bool().Draw(t, "inline") {
				w = []string{"kubectl", "get", "--context=" + v, "-h"}
			}
			if TopicHelp(w) != (v == value) {
				t.Fatalf("unexpected selector verdict for %q", w)
			}
		}
	})
}

func TestMetadataQueryRejectsDeniedInterpretersWithPlainArgs(t *testing.T) {
	rejected := []string{
		"python3 script --help",
		"python3.12 script --help",
		"node script --help",
		"perl script --help",
		"ruby script --help",
		"rbash script --help",
		"tar cf out.tar --help",
		"tar cf archive --help",
	}
	for _, line := range rejected {
		w := strings.Fields(line)
		if MetadataQuery(w) {
			t.Errorf("MetadataQuery(%q) = true, want false", line)
		}
		if TopicHelp(w) {
			t.Errorf("TopicHelp(%q) = true, want false", line)
		}
		if Command(line) {
			t.Errorf("Command(%q) = true, want false", line)
		}
	}

	allowed := []string{
		"python3 --help",
		"python3 --version",
		"mycorp-cli --site staging db --help",
		"mycorp-cli db --help",
		"gh pr list --help",
		"kubectl --context=dev get pods -h",
	}
	for _, line := range allowed {
		w := strings.Fields(line)
		if !MetadataQuery(w) {
			t.Errorf("MetadataQuery(%q) = false, want true", line)
		}
		if listed(topicCommands, w[0]) && !TopicHelp(w) {
			t.Errorf("TopicHelp(%q) = false, want true", line)
		}
	}
}

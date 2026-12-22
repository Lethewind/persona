package parkwatch

import (
	"strings"
	"testing"
)

func TestDeploymentCommitRequiresUnambiguousBinding(t *testing.T) {
	commit := strings.Repeat("a", 40)
	valid := "Wait for local_hub deployment of nwverse/persona to contain commit " + commit
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"explicit local commit", valid, true},
		{"short commit", strings.Replace(valid, commit, commit[:8], 1), false},
		{"different repository", strings.Replace(valid, "nwverse/persona", "example/other", 1), false},
		{"different environment", strings.Replace(valid, "local_hub", "remote_hub", 1), false},
		{"ambiguous commits", valid + " or " + strings.Repeat("b", 40), false},
		{"ambiguous repositories", valid + " and example/other", false},
		{"own unfinished work", "Wait while I will deploy local_hub nwverse/persona to contain commit " + commit, false},
		{"owner approval", "Wait for user approval before local_hub deployment of nwverse/persona can contain commit " + commit, false},
		{"not a wait", "The local_hub deployment of nwverse/persona contains commit " + commit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := DeploymentCommit(tc.text, false, false); ok != tc.want || ok && got != commit {
				t.Fatalf("binding=%q, found=%t, want=%t", got, ok, tc.want)
			}
		})
	}
}

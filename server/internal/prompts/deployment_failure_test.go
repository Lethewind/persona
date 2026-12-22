package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeploymentFailureGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang string }{{"en", "English"}, {"zh-Hans", ""}, {"ja", "日本語"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderDeploymentFailure(DeploymentFailure{Language: tc.lang, TodoID: "todo_deploy", Batch: "batch-1", Stage: "verify", Log: "/tmp/deploy.log", Summary: "Checks exited 1", PRs: []string{"https://github.com/example/app/pull/42"}})
			path := filepath.Join("testdata", "deployment_failure."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("golden differs: %s", path)
			}
		})
	}
}

func TestDeploymentFailureMainLanguages(t *testing.T) {
	for _, tc := range []struct{ name, lang, outLang string }{
		{"en", "English", "English"},
		{"zh-Hans", "", "Simplified Chinese"},
		{"ja", "日本語", "Japanese"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderDeploymentFailureMain(DeploymentFailure{
				Language: tc.lang, TodoID: "main", Batch: "batch-1", Stage: "verify",
				Log: "/tmp/deploy.log", Summary: "Checks exited 1",
				PRs: []string{"https://github.com/example/app/pull/42"},
			})
			for _, want := range []string{
				"A scheduled local deployment batch failed.",
				"do not change services, timers, approvals, merge settings or the deployment cadence without authorization.",
				"Write any owner-facing reply in " + tc.outLang + ".",
				"<deployment-failure>",
				"Batch: batch-1",
				"Stage: verify",
				"Summary: Checks exited 1",
				"Log: /tmp/deploy.log",
				"PRs: https://github.com/example/app/pull/42",
				"</deployment-failure>",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in:\n%s", want, got)
				}
			}
		})
	}
}

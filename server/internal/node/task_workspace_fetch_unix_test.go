//go:build unix && (!node_shard || node_session)

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func workspaceFetchShim(t *testing.T, fetchBody string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKSPACE_FETCH_REAL_GIT", git)
	bin := workspaceTemp(t)
	script := `#!/bin/sh
set -eu
case " $* " in
	*" ls-remote "*)
		if [ -n "${WORKSPACE_FETCH_REMOTE_REFS:-}" ]; then
			printf '%s\n' "$WORKSPACE_FETCH_REMOTE_REFS"
			exit 0
		fi
		;;
	*" fetch "*)
		` + fetchBody + `
		;;
esac
exec "$WORKSPACE_FETCH_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestBackendWorkspaceFetchFailureCodes(t *testing.T) {
	missingCommit := repository.RequestedRef{Kind: "commit", Value: strings.Repeat("a", 40)}
	for _, tc := range []struct {
		name, fetchBody, code string
		ref                   repository.RequestedRef
	}{
		{"fetch failure", "exit 128", "source_fetch_failed", repository.RequestedRef{Kind: "default"}},
		{"missing commit", ":", "ref_not_found", missingCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := workspaceTemp(t)
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			plan := workspacePlan(t, home, repository.LayoutRoot, workspaceRemote(t, "main"))
			plan.Source.Repositories.Repositories[0].RequestedRef = tc.ref
			plan = *workspacenaming.Resolve(plan.Source, plan.Node).Plan
			req := taskworkspace.Request{WorkspaceID: "ws_fetch", OperationID: "op_fetch", Plan: plan}
			workspaceFetchShim(t, tc.fetchBody)
			got := workspaceCall(t, n, "prepare", req)
			if got.State != "failed" || got.Error == nil || got.Error.Code != tc.code ||
				len(got.Repositories) != 1 || got.Repositories[0].Error == nil || got.Repositories[0].Error.Code != tc.code {
				t.Fatalf("prepare error = %v; want %s", got.Error, tc.code)
			}
			if refs := workspaceGit(t, got.Repositories[0].CommonDir, "for-each-ref"); refs != "" {
				t.Fatalf("failed fetch published refs: %s", refs)
			}
		})
	}
}

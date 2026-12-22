package deployreleasefile

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReleaseFileVerifierCheck(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	path := filepath.Join(t.TempDir(), "releases.json")
	if err := os.WriteFile(path, []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"`+shaA+`","running_version":"1.2.0","included_commits":["`+shaB+`"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	v := NewVerifier(path)
	res, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != wire.DeployStateIn || res.RunningCommit != shaA || res.RunningVersion != "1.2.0" {
		t.Fatalf("unexpected result: %+v", res)
	}

	out, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil || out.State != wire.DeployStateOut {
		t.Fatalf("expected out: %+v, %v", out, err)
	}
}

func TestReleaseFileVerifierNormalizesLedgerAndFailsClosedWithoutCommits(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	path := filepath.Join(t.TempDir(), "releases.json")
	ledger := `{
  "releases": [
    {
      "environment": " Prod ",
      "repository": "GitLab.com/acme/svc",
      "running_commit": " ` + "0123456789ABCDEF0123456789ABCDEF01234567" + ` ",
      "running_version": "1.2.0",
      "included_commits": ["  FEDCBA9876543210FEDCBA9876543210FEDCBA98  "],
      "target_url": " https://releases.acme.test/svc/1.2.0 "
    },
    {
      "environment": "canary",
      "repository": "gitlab.com/acme/version-only",
      "running_version": "2.0.0",
      "target_url": "https://releases.acme.test/version-only/2.0.0"
    },
    {
      "environment": "canary",
      "repository": "gitlab.com/acme/short-sha",
      "running_commit": "0123456",
      "running_version": "2.1.0",
      "target_url": "https://releases.acme.test/short-sha/2.1.0"
    }
  ]
}`
	if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}

	v := NewVerifier(path)

	in, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.State != wire.DeployStateIn || in.RunningCommit != shaA || in.TargetURL != "https://releases.acme.test/svc/1.2.0" {
		t.Fatalf("expected normalized match in: %+v", in)
	}

	versionOnly, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "canary",
		Repository:   "gitlab.com/acme/version-only",
		Commit:       shaB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if versionOnly.State != wire.DeployStateUnknown || versionOnly.RunningVersion != "2.0.0" || versionOnly.RunningCommit != "" {
		t.Fatalf("version-only entry must fail closed to unknown, not out: %+v", versionOnly)
	}

	shortSHA, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "canary",
		Repository:   "gitlab.com/acme/short-sha",
		Commit:       shaA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if shortSHA.State != wire.DeployStateUnknown || shortSHA.RunningCommit != "" || shortSHA.RunningVersion != "2.1.0" {
		t.Fatalf("short running_commit must not be emitted or claim out: %+v", shortSHA)
	}
	raw, err := json.Marshal(shortSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		t.Fatalf("short-sha result must remain valid DeployCheckResult wire JSON: %v (%s)", err, raw)
	}
}

func TestReleaseFileVerifierFailsClosedWithoutIncludedCommitsOrValidTargetCommit(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	path := filepath.Join(t.TempDir(), "releases.json")
	ledger := `{
  "releases": [
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/head-only",
      "running_commit": "` + shaA + `",
      "running_version": "3.0.0"
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/with-included",
      "running_commit": "` + shaA + `",
      "running_version": "3.1.0",
      "included_commits": ["` + shaA + `"]
    }
  ]
}`
	if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}

	v := NewVerifier(path)

	headMatch, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/head-only",
		Commit:       shaA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if headMatch.State != wire.DeployStateIn || headMatch.RunningCommit != shaA {
		t.Fatalf("exact running_commit match should be in: %+v", headMatch)
	}

	headOnlyMismatch, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/head-only",
		Commit:       shaB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if headOnlyMismatch.State != wire.DeployStateUnknown || headOnlyMismatch.RunningCommit != shaA || headOnlyMismatch.RunningVersion != "3.0.0" {
		t.Fatalf("entry without included_commits must fail closed to unknown on non-matching commit, not out: %+v", headOnlyMismatch)
	}

	for _, badCommit := range []string{"", "0123456"} {
		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "gitlab.com/acme/with-included",
			Commit:       badCommit,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.State != wire.DeployStateUnknown || res.RunningCommit != shaA || res.RunningVersion != "3.1.0" {
			t.Fatalf("invalid target commit %q must fail closed to unknown, not out: %+v", badCommit, res)
		}
	}
}

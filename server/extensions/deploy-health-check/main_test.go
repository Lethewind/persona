package deployhealthcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHealthVerifierCheck(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"commit":"` + sha + `","version":"2.3.4"}`))
	}))
	defer srv.Close()

	v := NewVerifier(map[string]target{
		"prod:github.com/acme/api": {EndpointURL: srv.URL, TargetURL: "https://status.acme.test/api"},
	}, srv.Client())

	res, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "github.com/acme/api",
		Commit:       sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != wire.DeployStateIn || res.RunningCommit != sha || res.RunningVersion != "2.3.4" {
		t.Fatalf("unexpected result: %+v", res)
	}

	diff, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "github.com/acme/api",
		Commit:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil || diff.State != wire.DeployStateUnknown {
		t.Fatalf("mismatch without exclusion proof must return unknown: %+v, %v", diff, err)
	}

	unv, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "github.com/acme/unknown",
		Commit:       sha,
	})
	if err != nil || unv.State != wire.DeployStateUnverified {
		t.Fatalf("expected unverified: %+v, %v", unv, err)
	}
}

func TestHealthVerifierNormalizesConfigAndOmitsNonFullCommitSHA(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	fullSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"commit":" 0123456789ABCDEF0123456789ABCDEF01234567 ","version":"2.3.4"}`))
	}))
	defer fullSrv.Close()

	shortSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"commit":"0123456","version":"2.3.5"}`))
	}))
	defer shortSrv.Close()

	v := NewVerifier(map[string]target{
		" Staging : GitHub.com/acme/web ": {EndpointURL: " " + shortSrv.URL + " ", TargetURL: " https://status.acme.test/web "},
	}, fullSrv.Client())
	prog := Program(v)
	cfgJSON, err := json.Marshal(map[string]string{
		"environment":  " Prod ",
		"repository":   " GitHub.com/acme/api ",
		"endpoint_url": " " + fullSrv.URL + " ",
		"target_url":   " https://status.acme.test/api ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfgJSON}}, nil); err != nil {
		t.Fatal(err)
	}

	in, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "github.com/acme/api",
		Commit:       sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.State != wire.DeployStateIn || in.RunningCommit != sha || in.TargetURL != "https://status.acme.test/api" {
		t.Fatalf("expected normalized Init target to match canonical check params: %+v", in)
	}

	shortRes, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "staging",
		Repository:   "github.com/acme/web",
		Commit:       sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	if shortRes.State != wire.DeployStateUnknown || shortRes.RunningCommit != "" || shortRes.RunningVersion != "2.3.5" || shortRes.TargetURL != "https://status.acme.test/web" {
		t.Fatalf("short commit from /health must be omitted while preserving version and target_url: %+v", shortRes)
	}
	raw, err := json.Marshal(shortRes)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		t.Fatalf("short-sha result must remain valid DeployCheckResult wire JSON: %v (%s)", err, raw)
	}
}

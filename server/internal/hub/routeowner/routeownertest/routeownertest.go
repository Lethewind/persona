// Package routeownertest checks Hub route ownership through fixtures owned by the Hub integration tests: execution
// checks naming a computer reach its manager (#33685), and declared API method+path routes preserve Core and receipts.
//
//persona:layer testkit
package routeownertest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Fixture is a Hub with two managers on its bus. Default is the default manager and owns DefaultMachine; Other owns
// OtherMachine, a computer of the hub's own list moved to it. Each manager answers with Answer(its id).
type Fixture struct {
	URL, Token              string
	Default, DefaultMachine string
	Other, OtherMachine     string
}

// Answer is a fake manager that answers every relayed HTTP request with its id, a space and the body it was sent,
// and every other call with an empty object.
func Answer(id string) func(method string, params json.RawMessage) (any, error) {
	return func(method string, params json.RawMessage) (any, error) {
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return map[string]any{}, nil
		}
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: append([]byte(id+" "), req.Body...)}, nil
	}
}

// ExecutionChecks: the verdict (the machine in its body) and the catalog (?machine=) go to the manager of the computer
// they name, as /machines/{mid}/… do, with the body forwarded as sent. No computer, one the hub has no record of, or a
// request that names a manager keep going by the request.
func ExecutionChecks(t *testing.T, f Fixture) {
	t.Helper()
	const validate, catalog = "POST /api/v1/execution/validate", "GET /api/v1/execution/catalog"
	other := `{"spec":{"runtime":"claude"},"machine":"` + f.OtherMachine + `","purpose":"assistant"}`
	for _, c := range []struct{ route, query, body, manager, want string }{
		{validate, "", other, "", f.Other},
		{catalog, "?machine=" + f.OtherMachine, "", "", f.Other},
		{validate, "", `{"spec":{"runtime":"claude"},"machine":"` + f.DefaultMachine + `"}`, "", f.Default},
		{catalog, "?machine=" + f.DefaultMachine, "", "", f.Default},
		{validate, "", `{"spec":{"runtime":"claude"}}`, "", f.Default},
		{catalog, "", "", "", f.Default},
		{validate, "", `{"machine":"no-such-computer"}`, "", f.Default},
		{catalog, "?machine=no-such-computer", "", "", f.Default},
		{validate, "", other, f.Default, f.Default},
		{catalog, "?machine=" + f.OtherMachine, "", f.Default, f.Default},
	} {
		method, path, _ := strings.Cut(c.route, " ")
		code, out := do(t, f, method, path+c.query, c.body, c.manager)
		if code != http.StatusOK || out != c.want+" "+c.body {
			t.Errorf("%s%s %s (manager header %q): %d %q, want %s's answer", c.route, c.query, c.body, c.manager, code, out, c.want)
		}
	}
}

func do(t *testing.T, f Fixture, method, path, body, manager string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, f.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.Token)
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	req.Header.Set("Content-Type", "application/json")
	if manager != "" {
		req.Header.Set(assistantwire.ManagerHeader, manager)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}
